package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The contract of what came after briefs: shared state, metric sources and
// their snapshots, boards and widgets, devices and their jobs, and the ways
// in besides this computer. docs/hub.md says the same in words.

func f64(v float64) *float64 { return &v }

// hidden says a tool is not there for this token: asking for it is answered
// as for a tool that does not exist.
func (s *hub) hidden(token, tool string, args any) bool {
	s.t.Helper()
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": args}})
	res, _ := s.rpc(token, string(raw), "MCP-Protocol-Version", "2025-06-18")
	return res["error"] != nil && res["result"] == nil
}

// ---- state ----

func TestStateClaims(t *testing.T) {
	s := newHub(t)
	cli := stateWho{by: byCLI, device: "devbox"}

	// Free until claimed; a claim names its holder and is told to everyone.
	e, already, err := claimState("shared-sequence", "Q", StateInput{By: "project-x", Note: ptr("load test")}, cli)
	if err != nil || already || e.ClaimedBy != "project-x" || e.Version != 1 || e.Device != "devbox" {
		t.Fatalf("claim: %+v %v %v", e, already, err)
	}
	// Somebody else is refused, and told who has it.
	_, _, err = claimState("shared-sequence", "Q", StateInput{By: "project-y"}, cli)
	ce, _ := err.(*CLIError)
	if ce == nil || ce.HTTP != 409 || !strings.Contains(ce.Msg, "project-x") || !strings.Contains(ce.Msg, "load test") {
		t.Fatalf("a second holder must be refused with the first one's name: %v", err)
	}
	// The same holder again keeps it: a retry does no harm.
	if _, already, err := claimState("shared-sequence", "Q", StateInput{By: "project-x"}, cli); err != nil || !already {
		t.Fatalf("claiming again as the holder: %v %v", already, err)
	}
	// Setting a value does not take or break the claim.
	e, err = setState("shared-sequence", "Q", StateInput{Value: json.RawMessage(`{"run": 7}`)}, cli)
	if err != nil || e.ClaimedBy != "project-x" || string(e.Value) != `{"run": 7}` {
		t.Fatalf("set keeps the claim: %+v %v", e, err)
	}
	// A stale writer is told so.
	if _, err := setState("shared-sequence", "Q", StateInput{Value: json.RawMessage(`1`), IfVersion: 1}, cli); err == nil {
		t.Fatal("a write against an old version must be refused")
	}
	// Only the holder's claim is released; force is the user's.
	if _, err := releaseState("shared-sequence", "Q", StateInput{By: "project-y"}, cli); err == nil {
		t.Fatal("another's claim must not be released")
	}
	if _, err := releaseState("shared-sequence", "Q", StateInput{}, cli); err == nil {
		t.Fatal("a release names whose claim it is")
	}
	e, err = releaseState("shared-sequence", "Q", StateInput{By: "project-x"}, cli)
	if err != nil || e.held() {
		t.Fatalf("release: %+v %v", e, err)
	}
	// Free again: the other project gets it now, and the history is whole.
	if _, _, err := claimState("shared-sequence", "Q", StateInput{By: "project-y"}, cli); err != nil {
		t.Fatal(err)
	}
	if e, err = transferState("shared-sequence", "Q", StateInput{By: "project-y", To: "project-z"}, cli); err != nil || e.ClaimedBy != "project-z" {
		t.Fatalf("transfer: %+v %v", e, err)
	}
	hist, _ := stateHistory("shared-sequence", "Q", 0)
	var actions []string
	for i := len(hist) - 1; i >= 0; i-- {
		actions = append(actions, hist[i].Action+":"+hist[i].Holder)
	}
	if got := strings.Join(actions, " "); got != "claim:project-x claim:project-x set:project-x release: claim:project-y transfer:project-z" {
		t.Fatalf("history: %s", got)
	}

	// A claim with a time limit lets go by itself.
	if _, _, err := claimState("ports", "8080", StateInput{By: "a", Minutes: 1}, cli); err != nil {
		t.Fatal(err)
	}
	path, _, _ := statePaths("ports", "8080")
	var raw StateEntry
	readJSONFile(path, &raw)
	raw.Expires = time.Now().Add(-time.Second)
	_ = writeJSON(path, raw)
	if e, _ := getState("ports", "8080"); e.held() || e.ClaimedBy != "" {
		t.Fatalf("a claim that ran out is not shown: %+v", e)
	}
	if _, _, err := claimState("ports", "8080", StateInput{By: "b"}, cli); err != nil {
		t.Fatalf("a claim that ran out can be taken: %v", err)
	}

	// Names are plain: nothing that could leave the folder.
	for _, bad := range []string{"../etc/passwd", "a/b/c", "/x", "a/", "a b/c"} {
		if _, _, err := splitState(bad); err == nil {
			t.Errorf("%q must not be a state's name", bad)
		}
	}

	// Many at once: exactly one gets it.
	var wg sync.WaitGroup
	won := make(chan string, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			who := fmt.Sprintf("p%d", i)
			if _, _, err := claimState("slots", "one", StateInput{By: who}, cli); err == nil {
				won <- who
			}
		}(i)
	}
	wg.Wait()
	close(won)
	if n := len(won); n != 1 {
		t.Fatalf("%d of 20 concurrent claims succeeded; exactly one may", n)
	}

	// Over HTTP: a reader may look and not take; a refusal carries the holder.
	reader, writer := s.token("reader", "state:read"), s.token("writer", "state:write")
	if rec := s.agent(reader, "GET", "/api/state/slots/one", nil); rec.Code != 200 {
		t.Fatalf("read: %d", rec.Code)
	}
	if rec := s.agent(reader, "POST", "/api/state/slots/two/claim", map[string]any{"by": "x"}); rec.Code != 403 {
		t.Fatalf("a read token claimed: %d", rec.Code)
	}
	rec := s.agent(writer, "POST", "/api/state/slots/one/claim", map[string]any{"by": "late"})
	if body := decode(t, rec); rec.Code != 409 || at(body, "state", "claimed_by") == nil || at(body, "state", "claimed_by") == "late" {
		t.Fatalf("conflict over HTTP: %d %v", rec.Code, body)
	}
	// A token cannot force a release, whatever it sends.
	holder := decode(t, s.agent(reader, "GET", "/api/state/slots/one", nil))
	if rec := s.agent(writer, "POST", "/api/state/slots/one/release", map[string]any{"by": "late", "force": true}); rec.Code != 409 {
		t.Fatalf("a token forced a release: %d", rec.Code)
	}
	if after := decode(t, s.agent(reader, "GET", "/api/state/slots/one", nil)); at(after, "state", "claimed_by") != at(holder, "state", "claimed_by") {
		t.Fatal("the claim changed hands")
	}
	// Removing a state is the page's.
	if rec := s.agent(writer, "DELETE", "/api/state/slots/one", nil); rec.Code != 403 {
		t.Fatalf("a token removed a state: %d", rec.Code)
	}

	// Over MCP a refused claim is an answer, not an error: the model reads who has it.
	out, failed := s.call(writer, "claim_state", map[string]any{"name": "slots/one", "by": "muse"})
	if failed || out["claimed"] != false || out["held_by"] == "" || out["held_by"] == "muse" {
		t.Fatalf("claim_state on a held state: %v", out)
	}
	out, failed = s.call(writer, "claim_state", map[string]any{"name": "slots/three", "by": "muse", "note": "trying"})
	if failed || out["claimed"] != true {
		t.Fatalf("claim_state: %v", out)
	}
	if out, _ := s.call(writer, "release_state", map[string]any{"name": "slots/three", "by": "muse", "dry_run": true}); out["would_release"] != true {
		t.Fatalf("dry run: %v", out)
	}
	if e, _ := getState("slots", "three"); !e.held() {
		t.Fatal("a dry run released the claim")
	}
	if out, failed := s.call(writer, "release_state", map[string]any{"name": "slots/three", "by": "muse"}); failed || out["released"] != true {
		t.Fatalf("release_state: %v", out)
	}
	found := false
	for _, a := range recentAudit(50) {
		found = found || (a.Actor == "agent:writer" && a.Action == "state.claim" && a.Target == "slots/three")
	}
	if !found {
		t.Fatal("an agent's claim is in the audit log")
	}
}

// ---- recipes ----

func TestJSONPathAndNumbers(t *testing.T) {
	var doc any
	_ = json.Unmarshal([]byte(`{"data": {"dau": 12345, "cvr": "4.8%", "odd key": 7},
		"rows": [{"name": "dau", "value": 10, "n": 1}, {"name": "wau", "value": 70, "n": 2}, {"name": "mau", "value": 300, "n": 3}], "empty": []}`), &doc)
	for path, want := range map[string]float64{
		"$.data.dau": 12345, "data.dau": 12345, `$.data["odd key"]`: 7, "$.rows[0].value": 10, "$.rows[-1].value": 300,
		"$.rows[name=wau].value": 70, "$.rows[*].n | sum": 6, "$.rows | count": 3, "$.rows[*].value | max": 300, "$.rows[*].value | avg": 380.0 / 3,
		"$.data.cvr": 4.8, "$.rows[*].value | first": 10, "$.empty | count": 0,
	} {
		got, err := jsonPath(doc, path, false)
		n, ok := asNumber(got)
		if err != nil || !ok || n != want {
			t.Errorf("%s = %v (%v), want %v", path, got, err, want)
		}
	}
	// A path that leads nowhere says what is there instead, so it can be repaired.
	if _, err := jsonPath(doc, "$.data.users", false); err == nil || !strings.Contains(err.Error(), "cvr, dau") {
		t.Errorf("a miss should list the keys: %v", err)
	}
	for _, bad := range []string{"$.rows[", "$..x", "$.rows[abc]", "$.rows[*].n | median", "$.rows[]"} {
		if _, err := jsonPath(doc, bad, true); err == nil {
			t.Errorf("%q should not be a path", bad)
		}
	}
	if _, err := jsonPath(doc, "$.rows[*].n", false); err == nil {
		t.Error("several values without a way to make them one")
	}
	for in, want := range map[string]float64{"12,345": 12345, " 4.8% ": 4.8, "$1.2k": 1200, "3.4M": 3.4e6, "1.2万": 12000, "-7": -7, "+3": 3} {
		if got, _, ok := parseNumber(in); !ok || got != want {
			t.Errorf("parseNumber(%q) = %v, %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "abc", "1.2.3", "NaN"} {
		if _, _, ok := parseNumber(bad); ok {
			t.Errorf("%q is not a number", bad)
		}
	}
}

func TestRecipeRules(t *testing.T) {
	sandbox(t)
	ok := Recipe{Endpoint: "https://stats.example.com/api?site=a", Headers: map[string]string{"Authorization": "Bearer {env:DAYBOOK_STATS_TOKEN}", "Accept": "application/json"},
		Extract: []Extract{{Label: "DAU", Path: "$.dau"}}}
	rc, err := cleanRecipe("url_json", ok)
	if err != nil || rc.Method != "GET" || rc.Extract[0].Metric != "dau" || strings.Join(rc.secretNames(), ",") != "DAYBOOK_STATS_TOKEN" {
		t.Fatalf("a plain recipe: %+v %v", rc, err)
	}
	if rc, err := cleanRecipe("url_json", Recipe{Endpoint: "https://x.example/a", Headers: map[string]string{"X-Api-Key": "env:STATS_KEY"}, Extract: ok.Extract}); err != nil || rc.Headers["X-Api-Key"] != "{env:STATS_KEY}" {
		t.Fatalf("the short form of a secret: %+v %v", rc, err)
	}
	for name, bad := range map[string]Recipe{
		"a credential written out":     {Endpoint: "https://x.example/a", Headers: map[string]string{"Authorization": "Bearer abc123"}, Extract: ok.Extract},
		"a cookie written out":         {Endpoint: "https://x.example/a", Headers: map[string]string{"Cookie": "sid=1"}, Extract: ok.Extract},
		"a password in the address":    {Endpoint: "https://me:pw@x.example/a", Extract: ok.Extract},
		"a file address":               {Endpoint: "file:///etc/passwd", Extract: ok.Extract},
		"no numbers":                   {Endpoint: "https://x.example/a"},
		"path and regex":               {Endpoint: "https://x.example/a", Extract: []Extract{{Label: "a", Path: "$.a", Regex: "a"}}},
		"a regex that does not parse":  {Endpoint: "https://x.example/a", Extract: []Extract{{Label: "a", Regex: "("}}},
		"the same label twice":         {Endpoint: "https://x.example/a", Extract: []Extract{{Label: "a", Path: "$.a"}, {Label: "A", Path: "$.b"}}},
		"a Host header":                {Endpoint: "https://x.example/a", Headers: map[string]string{"Host": "internal"}, Extract: ok.Extract},
		"a header that splits":         {Endpoint: "https://x.example/a", Headers: map[string]string{"X-A": "b\r\nX-C: d"}, Extract: ok.Extract},
		"a secret with a strange name": {Endpoint: "https://x.example/a?k={env:not a name}", Extract: ok.Extract},
		"a body on GET":                {Endpoint: "https://x.example/a", Body: "{}", Extract: ok.Extract},
	} {
		if _, err := cleanRecipe("url_json", bad); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	// A command source names a command, it never is one.
	for _, bad := range []Recipe{{Command: "rm -rf ~", Extract: []Extract{{Label: "n", Regex: `\d+`}}}, {Command: "signups", Args: []string{"--output=/etc/x"}, Extract: []Extract{{Label: "n", Regex: `\d+`}}},
		{Command: "signups", Args: []string{"a; rm -rf ~"}, Extract: []Extract{{Label: "n", Regex: `\d+`}}}, {Command: "signups", Args: []string{"$(id)"}, Extract: []Extract{{Label: "n", Regex: `\d+`}}}} {
		if _, err := cleanRecipe("command", bad); err == nil {
			t.Errorf("%+v must be refused", bad)
		}
	}
	cfg := loadConfig()
	cfg.MetricCmds = []string{`count=printf '{"n": 41}'`, `echo=printf '%s'`}
	if out, err := runMetricCmd(cfg, Recipe{Command: "count"}); err != nil || strings.TrimSpace(string(out)) != `{"n": 41}` {
		t.Fatalf("an approved command: %q %v", out, err)
	}
	// Arguments arrive as words, never as shell.
	if out, err := runMetricCmd(cfg, Recipe{Command: "echo", Args: []string{"a=b"}}); err != nil || string(out) != "a=b" {
		t.Fatalf("an argument: %q %v", out, err)
	}
	if _, err := runMetricCmd(cfg, Recipe{Command: "other"}); err == nil {
		t.Fatal("a command that was not approved must not run")
	}

	// Schedules and when they fall due.
	now := time.Date(2026, 12, 24, 9, 30, 0, 0, time.Local)
	for spec, want := range map[string]time.Time{
		"daily 08:00": time.Date(2026, 12, 24, 8, 0, 0, 0, time.Local), "daily 10:00": time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local),
		"hourly": time.Date(2026, 12, 24, 9, 0, 0, 0, time.Local), "manual": {},
	} {
		sc, err := parseSchedule(spec)
		if err != nil || !sc.lastDue(now).Equal(want) {
			t.Errorf("%s: due %v (%v), want %v", spec, sc.lastDue(now), err, want)
		}
	}
	if sc, err := parseSchedule("daily 08:00 America/Los_Angeles"); err != nil || sc.loc == nil {
		t.Errorf("a schedule with a time zone: %v", err)
	}
	for _, bad := range []string{"", "weekly", "daily 25:00", "daily 08:00 Mars/Olympus", "hourly 5"} {
		if _, err := parseSchedule(bad); err == nil {
			t.Errorf("%q is not a schedule", bad)
		}
	}
}

func TestFetchStaysOutside(t *testing.T) {
	sandbox(t)
	// What the hub may connect to by itself: the public internet, nothing else.
	for ip, public := range map[string]bool{
		"93.184.216.34": true, "2606:2800:220:1:248:1893:25c8:1946": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.9": false, "192.168.1.10": false, "169.254.169.254": false, "100.64.0.1": false,
		"0.0.0.0": false, "::1": false, "fe80::1": false, "fd12:3456::1": false, "::ffff:10.0.0.1": false, "::ffff:127.0.0.1": false,
		"64:ff9b::a00:1": false, "224.0.0.1": false, "100.100.100.200": false,
	} {
		if got := checkAddr(net.ParseIP(ip), false) == nil; got != public {
			t.Errorf("%s: allowed %v, want %v", ip, got, public)
		}
	}
	// A device reads inside its own network; where credentials are handed out, never.
	if err := checkAddr(net.ParseIP("10.1.2.3"), true); err != nil {
		t.Errorf("a device may read its own network: %v", err)
	}
	for _, ip := range []string{"169.254.169.254", "fe80::1", "100.100.100.200"} {
		if err := checkAddr(net.ParseIP(ip), true); err == nil {
			t.Errorf("%s must never be read", ip)
		}
	}

	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/hop" {
			http.Redirect(w, r, "http://localhost:"+strings.Split(r.Host, ":")[1]+"/data", http.StatusFound)
			return
		}
		fmt.Fprintf(w, `{"dau": 12345, "auth": %q}`, r.Header.Get("Authorization"))
	}))
	defer target.Close()
	rc := Recipe{Endpoint: target.URL + "/data", Extract: []Extract{{Label: "DAU", Path: "$.dau"}}}
	// The hub does not reach its own machine, by address or by name.
	if _, err := fetchRecipe(rc, false); err == nil || !strings.Contains(err.Error(), "private network") || hits != 0 {
		t.Fatalf("a loopback address was fetched: %v (%d requests)", err, hits)
	}
	if _, err := fetchRecipe(Recipe{Endpoint: strings.Replace(target.URL, "127.0.0.1", "localhost", 1) + "/data"}, false); err == nil || hits != 0 {
		t.Fatalf("localhost was fetched: %v", err)
	}
	// With the user's leave, or on a device, it does.
	if raw, err := fetchRecipe(rc, true); err != nil || !strings.Contains(string(raw), "12345") {
		t.Fatalf("an allowed fetch: %s %v", raw, err)
	}
	// A secret is filled in from this machine, and missing ones are named.
	rc.Headers = map[string]string{"Authorization": "Bearer {env:STATS_TOKEN}"}
	if _, err := fetchRecipe(rc, true); err == nil || !strings.Contains(err.Error(), "STATS_TOKEN") {
		t.Fatalf("a missing secret: %v", err)
	}
	if err := saveSecrets(map[string]string{"STATS_TOKEN": "s3cret"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(secretsPath()); st == nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("secrets are for their owner alone: %v", st.Mode())
	}
	if raw, err := fetchRecipe(rc, true); err != nil || !strings.Contains(string(raw), "Bearer s3cret") {
		t.Fatalf("a secret in a header: %s %v", raw, err)
	}
	// A request that carries a secret does not follow to another host.
	rc.Endpoint = target.URL + "/hop"
	if _, err := fetchRecipe(rc, true); err == nil || !strings.Contains(err.Error(), "another host") {
		t.Fatalf("a secret followed a redirect: %v", err)
	}
	// Only names starting DAYBOOK_ are taken from the environment.
	t.Setenv("HOME_SECRET", "x")
	t.Setenv("DAYBOOK_FROM_ENV", "y")
	if _, ok := secretValue("HOME_SECRET"); ok {
		t.Fatal("an arbitrary environment variable was readable as a secret")
	}
	if v, ok := secretValue("DAYBOOK_FROM_ENV"); !ok || v != "y" {
		t.Fatal("a DAYBOOK_ variable is a secret's value")
	}
}

// ---- sources, snapshots, series ----

