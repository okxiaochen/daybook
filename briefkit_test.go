package main

import (
	"archive/zip"
	"bytes"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A ledger's lines are added up the same way for every reader, and one that
// cannot be read is refused with the line that is wrong.
func TestLedgers(t *testing.T) {
	text := "Before.\n\n```ledger December\n[x] Internet | $41.51 | paid\n[ ] Electricity | $10 | asked\n[-] Utilities | $148.81 | not charged\n\n[ ] Deposit back | -$1,200 |\n```\n\n" +
		"```text\n[x] not | a ledger at all\n```\n\n```ledger\nRent | 3000元\nParking | 150.5 元 | two | cells\n```\n"
	ledgers, err := parseLedgers(text)
	if err != nil || len(ledgers) != 2 || ledgers[0].Title != "December" || len(ledgers[0].Rows) != 4 {
		t.Fatalf("parse: %v %+v", err, ledgers)
	}
	if got := ledgers[0].totals(); len(got) != 1 || got[0] != (LedgerTotal{Total: "-$1,148.49", Settled: "$41.51", Open: "-$1,190.00", NotCounted: "$148.81"}) {
		t.Errorf("december: %+v", got)
	}
	// No marks: a total and nothing about what is settled. The note keeps its bars.
	if got := ledgers[1].totals(); len(got) != 1 || got[0] != (LedgerTotal{Total: "3,150.5元"}) || ledgers[1].Rows[1].Note != "two | cells" {
		t.Errorf("unmarked: %+v %+v", got, ledgers[1].Rows)
	}
	for v, want := range map[string]string{"5": "0.05", "-5": "-0.05", "123456789": "1,234,567.89", "0": "0.00"} {
		var n int64
		for _, c := range strings.TrimPrefix(v, "-") {
			n = n*10 + int64(c-'0')
		}
		if strings.HasPrefix(v, "-") {
			n = -n
		}
		if got := formatAmount(n, 2, "\x00"); got != want {
			t.Errorf("formatAmount(%s) = %q, want %q", v, got, want)
		}
	}
	if got := formatAmount(4151, 2, "USD\x00") + " " + formatAmount(300, 0, "\x00USD") + " " + formatAmount(300, 0, "¥\x00"); got != "USD 41.51 300 USD ¥300" {
		t.Errorf("units: %q", got)
	}
	// Two units in one ledger are not added to each other.
	two, _ := parseLedgers("```ledger\na | $5\nb | ¥100\nc | $1.5\n```")
	if got := two[0].totals(); len(got) != 2 || got[0].Total != "$6.5" || got[1].Total != "¥100" {
		t.Errorf("two units: %+v", got)
	}
	for _, bad := range []string{"Internet", "Internet | about forty", "Internet | 1.234,50", "Internet | $-+5", "Internet | 12345678901234"} {
		if _, err := parseLedgers("intro\n```ledger\nfine | 1\n" + bad + "\n```"); err == nil || !strings.Contains(err.Error(), "line 4") {
			t.Errorf("%q was taken: %v", bad, err)
		}
	}

	// Writing a brief checks its ledgers; reading one gives the sums.
	s := newHub(t)
	agent := s.token("muse", "briefs:read", "briefs:write")
	out, failed := s.call(agent, "create_brief", map[string]any{"title": "Costs", "sections": []map[string]any{{"heading": "January", "body_md": "```ledger\nInternet | forty\n```"}}})
	if !failed || !strings.Contains(at(out, "text").(string), "January") || !strings.Contains(at(out, "text").(string), "line 2") {
		t.Fatalf("a ledger that cannot be added up was filed: %v", out)
	}
	out, failed = s.call(agent, "create_brief", map[string]any{"title": "Costs", "sections": []map[string]any{{"heading": "January", "body_md": text}}})
	if failed {
		t.Fatalf("create_brief: %v", out)
	}
	id := at(out, "brief", "id").(string)
	out, _ = s.call(agent, "get_brief", map[string]any{"brief_id": id})
	if at(out, "ledgers", 0, "totals", 0, "open") != "-$1,190.00" || at(out, "ledgers", 0, "title") != "December" || at(out, "ledgers", 1, "rows") != float64(2) || at(out, "ledgers", 0, "heading") != "January" {
		t.Errorf("get_brief: %v", out["ledgers"])
	}
	if rec := s.page("GET", "/api/briefs/"+id, nil); at(decode(t, rec), "ledgers", 1, "totals", 0, "total") != "3,150.5元" {
		t.Errorf("the page's read: %s", rec.Body)
	}
}

// A brief can wait on somebody: it says for how long, is brought up when it
// is time to ask again, and stops waiting when it is put away.
func TestABriefWaits(t *testing.T) {
	s := newHub(t)
	now := time.Now()
	day := func(back int) string { return now.AddDate(0, 0, -back).Format(dateFmt) }
	agent := s.token("muse", "briefs:read", "briefs:write")
	out, failed := s.call(agent, "create_brief", map[string]any{"title": "Refund", "checklist": []string{"x"}, "pinned": false,
		"waiting": map[string]any{"on": "  the shop,  for the refund "}})
	if failed || at(out, "brief", "waiting", "on") != "the shop, for the refund" || at(out, "brief", "waiting", "since") != day(0) || at(out, "brief", "waiting", "follow_up_days") != float64(7) {
		t.Fatalf("create_brief: %v", out)
	}
	id := at(out, "brief", "id").(string)
	// What is worked out when it is read is not written down.
	if raw, _ := os.ReadFile(briefPath(id)); strings.Contains(string(raw), "waited_days") || strings.Contains(string(raw), "follow_up_due") {
		t.Errorf("stored: %s", raw)
	}
	home := func() []any {
		rec := s.page("GET", "/api/home", nil)
		list, _ := decode(t, rec)["briefs"].([]any)
		return list
	}
	s.page("POST", "/api/briefs", map[string]any{"title": "In hand", "checklist": []string{"x"}})
	if h := home(); len(h) != 2 || at(h[0], "title") != "In hand" || at(h[1], "title") != "Refund" {
		t.Fatalf("home, nothing due: what waits on somebody else comes last: %v", h)
	}
	// Nine days in, with five to wait: it is time to ask, and it comes first.
	out, failed = s.call(agent, "update_brief", map[string]any{"brief_id": id, "waiting": map[string]any{"since": day(9), "follow_up_days": 5}})
	if failed || at(out, "brief", "waiting", "on") != "the shop, for the refund" || at(out, "brief", "waiting", "waited_days") != float64(9) || at(out, "brief", "waiting", "follow_up_due") != true {
		t.Fatalf("a wait that began earlier: %v", out)
	}
	if h := home(); len(h) != 2 || at(h[0], "title") != "Refund" || at(h[0], "waiting", "follow_up_due") != true {
		t.Fatalf("home, one due: %v", h)
	}
	out, _ = s.call(agent, "list_briefs", nil)
	if at(out, "briefs", 0, "waiting", "follow_up_due") != true && at(out, "briefs", 1, "waiting", "follow_up_due") != true {
		t.Errorf("list_briefs: %v", out)
	}
	// Asked again today: the days count from now, and the whole wait is still said.
	rec := s.page("PATCH", "/api/briefs/"+id, map[string]any{"waiting": map[string]any{"followed_up": day(0)}})
	if w := at(decode(t, rec), "brief", "waiting").(map[string]any); w["follow_up_due"] != nil || w["waited_days"] != float64(9) || w["since"] != day(9) || w["followed_up"] != day(0) {
		t.Fatalf("after asking again: %v", w)
	}
	if h := home(); len(h) != 2 || at(h[1], "title") != "Refund" {
		t.Fatalf("home after asking again: it is behind what is in hand: %v", h)
	}
	for name, bad := range map[string]map[string]any{"a day to come": {"since": now.AddDate(0, 0, 2).Format(dateFmt)}, "no days": {"follow_up_days": 400},
		"asked before it began": {"followed_up": day(20)}, "not a date": {"since": "last week"}} {
		if out, failed := s.call(agent, "update_brief", map[string]any{"brief_id": id, "waiting": bad}); !failed {
			t.Errorf("%s was taken: %v", name, out)
		}
	}
	// Another name is another wait, from today.
	out, _ = s.call(agent, "update_brief", map[string]any{"brief_id": id, "waiting": map[string]any{"on": "the courier"}})
	if w := at(out, "brief", "waiting").(map[string]any); w["since"] != day(0) || w["followed_up"] != nil || w["follow_up_days"] != float64(7) {
		t.Fatalf("a new wait: %v", w)
	}
	// From a joined machine's command line, the same.
	run := s.collector("laptop", nil)
	if _, text, err := run("brief", "wait", id, "the", "bank", "--days", "3", "--since", day(4)); err != nil || !strings.Contains(text, "waiting on the bank") || !strings.Contains(text, "time to ask again") {
		t.Fatalf("brief wait: %q %v", text, err)
	}
	if _, text, err := run("brief", "wait", id, "--asked"); err != nil || strings.Contains(text, "time to ask again") || !strings.Contains(text, "asked again "+day(0)) {
		t.Fatalf("brief wait --asked: %q %v", text, err)
	}
	if _, text, err := run("brief", "list"); err != nil || !strings.Contains(text, "waiting on the bank since "+day(4)) {
		t.Fatalf("brief list: %q %v", text, err)
	}
	if _, _, err := run("brief", "wait", id); err == nil {
		t.Error("brief wait with nothing to say was taken")
	}
	// {} ends it; so does putting the brief away.
	if out, _ := s.call(agent, "update_brief", map[string]any{"brief_id": id, "waiting": map[string]any{}}); at(out, "brief", "waiting") != nil {
		t.Fatalf("ending the wait: %v", out)
	}
	s.call(agent, "update_brief", map[string]any{"brief_id": id, "waiting": map[string]any{"on": "the shop"}})
	if out, _ := s.call(agent, "archive_brief", map[string]any{"brief_id": id, "outcome": "done"}); at(out, "brief", "waiting") != nil || at(out, "brief", "status") != briefDone {
		t.Fatalf("a finished brief still waits: %v", out)
	}
	// Whoever has only a share link is not told what the brief waits on.
	s.call(agent, "update_brief", map[string]any{"brief_id": id, "status": briefActive, "waiting": map[string]any{"on": "Dana, to pay"}})
	link, _ := decode(t, s.page("POST", "/api/shares", map[string]any{"kind": shareBrief, "ref": id, "days": 1}))["link"].(string)
	if raw := s.anyone(link[strings.Index(link, "/s/"):] + "/data").Body.String(); strings.Contains(raw, "Dana") || !strings.Contains(raw, "Refund") {
		t.Errorf("the shared data: %s", raw)
	}
}

// Every file of a brief comes as one archive: to its owner, to a token that
// may read briefs, to whoever has a share link, and to nobody else.
func TestABriefsFilesInOneArchive(t *testing.T) {
	s := newHub(t)
	up := func(name, body string) string {
		return at(decode(t, s.upload("", "/api/attachments", url.QueryEscape(name), "application/pdf", []byte(body))), "attachment", "id").(string)
	}
	a, b, c := up("bill.pdf", "%PDF-1.4 one"), up("bill.pdf", "%PDF-1.4 two"), up("收据 12月.pdf", "%PDF-1.4 three")
	rec := s.page("POST", "/api/briefs", map[string]any{"title": `Unit 8: costs / "December"`, "attachments": []string{a, b, c}, "area": areaLife})
	id := at(decode(t, rec), "brief", "id").(string)
	rec = s.page("POST", "/api/briefs", map[string]any{"title": "No files", "checklist": []string{"x"}, "area": areaWork})
	empty := at(decode(t, rec), "brief", "id").(string)

	names := func(raw []byte) string {
		t.Helper()
		z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatalf("not an archive: %v: %.80s", err, raw)
		}
		var out []string
		for _, f := range z.File {
			r, _ := f.Open()
			body, _ := io.ReadAll(r)
			out = append(out, f.Name+"="+strings.TrimPrefix(string(body), "%PDF-1.4 "))
		}
		return strings.Join(out, ", ")
	}
	const want = "bill.pdf=one, bill (2).pdf=two, 收据 12月.pdf=three"
	rec = s.page("GET", "/api/briefs/"+id+"/files.zip", nil)
	if rec.Code != 200 || names(rec.Body.Bytes()) != want || rec.Header().Get("Content-Type") != "application/zip" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), `Unit 8 costs December.zip`) || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("the owner's archive: %d %q %v", rec.Code, names(rec.Body.Bytes()), rec.Header())
	}
	if rec := s.page("GET", "/api/briefs/"+empty+"/files.zip", nil); rec.Code != 404 {
		t.Errorf("a brief without files: %d", rec.Code)
	}
	if rec := s.agent(s.token("reader", "briefs:read"), "GET", "/api/briefs/"+id+"/files.zip", nil); rec.Code != 200 || names(rec.Body.Bytes()) != want {
		t.Errorf("a token that reads briefs: %d", rec.Code)
	}
	for name, token := range map[string]string{"nobody": "", "a token for metrics": s.token("m", "metrics:read")} {
		if rec := s.agent(token, "GET", "/api/briefs/"+id+"/files.zip", nil); rec.Code == 200 {
			t.Errorf("%s got the archive", name)
		}
	}
	// A token held to work does not get the files of a brief about life.
	_, work, err := addTokenOn("work", []string{"briefs:read"}, 0, areaWork, byYou)
	if err != nil {
		t.Fatal(err)
	}
	if rec := s.agent(work, "GET", "/api/briefs/"+id+"/files.zip", nil); rec.Code == 200 {
		t.Error("a token held to work got the files of a brief about life")
	}
	// Through a share link, that brief's files and no other's.
	share := func(kind, ref string) string {
		link, _ := decode(t, s.page("POST", "/api/shares", map[string]any{"kind": kind, "ref": ref, "days": 1}))["link"].(string)
		return link[strings.Index(link, "/s/"):]
	}
	path := share(shareBrief, id)
	if rec := s.anyone(path + "/files.zip"); rec.Code != 200 || names(rec.Body.Bytes()) != want {
		t.Fatalf("the shared archive: %d", rec.Code)
	}
	if rec := s.anyone(share(shareBrief, empty) + "/files.zip"); rec.Code != 404 {
		t.Errorf("a shared brief without files: %d", rec.Code)
	}
	if rec := s.anyone("/s/" + strings.Repeat("0", 32) + "/files.zip"); rec.Code != 404 {
		t.Errorf("no such link: %d", rec.Code)
	}
	// And from a joined machine's command line, saved where it says.
	out := filepath.Join(t.TempDir(), "all.zip")
	run := s.collector("laptop", nil)
	if _, text, err := run("brief", "zip", id, "--out", out); err != nil || !strings.Contains(text, "3 file(s)") {
		t.Fatalf("brief zip: %q %v", text, err)
	}
	if raw, _ := os.ReadFile(out); names(raw) != want {
		t.Errorf("what brief zip saved: %q", names(raw))
	}
}
