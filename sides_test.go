package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// What is kept for the long run (goals, a bucket list) is a brief like any
// other, listed apart: not in progress, and not on the home page.
func TestStandingBriefs(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "briefs:write")
	goals, isErr := s.call(tok, "create_brief", map[string]any{"title": "2027 年目标", "standing": true, "checklist": []string{"跑一次半马", "读 20 本书"}})
	if isErr || at(goals, "brief", "standing") != true {
		t.Fatalf("a standing brief: %v", goals)
	}
	if res, isErr := s.call(tok, "create_brief", map[string]any{"title": "退货", "checklist": []string{"打印标签"}}); isErr {
		t.Fatalf("an errand: %v", res)
	}
	counts := briefCounts()
	if counts["active"] != 1 || counts["standing"] != 1 || counts["total"] != 2 {
		t.Fatalf("what is kept is not in progress: %v", counts)
	}
	if home := homeBriefs(); len(home) != 1 || home[0].Title != "退货" {
		t.Fatalf("the home page shows what is in progress: %v", home)
	}
	list, _ := s.call(tok, "list_briefs", map[string]any{})
	if at(list, "briefs", 0, "title") != "退货" || at(list, "briefs", 1, "standing") != true {
		t.Fatalf("listed after what is in progress: %v", list)
	}
	// Its items are ticked like any other's, and it stops being kept when told so.
	id := at(goals, "brief", "id").(string)
	if res, isErr := s.call(tok, "complete_checklist_item", map[string]any{"brief_id": id, "item_id": "c1"}); isErr {
		t.Fatalf("ticking a goal: %v", res)
	}
	if res, isErr := s.call(tok, "update_brief", map[string]any{"brief_id": id, "standing": false}); isErr || at(res, "brief", "standing") != nil {
		t.Fatalf("no longer kept: %v", res)
	}
	if briefCounts()["active"] != 2 {
		t.Fatal("it is in progress again")
	}
}

