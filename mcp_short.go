package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
)

// A client that may use every tool is sent the definition of every tool at
// the start of each conversation, whether it goes on to file one brief or
// nothing at all: seventy definitions, some eighteen thousand tokens. So such
// a client is listed the tools of everyday use, and two more that reach the
// rest: more_tools returns the descriptions of the others on request, and
// use_tool runs one. Nothing about what a token may do changes; only what it
// is told before it asks.

const (
	toolsAuto  = "auto"  // the short list for a token with more than shortAbove tools
	toolsAll   = "all"   // every tool, always
	toolsShort = "short" // the short list for every token that has tools beyond it

	// shortAbove is where auto switches: a token with more tools than this is
	// one that holds most of Daybook, and pays for all of it in every conversation.
	shortAbove = 30

	moreToolsName = "more_tools"
	useToolName   = "use_tool"
)

// everydayTools are listed to everyone who may use them: briefs, the journal,
// topics, search, and reading a day.
var everydayTools = map[string]bool{
	"create_brief": true, "update_brief": true, "complete_checklist_item": true, "archive_brief": true,
	"list_briefs": true, "get_brief": true, "get_brief_photo": true, "upload_attachment": true,
	"search_entries": true, "get_day": true, "add_note": true, "list_days": true,
	"add_journal_material": true, "list_journal": true, "get_journal_day": true, "get_journal_photo": true,
	"write_journal": true, "set_journal_tags": true, "list_tags": true, "get_tag": true,
}

// toolArea is a group of the tools that are not listed in the short list.
type toolArea struct {
	Name  string
	About string // one line, for the model to decide whether to look
	Guide string // how the area is meant to be used, handed over with its tools
	Tools []string
}

var toolAreas = []toolArea{
	{Name: "days", About: "the work report of a day: change it, have it written again, time spent per project, the earlier versions of a document",
		Tools: []string{"update_report", "generate_report", "get_effort", "get_document_history"}},
	{Name: "projects", About: "the user's projects and their roadmaps: read, write or draft a roadmap, rename or merge a project, stop counting one",
		Tools: []string{"list_projects", "get_project", "write_roadmap", "draft_roadmap", "rename_project", "hide_project"}},
	{Name: "reviews", About: "the review of a month, a quarter or a year, and the letter about a year: read one, write one, have one written",
		Tools: []string{"list_summaries", "get_summary", "write_summary", "generate_summary", "get_letter", "generate_letter"}},
	{Name: "state", About: "shared state: who is using something only one can hold (a port, an environment, a sequence); claim, release, hand over, history",
		Guide: stateGuide,
		Tools: []string{"list_states", "get_state", "claim_state", "release_state", "set_state", "state_history", "transfer_state"}},
	{Name: "metrics", About: "numbers over time: report one, read a series, and the sources Daybook reads by itself every day",
		Guide: metricsGuide,
		Tools: []string{"list_metrics", "query_series", "report_metric", "list_sources", "describe_source", "query_snapshots", "report_snapshot", "propose_source", "enable_source", "backfill_metric"}},
	{Name: "boards", About: "boards of widgets (a chart, a table, a number, a list) on the user's pages: make, change, arrange, remove",
		Guide: boardsGuide,
		Tools: []string{"list_boards", "get_board", "preview_widget", "create_widget", "update_widget", "delete_widget", "restore_widget", "update_board", "delete_board"}},
	{Name: "settings", About: "the hub itself: the user's machines and the jobs asked of them, the settings, a colour theme, how the journal is written",
		Tools: []string{"list_devices", "device_status", "create_collector_job", "get_job", "list_jobs", "get_config", "update_config", "save_theme", "update_journal_style"}},
}

// toolSet is what one token is listed: the tools themselves, and whether
// they are the short list.
type toolSet struct {
	listed []mcpTool // what tools/list names
	behind []mcpTool // what the token may use and is not listed
}

func (s toolSet) short() bool { return len(s.behind) > 0 }

// toolsFor decides what a token is listed. The address the client connects
// to has the last word (/mcp?tools=all), then the hub's setting.
func toolsFor(r *http.Request, tok Token) toolSet {
	var allowed []mcpTool
	for _, t := range mcpTools() {
		if t.allowed(tok) {
			allowed = append(allowed, t)
		}
	}
	mode := r.URL.Query().Get("tools")
	if mode != toolsAll && mode != toolsShort {
		mode = loadConfig().MCPTools
	}
	if mode == toolsAll || (mode != toolsShort && len(allowed) <= shortAbove) {
		return toolSet{listed: allowed}
	}
	set := toolSet{}
	for _, t := range allowed {
		if everydayTools[t.Name] {
			set.listed = append(set.listed, t)
		} else {
			set.behind = append(set.behind, t)
		}
	}
	// A list of nothing but the way to the rest would be no list.
	if len(set.listed) == 0 || len(set.behind) == 0 {
		return toolSet{listed: allowed}
	}
	return set
}