func TestSourceLifecycle(t *testing.T) {
	s := newHub(t)
	answer := `{"data": {"dau": 12345, "cvr": 4.8, "signups": 87}}`
	status := 200
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer board.Close()
	agent := s.token("muse", "metrics:write")

	// An agent proposes a source. It is saved switched off, and tried only if
	// that is harmless: this one is on the hub's own machine, so it is not.
	out, failed := s.call(agent, "propose_source", map[string]any{
		"name": "Project A dashboard", "project": "project-a", "kind": "url_json", "schedule": "daily 08:00", "source_url": "https://stats.example.com/a",
		"recipe":  map[string]any{"endpoint": board.URL + "/api", "extract": []map[string]any{{"label": "DAU", "path": "$.data.dau"}, {"label": "Conversion", "path": "$.data.cvr", "unit": "%"}, {"label": "Signups", "path": "$.data.signups"}}},
		"privacy": map[string]any{"upload": "raw"},
	})
	id, _ := at(out, "source", "id").(string)
	if failed || out["enabled"] != false || id == "" || out["waits_for_user"] == nil {
		t.Fatalf("propose_source: %v", out)
	}
	if at(out, "trial", "tried") != true || at(out, "trial", "status") != "error" || !strings.Contains(fmt.Sprint(at(out, "trial", "error")), "private network") {
		t.Fatalf("the trial of a source on the hub's own machine: %v", out["trial"])
	}
	src, _ := findMetricSource(id)
	if src.freshness(time.Now()) != "proposed" {
		t.Fatalf("freshness of a proposed source: %s", src.freshness(time.Now()))
	}
	// Nothing runs before the user said yes, and an agent cannot say it.
	if _, _, err := runMetricSource(loadConfig(), src, byDaybook); err == nil {
		t.Fatal("a proposed source ran")
	}
	if out, _ := s.call(agent, "enable_source", map[string]any{"source": id}); out["enabled"] != false {
		t.Fatalf("enable_source enabled it: %v", out)
	}
	if rec := s.agent(agent, "POST", "/api/sources/"+id+"/enable", map[string]any{}); rec.Code != 403 {
		t.Fatalf("a token enabled a source: %d", rec.Code)
	}
	runDueSources(loadConfig(), time.Now())
	time.Sleep(50 * time.Millisecond)
	if src, _ = findMetricSource(id); !src.LastRun.At.IsZero() {
		t.Fatal("the clock ran a source nobody enabled")
	}

	// Yesterday's reading, to compare with.
	if err := changeMetricSources(func(all *[]MetricSource) error { (*all)[0].Enabled, (*all)[0].Private = true, true; return nil }); err != nil {
		t.Fatal(err)
	}
	yesterday := time.Now().AddDate(0, 0, -1)
	if err := storeSnapshot(Snapshot{Source: id, Status: "ok", Captured: yesterday, Stats: []Stat{{Label: "DAU", Value: f64(12000)}, {Label: "Conversion", Value: f64(5), Unit: "%"}}}, byDaybook); err != nil {
		t.Fatal(err)
	}

	// The user enables it on the page; it is read at once.
	rec := s.page("POST", "/api/sources/"+id+"/enable", map[string]any{"private": true})
	if rec.Code != 200 {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	var card SourceCard
	for i := 0; i < 100; i++ {
		src, _ = findMetricSource(id)
		if card = sourceCard(src, time.Now()); card.Snapshot != nil && card.Snapshot.Date == time.Now().Format(dateFmt) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if card.Freshness != "ok" || len(card.Stats) != 3 || card.Stats[0].Value == nil || *card.Stats[0].Value != 12345 {
		t.Fatalf("the first reading: %s %+v (%+v)", card.Freshness, card.Stats, src.LastRun)
	}
	// Today against yesterday.
	if d := card.Stats[0]; d.Previous == nil || *d.Previous != 12000 || *d.Change != 345 || *d.Percent != 2.9 {
		t.Fatalf("the change since yesterday: %+v", d)
	}
	if card.Days != 2 || card.Snapshot.Link != "https://stats.example.com/a" || len(card.Stats[0].Trend) != 2 {
		t.Fatalf("the card: %d days, %+v", card.Days, card.Snapshot)
	}
	// The numbers became points of metrics under the source's project.
	res, err := querySeries(SeriesQuery{Project: "project-a", Metric: "dau", Range: "7d"})
	if err != nil || len(res.Points) != 2 || res.Points[1].Value != 12345 || *res.Summary.Change != 345 {
		t.Fatalf("the series: %+v %v", res, err)
	}

	// The dashboard breaks. Yesterday's numbers stay; the card says it failed.
	status = 500
	if _, _, err := runMetricSource(loadConfig(), src, byDaybook); err != nil {
		t.Fatal(err)
	}
	src, _ = findMetricSource(id)
	card = sourceCard(src, time.Now())
	if card.Freshness != "error" || !strings.Contains(src.LastRun.Error, "500") || card.Snapshot == nil || *card.Stats[0].Value != 12345 {
		t.Fatalf("a failed reading must mark the source and keep the last good numbers: %s %+v", card.Freshness, src.LastRun)
	}
	// It changes its shape. The reading fails and says what is there now.
	status, answer = 200, `{"metrics": {"daily_active": 13000}}`
	_, _, _ = runMetricSource(loadConfig(), src, byDaybook)
	src, _ = findMetricSource(id)
	if src.freshness(time.Now()) != "error" || !strings.Contains(src.LastRun.Error, "metrics") {
		t.Fatalf("a changed shape: %+v", src.LastRun)
	}

	// The agent repairs the recipe. A changed recipe waits for the user again.
	out, failed = s.call(agent, "propose_source", map[string]any{"source_id": id, "recipe": map[string]any{"endpoint": board.URL + "/api", "extract": []map[string]any{{"label": "DAU", "path": "$.metrics.daily_active"}}}})
	if failed || out["enabled"] != false {
		t.Fatalf("a repaired recipe: %v", out)
	}
	if src, _ = findMetricSource(id); src.Enabled || src.Private {
		t.Fatal("a recipe an agent changed stayed switched on")
	}
	// A change that does not touch what is read leaves it running.
	_ = changeMetricSources(func(all *[]MetricSource) error { (*all)[0].Enabled = true; return nil })
	if _, err := saveMetricSource(id, SourceInput{Link: ptr("https://stats.example.com/b")}, "agent:muse"); err != nil {
		t.Fatal(err)
	}
	if src, _ = findMetricSource(id); !src.Enabled {
		t.Fatal("changing the link switched the source off")
	}

	// What was kept of old days can be read again for a number nobody asked for then.
	_ = storeSnapshot(Snapshot{Source: id, Status: "ok", Captured: time.Now().AddDate(0, 0, -3), Stats: []Stat{{Label: "DAU", Value: f64(1)}}, Raw: json.RawMessage(`{"data": {"signups": 40}}`)}, byDaybook)
	_ = storeSnapshot(Snapshot{Source: id, Status: "ok", Captured: time.Now().AddDate(0, 0, -2), Stats: []Stat{{Label: "DAU", Value: f64(1)}}, Raw: json.RawMessage(`{"data": {"signups": 55}}`)}, byDaybook)
	out, failed = s.call(agent, "backfill_metric", map[string]any{"source": id, "label": "New signups", "path": "$.data.signups", "metric": "new_signups"})
	if failed || out["stored"] != float64(3) {
		t.Fatalf("backfill: %v", out)
	}
	if res, _ := querySeries(SeriesQuery{Project: "project-a", Metric: "new_signups", Range: "7d"}); len(res.Points) != 3 || res.Points[0].Value != 40 || res.Points[2].Value != 87 {
		t.Fatalf("the backfilled series: %+v", res.Points)
	}

	// Removing a source is the user's; what it read stays.
	if rec := s.agent(agent, "DELETE", "/api/sources/"+id, nil); rec.Code != 403 {
		t.Fatalf("a token removed a source: %d", rec.Code)
	}
	if rec := s.page("DELETE", "/api/sources/"+id, nil); rec.Code != 200 {
		t.Fatalf("remove: %d", rec.Code)
	}
	if len(snapshotDates(id)) == 0 {
		t.Fatal("removing a source removed its snapshots")
	}
}

func TestFreshness(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.Local)
	base := MetricSource{Kind: "url_json", Schedule: "daily 08:00", Enabled: true, Updated: now.Add(-72 * time.Hour)}
	for name, c := range map[string]struct {
		change func(*MetricSource)
		want   string
	}{
		"read this morning":            {func(s *MetricSource) { s.LastOK = now.Add(-3 * time.Hour); s.LastRun.Status = "ok" }, "ok"},
		"not read since yesterday":     {func(s *MetricSource) { s.LastOK = now.Add(-27 * time.Hour); s.LastRun.Status = "ok" }, "stale"},
		"the last reading failed":      {func(s *MetricSource) { s.LastOK = now.Add(-3 * time.Hour); s.LastRun.Status = "error" }, "error"},
		"never read, made days ago":    {func(s *MetricSource) {}, "stale"},
		"never read, made just now":    {func(s *MetricSource) { s.Updated = now }, "waiting"},
		"switched off":                 {func(s *MetricSource) { s.Enabled = false; s.LastOK = now }, "off"},
		"proposed":                     {func(s *MetricSource) { s.Enabled = false }, "proposed"},
		"manual is never stale":        {func(s *MetricSource) { s.Schedule = "manual"; s.LastOK = now.Add(-900 * time.Hour) }, "ok"},
		"reported daily, two days ago": {func(s *MetricSource) { s.Kind, s.Schedule = "push", "daily"; s.LastOK = now.Add(-49 * time.Hour) }, "stale"},
		"reported daily, last night":   {func(s *MetricSource) { s.Kind, s.Schedule = "push", "daily"; s.LastOK = now.Add(-14 * time.Hour) }, "ok"},
		"hourly, two hours late":       {func(s *MetricSource) { s.Schedule = "hourly"; s.LastOK = now.Add(-2 * time.Hour) }, "stale"},
	} {
		src := base
		c.change(&src)
		if got := src.freshness(now); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestReportedNumbers(t *testing.T) {
	s := newHub(t)
	agent, reader := s.token("muse", "metrics:write"), s.token("reader", "metrics:read")

	// The series is last month's, whatever the month, and today's value this one's.
	now := time.Now()
	month := time.Date(now.Year(), now.Month(), 1, 12, 0, 0, 0, time.Local).AddDate(0, -1, 0)
	first, second := month.Format(dateFmt), month.AddDate(0, 0, 7).Format(dateFmt)

	// Numbers read off a dashboard become a source's card; the source is made on the spot.
	out, failed := s.call(agent, "report_snapshot", map[string]any{"source": "Project B board", "source_url": "https://b.example/board", "summary": "steady",
		"stats":  []map[string]any{{"label": "Weekly users", "value": 5400}, {"label": "Plan", "text": "Team"}},
		"series": []map[string]any{{"label": "Weekly users", "points": [][]any{{first, 5000}, {second, 5200}}}}})
	id, _ := out["source_id"].(string)
	if failed || out["created_source"] != true || id == "" {
		t.Fatalf("report_snapshot: %v", out)
	}
	src, _ := findMetricSource("project b board")
	if src.Kind != "push" || !src.Enabled || src.freshness(time.Now()) != "ok" {
		t.Fatalf("a reported source: %+v", src)
	}
	if out, _ := s.call(agent, "report_snapshot", map[string]any{"source": "Project B board", "stats": []map[string]any{{"label": "Weekly users", "value": 5500}}}); out["created_source"] != false {
		t.Fatalf("the same name again makes no second source: %v", out)
	}
	if out, failed := s.call(agent, "report_snapshot", map[string]any{"source": "Empty"}); !failed {
		t.Fatalf("a snapshot without numbers: %v", out)
	}
	// One value at a time, too; the last one of a day is the day's.
	for _, v := range []float64{410, 395} {
		if out, failed := s.call(agent, "report_metric", map[string]any{"metric": "Build Seconds", "value": v, "project": "web", "unit": "s"}); failed {
			t.Fatalf("report_metric: %v", out)
		}
	}
	if out, failed := s.call(agent, "report_metric", map[string]any{"metric": "../x", "value": 1}); !failed {
		t.Fatalf("a metric name that is a path: %v", out)
	}
	out, _ = s.call(reader, "list_metrics", nil)
	if n := len(out["metrics"].([]any)); n != 2 {
		t.Fatalf("list_metrics: %v", out)
	}
	out, failed = s.call(reader, "query_series", map[string]any{"metric": "build seconds", "project": "web"})
	if failed || at(out, "points", 0, "value") != float64(395) || out["unit"] != "s" || at(out, "summary", "count") != float64(1) {
		t.Fatalf("query_series: %v", out)
	}
	out, _ = s.call(reader, "query_series", map[string]any{"metric": "build seconds", "project": "web", "bucket": "raw"})
	if n := len(out["points"].([]any)); n != 2 {
		t.Fatalf("raw points: %v", out)
	}
	out, _ = s.call(reader, "query_series", map[string]any{"metric": "weekly_users", "range": "all", "bucket": "month", "agg": "max"})
	if n := len(out["points"].([]any)); n != 2 || at(out, "points", 0, "value") != float64(5200) || at(out, "points", 1, "value") != float64(5500) {
		t.Fatalf("by month: %v", out)
	}
	if !s.hidden(reader, "report_metric", map[string]any{"metric": "x", "value": 1}) {
		t.Fatal("a read token reported")
	}
	out, _ = s.call(reader, "describe_source", map[string]any{"source": id})
	if out["freshness"] != "ok" || at(out, "recent", "weekly_users") == nil {
		t.Fatalf("describe_source: %v", out)
	}
	// Over REST the same.
	if rec := s.agent(reader, "GET", "/api/metrics/series?metric=weekly_users&range=all", nil); rec.Code != 200 || len(decode(t, rec)["points"].([]any)) != 3 {
		t.Fatalf("GET series: %d %s", rec.Code, rec.Body)
	}
	if rec := s.agent(reader, "GET", "/api/sources", nil); rec.Code != 200 || at(decode(t, rec), "sources", 0, "freshness") != "ok" {
		t.Fatalf("GET sources: %d", rec.Code)
	}
}

// ---- widgets and boards ----

func xmlOK(t *testing.T, svg string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(svg))
	for {
		if _, err := dec.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatalf("the drawing is not well-formed: %v\n%s", err, cut(svg, 600))
		}
	}
}

func TestChartsDraw(t *testing.T) {
	days := func(n int, f func(i int) float64) dataset {
		ds := dataset{Name: "DAU"}
		for i := 0; i < n; i++ {
			ds.Points = append(ds.Points, SeriesPoint{Date: time.Date(2026, 11, 25+i, 0, 0, 0, 0, time.UTC).Format(dateFmt), Value: f(i)})
		}
		return ds
	}
	dau := days(30, func(i int) float64 { return 12000 + float64(i*37%400) })
	signups := days(30, func(i int) float64 { return 80 + float64(i%9) })
	signups.Name = "Signups <b>"
	for name, c := range map[string]struct {
		spec string
		sets []dataset
		want []string
	}{
		"line":     {`{"type": "line"}`, []dataset{dau}, []string{`class="c-ln"`, `data-tip=`, "12/24"}},
		"area":     {`{"type": "area"}`, []dataset{dau}, []string{`class="c-area"`}},
		"bar":      {`{"type": "bar"}`, []dataset{days(7, func(i int) float64 { return float64(i + 1) })}, []string{`class="c-bar"`}},
		"two":      {`{"type": "line"}`, []dataset{dau, signups}, []string{"var(--s1)", "var(--s2)", "Signups &lt;b&gt;"}},
		"calendar": {`{"type": "calendar"}`, []dataset{dau}, []string{`class="c-cell"`, "var(--q7)", "var(--q1)", "2026-12-24"}},
		"stacked":  {`{"xAxis": {"type": "category", "data": ["a", "b"]}, "yAxis": {}, "series": [{"type": "bar", "stack": "s", "name": "x", "data": [1, 2]}, {"type": "bar", "stack": "s", "name": "y", "data": [3, 4]}]}`, nil, []string{`class="c-bar"`}},
		"heatmap":  {`{"xAxis": {"data": ["Mon", "Tue"]}, "yAxis": {"data": ["am", "pm"]}, "series": [{"type": "heatmap", "data": [[0, 0, 5], [1, 1, 9], ["Mon", "pm", 2]]}]}`, nil, []string{`class="c-cell"`, "Mon · pm"}},
		"scatter":  {`{"xAxis": {"name": "latency"}, "yAxis": {"name": "errors"}, "series": [{"type": "scatter", "name": "api", "data": [[1, 2], [3, 4.5]]}]}`, nil, []string{`r="12"`, "latency"}},
		"pie":      {`{"series": [{"type": "pie", "data": [{"name": "A", "value": 30}, {"name": "B", "value": 70}]}]}`, nil, []string{"70%", `class="c-bar"`}},
		"rows":     {`{"yAxis": {"type": "category", "data": ["api", "web"]}, "xAxis": {"type": "value"}, "series": [{"type": "bar", "data": [3, 9]}]}`, nil, []string{"api", "web"}},
		"mark":     {`{"series": [{"type": "line", "markLine": {"data": [{"yAxis": 12200, "name": "target"}]}}]}`, []dataset{dau}, []string{`class="c-ref"`, "target"}},
		"gaps":     {`{"xAxis": {"data": ["a", "b", "c", "d"]}, "series": [{"type": "line", "data": [1, null, 3, 4]}]}`, nil, []string{`class="c-ln"`}},
		"negative": {`{"xAxis": {"data": ["a", "b"]}, "series": [{"type": "bar", "data": [-3, 4]}]}`, nil, []string{`class="c-bar"`}},
	} {
		m, err := buildChart(json.RawMessage(c.spec), c.sets, name)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, width := range []int{320, 640, 1100} {
			svg := m.svg(width, 240, "en", width == 640)
			xmlOK(t, svg)
			for _, w := range c.want {
				if !strings.Contains(svg, w) {
					t.Errorf("%s at %d: no %s in the drawing", name, width, w)
				}
			}
			// What is drawn is marks and text. Nothing that runs, loads or links.
			for _, never := range []string{"<script", "javascript:", "onload", "onclick", "<foreignObject", "href", "<image", "<use", "<b>"} {
				if strings.Contains(svg, never) {
					t.Errorf("%s: the drawing contains %s", name, never)
				}
			}
			if strings.Contains(svg, "NaN") || strings.Contains(svg, "Inf") {
				t.Errorf("%s at %d: a number that is not one", name, width)
			}
		}
		cols, rows := m.table()
		if len(cols) < 2 || len(rows) == 0 {
			t.Errorf("%s: every chart has its numbers as a table: %v %v", name, cols, rows)
		}
	}
	// The calendar has a cell for each day asked for.
	m, _ := buildChart(json.RawMessage(`{"type": "calendar"}`), []dataset{dau}, "")
	if n := strings.Count(m.svg(640, 0, "zh", false), `class="c-cell"`); n != 30 {
		t.Errorf("30 days, %d cells", n)
	}

	for name, spec := range map[string]string{
		"a formatter":             `{"type": "line", "tooltip": {"formatter": "function (p) { return p.value }"}}`,
		"a label formatter":       `{"series": [{"type": "line", "label": {"formatter": "{c}"}}]}`,
		"an arrow function":       `{"series": [{"type": "line", "name": "x => fetch('/api/days')"}]}`,
		"a script in a name":      `{"series": [{"type": "line", "name": "<script>alert(1)</script>"}]}`,
		"a javascript address":    `{"title": {"text": "javascript:alert(1)"}, "type": "line"}`,
		"a custom renderer":       `{"series": [{"type": "custom", "renderItem": "x"}]}`,
		"two value axes":          `{"yAxis": [{}, {}], "series": [{"type": "line"}, {"type": "line", "yAxisIndex": 1}]}`,
		"a second axis":           `{"series": [{"type": "line"}, {"type": "bar", "yAxisIndex": 1}]}`,
		"a radar":                 `{"radar": {}, "series": [{"type": "radar"}]}`,
		"a map":                   `{"series": [{"type": "map"}]}`,
		"eight series":            `{"xAxis": {"data": ["a"]}, "series": [{"data": [1]}, {"data": [1]}, {"data": [1]}, {"data": [1]}, {"data": [1]}, {"data": [1]}, {"data": [1]}, {"data": [1]}]}`,
		"four scatter groups":     `{"series": [{"type": "scatter", "data": [[1, 1]]}, {"type": "scatter", "data": [[1, 1]]}, {"type": "scatter", "data": [[1, 1]]}, {"type": "scatter", "data": [[1, 1]]}]}`,
		"a set that is not there": `{"series": [{"type": "line", "data": "$3"}]}`,
		"an unknown type":         `{"type": "sunburst"}`,
		"an event handler":        `{"type": "line", "onclick": "x"}`,
	} {
		if _, err := buildChart(json.RawMessage(spec), []dataset{dau, signups}, ""); err == nil {
			t.Errorf("%s must be refused", name)
		}
	}
	if _, err := buildChart(json.RawMessage(`{"type": "line"}`), nil, ""); err == nil {
		t.Error("a chart with nothing to draw")
	}
	// Colours and fonts are the theme's: said, not obeyed.
	m, err := buildChart(json.RawMessage(`{"color": ["#ff0000"], "type": "bar"}`), []dataset{dau}, "")
	if err != nil || len(m.Notes) == 0 || strings.Contains(m.svg(600, 200, "en", false), "#ff0000") {
		t.Errorf("a spec's own colours: %v %v", m, err)
	}

	for v, want := range map[float64]string{0: "0", 1284: "1,284", 12900: "12.9K", 4.2e6: "4.2M", 0.25: "0.25", -1500: "−1,500", 99.5: "99.5"} {
		if got := fmtCompact(v); got != want {
			t.Errorf("fmtCompact(%v) = %s, want %s", v, got, want)
		}
	}
	if ticks := niceTicks(0, 12345, 4); ticks[0] != 0 || ticks[len(ticks)-1] < 12345 || len(ticks) > 8 {
		t.Errorf("ticks: %v", ticks)
	}
}

func TestWidgetsAndBoards(t *testing.T) {
	s := newHub(t)
	agent, viewer := s.token("muse", "boards:write", "metrics:write"), s.token("viewer", "boards:read")
	// Thirty days of a metric, the last of them today.
	var points []Point
	for i := 29; i >= 0; i-- {
		points = append(points, Point{Metric: "dau", Project: "project-a", V: float64(12000 + i), T: time.Now().AddDate(0, 0, -i)})
	}
	if _, err := reportPoints(points, byCLI); err != nil {
		t.Fatal(err)
	}

	// An agent tries a chart, reads the numbers behind it, then saves it.
	heat := map[string]any{"title": "Project A: DAU, last 30 days", "renderer": "chart", "spec": map[string]any{"type": "calendar"},
		"data_query": map[string]any{"project": "project-a", "metric": "dau", "range": "30d"}}
	out, failed := s.call(agent, "preview_widget", heat)
	if failed || at(out, "view", "kind") != "calendar" || len(at(out, "view", "table", "rows").([]any)) != 30 || at(out, "view", "svg") != nil {
		t.Fatalf("preview_widget: %v", out)
	}
	if len(loadBoards().Widgets) != 0 {
		t.Fatal("a preview saved something")
	}
	// What is wrong with a widget is told so that it can be corrected.
	bad := map[string]any{"title": "x", "renderer": "chart", "data_query": map[string]any{"metric": "dau"}, "spec": map[string]any{"type": "line", "tooltip": map[string]any{"formatter": "function(){}"}}}
	if out, failed := s.call(agent, "preview_widget", bad); !failed {
		t.Fatalf("a chart with code in it: %v", out)
	}
	if out, failed := s.call(agent, "create_widget", bad); !failed || len(loadBoards().Widgets) != 0 {
		t.Fatalf("a chart with code in it was saved: %v", out)
	}
	heat["board_id"], heat["idempotency_key"] = "board_home", "heat-1"
	out, failed = s.call(agent, "create_widget", heat)
	id, _ := at(out, "widget", "id").(string)
	if failed || out["created"] != true || id == "" || out["board_id"] != "board_home" {
		t.Fatalf("create_widget: %v", out)
	}
	if again, _ := s.call(agent, "create_widget", heat); again["created"] != false || at(again, "widget", "id") != id {
		t.Fatalf("a retry made a second widget: %v", again)
	}

	// The board shows it, drawn at the width asked for. A reader sees it; a brief token does not.
	rec := s.agent(viewer, "GET", "/api/boards/board_home?cw=180&cols=4&lang=zh", nil)
	board := decode(t, rec)
	svg, _ := at(board, "widgets", 0, "view", "svg").(string)
	if rec.Code != 200 || !strings.Contains(svg, `class="c-cell"`) || strings.Contains(svg, "<style") {
		t.Fatalf("the board: %d %v", rec.Code, cut(rec.Body.String(), 300))
	}
	xmlOK(t, svg)
	if rec := s.agent(s.token("briefs", "briefs:write"), "GET", "/api/boards/board_home", nil); rec.Code != 403 {
		t.Fatalf("a token without boards read a board: %d", rec.Code)
	}
	if rec := s.agent(viewer, "PUT", "/api/widgets/"+id, map[string]any{"title": "x"}); rec.Code != 403 {
		t.Fatalf("a read token changed a widget: %d", rec.Code)
	}

	// The widget holds no data: tomorrow's value is in it without anyone touching it.
	if _, err := reportPoints([]Point{{Metric: "dau", Project: "project-a", V: 99999, T: time.Now()}}, byCLI); err != nil {
		t.Fatal(err)
	}
	w, _ := loadBoards().widget(id)
	view := widgetView(w, viewOpts{Width: 600})
	rows := view["table"].(map[string]any)["rows"].([][]string)
	if last := rows[len(rows)-1]; last[1] != "99,999" {
		t.Fatalf("new data in an old widget: %v", last)
	}

	// "Make it a line, working days only": the same widget, changed.
	out, failed = s.call(agent, "update_widget", map[string]any{"widget_id": id, "spec": map[string]any{"type": "line"},
		"data_query": map[string]any{"project": "project-a", "metric": "dau", "range": "30d", "weekdays": []int{1, 2, 3, 4, 5}}})
	if failed || at(out, "widget", "version") != float64(2) {
		t.Fatalf("update_widget: %v", out)
	}
	w, _ = loadBoards().widget(id)
	view = widgetView(w, viewOpts{Width: 600})
	for _, r := range view["table"].(map[string]any)["rows"].([][]string) {
		if d, _ := time.Parse(dateFmt, r[0]); d.Weekday() == time.Saturday || d.Weekday() == time.Sunday {
			t.Fatalf("a weekend day in working days only: %s", r[0])
		}
	}
	if view["kind"] != "cartesian" {
		t.Fatalf("it is a line now: %v", view["kind"])
	}

	// The other renderers.
	_, _, err := claimState("shared-sequence", "Q", StateInput{By: "project-x"}, stateWho{by: byCLI})
	if err != nil {
		t.Fatal(err)
	}
	for name, in := range map[string]map[string]any{
		"stat":     {"title": "DAU", "renderer": "stat", "data_query": map[string]any{"project": "project-a", "metric": "dau"}, "spec": map[string]any{"good": "up"}},
		"table":    {"title": "Parts", "renderer": "table", "spec": map[string]any{"columns": []string{"Part", "Number"}, "rows": [][]string{{"Cabin filter", "CAF15049P"}}}},
		"days":     {"title": "DAU by day", "renderer": "table", "data_query": map[string]any{"project": "project-a", "metric": "dau", "range": "7d"}},
		"markdown": {"title": "Note", "renderer": "markdown", "spec": map[string]any{"markdown": "**Release** on Friday"}},
		"state":    {"title": "Sequences", "renderer": "state", "data_query": map[string]any{"state": "shared-sequence"}},
		"html":     {"title": "Gauge", "renderer": "html", "spec": map[string]any{"html": "<div id=g></div><script>g.textContent = DAYBOOK.data.series.length</script>"}, "data_query": map[string]any{"project": "project-a", "metric": "dau"}},
		"embed":    {"title": "Grafana", "renderer": "embed", "spec": map[string]any{"url": "https://grafana.example.com/d/abc"}},
	} {
		in["board_id"] = "board_project-a"
		out, failed := s.call(agent, "create_widget", in)
		if failed {
			t.Fatalf("%s: %v", name, out)
		}
	}
	out, _ = s.call(viewer, "get_board", map[string]any{"board_id": "board_project-a"})
	shown := map[string]map[string]any{}
	for _, wd := range out["widgets"].([]any) {
		v := at(wd, "shows").(map[string]any)
		shown[v["title"].(string)] = v
	}
	if v := shown["DAU"]; v["value"] != float64(99999) || v["change"] == nil || len(v["trend"].([]any)) < 2 {
		t.Fatalf("stat: %v", v)
	}
	if v := shown["Sequences"]; at(v, "states", 0, "claimed_by") != "project-x" {
		t.Fatalf("state: %v", v)
	}
	if v := shown["DAU by day"]; at(v, "table", "rows", 0, 1) != "99,999" {
		t.Fatalf("table of days, newest first: %v", v)
	}
	if v := shown["Grafana"]; v["allowed"] != false || v["origin"] != "https://grafana.example.com" {
		t.Fatalf("an embed waits for the user: %v", v)
	}
	// Which sites may be framed is the user's to say, and the page's policy follows.
	if strings.Contains(pageCSP(), "grafana") {
		t.Fatal("a site was allowed in frames before the user said so")
	}
	if rec := s.agent(agent, "POST", "/api/embeds", map[string]any{"origin": "https://grafana.example.com"}); rec.Code != 403 {
		t.Fatalf("a token allowed a site: %d", rec.Code)
	}
	if rec := s.page("POST", "/api/embeds", map[string]any{"origin": "https://grafana.example.com/d/abc?x=1"}); rec.Code != 200 || !strings.Contains(pageCSP(), "frame-src 'self' https://grafana.example.com;") {
		t.Fatalf("allowing a site: %d %s", rec.Code, pageCSP())
	}
	for _, bad := range []string{"http://plain.example", "https://a.example; script-src *", "javascript:alert(1)", "https://*"} {
		if rec := s.page("POST", "/api/embeds", map[string]any{"origin": bad}); rec.Code == 200 {
			t.Errorf("%q was allowed in frames", bad)
		}
	}
	if !strings.Contains(pageCSP(), "frame-ancestors 'none'") || strings.Contains(pageCSP(), "*") {
		t.Fatalf("the page's policy: %s", pageCSP())
	}

	// An html widget runs in a frame cut off from everything.
	frame, _ := shown["Gauge"]["frame"].(string)
	if !strings.HasPrefix(frame, "/widget-frame/w_") {
		t.Fatalf("html: %v", shown["Gauge"])
	}
	if rec := s.agent(viewer, "GET", frame, nil); rec.Code != 403 {
		t.Fatalf("the frame opened by itself: %d", rec.Code)
	}
	rec = s.agent(viewer, "GET", frame, nil, "Sec-Fetch-Dest", "iframe")
	csp := rec.Header().Get("Content-Security-Policy")
	for _, must := range []string{"sandbox allow-scripts;", "default-src 'none'", "connect-src 'none'", "form-action 'none'", "frame-ancestors 'self'"} {
		if !strings.Contains(csp, must) {
			t.Errorf("the frame's policy lacks %s: %s", must, csp)
		}
	}
	if strings.Contains(csp, "allow-same-origin") || strings.Contains(csp, "allow-top-navigation") || strings.Contains(csp, "allow-popups") || strings.Contains(csp, "allow-forms") {
		t.Errorf("the frame's policy lets too much through: %s", csp)
	}
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "window.DAYBOOK=") || !strings.Contains(body, `"points":[`) || !strings.Contains(body, "<div id=g>") {
		t.Fatalf("the frame: %d %s", rec.Code, cut(body, 300))
	}
	// Data cannot close the script it is handed over in.
	evil := Widget{Title: "</script><script>alert(1)</script>", Renderer: "html", Spec: json.RawMessage(`{"html": "x"}`)}
	if doc := frameDocument(evil, false); strings.Count(doc, "</script>") != 1 || strings.Contains(doc, "<script>alert") {
		t.Fatalf("a title broke out of the data: %s", doc)
	}
	// Code belongs in an html widget and nowhere else.
	if out, failed := s.call(agent, "create_widget", map[string]any{"title": "x", "renderer": "markdown", "spec": map[string]any{"markdown": "<script>alert(1)</script>"}}); !failed {
		t.Fatalf("a script in markdown: %v", out)
	}

	// Removing is putting away: off every board, and back within a month.
	if out, _ := s.call(agent, "delete_widget", map[string]any{"widget_id": id, "dry_run": true}); out["would_remove"] == nil || at(out, "shown_on", 0) != "board_home" {
		t.Fatalf("dry run: %v", out)
	}
	if out, failed := s.call(agent, "delete_widget", map[string]any{"widget_id": id}); failed || out["removed"] != true {
		t.Fatalf("delete_widget: %v", out)
	}
	if b, _ := loadBoards().board("board_home"); len(b.Widgets) != 0 {
		t.Fatal("a removed widget stayed on its board")
	}
	if err := restoreWidget(id); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if _, ok := loadBoards().widget(id); !ok {
		t.Fatal("the widget is back")
	}

	// A board is arranged in one call, and made by naming it.
	out, failed = s.call(agent, "update_board", map[string]any{"board_id": "board_home", "title": "首页", "add": []map[string]any{{"widget_id": id, "layout": map[string]any{"w": 9, "h": 2}}}})
	if failed || at(out, "board", "widgets", 0, "layout", "w") != float64(4) || at(out, "board", "title") != "首页" {
		t.Fatalf("update_board: %v", out)
	}
	if out, failed := s.call(agent, "update_board", map[string]any{"board_id": "board_home", "add": []map[string]any{{"widget_id": "w_nothing"}}}); !failed {
		t.Fatalf("a widget that is not there: %v", out)
	}
	// Removing a board takes its arrangement and nothing else; whoever may
	// arrange boards may do it, a token that only reads them may not.
	if rec := s.agent(s.token("looker", "boards:read"), "DELETE", "/api/boards/board_project-a", nil); rec.Code != 403 {
		t.Fatalf("a token that only reads removed a board: %d", rec.Code)
	}
	before := len(loadBoards().Widgets)
	if rec := s.agent(agent, "DELETE", "/api/boards/board_project-a", nil); rec.Code != 200 {
		t.Fatalf("a token that arranges boards could not remove one: %d %s", rec.Code, rec.Body)
	}
	if _, ok := loadBoards().board("board_project-a"); ok || len(loadBoards().Widgets) != before {
		t.Fatal("removing a board took more, or less, than the board")
	}
}

