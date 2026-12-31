package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func tagRow(list any, tag string) map[string]any {
	rows, _ := list.([]any)
	for _, r := range rows {
		if m, ok := r.(map[string]any); ok && m["tag"] == tag {
			return m
		}
	}
	return nil
}

// A journal entry and a brief carry topics. A caller is shown the topics of
// what its scopes read: the journal's only with the journal scope, and a
// caller held to one side only the briefs of that side.
func TestTopics(t *testing.T) {
	s := newHub(t)
	day := time.Now().AddDate(0, 0, -3).Format(dateFmt)
	writer, reader := s.token("muse", "journal:write", "briefs:write"), s.token("reader", "briefs:read")
	_, work, err := addTokenOn("work-agent", []string{"briefs:write"}, 0, areaWork, byYou)
	if err != nil {
		t.Fatal(err)
	}

	// However a topic is typed, it has one spelling.
	entry := "# 海边\n\n带**小宝**去了[海边](https://example.com/sea)。\n\n- 捡了贝壳\n\n> 明年再来\n\n---\n\n==很开心=="
	res, isErr := s.call(writer, "write_journal", map[string]any{"date": day, "text_md": entry, "tags": []string{"#Travel#", "家人", "travel"}})
	if isErr || fmt.Sprint(res["tags"]) != "[travel 家人]" {
		t.Fatalf("an entry with topics: %v", res)
	}
	for _, b := range []map[string]any{
		{"title": "行李清单", "checklist": []string{"泳衣"}, "tags": []string{"travel"}, "area": "life"},
		{"title": "出差报销", "checklist": []string{"发票"}, "tags": []string{"Travel", "work-trip"}, "area": "work"},
	} {
		if res, isErr := s.call(writer, "create_brief", b); isErr {
			t.Fatalf("a brief: %v", res)
		}
	}

	// The user sees all of it, the most used first.
	all := decode(t, s.page("GET", "/api/tags", nil))
	if first := at(all, "tags").([]any)[0].(map[string]any); first["tag"] != "travel" || first["count"] != float64(3) || first["journal"] != float64(1) || first["briefs"] != float64(2) {
		t.Fatalf("the topics: %v", all)
	}
	one := decode(t, s.page("GET", "/api/tags/"+url.PathEscape("#Travel"), nil))
	if one["tag"] != "travel" || len(one["journal"].([]any)) != 1 || len(one["briefs"].([]any)) != 2 {
		t.Fatalf("one topic: %v", one)
	}
	// In a list an entry reads as its words, not as its Markdown.
	if got := at(one["journal"].([]any)[0], "excerpt"); got != "带小宝去了海边。 捡了贝壳 明年再来 很开心" {
		t.Fatalf("the excerpt: %q", got)
	}

	// Without the journal scope: the briefs' topics, and nothing of the journal.
	res, _ = s.call(reader, "list_tags", map[string]any{})
	if row := tagRow(res["tags"], "travel"); row == nil || row["count"] != float64(2) || row["journal"] != float64(0) || tagRow(res["tags"], "家人") != nil {
		t.Fatalf("a token without the journal: %v", res)
	}
	res, _ = s.call(reader, "get_tag", map[string]any{"tag": "travel"})
	if len(res["journal"].([]any)) != 0 || len(res["briefs"].([]any)) != 2 {
		t.Fatalf("a topic, without the journal: %v", res)
	}
	if got := decode(t, s.agent(reader, "GET", "/api/tags/"+url.PathEscape("家人"), nil)); len(got["journal"].([]any)) != 0 || len(got["briefs"].([]any)) != 0 || tagRow(got["tags"], "家人") != nil {
		t.Fatalf("a journal topic asked for by name: %v", got)
	}
	if !s.hidden(reader, "set_journal_tags", map[string]any{"date": day, "tags": []string{"x"}}) {
		t.Fatal("a token without the journal set an entry's topics")
	}
	if rec := s.agent(reader, "PUT", "/api/journal/"+day+"/tags", map[string]any{"tags": []string{"x"}}); rec.Code != 403 {
		t.Fatalf("the same over the API: %d %s", rec.Code, rec.Body)
	}

	// Held to work: the briefs of work, and neither life's nor the journal's.
	res, isErr = s.call(work, "get_tag", map[string]any{"tag": "travel"})
	if isErr || len(res["journal"].([]any)) != 0 || len(res["briefs"].([]any)) != 1 || at(res["briefs"].([]any)[0], "title") != "出差报销" {
		t.Fatalf("held to work: %v", res)
	}
	sided := decode(t, s.agent(work, "GET", "/api/tags", nil))
	if row := tagRow(sided["tags"], "travel"); row == nil || row["count"] != float64(1) || tagRow(sided["tags"], "家人") != nil || tagRow(sided["tags"], "work-trip") == nil {
		t.Fatalf("the topics, held to work: %v", sided)
	}

	// Topics are set by themselves: the text and its version stay.
	res, isErr = s.call(writer, "set_journal_tags", map[string]any{"date": day, "tags": []string{"海"}})
	if isErr || fmt.Sprint(res["tags"]) != "[海]" {
		t.Fatalf("set_journal_tags: %v", res)
	}
	d := decode(t, s.page("GET", "/api/journal/"+day, nil))
	if at(d, "day", "entry", "version") != float64(1) || fmt.Sprint(at(d, "day", "entry", "tags")) != "[海]" || !strings.Contains(fmt.Sprint(at(d, "day", "entry", "text_md")), "小宝") {
		t.Fatalf("after setting topics: %v", d["day"])
	}
	other := time.Now().AddDate(0, 0, -5).Format(dateFmt)
	if res, isErr := s.call(writer, "set_journal_tags", map[string]any{"date": other, "tags": []string{"x"}}); !isErr || !strings.Contains(fmt.Sprint(res["text"]), "no entry") {
		t.Fatalf("topics for a day without an entry: %v", res)
	}
	// A write that does not speak of topics leaves them.
	if rec := s.page("PUT", "/api/journal/"+day, map[string]any{"text_md": "# 海边\n\n改了一句。", "used_material_ids": []string{}}); rec.Code != 200 || fmt.Sprint(at(decode(t, rec), "day", "entry", "tags")) != "[海]" {
		t.Fatalf("an edit kept the topics: %d %s", rec.Code, rec.Body)
	}
	if rec := s.page("PUT", "/api/journal/"+day, map[string]any{"text_md": "x", "tags": []string{strings.Repeat("长", 41)}}); rec.Code != 400 {
		t.Fatalf("a tag that is too long: %d %s", rec.Code, rec.Body)
	}

	// The list of days has the day for its journal alone, with its topics.
	var listed map[string]any
	for _, x := range decode(t, s.page("GET", "/api/days", nil))["days"].([]any) {
		if at(x, "date") == day {
			listed = x.(map[string]any)
		}
	}
	if listed == nil || listed["journal"] != true || listed["work"] != nil || listed["journal_title"] != "海边" || fmt.Sprint(listed["tags"]) != "[海]" {
		t.Fatalf("a day with a journal and no work, in the list: %v", listed)
	}
	// No token is handed that list.
	if rec := s.agent(writer, "GET", "/api/days", nil); rec.Code != 403 {
		t.Fatalf("a token asked for the user's list of days: %d", rec.Code)
	}

	// With the entry go its topics.
	if rec := s.page("DELETE", "/api/journal/"+day, nil); rec.Code != 200 {
		t.Fatalf("removing the entry: %d", rec.Code)
	}
	if left := decode(t, s.page("GET", "/api/tags", nil)); tagRow(left["tags"], "海") != nil || tagRow(left["tags"], "travel")["count"] != float64(2) {
		t.Fatalf("topics after the entry was removed: %v", left)
	}
}

