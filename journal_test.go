package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// The smallest PNG there is: enough to be a picture.
var onePixel, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")

// upload sends a file the way the page does.
func (s *hub) upload(token, path, name, mimeType string, body []byte) *httptest.ResponseRecorder {
	s.t.Helper()
	req := httptest.NewRequest("POST", path+"?name="+name, bytes.NewReader(body))
	req.Header.Set("Content-Type", mimeType)
	if token == "" {
		req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
		req.Header.Set("X-Daybook", "1")
	} else {
		req.Host, req.RemoteAddr = "hub.example", "203.0.113.9:1"
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	s.h.ServeHTTP(rec, req)
	return rec
}

// The journal is a part of its own: "all" does not open it, the days do not,
// and neither does a device. Only a token that names it reads or writes it.
func TestJournalIsItsOwnArea(t *testing.T) {
	s := newHub(t)
	today := time.Now().Format(dateFmt)
	if rec := s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "带孩子去了海边，第一次敢下水"}); rec.Code != 200 {
		t.Fatalf("the page adds material: %d %s", rec.Code, rec.Body)
	}
	if rec := s.page("PUT", "/api/journal/"+today, map[string]any{"text_md": "# 海边\n\n今天带孩子去了海边。"}); rec.Code != 200 {
		t.Fatalf("the page writes an entry: %d %s", rec.Code, rec.Body)
	}
	everything := s.token("work-agent", "all", "admin:write")
	// A machine that is not the user's alone is joined without the journal.
	_, device, err := addDeviceWith("devbox", []string{"all"}, byYou)
	if err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{"all + admin": everything, "a device without the journal": device, "days only": s.token("reader", "days:read")} {
		for _, path := range []string{"/api/journal", "/api/journal/" + today} {
			if rec := s.agent(tok, "GET", path, nil); rec.Code != 403 {
				t.Errorf("%s read %s: %d", name, path, rec.Code)
			}
		}
		if rec := s.agent(tok, "POST", "/api/journal/"+today+"/material", map[string]any{"text": "x"}); rec.Code != 403 {
			t.Errorf("%s added to the journal: %d", name, rec.Code)
		}
	}
	for _, c := range cleanScopesOf(t, "all") {
		if strings.HasPrefix(c, "journal") {
			t.Fatalf("all stands for %v: the journal has to be named", cleanScopesOf(t, "all"))
		}
	}
	// No tool of the journal is listed to a token without it, and none answers.
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	res, _ := s.rpc(everything, string(raw), "MCP-Protocol-Version", "2025-06-18")
	for _, tool := range at(res, "result", "tools").([]any) {
		if name := fmt.Sprint(at(tool, "name")); strings.Contains(name, "journal") {
			t.Errorf("%s is listed to a token without the journal", name)
		}
	}
	// The day and its search say nothing of it either.
	if day, _ := s.call(everything, "get_day", map[string]any{"date": today}); strings.Contains(fmt.Sprint(day), "海边") {
		t.Fatalf("the day gave the journal away: %v", day)
	}
	if found, _ := s.call(everything, "search_entries", map[string]any{"query": "海边"}); strings.Contains(fmt.Sprint(found), "海边") || found["journal"] != nil {
		t.Fatalf("search gave the journal away: %v", found)
	}
	// With the scope: read with read, write with write.
	reader, writer := s.token("looker", "journal:read"), s.token("muse", "journal:write")
	if rec := s.agent(reader, "GET", "/api/journal/"+today, nil); rec.Code != 200 || at(decode(t, rec), "day", "entry", "title") != "海边" {
		t.Fatalf("journal:read reads: %d %s", rec.Code, rec.Body)
	}
	if rec := s.agent(reader, "POST", "/api/journal/"+today+"/material", map[string]any{"text": "x"}); rec.Code != 403 {
		t.Fatalf("journal:read wrote: %d", rec.Code)
	}
	if found, _ := s.call(reader, "search_entries", map[string]any{"query": "海边"}); at(found, "journal", 0, "date") != today || found["days"] != nil {
		t.Fatalf("search with the journal: %v", found)
	}
	if res, isErr := s.call(writer, "add_journal_material", map[string]any{"text": "晚上吃了火锅", "idempotency_key": "k1"}); isErr || res["added"] != true {
		t.Fatalf("an agent adds material: %v", res)
	}
	if res, _ := s.call(writer, "add_journal_material", map[string]any{"text": "晚上吃了火锅", "idempotency_key": "k1"}); res["added"] != false {
		t.Fatalf("a retry adds nothing: %v", res)
	}
	// What only the user does: taking material out, removing an entry, the style.
	id := at(decode(t, s.page("GET", "/api/journal/"+today, nil)), "day", "material", 0, "id").(string)
	for _, path := range []string{"/api/journal/" + today + "/material/" + id, "/api/journal/" + today} {
		if rec := s.agent(writer, "DELETE", path, nil); rec.Code != 403 {
			t.Errorf("a token deleted %s: %d", path, rec.Code)
		}
	}
	// How it is written is part of writing it: a token that only reads the
	// journal reads the style, and does not set it.
	if rec := s.agent(reader, "GET", "/api/journal-style", nil); rec.Code != 200 {
		t.Errorf("a reading token could not read the style: %d", rec.Code)
	}
	if rec := s.agent(reader, "PUT", "/api/journal-style", map[string]any{"instructions": "x"}); rec.Code != 403 {
		t.Errorf("a reading token set the style: %d", rec.Code)
	}
	if rec := s.agent(reader, "POST", "/api/journal/"+today+"/draft", map[string]any{}); rec.Code != 403 {
		t.Errorf("a reading token had the entry drafted: %d", rec.Code)
	}
	if rec := s.agent(writer, "PUT", "/api/journal-style", map[string]any{"instructions": "Short, first person."}); rec.Code != 200 || loadJournalStyle().Instructions != "Short, first person." {
		t.Errorf("a writing token could not set the style: %d %s", rec.Code, rec.Body)
	}
	// The log says that an agent wrote, and not what.
	raw, _ = os.ReadFile(auditPath())
	if !strings.Contains(string(raw), "journal.material") || strings.Contains(string(raw), "火锅") {
		t.Fatalf("the audit log: %s", raw)
	}
	// A day that has not begun has no journal.
	if rec := s.page("POST", "/api/journal/"+time.Now().AddDate(0, 0, 2).Format(dateFmt)+"/material", map[string]any{"text": "x"}); rec.Code != 400 {
		t.Fatalf("material for the day after tomorrow: %d", rec.Code)
	}
}