// ---- devices and jobs ----

func TestDevicesAndJobs(t *testing.T) {
	s := newHub(t)
	dev, secret, err := addDevice("devbox", byYou)
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := findToken(secret)
	// A device's command line reaches everything an agent's token for all of
	// it and the journal would, and never the hub's own settings.
	if strings.Join(tok.Scopes, " ") != "boards:write briefs:write days:write device:write journal:write metrics:write state:write" {
		t.Fatalf("a device's token: %v", tok.Scopes)
	}
	if _, _, err := addDeviceWith("root-box", []string{"all,admin:write"}, byYou); err == nil {
		t.Fatal("a device was given the hub's settings")
	}
	if got, err := setDeviceScopes("devbox", []string{"briefs,state:read"}, byYou); err != nil || strings.Join(got, " ") != "briefs:write device:write state:read" {
		t.Fatalf("narrowing a device: %v %v", got, err)
	}
	if got, _ := setDeviceScopes("devbox", []string{"none"}, byYou); strings.Join(got, " ") != "device:write" {
		t.Fatalf("a device that only sends: %v", got)
	}
	if accessWords([]string{"device:write"}) != "sends only" || accessWords(tok.Scopes) != "everything, the journal" {
		t.Fatalf("in words: %q, %q", accessWords([]string{"device:write"}), accessWords(tok.Scopes))
	}
	if _, err := setDeviceScopes("devbox", nil, byYou); err != nil {
		t.Fatal(err)
	}
	if _, _, err := addDevice("devbox", byYou); err == nil {
		t.Fatal("two devices of one name")
	}
	for _, bad := range []string{"", "a/b", loadConfig().Host} {
		if _, _, err := addDevice(bad, byYou); err == nil {
			t.Errorf("a device named %q", bad)
		}
	}
	// It cannot read what the user wrote, nor reach the page's routes.
	for _, path := range []string{"/api/days", "/api/day/2026-12-24", "/api/config", "/api/tokens", "/api/devices"} {
		if rec := s.agent(secret, "GET", path, nil); rec.Code != 403 {
			t.Errorf("a device token read %s: %d", path, rec.Code)
		}
	}
	// An agent's token is not a device.
	if rec := s.agent(s.token("muse", "all"), "POST", "/api/ingest", map[string]any{}); rec.Code != 403 {
		t.Fatalf("an agent sent as a device: %d", rec.Code)
	}

	// What it gathered is filed under its name, whatever name it sends.
	when := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	bundle := Bundle{Host: "somebody-else", Date: "2026-12-24", Version: "test", From: when, To: when.Add(time.Hour),
		Commits: []Commit{{Repo: "/r/web", Hash: "abc1234", Time: when, Subject: "Fix the cart"}}, Sources: map[string]SourceStatus{"git": {State: "ok", Count: 1}}}
	rec := s.agent(secret, "POST", "/api/ingest", ingestBody{Device: hello{Version: "9.9", Platform: "linux/amd64", Can: []string{"model"}}, Bundles: []Bundle{bundle}})
	if rec.Code != 200 || decode(t, rec)["stored"] != float64(1) {
		t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
	}
	if !fileExists(recordPath("2026-12-24", "devbox")) || fileExists(recordPath("2026-12-24", "somebody-else")) {
		t.Fatal("the record is filed under the device's own name")
	}
	if d := loadDevices()[0]; d.Platform != "linux/amd64" || d.LastPush.IsZero() || d.Sources["git"].Count != 1 || deviceWith("model") != "devbox" {
		t.Fatalf("what the hub knows of the device: %+v", d)
	}
	// The same day again replaces its record.
	bundle.Commits = append(bundle.Commits, Commit{Repo: "/r/web", Hash: "def5678", Time: when, Subject: "Second"})
	_ = s.agent(secret, "POST", "/api/ingest", ingestBody{Bundles: []Bundle{bundle}})
	if recs := readRecords("2026-12-24", ""); len(recs) != 1 || len(recs[0].Commits) != 2 {
		t.Fatalf("a second push of a day: %d records", len(recs))
	}
	if rec := s.agent(secret, "POST", "/api/ingest", ingestBody{Bundles: []Bundle{{Date: "../../x"}}}); rec.Code != 400 {
		t.Fatalf("a bundle with a path for a date: %d", rec.Code)
	}

	// A job: only what is on the list, signed, with an end.
	if _, err := askDevice("devbox", "shell.run", map[string]any{"cmd": "id"}, byYou); err == nil {
		t.Fatal("a job that is not on the list")
	}
	if _, err := askDevice("devbox", "model.run", map[string]any{"prompt": "x"}, "agent:muse"); err == nil {
		t.Fatal("the hub's own jobs are not for agents to ask")
	}
	if _, err := askDevice("nobody", "collect.now", nil, byYou); err == nil {
		t.Fatal("a job for a device that is not there")
	}
	job, err := askDevice("devbox", "source.discover", map[string]any{"path": "~/projects"}, "agent:muse")
	if err != nil || !job.Approval || job.Status != jobPending || job.Expires.Before(time.Now().Add(24*time.Hour)) {
		t.Fatalf("a job: %+v %v", job, err)
	}
	// The device asks and gets it, with a signature only its hub could make.
	rec = s.agent(secret, "POST", "/api/device/poll", map[string]any{"wait": 0})
	var polled struct {
		Jobs []Job `json:"jobs"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &polled)
	if len(polled.Jobs) != 1 || polled.Jobs[0].ID != job.ID {
		t.Fatalf("poll: %s", rec.Body)
	}
	got := polled.Jobs[0]
	key := jobKey(hashToken(secret))
	if got.Sig == "" || got.signed(key) != got.Sig {
		t.Fatal("the job's signature does not check out on the device")
	}
	tampered := got
	tampered.Params = json.RawMessage(`{"path":"/"}`)
	if tampered.signed(key) == got.Sig {
		t.Fatal("a changed job kept its signature")
	}
	other := got
	other.Capability = "collector.config"
	if other.signed(key) == got.Sig {
		t.Fatal("a job of another kind kept its signature")
	}
	// Another device does not see it, and cannot answer for it.
	_, secret2, _ := addDevice("laptop", byYou)
	if rec := s.agent(secret2, "POST", "/api/device/poll", map[string]any{"wait": 0}); strings.Contains(rec.Body.String(), job.ID) {
		t.Fatal("a device was handed another's job")
	}
	if rec := s.agent(secret2, "POST", "/api/device/jobs/"+job.ID, map[string]any{"status": "done"}); rec.Code != 404 {
		t.Fatalf("a device answered another's job: %d", rec.Code)
	}
	// It waits for the person there, then is done.
	_ = s.agent(secret, "POST", "/api/device/jobs/"+job.ID, map[string]any{"status": "awaiting_approval"})
	admin := s.token("operator", "admin:write")
	out, _ := s.call(admin, "get_job", map[string]any{"job_id": job.ID})
	if at(out, "job", "status") != jobAwaiting || !strings.Contains(fmt.Sprint(at(out, "job", "waiting_for")), "allow") || at(out, "job", "sig") != nil {
		t.Fatalf("a job waiting for the person at the machine: %v", out)
	}
	_ = s.agent(secret, "POST", "/api/device/jobs/"+job.ID, map[string]any{"status": "done", "result": map[string]any{"repos": []string{"/home/u/projects/web"}}})
	out, _ = s.call(admin, "get_job", map[string]any{"job_id": job.ID})
	if at(out, "job", "status") != jobDone || at(out, "job", "result", "repos", 0) != "/home/u/projects/web" {
		t.Fatalf("a finished job: %v", out)
	}
	// A late word on a job that is over changes nothing.
	_ = s.agent(secret, "POST", "/api/device/jobs/"+job.ID, map[string]any{"status": "failed", "error": "late"})
	if j := loadJobs()[0]; j.Status != jobDone {
		t.Fatalf("a late report changed a finished job: %s", j.Status)
	}
	// One that nobody picks up runs out.
	old, _ := askDevice("devbox", "collect.now", nil, byYou)
	_ = changeJobs(func(all *[]Job) error {
		for i := range *all {
			if (*all)[i].ID == old.ID {
				(*all)[i].Expires = time.Now().Add(-time.Minute)
			}
		}
		return nil
	})
	_ = changeJobs(func(*[]Job) error { return nil })
	for _, j := range loadJobs() {
		if j.ID == old.ID && j.Status != jobExpired {
			t.Fatalf("a job past its end is %s", j.Status)
		}
	}
	// Over MCP the same list, and nothing else.
	if out, failed := s.call(admin, "create_collector_job", map[string]any{"device": "devbox", "capability": "model.run", "params": map[string]any{"prompt": "x"}}); !failed {
		t.Fatalf("an agent asked for one of the hub's own jobs: %v", out)
	}
	if out, failed := s.call(admin, "create_collector_job", map[string]any{"device": "devbox", "capability": "collect.now"}); failed || at(out, "job", "status") != jobPending {
		t.Fatalf("create_collector_job: %v", out)
	}

	// Taking a device away takes its token.
	if err := removeDevice("devbox", byYou); err != nil {
		t.Fatal(err)
	}
	if rec := s.agent(secret, "POST", "/api/device/poll", map[string]any{"wait": 0}); rec.Code != 401 {
		t.Fatalf("a removed device still gets in: %d", rec.Code)
	}
	if !fileExists(recordPath("2026-12-24", "devbox")) {
		t.Fatal("removing a device removed what it sent")
	}
	_ = dev
}

func TestDeviceSide(t *testing.T) {
	cfg := sandbox(t)
	home, _ := os.UserHomeDir()
	// What a hub may have a collector do stays inside the home folder.
	inside := filepath.Join(home, "daybook-test-"+newID())
	if err := os.MkdirAll(filepath.Join(inside, "web", ".git"), 0o755); err != nil {
		t.Skip("cannot write in the home folder")
	}
	defer os.RemoveAll(inside)
	job := func(capability string, params any) Job {
		raw, _ := json.Marshal(params)
		return Job{ID: "job_x", Capability: capability, Params: raw}
	}
	res, err := doJob(cfg, job("source.discover", map[string]string{"path": inside}))
	if err != nil || len(res.(map[string]any)["repos"].([]string)) != 1 {
		t.Fatalf("discover: %v %v", res, err)
	}
	for _, outside := range []string{"/", "/etc", filepath.Dir(home), inside + "/../../.."} {
		if _, err := doJob(cfg, job("source.discover", map[string]string{"path": outside})); err == nil {
			t.Errorf("a hub listed %s on a collector", outside)
		}
	}
	// A way out of the home folder through a link is closed too.
	link := filepath.Join(inside, "out")
	if os.Symlink("/etc", link) == nil {
		if _, err := doJob(cfg, job("source.discover", map[string]string{"path": link})); err == nil {
			t.Error("a link led a hub out of the home folder")
		}
	}
	// Settings a hub may change on a collector are a short list.
	for _, key := range []string{"summarizer_cmd", "source_cmds", "metric_cmds", "hub_url", "lend_model", "listen", "push_detail"} {
		if _, err := doJob(cfg, job("collector.config", map[string]string{"key": key, "value": "x"})); err == nil {
			t.Errorf("a hub changed %s on a collector", key)
		}
	}
	if _, err := doJob(cfg, job("collector.config", map[string]string{"key": "disabled_sources", "value": "lark", "op": "add"})); err != nil || !contains(loadConfig().Disabled, "lark") {
		t.Fatalf("disabled_sources: %v", err)
	}
	// It writes for the hub only when its owner said so.
	if _, err := doJob(cfg, job("model.run", map[string]string{"prompt": "hi"})); err == nil {
		t.Fatal("a collector wrote for its hub without lend_model")
	}
	if _, err := doJob(cfg, job("shell.run", map[string]string{"cmd": "id"})); err == nil {
		t.Fatal("a job that does not exist ran")
	}
	// A job is described from its own parts, for the person asked to allow it.
	fetch := job("metric.fetch", fetchParams(MetricSource{ID: "src_1", Name: "Internal", Kind: "url_json", Recipe: Recipe{Endpoint: "http://10.0.0.5/api", Headers: map[string]string{"Cookie": "{env:DAYBOOK_SID}"}}}))
	if d := describeJob(fetch); !strings.Contains(d, "http://10.0.0.5/api") || !strings.Contains(d, "DAYBOOK_SID") {
		t.Errorf("what a metric job says it does: %s", d)
	}
	// What was allowed once is remembered by what exactly it was.
	changed := job("metric.fetch", fetchParams(MetricSource{ID: "src_1", Name: "Internal", Kind: "url_json", Recipe: Recipe{Endpoint: "http://10.0.0.6/other"}}))
	if approvedKey(fetch) == approvedKey(changed) {
		t.Error("a changed recipe would run on the old approval")
	}

	// The token is kept apart from the settings, for its owner alone.
	cfg = loadConfig()
	cfg.Role, cfg.HubURL, cfg.HubToken = "collector", "https://hub.example", "dbk_secret"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(configPath())
	if strings.Contains(string(raw), "dbk_secret") {
		t.Fatal("the device token is in config.json")
	}
	if st, err := os.Stat(hubTokenPath()); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("the device token's file: %v", err)
	}
	if got := loadConfig(); !got.joined() || got.HubToken != "dbk_secret" {
		t.Fatal("a joined collector reads its token back")
	}
	for _, k := range configKeys(loadConfig()) {
		if strings.Contains(fmt.Sprint(k.Value), "dbk_secret") {
			t.Fatalf("the device token is listed as setting %s", k.Key)
		}
	}
}

// ---- the ways in ----

func TestPublicListen(t *testing.T) {
	cfg := sandbox(t)
	cfg.Listen, cfg.PublicURL = "public", "https://daybook.example.com"
	ensureToken(&cfg)
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	h := newServer(7788)
	ask := func(method, path string, cookie *http.Cookie, body any, headers ...string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, reqBody(t, body))
		// Behind a proxy on the same machine everybody arrives from loopback, as localhost.
		req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
		if cookie != nil {
			req.AddCookie(cookie)
		}
		req.Header.Set("X-Forwarded-Proto", "https")
		if method != "GET" {
			req.Header.Set("X-Daybook", "1")
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	cookieOf := func(rec *httptest.ResponseRecorder, name string) *http.Cookie {
		for _, c := range rec.Result().Cookies() {
			if c.Name == name && c.Value != "" {
				return c
			}
		}
		return nil
	}
	// Nobody is let in for coming from this computer.
	if rec := ask("GET", "/api/days", nil, nil); rec.Code != 401 {
		t.Fatalf("public: a request from loopback was let in: %d", rec.Code)
	}
	if rec := ask("GET", "/", nil, nil); rec.Code != 401 || strings.Contains(rec.Body.String(), "api/days") {
		t.Fatalf("public: the page was served without a way in: %d", rec.Code)
	}
	if rec := ask("PUT", "/api/config", nil, map[string]any{"key": "listen", "value": "local"}); rec.Code != 401 {
		t.Fatalf("public: a setting was changed without a way in: %d", rec.Code)
	}
	// What keeps the server up may ask whether it answers, and learns only that.
	if rec := ask("GET", "/healthz", nil, nil); rec.Code != 200 || rec.Body.String() != "ok\n" {
		t.Fatalf("public: the health check answered %d %q", rec.Code, rec.Body.String())
	}
	// The access link is the way in; it leaves a session behind.
	rec := ask("GET", "/?code="+cfg.AccessToken, nil, nil)
	in := cookieOf(rec, tokenCookie)
	if in == nil {
		in = cookieOf(rec, sessionCookie)
	}
	if in == nil {
		t.Fatalf("the access link: %d %v", rec.Code, rec.Result().Cookies())
	}
	if rec := ask("GET", "/api/days", in, nil); rec.Code != 200 {
		t.Fatalf("with the access link: %d", rec.Code)
	}
	if rec := ask("GET", "/?code=wrong", nil, nil); cookieOf(rec, tokenCookie) != nil || cookieOf(rec, sessionCookie) != nil {
		t.Fatal("a wrong code was taken")
	}

	// An invitation lets a browser read the briefs and the boards, and nothing else.
	rec = ask("POST", "/api/access/invites", in, map[string]any{"name": "work laptop", "days": 1})
	link, _ := decode(t, rec)["link"].(string)
	if rec.Code != 200 || !strings.HasPrefix(link, "https://daybook.example.com/?invite=") {
		t.Fatalf("an invitation: %d %s", rec.Code, rec.Body)
	}
	rec = ask("GET", strings.TrimPrefix(link, "https://daybook.example.com"), nil, nil)
	guest := cookieOf(rec, sessionCookie)
	if rec.Code != 302 || guest == nil || !guest.HttpOnly {
		t.Fatalf("redeeming an invitation: %d", rec.Code)
	}
	if rec := ask("GET", strings.TrimPrefix(link, "https://daybook.example.com"), nil, nil); cookieOf(rec, sessionCookie) != nil {
		t.Fatal("an invitation worked twice")
	}
	me := decode(t, ask("GET", "/api/me", guest, nil))
	if me["limited"] != true {
		t.Fatalf("who a guest is: %v", me)
	}
	for path, want := range map[string]int{"/api/briefs": 200, "/api/boards": 200, "/api/state": 200, "/api/sources": 200, "/": 200, "/inbox": 200,
		"/api/days": 403, "/api/day/2026-12-24": 403, "/api/config": 403, "/api/tokens": 403, "/api/access": 403, "/api/devices": 403, "/api/home": 403,
		"/api/trash/briefs": 403, "/api/storage": 403, "/api/journal": 403, "/api/journal/2026-12-24": 403, "/api/journal-style": 403, "/journal": 200} {
		if rec := ask("GET", path, guest, nil); rec.Code != want {
			t.Errorf("a guest asked %s: %d, want %d", path, rec.Code, want)
		}
	}
	for _, write := range []string{"/api/briefs", "/api/access/invites", "/api/tokens", "/api/widgets"} {
		if rec := ask("POST", write, guest, map[string]any{"name": "x", "title": "x"}); rec.Code != 403 {
			t.Errorf("a guest wrote to %s: %d", write, rec.Code)
		}
	}
	if rec := ask("DELETE", "/api/briefs/brief_000000000000", guest, nil); rec.Code != 403 {
		t.Errorf("a guest asked to delete a brief: %d", rec.Code)
	}
	if rec := ask("PUT", "/api/brief-kinds", guest, map[string]any{"kinds": []map[string]any{{"name": "x"}}}); rec.Code != 403 || len(loadKinds()) != 0 {
		t.Errorf("a guest changed the kinds: %d", rec.Code)
	}
	// The user takes it back.
	var guestID string
	for _, sess := range loadAccess().Sessions {
		if sess.limited() {
			guestID = sess.ID
		}
	}
	if rec := ask("DELETE", "/api/access/sessions/"+guestID, in, nil); rec.Code != 200 {
		t.Fatalf("revoking a session: %d", rec.Code)
	}
	if rec := ask("GET", "/api/briefs", guest, nil); rec.Code != 401 {
		t.Fatalf("a revoked session still gets in: %d", rec.Code)
	}

	// A passkey: registered while signed in, then a way in of its own.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	spki, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	enc := base64.RawURLEncoding.EncodeToString
	assertion := func(kind, challenge string, count byte) (clientData, authData []byte, sig string) {
		clientData, _ = json.Marshal(map[string]string{"type": kind, "challenge": challenge, "origin": "https://daybook.example.com"})
		rp := sha256.Sum256([]byte("daybook.example.com"))
		authData = append(append(rp[:], 0x05), 0, 0, 0, count)
		cd := sha256.Sum256(clientData)
		digest := sha256.Sum256(append(append([]byte{}, authData...), cd[:]...))
		raw, _ := ecdsa.SignASN1(rand.Reader, key, digest[:])
		return clientData, authData, enc(raw)
	}
	if rec := ask("POST", "/api/passkey/register/begin", nil, nil); rec.Code != 401 {
		t.Fatalf("a passkey registered without being signed in: %d", rec.Code)
	}
	begin := decode(t, ask("POST", "/api/passkey/register/begin", in, nil))
	if at(begin, "rp", "id") != "daybook.example.com" {
		t.Fatalf("the passkey's address: %v", begin["rp"])
	}
	cd, ad, _ := assertion("webauthn.create", begin["challenge"].(string), 1)
	rec = ask("POST", "/api/passkey/register/finish", in, map[string]string{"name": "phone", "id": "cred-1", "clientData": enc(cd), "authData": enc(ad), "key": enc(spki)})
	if rec.Code != 200 || len(loadAccess().Passkeys) != 1 {
		t.Fatalf("registering a passkey: %d %s", rec.Code, rec.Body)
	}
	login := func(count byte, change func(body map[string]string)) *httptest.ResponseRecorder {
		begin := decode(t, ask("POST", "/api/passkey/login/begin", nil, nil))
		cd, ad, sig := assertion("webauthn.get", begin["challenge"].(string), count)
		body := map[string]string{"id": "cred-1", "clientData": enc(cd), "authData": enc(ad), "signature": sig}
		if change != nil {
			change(body)
		}
		return ask("POST", "/api/passkey/login/finish", nil, body)
	}
	rec = login(2, nil)
	session := cookieOf(rec, sessionCookie)
	if rec.Code != 200 || session == nil || !session.HttpOnly || !session.Secure {
		t.Fatalf("signing in with a passkey: %d %s", rec.Code, rec.Body)
	}
	if rec := ask("GET", "/api/days", session, nil); rec.Code != 200 {
		t.Fatalf("a passkey session: %d", rec.Code)
	}
	// What must not get in.
	for name, change := range map[string]func(map[string]string){
		"another signature": func(b map[string]string) { b["signature"] = enc([]byte("not a signature")) },
		"another key's id":  func(b map[string]string) { b["id"] = "cred-2" },
		"another site": func(b map[string]string) {
			raw, _ := base64.RawURLEncoding.DecodeString(b["clientData"])
			b["clientData"] = enc([]byte(strings.Replace(string(raw), "daybook.example.com", "evil.example.com", 1)))
		},
	} {
		if rec := login(9, change); rec.Code == 200 || cookieOf(rec, sessionCookie) != nil {
			t.Errorf("signed in with %s", name)
		}
	}
	// An answer is good once, and a count that goes backwards is a copy.
	begin = decode(t, ask("POST", "/api/passkey/login/begin", nil, nil))
	cd, ad, sig := assertion("webauthn.get", begin["challenge"].(string), 10)
	body := map[string]string{"id": "cred-1", "clientData": enc(cd), "authData": enc(ad), "signature": sig}
	if rec := ask("POST", "/api/passkey/login/finish", nil, body); rec.Code != 200 {
		t.Fatalf("a second sign-in: %d %s", rec.Code, rec.Body)
	}
	if rec := ask("POST", "/api/passkey/login/finish", nil, body); rec.Code == 200 {
		t.Fatal("the same answer signed in twice")
	}
	if rec := login(3, nil); rec.Code == 200 {
		t.Fatal("a use count that went backwards signed in")
	}
	// Signing out ends the session.
	_ = ask("POST", "/api/signout", session, nil)
	if rec := ask("GET", "/api/days", session, nil); rec.Code != 401 {
		t.Fatalf("after signing out: %d", rec.Code)
	}
}

// ---- the journal ----

func TestNotePhotos(t *testing.T) {
	s := newHub(t)
	today := time.Now().Format(dateFmt)
	png := "\x89PNG\r\n\x1a\n" + strings.Repeat("x", 64)
	up := func(path, token string) string {
		req := httptest.NewRequest("POST", path, strings.NewReader(png))
		req.Header.Set("Content-Type", "image/png")
		if token == "" {
			req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
			req.Header.Set("X-Daybook", "1")
		} else {
			req.Host, req.RemoteAddr = "hub.example", "203.0.113.9:1"
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, req)
		id, _ := at(decode(t, rec), "attachment", "id").(string)
		if rec.Code != 200 || id == "" {
			t.Fatalf("upload to %s: %d %s", path, rec.Code, rec.Body)
		}
		return id
	}
	// A note with a photo, written on the page. A note may be a photo alone.
	photo := up("/api/notes/files?name=lunch.png", "")
	if rec := s.page("POST", "/api/day/"+today+"/notes", map[string]any{"text": "Lunch with Lin", "files": []string{photo}}); rec.Code != 200 {
		t.Fatalf("a note with a photo: %d %s", rec.Code, rec.Body)
	}
	if rec := s.page("POST", "/api/day/"+today+"/notes", map[string]any{"files": []string{photo}}); rec.Code != 200 {
		t.Fatalf("a note that is a photo alone: %d %s", rec.Code, rec.Body)
	}
	if rec := s.page("POST", "/api/day/"+today+"/notes", map[string]any{"text": " "}); rec.Code != 400 {
		t.Fatalf("an empty note: %d", rec.Code)
	}
	if rec := s.page("POST", "/api/day/"+today+"/notes", map[string]any{"text": "x", "files": []string{"att_000000000000"}}); rec.Code == 200 {
		t.Fatal("a note with a file that is not there")
	}
	day := decode(t, s.page("GET", "/api/day/"+today, nil))
	if at(day, "notes", 0, "files", 0, "id") != photo || at(day, "notes", 0, "files", 0, "mime") != "image/png" {
		t.Fatalf("the day's notes: %v", day["notes"])
	}
	// The photo is part of the journal: for those who may read the days.
	journal, briefs := s.token("journal", "days:write"), s.token("briefs", "briefs:write")
	if rec := s.agent(journal, "GET", "/api/attachments/"+photo, nil); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("a days token and a note's photo: %d", rec.Code)
	}
	if rec := s.agent(briefs, "GET", "/api/attachments/"+photo, nil); rec.Code != 404 {
		t.Fatalf("a briefs token read a note's photo: %d", rec.Code)
	}
	// A brief's file the other way round.
	file := up("/api/attachments?name=label.png", briefs)
	if _, _, err := createBrief(BriefInput{Title: ptr("Return"), AddAttachments: []AttachmentRef{{ID: file}}}, byCLI); err != nil {
		t.Fatal(err)
	}
	if rec := s.agent(briefs, "GET", "/api/attachments/"+file, nil); rec.Code != 200 {
		t.Fatalf("a briefs token and a brief's file: %d", rec.Code)
	}
	if rec := s.agent(journal, "GET", "/api/attachments/"+file, nil); rec.Code != 404 {
		t.Fatalf("a days token read a brief's file: %d", rec.Code)
	}
	// Naming a brief's file in a note does not take it away from the brief.
	out, failed := s.call(journal, "add_note", map[string]any{"text": "Dropped the parcel off", "attachment_ids": []string{file}})
	if failed || out["added"] != true {
		t.Fatalf("add_note with a file: %v", out)
	}
	if rec := s.agent(briefs, "GET", "/api/attachments/"+file, nil); rec.Code != 200 {
		t.Fatalf("a brief's file after a note named it: %d", rec.Code)
	}
	// The report's material says a note had pictures; it cannot show them.
	if text := renderMaterial(today, readRecords(today, ""), loadConfig().Host, 0, 0); strings.Contains(text, "Lunch with Lin") && !strings.Contains(text, "photo") {
		t.Fatalf("the material of a note with a photo: %s", text)
	}
}

// ---- the hub itself, for a token given admin ----

func TestAdminTools(t *testing.T) {
	s := newHub(t)
	cfg := loadConfig()
	cfg.SummarizerCmd = "API_KEY=sk-123 TOKEN=abc my-ai -p"
	_ = saveConfig(cfg)
	admin, all := s.token("operator", "admin:write"), s.token("everything", "all")

	for _, tool := range []string{"get_config", "update_config", "list_devices", "create_collector_job", "generate_report"} {
		if !s.hidden(all, tool, map[string]any{}) {
			t.Errorf("a token for all areas reached %s; the hub itself is asked for by name", tool)
		}
	}
	if !s.hidden(s.token("looker", "admin:read"), "update_config", map[string]any{"key": "theme", "value": "ocean"}) {
		t.Error("an admin:read token changed a setting")
	}
	out, failed := s.call(admin, "get_config", map[string]any{"key": "summarizer_cmd"})
	if v := fmt.Sprint(at(out, "settings", 0, "value")); failed || strings.Contains(v, "sk-123") || strings.Contains(v, "abc") || !strings.Contains(v, "my-ai") || at(out, "settings", 0, "you_can_change_it") != false {
		t.Fatalf("a setting with a credential in it: %v", out)
	}
	// What decides what runs, or who gets in, is the user's alone.
	for _, key := range []string{"summarizer_cmd", "review_cmd", "source_cmds", "metric_cmds", "listen", "bind", "public_url", "update_repo", "hub_url", "lend_model", "summarizer_device", "role", "port"} {
		if out, failed := s.call(admin, "update_config", map[string]any{"key": key, "value": "x"}); !failed {
			t.Errorf("an agent changed %s: %v", key, out)
		}
	}
	if got := loadConfig(); got.SummarizerCmd != cfg.SummarizerCmd || got.Listen != "local" {
		t.Fatal("a refused change went through")
	}
	if out, _ := s.call(admin, "update_config", map[string]any{"key": "report_times", "value": "9:00,18:30", "dry_run": true}); out["would_be"] != "[09:00 18:30]" || len(loadConfig().ReportTimes) != 1 {
		t.Fatalf("dry run: %v", out)
	}
	if out, failed := s.call(admin, "update_config", map[string]any{"key": "report_times", "value": "9:00,18:30"}); failed || strings.Join(loadConfig().ReportTimes, ",") != "09:00,18:30" {
		t.Fatalf("update_config: %v", out)
	}
	if out, failed := s.call(admin, "update_config", map[string]any{"key": "theme", "value": "ocean"}); failed || loadConfig().Theme != "ocean" {
		t.Fatalf("the theme: %v", out)
	}
	if out, failed := s.call(admin, "update_config", map[string]any{"key": "theme", "value": "no-such"}); !failed {
		t.Fatalf("a theme that is not there: %v", out)
	}
	found := false
	for _, a := range recentAudit(20) {
		found = found || (a.Actor == "agent:operator" && a.Action == "config.set" && a.Target == "report_times")
	}
	if !found {
		t.Fatal("a changed setting is in the audit log")
	}
	if out, failed := s.call(admin, "list_devices", nil); failed || out["can_be_asked"] == nil {
		t.Fatalf("list_devices: %v", out)
	}
}

// doctor tells a hub and a collector what the other side relies on them for.
func TestDoctorKnowsTheHub(t *testing.T) {
	cfg := sandbox(t)
	t.Setenv("DAYBOOK_LAUNCH_DIR", t.TempDir())
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	check := func(name string) Check {
		for _, c := range doctor(cfg, false) {
			if c.Name == name {
				return c
			}
		}
		return Check{}
	}
	if c := check("network access"); c.State != "ok" || !strings.Contains(c.Detail, "this computer only") {
		t.Fatalf("a hub nobody else reaches: %+v", c)
	}
	if c := check("devices"); c.State != "off" || !strings.Contains(c.Fix, "device add") {
		t.Fatalf("a hub with no devices: %+v", c)
	}
	if c := check("metric sources"); c.Name != "" {
		t.Fatalf("no sources is not worth a line: %+v", c)
	}
	// Open to the internet: the address has to be known, and HTTPS.
	cfg.Listen = "public"
	if c := check("network access"); c.State != "problem" || !strings.Contains(c.Fix, "public_url") {
		t.Fatalf("public with no address: %+v", c)
	}
	cfg.PublicURL = "http://daybook.example.com"
	if c := check("network access"); c.State != "problem" || !strings.Contains(c.Detail, "HTTPS") {
		t.Fatalf("public over plain HTTP: %+v", c)
	}
	cfg.PublicURL = "https://daybook.example.com"
	if c := check("network access"); c.State != "ok" || !strings.Contains(c.Fix, "passkey") {
		t.Fatalf("public with no passkey yet: %+v", c)
	}
	cfg.Listen = "local"

	// Another machine writes the reports.
	cfg.SummarizerDevice = "devbox"
	if c := check("summarizer"); c.State != "problem" || !strings.Contains(c.Detail, "not a joined device") {
		t.Fatalf("a writer that is not there: %+v", c)
	}
	if _, _, err := addDevice("devbox", byYou); err != nil {
		t.Fatal(err)
	}
	if c := check("summarizer"); c.State != "problem" || !strings.Contains(c.Fix, "lend_model") {
		t.Fatalf("a writer that does not lend its model: %+v", c)
	}
	seen := func(when time.Time, can ...string) {
		all := loadDevices()
		all[0].LastSeen, all[0].Can = when, can
		if err := writeJSON(devicesPath(), all); err != nil {
			t.Fatal(err)
		}
	}
	seen(time.Now().Add(-72*time.Hour), "model")
	if c := check("summarizer"); c.State != "problem" || !strings.Contains(c.Detail, "last heard from") {
		t.Fatalf("a writer that went quiet: %+v", c)
	}
	if c := check("devices"); c.State != "ok" || !strings.Contains(c.Detail, "1 joined") || !strings.Contains(c.Detail, "devbox") {
		t.Fatalf("a quiet device is said, not a failure: %+v", c)
	}
	seen(time.Now(), "model")
	if c := check("summarizer"); c.State != "ok" || !strings.Contains(c.Detail, "devbox") {
		t.Fatalf("a writer that is there: %+v", c)
	}
	if c := check("devices"); strings.Contains(c.Detail, "not heard") {
		t.Fatalf("a device heard from just now: %+v", c)
	}
	cfg.SummarizerDevice = ""

	// Sources: one proposed is said, one failing is a problem.
	now := time.Now()
	sources := []MetricSource{{ID: "src_a", Name: "Asked for", Kind: "url_json", Runner: "hub", Schedule: "hourly", Created: now, Updated: now}}
	if err := writeJSON(metricSourcesPath(), sources); err != nil {
		t.Fatal(err)
	}
	if c := check("metric sources"); c.State != "ok" || !strings.Contains(c.Detail, "1 proposed") {
		t.Fatalf("a proposed source: %+v", c)
	}
	sources = append(sources, MetricSource{ID: "src_b", Name: "Broken", Kind: "url_json", Runner: "hub", Schedule: "hourly", Enabled: true, Created: now, Updated: now,
		LastRun: SourceRun{At: now, Status: "error", Error: "dash.example answered 500."}})
	if err := writeJSON(metricSourcesPath(), sources); err != nil {
		t.Fatal(err)
	}
	if c := check("metric sources"); c.State != "problem" || !strings.Contains(c.Detail, "Broken: dash.example answered 500.") || !strings.Contains(c.Fix, "source run") {
		t.Fatalf("a failing source: %+v", c)
	}
	// Tokens made for agents are counted; a device's own is not one of them.
	if _, _, err := addToken("muse", []string{"briefs:write"}, 0, byYou); err != nil {
		t.Fatal(err)
	}
	if c := check("agents"); c.State != "ok" || !strings.Contains(c.Detail, "1 token(s), 0 app(s)") {
		t.Fatalf("agents: %+v", c)
	}

	// A collector: the hub has to answer, and something has to keep it sending.
	cfg.Role, cfg.HubURL, cfg.HubToken = "collector", "http://127.0.0.1:1", "dbk_nothing"
	if c := check("hub"); c.State != "problem" || c.Fix == "" {
		t.Fatalf("a hub that does not answer: %+v", c)
	}
	if c := check("sending"); c.State != "problem" || !strings.Contains(c.Fix, "daybook join http://127.0.0.1:1") {
		t.Fatalf("nothing keeps it sending: %+v", c)
	}
	if c := check("network access"); c.Name != "" {
		t.Fatalf("a collector serves nobody: %+v", c)
	}
	if err := installPusher(); err != nil {
		t.Fatal(err)
	}
	if c := check("sending"); c.State != "ok" {
		t.Fatalf("after joining: %+v", c)
	}
}

// A note says what a claim is for, and goes when the claim does.
func TestClaimNoteGoesWithTheClaim(t *testing.T) {
	s := newHub(t)
	tok := s.token("agent", "state:write")
	if res, isErr := s.call(tok, "claim_state", map[string]any{"name": "shared-sequence/Q", "by": "project-x", "note": "load test until Friday"}); isErr || at(res, "state", "note") != "load test until Friday" {
		t.Fatalf("claim: %v", res)
	}
	// The two halves of the name apart are taken too.
	if res, isErr := s.call(tok, "release_state", map[string]any{"namespace": "shared-sequence", "key": "Q", "by": "project-x"}); isErr || at(res, "state", "note") != nil {
		t.Fatalf("a released state keeps the old claim's note: %v", res)
	}
	res, isErr := s.call(tok, "claim_state", map[string]any{"name": "shared-sequence/Q", "by": "project-y"})
	if isErr || at(res, "state", "claimed_by") != "project-y" || at(res, "state", "note") != nil {
		t.Fatalf("the next holder inherits a note: %v", res)
	}
	// Leaving a line on release is kept, until somebody claims it again.
	if res, _ := s.call(tok, "release_state", map[string]any{"name": "shared-sequence/Q", "by": "project-y", "note": "left it clean"}); at(res, "state", "note") != "left it clean" {
		t.Fatalf("a line left on release: %v", res)
	}
	hist, _ := s.call(tok, "state_history", map[string]any{"name": "shared-sequence/Q"})
	if at(hist, "history", 0, "action") != "release" || at(hist, "history", 0, "note") != "left it clean" || at(hist, "history", 3, "note") != "load test until Friday" {
		t.Fatalf("history keeps each note where it was said: %v", hist)
	}
}

func TestTidyDifferences(t *testing.T) {
	for _, c := range [][2]float64{{4.8 - 5.1, -0.3}, {0.1 + 0.2, 0.3}, {12345 - 11962, 383}, {88231.5 - 84010, 4221.5}, {0, 0}, {1e-9 - 3e-9, -2e-9}, {1e15 + 1, 1e15 + 1}, {-7, -7}} {
		if got := tidy(c[0]); got != c[1] {
			t.Errorf("tidy(%v) = %v, want %v", c[0], got, c[1])
		}
	}
}

// A job that gathers does it with the settings as they are then. The watcher
// loads them before it waits for the hub, and a job allowed from the command
// line meanwhile may have added a repository: gathering with the older
// settings would send a day that lost its commits.
func TestJobGathersWithCurrentSettings(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	cfg := sandbox(t)
	repo := filepath.Join(os.Getenv("HOME"), "projects", "shop")
	for _, args := range [][]string{{"init", "-q", repo}, {"-C", repo, "config", "user.name", "Sandbox Dev"}, {"-C", repo, "config", "user.email", "dev@sandbox.invalid"},
		{"-C", repo, "commit", "-q", "--allow-empty", "-m", "Add the checkout flow"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	// A hub that is not there: the day is gathered and kept here all the same.
	cfg.Role, cfg.Host, cfg.HubURL, cfg.HubToken = "collector", "devbox", "http://127.0.0.1:1", "dbk_x"
	before := cfg
	cfg.Repos = []string{repo}
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	_, _ = doJob(before, Job{ID: "job_x", Capability: "collect.now"})
	var day Bundle
	raw, err := os.ReadFile(recordPath(time.Now().Format(dateFmt), "devbox"))
	if err != nil || json.Unmarshal(raw, &day) != nil || len(day.Commits) != 1 || day.Commits[0].Subject != "Add the checkout flow" {
		t.Fatalf("the day as gathered by a job handed over before the setting changed: %s %v", raw, err)
	}
}

// An argument a tool does not have is said, not dropped.
func TestToolsRefuseUnknownArguments(t *testing.T) {
	s := newHub(t)
	tok := s.token("agent", "briefs:write", "state:write")
	res, isErr := s.call(tok, "upload_attachment", map[string]any{"name": "label.pdf", "data_base64": "JVBERi0xLjQ="})
	text, _ := res["text"].(string)
	if !isErr || !strings.Contains(text, `no argument "data_base64"`) || !strings.Contains(text, "content_base64") {
		t.Fatalf("a misspelt argument: %v", res)
	}
	if files, _ := filepath.Glob(filepath.Join(homeDir(), "attachments", "*")); len(files) != 0 {
		t.Fatal("and nothing was done with the rest of the call")
	}
	if res, isErr := s.call(tok, "list_briefs", map[string]any{"stauts": "active", "tag": "x"}); !isErr || !strings.Contains(fmt.Sprint(res["text"]), `no argument "stauts", "tag".`) || !strings.Contains(fmt.Sprint(res["text"]), "it takes: kind, project, status") {
		t.Fatalf("unknown arguments are named: %v", res)
	}
	if res, isErr := s.call(tok, "upload_attachment", map[string]any{"name": "label.pdf", "content_base64": "JVBERi0xLjQ="}); isErr || at(res, "attachment", "id") == nil {
		t.Fatalf("the right name works: %v", res)
	}
	// Every tool's schema lists every argument its own examples use.
	for _, tool := range mcpTools() {
		if _, ok := tool.Schema["properties"].(props); !ok {
			t.Errorf("%s: its schema has no properties to check arguments against", tool.Name)
		}
		for _, also := range tool.Also {
			if _, listed := tool.Schema["properties"].(props)[also]; listed {
				t.Errorf("%s: %s is offered and also taken unoffered", tool.Name, also)
			}
		}
	}
}

// A device's token is the device's: listed with it, and gone with it.
func TestDeviceTokenBelongsToItsDevice(t *testing.T) {
	s := newHub(t)
	_, secret, err := addDevice("devbox", byYou)
	if err != nil {
		t.Fatal(err)
	}
	s.token("muse", "briefs:write")
	shown := decode(t, s.page("GET", "/api/tokens", nil))
	if list := shown["tokens"].([]any); len(list) != 1 || at(list[0], "name") != "muse" {
		t.Fatalf("the agents' tokens: %v", shown["tokens"])
	}
	if _, err := removeToken("devbox", byYou); err == nil || !strings.Contains(err.(*CLIError).Hint, "device rm devbox") {
		t.Fatalf("a device's token taken back on its own: %v", err)
	}
	if _, ok := findToken(secret); !ok {
		t.Fatal("the device still sends")
	}
	if err := removeDevice("devbox", byYou); err != nil {
		t.Fatal(err)
	}
	if _, ok := findToken(secret); ok {
		t.Fatal("a removed device's token still works")
	}
	if len(loadDevices()) != 0 || len(loadTokens()) != 1 {
		t.Fatalf("what is left: %d devices, %d tokens", len(loadDevices()), len(loadTokens()))
	}
}

// A hub set up on a server is told what is left to do by hand; a Mac, or a
// server that is already reachable over HTTPS, is told nothing.
func TestServerNextSteps(t *testing.T) {
	cfg := sandbox(t)
	cfg.Role, cfg.Listen, cfg.SummarizerCmd = "hub", "local", "none"
	if got := serverNextSteps(cfg, "darwin"); got != "" {
		t.Fatalf("a Mac is not a server: %q", got)
	}
	got := serverNextSteps(cfg, "linux")
	for _, want := range []string{"public_url", "listen public", "bind 127.0.0.1", "daybook access", "summarizer_device", "docs/self-hosting.md"} {
		if !strings.Contains(got, want) {
			t.Fatalf("the steps leave out %q:\n%s", want, got)
		}
	}
	cfg.SummarizerCmd = "claude -p"
	if got := serverNextSteps(cfg, "linux"); strings.Contains(got, "summarizer_device") {
		t.Fatalf("a server with its own AI command line needs no other writer:\n%s", got)
	}
	cfg.Listen, cfg.PublicURL = "public", "https://daybook.example.com"
	if got := serverNextSteps(cfg, "linux"); got != "" {
		t.Fatalf("nothing is left to do: %q", got)
	}
	cfg.Role = "collector"
	cfg.Listen, cfg.PublicURL = "local", ""
	if got := serverNextSteps(cfg, "linux"); got != "" {
		t.Fatalf("a collector is not a server: %q", got)
	}
}

// Changing where the page listens starts it again, when it is kept running.
func TestListenChangeRestartsThePage(t *testing.T) {
	cfg := sandbox(t)
	launch := t.TempDir()
	t.Setenv("DAYBOOK_LAUNCH_DIR", launch)
	cfg.Role = "hub"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		c := &Ctx{Args: args}
		_, text, err := cmdConfigChange(c, "set")
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if got := run("bind", "127.0.0.1"); strings.Contains(got, "started again") {
		t.Fatalf("nothing keeps the page running yet: %q", got)
	}
	if err := installSchedule(cfg); err != nil {
		t.Fatal(err)
	}
	if got := run("listen", "public"); !strings.Contains(got, "started again") {
		t.Fatalf("the page listens elsewhere only after it starts again: %q", got)
	}
	if got := run("language", "en"); strings.Contains(got, "started again") {
		t.Fatalf("an ordinary setting restarts nothing: %q", got)
	}
}

// An agent can make a theme out of colours, and out of nothing else: a
// stylesheet from outside could hide what the page asks the user to decide.
func TestThemeFromColours(t *testing.T) {
	s := newHub(t)
	admin := s.token("stylist", "admin:write")
	light := map[string]any{"bg": "#f6fbf7", "panel": "#ebf5ee", "line": "#d3e6d9", "text": "#1d2a22", "dim": "#5f7265", "accent": "#236b43", "accent_soft": "#d9efe1"}
	dark := map[string]any{"bg": "#131a16", "panel": "#1a231d", "line": "#2a372f", "text": "#e2ece5", "dim": "#8fa396", "accent": "#6fd39a", "accent_soft": "#1d3526"}
	with := func(base map[string]any, k, v string) map[string]any {
		out := map[string]any{}
		for key, val := range base {
			out[key] = val
		}
		out[k] = v
		return out
	}

	res, isErr := s.call(admin, "save_theme", map[string]any{"name": "Mint", "light": light, "dark": dark})
	if isErr || res["id"] != "mint" || res["in_use"] != true {
		t.Fatalf("a theme of seven colours: %v", res)
	}
	if got := loadConfig().Theme; got != "mint" {
		t.Fatalf("the page uses it: %q", got)
	}
	th, ok := userTheme("mint")
	if !ok || !strings.Contains(th.CSS, "--accent: #236b43") || !strings.Contains(th.CSS, ":root[data-dark]") {
		t.Fatalf("it is written from the colours: %+v", th)
	}
	logged := false
	for _, e := range readJSONL[AuditEntry](auditPath()) {
		logged = logged || (e.Action == "theme.save" && e.Target == "mint" && e.Actor == "agent:stylist")
	}
	if !logged {
		t.Fatal("and it is in the audit log under the agent's name")
	}

	// Saved without switching.
	if res, isErr := s.call(admin, "save_theme", map[string]any{"name": "Mint two", "light": light, "dark": dark, "use": false}); isErr || res["in_use"] != false || loadConfig().Theme != "mint" {
		t.Fatalf("use false keeps the theme in use: %v", res)
	}

	for name, args := range map[string]map[string]any{
		"a stylesheet":         {"name": "x", "light": light, "dark": dark, "css": "body { display: none }"},
		"a colour by name":     {"name": "x", "light": with(light, "accent", "red"), "dark": dark},
		"more than a colour":   {"name": "x", "light": with(light, "bg", "#fff; } body { display: none"), "dark": dark},
		"a colour left out":    {"name": "x", "light": map[string]any{"bg": "#ffffff", "text": "#000000"}, "dark": dark},
		"a colour not offered": {"name": "x", "light": with(light, "warn", "#ff0000"), "dark": dark},
		"text nobody can read": {"name": "x", "light": with(light, "text", "#f0f5f1"), "dark": dark},
		"dim nobody can read":  {"name": "x", "light": light, "dark": with(dark, "dim", "#1c2520")},
		"a built-in theme":     {"name": "x", "id": "ocean", "light": light, "dark": dark},
		"no name":              {"name": " ", "light": light, "dark": dark},
	} {
		if res, isErr := s.call(admin, "save_theme", args); !isErr {
			t.Errorf("%s was taken: %v", name, res)
		}
	}
	if _, ok := userTheme("x"); ok {
		t.Fatal("a refused theme is not saved")
	}

	// It is the hub's own: a token for boards does not have it.
	listed, _ := s.rpc(s.token("painter", "boards:write"), `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "MCP-Protocol-Version", "2025-06-18")
	if raw, _ := json.Marshal(listed); strings.Contains(string(raw), "save_theme") || !strings.Contains(string(raw), "create_widget") {
		t.Fatal("save_theme is offered without admin")
	}
}