// areasOf groups tools that are not listed by area, in the areas' own order.
func areasOf(behind []mcpTool) []toolArea {
	var out []toolArea
	for _, a := range toolAreas {
		var names []string
		for _, n := range a.Tools {
			for _, t := range behind {
				if t.Name == n {
					names = append(names, n)
				}
			}
		}
		if len(names) > 0 {
			a.Tools = names
			out = append(out, a)
		}
	}
	return out
}

func (s toolSet) areas() []toolArea { return areasOf(s.behind) }

func (s toolSet) areaNames() []string {
	var names []string
	for _, a := range s.areas() {
		names = append(names, a.Name)
	}
	return names
}

// instructions is what the client is told when it connects. The short list
// leaves the guides of the areas to more_tools, which hands each over with
// its tools.
func (s toolSet) instructions() string {
	if !s.short() {
		return mcpInstructions + hubInstructions
	}
	// The areas are named and no more: more_tools says what each is, to
	// every client, and this is read only by those that pass it on.
	return mcpInstructions + "\n\nDaybook does more than the tools you are listed: " + strings.Join(s.areaNames(), ", ") + ". " +
		"Those tools are left out of the list to keep it short, and are yours to use all the same: more_tools returns them, use_tool runs one. " +
		"Look there before telling the user that Daybook cannot do something."
}

// metaTools are the two that reach what is not listed. They are not part of
// mcpTools: they add no ability, and a command line has no use for them.
func (s toolSet) metaTools() []mcpTool {
	if !s.short() {
		return nil
	}
	var about []string
	for _, a := range s.areas() {
		about = append(about, a.Name+" ("+a.About+")")
	}
	names := s.areaNames()
	return []mcpTool{
		{
			Name: moreToolsName, Title: "Daybook's other tools",
			Description: "Daybook has more tools than this list names; they are left out to keep it short. This returns them. " +
				"With an area, or the name of one tool: the full descriptions and arguments, and how the area is meant to be used. Without arguments: every area with the names of its tools. " +
				"Then run one with use_tool. The areas: " + strings.Join(about, "; ") + ". " +
				"Look here before telling the user that Daybook cannot do something.",
			ReadOnly: true,
			Schema: schemaObject(props{
				"area": map[string]any{"type": "string", "enum": names, "description": "The area to read in full."},
				"tool": schemaString("Instead of an area: the name of one tool, to read that one alone."),
			}),
		},
		{
			Name: useToolName, Title: "Run one of Daybook's other tools",
			Description: "Run a tool that more_tools returned, by its name, with the arguments its description asks for. It answers exactly what that tool answers, " +
				"and what the tool refuses is refused the same. Read the tool with more_tools first: an argument it does not have is refused, not ignored. " +
				"A tool that takes something away also takes dry_run, to be told first what would go.",
			Destructive: true, // some of what it runs is
			Schema: schemaObject(props{
				"tool":      schemaString("The tool's name, e.g. claim_state."),
				"arguments": map[string]any{"type": "object", "description": "The tool's own arguments, as more_tools describes them. Leave out for a tool that takes none."},
			}, "tool"),
		},
	}
}

// listing is the answer to tools/list.
func (s toolSet) listing() []map[string]any {
	list := []map[string]any{}
	for _, t := range append(append([]mcpTool{}, s.listed...), s.metaTools()...) {
		list = append(list, map[string]any{
			"name": t.Name, "title": t.Title, "description": t.Description, "inputSchema": t.Schema,
			"annotations": map[string]any{"title": t.Title, "readOnlyHint": t.ReadOnly, "destructiveHint": t.Destructive,
				"idempotentHint": t.ReadOnly || t.Idempotent, "openWorldHint": false},
		})
	}
	return list
}