func cleanScopesOf(t *testing.T, scope string) []string {
	t.Helper()
	out, err := cleanScopes([]string{scope})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Material waits until an entry is written from it. An agent has to have read
// the entry it replaces; what was there stays in the history; and material
// added later is pending again.
func TestJournalMaterialBecomesAnEntry(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "journal:write")
	day := func() map[string]any {
		res, isErr := s.call(tok, "get_journal_day", map[string]any{})
		if isErr {
			t.Fatalf("get_journal_day: %v", res)
		}
		return res
	}
	for _, text := range []string{"早上跑了五公里", "中午和老王吃面，聊了他要换工作的事"} {
		if res, isErr := s.call(tok, "add_journal_material", map[string]any{"text": text}); isErr {
			t.Fatalf("material: %v", res)
		}
	}
	d := day()
	if at(d, "day", "pending") != float64(2) || at(d, "day", "entry", "exists") != false || at(d, "day", "entry", "version") != float64(0) {
		t.Fatalf("before any entry: %v", d["day"])
	}
	if at(d, "work_report", "included") != false || !strings.Contains(fmt.Sprint(at(d, "work_report", "why")), "days:read") {
		t.Fatalf("a token without the days is not handed the report: %v", d["work_report"])
	}
	res, isErr := s.call(tok, "write_journal", map[string]any{"text_md": "# 面\n\n早上跑了五公里。中午和老王吃面。"})
	if isErr || res["version"] != float64(1) || res["pending"] != float64(0) {
		t.Fatalf("a first entry: %v", res)
	}
	// The user edits it on the page.
	if rec := s.page("PUT", "/api/journal/"+time.Now().Format(dateFmt), map[string]any{"text_md": "# 面\n\n早上跑了五公里，腿还行。中午和老王吃面。", "used_material_ids": []string{}}); rec.Code != 200 {
		t.Fatalf("the user's edit: %d %s", rec.Code, rec.Body)
	}
	if res, isErr := s.call(tok, "add_journal_material", map[string]any{"text": "晚上下雨了"}); isErr {
		t.Fatalf("later material: %v", res)
	}
	d = day()
	if at(d, "day", "pending") != float64(1) || at(d, "day", "entry", "version") != float64(2) || at(d, "day", "entry", "updated_by") != byYou {
		t.Fatalf("after the edit and a new piece: %v", d["day"])
	}
	// Without the version it read, an agent does not replace what is there.
	if res, isErr := s.call(tok, "write_journal", map[string]any{"text_md": "重写的"}); !isErr || !strings.Contains(fmt.Sprint(res["text"]), "if_version") {
		t.Fatalf("a blind rewrite: %v", res)
	}
	if res, isErr := s.call(tok, "write_journal", map[string]any{"text_md": "重写的", "if_version": 1}); !isErr || !strings.Contains(fmt.Sprint(res["text"]), "version 2") {
		t.Fatalf("a rewrite from a stale reading: %v", res)
	}
	res, isErr = s.call(tok, "write_journal", map[string]any{"text_md": "# 面\n\n早上跑了五公里，腿还行。中午和老王吃面。晚上下雨了。", "if_version": 2})
	if isErr || res["version"] != float64(3) || res["pending"] != float64(0) {
		t.Fatalf("the new piece worked in: %v", res)
	}
	// Every earlier text is kept, with who wrote it.
	hist := decode(t, s.page("GET", "/api/history?doc=journal:"+time.Now().Format(dateFmt), nil))
	changes := hist["changes"].([]any)
	if len(changes) != 3 || at(changes[0], "by") != "agent:muse" || at(changes[1], "by") != byYou || at(changes[2], "action") != "written" {
		t.Fatalf("the entry's history: %v", changes)
	}
	// Removed by the user, the text is still in the history, and the material is material again.
	today := time.Now().Format(dateFmt)
	if rec := s.page("DELETE", "/api/journal/"+today, nil); rec.Code != 200 || at(decode(t, rec), "day", "pending") != float64(3) {
		t.Fatalf("removing the entry: %d %s", rec.Code, rec.Body)
	}
	list := decode(t, s.page("GET", "/api/journal", nil))
	if at(list, "days", 0, "date") != today || at(list, "days", 0, "has_entry") != false || at(list, "days", 0, "pending") != float64(3) {
		t.Fatalf("the list: %v", list)
	}
}

