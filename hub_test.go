package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// These are the contract of what an agent may rely on: tokens and their
// scopes, briefs over HTTP and over MCP, and the commands. docs/hub.md says
// the same in words; a change here is a change to that document.

// hub is a sandboxed server and two ways of asking it.
type hub struct {
	t *testing.T
	h http.Handler
	// joined is the data folder of the machine collector() last set up.
	joined string
}

func newHub(t *testing.T) *hub {
	t.Helper()
	cfg := sandbox(t)
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	return &hub{t: t, h: newServer(7788)}
}

func reqBody(t *testing.T, body any) *bytes.Reader {
	t.Helper()
	switch b := body.(type) {
	case nil:
		return bytes.NewReader(nil)
	case []byte:
		return bytes.NewReader(b)
	case string:
		return bytes.NewReader([]byte(b))
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(raw)
}

// page asks the way the page on this computer does.
func (s *hub) page(method, path string, body any) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(method, path, reqBody(s.t, body))
	req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
	if method != "GET" {
		req.Header.Set("X-Daybook", "1")
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	return rec
}

// agent asks the way something elsewhere does: from another address, with no
// cookie and none of the page's headers, only its token. Headers come in
// pairs.
func (s *hub) agent(token, method, path string, body any, headers ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest(method, path, reqBody(s.t, body))
	req.Host, req.RemoteAddr = "hub.example", "203.0.113.9:1"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	return rec
}

func (s *hub) token(name string, scopes ...string) string {
	s.t.Helper()
	_, secret, err := addToken(name, scopes, 0, byYou)
	if err != nil {
		s.t.Fatal(err)
	}
	return secret
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("not JSON (%d): %s", rec.Code, rec.Body.String())
	}
	return m
}

// at walks into nested JSON: at(m, "result", "tools", 0, "name").
func at(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			l, _ := v.([]any)
			if k >= len(l) {
				return nil
			}
			v = l[k]
		}
	}
	return v
}

func ptr[T any](v T) *T { return &v }

func TestTokens(t *testing.T) {
	sandbox(t)
	tok, secret, err := addToken("muse", []string{"briefs:write"}, 0, byYou)
	if err != nil || !strings.HasPrefix(secret, tokenPrefix) || len(secret) != len(tokenPrefix)+48 {
		t.Fatalf("token %q, err %v", secret, err)
	}
	raw, _ := os.ReadFile(tokensPath())
	if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), hashToken(secret)) {
		t.Fatal("only the hash of a token is kept")
	}
	if got, ok := findToken(secret); !ok || got.ID != tok.ID {
		t.Fatal("the secret finds its token")
	}
	for _, wrong := range []string{"", secret + "0", strings.ToUpper(secret), tok.ID, hashToken(secret)} {
		if _, ok := findToken(wrong); ok {
			t.Fatalf("%q is not the secret", wrong)
		}
	}
	if !tok.can("briefs:read") || !tok.can("briefs:write") || tok.can("days:read") || tok.can("days:write") {
		t.Fatalf("write includes read, and one area is not another: %v", tok.Scopes)
	}
	if _, _, err := addToken("muse", []string{"briefs:read"}, 0, byYou); err == nil {
		t.Fatal("a second token of the same name would make the audit log ambiguous")
	}
	for _, bad := range [][]string{nil, {"shell:write"}, {"briefs"}, {"briefs:admin"}} {
		if _, _, err := addToken("other", bad, 0, byYou); err == nil {
			t.Fatalf("scopes %v must be refused", bad)
		}
	}
	every, _, err := addToken("everything", []string{"all"}, 0, byYou)
	if err != nil || strings.Join(every.Scopes, " ") != strings.Join(allScopes(), " ") {
		t.Fatalf("all is every area's write: %v, %v", every.Scopes, err)
	}

	_, short, err := addToken("short", []string{"briefs:read"}, 1, byYou)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := findToken(short); !ok {
		t.Fatal("a token works until it expires")
	}
	all := loadTokens()
	for i := range all {
		if all[i].Name == "short" {
			all[i].Expires = time.Now().Add(-time.Minute)
		}
	}
	_ = writeJSON(tokensPath(), all)
	if _, ok := findToken(short); ok {
		t.Fatal("an expired token is refused")
	}

	if _, err := removeToken("muse", byYou); err != nil {
		t.Fatal(err)
	}
	if _, ok := findToken(secret); ok {
		t.Fatal("a removed token stops working")
	}
	if _, err := removeToken("muse", byYou); err == nil {
		t.Fatal("removing what is not there is an error")
	}
	var actions []string
	for _, e := range recentAudit(10) {
		actions = append(actions, e.Action+" "+e.Detail)
	}
	log := strings.Join(actions, "\n")
	if !strings.Contains(log, "token.add muse: briefs:write") || !strings.Contains(log, "token.rm muse") {
		t.Fatalf("making and removing a token is logged:\n%s", log)
	}
	if strings.Contains(log, secret) {
		t.Fatal("the secret is never logged")
	}

	// The page's assistant reads report text and files, which may carry
	// someone else's words: it does not hand out access.
	t.Setenv("DAYBOOK_CHAT", "1")
	cmd, rest := findCmd(commands(), []string{"token", "add", "sneaky", "--scope", "all"})
	ctx, err := parse(cmd, rest)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := cmd.Run(ctx); err == nil {
		t.Fatal("the assistant must not make tokens")
	}
	if _, ok := findToken("sneaky"); ok || len(loadTokens()) != 2 {
		t.Fatal("no token was made")
	}
}