// The check a theme has to pass is one the built-in themes pass.
func TestBuiltinThemesAreReadable(t *testing.T) {
	block := regexp.MustCompile(`(?s)(:root(?:\[data-dark\])?) \{(.*?)\}`)
	colour := regexp.MustCompile(`--([a-z-]+): (#[0-9a-f]{6});`)
	seen := 0
	for _, th := range builtinThemes {
		for _, b := range block.FindAllStringSubmatch(th.CSS, -1) {
			v := map[string]string{}
			for _, c := range colour.FindAllStringSubmatch(b[2], -1) {
				v[c[1]] = c[2]
			}
			p := palette{bg: v["bg"], panel: v["panel"], line: v["line"], text: v["text"], dim: v["dim"], accent: v["accent"], soft: v["accent-soft"]}
			if err := p.readable(); err != nil {
				t.Errorf("%s %s: %v", th.ID, b[1], err)
			}
			seen++
		}
	}
	if seen < 10 {
		t.Fatalf("only %d palettes were read", seen)
	}
	if c := contrast("#000000", "#ffffff"); c < 20.9 || c > 21.1 {
		t.Fatalf("black on white is 21, not %.2f", c)
	}
}

// Root in a folder that is somebody's is refused; root in its own folder, and
// anybody else anywhere, is not.
func TestRootInAnothersFolder(t *testing.T) {
	dir := t.TempDir()
	me := os.Geteuid()
	if me == 0 {
		t.Skip("the test itself runs as root")
	}
	err := rootInAnothersFolder(0, dir)
	if err == nil {
		t.Fatal("root in a folder that belongs to someone else was let through")
	}
	var ce *CLIError
	if !errors.As(err, &ce) || !strings.Contains(ce.Hint, "sudo -u "+accountName(me)) {
		t.Fatalf("the refusal does not say who to run it as: %v", err)
	}
	if err := rootInAnothersFolder(me, dir); err != nil {
		t.Fatalf("the folder's own account was refused: %v", err)
	}
	if err := rootInAnothersFolder(0, filepath.Join(dir, "not-there")); err != nil {
		t.Fatalf("a folder that does not exist yet was refused: %v", err)
	}
}