// A file of the journal is the journal's: no other scope fetches it, the
// sweep leaves it alone, a clip may be larger than an attachment, and a
// picture is handed to a model as a picture.
func TestJournalFiles(t *testing.T) {
	s := newHub(t)
	today := time.Now().Format(dateFmt)
	rec := s.upload("", "/api/journal/files", "beach.png", "image/png", onePixel)
	if rec.Code != 200 {
		t.Fatalf("a photo: %d %s", rec.Code, rec.Body)
	}
	photo := at(decode(t, rec), "attachment", "id").(string)
	if url := fmt.Sprint(at(decode(t, rec), "attachment", "url")); !strings.HasSuffix(url, "/api/journal/files/"+photo) {
		t.Fatalf("its address is the journal's own: %s", url)
	}
	// Larger than an attachment may be: taken as a clip, refused as anything else.
	big := bytes.Repeat([]byte{0, 0, 0, 24, 'f', 't', 'y', 'p'}, (maxAttachment+4096)/8)
	rec = s.upload("", "/api/journal/files", "walk.mp4", "video/mp4", big)
	if rec.Code != 200 {
		t.Fatalf("a clip of %d MB: %d %s", len(big)>>20, rec.Code, cut(rec.Body.String(), 200))
	}
	clip := at(decode(t, rec), "attachment", "id").(string)
	if rec := s.upload("", "/api/journal/files", "dump.bin", "application/octet-stream", big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("something large that is no clip: %d", rec.Code)
	}
	if rec := s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "海边", "attachment_ids": []string{photo, clip}}); rec.Code != 200 {
		t.Fatalf("material with files: %d %s", rec.Code, rec.Body)
	}
	// Who may fetch it.
	other, reader := s.token("work", "all"), s.token("muse", "journal:read")
	for _, path := range []string{"/api/attachments/" + photo, "/api/journal/files/" + photo} {
		if rec := s.agent(other, "GET", path, nil); rec.Code == 200 {
			t.Errorf("a token without the journal fetched %s", path)
		}
		if rec := s.agent(reader, "GET", path, nil); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
			t.Errorf("journal:read fetching %s: %d", path, rec.Code)
		}
	}
	// A video is played by the page and asked for in parts.
	req := httptest.NewRequest("GET", "/api/journal/files/"+clip, nil)
	req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
	req.Header.Set("Range", "bytes=0-99")
	out := httptest.NewRecorder()
	s.h.ServeHTTP(out, req)
	if out.Code != http.StatusPartialContent || out.Body.Len() != 100 || !strings.HasPrefix(out.Header().Get("Content-Disposition"), "inline") {
		t.Fatalf("a range of the clip: %d, %d bytes, %s", out.Code, out.Body.Len(), out.Header().Get("Content-Disposition"))
	}
	// A brief's file is not served as the journal's.
	rec = s.upload("", "/api/attachments", "label.pdf", "application/pdf", []byte("%PDF-1.4"))
	if rec := s.page("GET", "/api/journal/files/"+at(decode(t, rec), "attachment", "id").(string), nil); rec.Code != 404 {
		t.Fatalf("a brief's file under the journal's address: %d", rec.Code)
	}
	// A file that is a brief's, or a note's, is not pulled into the journal by naming it:
	// that would hide it from those who read the brief, and hand it to whoever reads the journal.
	rec = s.upload("", "/api/attachments", "label2.pdf", "application/pdf", []byte("%PDF-1.4 two"))
	briefFile := at(decode(t, rec), "attachment", "id").(string)
	if rec := s.page("POST", "/api/briefs", map[string]any{"title": "退货", "attachments": []map[string]any{{"id": briefFile}}}); rec.Code != 200 {
		t.Fatalf("a brief with a file: %d %s", rec.Code, rec.Body)
	}
	rec = s.upload("", "/api/notes/files", "desk.png", "image/png", onePixel)
	noteFile := at(decode(t, rec), "attachment", "id").(string)
	if rec := s.page("POST", "/api/day/"+today+"/notes", map[string]any{"text": "新桌子", "files": []string{noteFile}}); rec.Code != 200 {
		t.Fatalf("a note with a photo: %d %s", rec.Code, rec.Body)
	}
	rec = s.upload("", "/api/attachments", "loose.png", "image/png", onePixel)
	loose := at(decode(t, rec), "attachment", "id").(string)
	grabber := s.token("grabber", "journal:write")
	for name, id := range map[string]string{"a brief's file": briefFile, "a note's photo": noteFile, "a file somebody else uploaded": loose} {
		if res, isErr := s.call(grabber, "add_journal_material", map[string]any{"attachment_ids": []string{id}}); !isErr {
			t.Errorf("an agent put %s in the journal: %v", name, res)
		}
		if m, _ := attachmentMeta(id); m.Use == useJournal {
			t.Errorf("%s became the journal's", name)
		}
		if rec := s.agent(grabber, "GET", "/api/journal/files/"+id, nil); rec.Code == 200 {
			t.Errorf("a journal token fetched %s", name)
		}
	}
	for name, id := range map[string]string{"a brief's file": briefFile, "a note's photo": noteFile} {
		if rec := s.page("POST", "/api/journal/"+today+"/material", map[string]any{"attachment_ids": []string{id}}); rec.Code == 200 {
			t.Errorf("the page put %s in the journal", name)
		}
	}
	// A photo taken for a note and not used for one: the user may file it in the journal instead.
	rec = s.upload("", "/api/notes/files", "sky.png", "image/png", onePixel)
	sky := at(decode(t, rec), "attachment", "id").(string)
	if rec := s.page("POST", "/api/journal/"+today+"/material", map[string]any{"attachment_ids": []string{sky}}); rec.Code != 200 {
		t.Fatalf("an unused note photo, filed in the journal by the user: %d %s", rec.Code, rec.Body)
	}
	if m, _ := attachmentMeta(sky); m.Use != useJournal {
		t.Fatalf("it is the journal's now: %+v", m)
	}
	if rec := s.agent(other, "GET", "/api/attachments/"+sky, nil); rec.Code == 200 {
		t.Fatal("once in the journal, the days no longer read it")
	}
	// The sweep, a month on, leaves what the journal shows.
	sweepStorage(time.Now().Add(31 * 24 * time.Hour))
	sweepStorage(time.Now().Add(62 * 24 * time.Hour))
	if _, ok := attachmentMeta(photo); !ok {
		t.Fatal("the sweep took a photo the journal shows")
	}
	// Handed to a model as a picture; a clip is not.
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "get_journal_photo", "arguments": map[string]any{"attachment_id": photo}}})
	res, _ := s.rpc(reader, string(raw), "MCP-Protocol-Version", "2025-06-18")
	if at(res, "result", "content", 1, "type") != "image" || at(res, "result", "content", 1, "mimeType") != "image/png" ||
		at(res, "result", "content", 1, "data") != base64.StdEncoding.EncodeToString(onePixel) || at(res, "result", "content", 0, "type") != "text" {
		t.Fatalf("a photo for a model: %v", cut(fmt.Sprint(res), 400))
	}
	if res, isErr := s.call(reader, "get_journal_photo", map[string]any{"attachment_id": clip}); !isErr || !strings.Contains(fmt.Sprint(res["text"]), "not a picture") {
		t.Fatalf("a clip for a model: %v", res)
	}
	// An agent that writes only the journal uploads for the journal.
	writer := s.token("phone-ai", "journal:write")
	up, isErr := s.call(writer, "upload_attachment", map[string]any{"name": "dinner.png", "content_base64": base64.StdEncoding.EncodeToString(onePixel)})
	if isErr {
		t.Fatalf("upload by a journal token: %v", up)
	}
	if m, _ := attachmentMeta(at(up, "attachment", "id").(string)); m.Use != useJournal {
		t.Fatalf("it is the journal's from the start: %+v", m)
	}
	if res, isErr := s.call(writer, "upload_attachment", map[string]any{"name": "x.pdf", "text": "x", "brief_id": "brief_000000000000"}); !isErr {
		t.Fatalf("a journal token attached to a brief: %v", res)
	}
}