// A photo that came without words and is taken out of the entry's text is
// not kept at the entry's end: it waits as material again.
func TestAPhotoTakenOutOfAnEntryWaitsAgain(t *testing.T) {
	s := newHub(t)
	today := time.Now().Format(dateFmt)
	up := decode(t, s.upload("", "/api/journal/files", "sea.png", "image/png", []byte("\x89PNG\r\n\x1a\nnot much of a picture")))
	id := fmt.Sprint(at(up, "attachment", "id"))
	photo := decode(t, s.page("POST", "/api/journal/"+today+"/material", map[string]any{"attachment_ids": []string{id}}))
	words := decode(t, s.page("POST", "/api/journal/"+today+"/material", map[string]any{"text": "去了海边"}))
	if at(photo, "material", "id") == nil || at(words, "material", "id") == nil {
		t.Fatalf("material: %v %v", photo, words)
	}
	rec := s.page("PUT", "/api/journal/"+today, map[string]any{"text_md": "海边。\n\n![](" + id + ")"})
	if rec.Code != 200 || at(decode(t, rec), "day", "pending") != float64(0) {
		t.Fatalf("the entry: %d %s", rec.Code, rec.Body)
	}
	rec = s.page("PUT", "/api/journal/"+today, map[string]any{"text_md": "海边。", "if_version": 1, "used_material_ids": []string{},
		"unused_material_ids": []any{at(photo, "material", "id")}})
	d := decode(t, rec)
	if rec.Code != 200 || at(d, "day", "pending") != float64(1) {
		t.Fatalf("after the photo was taken out: %d %s", rec.Code, rec.Body)
	}
	for _, m := range at(d, "day", "material").([]any) {
		if (at(m, "id") == at(photo, "material", "id")) != (at(m, "pending") == true) {
			t.Fatalf("which piece waits: %v", m)
		}
	}
}

