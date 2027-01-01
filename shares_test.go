package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// anyone asks the way somebody with only the link does: from elsewhere, with
// no cookie and no token.
func (s *hub) anyone(path string, headers ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Host, req.RemoteAddr = "hub.example", "203.0.113.50:1"
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	return rec
}

// A share link shows one thing to whoever has it, with its files, as it is
// now; nothing else of the hub; and nothing once it ran out or was taken back.
func TestShareLinks(t *testing.T) {
	s := newHub(t)
	today := time.Now().Format(dateFmt)
	labelRec := s.upload("", "/api/attachments", "label.pdf", "application/pdf", []byte("%PDF-1.4 label"))
	label := at(decode(t, labelRec), "attachment", "id").(string)
	otherRec := s.upload("", "/api/attachments", "private.pdf", "application/pdf", []byte("%PDF-1.4 private"))
	other := at(decode(t, otherRec), "attachment", "id").(string)
	rec := s.page("POST", "/api/briefs", map[string]any{"title": "东京 4 天行程", "attachments": []map[string]any{{"id": label}},
		"sections": []map[string]any{{"heading": "第一天", "body_md": "浅草寺，然后上野。"}}, "checklist": []string{"换日元"}, "source_agent": "muse", "project": "secret-project"})
	trip := at(decode(t, rec), "brief", "id").(string)
	rec = s.page("POST", "/api/briefs", map[string]any{"title": "不分享的", "attachments": []map[string]any{{"id": other}}, "checklist": []string{"x"}})
	private := at(decode(t, rec), "brief", "id").(string)

	share := func(kind, ref string, days int) (string, string) {
		rec := s.page("POST", "/api/shares", map[string]any{"kind": kind, "ref": ref, "days": days})
		link, _ := decode(t, rec)["link"].(string)
		if rec.Code != 200 || !strings.Contains(link, "/s/") {
			t.Fatalf("sharing %s %s: %d %s", kind, ref, rec.Code, rec.Body)
		}
		return link[strings.Index(link, "/s/"):], at(decode(t, rec), "share", "id").(string)
	}
	path, id := share(shareBrief, trip, 7)

	// The page, its data and its file, to somebody with nothing but the link.
	page := s.anyone(path)
	if page.Code != 200 || !strings.Contains(page.Body.String(), path+"/theme.css") || page.Header().Get("X-Robots-Tag") == "" || page.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("the shared page: %d %v", page.Code, page.Header())
	}
	if rec := s.anyone(path + "/theme.css"); rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("its stylesheet: %d", rec.Code)
	}
	data := decode(t, s.anyone(path+"/data"))
	if data["kind"] != shareBrief || at(data, "brief", "title") != "东京 4 天行程" || at(data, "brief", "sections", 0, "body_md") != "浅草寺，然后上野。" || at(data, "brief", "attachments", 0, "id") != label {
		t.Fatalf("what the link shows: %v", data)
	}
	// Only what is on the page: not who filed it, its project, its id or its history.
	raw := s.anyone(path + "/data").Body.String()
	for _, hidden := range []string{"muse", "secret-project", trip, "source_agent", "version"} {
		if strings.Contains(raw, hidden) {
			t.Errorf("the shared data gives away %q: %s", hidden, raw)
		}
	}
	if rec := s.anyone(path + "/files/" + label); rec.Header().Get("Cache-Control") != "private, no-cache" {
		t.Errorf("a shared file is kept past the link: %q", rec.Header().Get("Cache-Control"))
	}
	if rec := s.anyone(path + "/files/" + label); rec.Code != 200 || rec.Body.String() != "%PDF-1.4 label" {
		t.Fatalf("the brief's file through the link: %d", rec.Code)
	}
	// Nothing else: another brief's file, the hub's own routes, another link's address.
	for _, p := range []string{path + "/files/" + other, "/api/briefs/" + trip, "/api/briefs", "/api/attachments/" + label, "/api/days", "/api/shares", "/", "/s/" + strings.Repeat("0", 32), "/s/" + strings.Repeat("0", 32) + "/data", "/s/short/data"} {
		if rec := s.anyone(p); rec.Code == 200 {
			t.Errorf("somebody with only a link read %s", p)
		}
	}
	// It shows the brief as it is now.
	s.page("PATCH", "/api/briefs/"+trip, map[string]any{"title": "东京 5 天行程"})
	if data := decode(t, s.anyone(path+"/data")); at(data, "brief", "title") != "东京 5 天行程" {
		t.Fatalf("after an edit: %v", data["brief"])
	}
	// The list says it is live and how often it was opened; only the hash is kept.
	list := decode(t, s.page("GET", "/api/shares", nil))
	if at(list, "shares", 0, "id") != id || at(list, "shares", 0, "live") != true || at(list, "shares", 0, "views").(float64) < 2 || at(list, "shares", 0, "hash") != nil {
		t.Fatalf("the list of shares: %v", list)
	}
	kept, _ := os.ReadFile(sharesPath())
	if strings.Contains(string(kept), strings.TrimPrefix(path, "/s/")) {
		t.Fatal("the link's secret is on disk")
	}
	// Only the user makes or takes back a link: no token, whatever it holds.
	tok := s.token("agent", "all", "admin:write", "journal:write")
	if rec := s.agent(tok, "POST", "/api/shares", map[string]any{"kind": shareBrief, "ref": trip, "days": 1}); rec.Code != 403 {
		t.Fatalf("a token made a share link: %d", rec.Code)
	}
	if rec := s.agent(tok, "DELETE", "/api/shares/"+id, nil); rec.Code != 403 {
		t.Fatalf("a token took a link back: %d", rec.Code)
	}
	if rec := s.agent(tok, "GET", "/api/shares", nil); rec.Code != 403 {
		t.Fatalf("a token listed the links: %d", rec.Code)
	}
	for _, tool := range mcpTools() {
		if strings.Contains(tool.Name, "share") {
			t.Fatalf("%s: publishing is not a tool", tool.Name)
		}
	}
	// Taken back, it stops at once, for the page, the data and the file.
	if rec := s.page("DELETE", "/api/shares/"+id, nil); rec.Code != 200 {
		t.Fatalf("taking it back: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{path, path + "/data", path + "/files/" + label, path + "/theme.css"} {
		if rec := s.anyone(p); rec.Code != 404 {
			t.Errorf("after it was taken back, %s: %d", p, rec.Code)
		}
	}
	if !strings.Contains(s.anyone(path).Body.String(), "已经失效") {
		t.Fatal("a dead link says so")
	}
	// One that ran out is the same as one taken back.
	path, id = share(shareBrief, trip, 1)
	if err := changeShares(func(list *[]Share) error {
		for i := range *list {
			if (*list)[i].ID == id {
				(*list)[i].Expires = time.Now().Add(-time.Minute)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rec := s.anyone(path + "/data"); rec.Code != 404 {
		t.Fatalf("a link that ran out: %d", rec.Code)
	}
	// A brief that was deleted is not shown by a link made before.
	path, _ = share(shareBrief, private, 0)
	s.page("DELETE", "/api/briefs/"+private, nil)
	if rec := s.anyone(path + "/data"); rec.Code != 410 {
		t.Fatalf("a link to a deleted brief: %d", rec.Code)
	}
	if rec := s.anyone(path + "/files/" + other); rec.Code == 200 {
		t.Fatal("a deleted brief's file through its link")
	}
	// What cannot be shared.
	for _, bad := range []map[string]any{{"kind": shareBrief, "ref": "brief_000000000000"}, {"kind": shareJournal, "ref": today}, {"kind": shareReport, "ref": today}, {"kind": "board", "ref": "board_home"}, {"kind": shareBrief, "ref": trip, "days": 9999}} {
		if rec := s.page("POST", "/api/shares", bad); rec.Code == 200 {
			t.Errorf("shared %v", bad)
		}
	}

	// A journal entry: its text and the files it was written from. Not what
	// was jotted down, and not what is still waiting.
	photoRec := s.upload("", "/api/journal/files", "beach.png", "image/png", onePixel)
	photo := at(decode(t, photoRec), "attachment", "id").(string)
	s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "私下记的一句，不给别人看", "attachment_ids": []string{photo}})
	s.page("PUT", "/api/journal/"+today, map[string]any{"text_md": "# 海边\n\n今天去了海边。\n\n![浪](" + photo + ")"})
	laterRec := s.upload("", "/api/journal/files", "later.png", "image/png", onePixel)
	later := at(decode(t, laterRec), "attachment", "id").(string)
	s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "之后补的", "attachment_ids": []string{later}})
	jpath, _ := share(shareJournal, today, 7)
	jraw := s.anyone(jpath + "/data").Body.String()
	if !strings.Contains(jraw, "今天去了海边") || !strings.Contains(jraw, photo) || strings.Contains(jraw, "私下记的一句") || strings.Contains(jraw, "之后补的") || strings.Contains(jraw, later) {
		t.Fatalf("a shared journal entry: %s", jraw)
	}
	if rec := s.anyone(jpath + "/files/" + photo); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("the entry's photo through the link: %d", rec.Code)
	}
	if rec := s.anyone(jpath + "/files/" + later); rec.Code == 200 {
		t.Fatal("a photo still waiting was handed out")
	}
	if rec := s.anyone("/api/journal/files/" + photo); rec.Code == 200 {
		t.Fatal("the journal's own address answered without a sign-in")
	}
	// A work report: its text.
	_ = os.MkdirAll(dayDir(today), 0o755)
	_ = os.WriteFile(reportPath(today), []byte("# "+today+"\n\n- Shipped checkout v2\n"), 0o644)
	rpath, _ := share(shareReport, today, 1)
	rdata := decode(t, s.anyone(rpath+"/data"))
	if rdata["kind"] != shareReport || !strings.Contains(fmt.Sprint(rdata["text_md"]), "Shipped checkout v2") || strings.Contains(fmt.Sprint(rdata), "海边") {
		t.Fatalf("a shared report: %v", rdata)
	}
	// The log says what was shared and taken back.
	log, _ := os.ReadFile(auditPath())
	if !strings.Contains(string(log), "share.add") || !strings.Contains(string(log), "share.rm") {
		t.Fatalf("the audit log: %s", log)
	}
}