// doctor names files in the folder that belong to another account.
func TestStrangersIn(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "briefs"), 0o755)
	os.WriteFile(filepath.Join(dir, "audit.jsonl"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "briefs", "a.json"), nil, 0o644)
	if got := strangersIn(dir, os.Geteuid(), 3); len(got) != 0 {
		t.Fatalf("our own files were called someone else's: %v", got)
	}
	// Seen from another account, everything here is a stranger's; the list stops at max.
	got := strangersIn(dir, os.Geteuid()+1, 2)
	if len(got) != 2 || got[0] != "." || filepath.IsAbs(got[1]) {
		t.Fatalf("want the first two, as paths inside the folder; got %v", got)
	}
}

// On a Mac that joined a hub the menu bar asks this computer how sending
// goes, besides the day at a glance (which comes from the hub:
// TestAJoinedMachinesGlanceComesFromItsHub).
func TestCollectorGlance(t *testing.T) {
	forgetHubGlance()
	t.Cleanup(forgetHubGlance)
	cfg := sandbox(t)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"ok": true})
	}))
	cfg.Role, cfg.HubURL, cfg.HubToken = "collector", hub.URL, "dbk_device"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	glance := func() map[string]any {
		req := httptest.NewRequest("GET", "/api/glance", nil)
		req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
		rec := httptest.NewRecorder()
		newServer(7788).ServeHTTP(rec, req)
		var g map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &g) != nil {
			t.Fatalf("glance: %d %s", rec.Code, rec.Body.String())
		}
		return g
	}
	c := glance()["collector"].(map[string]any)
	if c["ok_at"] != nil || c["error"] != "" || !strings.HasPrefix(hub.URL, "http://"+c["hub_host"].(string)) {
		t.Fatalf("before anything was sent: %v", c)
	}
	if _, err := pushOnce(loadConfig(), 1); err != nil {
		t.Fatal(err)
	}
	g := glance()
	c = g["collector"].(map[string]any)
	if c["ok_at"] == nil || c["error"] != "" {
		t.Fatalf("after a push that worked: %v", c)
	}
	// The day is there as well, empty where the hub says nothing about it.
	if _, ok := g["activity"].([]any); !ok || g["carryover"] == nil {
		t.Fatalf("a joined machine's glance has no day in it: %v", g)
	}
	// The hub goes away: the failure is kept, and so is when it last worked.
	hub.Close()
	if err := appendJSONL(todosPath(), Todo{ID: "todo_1", Time: time.Now(), Text: "something to send"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pushOnce(loadConfig(), 1); err == nil {
		t.Fatal("a push to a hub that is gone did not fail")
	}
	c = glance()["collector"].(map[string]any)
	if c["error"] == "" || c["ok_at"] == nil {
		t.Fatalf("after a push that failed: %v", c)
	}
	// What the hub asked for and nobody answered is listed in words made here.
	raw, _ := json.Marshal(map[string]string{"path": "~/code"})
	changeLocalJobs(func(all *[]localJob) {
		*all = append(*all, localJob{Job: Job{ID: "job_1", Capability: "source.discover", Params: raw, Status: jobAwaiting, Expires: time.Now().Add(time.Hour)}},
			localJob{Job: Job{ID: "job_2", Capability: "source.discover", Params: raw, Status: jobAwaiting, Expires: time.Now().Add(time.Hour)}, Decision: "allow"})
	})
	w := glance()["collector"].(map[string]any)["waiting"].([]any)
	if len(w) != 1 || w[0].(map[string]any)["id"] != "job_1" || !strings.Contains(w[0].(map[string]any)["what"].(string), "~/code") {
		t.Fatalf("waiting jobs: %v", w)
	}
}

// push_detail is gone. A machine that was told to send less must not send
// everything because it was updated: it sends nothing until its owner says so.
func TestAMachineSetToSendLessSendsNothingUntilItsOwnerSaysSo(t *testing.T) {
	cfg := sandbox(t)
	sent := 0
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/ingest" {
			sent++
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	}))
	defer hub.Close()
	cfg.Role, cfg.HubURL, cfg.HubToken = "collector", hub.URL, "dbk_device"
	set := func(level string) {
		t.Helper()
		if err := saveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		readJSONFile(configPath(), &m)
		m["push_detail"] = level
		if err := writeJSON(configPath(), m); err != nil {
			t.Fatal(err)
		}
	}
	if err := appendJSONL(todosPath(), Todo{ID: "todo_1", Time: time.Now(), Text: "something to send"}); err != nil {
		t.Fatal(err)
	}
	for _, level := range []string{"short", "counts"} {
		set(level)
		// Changing another setting does not lose it.
		c := loadConfig()
		if err := configSet(&c, "language", "en", "set"); err != nil || saveConfig(c) != nil {
			t.Fatalf("another setting: %v", err)
		}
		if _, err := pushOnce(loadConfig(), 1); err == nil || sent != 0 {
			t.Fatalf("%s: sent %d, %v", level, sent, err)
		}
		if st := loadPushStatus(); !strings.Contains(st.Error, "nothing is sent") {
			t.Fatalf("%s: what is kept of it: %+v", level, st)
		}
		said := false
		for _, k := range collectorChecks(loadConfig()) {
			said = said || k.Name == "sending" && k.State == "problem" && strings.Contains(k.Fix, "config reset push_detail")
		}
		if !said {
			t.Fatalf("%s: doctor does not say why nothing is sent", level)
		}
	}
	// Nobody but the owner, at that machine, lets it go.
	c := loadConfig()
	if err := configSet(&c, "push_detail", "full", "set"); err == nil {
		t.Fatal("the leftover can be set like a setting")
	}
	if code := run([]string{"config", "reset", "push_detail"}); code != 0 {
		t.Fatalf("config reset push_detail: %d", code)
	}
	if _, err := pushOnce(loadConfig(), 1); err != nil || sent == 0 {
		t.Fatalf("after the owner said so: sent %d, %v", sent, err)
	}
	// full is what every machine does now.
	set("full")
	if err := heldBack(loadConfig()); err != nil {
		t.Fatalf("full: %v", err)
	}
}