// The same topics from the command line, on the hub and from a machine that
// joined it.
// A topic's address, and the address of all of them, open the page: a
// reload or a link from elsewhere lands where it says.
func TestTheTopicPagesOpenByAddress(t *testing.T) {
	s := newHub(t)
	for _, path := range []string{"/tags", "/tag/travel", "/tag/%E6%97%85%E8%A1%8C"} {
		if rec := s.page("GET", path, nil); rec.Code != 200 || !strings.Contains(rec.Body.String(), "<!doctype html>") && !strings.Contains(rec.Body.String(), "<!DOCTYPE html>") {
			t.Fatalf("GET %s: %d", path, rec.Code)
		}
	}
}

// What ties the parts together: a brief belongs to a project and to days.
// A project's briefs can be asked for, and a day of the journal says which
// briefs cover it, to a caller that reads briefs.
func TestABriefIsFoundByItsProjectAndItsDays(t *testing.T) {
	s := newHub(t)
	both := s.token("writer", "briefs:write", "journal:write")
	onlyJournal := s.token("diarist", "journal:write")
	day := time.Now().Format(dateFmt)
	res, isErr := s.call(both, "create_brief", map[string]any{"title": "Kansai in spring", "project": "trips", "date_range": []string{day, day},
		"sections": []map[string]any{{"body_md": "The plan."}}})
	if isErr {
		t.Fatalf("create_brief: %v", res)
	}
	if res, isErr := s.call(both, "create_brief", map[string]any{"title": "Return the jacket", "sections": []map[string]any{{"body_md": "Steps."}}}); isErr {
		t.Fatalf("create_brief: %v", res)
	}
	titles := func(v any) string {
		list, _ := v.([]any)
		out := []string{}
		for _, x := range list {
			out = append(out, fmt.Sprint(x.(map[string]any)["title"], "/", x.(map[string]any)["project"]))
		}
		return strings.Join(out, ",")
	}
	// The page's list and the tool, held to the project.
	var listed struct {
		Briefs []map[string]any `json:"briefs"`
		Counts map[string]int   `json:"counts"`
	}
	rec := s.page("GET", "/api/briefs?status=all&project=trips", nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Briefs) != 1 || listed.Briefs[0]["title"] != "Kansai in spring" || listed.Counts["active"] != 2 {
		t.Fatalf("GET /api/briefs?project=trips: %d %s", rec.Code, rec.Body.String())
	}
	if res, isErr := s.call(both, "list_briefs", map[string]any{"project": "trips"}); isErr || titles(res["briefs"]) != "Kansai in spring/trips" {
		t.Fatalf("list_briefs by project: %v", res)
	}
	if res, isErr := s.call(both, "list_briefs", map[string]any{}); isErr || len(res["briefs"].([]any)) != 2 {
		t.Fatalf("list_briefs: %v", res)
	}
	// A day of the journal names the briefs that cover it, and only to a
	// caller that may read briefs.
	if res, isErr := s.call(both, "get_journal_day", map[string]any{"date": day}); isErr || titles(res["briefs"]) != "Kansai in spring/trips" {
		t.Fatalf("get_journal_day with briefs:read: %v", res["briefs"])
	}
	if res, isErr := s.call(onlyJournal, "get_journal_day", map[string]any{"date": day}); isErr || res["briefs"] != nil {
		t.Fatalf("get_journal_day without briefs:read: %v", res["briefs"])
	}
	// The command line, from a joined machine.
	cli := s.collector("laptop", []string{"briefs:write"})
	out, text, err := cli("brief", "list", "--project", "trips")
	raw, _ := json.Marshal(out)
	if err != nil || !strings.Contains(text, "Kansai in spring") || strings.Contains(text, "Return the jacket") || !strings.Contains(string(raw), `"project":"trips"`) {
		t.Fatalf("brief list --project: %v\n%s", err, text)
	}
}