// A label is the user's own note about a link. It is in their lists and
// nowhere else.
func TestShareLabels(t *testing.T) {
	s := newHub(t)
	rec := s.page("POST", "/api/briefs", map[string]any{"title": "东京 4 天行程", "checklist": []string{"换日元"}})
	trip := at(decode(t, rec), "brief", "id").(string)
	rec = s.page("POST", "/api/shares", map[string]any{"kind": shareBrief, "ref": trip, "days": 7, "label": "  发给  妈妈\n" + strings.Repeat("长", 80)})
	made := decode(t, rec)
	link, id := made["link"].(string), at(made, "share", "id").(string)
	label, _ := at(made, "share", "label").(string)
	if rec.Code != 200 || !strings.HasPrefix(label, "发给 妈妈 长") || len([]rune(label)) > 61 {
		t.Fatalf("a labelled link: %d %q", rec.Code, label)
	}
	path := link[strings.Index(link, "/s/"):]
	if raw := s.anyone(path + "/data").Body.String(); strings.Contains(raw, "妈妈") || strings.Contains(raw, "label") {
		t.Fatalf("the label went out with the link: %s", raw)
	}
	if page := s.anyone(path).Body.String(); strings.Contains(page, "发给 妈妈") {
		t.Fatal("the label is in the shared page")
	}
	// Changed later, and removed.
	if rec := s.page("PATCH", "/api/shares/"+id, map[string]any{"label": "家庭群"}); rec.Code != 200 || at(decode(t, rec), "share", "label") != "家庭群" {
		t.Fatalf("relabel: %d %s", rec.Code, rec.Body)
	}
	if list := decode(t, s.page("GET", "/api/shares", nil)); at(list, "shares", 0, "label") != "家庭群" {
		t.Fatalf("the list: %v", list)
	}
	if list := decode(t, s.page("GET", "/api/shares?kind=brief&ref="+trip, nil)); at(list, "shares", 0, "label") != "家庭群" {
		t.Fatalf("the brief's own list: %v", list)
	}
	if rec := s.page("PATCH", "/api/shares/"+id, map[string]any{"label": ""}); rec.Code != 200 || strings.Contains(rec.Body.String(), "label") {
		t.Fatalf("label removed: %d %s", rec.Code, rec.Body)
	}
	if rec := s.page("PATCH", "/api/shares/shr_nothing", map[string]any{"label": "x"}); rec.Code == 200 {
		t.Fatal("a link that is not there took a label")
	}
	// A link without one is as before; a token cannot label any.
	plain := decode(t, s.page("POST", "/api/shares", map[string]any{"kind": shareBrief, "ref": trip, "days": 1}))
	if _, has := plain["share"].(map[string]any)["label"]; has {
		t.Fatalf("a label out of nowhere: %v", plain["share"])
	}
	tok := s.token("agent", "all")
	if rec := s.agent(tok, "PATCH", "/api/shares/"+id, map[string]any{"label": "x"}); rec.Code == 200 {
		t.Fatal("a token labelled a share")
	}
	if _, err := labelShare(id, "x", agentPrefix+"muse"); err == nil {
		t.Fatal("an agent labelled a share")
	}
	log, _ := os.ReadFile(auditPath())
	if !strings.Contains(string(log), "share.label") {
		t.Fatalf("the audit log: %s", log)
	}
}

