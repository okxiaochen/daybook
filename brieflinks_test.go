package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// brief files a brief on the page and returns its id.
func (s *hub) brief(title, area, body string) string {
	s.t.Helper()
	rec := s.page("POST", "/api/briefs", map[string]any{"title": title, "area": area, "sections": []map[string]any{{"heading": "x", "body_md": body}}})
	id, _ := at(decode(s.t, rec), "brief", "id").(string)
	if rec.Code != 200 || id == "" {
		s.t.Fatalf("filing %q: %d %s", title, rec.Code, rec.Body)
	}
	return id
}

func (s *hub) rewrite(id, body string) {
	s.t.Helper()
	if rec := s.page("PATCH", "/api/briefs/"+id, map[string]any{"sections": []map[string]any{{"heading": "x", "body_md": body}}}); rec.Code != 200 {
		s.t.Fatalf("rewriting: %d %s", rec.Code, rec.Body)
	}
}

func (s *hub) sided(name, area string) string {
	s.t.Helper()
	rec := s.page("POST", "/api/tokens", map[string]any{"name": name, "scopes": []string{"briefs:write"}, "area": area})
	tok, _ := decode(s.t, rec)["token"].(string)
	if tok == "" {
		s.t.Fatalf("a token held to %s: %s", area, rec.Body)
	}
	return tok
}

// names lists one field of the links in an answer.
func names(v any, field string) string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		out = append(out, fmt.Sprint(at(x, field)))
	}
	return strings.Join(out, ",")
}

func (s *hub) links(id string) (to, from string) {
	s.t.Helper()
	got := decode(s.t, s.page("GET", "/api/briefs/"+id, nil))
	return names(got["links_to"], "title"), names(got["linked_from"], "title")
}