// describeTools answers more_tools. It describes only what the token may use,
// whatever list that token was given: the answer is the same for a client
// that was listed everything and asks anyway.
func describeTools(tok Token, raw json.RawMessage) (any, error) {
	var in struct {
		Area string `json:"area"`
		Tool string `json:"tool"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, usageErr(`{"area": "state"}`, "the arguments do not fit: %v", err)
		}
	}
	if err := (mcpTool{Name: moreToolsName, Schema: schemaObject(props{"area": nil, "tool": nil})}).unknownArgs(raw); err != nil {
		return nil, err
	}
	in.Area, in.Tool = strings.ToLower(strings.TrimSpace(in.Area)), strings.TrimSpace(in.Tool)

	byName := map[string]mcpTool{}
	var behind []mcpTool
	for _, t := range mcpTools() {
		if t.allowed(tok) && !everydayTools[t.Name] {
			byName[t.Name] = t
			behind = append(behind, t)
		}
	}
	areas := areasOf(behind)
	var areaNames []string
	for _, a := range areas {
		areaNames = append(areaNames, a.Name)
	}
	full := func(name string) map[string]any {
		t := byName[name]
		m := map[string]any{"name": t.Name, "title": t.Title, "description": t.Description, "arguments": t.Schema}
		if t.ReadOnly {
			m["read_only"] = true
		}
		if t.Destructive {
			m["takes_away"] = true
		}
		return m
	}
	const then = `Run one with use_tool: {"tool": "<name>", "arguments": {…}}.`
	// A tool's name given as the area, or an area's as the tool, is plain enough.
	isArea := func(name string) bool {
		for _, a := range areas {
			if a.Name == name {
				return true
			}
		}
		return false
	}
	if _, ok := byName[in.Area]; ok && in.Tool == "" && !isArea(in.Area) {
		in.Tool, in.Area = in.Area, ""
	} else if low := strings.ToLower(in.Tool); isArea(low) && in.Area == "" {
		in.Area, in.Tool = low, ""
	}

	switch {
	case in.Tool != "":
		if _, ok := byName[in.Tool]; !ok {
			for _, t := range mcpTools() {
				if t.Name != in.Tool {
					continue
				}
				if !t.allowed(tok) {
					return nil, fail("the user gives a token its scopes in Settings → Agents", "%s is not yours to use: this token lacks the scope for it (%s).", t.Name, strings.Join(t.Scopes, " or "))
				}
				return nil, usageErr("", "%s is in your list of tools already: call it directly.", t.Name)
			}
			var names []string
			for n := range byName {
				names = append(names, n)
			}
			sort.Strings(names)
			return nil, usageErr("the tools there are: "+strings.Join(names, ", "), "there is no tool %q.", cut(in.Tool, 60))
		}
		out := map[string]any{"tools": []map[string]any{full(in.Tool)}, "then": then}
		for _, a := range areas {
			if contains(a.Tools, in.Tool) {
				out["area"] = a.Name
				if a.Guide != "" {
					out["guide"] = a.Guide
				}
			}
		}
		return out, nil

	case in.Area != "":
		for _, a := range areas {
			if a.Name != in.Area {
				continue
			}
			tools := []map[string]any{}
			for _, n := range a.Tools {
				tools = append(tools, full(n))
			}
			out := map[string]any{"area": a.Name, "about": a.About, "tools": tools, "then": then}
			if a.Guide != "" {
				out["guide"] = a.Guide
			}
			return out, nil
		}
		if len(areaNames) == 0 {
			return nil, usageErr("", "there is no area %q: every tool you may use is in your list already.", cut(in.Area, 60))
		}
		return nil, usageErr("the areas are: "+strings.Join(areaNames, ", "), "there is no area %q.", cut(in.Area, 60))
	}

	index := []map[string]any{}
	for _, a := range areas {
		tools := []map[string]any{}
		for _, n := range a.Tools {
			tools = append(tools, map[string]any{"name": n, "title": byName[n].Title})
		}
		index = append(index, map[string]any{"area": a.Name, "about": a.About, "tools": tools})
	}
	return map[string]any{"areas": index,
		"then": `Call more_tools with {"area": "<area>"} or {"tool": "<name>"} for the descriptions and arguments, then use_tool to run one.`}, nil
}

// useToolArgs takes use_tool apart: which tool, and what to hand it. A
// model that was told "tool, then its arguments" sometimes writes the
// arguments beside the tool instead of inside arguments; that says the same
// thing, and is read as it was meant.
func useToolArgs(raw json.RawMessage) (string, json.RawMessage, error) {
	const hint = `{"tool": "claim_state", "arguments": {"name": "shared/port-8080", "by": "project-x"}}`
	given := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &given); err != nil {
			return "", nil, usageErr(hint, "the arguments do not fit: %v", err)
		}
	}
	var tool string
	text := func(key string) (string, bool) {
		var v string
		if raw, ok := given[key]; ok && json.Unmarshal(raw, &v) == nil {
			return strings.TrimSpace(v), true
		}
		return "", false
	}
	if v, ok := text("tool"); ok {
		tool = v
		delete(given, "tool")
	} else if v, ok := text("name"); ok { // what a tool call names it elsewhere
		tool = v
		delete(given, "name")
	}
	if tool == "" {
		return "", nil, usageErr(hint, "use_tool needs the name of the tool to run, as tool.")
	}
	if tool == useToolName || tool == moreToolsName {
		return "", nil, usageErr("", "%s is called directly, not through use_tool.", tool)
	}
	args, inside := given["arguments"]
	delete(given, "arguments")
	if len(given) > 0 {
		if inside {
			var beside []string
			for k := range given {
				beside = append(beside, cut(k, 60))
			}
			sort.Strings(beside)
			return "", nil, usageErr(hint, "use_tool takes tool and arguments; put %s inside arguments with the rest.", strings.Join(beside, ", "))
		}
		args, _ = json.Marshal(given)
	}
	args = bytes.TrimSpace(args)
	// Some clients send the arguments as JSON inside a string.
	if len(args) > 0 && args[0] == '"' {
		var inner string
		if json.Unmarshal(args, &inner) == nil {
			args = bytes.TrimSpace([]byte(inner))
		}
	}
	if len(args) == 0 || string(args) == "null" {
		args = []byte("{}")
	}
	if args[0] != '{' || !json.Valid(args) {
		return "", nil, usageErr(hint, "arguments has to be an object: the tool's own arguments.")
	}
	return tool, args, nil
}