// A chat app previews a link from the page's source and runs no script: the
// title is there, and none of the text.
func TestASharedLinksPreview(t *testing.T) {
	s := newHub(t)
	day := time.Now().AddDate(0, 0, -2).Format(dateFmt)
	source := func(kind, ref string) string {
		rec := s.page("POST", "/api/shares", map[string]any{"kind": kind, "ref": ref, "days": 1, "label": "给家里人"})
		link, _ := decode(t, rec)["link"].(string)
		if rec.Code != 200 || link == "" {
			t.Fatalf("sharing %s: %d %s", kind, rec.Code, rec.Body)
		}
		return s.anyone(link[strings.Index(link, "/s/"):]).Body.String()
	}
	has := func(page string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("the source lacks %s", w)
			}
		}
		if strings.Contains(page, "<title>Daybook</title>") || strings.Contains(page, "给家里人") || strings.Contains(page, "走回家") {
			t.Error("the source has the plain title, the label or the text")
		}
	}
	rec := s.page("POST", "/api/briefs", map[string]any{"title": `京都 "3" 天 </title><script>x</script>`, "sections": []map[string]any{{"heading": "一", "body_md": "走回家"}}})
	page := source(shareBrief, at(decode(t, rec), "brief", "id").(string))
	has(page, "<title>京都 &#34;3&#34; 天 &lt;/title&gt;&lt;script&gt;x&lt;/script&gt;</title>", `property="og:title" content="京都 &#34;3&#34; 天`)

	s.page("PUT", "/api/journal/"+day, map[string]any{"text_md": "# 雪天\n\n走回家。"})
	has(source(shareJournal, day), "<title>雪天</title>", `property="og:title" content="雪天"`, `property="og:description" content="`+day+`"`)
	s.page("PUT", "/api/journal/"+day, map[string]any{"text_md": "走回家。"})
	page = source(shareJournal, day)
	has(page, "<title>"+day+"</title>")
	if strings.Contains(page, "og:description") {
		t.Error("the day is said twice")
	}
}