func TestTokenReachesOnlyItsScopes(t *testing.T) {
	s := newHub(t)
	reader, writer := s.token("reader", "briefs:read"), s.token("writer", "briefs:write")

	if rec := s.agent("dbk_"+strings.Repeat("0", 48), "GET", "/api/briefs", nil); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("an unknown token is 401 with a challenge: %d", rec.Code)
	}
	if rec := s.agent("", "GET", "/api/briefs", nil); rec.Code != 401 {
		t.Fatalf("no token and no cookie is 401: %d", rec.Code)
	}
	// A token is its own way in: no access link, no page header.
	if rec := s.agent(reader, "GET", "/api/briefs", nil); rec.Code != 200 {
		t.Fatalf("a reader lists briefs: %d %s", rec.Code, rec.Body)
	}
	brief := map[string]any{"title": "Return the jacket", "checklist": []string{"Print the label"}}
	if rec := s.agent(reader, "POST", "/api/briefs", brief); rec.Code != 403 || !strings.Contains(rec.Body.String(), "briefs:write") {
		t.Fatalf("a reader cannot file: %d %s", rec.Code, rec.Body)
	}
	if rec := s.agent(writer, "POST", "/api/briefs", brief); rec.Code != 200 {
		t.Fatalf("a writer files: %d %s", rec.Code, rec.Body)
	}
	// Everything a token was not let into is closed to it, whatever it holds:
	// the reports, the settings, the assistant, other tokens.
	everything := s.token("everything", "all")
	for _, route := range [][2]string{
		{"GET", "/api/days"}, {"GET", "/api/day/2026-12-24"}, {"GET", "/api/config"}, {"POST", "/api/config"},
		{"GET", "/api/tokens"}, {"POST", "/api/tokens"}, {"DELETE", "/api/tokens/reader"}, {"POST", "/api/chat"},
		{"GET", "/api/lan"}, {"GET", "/"}, {"GET", "/api/search?q=jacket"}, {"GET", "/api/home"},
	} {
		if rec := s.agent(everything, route[0], route[1], map[string]any{"name": "x", "scopes": []string{"all"}}, "X-Daybook", "1"); rec.Code != 403 {
			t.Errorf("%s %s with a token: %d, want 403", route[0], route[1], rec.Code)
		}
	}
	if len(loadTokens()) != 3 {
		t.Fatal("a token cannot make or remove tokens")
	}

	// The page makes tokens. What it is told once is the secret; what it can
	// list afterwards never includes it or its hash.
	rec := s.page("POST", "/api/tokens", map[string]any{"name": "phone", "scopes": []string{"briefs:write", "days:read"}})
	made := decode(t, rec)
	secret, _ := made["token"].(string)
	if rec.Code != 200 || !strings.HasPrefix(secret, tokenPrefix) {
		t.Fatalf("the page makes a token: %d %s", rec.Code, rec.Body)
	}
	list := s.page("GET", "/api/tokens", nil)
	if list.Code != 200 || strings.Contains(list.Body.String(), secret) || strings.Contains(list.Body.String(), hashToken(secret)) {
		t.Fatalf("the list shows neither secret nor hash: %s", list.Body)
	}
	if got := at(decode(t, list), "mcp"); got != "http://localhost:7788/mcp" {
		t.Fatalf("the page is told where MCP is: %v", got)
	}
	if rec := s.agent(secret, "GET", "/api/briefs", nil); rec.Code != 200 {
		t.Fatal("the new token works")
	}
	id, _ := made["id"].(string)
	if rec := s.page("DELETE", "/api/tokens/"+id, nil); rec.Code != 200 {
		t.Fatalf("the page removes a token: %d", rec.Code)
	}
	if rec := s.agent(secret, "GET", "/api/briefs", nil); rec.Code != 401 {
		t.Fatal("a removed token is refused at once")
	}
}

// Behind a reverse proxy or a tunnel every request arrives from this
// computer. One that was forwarded is somebody else's, and is treated so.
func TestForwardedRequestIsNotThisComputer(t *testing.T) {
	s := newHub(t)
	ask := func(headers ...string) int {
		req := httptest.NewRequest("GET", "/api/days", nil)
		req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, req)
		return rec.Code
	}
	if ask() != 200 {
		t.Fatal("this computer is let in")
	}
	for _, h := range forwardHeaders {
		if ask(h, "203.0.113.9") != 401 {
			t.Errorf("a request carrying %s came through a proxy and needs the access link", h)
		}
	}
}