// The user can throw a brief away and bring it back; nobody else can. What
// is removed for good takes the files only it showed.
func TestBriefTrash(t *testing.T) {
	s := newHub(t)
	tok := s.token("agent", "briefs:write")
	file := decode(t, s.agent(tok, "POST", "/api/attachments?name=label.pdf", []byte("%PDF-1.4 label")))
	fileID := at(file, "attachment", "id").(string)
	shared := decode(t, s.agent(tok, "POST", "/api/attachments?name=both.pdf", []byte("%PDF-1.4 both")))
	sharedID := at(shared, "attachment", "id").(string)
	made := decode(t, s.agent(tok, "POST", "/api/briefs", map[string]any{"title": "Return the jacket", "idempotency_key": "k1",
		"checklist": []string{"print"}, "attachments": []map[string]string{{"id": fileID}, {"id": sharedID}}}))
	id := at(made, "brief", "id").(string)
	other := decode(t, s.agent(tok, "POST", "/api/briefs", map[string]any{"title": "Other", "attachments": []map[string]string{{"id": sharedID}}}))
	if at(other, "brief", "id") == nil {
		t.Fatalf("second brief: %v", other)
	}

	// No token deletes, whatever it may write, and none sees the trash.
	for _, try := range [][2]string{{"DELETE", "/api/briefs/" + id}, {"GET", "/api/trash/briefs"}, {"POST", "/api/trash/briefs/" + id + "/restore"}, {"DELETE", "/api/trash/briefs/" + id}} {
		if rec := s.agent(s.token("all-"+newID(), "all"), try[0], try[1], nil); rec.Code == 200 {
			t.Fatalf("a token was let through %s %s", try[0], try[1])
		}
	}
	if _, err := readBrief(id); err != nil {
		t.Fatal("a token's try removed the brief")
	}

	// The page does. The brief leaves every list and the agent is told why.
	if rec := s.page("DELETE", "/api/briefs/"+id, nil); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	list := decode(t, s.page("GET", "/api/briefs?status=all", nil))
	if len(list["briefs"].([]any)) != 1 || at(list, "counts", "deleted") != float64(1) {
		t.Fatalf("after deleting: %v", list)
	}
	if rec := s.agent(tok, "GET", "/api/briefs/"+id, nil); rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), "user deleted") {
		t.Fatalf("an agent asking for a deleted brief: %d %s", rec.Code, rec.Body.String())
	}
	if rec := s.agent(tok, "POST", "/api/briefs", map[string]any{"title": "Return the jacket", "idempotency_key": "k1", "checklist": []string{"print"}}); rec.Code != http.StatusGone {
		t.Fatalf("the same request again filed the deleted brief anew: %d %s", rec.Code, rec.Body.String())
	}
	if len(searchBriefs("jacket", 10)) != 0 {
		t.Fatal("a deleted brief is still found by search")
	}
	trash := decode(t, s.page("GET", "/api/trash/briefs", nil))
	if at(trash, "briefs", 0, "id") != id || at(trash, "briefs", 0, "deleted_at") == nil {
		t.Fatalf("the trash: %v", trash)
	}
	// Its file is still there, for it can come back; a sweep leaves both alone.
	sweepStorage(time.Now().Add(24 * time.Hour))
	if _, ok := attachmentMeta(fileID); !ok {
		t.Fatal("the file of a brief in the trash was swept")
	}

	// Back as it was, version history and all.
	back := decode(t, s.page("POST", "/api/trash/briefs/"+id+"/restore", nil))
	if at(back, "brief", "title") != "Return the jacket" || at(back, "brief", "deleted_at") != nil || len(at(back, "brief", "attachments").([]any)) != 2 {
		t.Fatalf("restored: %v", back)
	}
	log := decode(t, s.page("GET", "/api/briefs/"+id, nil))["log"].([]any)
	if at(log[0], "action") != "restored" || at(log[1], "action") != "deleted" {
		t.Fatalf("the brief's own log: %v", log[:2])
	}

	// Past its days in the trash it goes for good, with the file only it
	// showed; the one another brief shows stays.
	s.page("DELETE", "/api/briefs/"+id, nil)
	if briefs, _ := sweepStorage(time.Now().Add((trashDays - 1) * 24 * time.Hour)); briefs != 0 {
		t.Fatal("swept before its time")
	}
	if briefs, _ := sweepStorage(time.Now().Add((trashDays + 1) * 24 * time.Hour)); briefs != 1 {
		t.Fatal("not swept after its time")
	}
	if _, ok := attachmentMeta(fileID); ok {
		t.Fatal("the file only the removed brief showed is still stored")
	}
	if _, ok := attachmentMeta(sharedID); !ok {
		t.Fatal("a file another brief shows was removed")
	}
	if rec := s.page("POST", "/api/trash/briefs/"+id+"/restore", nil); rec.Code == 200 {
		t.Fatal("a brief removed for good came back")
	}
	actions := ""
	for _, a := range readJSONL[AuditEntry](auditPath()) {
		actions += a.Action + " "
	}
	for _, want := range []string{"brief.delete", "brief.restore", "brief.purge"} {
		if !strings.Contains(actions, want) {
			t.Errorf("the audit log has no %s: %s", want, actions)
		}
	}
}

// A file nothing shows is kept a week, then removed; and uploads stop at the
// room the hub was given.
func TestFilesRoom(t *testing.T) {
	s := newHub(t)
	tok := s.token("agent", "briefs:write")
	up := func(name string, size int) *httptest.ResponseRecorder {
		return s.agent(tok, "POST", "/api/attachments?name="+name, bytes.Repeat([]byte("x"), size))
	}
	orphan := at(decode(t, up("stray.bin", 1000)), "attachment", "id").(string)
	now := time.Now()
	sweepStorage(now)
	if m, ok := attachmentMeta(orphan); !ok || m.Orphaned.IsZero() {
		t.Fatal("a file nothing shows was not marked")
	}
	// Shown after all: the mark goes.
	made := decode(t, s.agent(tok, "POST", "/api/briefs", map[string]any{"title": "x", "attachments": []map[string]string{{"id": orphan}}}))
	sweepStorage(now.Add(time.Hour))
	if m, _ := attachmentMeta(orphan); !m.Orphaned.IsZero() {
		t.Fatal("a file a brief shows is still marked")
	}
	// The user takes it off the brief: marked again, kept a week, then gone.
	s.page("PATCH", "/api/briefs/"+at(made, "brief", "id").(string), map[string]any{"attachments": []any{}, "checklist": []string{"keep it"}})
	sweepStorage(now.Add(2 * time.Hour))
	if _, files := sweepStorage(now.Add((orphanDays - 1) * 24 * time.Hour)); files != 0 {
		t.Fatal("removed before its week")
	}
	if _, files := sweepStorage(now.Add((orphanDays + 1) * 24 * time.Hour)); files != 1 {
		t.Fatal("not removed after its week")
	}

	// The room is counted in megabytes; the upload that reaches it is the last.
	cfg := loadConfig()
	cfg.AttachmentsMaxMB = 1
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if rec := up("a.bin", 700<<10); rec.Code != 200 {
		t.Fatalf("an upload that fits: %d %s", rec.Code, rec.Body.String())
	}
	rec := up("b.bin", 700<<10)
	if rec.Code != http.StatusInsufficientStorage || !strings.Contains(rec.Body.String(), "only the user can make room") {
		t.Fatalf("an upload past the room: %d %s", rec.Code, rec.Body.String())
	}
	if n, _ := filesKept(); n != 1 {
		t.Fatalf("the refused upload was kept: %d files", n)
	}
	st := decode(t, s.page("GET", "/api/storage", nil))
	if st["files"] != float64(1) || st["max_bytes"] != float64(1<<20) {
		t.Fatalf("storage: %v", st)
	}
	found := false
	for _, c := range storageChecks(loadConfig()) {
		found = found || c.Name == "files"
	}
	if !found {
		t.Fatal("doctor says nothing about the files")
	}
}

// On a collector `daybook brief` acts on the hub it joined: a brief filed
// there is where the user reads it.
func TestBriefCommandsReachTheHub(t *testing.T) {
	s := newHub(t)
	tok := s.token("devbox", deviceScopes...)
	hubHome := os.Getenv("DAYBOOK_HOME")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// As from elsewhere: the collector is another machine, with a data
		// folder of its own. Both live in this process, so the hub answers in
		// its folder and hands the collector's back before the answer leaves.
		r.RemoteAddr = "203.0.113.9:1"
		mine := os.Getenv("DAYBOOK_HOME")
		os.Setenv("DAYBOOK_HOME", hubHome)
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, r)
		os.Setenv("DAYBOOK_HOME", mine)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
	}))
	defer srv.Close()
	file := filepath.Join(t.TempDir(), "label.pdf")
	os.WriteFile(file, []byte("%PDF-1.4 label"), 0o644)

	// The collector is a second data folder.
	t.Setenv("DAYBOOK_HOME", t.TempDir())
	cfg := defaultConfig()
	cfg.Role, cfg.Host, cfg.HubURL, cfg.HubToken = "collector", "devbox", srv.URL, tok
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (map[string]any, string) {
		t.Helper()
		cmd, rest := findCmd(commands(), args)
		ctx, err := parse(cmd, rest)
		if err != nil {
			t.Fatal(err)
		}
		res, text, err := cmd.Run(ctx)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return mustJSON(t, res), text
	}
	res, text := run("brief", "add", "--title", "Return the jacket", "--check", "print", "--check", "drop off", "--attach", file, "--key", "k1")
	id, _ := at(res, "brief", "id").(string)
	if id == "" || !strings.Contains(text, "Filed: Return the jacket") {
		t.Fatalf("add: %v %s", res, text)
	}
	if entries, _ := os.ReadDir(briefsDir()); len(entries) != 0 {
		t.Fatal("the brief was also written on the collector")
	}
	if res, _ := run("brief", "add", "--title", "Return the jacket", "--check", "print", "--key", "k1"); at(res, "created") != false || at(res, "brief", "id") != id {
		t.Fatalf("the same command again: %v", res)
	}
	if _, text := run("brief", "list"); !strings.Contains(text, id) {
		t.Fatalf("list: %s", text)
	}
	if _, text := run("brief", "check", id, "1"); text != "1 of 2 done." {
		t.Fatalf("check: %s", text)
	}
	if _, text := run("brief", "show", id); !strings.Contains(text, "label.pdf") || !strings.Contains(text, "drop off") {
		t.Fatalf("show: %s", text)
	}
	if _, text := run("brief", "status", id, "done"); !strings.Contains(text, "is now done") {
		t.Fatalf("status: %s", text)
	}
	cmd, rest := findCmd(commands(), []string{"brief", "rm", id})
	ctx, _ := parse(cmd, rest)
	if _, _, err := cmd.Run(ctx); err == nil {
		t.Fatal("a collector threw a brief away")
	}

	// On the hub it is there, by the device's name, with its file.
	t.Setenv("DAYBOOK_HOME", hubHome)
	b, err := readBrief(id)
	if err != nil || b.SourceAgent != "devbox" || b.Status != briefDone || len(b.Attachments) != 1 || !b.Checklist[0].Done {
		t.Fatalf("on the hub: %+v %v", b, err)
	}
}

// The hub may ask a machine to update itself. The hub decides when and nothing
// else: the machine reads its own release feed, installs only what the release
// key signed, says how it went, and only then restarts what told the hub.
func TestHubAsksACollectorToUpdate(t *testing.T) {
	newHub(t)
	if _, _, err := addDevice("devbox", byYou); err != nil {
		t.Fatal(err)
	}
	j, err := askDevice("devbox", "collector.update", nil, "agent:muse")
	if err != nil || j.Status != jobPending || j.Approval {
		t.Fatalf("asked without anyone at that machine: %+v, %v", j, err)
	}
	listed := false
	for _, k := range askedKinds() {
		listed = listed || k["capability"] == "collector.update"
	}
	if !listed {
		t.Fatal("an agent is told it can ask for it")
	}

	// On the machine.
	cfg := sandbox(t)
	bin := installedCopy(t)
	var said []string
	var last any
	oldRestart := restartApart
	restartApart = func(install, string) { said = append(said, "restart") }
	t.Cleanup(func() { restartApart = oldRestart })
	report := func(status string, result any, problem string) {
		said = append(said, status)
		last = result
		if problem != "" {
			last = problem
		}
	}
	run := func(feed string) string {
		said, last = nil, nil
		t.Setenv("DAYBOOK_UPDATE_FEED", feed)
		runJob(cfg, Job{ID: j.ID, Capability: "collector.update"}, report)
		return strings.Join(said, " ")
	}
	installedNow := func() string {
		out, _ := exec.Command(bin, "--version").Output()
		return strings.TrimSpace(string(out))
	}

	// What the hub sent with the job decides nothing: a tampered release is
	// refused by the key in this copy, and the old version stays.
	if got := run(releaseServer(t, "99.0.0", true)); got != "running failed" || !strings.Contains(fmt.Sprint(last), "not signed") || installedNow() != "old" {
		t.Fatalf("a release that does not match its signature: %s, %v, installed %q", got, last, installedNow())
	}
	// Nothing newer: done, and nothing is restarted.
	if got := run(releaseServer(t, "0.0.1", false)); got != "running done" || last.(map[string]any)["updated"] != false || installedNow() != "old" {
		t.Fatalf("an older release: %s, %v", got, last)
	}
	// A machine that was told not to reach out for releases stays that way.
	cfg.UpdateCheck = "off"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if got := run(releaseServer(t, "99.0.0", false)); got != "running failed" || !strings.Contains(fmt.Sprint(last), "update_check is off") || installedNow() != "old" {
		t.Fatalf("with update_check off: %s, %v", got, last)
	}
	cfg.UpdateCheck = "on"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	// A signed, newer release: installed, reported, and then the restart.
	if got := run(releaseServer(t, "99.0.0", false)); got != "running done restart" || last.(map[string]any)["version"] != "99.0.0" || installedNow() != "99.0.0" {
		t.Fatalf("a signed release: %s, %v, installed %q", got, last, installedNow())
	}
}