// A token held to one side reaches the briefs and boards marked with it, and
// nothing else of the hub, whatever its scopes say.
func TestATokenHeldToOneSide(t *testing.T) {
	s := newHub(t)
	file := func(name string) string {
		rec := s.upload("", "/api/attachments", name, "application/pdf", []byte("%PDF-1.4 "+name))
		return at(decode(t, rec), "attachment", "id").(string)
	}
	workFile, lifeFile := file("spec.pdf"), file("ticket.pdf")
	brief := func(title, area, file string) string {
		body := map[string]any{"title": title, "area": area, "sections": []map[string]any{{"heading": "x", "body_md": "滤芯 " + title}}}
		if file != "" {
			body["attachments"] = []map[string]any{{"id": file}}
		}
		rec := s.page("POST", "/api/briefs", body)
		if rec.Code != 200 {
			t.Fatalf("a brief: %d %s", rec.Code, rec.Body)
		}
		return at(decode(t, rec), "brief", "id").(string)
	}
	work, life, plain := brief("发布清单", "work", workFile), brief("东京行程", "life", lifeFile), brief("没标记的", "", "")
	for id, area := range map[string]string{"board_release": "work", "board_trip": "life"} {
		if rec := s.page("PUT", "/api/boards/"+id, map[string]any{"title": id, "area": area}); rec.Code != 200 {
			t.Fatalf("a board: %d %s", rec.Code, rec.Body)
		}
	}
	// A widget is of the side of the board it sits on.
	widget := func(title, board string) string {
		rec := s.page("POST", "/api/widgets", map[string]any{"title": title, "renderer": "markdown", "spec": map[string]any{"markdown": title}})
		if rec.Code != 200 {
			t.Fatalf("a widget: %d %s", rec.Code, rec.Body)
		}
		id := at(decode(t, rec), "widget", "id").(string)
		if board != "" {
			if rec := s.page("PUT", "/api/boards/"+board, map[string]any{"add": []map[string]any{{"widget_id": id}}}); rec.Code != 200 {
				t.Fatalf("placing a widget: %d %s", rec.Code, rec.Body)
			}
		}
		return id
	}
	workWidget, lifeWidget, looseWidget := widget("发布进度", "board_release"), widget("行程", "board_trip"), widget("哪也没放", "")
	if rec := s.page("POST", "/api/tokens", map[string]any{"name": "nope", "scopes": []string{"all"}, "area": "weekend"}); rec.Code != 400 {
		t.Fatalf("a side that is neither: %d", rec.Code)
	}
	rec := s.page("POST", "/api/tokens", map[string]any{"name": "work-agent", "scopes": []string{"all", "journal:write", "admin:write"}, "area": "work"})
	tok, _ := decode(t, rec)["token"].(string)
	if rec.Code != 200 || tok == "" || decode(t, rec)["area"] != "work" {
		t.Fatalf("a token held to work: %d %s", rec.Code, rec.Body)
	}

	// The tools it is shown.
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	res, _ := s.rpc(tok, string(raw), "MCP-Protocol-Version", "2025-06-18")
	for _, tool := range at(res, "result", "tools").([]any) {
		if name := fmt.Sprint(at(tool, "name")); !sidedTools[name] {
			t.Errorf("%s is listed to a token held to one side", name)
		}
	}
	// Briefs: its side only, to read and to change.
	list, _ := s.call(tok, "list_briefs", map[string]any{"status": "all"})
	if got := list["briefs"].([]any); len(got) != 1 || at(got[0], "id") != work {
		t.Fatalf("its briefs: %v", list)
	}
	for _, id := range []string{life, plain} {
		for tool, args := range map[string]map[string]any{
			"get_brief": {"brief_id": id}, "update_brief": {"brief_id": id, "title": "改了"}, "archive_brief": {"brief_id": id},
			"upload_attachment": {"brief_id": id, "name": "x.txt", "text": "x"},
		} {
			if res, isErr := s.call(tok, tool, args); !isErr || !strings.Contains(fmt.Sprint(res["text"]), "there is no brief") {
				t.Errorf("%s on a brief of the other side: %v", tool, res)
			}
		}
	}
	if b, _ := readBrief(life); b.Title != "东京行程" || b.Status != briefActive {
		t.Fatalf("the other side's brief was touched: %+v", b)
	}
	made, isErr := s.call(tok, "create_brief", map[string]any{"title": "回滚步骤", "area": "life", "checklist": []string{"x"}})
	if isErr || at(made, "brief", "area") != "work" {
		t.Fatalf("what it files is of its side: %v", made)
	}
	if res, _ := s.call(tok, "update_brief", map[string]any{"brief_id": work, "area": "life", "title": "发布清单 v2"}); at(res, "brief", "area") != "work" || at(res, "brief", "title") != "发布清单 v2" {
		t.Fatalf("the mark is not its to change: %v", res)
	}
	found, _ := s.call(tok, "search_entries", map[string]any{"query": "滤芯"})
	if hits := found["briefs"].([]any); len(hits) != 1 || at(hits[0], "id") != work || found["days"] != nil || found["journal"] != nil {
		t.Fatalf("search on one side: %v", found)
	}
	// Boards: its side only; the home board has no side.
	boards, _ := s.call(tok, "list_boards", map[string]any{})
	if got := boards["boards"].([]any); len(got) != 1 || at(got[0], "id") != "board_release" {
		t.Fatalf("its boards: %v", boards)
	}
	if res, isErr := s.call(tok, "get_board", map[string]any{"board_id": "board_release"}); isErr {
		t.Fatalf("its own board: %v", res)
	}
	for _, id := range []string{"board_trip", "", "board_home"} {
		if res, isErr := s.call(tok, "get_board", map[string]any{"board_id": id}); !isErr {
			t.Errorf("board %q for a token held to work: %v", id, res)
		}
	}
	// Everything that has no side is out of reach, whatever the scopes.
	for _, tool := range []string{"get_day", "list_states", "list_metrics", "list_journal", "list_devices", "get_config", "add_note", "create_widget", "update_board"} {
		raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": map[string]any{}}})
		res, _ := s.rpc(tok, string(raw), "MCP-Protocol-Version", "2025-06-18")
		if res["error"] == nil {
			t.Errorf("%s answered a token held to one side: %v", tool, cut(fmt.Sprint(res), 200))
		}
	}
	for path, want := range map[string]int{
		"/api/briefs": 200, "/api/briefs/" + work: 200, "/api/briefs/" + life: 404, "/api/briefs/" + plain: 404,
		"/api/attachments/" + workFile: 200, "/api/attachments/" + lifeFile: 404,
		"/api/boards": 200, "/api/boards/board_release": 200, "/api/boards/board_trip": 404, "/api/boards/board_home": 404,
		"/api/state": 403, "/api/metrics": 403, "/api/sources": 403, "/api/widgets": 403, "/api/journal": 403, "/api/search?q=x": 403,
		"/api/widgets/" + workWidget + "/view": 200, "/api/widgets/" + lifeWidget + "/view": 403, "/api/widgets/" + looseWidget + "/view": 403,
		"/widget-frame/" + lifeWidget: 403, "/widget-frame/" + looseWidget: 403, "/widget-frame/nothing": 403,
	} {
		if rec := s.agent(tok, "GET", path, nil); rec.Code != want {
			t.Errorf("GET %s: %d, want %d", path, rec.Code, want)
		}
	}
	if got := decode(t, s.agent(tok, "GET", "/api/briefs?status=all", nil)); len(got["briefs"].([]any)) != 2 || at(got, "counts", "deleted") != float64(0) {
		t.Fatalf("its briefs over REST: %v", got)
	}
	if rec := s.agent(tok, "PATCH", "/api/briefs/"+life, map[string]any{"title": "x"}); rec.Code != 404 {
		t.Fatalf("changing the other side over REST: %d", rec.Code)
	}
	if rec := s.agent(tok, "POST", "/api/briefs", map[string]any{"title": "REST 建的", "area": "life", "checklist": []string{"x"}}); rec.Code != 200 || at(decode(t, rec), "brief", "area") != "work" {
		t.Fatalf("filing over REST: %d %s", rec.Code, rec.Body)
	}
	// A token without a side is as it was.
	free := s.token("free", "all")
	if list, _ := s.call(free, "list_briefs", map[string]any{"status": "all"}); len(list["briefs"].([]any)) != 5 {
		t.Fatalf("a token without a side: %v", list)
	}
}