func TestABriefsTopicsOnTheHubsOwnCommandLine(t *testing.T) {
	newHub(t)
	run := func(argv ...string) (map[string]any, string) {
		t.Helper()
		cmd, rest := findCmd(commands(), argv)
		if cmd == nil {
			t.Fatalf("no command for %v", argv)
		}
		ctx, err := parse(cmd, rest)
		if err != nil {
			t.Fatalf("daybook %s: %v", strings.Join(argv, " "), err)
		}
		res, text, err := cmd.Run(ctx)
		if err != nil {
			t.Fatalf("daybook %s: %v", strings.Join(argv, " "), err)
		}
		raw, _ := json.Marshal(res)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m, text
	}
	added, _ := run("brief", "add", "--title", "Kyoto", "--check", "book the ryokan")
	id, _ := added["brief"].(map[string]any)["id"].(string)
	if res, text := run("brief", "tag", id); fmt.Sprint(res["tags"]) != "[]" || !strings.Contains(text, "has no topics.") {
		t.Fatalf("a brief without topics: %v %q", res, text)
	}
	if res, _ := run("brief", "tag", id, "#Travel#", "japan"); fmt.Sprint(res["tags"]) != "[travel japan]" {
		t.Fatalf("brief tag, set: %v", res)
	}
	if res, text := run("brief", "tag", id); fmt.Sprint(res["tags"]) != "[travel japan]" || text != "#travel #japan" {
		t.Fatalf("brief tag: %v %q", res, text)
	}
	if res, _ := run("tag", "show", "travel"); len(res["briefs"].([]any)) != 1 {
		t.Fatalf("tag show: %v", res)
	}
	if res, text := run("brief", "tag", id, "--clear"); fmt.Sprint(res["tags"]) != "[]" || !strings.Contains(text, "has no topics now.") {
		t.Fatalf("brief tag --clear: %v %q", res, text)
	}
}

func TestTopicsOnTheCommandLine(t *testing.T) {
	s := newHub(t)
	cli := s.collector("laptop", []string{"journal:write", "briefs:write"})
	must := func(args ...string) (map[string]any, string) {
		t.Helper()
		res, text, err := cli(args...)
		if err != nil {
			t.Fatalf("daybook %s: %v", strings.Join(args, " "), err)
		}
		raw, _ := json.Marshal(res)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m, text
	}
	if _, text := must("journal", "write", "# The bridge", "", "We walked.", "--tag", "Walks", "--tag", "#city"); !strings.Contains(text, "version 1") {
		t.Fatalf("journal write: %s", text)
	}
	if res, text := must("journal", "tag"); fmt.Sprint(res["tags"]) != "[walks city]" || text != "#walks #city" {
		t.Fatalf("journal tag: %v %q", res, text)
	}
	if _, text := must("journal", "show"); !strings.Contains(text, "#walks #city") {
		t.Fatalf("journal show: %s", text)
	}
	if res, _ := must("journal", "tag", "walks", "river"); fmt.Sprint(res["tags"]) != "[walks river]" {
		t.Fatalf("journal tag, set: %v", res)
	}
	added, _ := must("brief", "add", "--title", "Walk routes", "--check", "the river loop", "--tag", "walks")
	id, _ := added["brief"].(map[string]any)["id"].(string)
	if res, text := must("brief", "tag", id); fmt.Sprint(res["tags"]) != "[walks]" || text != "#walks" {
		t.Fatalf("brief tag: %v %q", res, text)
	}
	if res, text := must("brief", "tag", id, "Walks", "#hills"); fmt.Sprint(res["tags"]) != "[walks hills]" || !strings.Contains(text, "is now #walks #hills") {
		t.Fatalf("brief tag, set: %v %q", res, text)
	}
	if res, _ := must("tag", "show", "hills"); len(res["briefs"].([]any)) != 1 {
		t.Fatalf("the brief's new topic lists nothing: %v", res)
	}
	if _, _, err := cli("brief", "tag", id, "x", "--clear"); err == nil {
		t.Fatal("tags and --clear together were taken for a brief")
	}
	if res, _ := must("brief", "tag", id, "--clear"); fmt.Sprint(res["tags"]) != "[]" {
		t.Fatalf("brief tag --clear: %v", res)
	}
	must("brief", "tag", id, "walks")
	if res, text := must("tag", "list"); tagRow(res["tags"], "walks")["count"] != float64(2) || !strings.Contains(text, "#walks") || !strings.Contains(text, "1 entry, 1 brief") {
		t.Fatalf("tag list: %v\n%s", res, text)
	}
	if res, text := must("tag", "show", "#Walks"); len(res["journal"].([]any)) != 1 || len(res["briefs"].([]any)) != 1 || !strings.Contains(text, "The bridge") || !strings.Contains(text, "Walk routes") {
		t.Fatalf("tag show: %v\n%s", res, text)
	}
	if _, _, err := cli("journal", "tag", "x", "--clear"); err == nil {
		t.Fatal("tags and --clear together were taken")
	}
	if res, _ := must("journal", "tag", "--clear"); fmt.Sprint(res["tags"]) != "[]" {
		t.Fatalf("journal tag --clear: %v", res)
	}
	if res, _ := must("tag", "show", "river"); len(res["journal"].([]any)) != 0 {
		t.Fatalf("a topic nothing carries: %v", res)
	}
}
