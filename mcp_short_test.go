package main

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"
)

// listTools asks for the tool list at /mcp, with a query when one is given.
func (s *hub) listTools(token, query string) map[string]any {
	s.t.Helper()
	return decode(s.t, s.agent(token, "POST", "/mcp"+query, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "Content-Type", "application/json"))
}

// toolText is what a model is shown of a tool list: each tool's name, its
// description and its arguments.
func toolText(res map[string]any) int {
	n := 0
	list, _ := at(res, "result", "tools").([]any)
	for _, tool := range list {
		raw, _ := json.Marshal(map[string]any{"name": at(tool, "name"), "description": at(tool, "description"), "inputSchema": at(tool, "inputSchema")})
		n += len(raw)
	}
	return n
}

const everydayList = "create_brief update_brief complete_checklist_item archive_brief list_briefs get_brief get_brief_photo upload_attachment search_entries get_day add_note " +
	"add_journal_material list_journal get_journal_day get_journal_photo write_journal list_tags get_tag set_journal_tags list_days"

// Every tool is either listed to everyone who may use it or found in one
// area: one that is in neither could not be reached from the short list.
func TestEveryToolHasItsPlace(t *testing.T) {
	sandbox(t)
	all := map[string]bool{}
	for _, tool := range mcpTools() {
		all[tool.Name] = true
		places := 0
		if everydayTools[tool.Name] {
			places++
		}
		for _, a := range toolAreas {
			for _, n := range a.Tools {
				if n == tool.Name {
					places++
				}
			}
		}
		if places != 1 {
			t.Errorf("%s is in %d places: an everyday tool, or in one area", tool.Name, places)
		}
		if tool.Name == moreToolsName || tool.Name == useToolName {
			t.Errorf("%s is the way to the tools, not one of them", tool.Name)
		}
	}
	for name := range everydayTools {
		if !all[name] {
			t.Errorf("everyday tool %s does not exist", name)
		}
	}
	for _, a := range toolAreas {
		if a.About == "" || strings.ToLower(a.Name) != a.Name {
			t.Errorf("area %s needs a line about it and a lower-case name", a.Name)
		}
		for _, n := range a.Tools {
			if !all[n] {
				t.Errorf("area %s names %s, which does not exist", a.Name, n)
			}
		}
	}
}