func TestLinkedIDs(t *testing.T) {
	const a, b, c, self = "brief_00000000000a", "brief_00000000000b", "brief_00000000000c", "brief_00000000000f"
	for _, x := range []struct{ name, body, want string }{
		{"by id", "see [[" + a + "]]", a},
		{"with words", "see [[" + a + "|the ] parts]]", a},
		{"this hub's address", "[x](https://HUB.example/brief/" + a + ")", a},
		{"its path, and what follows", "[x](/brief/" + a + ") [y](http://hub.example/brief/" + b + "/?q=1#top)", a + " " + b},
		{"another site", "[x](https://other.example/brief/" + a + ") [y](//other.example/brief/" + a + ") [z](https://hub.example.evil/brief/" + a + ")", ""},
		{"a code span", "`[[" + a + "]]` and `[x](/brief/" + b + ")`", ""},
		{"a code block", "```\n[[" + a + "]]\n```\n[[" + b + "]]", b},
		{"a code block never closed", "```sh\n[[" + a + "]]", ""},
		{"a QR code", "```qr\n[[" + a + "]]\n```", ""},
		{"a ledger", "```ledger\n[x] net [[" + a + "|a|b]] | $1 | see [[" + b + "|words]]\n```", a + " " + b},
		{"a timeline", "```timeline\n[>] Do [[" + a + "|it]] | now | [n](/brief/" + b + ")\n```", a + " " + b},
		{"a quote", "> [[" + a + "]]\n> ```\n> [[" + b + "]]\n> ```", a},
		{"a comment", "<!-- [[" + a + "]] -->", ""},
		{"itself, and twice the same", "[[" + self + "]] [[" + a + "]] [x](/brief/" + a + ")", a},
		{"in the order they come", "[x](/brief/" + c + ") [[" + a + "]]", c + " " + a},
		{"a title is no id", "[[零件清单]] brief_00000000000a", ""},
	} {
		got := strings.Join(linkedIDs(Brief{ID: self, Sections: []BriefSection{{BodyMD: x.body}}}, "hub.example"), " ")
		if got != x.want {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
	}
	staff := Brief{ID: self, Sections: []BriefSection{{BodyMD: "[[" + a + "]] [x](/brief/" + b + ")", DisplayMode: showToStaff}}, Checklist: []CheckItem{{Text: "see [[" + c + "]]"}}}
	if got := strings.Join(linkedIDs(staff, "hub.example"), " "); got != c {
		t.Errorf("a section for somebody else links nothing, an item does: %q", got)
	}
}

func TestBriefsLinkBothWays(t *testing.T) {
	s := newHub(t)
	car := s.brief("车和保险档案", "", "保单")
	parts := s.brief("零件清单", "", "见 [["+car+"]] 和 [档案](http://localhost:7788/brief/"+car+")")
	if to, from := s.links(car); to != "" || from != "零件清单" {
		t.Fatalf("listed once: to %q from %q", to, from)
	}
	if to, from := s.links(parts); to != "车和保险档案" || from != "" {
		t.Fatalf("the other end: to %q from %q", to, from)
	}
	// Each other.
	s.rewrite(car, "[["+parts+"|清单]]")
	if to, from := s.links(car); to != "零件清单" || from != "零件清单" {
		t.Fatalf("each other: to %q from %q", to, from)
	}
	// A new title is the one shown.
	s.page("PATCH", "/api/briefs/"+car, map[string]any{"title": "车的档案"})
	if to, _ := s.links(parts); to != "车的档案" {
		t.Fatalf("the new title: %q", to)
	}
	// The link taken out, and the earlier text put back from its version.
	old, _ := readBrief(parts)
	s.rewrite(parts, "没有链接了")
	if _, from := s.links(car); from != "" {
		t.Fatalf("the link is gone: %q", from)
	}
	files, _ := filepath.Glob(filepath.Join(briefDir(parts), "versions", "*.json"))
	var version Brief
	if len(files) != 1 || !readJSONFile(files[0], &version) || version.Sections[0].BodyMD != old.Sections[0].BodyMD {
		t.Fatalf("the version kept: %v", files)
	}
	if rec := s.page("PATCH", "/api/briefs/"+parts, map[string]any{"sections": version.Sections}); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	if _, from := s.links(car); from != "零件清单" {
		t.Fatalf("back with the earlier text: %q", from)
	}
	// Thrown away it links nothing; brought back it does again.
	s.page("DELETE", "/api/briefs/"+parts, nil)
	if to, from := s.links(car); to != "" || from != "" {
		t.Fatalf("in the trash: to %q from %q", to, from)
	}
	s.page("POST", "/api/trash/briefs/"+parts+"/restore", nil)
	if to, from := s.links(car); to != "零件清单" || from != "零件清单" {
		t.Fatalf("out of the trash: to %q from %q", to, from)
	}
	// In progress first, then the latest changed.
	first, second := s.brief("早", "", "[["+car+"]]"), s.brief("晚", "", "[["+car+"]]")
	for _, id := range []string{second, first} {
		time.Sleep(2 * time.Millisecond)
		s.page("PATCH", "/api/briefs/"+id, map[string]any{"status": "archived"})
	}
	if _, from := s.links(car); from != "零件清单,早,晚" {
		t.Fatalf("the order: %q", from)
	}
}

// Whoever is held to one side learns nothing of the other: no title, no id,
// no count, and not that something is kept from them.
func TestLinksKeepToASide(t *testing.T) {
	s := newHub(t)
	secret, loose := s.brief("体检报告", "life", "x"), s.brief("没标记的事", "", "x")
	peer := s.brief("发布清单", "work", "x")
	const never = "brief_0123456789ab"
	body := "```timeline\n[ ] 看 [[" + secret + "|那篇]] | 明天\n```\n[[" + secret + "]] [[" + never + "]] [[" + peer + "]] [旧链接](http://hub.example/brief/" + secret + ") `" + secret + "` [[" + loose + "]]"
	work := s.brief("周计划", "work", body)
	s.rewrite(secret, "[["+work+"]]")
	s.rewrite(loose, "[["+work+"]]")
	s.rewrite(peer, "[["+work+"]]")
	tok, life := s.sided("work-agent", "work"), s.sided("life-agent", "life")

	clean := func(what, raw string) {
		t.Helper()
		for _, hidden := range []string{secret, loose, never, "体检报告", "没标记的事"} {
			if strings.Contains(raw, hidden) {
				t.Errorf("%s gives away %q: %s", what, hidden, raw)
			}
		}
	}
	got, isErr := s.call(tok, "get_brief", map[string]any{"brief_id": work})
	raw, _ := json.Marshal(got)
	clean("get_brief", string(raw))
	if isErr || names(got["links_to"], "title") != "发布清单" || names(got["linked_from"], "title") != "发布清单" {
		t.Fatalf("its own side is linked: %v", got)
	}
	for _, path := range []string{"/api/briefs/" + work, "/api/briefs?status=all"} {
		rec := s.agent(tok, "GET", path, nil)
		if rec.Code != 200 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		clean(path, rec.Body.String())
	}
	// The same from the life side.
	if got, _ := s.call(life, "get_brief", map[string]any{"brief_id": secret}); got["linked_from"] != nil || got["links_to"] != nil || strings.Contains(fmt.Sprint(got), work) || strings.Contains(fmt.Sprint(got), "周计划") {
		t.Fatalf("the other way round: %v", got)
	}
	// A search finds neither the id nor a part of it.
	for _, q := range []string{secret, secret[:10]} {
		found, _ := s.call(tok, "search_entries", map[string]any{"query": q})
		if hits, _ := found["briefs"].([]any); len(hits) != 0 {
			for _, h := range hits {
				if strings.Contains(fmt.Sprint(at(h, "lines")), q) {
					t.Errorf("a search for %q: %v", q, h)
				}
			}
			if q == secret {
				t.Errorf("a search for an id of the other side finds something: %v", hits)
			}
		}
	}
	// What is said of a mistake, and of a step that was marked.
	miss, isErr := s.call(tok, "update_brief", map[string]any{"brief_id": work, "mark_steps": []map[string]any{{"step": "没有这步", "state": "done"}}})
	if !isErr {
		t.Fatalf("no such step: %v", miss)
	}
	clean("an error", fmt.Sprint(miss))
	if res, isErr := s.call(tok, "update_brief", map[string]any{"brief_id": work, "mark_steps": []map[string]any{{"step": "1", "state": "done"}}}); isErr {
		t.Fatalf("marking: %v", res)
	}
	clean("the log", s.agent(tok, "GET", "/api/briefs/"+work, nil).Body.String())

	// It sends back the text it read: the stored one keeps its links.
	before, _ := readBrief(work)
	got, _ = s.call(tok, "get_brief", map[string]any{"brief_id": work})
	text := at(got, "brief", "sections", 0, "body_md").(string)
	res, isErr := s.call(tok, "update_brief", map[string]any{"brief_id": work, "sections": []map[string]any{{"heading": "x", "body_md": text + "\n加一行"}}})
	if after, _ := readBrief(work); isErr || after.Sections[0].BodyMD != before.Sections[0].BodyMD+"\n加一行" {
		t.Fatalf("sent back over MCP: %v\n%s", res, after.Sections[0].BodyMD)
	}
	clean("the answer to a change", fmt.Sprint(res))
	rec := s.agent(tok, "PATCH", "/api/briefs/"+work, map[string]any{"sections": []map[string]any{{"heading": "x", "body_md": text}}})
	if after, _ := readBrief(work); rec.Code != 200 || after.Sections[0].BodyMD != before.Sections[0].BodyMD {
		t.Fatalf("sent back over REST: %d\n%s", rec.Code, after.Sections[0].BodyMD)
	}
	clean("the answer to a PATCH", rec.Body.String())

	// A warning does not tell a brief of the other side from none at all.
	warned := func(id string) string {
		res, isErr := s.call(tok, "create_brief", map[string]any{"title": "x", "sections": []map[string]any{{"body_md": "[[" + id + "]]"}}})
		if isErr || res["warning"] == nil {
			t.Fatalf("a warning: %v", res)
		}
		return veiledRe.ReplaceAllString(fmt.Sprint(res["warning"]), "ID")
	}
	if a, b := warned(secret), warned("brief_ffffffffffff"); a != b {
		t.Errorf("told apart: %q and %q", a, b)
	}
}

func TestASharedBriefNamesNoOther(t *testing.T) {
	s := newHub(t)
	other := s.brief("体检报告", "life", "x")
	shown := s.brief("行程", "life", "[["+other+"]] [["+other+"|那篇]] [旧](http://localhost:7788/brief/"+other+")")
	s.rewrite(other, "[["+shown+"]]")
	link := decode(t, s.page("POST", "/api/shares", map[string]any{"kind": "brief", "ref": shown, "days": 1}))["link"].(string)
	path := link[strings.Index(link, "/s/"):]
	for _, p := range []string{path, path + "/data"} {
		raw := s.anyone(p).Body.String()
		for _, hidden := range []string{other, "体检报告", `"linked_from"`, `"links_to"`} {
			if strings.Contains(raw, hidden) {
				t.Errorf("%s gives away %q", p, hidden)
			}
		}
	}
	if b, _ := readBrief(shown); !strings.Contains(b.Sections[0].BodyMD, other) {
		t.Fatal("the stored text was changed")
	}
}

func TestLinksOverMCP(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "briefs:write")
	res, isErr := s.call(tok, "create_brief", map[string]any{"title": "A", "sections": []map[string]any{{"body_md": "[[brief_0123456789ab]]"}}})
	if isErr || !strings.Contains(fmt.Sprint(res["warning"]), "brief_0123456789ab") {
		t.Fatalf("saved, with a warning: %v", res)
	}
	a := at(res, "brief", "id").(string)
	if got, isErr := s.call(tok, "get_brief", map[string]any{"brief_id": a}); isErr || got["links_to"] != nil || got["linked_from"] != nil {
		t.Fatalf("nothing linked, nothing said: %v", got)
	}
	b := s.brief("B", "", "x")
	res, isErr = s.call(tok, "update_brief", map[string]any{"brief_id": a, "sections": []map[string]any{{"body_md": "[[" + b + "]]"}}})
	if isErr || res["warning"] != nil {
		t.Fatalf("no warning: %v", res)
	}
	got, _ := s.call(tok, "get_brief", map[string]any{"brief_id": b})
	from, _ := at(got, "linked_from", 0).(map[string]any)
	if from["id"] != a || from["title"] != "A" || from["status"] != briefActive || from["url"] != "http://hub.example/brief/"+a {
		t.Fatalf("who links here: %v", got)
	}
	if _, ok := from["kind"]; !ok {
		t.Fatalf("its kind, if only that it has none: %v", from)
	}
}