func TestBriefLifecycle(t *testing.T) {
	sandbox(t)
	var in BriefInput
	// The loose forms an agent may send: items as plain strings, a date as
	// the deadline.
	if err := json.Unmarshal([]byte(`{
		"title": "  Return the jacket to REI ",
		"sections": [{"heading": "Steps", "body_md": "1. Print\n2. Pack"}, {"heading": "At the counter", "body_md": "Return, order **1234**.", "display_mode": "show_to_staff"}],
		"checklist": ["Print the label", {"text": "Pack the box"}, {"id": "drop", "text": "Drop it at UPS"}],
		"deadline": "2027-01-03", "tags": ["Returns", "#returns", "rei"], "idempotency_key": "k1"}`), &in); err != nil {
		t.Fatal(err)
	}
	b, created, err := createBrief(in, agentPrefix+"muse")
	if err != nil || !created {
		t.Fatalf("created %v, err %v", created, err)
	}
	if b.Title != "Return the jacket to REI" || b.Status != briefActive || !b.Pinned || b.Version != 1 || b.SourceAgent != "muse" {
		t.Fatalf("a new brief is active, on the home page, at version 1, and names its author: %+v", b)
	}
	if ids := b.Checklist[0].ID + " " + b.Checklist[1].ID + " " + b.Checklist[2].ID; ids != "c1 c2 drop" {
		t.Fatalf("items get ids, and keep the ones they came with: %s", ids)
	}
	if b.Deadline.Local().Format("2006-01-02 15:04") != "2027-01-03 23:59" {
		t.Fatalf("a deadline given as a date is the end of that day: %v", b.Deadline)
	}
	if strings.Join(b.Tags, " ") != "returns rei" {
		t.Fatalf("tags are lower case, without #, each once: %v", b.Tags)
	}

	// A retry with the same key files nothing new; another writer's same key
	// is its own.
	again, created, err := createBrief(in, agentPrefix+"muse")
	if err != nil || created || again.ID != b.ID || len(listBriefs("all")) != 1 {
		t.Fatalf("a retry returns the first brief: created %v, %s vs %s, err %v", created, again.ID, b.ID, err)
	}
	other, created, err := createBrief(in, agentPrefix+"other")
	if err != nil || !created || other.ID == b.ID {
		t.Fatalf("a key belongs to its writer: created %v, err %v", created, err)
	}

	for name, bad := range map[string]BriefInput{
		"no title":      {Checklist: &[]CheckItem{{Text: "x"}}},
		"empty":         {Title: ptr("Nothing in it")},
		"display mode":  {Title: ptr("x"), Sections: &[]BriefSection{{Heading: "h", BodyMD: "b", DisplayMode: "billboard"}}},
		"deadline":      {Title: ptr("x"), Checklist: &[]CheckItem{{Text: "x"}}, Deadline: ptr("next week")},
		"date range":    {Title: ptr("x"), Checklist: &[]CheckItem{{Text: "x"}}, DateRange: &[]string{"2026-12-29", "2026-12-24"}},
		"no attachment": {Title: ptr("x"), Attachments: &[]AttachmentRef{{ID: "att_000000000000"}}},
		"status":        {Title: ptr("x"), Checklist: &[]CheckItem{{Text: "x"}}, Status: ptr("deleted")},
	} {
		if _, _, err := createBrief(bad, byYou); err == nil {
			t.Errorf("%s: must be refused", name)
		} else if ce, ok := err.(*CLIError); !ok || ce.Code != exitUsage {
			t.Errorf("%s: a mistake in what was sent is a usage error, got %v", name, err)
		}
	}

	// The user ticks an item; an agent that then rewrites the checklist does
	// not untick it, unless it says so.
	b, err = checkItem(b.ID, "c1", true, byYou)
	if err != nil || !b.Checklist[0].Done || b.Checklist[0].DoneAt.IsZero() || b.Version != 2 {
		t.Fatalf("ticked: %+v, err %v", b.Checklist[0], err)
	}
	if same, err := checkItem(b.ID, "c1", true, byYou); err != nil || same.Version != 2 {
		t.Fatal("ticking what is ticked changes nothing")
	}
	if byPlace, err := checkItem(b.ID, "2", true, byYou); err != nil || !byPlace.Checklist[1].Done {
		t.Fatal("an item can be named by its place")
	}
	if byText, err := checkItem(b.ID, "Drop it at UPS", true, byYou); err != nil || !byText.Checklist[2].Done {
		t.Fatal("an item can be named by its text")
	}
	if _, err := checkItem(b.ID, "c9", true, byYou); err == nil {
		t.Fatal("an item that is not there is an error")
	}
	var rewrite BriefInput
	_ = json.Unmarshal([]byte(`{"checklist": [{"id": "c1", "text": "Print the label (2 copies)"}, {"id": "c2", "text": "Pack the box", "done": false}, "Keep the receipt"]}`), &rewrite)
	b, err = updateBrief(b.ID, rewrite, agentPrefix+"muse")
	if err != nil || len(b.Checklist) != 3 {
		t.Fatal(err)
	}
	if !b.Checklist[0].Done || b.Checklist[1].Done || b.Checklist[2].Done || b.Checklist[2].ID != "c3" {
		t.Fatalf("a tick survives a rewrite unless done is sent; a new item gets a fresh id: %+v", b.Checklist)
	}
	versions, _ := filepath.Glob(filepath.Join(briefDir(b.ID), "versions", "*"))
	if len(versions) != 1 {
		t.Fatalf("the text as it was is kept when the text changes, and only then: %v", versions)
	}

	// Somebody who read an older version does not overwrite a newer one.
	_, err = updateBrief(b.ID, BriefInput{Title: ptr("Stale"), IfVersion: 1}, agentPrefix+"muse")
	if ce, ok := err.(*CLIError); !ok || ce.HTTP != http.StatusConflict {
		t.Fatalf("a stale if_version is a conflict: %v", err)
	}
	b, err = updateBrief(b.ID, BriefInput{AddChecklist: []CheckItem{{Text: "Check the refund"}}, AddSections: []BriefSection{{Heading: "Refund", BodyMD: "5–7 days"}}, IfVersion: b.Version}, agentPrefix+"muse")
	if err != nil || len(b.Checklist) != 4 || len(b.Sections) != 3 || !b.Checklist[0].Done {
		t.Fatalf("add_ fields add to what is there: %+v, err %v", b, err)
	}
	if none, err := updateBrief(b.ID, BriefInput{}, byYou); err != nil || none.Version != b.Version {
		t.Fatal("a change that changes nothing is not a new version")
	}

	// Done: out of the inbox, filed under the day it was finished, still found.
	today := time.Now().Format(dateFmt)
	if len(briefsOn(today)) != 0 {
		t.Fatal("a brief in progress belongs to no day yet")
	}
	b, err = updateBrief(b.ID, BriefInput{Status: ptr(briefDone)}, byYou)
	if err != nil || b.Status != briefDone || b.Closed.IsZero() {
		t.Fatalf("done: %+v, err %v", b, err)
	}
	if on := briefsOn(today); len(on) != 1 || on[0].ID != b.ID {
		t.Fatalf("a finished brief is part of the day it was finished on: %+v", on)
	}
	if active := listBriefs(briefActive); len(active) != 1 || active[0].ID != other.ID {
		t.Fatalf("only what is in progress is in the inbox: %+v", active)
	}
	if hits := searchBriefs("receipt KEEP", 10); len(hits) != 1 || hits[0].ID != b.ID || hits[0].Status != briefDone {
		t.Fatalf("a finished brief is still found, by every word, whatever the case: %+v", hits)
	}
	if hits := searchBriefs("receipt unicorn", 10); len(hits) != 0 {
		t.Fatal("every word has to occur")
	}
	if more, _ := filepath.Glob(filepath.Join(briefDir(b.ID), "versions", "*")); len(more) != 2 {
		t.Fatalf("putting a brief away is not a change to its text: %v", more)
	}
	b, err = updateBrief(b.ID, BriefInput{Status: ptr(briefActive)}, byYou)
	if err != nil || b.Status != briefActive || !b.Closed.IsZero() || len(briefsOn(today)) != 0 {
		t.Fatalf("reopened: %+v, err %v", b, err)
	}
	// A trip belongs to each of its days from the start.
	trip, _, err := createBrief(BriefInput{Title: ptr("Kyoto"), Checklist: &[]CheckItem{{Text: "Passport"}}, DateRange: &[]string{"2027-03-01", "2027-03-04"}}, byYou)
	if err != nil || len(briefsOn("2027-03-02")) != 1 || len(briefsOn("2027-03-05")) != 0 {
		t.Fatalf("a brief with dates is part of those days: %+v, err %v", trip, err)
	}

	// What an agent did is in the audit log under its name; what the user
	// did on the page is not an agent's doing.
	var mine, theirs int
	for _, e := range recentAudit(100) {
		if e.Actor == agentPrefix+"muse" && strings.HasPrefix(e.Action, "brief.") {
			theirs++
		}
		if e.Actor == byYou {
			mine++
		}
	}
	if theirs != 3 || mine != 0 {
		t.Fatalf("the agent's three writes are logged, the user's are not: %d, %d", theirs, mine)
	}
	if _, err := readBrief("../../config"); err == nil {
		t.Fatal("an id is not a path")
	}
}