// Daybook files no to-dos any more. One that a collector of an older version
// still sends is not dropped: it becomes a note of its day, once.
func TestAnOldCollectorsToDoIsKeptAsANote(t *testing.T) {
	s := newHub(t)
	_, secret, err := addDevice("devbox", byYou)
	if err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)
	body := ingestBody{Device: hello{Version: "0.1.25"}, Todos: []Todo{{ID: "todo_1", Time: when, Text: "Call the bank"}, {ID: "todo_2", Time: when, Text: "  "}}}
	for range 2 {
		if rec := s.agent(secret, "POST", "/api/ingest", body); rec.Code != 200 {
			t.Fatalf("ingest: %d %s", rec.Code, rec.Body)
		}
	}
	notes := dayNotes(loadConfig(), "2026-12-24")
	if len(notes) != 1 || notes[0].Text != "To-do: Call the bank" {
		t.Fatalf("the to-do of an older collector: %+v", notes)
	}
	// The command is gone, and says where a to-do belongs now.
	if findCmd, _ := findCmd(commands(), []string{"todo", "x"}); findCmd != nil {
		t.Fatal("`daybook todo` is still a command")
	}
	if code := run([]string{"todo", "x"}); code != exitUsage {
		t.Fatalf("`daybook todo` exits %d", code)
	}
	for _, kind := range []string{"todo.add"} {
		if _, ok := jobKinds[kind]; ok {
			t.Fatalf("%s can still be asked of a device", kind)
		}
	}
}

// A source is on its way out as an answer while it is being read for the
// first time, so tidying a recipe must not touch the one it was given.
func TestCleaningARecipeLeavesTheCallersAlone(t *testing.T) {
	given := Recipe{
		Endpoint: " https://example.com/api ",
		Headers:  map[string]string{"X-Team": "  growth  "},
		Extract:  []Extract{{Label: "  DAU ", Path: " $.data.dau "}},
	}
	got, err := cleanRecipe("url_json", given)
	if err != nil {
		t.Fatal(err)
	}
	if got.Extract[0].Label != "DAU" || got.Headers["X-Team"] != "growth" {
		t.Fatalf("not tidied: %+v", got)
	}
	if given.Extract[0].Label != "  DAU " || given.Extract[0].Path != " $.data.dau " || given.Headers["X-Team"] != "  growth  " {
		t.Fatalf("the caller's recipe was rewritten: %+v", given)
	}
}

// A program on the same machine that read the key in the data folder is let
// in where a public hub lets nobody in for being local. Nobody else is: not
// a wrong key, not the right key from elsewhere, not the right key passed
// on by a proxy.
func TestTheLocalKeyLetsThisMachinesProgramsIn(t *testing.T) {
	s := newHub(t)
	cfg := loadConfig()
	cfg.Listen = "public"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ask := func(remote, key string, headers ...string) int {
		req := httptest.NewRequest("GET", "/api/config", nil)
		req.Host, req.RemoteAddr = "127.0.0.1:7788", remote
		if key != "" {
			req.Header.Set("X-Daybook-Local", key)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, req)
		return rec.Code
	}
	key := localKey()
	if info, err := os.Stat(localKeyPath()); err != nil || info.Mode().Perm() != 0o600 || len(key) < 32 {
		t.Fatalf("the key file: %v %v", info, err)
	}
	if localKey() != key {
		t.Fatal("the key changed between two reads")
	}
	for name, c := range map[string]struct {
		got, want int
	}{
		"no key":                    {ask("127.0.0.1:1", ""), 401},
		"the key, from here":        {ask("127.0.0.1:1", key), 200},
		"a wrong key":               {ask("127.0.0.1:1", strings.Repeat("0", len(key))), 401},
		"the key, from elsewhere":   {ask("203.0.113.9:1", key), 401},
		"the key, through a proxy":  {ask("127.0.0.1:1", key, "X-Forwarded-For", "203.0.113.9"), 401},
		"the key, by the Forwarded": {ask("127.0.0.1:1", key, "Forwarded", "for=203.0.113.9"), 401},
	} {
		if c.got != c.want {
			t.Errorf("%s: %d, want %d", name, c.got, c.want)
		}
	}
	if !notInBackup["local.key"] {
		t.Error("the key would go into a backup")
	}
}

// The page asks the model one word from the server's own process, which on
// a server is the only place that has what the AI command line signs in with.
func TestThePageCanTryTheModel(t *testing.T) {
	s := newHub(t)
	try := func(cmd string) map[string]any {
		t.Helper()
		cfg := loadConfig()
		cfg.SummarizerCmd = cmd
		if err := saveConfig(cfg); err != nil {
			t.Fatal(err)
		}
		rec := s.page("POST", "/api/status/model", nil)
		if rec.Code != 200 {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		return decode(t, rec)
	}
	if res := try("none"); at(res, "check", "state") != "off" {
		t.Fatalf("with no model: %v", res)
	}
	if res := try(`cat > /dev/null; echo ok`); at(res, "check", "state") != "ok" {
		t.Fatalf("with a model that answers: %v", res)
	}
	res := try(`cat > /dev/null; echo "Not logged in · Please run /login" >&2; exit 1`)
	if detail, _ := at(res, "check", "detail").(string); at(res, "check", "state") != "problem" || !strings.Contains(detail, "Not logged in") {
		t.Fatalf("with a model that is not signed in: %v", res)
	}
	// It is the page's own: no token reaches it.
	if rec := s.agent(s.token("operator", "all", "admin:write"), "POST", "/api/status/model", nil); rec.Code != 403 {
		t.Fatalf("a token asked the model: %d", rec.Code)
	}
}

// A brief is written as freely as its content asks: a part needs no heading,
// a line of its own places a picture in the text, and a cover goes on top.
func TestABriefIsWrittenFreely(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "briefs:write")
	upload := func(name, mimeType string, raw []byte) string {
		t.Helper()
		rec := s.upload(tok, "/api/attachments", name, mimeType, raw)
		id, _ := at(decode(t, rec), "attachment", "id").(string)
		if rec.Code != 200 || id == "" {
			t.Fatalf("upload %s: %d %s", name, rec.Code, rec.Body)
		}
		return id
	}
	gate, lane, ticket := upload("gate.png", "image/png", onePixel), upload("lane.png", "image/png", onePixel), upload("ticket.pdf", "application/pdf", []byte("%PDF-1.4 ticket"))

	// Pictures placed in the text become the brief's files without being
	// listed; the part has no heading; the cover is one of them.
	res, isErr := s.call(tok, "create_brief", map[string]any{"title": "京都三日", "cover": gate,
		"sections": []map[string]any{{"body_md": "## 第一天\n\n清晨的伏见稻荷。\n\n![千本鸟居](" + gate + ")\n![小巷](" + lane + ")\n\n> 人少的时候最好。"}}})
	if isErr {
		t.Fatalf("a travelogue: %v", res)
	}
	id := at(res, "brief", "id").(string)
	b, _ := readBrief(id)
	if len(b.Attachments) != 2 || b.Attachments[0].ID != gate || b.Attachments[1].ID != lane || b.Cover != gate || b.Sections[0].Heading != "" {
		t.Fatalf("placed pictures and the cover: %+v", b)
	}
	if got := placedFiles(b.Sections); len(got) != 2 || got[0] != gate {
		t.Fatalf("placed: %v", got)
	}
	if sum := b.summary(); sum.Cover != gate || sum.Files != 2 || sum.Loose != 0 {
		t.Fatalf("the list entry carries the cover, and pictures in the text are not files on their own: %+v", sum)
	}
	// A file beside the text counts, and so does a picture once its line is
	// gone; a cover that is only the cover does not.
	loose := b
	loose.Attachments = append(append([]AttachmentRef{}, b.Attachments...), AttachmentRef{ID: ticket})
	if n := loose.summary().Loose; n != 1 {
		t.Fatalf("one file beside the text, counted %d", n)
	}
	loose.Sections = nil
	if n := loose.summary().Loose; n != 2 {
		t.Fatalf("nothing placed, a cover and two files, counted %d", n)
	}

	// A file that does not exist is said so to the one who wrote the line.
	res, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": id, "add_sections": []map[string]any{{"heading": "第二天", "body_md": "![岚山](att_0123456789ab)"}}})
	if !isErr || !strings.Contains(fmt.Sprint(res["text"]), "att_0123456789ab") {
		t.Fatalf("placing a file that is not there: %v", res)
	}
	// A picture inside a sentence, or from elsewhere, places nothing.
	res, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": id, "add_sections": []map[string]any{{"heading": "第二天", "body_md": "看 ![x](att_0123456789ab) 这里\n![远处](https://example.com/a.png)"}}})
	if isErr {
		t.Fatalf("an image that is no placement was refused: %v", res)
	}
	// The cover has to be a picture.
	if res, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": id, "cover": ticket}); !isErr || !strings.Contains(fmt.Sprint(res["text"]), "picture") {
		t.Fatalf("a PDF as the cover: %v", res)
	}
	// Taking the cover's file out takes the cover with it; an empty cover removes it.
	if res, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": id, "sections": []map[string]any{{"body_md": "只剩文字"}}, "attachments": []string{ticket}}); isErr {
		t.Fatalf("replacing the files: %v", res)
	}
	if b, _ = readBrief(id); b.Cover != "" || len(b.Attachments) != 1 {
		t.Fatalf("the cover outlived its file: %+v", b)
	}
	if res, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": id, "cover": lane}); isErr {
		t.Fatalf("a cover that was not among the files joins them: %v", res)
	}
	if res, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": id, "cover": ""}); isErr {
		t.Fatalf("removing the cover: %v", res)
	}
	if b, _ = readBrief(id); b.Cover != "" || len(b.Attachments) != 2 {
		t.Fatalf("after removing the cover: %+v", b)
	}

	// A model is shown a picture of the brief, and nothing that is not its.
	reader := s.token("reader", "briefs:read")
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "get_brief_photo", "arguments": map[string]any{"brief_id": id, "attachment_id": lane}}})
	rpc, _ := s.rpc(reader, string(raw), "MCP-Protocol-Version", "2025-06-18")
	if at(rpc, "result", "content", 1, "type") != "image" || at(rpc, "result", "content", 1, "data") != base64.StdEncoding.EncodeToString(onePixel) {
		t.Fatalf("a picture for a model: %v", cut(fmt.Sprint(rpc), 400))
	}
	if res, isErr = s.call(reader, "get_brief_photo", map[string]any{"brief_id": id, "attachment_id": ticket}); !isErr || !strings.Contains(fmt.Sprint(res["text"]), "not a picture") {
		t.Fatalf("a PDF for a model: %v", res)
	}
	if res, isErr = s.call(reader, "get_brief_photo", map[string]any{"brief_id": id, "attachment_id": gate}); !isErr {
		t.Fatalf("a file the brief no longer shows was handed over: %v", res)
	}

	// The journal's files stay the journal's: not into a brief by a listed
	// id, a placed line or a cover.
	today := time.Now().Format(dateFmt)
	rec := s.upload("", "/api/journal/files", "beach.png", "image/png", onePixel)
	beach, _ := at(decode(t, rec), "attachment", "id").(string)
	if rec := s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "海边", "attachment_ids": []string{beach}}); rec.Code != 200 {
		t.Fatalf("journal material: %d %s", rec.Code, rec.Body)
	}
	for what, args := range map[string]map[string]any{
		"listed": {"brief_id": id, "add_attachments": []string{beach}},
		"placed": {"brief_id": id, "add_sections": []map[string]any{{"body_md": "![海边](" + beach + ")"}}},
		"cover":  {"brief_id": id, "cover": beach},
	} {
		if res, isErr := s.call(tok, "update_brief", args); !isErr {
			t.Errorf("a journal photo went into a brief, %s: %v", what, res)
		}
	}

	// What a share link shows has the cover, and hands out the placed files.
	if _, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": id, "cover": lane, "sections": []map[string]any{{"body_md": "![小巷](" + lane + ")"}}}); isErr {
		t.Fatal("setting the cover again")
	}
	rec = s.page("POST", "/api/shares", map[string]any{"kind": shareBrief, "ref": id, "days": 7})
	link, _ := decode(t, rec)["link"].(string)
	path := link[strings.Index(link, "/s/"):]
	data := decode(t, s.anyone(path+"/data"))
	if at(data, "brief", "cover") != lane {
		t.Fatalf("the shared brief: %v", data)
	}
	if rec := s.anyone(path + "/files/" + lane); rec.Code != 200 || rec.Body.Len() != len(onePixel) {
		t.Fatalf("a placed picture through the link: %d", rec.Code)
	}

	// On the command line a part with no heading prints no empty heading.
	if b, _ = readBrief(id); strings.Contains(briefText(b), "## \n") {
		t.Fatalf("the text form: %q", briefText(b))
	}
}

// A model command that fails to sign in where a plan token was handed over
// is told apart from one that needs a login by hand.
func TestTheModelCheckExplainsASignInThatFailed(t *testing.T) {
	sandbox(t)
	script := filepath.Join(t.TempDir(), "model.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat > /dev/null\necho 'Not logged in · Please run /login' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig()
	cfg.SummarizerCmd = script
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	if c := modelCheck(cfg); c.State != "problem" || strings.Contains(c.Fix, "setup-token") || !strings.Contains(c.Fix, "log in") {
		t.Fatalf("with no token: %+v", c)
	}
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "a-token")
	if c := modelCheck(cfg); c.State != "problem" || !strings.Contains(c.Fix, "setup-token") || !strings.Contains(c.Fix, "bare mode") {
		t.Fatalf("with a plan token that was not taken: %+v", c)
	}
	// Another failure is not blamed on the token.
	if fix := modelFix("the model command failed (exit status 2): unknown option --frobnicate"); strings.Contains(fix, "setup-token") {
		t.Fatalf("an unknown option: %s", fix)
	}
}

// ---- whose settings are whose ----

// Every setting is one machine's own, and is about one thing: the page
// groups them by that and shows a machine only what applies to it.
func TestEverySettingHasItsPlace(t *testing.T) {
	groups := map[string]bool{"collect": true, "send": true, "write": true, "serve": true, "machine": true}
	seen := map[string]bool{}
	for _, k := range configKeys(defaultConfig()) {
		seen[k.Key] = true
		if !groups[k.Group] {
			t.Errorf("%s is in no group the page knows: %q", k.Key, k.Group)
		}
		if k.For != "" && k.For != "hub" && k.For != "collector" {
			t.Errorf("%s is for %q", k.Key, k.For)
		}
	}
	for key := range settingPlaces {
		if !seen[key] {
			t.Errorf("settingPlaces names %q, which is not a setting", key)
		}
	}
	// What a collector sends is the collector's; what the reports are
	// written with is the hub's.
	for key, want := range map[string]string{"hub_url": "collector", "report_times": "hub", "summarizer_device": "hub", "exclude": "", "scan_roots": ""} {
		if got := settingPlaces[key][1]; got != want {
			t.Errorf("%s is for %q, want %q", key, got, want)
		}
	}
}