func TestAClientThatHoldsMostOfDaybookIsListedTheEverydayTools(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "all", "journal:write", "admin:write")

	short, full := s.listTools(tok, ""), s.listTools(tok, "?tools=all")
	if got := toolNames(short); got != everydayList+" more_tools use_tool" {
		t.Fatalf("the short list:\n got %s\nwant %s", got, everydayList+" more_tools use_tool")
	}
	if n := len(at(full, "result", "tools").([]any)); n != len(mcpTools()) {
		t.Fatalf("asked for in full, every tool is listed: %d of %d", n, len(mcpTools()))
	}
	// It is what the list is for: well under half of the full one. (The
	// numbers are a budget: a tool that grows past it should be trimmed, or
	// moved to an area, before the budget is raised.)
	if a, b := toolText(short), toolText(full); a > 26000 || a*5 > b*2 {
		t.Errorf("the short list is %d characters and the full one %d: it is meant to stay under 26,000 and under two fifths", a, b)
	}
	list, _ := at(short, "result", "tools").([]any)
	for _, tool := range list {
		switch at(tool, "name") {
		case moreToolsName:
			desc, _ := at(tool, "description").(string)
			for _, a := range toolAreas {
				if !strings.Contains(desc, a.Name+" (") {
					t.Errorf("more_tools names the area %s in its description", a.Name)
				}
			}
			if at(tool, "annotations", "readOnlyHint") != true || at(tool, "inputSchema", "properties", "area", "enum") == nil {
				t.Errorf("more_tools only reads, and names the areas it takes: %v", tool)
			}
		case useToolName:
			if at(tool, "annotations", "readOnlyHint") != false || at(tool, "annotations", "destructiveHint") != true || at(tool, "annotations", "openWorldHint") != false {
				t.Errorf("use_tool may change and take away, and says so: %v", at(tool, "annotations"))
			}
		}
	}

	// What the client is told on connecting: the way to the rest in place of
	// the guides, which come with their tools.
	hello := func(query string) string {
		res := decode(t, s.agent(tok, "POST", "/mcp"+query, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`, "Content-Type", "application/json"))
		text, _ := at(res, "result", "instructions").(string)
		return text
	}
	if text := hello(""); !strings.Contains(text, "more_tools") || !strings.Contains(text, "days, projects, reviews, state, metrics, boards, settings.") || strings.Contains(text, stateGuide) || len(text) > len(mcpInstructions)+500 || !strings.HasPrefix(text, mcpInstructions) {
		t.Errorf("the short list's instructions: %s", text[len(mcpInstructions):])
	}
	if text := hello("?tools=all"); text != mcpInstructions+hubInstructions || !strings.Contains(text, stateGuide) || !strings.Contains(text, boardsGuide) || !strings.Contains(text, metricsGuide) {
		t.Errorf("the full list keeps the instructions it had")
	}

	// The index: every area, and between them every tool that is not listed.
	index, failed := s.call(tok, moreToolsName, map[string]any{})
	areas, _ := index["areas"].([]any)
	var names []string
	behind := 0
	for _, a := range areas {
		names = append(names, at(a, "area").(string))
		tools, _ := at(a, "tools").([]any)
		behind += len(tools)
		if at(a, "about") == "" || at(tools, 0, "title") == "" || at(tools, 0, "description") != nil {
			t.Errorf("the index names each tool with its title and no more: %v", a)
		}
	}
	if failed || strings.Join(names, " ") != "days projects reviews state metrics boards settings" || behind != len(mcpTools())-len(everydayTools) {
		t.Fatalf("more_tools without arguments: %v, %d tools", names, behind)
	}

	// One area in full: its guide, and each tool as tools/list would give it.
	area, failed := s.call(tok, moreToolsName, map[string]any{"area": "state"})
	tools, _ := area["tools"].([]any)
	var claim any
	for _, tool := range tools {
		if at(tool, "name") == "claim_state" {
			claim = tool
		}
	}
	if failed || area["guide"] != stateGuide || len(tools) != 7 || at(claim, "arguments", "properties", "by", "description") == nil ||
		len(at(claim, "description").(string)) < 80 || !strings.Contains(area["then"].(string), "use_tool") {
		t.Fatalf("more_tools for an area: %v", area)
	}
	one, failed := s.call(tok, moreToolsName, map[string]any{"tool": "delete_board"})
	if failed || at(one, "tools", 0, "takes_away") != true || at(one, "tools", 0, "arguments", "properties", "dry_run") == nil || one["area"] != "boards" || one["guide"] != boardsGuide {
		t.Fatalf("more_tools for one tool: %v", one)
	}
	if out, failed := s.call(tok, moreToolsName, map[string]any{"area": "claim_state"}); failed || at(out, "tools", 0, "name") != "claim_state" || out["area"] != "state" {
		t.Errorf("a tool named where the area goes is that tool: %v", out)
	}
	if out, failed := s.call(tok, moreToolsName, map[string]any{"tool": "Metrics"}); failed || out["area"] != "metrics" || len(out["tools"].([]any)) != 10 {
		t.Errorf("an area named where the tool goes is that area: %v", out)
	}
	for args, want := range map[string]string{
		`{"areas":"state"}`:       `more_tools has no argument "areas"`,
		`{"area":"weather"}`:      "the areas are: days, projects, reviews, state, metrics, boards, settings",
		`{"tool":"create_brief"}`: "in your list of tools already",
		`{"tool":"launch"}`:       "there is no tool",
	} {
		var m map[string]any
		_ = json.Unmarshal([]byte(args), &m)
		if out, failed := s.call(tok, moreToolsName, m); !failed || !strings.Contains(out["text"].(string), want) {
			t.Errorf("more_tools %s: %v", args, out)
		}
	}

	// use_tool is the tool it names: it does what that does, answers what it
	// answers, and refuses what it refuses.
	out, failed := s.call(tok, useToolName, map[string]any{"tool": "claim_state", "arguments": map[string]any{"name": "slots/one", "by": "project-x", "note": "a run"}})
	if failed || out["claimed"] != true {
		t.Fatalf("use_tool claim_state: %v", out)
	}
	if out, failed := s.call(tok, useToolName, map[string]any{"tool": "claim_state", "arguments": `{"name": "slots/one", "by": "project-y"}`}); failed || out["claimed"] != false || out["held_by"] != "project-x" {
		t.Errorf("arguments sent as JSON in a string are read, and the claim is the same claim: %v", out)
	}
	if out, failed := s.call(tok, "get_state", map[string]any{"name": "slots/one"}); failed || at(out, "state", "claimed_by") != "project-x" {
		t.Errorf("a tool that is not listed is still called by its name: %v", out)
	}
	if out, failed := s.call(tok, useToolName, map[string]any{"tool": "list_states"}); failed || out["states"] == nil {
		t.Errorf("a tool that takes nothing needs no arguments: %v", out)
	}
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"tool": "claim_state", "arguments": map[string]any{"name": "slots/two", "by": "x", "holder": "y"}}, `claim_state has no argument "holder"`},
		{map[string]any{"tool": "launch_missiles"}, "there is no tool"},
		{map[string]any{"tool": useToolName, "arguments": map[string]any{"tool": "list_states"}}, "called directly"},
		{map[string]any{"arguments": map[string]any{"name": "slots/two"}}, "needs the name of the tool"},
		{map[string]any{"tool": "claim_state", "arguments": []string{"slots/two"}}, "arguments has to be an object"},
		{map[string]any{"tool": "claim_state", "arguments": map[string]any{"name": "slots/two"}, "by": "x"}, "put by inside arguments"},
	} {
		if out, failed := s.call(tok, useToolName, c.args); !failed || !strings.Contains(out["text"].(string), c.want) {
			t.Errorf("use_tool %v: want %q, got %v", c.args, c.want, out)
		}
	}
	// Arguments written beside the tool say the same as arguments inside.
	if out, failed := s.call(tok, useToolName, map[string]any{"tool": "claim_state", "name": "slots/two", "by": "project-x"}); failed || out["claimed"] != true {
		t.Errorf("the tool's arguments beside its name: %v", out)
	}
	if out, failed := s.call(tok, useToolName, map[string]any{"name": "release_state", "arguments": map[string]any{"name": "slots/two", "by": "project-x"}}); failed || out["released"] != true {
		t.Errorf("the tool named the way a tool call names it: %v", out)
	}
	for _, tool := range mcpTools() {
		for _, taken := range []string{"tool", "arguments"} {
			if p, _ := tool.Schema["properties"].(props); p[taken] != nil {
				t.Errorf("%s has an argument %q, which use_tool keeps for itself", tool.Name, taken)
			}
		}
	}
	// Taking away asks first, as it does when called by name.
	board, _ := s.call(tok, useToolName, map[string]any{"tool": "update_board", "arguments": map[string]any{"board_id": "board_spare", "title": "Spare"}})
	if out, failed := s.call(tok, useToolName, map[string]any{"tool": "delete_board", "arguments": map[string]any{"board_id": "board_spare", "dry_run": true}}); failed || out["dry_run"] != true {
		t.Errorf("dry_run through use_tool (board: %v): %v", board, out)
	}
	// The change is on the record under the client's own name, like any other.
	seen := false
	for _, e := range recentAudit(50) {
		seen = seen || (strings.HasPrefix(e.Action, "state.") && strings.Contains(e.Actor, "muse"))
	}
	if !seen {
		t.Errorf("a change made through use_tool is audited: %v", recentAudit(50))
	}
}

// The short list is about what is listed, never about what is allowed.
func TestTheShortListGivesNothingAway(t *testing.T) {
	s := newHub(t)
	// Many tools, and none of state, metrics, boards or the hub's own.
	tok := s.token("writer", "briefs:write", "journal:write", "days:write")
	listed := s.listTools(tok, "")
	if names := toolNames(listed); !strings.HasSuffix(names, " more_tools use_tool") || strings.Contains(names, "state") {
		t.Fatalf("a token with more than %d tools is listed the short list: %s", shortAbove, names)
	}
	index, _ := s.call(tok, moreToolsName, map[string]any{})
	var names []string
	for _, a := range index["areas"].([]any) {
		names = append(names, at(a, "area").(string))
		for _, tool := range at(a, "tools").([]any) {
			if named, ok := toolNamed(at(tool, "name").(string)); !ok || !named.allowed(Token{Scopes: []string{"briefs:write", "journal:write", "days:write"}}) {
				t.Errorf("more_tools names %v to a token that may not use it", at(tool, "name"))
			}
		}
	}
	sort.Strings(names)
	if strings.Join(names, " ") != "days projects reviews settings" {
		t.Errorf("only the areas the token has tools in: %v", names)
	}
	for _, tool := range listed["result"].(map[string]any)["tools"].([]any) {
		if at(tool, "name") == moreToolsName {
			if desc := at(tool, "description").(string); strings.Contains(desc, "state (") || strings.Contains(desc, "boards (") {
				t.Errorf("more_tools does not advertise what the token was not given: %s", desc)
			}
		}
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{useToolName, map[string]any{"tool": "claim_state", "arguments": map[string]any{"name": "slots/one", "by": "writer"}}, "lacks the scope for it (state:write)"},
		{useToolName, map[string]any{"tool": "update_config", "arguments": map[string]any{"key": "language", "value": "en"}}, "lacks the scope for it (admin:write)"},
		{moreToolsName, map[string]any{"tool": "claim_state"}, "lacks the scope for it (state:write)"},
		{moreToolsName, map[string]any{"area": "state"}, "the areas are: days, projects, reviews, settings"},
	} {
		if out, failed := s.call(tok, c.tool, c.args); !failed || !strings.Contains(out["text"].(string), c.want) {
			t.Errorf("%s %v: want %q, got %v", c.tool, c.args, c.want, out)
		}
	}
	if states := listStates(""); len(states) != 0 {
		t.Errorf("nothing was claimed: %v", states)
	}

	// A token held to one side of the user's life stays held to it: asked
	// for the short list, it is not handed a way round its side.
	_, side, err := addTokenOn("work-only", []string{"all"}, 0, areaWork, byYou)
	if err != nil {
		t.Fatal(err)
	}
	if names := toolNames(s.listTools(side, "")); strings.Contains(names, moreToolsName) {
		t.Errorf("a sided token has few tools and is listed them all: %s", names)
	}
	names = strings.Fields(toolNames(s.listTools(side, "?tools=short")))
	for _, n := range names {
		if n != moreToolsName && n != useToolName && !sidedTools[n] {
			t.Errorf("a sided token is listed %s", n)
		}
	}
	for tool, args := range map[string]map[string]any{
		"get_day":     {"date": "2026-12-30"},
		"claim_state": {"name": "slots/one", "by": "work-only"},
	} {
		if out, failed := s.call(side, useToolName, map[string]any{"tool": tool, "arguments": args}); !failed || !strings.Contains(out["text"].(string), "is not yours to use") {
			t.Errorf("use_tool %s with a sided token: %v", tool, out)
		}
	}
	if out, failed := s.call(side, moreToolsName, map[string]any{}); failed || len(out["areas"].([]any)) != 1 || at(out, "areas", 0, "area") != "boards" {
		t.Errorf("a sided token's other tools are the two that read boards: %v", out)
	}
}

func TestWhoIsListedTheShortList(t *testing.T) {
	s := newHub(t)
	wide := s.token("wide", "all", "journal:write", "admin:write")
	narrow := s.token("narrow", "briefs:write")
	states := s.token("states", "state:write")
	middling := s.token("middling", "briefs:write", "journal:write", "days:read") // under the mark, with tools beyond the everyday ones

	isShort := func(tok, query string) bool {
		return strings.Contains(" "+toolNames(s.listTools(tok, query))+" ", " more_tools ")
	}
	set := func(mode string) {
		cfg := loadConfig()
		cfg.MCPTools = mode
		if err := saveConfig(cfg); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(strings.Fields(toolNames(s.listTools(middling, "")))); n > shortAbove || n < 20 {
		t.Fatalf("the middling token has %d tools; the test means it to be just under %d", n, shortAbove)
	}
	for _, c := range []struct {
		mode, tok, query string
		short            bool
	}{
		{"", wide, "", true}, {"", wide, "?tools=all", false}, {"", wide, "?tools=short", true}, {"", wide, "?tools=tiny", true},
		{"", narrow, "", false}, {"", states, "", false}, {"", middling, "", false}, {"", middling, "?tools=short", true},
		// Nothing of a brief-writer's is beyond the everyday tools, and nothing of a state-keeper's is among them.
		{"", narrow, "?tools=short", false}, {"", states, "?tools=short", false},
		{toolsAuto, wide, "", true}, {toolsAuto, middling, "", false},
		{toolsAll, wide, "", false}, {toolsAll, wide, "?tools=short", true},
		{toolsShort, wide, "", true}, {toolsShort, middling, "", true}, {toolsShort, narrow, "", false}, {toolsShort, wide, "?tools=all", false},
	} {
		set(c.mode)
		if got := isShort(c.tok, c.query); got != c.short {
			t.Errorf("mcp_tools=%q, %s: short list %v, want %v", c.mode, c.query, got, c.short)
		}
	}
	// A narrow token's list is what it was before there was a short one.
	set("")
	if got := toolNames(s.listTools(narrow, "")); got != "create_brief update_brief complete_checklist_item archive_brief list_briefs get_brief get_brief_photo upload_attachment search_entries list_tags get_tag" {
		t.Errorf("a brief-writer's list: %s", got)
	}
	if err := validateSetting("mcp_tools", "tiny"); err == nil {
		t.Errorf("mcp_tools takes auto, all or short")
	}
	for _, v := range []string{toolsAuto, toolsAll, toolsShort} {
		if err := validateSetting("mcp_tools", v); err != nil {
			t.Errorf("mcp_tools %s: %v", v, err)
		}
	}
}

// update_brief takes what create_brief takes, and does not say it twice.
func TestAChangeDoesNotRepeatWhatFilingSaid(t *testing.T) {
	sandbox(t)
	create, update := briefFields(true), briefFields(false)
	// The fields the two share, as each describes them.
	shared := func(fields props) int {
		n := 0
		for name := range create {
			if other, ok := update[name]; ok && other != nil {
				raw, _ := json.Marshal(fields[name])
				n += len(raw)
			}
		}
		return n
	}
	if c, u := shared(create), shared(update); u*2 > c {
		t.Errorf("the fields update_brief shares with create_brief take %d characters beside %d there", u, c)
	}
	for name, field := range create {
		if name == "idempotency_key" || name == "source_agent" {
			continue
		}
		other, ok := update[name].(map[string]any)
		if !ok {
			t.Errorf("update_brief takes %s as well", name)
			continue
		}
		// The shape is the same to the letter; only the words are left out.
		a, _ := json.Marshal(bare(field))
		b, _ := json.Marshal(bare(other))
		if string(a) != string(b) {
			t.Errorf("%s has another shape in update_brief:\n%s\n%s", name, a, b)
		}
	}
	// The field descriptions of create_brief are untouched by it.
	if d, _ := at(create, "sections", "items", "properties", "body_md", "description").(string); !strings.Contains(d, "![caption](att_") {
		t.Errorf("create_brief still says how a picture is placed: %q", d)
	}
	if d, _ := at(sectionSchema, "properties", "body_md", "description").(string); d == "" {
		t.Errorf("leaving the words out of one copy must not take them out of the original")
	}
	for _, name := range []string{"sections", "checklist", "attachments", "tags", "cover", "deadline", "kind", "area", "waiting", "brief_id", "status", "add_sections", "if_version"} {
		if d, _ := at(update, name, "description").(string); d == "" {
			t.Errorf("update_brief says what is particular to changing %s", name)
		}
	}
}