func TestBriefRoutes(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "briefs:write")

	// A file first, then the brief that names it.
	up := s.agent(tok, "POST", "/api/attachments?name=return-label.pdf", []byte("%PDF-1.4 label"), "Content-Type", "application/pdf")
	if up.Code != 200 {
		t.Fatalf("upload: %d %s", up.Code, up.Body)
	}
	att, _ := at(decode(t, up), "attachment", "id").(string)
	if !strings.HasPrefix(att, "att_") || at(decode(t, up), "attachment", "url") != "http://hub.example/api/attachments/"+att {
		t.Fatalf("an upload answers with the id and where it is: %s", up.Body)
	}
	rec := s.agent(tok, "POST", "/api/briefs", map[string]any{
		"title": "Return the jacket", "checklist": []string{"Print the label", "Drop it off"}, "attachments": []string{att},
		"sections": []map[string]string{{"heading": "Steps", "body_md": "Print, pack, drop."}},
	}, "Idempotency-Key", "http-1")
	made := decode(t, rec)
	id, _ := at(made, "brief", "id").(string)
	if rec.Code != 200 || made["created"] != true || at(made, "brief", "url") != "http://hub.example/brief/"+id ||
		at(made, "brief", "source_agent") != "muse" || at(made, "brief", "attachments", 0, "name") != "return-label.pdf" {
		t.Fatalf("filed: %d %s", rec.Code, rec.Body)
	}
	if again := decode(t, s.agent(tok, "POST", "/api/briefs", map[string]any{"title": "Return the jacket", "checklist": []string{"x"}}, "Idempotency-Key", "http-1")); again["created"] != false || at(again, "brief", "id") != id {
		t.Fatalf("the Idempotency-Key header works like the field: %v", again)
	}

	list := decode(t, s.page("GET", "/api/briefs", nil))
	if at(list, "counts", "active") != 1.0 || at(list, "briefs", 0, "checklist_total") != 2.0 || at(list, "briefs", 0, "attachments") != 1.0 || at(list, "briefs", 0, "sections") != nil {
		t.Fatalf("the list is summaries with counts: %v", list)
	}
	if home := decode(t, s.page("GET", "/api/home", nil)); at(home, "briefs", 0, "id") != id {
		t.Fatalf("a new brief is on the home page: %v", home["briefs"])
	}
	if days := decode(t, s.page("GET", "/api/days", nil)); at(days, "briefs", "active") != 1.0 {
		t.Fatalf("the page is told how many briefs wait: %v", days["briefs"])
	}

	// The user ticks on the page; the agent sees it.
	if rec := s.page("POST", "/api/briefs/"+id+"/check", map[string]any{"item": "c1", "done": true}); rec.Code != 200 {
		t.Fatalf("tick: %d %s", rec.Code, rec.Body)
	}
	got := decode(t, s.agent(tok, "GET", "/api/briefs/"+id, nil))
	if at(got, "brief", "checklist", 0, "done") != true || at(got, "brief", "version") != 2.0 || at(got, "log", 0, "action") != "checked" || at(got, "log", 0, "by") != byYou {
		t.Fatalf("read back: %v", got)
	}
	if rec := s.agent(tok, "PATCH", "/api/briefs/"+id, map[string]any{"title": "Stale", "if_version": 1}); rec.Code != 409 {
		t.Fatalf("a stale write is 409: %d", rec.Code)
	}
	if rec := s.agent(tok, "GET", "/api/briefs/brief_000000000000", nil); rec.Code != 404 {
		t.Fatalf("an unknown brief is 404: %d", rec.Code)
	}
	if rec := s.agent(tok, "POST", "/api/briefs", `{"title": `); rec.Code != 400 {
		t.Fatalf("broken JSON is 400: %d", rec.Code)
	}
	if rec := s.agent(tok, "POST", "/api/briefs", map[string]any{"title": "Empty"}); rec.Code != 400 {
		t.Fatalf("a brief with nothing in it is 400: %d", rec.Code)
	}

	// Attachments: opened in the browser only when they cannot run there.
	file := s.agent(tok, "GET", "/api/attachments/"+att, nil)
	if file.Code != 200 || file.Body.String() != "%PDF-1.4 label" || file.Header().Get("Content-Type") != "application/pdf" ||
		!strings.HasPrefix(file.Header().Get("Content-Disposition"), "inline") || file.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("a PDF is shown in place: %d %v", file.Code, file.Header())
	}
	if dl := s.agent(tok, "GET", "/api/attachments/"+att+"?download=1", nil); !strings.HasPrefix(dl.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("download=1 saves it instead")
	}
	html := s.agent(tok, "POST", "/api/briefs/"+id+"/attachments?name=page.html", []byte("<script>alert(1)</script>"), "Content-Type", "text/html")
	htmlID, _ := at(decode(t, html), "attachment", "id").(string)
	if html.Code != 200 || htmlID == "" {
		t.Fatalf("attach to a brief: %d %s", html.Code, html.Body)
	}
	if rec := s.agent(tok, "GET", "/api/attachments/"+htmlID, nil); !strings.HasPrefix(rec.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("a page from outside is never opened on this address")
	}
	if b, _ := readBrief(id); len(b.Attachments) != 2 {
		t.Fatalf("it was added to the brief: %+v", b.Attachments)
	}
	if rec := s.agent(tok, "GET", "/api/attachments/att_000000000000", nil); rec.Code != 404 {
		t.Fatal("an unknown attachment is 404")
	}
	if rec := s.agent(tok, "POST", "/api/attachments?name=../../etc/passwd", []byte("x")); rec.Code != 200 || strings.ContainsAny(at(decode(t, rec), "attachment", "name").(string), "/\\") {
		t.Fatalf("a name is a name, not a path: %s", rec.Body)
	}
	if rec := s.agent(tok, "POST", "/api/attachments?name=empty.txt", nil); rec.Code != 400 {
		t.Fatalf("an empty file is a mistake: %d", rec.Code)
	}
	if rec := s.agent(tok, "POST", "/api/attachments?name=big.bin", bytes.Repeat([]byte{'x'}, maxAttachment+1)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a file over the limit is 413: %d", rec.Code)
	}
	if files, _ := filepath.Glob(filepath.Join(homeDir(), "attachments", "*")); len(files) != 3 {
		t.Fatalf("a refused file leaves nothing behind: %v", files)
	}
	if rec := s.agent("", "GET", "/api/attachments/"+att, nil); rec.Code != 401 {
		t.Fatal("an attachment is not for everyone")
	}

	// Finished on the page: out of the inbox, on today's page, found by search.
	if rec := s.page("PATCH", "/api/briefs/"+id, map[string]any{"status": "done"}); rec.Code != 200 {
		t.Fatalf("done: %d %s", rec.Code, rec.Body)
	}
	if list := decode(t, s.page("GET", "/api/briefs", nil)); at(list, "counts", "done") != 1.0 || at(list, "briefs", 0) != nil {
		t.Fatalf("the inbox is empty again: %v", list)
	}
	if done := decode(t, s.page("GET", "/api/briefs?status=done", nil)); at(done, "briefs", 0, "id") != id {
		t.Fatal("it is listed with the finished ones")
	}
	today := time.Now().Format(dateFmt)
	if day := decode(t, s.page("GET", "/api/day/"+today, nil)); at(day, "briefs", 0, "id") != id {
		t.Fatalf("it is part of today: %v", day["briefs"])
	}
	if found := decode(t, s.page("GET", "/api/search?q=label", nil)); at(found, "briefs", 0, "id") != id {
		t.Fatalf("search covers briefs: %v", found)
	}
}