// The hub's own model writes from the words, in the way the user asked: their
// instructions and their examples are in what it is given, the work report
// only while they allow it, and the report never holds the journal.
func TestJournalDraftedInTheUsersVoice(t *testing.T) {
	s := newHub(t)
	today := time.Now().Format(dateFmt)
	var asked []string
	old := journalModel
	journalModel = func(cfg Config, prompt string) (string, error) {
		asked = append(asked, prompt)
		return "```markdown\n# 海边\n\n今天去了海边。\n\n![不存在的](att_ffffffffffff)\n```", nil
	}
	t.Cleanup(func() { journalModel = old })

	if rec := s.page("POST", "/api/journal/"+today+"/draft", map[string]any{}); rec.Code == 200 {
		t.Fatal("an entry from nothing")
	}
	rec := s.upload("", "/api/journal/files", "beach.png", "image/png", onePixel)
	photo := at(decode(t, rec), "attachment", "id").(string)
	s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "带孩子去了海边", "attachment_ids": []string{photo}})
	if rec := s.page("PUT", "/api/journal-style", map[string]any{"instructions": "短一点，口语，不要抒情",
		"samples": []map[string]any{{"title": "去年", "text": "今天没干啥。下午睡了一觉，醒来天都黑了。"}}}); rec.Code != 200 {
		t.Fatalf("the style: %d %s", rec.Code, rec.Body)
	}
	_ = os.MkdirAll(dayDir(today), 0o755)
	_ = os.WriteFile(reportPath(today), []byte("# report\n\n- Shipped checkout v2\n"), 0o644)

	// A hub with no model says so, and how the entry gets written without one.
	if rec := s.page("POST", "/api/journal/"+today+"/draft", map[string]any{}); rec.Code == 200 || !strings.Contains(rec.Body.String(), "over MCP") || len(asked) != 0 {
		t.Fatalf("a draft on a hub with no model: %d %s", rec.Code, rec.Body)
	}
	cfg := loadConfig()
	cfg.SummarizerCmd = "a-model"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	rec = s.page("POST", "/api/journal/"+today+"/draft", map[string]any{})
	if rec.Code != 200 {
		t.Fatalf("a draft: %d %s", rec.Code, rec.Body)
	}
	entry := at(decode(t, rec), "day", "entry").(map[string]any)
	if entry["text_md"] != "# 海边\n\n今天去了海边。" || entry["updated_by"] != byAI || at(decode(t, rec), "day", "pending") != float64(0) {
		t.Fatalf("the entry as cleaned: %v", entry)
	}
	p := asked[0]
	for _, want := range []string{"带孩子去了海边", "photo " + photo + " (beach.png)", "短一点，口语，不要抒情", "今天没干啥。下午睡了一觉", "Shipped checkout v2", "You cannot see the photos"} {
		if !strings.Contains(p, want) {
			t.Errorf("the model was not given %q", want)
		}
	}
	// Found by its words; the mark-up that places a photo is not shown as a line.
	s.page("PUT", "/api/journal/"+today, map[string]any{"text_md": "# 海边\n\n今天去了海边。\n\n![他站在浪里](" + photo + ")", "used_material_ids": []string{}})
	found := decode(t, s.page("GET", "/api/search?q=浪里", nil))
	if at(found, "journal", 0, "date") != today || at(found, "journal", 0, "lines", 0) != "他站在浪里" || at(found, "journal", 0, "title") != "海边" {
		t.Fatalf("searching the journal on the page: %v", found["journal"])
	}
	s.page("PUT", "/api/journal/"+today, map[string]any{"text_md": "# 海边\n\n今天去了海边。", "used_material_ids": []string{}})
	// Nothing new: nothing to do, unless a rewrite is asked for.
	if rec := s.page("POST", "/api/journal/"+today+"/draft", map[string]any{}); rec.Code == 200 {
		t.Fatal("a draft with nothing new")
	}
	// New material is worked into the entry as the user left it, without the report once they said so.
	s.page("PUT", "/api/journal/"+today, map[string]any{"text_md": "# 海边\n\n今天去了海边，人不多。", "used_material_ids": []string{}})
	s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "晚上吃了火锅"})
	s.page("PUT", "/api/journal-style", map[string]any{"use_report": false})
	if rec := s.page("POST", "/api/journal/"+today+"/draft", map[string]any{}); rec.Code != 200 {
		t.Fatalf("working the new piece in: %d %s", rec.Code, rec.Body)
	}
	p = asked[1]
	if !strings.Contains(p, "今天去了海边，人不多。") || !strings.Contains(p, "New since then") || !strings.Contains(p, "晚上吃了火锅") || strings.Contains(p, "Shipped checkout v2") {
		t.Fatalf("what the model was given the second time:\n%s", p)
	}
	// The style kept its example when only the switch was sent.
	style := decode(t, s.page("GET", "/api/journal-style", nil))
	if style["use_report"] != false || at(style, "samples", 0, "title") != "去年" || style["instructions"] != "短一点，口语，不要抒情" {
		t.Fatalf("the style: %v", style)
	}
	// An agent is handed the same style, and the report only with the days and the user's leave.
	both := s.token("muse", "journal:write", "days:read")
	d, _ := s.call(both, "get_journal_day", map[string]any{})
	if at(d, "style", "instructions") != "短一点，口语，不要抒情" || at(d, "style", "examples", 0, "text") != "今天没干啥。下午睡了一觉，醒来天都黑了。" || at(d, "work_report", "included") != false {
		t.Fatalf("what an agent is handed: %v", d)
	}
	s.page("PUT", "/api/journal-style", map[string]any{"use_report": true})
	if d, _ = s.call(both, "get_journal_day", map[string]any{}); at(d, "work_report", "included") != true || !strings.Contains(fmt.Sprint(at(d, "work_report", "text_md")), "checkout v2") {
		t.Fatalf("the report, with both scopes and the user's leave: %v", d["work_report"])
	}
	// An entry the user marks is an example for the days after it, not for itself.
	if rec := s.page("PUT", "/api/journal/"+today+"/sample", map[string]any{"on": true}); rec.Code != 200 {
		t.Fatalf("marking an entry: %d", rec.Code)
	}
	if got := markedEntries(today); len(got) != 0 {
		t.Fatalf("an entry as its own example: %v", got)
	}
	if got := markedEntries(""); len(got) != 1 {
		t.Fatalf("marked entries: %v", got)
	}
	// The work report is built from the day's records and notes: the journal is not among them.
	if text := reportPrompt(cfg, fitMaterial(cfg, today, readRecords(today, cfg.Host))); strings.Contains(text, "海边") || strings.Contains(text, "火锅") {
		t.Fatalf("what the report is written from holds the journal:\n%s", text)
	}
}