// A collector tells its hub what it gathers, so the hub can show it and ask
// for a change, and keeps the names of its folders to itself.
func TestACollectorSaysWhatItGathersWithoutThePaths(t *testing.T) {
	s := newHub(t)
	_, secret, err := addDevice("devbox", byYou)
	if err != nil {
		t.Fatal(err)
	}
	their := defaultConfig()
	their.Disabled = []string{"lark", "cadence"}
	their.ScanRoots = []string{"/home/me/code", "/home/me/work"}
	their.Repos = []string{"/srv/site"}
	their.Exclude = []string{"/home/me/work/secret-project"}
	their.Authors = []string{"me@work.example"}
	h := myHello(their)
	raw, _ := json.Marshal(h)
	for _, private := range []string{"secret-project", "/home/me", "/srv/site", "work.example"} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("the hello carries %q: %s", private, raw)
		}
	}
	if rec := s.agent(secret, "POST", "/api/device/hello", h); rec.Code != 200 {
		t.Fatalf("hello: %d %s", rec.Code, rec.Body)
	}
	var got struct {
		Devices []struct {
			Name    string
			Collect *collecting
		}
	}
	if rec := s.page("GET", "/api/devices", nil); json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Devices) != 1 {
		t.Fatalf("devices: %s", rec.Body)
	}
	c := got.Devices[0].Collect
	if c == nil || strings.Join(c.Disabled, ",") != "cadence,lark" || c.ScanRoots != 2 || c.Repos != 1 || c.Exclude != 1 || c.Authors != 1 {
		t.Fatalf("what the hub knows of the device: %+v", c)
	}
	// A collector from before it said any of this takes nothing away.
	old := h
	old.Collect = nil
	if rec := s.agent(secret, "POST", "/api/device/hello", old); rec.Code != 200 {
		t.Fatalf("an older hello: %d", rec.Code)
	}
	if d, _ := deviceNamed("devbox"); d.Collect == nil || d.Collect.ScanRoots != 2 {
		t.Fatalf("an older collector's hello wiped what was known: %+v", d.Collect)
	}
	// What the hub may ask it to change is asked, and waits for that machine.
	rec := s.page("POST", "/api/jobs", map[string]any{"device": "devbox", "capability": "collector.config", "params": map[string]any{"key": "disabled_sources", "value": "cursor", "op": "add"}})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"requires_local_approval":true`) {
		t.Fatalf("asking a device: %d %s", rec.Code, rec.Body)
	}
}

// The status page tells the checks of what a machine gathers from the checks
// of how it runs.
func TestSourceChecksAreMarked(t *testing.T) {
	s := newHub(t)
	var got struct {
		Host, Role string
		Checks     []Check
	}
	if rec := s.page("GET", "/api/status", nil); json.Unmarshal(rec.Body.Bytes(), &got) != nil || got.Role != "hub" || got.Host == "" {
		t.Fatalf("status: %s", rec.Body)
	}
	kinds := map[string]string{}
	for _, c := range got.Checks {
		kinds[c.Name] = c.Kind
	}
	for _, name := range []string{"claude sessions", "codex sessions", "cursor chats", "git"} {
		if kinds[name] != "source" {
			t.Errorf("%s is not marked as a source: %q", name, kinds[name])
		}
	}
	for _, name := range []string{"setup", "summarizer", "web page", "version"} {
		if k, ok := kinds[name]; !ok || k != "" {
			t.Errorf("%s: present %v, kind %q", name, ok, k)
		}
	}
}

// A hub that has a device write its reports has it write the rest too, and
// says only what kind of writing it is.
func TestAHubAsksItsWriterForReviewsAndTheLetterToo(t *testing.T) {
	cfg := sandbox(t)
	cfg.Role, cfg.SummarizerCmd, cfg.ReviewCmd = "hub", "none", ""
	if _, _, err := addDevice("devbox", byYou); err != nil {
		t.Fatal(err)
	}
	cfg.SummarizerDevice = "devbox"
	oldWait, oldLook := deviceModelWait, jobLookEvery
	deviceModelWait, jobLookEvery = 5*time.Second, 5*time.Millisecond
	defer func() { deviceModelWait, jobLookEvery = oldWait, oldLook }()
	// The device: it answers each job with the kind of writing it was asked for.
	stop, stopped := make(chan struct{}), false
	away := func() {
		if !stopped {
			close(stop)
			stopped = true
		}
	}
	defer away()
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
			for _, j := range loadJobs() {
				if j.Device != "devbox" || j.Capability != "model.run" || j.Status != jobPending {
					continue
				}
				var p map[string]string
				_ = json.Unmarshal(j.Params, &p)
				_, named := p["use"]
				res, _ := json.Marshal(map[string]string{"text": fmt.Sprintf("use=%q named=%v fields=%d from %q", p["use"], named, len(p), p["prompt"])})
				_, _ = reportJob("devbox", j.ID, jobDone, res, "")
			}
		}
	}()
	for name, c := range map[string]struct {
		write func(Config, string) (string, error)
		want  string
	}{
		"a report":    {summarize, `use="" named=false fields=1 from "the text"`},
		"a review":    {review, `use="review" named=true fields=2 from "the text"`},
		"the letter":  {writeAsLetter, `use="letter" named=true fields=2 from "the text"`},
		"the journal": {journalModel, `use="review" named=true fields=2 from "the text"`},
	} {
		if got, err := c.write(cfg, "the text"); err != nil || got != c.want {
			t.Errorf("%s: %q %v, want %q", name, got, err, c.want)
		}
	}
	// With the device away nothing is written here in its place, and nothing
	// is left waiting for it to write later.
	away()
	deviceModelWait = 20 * time.Millisecond
	_, err := review(cfg, "later")
	var failed *CLIError
	if !errors.As(err, &failed) || !strings.Contains(failed.Msg, "devbox") || !strings.Contains(failed.Hint, "try again when devbox is online") {
		t.Errorf("with the device away: %v", err)
	}
	for _, j := range loadJobs() {
		if j.Status == jobPending {
			t.Errorf("%s is still waiting", j.ID)
		}
	}
}

// The device chooses the command: the hub's word picks among the ones set here
// and can add none.
func TestALentModelIsTheDevicesOwnCommand(t *testing.T) {
	cfg := sandbox(t)
	cfg.LendModel = "on"
	cfg.SummarizerCmd, cfg.ReviewCmd = "cat >/dev/null; echo daily", "cat >/dev/null; echo strong"
	for use, want := range map[string]string{"": "daily", writeReview: "strong", writeLetter: "strong", "poem": "daily", "echo x; id": "daily"} {
		if got, err := lentText(cfg, use, "hi"); err != nil || strings.TrimSpace(got) != want {
			t.Errorf("%q: %q %v", use, got, err)
		}
	}
	// Without a command for reviews, the one for reports writes them.
	for _, none := range []string{"", "none"} {
		cfg.ReviewCmd = none
		for _, use := range []string{writeReview, writeLetter} {
			if got, err := lentText(cfg, use, "hi"); err != nil || strings.TrimSpace(got) != "daily" {
				t.Errorf("review_cmd %q, %q: %q %v", none, use, got, err)
			}
		}
	}
	// And the other way round.
	cfg.SummarizerCmd, cfg.ReviewCmd = "none", "cat >/dev/null; echo strong"
	if got, err := lentText(cfg, "", "hi"); err != nil || strings.TrimSpace(got) != "strong" {
		t.Errorf("only a review command: %q %v", got, err)
	}
	cfg.ReviewCmd = "none"
	if _, err := lentText(cfg, writeReview, "hi"); err == nil {
		t.Error("a machine with no command wrote")
	}
	// The same through a job, as the hub sends it.
	cfg.SummarizerCmd, cfg.ReviewCmd = "cat >/dev/null; echo daily", "cat >/dev/null; echo strong"
	raw, _ := json.Marshal(map[string]string{"prompt": "hi", "use": writeReview})
	res, err := doJob(cfg, Job{ID: "job_t", Capability: "model.run", Params: raw})
	if out, _ := json.Marshal(res); err != nil || !strings.Contains(string(out), "strong") {
		t.Errorf("through a job: %s %v", out, err)
	}
}

// After an update a collector starts again everything that is kept running
// here: the sender, and the page's server if it has one. It does not give a
// page to a machine that had none.
func TestACollectorRestartsItsPageTooAfterAnUpdate(t *testing.T) {
	cfg := sandbox(t)
	t.Setenv("DAYBOOK_LAUNCH_DIR", t.TempDir())
	cfg.Role, cfg.HubURL, cfg.HubToken = "collector", "https://hub.example", "dbk_x"
	file := func(label, unit string) string {
		if runtime.GOOS == "darwin" {
			dir, _ := launchDir()
			return filepath.Join(dir, label+".plist")
		}
		dir, _ := systemdDir()
		return filepath.Join(dir, unit)
	}
	serve, push := file(labelServe, unitServe), file(labelPush, unitPush)
	if w := restartKept(cfg); len(w) > 0 {
		t.Fatalf("with no page: %v", w)
	}
	if !fileExists(push) || fileExists(serve) || serveInstalled() {
		t.Fatalf("with no page here: sender %v, page %v", fileExists(push), fileExists(serve))
	}
	// A machine that was a hub before it joined has its page kept running by
	// an entry that still names the old version's way of starting it.
	if err := os.WriteFile(serve, []byte("from the old version"), 0o644); err != nil {
		t.Fatal(err)
	}
	if w := restartKept(cfg); len(w) > 0 {
		t.Fatalf("with a page: %v", w)
	}
	body, _ := os.ReadFile(serve)
	if strings.Contains(string(body), "from the old version") || !strings.Contains(string(body), "serve") {
		t.Fatalf("the page's entry was not written again: %s", body)
	}
}

// The marker above the open items is a hidden comment. A model that writes it
// as a heading or in bold is put right, in what is saved and in what is read
// back from a report saved before this was caught.
func TestTheOpenItemsMarkerIsNeverAHeading(t *testing.T) {
	for _, dressed := range []string{"## <!-- open-items -->", "### <!--open-items-->", "**<!-- open-items -->**", "`<!-- open-items -->`", "  <!-- open-items -->  "} {
		report := "## 摘要\n\nA day.\n\n" + dressed + "\n\n## 未完成事项\n\n- one thing\n- another\n"
		tidy := tidyMarker(report)
		if !strings.Contains(tidy, "\n"+openMarker+"\n") || strings.Contains(tidy, "#"+" "+openMarker) || strings.Contains(tidy, "**") || strings.Contains(tidy, "`") {
			t.Errorf("%q was left dressed: %q", dressed, tidy)
		}
		if got := openItems(report); len(got) != 2 || got[0] != "one thing" {
			t.Errorf("%q: open items %v", dressed, got)
		}
		if headings, _ := sections(report); len(headings) != 2 || headings[1] != "未完成事项" {
			t.Errorf("%q: the marker became a section: %v", dressed, headings)
		}
		if got := withoutOpenItems(report); strings.Contains(got, "open-items") || strings.Contains(got, "one thing") || strings.HasSuffix(strings.TrimSpace(got), "#") {
			t.Errorf("%q: without the open items: %q", dressed, got)
		}
	}
	// A comment a person wrote somewhere else is theirs.
	if own := "## Notes\n\n<!-- mine -->\n\ntext with <!-- open-items --> inside a sentence\n"; tidyMarker(own) != own {
		t.Errorf("more than the marker line was changed: %q", tidyMarker(own))
	}
}

// A day is closed by the first run that starts after it is over, with a
// little grace for what the collectors still have to send.
func TestADayIsClosedAfterMidnight(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for when, want := range map[string]string{
		"2026-12-30 18:30": "2026-12-29", // the evening's run closes the day before
		"2026-12-30 23:59": "2026-12-29",
		"2026-12-31 00:05": "2026-12-29", // not yet: the last quarter of an hour may still be on its way
		"2026-12-31 00:20": "2026-12-30",
		"2026-12-31 09:00": "2026-12-30",
		"2027-01-01 00:30": "2026-12-31",
	} {
		if got := closedBy(at(when)); got != want {
			t.Errorf("a run at %s closes %s, want %s", when, got, want)
		}
	}
	st := State{Closed: "2026-12-29"}
	if closeDue(st, at("2026-12-30 23:00")) || closeDue(st, at("2026-12-31 00:10")) {
		t.Error("the day was closed before it was over")
	}
	if !closeDue(st, at("2026-12-31 00:20")) || !closeDue(st, at("2027-01-03 10:00")) {
		t.Error("a day that is over was not due, right after midnight or days later when the machine is next on")
	}
	if closeDue(State{Closed: "2026-12-30"}, at("2026-12-31 12:00")) {
		t.Error("a closed day was due again")
	}
	if !closeDue(State{}, at("2026-12-31 12:00")) {
		t.Error("a hub that never closed a day has nothing due")
	}
}

// Which run the page's server starts: the report-time run only where no
// launchd starts it, the closing run everywhere, and neither while the device
// that writes for the hub is away.
func TestWhichRunTheServerStarts(t *testing.T) {
	cfg := sandbox(t)
	cfg.Role, cfg.ReportTimes = "hub", []string{"18:30"}
	at := func(s string) time.Time {
		v, _ := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		return v
	}
	now := at("2026-12-31 00:25")
	done := State{CaughtUp: at("2026-12-30 18:31"), Closed: "2026-12-29"}
	if got := runNow(cfg, done, now, true); strings.Join(got, " ") != "run --json --close" {
		t.Errorf("after midnight on a Mac with launchd: %v", got)
	}
	if got := runNow(cfg, done, now, false); strings.Join(got, " ") != "run --json --close" {
		t.Errorf("after midnight on a server: %v", got)
	}
	if got := runNow(cfg, State{CaughtUp: at("2026-12-30 18:31"), Closed: "2026-12-30"}, now, false); got != nil {
		t.Errorf("with the day closed: %v", got)
	}
	missed := State{CaughtUp: at("2026-12-29 18:31"), Closed: "2026-12-29"}
	if got := runNow(cfg, missed, at("2026-12-30 19:00"), false); strings.Join(got, " ") != "run --json" {
		t.Errorf("a missed report time on a server: %v", got)
	}
	if got := runNow(cfg, missed, at("2026-12-30 19:00"), true); got != nil {
		t.Errorf("a missed report time is launchd's on a Mac: %v", got)
	}
	// A hub whose reports a device writes waits for the device.
	if _, _, err := addDevice("devbox", byYou); err != nil {
		t.Fatal(err)
	}
	cfg.SummarizerDevice = "devbox"
	if writerAround(cfg, now) || runNow(cfg, done, now, false) != nil {
		t.Error("a run was started with the writing device never heard from")
	}
	d, _ := deviceNamed("devbox")
	heard(d, hello{})
	if !writerAround(cfg, time.Now()) {
		t.Error("the device was just heard from and is taken to be away")
	}
	cfg.SummarizerDevice = "nobody"
	if writerAround(cfg, time.Now()) {
		t.Error("a device that does not exist is taken to be around")
	}
}

// The page is told how much was gathered after the report was written.
func TestADayTellsWhatIsNotInItsReportYet(t *testing.T) {
	cfg := sandbox(t)
	cfg.Role, cfg.SummarizerCmd = "hub", "none"
	date := "2026-12-19"
	from, _, _ := dayWindow(date)
	note := func(id, text string, h int) Note {
		return Note{ID: id, Time: from.Add(time.Duration(h) * time.Hour), Text: text}
	}
	if err := writeRecord(Bundle{Host: cfg.Host, Date: date, Notes: []Note{note("n1", "morning", 9)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := buildDay(cfg, date, false, true); err != nil {
		t.Fatal(err)
	}
	if got := dayInfo(cfg, date)["behind"]; got != 0 {
		t.Fatalf("right after it was written: %v", got)
	}
	if err := writeRecord(Bundle{Host: cfg.Host, Date: date, Notes: []Note{note("n1", "morning", 9), note("n2", "evening", 21), note("n3", "late", 23)}}); err != nil {
		t.Fatal(err)
	}
	if got := dayInfo(cfg, date)["behind"]; got != 2 {
		t.Fatalf("with two notes since: %v", got)
	}
	if res, err := buildDay(cfg, date, false, true); err != nil || res.Action == "unchanged" {
		t.Fatalf("the report was not brought up to date: %+v %v", res, err)
	}
	if got := dayInfo(cfg, date)["behind"]; got != 0 {
		t.Fatalf("after the update: %v", got)
	}
}

// A model asked for a project's name as the heading sometimes explains the
// project beside it. The heading still names the project, for the project's
// page as for the link on the report.
func TestAHeadingNamesItsProjectWithWordsBesideIt(t *testing.T) {
	for heading, want := range map[string]bool{
		"my-site":                         true,
		"My-Site":                         true,
		"my-site @devbox":                 true,
		"个人主页（my-site）":                   true,
		"个人主页 (my-site)":                  true,
		"my-site（个人主页）":                   true,
		"my-site (personal site) @devbox": true,
		"个人主页":                            false,
		"my-site-old":                     false,
		"about my-site":                   false,
		"其他（my-site 之外的事）":                false,
		"daybook（发到 my-site）":             false,
		"":                                false,
	} {
		if got := headingIs(heading, "my-site"); got != want {
			t.Errorf("%q names my-site: %v, want %v", heading, got, want)
		}
	}
	report := "## 完成的工作\n\n### daybook\n\n- hub\n\n### 个人主页（my-site）\n\n- 加入 MiniDock 项目\n- 增加 Cadence 截图\n\n### 其他\n\n- chat\n"
	if got := projectLines(report, "my-site"); len(got) != 2 || !strings.Contains(got[0], "MiniDock") {
		t.Errorf("the project's lines under a heading with words beside the name: %q", got)
	}
	if got := projectLines(report, "daybook"); len(got) != 1 || got[0] != "- hub" {
		t.Errorf("the next project's lines: %q", got)
	}
}

// A machine that joined a hub shows in its menu bar what a hub's own Mac
// shows: today by project, with the other machines as the hub has them, and
// what the last report left open. Putting one of those away is done on the
// hub. Out of the hub's reach it is this machine alone.
func TestAJoinedMachinesGlanceComesFromItsHub(t *testing.T) {
	s := newHub(t)
	forgetHubGlance()
	t.Cleanup(forgetHubGlance)
	now := time.Now()
	today, yesterday := now.Format(dateFmt), now.AddDate(0, 0, -1).Format(dateFmt)
	if err := os.MkdirAll(dayDir(yesterday), 0o755); err != nil {
		t.Fatal(err)
	}
	report := "# " + yesterday + "\n\n## Summary\n\nShipped the importer.\n\n" + openMarker + "\n\n## Open items\n\n- Write the migration note\n- Ask about the staging database\n"
	if err := os.WriteFile(reportPath(yesterday), []byte(report), 0o644); err != nil {
		t.Fatal(err)
	}
	for host, project := range map[string]string{"devbox": "api", "laptop": "site"} {
		if err := writeRecord(Bundle{Host: host, Date: today, Commits: []Commit{{Project: project, Hash: "abc", Time: now, Subject: "work"}}}); err != nil {
			t.Fatal(err)
		}
	}
	// A token that may not read the days gets no glance.
	if rec := s.agent(s.token("briefs only", "briefs:read"), "GET", "/api/glance", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("a token without days:read asked for the glance: %d", rec.Code)
	}

	s.collector("laptop", nil)
	hubHome := os.Getenv("DAYBOOK_HOME")
	atLaptop := func(do func(cfg Config)) {
		t.Helper()
		os.Setenv("DAYBOOK_HOME", s.joined)
		defer os.Setenv("DAYBOOK_HOME", hubHome)
		do(loadConfig())
	}
	var first string
	atLaptop(func(cfg Config) {
		activity, carry := joinedGlance(cfg, today)
		// What the laptop sent earlier is not listed a second time: what it
		// gathers itself is the newer account of it.
		if len(activity) != 1 || activity[0].Project != "api" || activity[0].Host != "devbox" {
			t.Fatalf("activity on the joined machine: %+v", activity)
		}
		raw, _ := json.Marshal(carry)
		var c struct {
			Date  string
			Items []CarryItem
		}
		_ = json.Unmarshal(raw, &c)
		if c.Date != yesterday || len(c.Items) != 2 {
			t.Fatalf("what the last report left open: %s", raw)
		}
		first = c.Items[0].ID
		// Put away at the laptop, through its own page.
		req := httptest.NewRequest("POST", "/api/carryover/"+yesterday+"/"+first, strings.NewReader(`{"action":"dismiss"}`))
		req.Host, req.RemoteAddr = "127.0.0.1:7788", "127.0.0.1:50000"
		req.Header.Set("X-Daybook", "1")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		newServer(7788).ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("dismissing at the joined machine: %d %s", rec.Code, rec.Body)
		}
		if _, carry = joinedGlance(cfg, today); len(carry["items"].([]any)) != 1 {
			t.Fatalf("after putting one away: %v", carry["items"])
		}
	})
	if got := carryover(today)["items"].([]CarryItem); len(got) != 1 || got[0].ID == first {
		t.Fatalf("on the hub after the laptop put one away: %+v", got)
	}
	// With the hub out of reach and nothing remembered: this machine alone.
	old := hubDo
	hubDo = func(*http.Request, time.Duration) (*http.Response, error) { return nil, errors.New("no route to host") }
	defer func() { hubDo = old }()
	forgetHubGlance()
	atLaptop(func(cfg Config) {
		activity, carry := joinedGlance(cfg, today)
		if len(activity) != 0 || len(carry["items"].([]CarryItem)) != 0 {
			t.Fatalf("without the hub: %+v %v", activity, carry)
		}
	})
}

// A day of the journal can be written however long ago it was. The tools say
// so in words an agent cannot take for "only today and yesterday", which is
// how one read "YYYY-MM-DD, today or yesterday".
func TestAnAgentWritesAnOldDayOfTheJournal(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "journal:write")
	old := time.Now().AddDate(0, 0, -40).Format(dateFmt)
	if res, isErr := s.call(tok, "add_journal_material", map[string]any{"date": old, "text": "the game, 3:2 in overtime"}); isErr {
		t.Fatalf("material for a day forty days ago: %v", res)
	}
	res, isErr := s.call(tok, "write_journal", map[string]any{"date": old, "text_md": "# The game\n\nThree to two, in overtime."})
	if isErr || res["date"] != old {
		t.Fatalf("an entry for a day forty days ago: %v", res)
	}
	if d := readJournalDay(old, ""); !d.Entry.Exists || d.Pending != 0 {
		t.Fatalf("the old day after it was written: %+v", d.Entry)
	}
	if res, isErr := s.call(tok, "write_journal", map[string]any{"date": time.Now().AddDate(0, 0, 1).Format(dateFmt), "text_md": "tomorrow"}); !isErr {
		t.Fatalf("a day that has not begun was written: %v", res)
	}
	for _, tool := range mcpTools() {
		raw, _ := json.Marshal(tool.Schema)
		if strings.Contains(string(raw), "YYYY-MM-DD, today or yesterday") {
			t.Errorf("%s still describes its date in words that read as a limit", tool.Name)
		}
	}
}

// ---- the page has no assistant ----

// The chat box the page had is gone, with its settings, its proposal cards
// and its commands. A config written while it existed still loads, and loses
// those settings the next time it is saved.
func TestThePageHasNoAssistant(t *testing.T) {
	s := newHub(t)
	old := `{"role":"hub","host":"old-mac","summarizer_cmd":"none","shell_env":"off","chat_cmd":"claude -p --model {model}","chat_model":"opus","chat_effort":"high","chat_models":["haiku","opus"],"chat_efforts":["low"],"chat_models_cmd":"list-models"}`
	if err := os.WriteFile(configPath(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig()
	if cfg.Host != "old-mac" || cfg.SummarizerCmd != "none" {
		t.Fatalf("a config from before did not load: %+v", cfg)
	}
	for _, k := range configKeys(cfg) {
		if strings.HasPrefix(k.Key, "chat") || k.Group == "chat" {
			t.Errorf("a setting of the assistant is still listed: %s", k.Key)
		}
	}
	if err := configSet(&cfg, "chat_cmd", "x", "set"); err == nil {
		t.Error("chat_cmd can still be set")
	}
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(configPath()); strings.Contains(string(raw), "chat_") {
		t.Errorf("the saved config keeps the assistant's settings:\n%s", raw)
	}

	// Nothing answers where it was, on the page or on the command line.
	for _, route := range [][2]string{
		{"GET", "/api/chat"}, {"POST", "/api/chat"}, {"POST", "/api/chat/new"}, {"POST", "/api/chat/stop"},
		{"POST", "/api/chat/upload?name=a.png"}, {"GET", "/uploads/0123456789ab-a.png"},
		{"POST", "/api/proposals/aaaaaaaa/apply"}, {"POST", "/api/proposals/aaaaaaaa/decline"},
	} {
		if rec := s.page(route[0], route[1], nil); rec.Code != 404 && rec.Code != 405 {
			t.Errorf("%s %s answers %d", route[0], route[1], rec.Code)
		}
	}
	for _, c := range commands() {
		if c.Path[0] == "propose" || c.Path[0] == "chat" {
			t.Errorf("the command %v is still there", c.Path)
		}
	}
	for _, word := range []string{"chat-open", "/api/chat", "/api/proposals", "chatState"} {
		if strings.Contains(string(indexHTML), word) {
			t.Errorf("the page still has %q", word)
		}
	}

	// A change it made while it existed keeps its author.
	path, err := docPath(loadConfig(), "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	if err := saveTracked(path, "old text", byAssistant, "edited", ""); err != nil {
		t.Fatal(err)
	}
	if log := readHistory(path); len(log) != 1 || log[0].By != "assistant" {
		t.Fatalf("history: %+v", log)
	}
	if text := changesText(readHistory(path)); !strings.Contains(text, "assistant") {
		t.Errorf("the history no longer names it:\n%s", text)
	}
}