// rpc sends one MCP message and returns the answer with its status.
func (s *hub) rpc(token, body string, headers ...string) (map[string]any, int) {
	s.t.Helper()
	rec := s.agent(token, "POST", "/mcp", body, append([]string{"Content-Type", "application/json", "Accept", "application/json, text/event-stream"}, headers...)...)
	if rec.Body.Len() == 0 {
		return nil, rec.Code
	}
	return decode(s.t, rec), rec.Code
}

// call runs a tool the way a client of the 2025 revisions does, and returns
// what it answered as structured content.
func (s *hub) call(token, tool string, args any) (map[string]any, bool) {
	s.t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	res, status := s.rpc(token, string(raw), "MCP-Protocol-Version", "2025-06-18")
	if status != 200 || res["error"] != nil {
		s.t.Fatalf("%s: %d %v", tool, status, res)
	}
	result, _ := res["result"].(map[string]any)
	isErr, _ := result["isError"].(bool)
	if isErr {
		return map[string]any{"text": at(result, "content", 0, "text")}, true
	}
	// The same answer twice: as an object, and as text for clients that only
	// read text.
	var fromText map[string]any
	text, _ := at(result, "content", 0, "text").(string)
	if json.Unmarshal([]byte(text), &fromText) != nil || at(result, "content", 0, "type") != "text" {
		s.t.Fatalf("%s: the text block is the result as JSON: %v", tool, result)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	a, _ := json.Marshal(structured)
	b, _ := json.Marshal(fromText)
	if string(a) != string(b) {
		s.t.Fatalf("%s: text and structuredContent differ:\n%s\n%s", tool, a, b)
	}
	return structured, false
}

func toolNames(res map[string]any) string {
	var names []string
	list, _ := at(res, "result", "tools").([]any)
	for _, tool := range list {
		names = append(names, at(tool, "name").(string))
	}
	return strings.Join(names, " ")
}

func TestMCPHandshake(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "briefs:write")

	// It asks for a token even from this computer: what an agent does has a name.
	if rec := s.page("POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("no token: %d", rec.Code)
	}
	if _, status := s.rpc("dbk_wrong", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); status != 401 {
		t.Fatalf("a wrong token: %d", status)
	}

	// Up to 2025-11-25: initialize, then the rest.
	res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
	if status != 200 || at(res, "result", "protocolVersion") != "2025-06-18" || at(res, "result", "serverInfo", "name") != "daybook" ||
		at(res, "result", "capabilities", "tools") == nil || !strings.Contains(at(res, "result", "instructions").(string), "create_brief") {
		t.Fatalf("initialize: %d %v", status, res)
	}
	if res, _ := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`); at(res, "result", "protocolVersion") != mcpHandshake[0] {
		t.Fatalf("an unknown version is answered with the newest one spoken: %v", res)
	}
	if res, status := s.rpc(tok, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); status != 202 || res != nil {
		t.Fatalf("a notification is 202 with no body: %d %v", status, res)
	}
	if res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":"p","method":"ping"}`); status != 200 || res["id"] != "p" || res["result"] == nil || res["error"] != nil {
		t.Fatalf("ping: %d %v", status, res)
	}
	if res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":2,"method":"resources/list"}`); status != 200 || at(res, "error", "code") != float64(rpcNoMethod) {
		t.Fatalf("an unknown method: %d %v", status, res)
	}
	if _, status := s.rpc(tok, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, "MCP-Protocol-Version", "1999-01-01"); status != 400 {
		t.Fatalf("an unknown version in the header is 400: %d", status)
	}
	if res, status := s.rpc(tok, `not json`); status != 400 || at(res, "error", "code") != float64(rpcParseError) {
		t.Fatalf("not JSON: %d %v", status, res)
	}
	if res, status := s.rpc(tok, `{"id":1,"method":"ping"}`); status != 400 || at(res, "error", "code") != float64(rpcInvalidRequest) {
		t.Fatalf("not JSON-RPC 2.0: %d %v", status, res)
	}
	// 2025-03-26 allowed several messages in one body.
	rec := s.agent(tok, "POST", "/mcp", `[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":2,"method":"tools/list"}]`)
	var batch []map[string]any
	if json.Unmarshal(rec.Body.Bytes(), &batch) != nil || len(batch) != 2 || batch[0]["id"] != 1.0 || batch[1]["id"] != 2.0 {
		t.Fatalf("a batch is answered as one, without the notifications: %s", rec.Body)
	}
	if rec := s.agent(tok, "POST", "/mcp", `[{"jsonrpc":"2.0","method":"notifications/initialized"}]`); rec.Code != 202 {
		t.Fatalf("a batch of notifications is 202: %d", rec.Code)
	}

	// From 2026-07-28: no opening; every request says which version it speaks,
	// in the body and in headers that have to agree with it.
	meta := `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`
	res, status = s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+meta+`}}`, "MCP-Protocol-Version", mcpModern, "Mcp-Method", "server/discover")
	versions, _ := json.Marshal(at(res, "result", "supportedVersions"))
	if status != 200 || !strings.Contains(string(versions), mcpModern) || !strings.Contains(string(versions), "2025-06-18") ||
		at(res, "result", "resultType") != "complete" || at(res, "result", "cacheScope") != "private" || at(res, "result", "ttlMs") == nil ||
		at(res, "result", "capabilities", "tools") == nil || at(res, "result", "instructions") == nil {
		t.Fatalf("server/discover: %d %v", status, res)
	}
	res, status = s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+meta+`}}`, "MCP-Protocol-Version", mcpModern, "Mcp-Method", "tools/list")
	if status != 200 || at(res, "result", "resultType") != "complete" || at(res, "result", "cacheScope") != "private" || toolNames(res) == "" {
		t.Fatalf("tools/list: %d %v", status, res)
	}
	if res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+meta+`}}`, "Mcp-Method", "tools/call"); status != 400 || at(res, "error", "code") != float64(rpcHeaderMismatch) {
		t.Fatalf("a header that disagrees with the body: %d %v", status, res)
	}
	if res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{`+meta+`}}`, "MCP-Protocol-Version", "2025-06-18"); status != 400 || at(res, "error", "code") != float64(rpcHeaderMismatch) {
		t.Fatalf("a version header that disagrees with the body: %d %v", status, res)
	}
	if res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2027-01-01"}}}`); status != 400 || at(res, "error", "code") != float64(rpcBadVersion) || at(res, "error", "data", "supported") == nil {
		t.Fatalf("a version not spoken: %d %v", status, res)
	}
	if res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"ping","params":{`+meta+`}}`); status != 404 || at(res, "error", "code") != float64(rpcNoMethod) {
		t.Fatalf("ping is gone in the newer revision: %d %v", status, res)
	}
	// A tool call there: the name also travels in a header, wrapped when it is not ASCII.
	callBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"list_briefs","arguments":{},` + meta + `}}`
	res, status = s.rpc(tok, callBody, "MCP-Protocol-Version", mcpModern, "Mcp-Method", "tools/call", "Mcp-Name", "=?base64?"+base64.StdEncoding.EncodeToString([]byte("list_briefs"))+"?=")
	if status != 200 || at(res, "result", "resultType") != "complete" || at(res, "result", "isError") != false || at(res, "result", "structuredContent", "briefs") == nil {
		t.Fatalf("a tool call: %d %v", status, res)
	}
	if res, status := s.rpc(tok, callBody, "Mcp-Name", "create_brief"); status != 400 || at(res, "error", "code") != float64(rpcHeaderMismatch) {
		t.Fatalf("a tool name header that disagrees: %d %v", status, res)
	}

	// A page on another site that got hold of a token still may not use it.
	if _, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Origin", "https://evil.example"); status != 403 {
		t.Fatalf("another origin: %d", status)
	}
	if _, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"ping"}`, "Origin", "http://hub.example"); status != 200 {
		t.Fatalf("the same origin: %d", status)
	}
	// No stream to listen to, no session to end.
	for _, method := range []string{"GET", "DELETE"} {
		if rec := s.agent(tok, method, "/mcp", nil); rec.Code != 405 || rec.Header().Get("Allow") != "POST" {
			t.Fatalf("%s /mcp: %d", method, rec.Code)
		}
	}
}

func TestMCPTools(t *testing.T) {
	s := newHub(t)
	muse, reader, journal, everything := s.token("muse", "briefs:write"), s.token("reader", "briefs:read"), s.token("journal", "days:read"), s.token("everything", "all")

	// A token is shown the tools its scopes allow, and no others.
	list := func(tok string) string {
		res, _ := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		return toolNames(res)
	}
	const (
		stateTools  = "list_states get_state claim_state release_state set_state state_history"
		metricTools = "list_metrics query_series report_metric list_sources describe_source query_snapshots report_snapshot propose_source enable_source backfill_metric"
		boardTools  = "list_boards get_board preview_widget create_widget update_widget delete_widget update_board"
		adminTools  = "list_devices device_status create_collector_job get_job list_jobs get_config update_config generate_report save_theme"
	)
	for tok, want := range map[string]string{
		muse:       "create_brief update_brief complete_checklist_item archive_brief list_briefs get_brief get_brief_photo upload_attachment search_entries",
		reader:     "list_briefs get_brief get_brief_photo search_entries",
		journal:    "search_entries get_day get_letter get_effort list_projects get_project list_summaries get_summary get_document_history list_days",
		everything: "create_brief update_brief complete_checklist_item archive_brief list_briefs get_brief get_brief_photo upload_attachment search_entries get_day add_note " + stateTools + " " + metricTools + " " + boardTools + " generate_summary draft_roadmap get_letter generate_letter rename_project hide_project get_effort list_projects get_project write_roadmap list_summaries get_summary write_summary get_document_history list_days update_report transfer_state restore_widget delete_board",
		s.token("watcher", "state:read", "metrics:read", "boards:read"): "list_states get_state state_history list_metrics query_series list_sources describe_source query_snapshots list_boards get_board",
		// The hub itself is not part of "all": it is given by name.
		s.token("operator", "admin:write"): adminTools,
		s.token("auditor", "admin:read"):   "list_devices device_status get_job list_jobs get_config",
	} {
		if got := list(tok); got != want {
			t.Errorf("tools:\n got %s\nwant %s", got, want)
		}
	}
	// Each tool says enough for a model that has never heard of Daybook.
	res, _ := s.rpc(everything, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	tools, _ := at(res, "result", "tools").([]any)
	for _, tool := range tools {
		name := at(tool, "name").(string)
		if desc, _ := at(tool, "description").(string); len(desc) < 80 {
			t.Errorf("%s: the description has to say when to use it", name)
		}
		if at(tool, "inputSchema", "type") != "object" || at(tool, "inputSchema", "properties") == nil || at(tool, "title") == "" {
			t.Errorf("%s: needs a title and an object schema", name)
		}
		readOnly := at(tool, "annotations", "readOnlyHint") == true
		reads := name == "state_history" || name == "enable_source" // the second only says whether the user did
		for _, p := range []string{"list_", "get_", "search_", "query_", "describe_", "preview_"} {
			reads = reads || strings.HasPrefix(name, p)
		}
		if readOnly != reads {
			t.Errorf("%s: readOnlyHint is %v", name, readOnly)
		}
		if at(tool, "annotations", "openWorldHint") != false {
			t.Errorf("%s: nothing here reaches outside Daybook", name)
		}
		// What takes something away says so, and can be asked first what it would do.
		takes := strings.HasPrefix(name, "delete_") || strings.HasPrefix(name, "release_")
		if (at(tool, "annotations", "destructiveHint") == true) != takes || (takes && at(tool, "inputSchema", "properties", "dry_run") == nil) {
			t.Errorf("%s: destructiveHint and dry_run go with taking something away", name)
		}
	}
	raw, _ := json.Marshal(tools)
	for _, never := range []string{"shell", "exec", "command", "run_", "eval"} {
		if strings.Contains(strings.ToLower(string(raw)), `"name":"`+never) {
			t.Errorf("no tool runs commands: %s", never)
		}
	}

	// The returns pack: three labels, a deadline, a checklist.
	var labels []string
	for i, name := range []string{"label-1.pdf", "label-2.pdf"} {
		var args map[string]any
		if i == 0 {
			args = map[string]any{"name": name, "content_base64": base64.StdEncoding.EncodeToString([]byte("%PDF-1.4 one"))}
		} else {
			args = map[string]any{"name": name, "text": "%PDF-1.4 two", "mime": "application/pdf"}
		}
		out, failed := s.call(muse, "upload_attachment", args)
		id, _ := at(out, "attachment", "id").(string)
		if failed || id == "" || at(out, "attachment", "mime") != "application/pdf" {
			t.Fatalf("upload %s: %v", name, out)
		}
		labels = append(labels, id)
	}
	out, failed := s.call(muse, "create_brief", map[string]any{
		"title":     "退货：三件外套",
		"sections":  []map[string]any{{"heading": "步骤", "body_md": "1. 打印三张退货标签\n2. 装箱\n3. 送到 UPS"}, {"heading": "Show at the counter", "body_md": "Three returns, labels attached.", "display_mode": "show_to_staff"}},
		"checklist": []string{"打印", "装箱", "投递"}, "attachments": labels, "deadline": "2027-01-03T23:59:59-08:00", "tags": []string{"returns"},
		"idempotency_key": "returns-2026-12-24",
	})
	id, _ := at(out, "brief", "id").(string)
	if failed || out["created"] != true || at(out, "brief", "url") != "http://hub.example/brief/"+id || at(out, "brief", "source_agent") != "muse" ||
		at(out, "brief", "checklist", 2, "id") != "c3" || at(out, "brief", "attachments", 1, "name") != "label-2.pdf" {
		t.Fatalf("create_brief: %v", out)
	}
	if again, _ := s.call(muse, "create_brief", map[string]any{"title": "退货：三件外套", "checklist": []string{"打印"}, "idempotency_key": "returns-2026-12-24"}); again["created"] != false || at(again, "brief", "id") != id {
		t.Fatalf("a retried create_brief files nothing new: %v", again)
	}
	// The third label is too large to pass through the model: it gets an
	// address to send the bytes to, good for one use.
	out, _ = s.call(muse, "upload_attachment", map[string]any{"name": "label-3.pdf", "brief_id": id})
	uploadURL, _ := out["upload_url"].(string)
	path, ok := strings.CutPrefix(uploadURL, "http://hub.example")
	if !ok || !strings.HasPrefix(path, uploadPrefix) || out["method"] != "PUT" {
		t.Fatalf("an upload address: %v", out)
	}
	put := s.agent("", "PUT", path, []byte("%PDF-1.4 three"))
	if put.Code != 200 || at(decode(t, put), "attachment", "name") != "label-3.pdf" {
		t.Fatalf("the address takes the file without a token: %d %s", put.Code, put.Body)
	}
	if again := s.agent("", "PUT", path, []byte("again")); again.Code != 404 {
		t.Fatalf("and only once: %d", again.Code)
	}
	if rec := s.agent("", "PUT", uploadPrefix+"up_made_up", []byte("x")); rec.Code != 404 {
		t.Fatalf("a made-up address takes nothing: %d", rec.Code)
	}
	got, _ := s.call(reader, "get_brief", map[string]any{"brief_id": id})
	if files, _ := at(got, "brief", "attachments").([]any); len(files) != 3 || at(got, "brief", "deadline") == nil {
		t.Fatalf("three labels and a deadline: %v", got)
	}

	// A mistake in the arguments is told to the model as the tool's result,
	// so that it can correct itself; it is not a protocol error.
	for tool, args := range map[string]any{
		"create_brief":            map[string]any{"title": "Nothing in it"},
		"get_brief":               map[string]any{"brief_id": "brief_000000000000"},
		"complete_checklist_item": map[string]any{"brief_id": id, "item_id": "c9"},
		"archive_brief":           map[string]any{"brief_id": id, "outcome": "deleted"},
		"upload_attachment":       map[string]any{"name": "x.bin", "content_base64": "not base64!"},
	} {
		if out, failed := s.call(muse, tool, args); !failed || out["text"] == "" {
			t.Errorf("%s with bad arguments: %v", tool, out)
		}
	}
	// A tool that is not there, or not this token's, is.
	for tok, tool := range map[string]string{muse: "run_shell", reader: "create_brief", journal: "get_brief"} {
		res, status := s.rpc(tok, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":{}}}`)
		if status != 200 || at(res, "error", "code") != float64(rpcInvalidParams) {
			t.Errorf("%s: %d %v", tool, status, res)
		}
	}
	if len(listBriefs("all")) != 1 {
		t.Fatal("none of that filed anything")
	}

	// The user ticked two on the page; the agent ticks the last on their word
	// and puts the brief away.
	_, _ = checkItem(id, "c1", true, byYou)
	_, _ = checkItem(id, "c2", true, byYou)
	if out, failed := s.call(muse, "complete_checklist_item", map[string]any{"brief_id": id, "item_id": "c3"}); failed || at(out, "brief", "checklist", 2, "done") != true || at(out, "brief", "checklist", 0, "done") != true {
		t.Fatalf("complete_checklist_item: %v", out)
	}
	if out, failed := s.call(muse, "update_brief", map[string]any{"brief_id": id, "add_checklist": []string{"确认退款到账"}, "if_version": 1}); !failed || !strings.Contains(out["text"].(string), "version") {
		t.Fatalf("update_brief on a version long gone tells the model to read again: %v", out)
	}
	if out, failed := s.call(muse, "update_brief", map[string]any{"brief_id": id, "add_checklist": []string{"确认退款到账"}}); failed || at(out, "brief", "checklist", 3, "id") != "c4" || at(out, "brief", "checklist", 0, "done") != true {
		t.Fatalf("update_brief: %v", out)
	}
	if out, failed := s.call(muse, "archive_brief", map[string]any{"brief_id": id, "outcome": "done"}); failed || at(out, "brief", "status") != briefDone {
		t.Fatalf("archive_brief: %v", out)
	}
	if out, _ := s.call(reader, "list_briefs", map[string]any{}); len(out["briefs"].([]any)) != 0 {
		t.Fatalf("the inbox is empty: %v", out)
	}
	if out, _ := s.call(reader, "list_briefs", map[string]any{"status": "done"}); at(out, "briefs", 0, "id") != id || at(out, "briefs", 0, "url") == nil {
		t.Fatalf("it is with the finished ones: %v", out)
	}
	// Weeks later: "the returns label".
	found, _ := s.call(reader, "search_entries", map[string]any{"query": "退货标签"})
	if at(found, "briefs", 0, "id") != id || at(found, "briefs", 0, "url") != "http://hub.example/brief/"+id || found["days"] != nil {
		t.Fatalf("search finds it, and a token without the days is not shown them: %v", found)
	}

	// The days are a different scope.
	today := time.Now().Format(dateFmt)
	_ = os.MkdirAll(filepath.Dir(reportPath(today)), 0o755)
	_ = os.WriteFile(reportPath(today), []byte("# "+today+"\n\n- Sent the jackets back; 退货标签 printed at the library.\n"), 0o644)
	day, _ := s.call(journal, "get_day", map[string]any{})
	if day["date"] != today || day["has_report"] != true || !strings.Contains(day["report_md"].(string), "library") || day["briefs"] != nil {
		t.Fatalf("get_day: %v", day)
	}
	if day, _ := s.call(everything, "get_day", map[string]any{"date": "today"}); at(day, "briefs", 0, "id") != id {
		t.Fatalf("with both scopes the day lists the brief finished on it: %v", day["briefs"])
	}
	if found, _ := s.call(journal, "search_entries", map[string]any{"query": "退货标签"}); at(found, "days", 0, "date") != today || found["briefs"] != nil {
		t.Fatalf("a journal token searches the days only: %v", found)
	}
	note, failed := s.call(everything, "add_note", map[string]any{"text": "Dropped the box at UPS", "idempotency_key": "n1"})
	if failed || note["added"] != true || note["date"] != today {
		t.Fatalf("add_note: %v", note)
	}
	if again, _ := s.call(everything, "add_note", map[string]any{"text": "Dropped the box at UPS", "idempotency_key": "n1"}); again["added"] != false || again["note_id"] != note["note_id"] {
		t.Fatalf("a retried add_note adds nothing: %v", again)
	}
	if notes := dayNotes(loadConfig(), today); len(notes) != 1 {
		t.Fatalf("one note: %+v", notes)
	}

	// Everything the agents wrote is in the audit log under their names.
	seen := map[string]int{}
	for _, e := range recentAudit(100) {
		seen[e.Actor+" "+e.Action]++
	}
	for _, want := range []string{"agent:muse brief.created", "agent:muse brief.checked", "agent:muse brief.updated", "agent:muse brief.done", "agent:muse attachment.upload", "agent:everything note.add"} {
		if seen[want] == 0 {
			t.Errorf("the audit log lacks %q: %v", want, seen)
		}
	}
}