// A day's places and the weather there are the journal's: given by the user,
// told to Open-Meteo only coarsely, and on no shared page.
func TestWhereADayWas(t *testing.T) {
	s := newHub(t)
	var asked []string
	answer := func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String())
		q := r.URL.Query()
		if q.Get("name") != "" {
			fmt.Fprint(w, `{"results":[{"name":"上海","latitude":31.22222,"longitude":121.45806,"country":"中国","admin1":"上海市"}]}`)
			return
		}
		fmt.Fprintf(w, `{"utc_offset_seconds":28800,"daily":{"time":[%q],"weather_code":[61],"temperature_2m_max":[11.2],"temperature_2m_min":[5.8],"precipitation_sum":[4.0]}}`, q.Get("start_date"))
	}
	service := httptest.NewServer(http.HandlerFunc(answer))
	t.Cleanup(service.Close)
	f, a, g := weatherURL, weatherArchiveURL, placeSearchURL
	weatherURL, weatherArchiveURL, placeSearchURL = service.URL+"/forecast", service.URL+"/archive", service.URL+"/search"
	t.Cleanup(func() { weatherURL, weatherArchiveURL, placeSearchURL = f, a, g })

	now := time.Now()
	day, older := now.AddDate(0, 0, -3).Format(dateFmt), now.AddDate(-1, 0, 0).Format(dateFmt)
	// Adding never waits for the weather; it is asked for afterwards.
	rec := s.page("POST", "/api/journal/"+day+"/material", map[string]any{"text": "在外滩走了走", "place": map[string]any{"name": " 上海 ", "lat": 31.23456, "lon": 121.49876}})
	d := decode(t, rec)
	if rec.Code != 200 || at(d, "material", "place", "name") != "上海" || at(d, "material", "place", "lat") != 31.23 || at(d, "day", "weather_due") != true || len(asked) != 0 {
		t.Fatalf("a line with a place: %d %v, asked %v", rec.Code, d, asked)
	}
	d = decode(t, s.page("POST", "/api/journal/"+day+"/weather", map[string]any{}))
	if at(d, "day", "weather", 0, "text") != "light rain" || at(d, "day", "weather", 0, "final") != true || at(d, "day", "weather_due") != nil {
		t.Fatalf("the weather: %v", d)
	}
	if len(asked) != 1 || !strings.HasPrefix(asked[0], "/forecast?") || !strings.Contains(asked[0], "latitude=31.2&longitude=121.5") || strings.Contains(asked[0], "31.23") {
		t.Fatalf("what Open-Meteo was told: %v", asked)
	}
	s.page("POST", "/api/journal/"+day+"/weather", map[string]any{})
	if len(asked) != 1 {
		t.Fatalf("a day that is over was asked for again: %v", asked)
	}
	// A place that is known by its name brings its position; an old day is in the archive.
	s.page("POST", "/api/journal/"+older+"/places", map[string]any{"name": "上海"})
	d = decode(t, s.page("POST", "/api/journal/"+older+"/weather", map[string]any{}))
	if len(asked) != 2 || !strings.HasPrefix(asked[1], "/archive?") || at(d, "day", "weather", 0, "place") != "上海" {
		t.Fatalf("an old day: %v %v", asked, d)
	}
	// A day with only a place is not a day of the journal yet.
	if days := listJournal("", "", 0, ""); len(days) != 1 {
		t.Fatalf("the list: %v", days)
	}
	for _, bad := range []map[string]any{{"name": ""}, {"name": "x", "lat": 1}, {"name": "x", "lat": 91, "lon": 0}} {
		if rec := s.page("POST", "/api/journal/"+day+"/places", bad); rec.Code == 200 {
			t.Errorf("taken as a place: %v", bad)
		}
	}

	// The model is given both as background, and a shared page has neither.
	old, prompt := journalModel, ""
	journalModel = func(cfg Config, p string) (string, error) { prompt = p; return "# 走走\n\n走了走。", nil }
	t.Cleanup(func() { journalModel = old })
	cfg := loadConfig()
	cfg.SummarizerCmd = "a-model"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	s.page("POST", "/api/journal/"+day+"/draft", map[string]any{})
	if !strings.Contains(prompt, "上海: light rain, 6 to 11°C, 4.0 mm") || !strings.Contains(prompt, "(at 上海)") || !strings.Contains(prompt, "Read no mood") {
		t.Fatalf("the prompt:\n%s", prompt)
	}
	shared, err := sharedContent(Share{Kind: shareJournal, Ref: day})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(shared); strings.Contains(string(raw), "上海") || strings.Contains(string(raw), "rain") {
		t.Fatalf("a shared entry says where it was: %s", raw)
	}

	// An agent files a place by name, and cannot move the user's or take one away.
	muse := s.token("muse", "journal:write")
	if d, _ := s.call(muse, "add_journal_material", map[string]any{"date": day, "place": map[string]any{"name": "上海", "lat": 1, "lon": 1}}); at(d, "added") != true {
		t.Fatalf("an agent's place: %v", d)
	}
	if k := knownPlaces(); len(k) != 1 || *k[0].Lat != 31.23 {
		t.Fatalf("an agent moved a known place: %v", k)
	}
	if rec := s.agent(muse, "DELETE", "/api/journal/"+day+"/places?name=上海", nil); rec.Code == 200 {
		t.Fatal("an agent took a place away")
	}
	if rec := s.agent(s.token("other", "all"), "GET", "/api/journal-places", nil); rec.Code != 403 {
		t.Fatalf("places without the journal scope: %d", rec.Code)
	}

	// Taken off the day, it is off the material too, and the weather goes.
	d = decode(t, s.page("DELETE", "/api/journal/"+day+"/places?name=上海", nil))
	if at(d, "day", "places") != nil || at(d, "day", "weather") != nil || at(d, "day", "material", 0, "place") != nil {
		t.Fatalf("taken off: %v", d)
	}

	// Switched off, nothing is asked.
	n := len(asked)
	if d = decode(t, s.page("GET", "/api/journal-places/search?q=上海&lang=zh", nil)); at(d, "places", 0, "lat") != 31.22 || len(asked) != n+1 {
		t.Fatalf("looking a town up: %v", d)
	}
	s.page("PUT", "/api/journal-style", map[string]any{"use_weather": false})
	s.page("POST", "/api/journal/"+day+"/places", map[string]any{"name": "上海"})
	s.page("POST", "/api/journal/"+day+"/weather", map[string]any{})
	if rec := s.page("GET", "/api/journal-places/search?q=x", nil); rec.Code == 200 || len(asked) != n+1 {
		t.Fatalf("asked although it is off: %d %v", rec.Code, asked[n:])
	}
}