// A guest link can be held to work: that browser sees the work briefs and
// boards, and no state, numbers or anything unmarked.
func TestAGuestHeldToWork(t *testing.T) {
	cfg := sandbox(t)
	cfg.Listen, cfg.PublicURL = "public", "https://daybook.example.com"
	ensureToken(&cfg)
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	h := newServer(7788)
	ask := func(method, path string, cookie *http.Cookie, body any) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, reqBody(t, body))
		req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
		if cookie != nil {
			req.AddCookie(cookie)
		}
		req.Header.Set("X-Forwarded-Proto", "https")
		if method != "GET" {
			req.Header.Set("X-Daybook", "1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	cookieOf := func(rec *httptest.ResponseRecorder) *http.Cookie {
		for _, c := range rec.Result().Cookies() {
			if (c.Name == sessionCookie || c.Name == tokenCookie) && c.Value != "" {
				return c
			}
		}
		return nil
	}
	me := cookieOf(ask("GET", "/?code="+cfg.AccessToken, nil, nil))
	if me == nil {
		t.Fatal("the access link gave no session")
	}
	ids := map[string]string{}
	for title, area := range map[string]string{"发布清单": "work", "东京行程": "life", "没标记的": ""} {
		rec := ask("POST", "/api/briefs", me, map[string]any{"title": title, "area": area, "checklist": []string{"x"}})
		ids[title] = fmt.Sprint(at(decode(t, rec), "brief", "id"))
	}
	ask("PUT", "/api/boards/board_release", me, map[string]any{"title": "发布", "area": "work"})
	ask("PUT", "/api/boards/board_trip", me, map[string]any{"title": "旅行", "area": "life"})
	enter := func(area string) *http.Cookie {
		rec := ask("POST", "/api/access/invites", me, map[string]any{"name": "laptop " + area, "days": 1, "area": area})
		link, _ := decode(t, rec)["link"].(string)
		if rec.Code != 200 || link == "" {
			t.Fatalf("an invitation (%q): %d %s", area, rec.Code, rec.Body)
		}
		guest := cookieOf(ask("GET", strings.TrimPrefix(link, "https://daybook.example.com"), nil, nil))
		if guest == nil {
			t.Fatalf("redeeming the invitation (%q)", area)
		}
		return guest
	}
	guest, anyGuest := enter("work"), enter("")
	who := decode(t, ask("GET", "/api/me", guest, nil))
	if who["area"] != "work" || who["limited"] != true || at(who, "briefs", "total") != float64(1) {
		t.Fatalf("who the guest is: %v", who)
	}
	for path, want := range map[string]int{
		"/": 200, "/inbox": 200, "/api/briefs": 200, "/api/briefs/" + ids["发布清单"]: 200, "/api/briefs/" + ids["东京行程"]: 404, "/api/briefs/" + ids["没标记的"]: 404,
		"/api/boards": 200, "/api/boards/board_release": 200, "/api/boards/board_trip": 404, "/api/boards/board_home": 404,
		"/api/state": 403, "/api/sources": 403, "/api/metrics": 403, "/api/widgets": 403, "/api/days": 403, "/api/journal": 403,
	} {
		if rec := ask("GET", path, guest, nil); rec.Code != want {
			t.Errorf("a guest held to work, GET %s: %d, want %d", path, rec.Code, want)
		}
	}
	if list := decode(t, ask("GET", "/api/briefs?status=all", guest, nil)); len(list["briefs"].([]any)) != 1 || at(list, "briefs", 0, "title") != "发布清单" {
		t.Fatalf("what the guest lists: %v", list)
	}
	if boards := decode(t, ask("GET", "/api/boards", guest, nil)); len(boards["boards"].([]any)) != 1 || at(boards, "boards", 0, "id") != "board_release" {
		t.Fatalf("the guest's boards: %v", boards)
	}
	// A guest without a side reads all the briefs and the boards, as before.
	if list := decode(t, ask("GET", "/api/briefs?status=all", anyGuest, nil)); len(list["briefs"].([]any)) != 3 {
		t.Fatalf("a guest without a side: %v", list)
	}
	if rec := ask("GET", "/api/state", anyGuest, nil); rec.Code != 200 {
		t.Fatalf("a guest without a side reads state: %d", rec.Code)
	}
}