func TestBriefCommands(t *testing.T) {
	cfg := sandbox(t)
	_ = saveConfig(cfg)
	run := func(argv ...string) (any, string, error) {
		t.Helper()
		cmd, rest := findCmd(commands(), argv)
		if cmd == nil {
			t.Fatalf("no command for %v", argv)
		}
		ctx, err := parse(cmd, rest)
		if err != nil {
			return nil, "", err
		}
		return cmd.Run(ctx)
	}
	label := filepath.Join(t.TempDir(), "label.pdf")
	_ = os.WriteFile(label, []byte("%PDF-1.4"), 0o644)

	res, text, err := run("brief", "add", "--title", "CX-50 parts", "--section", "Shopping::- cabin filter CAF15049P\n- CR2032",
		"--show", "For the shop::I need a **cabin air filter** for a 2024 Mazda CX-50.", "--check", "Buy the filter", "--check", "Change the key battery",
		"--attach", label, "--deadline", "2027-01-03", "--tag", "car", "--key", "cli-1")
	if err != nil {
		t.Fatal(err)
	}
	b := at(mustJSON(t, res), "brief")
	id, _ := at(b, "id").(string)
	if at(b, "sections", 1, "display_mode") != showToStaff || at(b, "attachments", 0, "name") != "label.pdf" || at(b, "checklist", 1, "id") != "c2" || !strings.Contains(text, "/brief/"+id) {
		t.Fatalf("brief add: %v\n%s", b, text)
	}
	if _, text, err := run("brief", "add", "--title", "CX-50 parts", "--check", "x", "--attach", label, "--key", "cli-1"); err != nil || !strings.Contains(text, "Already filed") {
		t.Fatalf("a repeated command files nothing: %q %v", text, err)
	}
	if files, _ := filepath.Glob(filepath.Join(homeDir(), "attachments", "*")); len(files) != 1 {
		t.Fatalf("and uploads nothing a second time: %v", files)
	}
	// The same from a file, as an agent with a lot to say would write it.
	spec := filepath.Join(t.TempDir(), "brief.json")
	_ = os.WriteFile(spec, []byte(`{"title": "Kyoto", "date_range": ["2027-03-01", "2027-03-04"], "sections": [{"heading": "Flights", "body_md": "NH 7, 11:05"}]}`), 0o644)
	if _, _, err := run("brief", "add", "--file", spec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := run("brief", "add", "--check", "No title"); err == nil {
		t.Fatal("a brief needs a title")
	}

	if _, text, _ := run("brief", "list"); !strings.Contains(text, "CX-50 parts") || !strings.Contains(text, "0/2") || !strings.Contains(text, "Kyoto") {
		t.Fatalf("brief list:\n%s", text)
	}
	if _, text, err := run("brief", "check", id, "1"); err != nil || !strings.Contains(text, "1 of 2") {
		t.Fatalf("brief check: %q %v", text, err)
	}
	if _, text, _ := run("brief", "show", id); !strings.Contains(text, "[x] Buy the filter") || !strings.Contains(text, "cabin air filter") || !strings.Contains(text, "label.pdf") {
		t.Fatalf("brief show:\n%s", text)
	}
	if _, _, err := run("brief", "status", id, "done"); err != nil {
		t.Fatal(err)
	}
	if _, text, _ := run("brief", "list"); strings.Contains(text, "CX-50") {
		t.Fatalf("a finished brief left the inbox:\n%s", text)
	}
	if _, text, _ := run("brief", "list", "--status", "done"); !strings.Contains(text, "CX-50") {
		t.Fatalf("and is listed as done:\n%s", text)
	}
	if _, text, _ := run("search", "caf15049p"); !strings.Contains(text, "CX-50 parts") {
		t.Fatalf("search finds it by the part number:\n%s", text)
	}
	if _, _, err := run("brief", "show", "brief_000000000000"); err == nil {
		t.Fatal("an unknown brief is an error")
	}
	if _, _, err := run("audit"); err != nil {
		t.Fatal(err)
	}
}

func mustJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// The page is one file. What the briefs need from it is checked here as far
// as it can be without a browser.
func TestPageKnowsBriefs(t *testing.T) {
	page := string(indexHTML)
	for _, want := range []string{`id="nav-inbox"`, `id="show"`, `id="offline"`, "function openBrief", "function openInbox", "function showSection",
		"/sw.js", "data-act=\"brief-check\"", "data-act=\"token-add\""} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	// Every route the service worker treats as the page is one the server serves as the page.
	sw := string(serviceWorkerJS)
	for _, name := range []string{"day", "project", "review", "brief", "status", "settings", "search", "analysis", "inbox"} {
		if !strings.Contains(sw, name) {
			t.Errorf("the service worker does not know the page address /%s", name)
		}
	}
	s := newHub(t)
	if rec := s.page("GET", "/sw.js", nil); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("the service worker is served as a script: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, path := range []string{"/inbox", "/brief/brief_0123456789ab"} {
		if rec := s.page("GET", path, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "<title>") {
			t.Fatalf("%s serves the page: %d", path, rec.Code)
		}
	}
}