// The page's own drawing of a text, run in node on the functions as they
// stand in web/index.html.
func TestLinksDrawn(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	page := string(indexHTML)
	part := func(from, to string) string {
		i := strings.Index(page, from)
		j := strings.Index(page[max(i, 0):], to)
		if i < 0 || j < 0 {
			t.Fatalf("web/index.html has no %q … %q", from, to)
		}
		return page[i:i+j] + "\n"
	}
	js := part("const esc = ", "// ---- language ----") + part("const EM = ", "// ---- QR codes ----") + part("const AMOUNT = ", "// On the page of a brief that its reader") +
		part("// What stands between two lines", "// state.page: null") + `
const L = (s, ...a) => s.replace(/\{(\d)\}/g, (_, i) => a[i]), location = { host: 'hub.example', href: 'https://hub.example/' };
const A = 'brief_00000000000a', B = 'brief_00000000000b', ME = 'brief_00000000000f';
const state = { links: { to: [{ id: A, title: process.argv[2] }] } };
const draw = (s, r) => withRefs(r === undefined ? briefRefs({ id: ME, title: 'me', url: 'https://hub.example/brief/' + ME }) : r, () => markdown(s));
console.log(JSON.stringify([
  draw('[[' + A + ']]'), draw('[[' + A + '|w <i>]]'), draw('[old](https://hub.example/brief/' + A + ') [rel](/brief/' + A + ')'),
  draw('[x](https://else.example/brief/' + A + ')'), draw('[[' + B + '|kept]] [was](/brief/' + B + ')'), draw('[[other-00000000000a]] [[other-00000000000a|w]] [t](https://hub.example/brief/other-00000000000a)'),
  draw('` + "`[['+A+']]`" + `'), draw('[[' + A + ']]', null), draw('| a | b |\n|---|---|\n| [[' + A + '|w]] | 2 |'),
  draw('` + "```ledger\\n[x] [['+A+'|w]] | $5 | n\\n```" + `'), draw('` + "```timeline\\n[>] [['+A+'|w]] | noon | [['+A+']]\\n```" + `'), draw('[[' + ME + ']]'),
]));`
	file := filepath.Join(t.TempDir(), "draw.js")
	if err := os.WriteFile(file, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, file, "<img src=x onerror=1> ] | `a` **b** \"q\" [[x]]").CombinedOutput()
	var got []string
	if err != nil || json.Unmarshal(out, &got) != nil {
		t.Fatalf("%v: %s", err, out)
	}
	const a = `<a href="/brief/brief_00000000000a" data-brief="brief_00000000000a">`
	title := a + "&lt;img src=x onerror=1&gt; ] | `a` **b** &quot;q&quot; [[x]]</a>"
	for i, want := range []string{"<p>" + title + "</p>", "<p>" + a + "w &lt;i&gt;</a></p>", "<p>" + a + "old</a> " + a + "rel</a></p>",
		`<p><a href="https://else.example/brief/brief_00000000000a" target="_blank" rel="noopener">x</a></p>`,
		`<p><span class="ref-gone">kept<small>已不存在</small></span> <span class="ref-gone">was<small>已不存在</small></span></p>`,
		"<p>另一篇资料 w t</p>", "<p><code>[[brief_00000000000a]]</code></p>", "<p>[[brief_00000000000a]]</p>"} {
		if got[i] != want {
			t.Errorf("%d: %s\nwant %s", i, got[i], want)
		}
	}
	for i, want := range map[int][]string{8: {"<td>" + a + "w</a></td><td>2</td>"}, 9: {`<td class="lg-label">` + a + "w</a></td>", "$5"}, 10: {"<b>" + a + "w</a></b>", "noon", title}, 11: {"<p>me</p>"}} {
		for _, w := range want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%d: %s\nhas no %s", i, got[i], w)
			}
		}
	}
	if regexp.MustCompile(`<img|<i>`).MatchString(strings.Join(got, "")) {
		t.Errorf("markup got through: %s", out)
	}
}
