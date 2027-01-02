package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// The MCP endpoint is how an agent that is not on this computer works with
// Daybook: POST /mcp, with a token. It is the same operations the page and
// the command line use, named and described for a model that has never
// heard of Daybook; the descriptions here are its whole manual.
//
// Two ways of speaking are answered on the one address. Clients up to the
// 2025-11-25 revision open with `initialize`; from 2026-07-28 there is no
// opening, and every request names its protocol version in params._meta.
// Nothing is remembered between requests either way: no sessions, no
// streams, each answer one JSON object.

const (
	mcpModern      = "2026-07-28"
	mcpMetaVersion = "io.modelcontextprotocol/protocolVersion"
	mcpMetaServer  = "io.modelcontextprotocol/serverInfo"

	// JSON-RPC error codes, and the ones the 2026-07-28 revision added.
	rpcParseError     = -32700
	rpcInvalidRequest = -32600
	rpcNoMethod       = -32601
	rpcInvalidParams  = -32602
	rpcHeaderMismatch = -32020
	rpcBadVersion     = -32022
)

// mcpHandshake lists the revisions answered to `initialize`, newest first.
var mcpHandshake = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

const mcpInstructions = `Daybook is the user's own hub: a work log that writes itself from their coding sessions, commits, calendar and tasks, and an inbox of briefs.

A brief is something you prepared for the user to act on away from this conversation: in a shop, at a counter, on a trip, at the printer. What to buy, what to say, the steps, the files, the deadline. The user opens it on a phone, ticks its items off and puts it away, and it stays searchable afterwards. File one with create_brief when your answer is something the user will need again later, somewhere else. Do not file one for a short answer, for a reminder (that belongs in their task manager), or for a record of what happened (add_note, when you have it).

Writing a good brief:
- title: what it is for, the way the user would look for it later ("Return the jacket to REI", not "Return instructions").
- sections: for an errand, one short part per purpose, each with a heading. Markdown: headings, lists, tables, quotes, bold, links.
- A section the user will hold up to someone else (a shop assistant, a clerk) gets display_mode "show_to_staff": written in that person's language, a few short lines, nothing private. It is shown full screen in large type.
- checklist: the user's own actions, one short line each, in the order they will be done. Not a copy of the sections.
- attachments: files the user has to open or print (labels, tickets, confirmations). Upload each with upload_attachment first, then name the ids.
- deadline only when there is a real one; date_range for something that spans days, such as a trip.
- tags: one to three topics to find it by. Topics are shared with the journal, and a topic's page lists the briefs and the entries that carry it: call list_tags and reuse the user's own words before making a new one.
- Pass an idempotency_key with create_brief (any string that is unique to this request), so that a retry does not file it twice.

A brief can also be something to read, keep and share: a travelogue, a plan, a guide. Then no shape is expected, and you write it the way it reads best:
- chapters as sections with headings, or the whole piece as one section with no heading and its own ## headings;
- a picture, a video or a recording placed in the text by a line of its own, ![caption](att_…); several such lines in a row are shown side by side. A file placed this way need not be listed under attachments as well;
- cover: one of its pictures, shown large on top;
- no checklist unless there is something to tick.

Four things the page does with what you write, in any brief:
- Something the user will copy or read out (an order number, a confirmation code, a phone number, an address) goes in ` + "`backticks`" + `: a tap on it copies it.
- Something another person should get by scanning (a link, a Wi-Fi password, a contact) goes in a block of its own, a line ` + "```qr" + `, the text, a line ` + "```" + `: the page draws the QR code, large in a show_to_staff section. Up to about 600 bytes. A code the shop issued (a return barcode) is not redrawn: attach the picture of it.
- Amounts go in a ledger, never in a table you add up yourself: a line ` + "```ledger" + `, then one line per amount as "label | amount | note", then ` + "```" + `. Put [x] in front of a line that is settled, [ ] in front of one still open, [-] in front of one shown but not counted. The page adds up the total, the settled and the open, and get_brief returns the same sums under ledgers: quote those, do not write totals into the text. To change one amount or its state, rewrite that line.
- Steps in the order they come (milestones, the stages of a plan, what happened when) go in a timeline, not in a list: a line ` + "```timeline" + `, then one line per step as "what | when | note", then ` + "```" + `. Put [x] in front of a step that is done and [>] in front of the one under way; any other is still to come. when and note may be left out. To move a step along later, send update_brief only mark_steps: the user does the same by a tap on the step.

When the next move is somebody else's (a refund to arrive, a reply, a delivery), say so with waiting: {"on": "who, for what", "follow_up_days": 5}. The user then sees on whom each brief waits and for how long, and the brief is brought up when it is time to ask again. After asking again, set followed_up to that day; when the answer is there, send waiting: {} and write what came of it.
The user sorts briefs into kinds of their own making (records, trips, errands, whatever theirs are). list_briefs returns the list under kinds. Give a new brief the kind it plainly belongs to, by that name; when none fits, leave kind out and say so, and the user decides: you cannot add a kind, and a name that is not on the list is refused with the list. A kind marked keep holds what is never done, and its briefs are long-lived without your saying so.
When the user has put photos into a brief and asks you to write it up, read it (get_brief), look at each picture (get_brief_photo) and then write the text around them with update_brief, each picture where it belongs with a caption that says what it shows.

After filing, give the user the brief's url. To change a brief, use update_brief on the same id instead of filing another; read it first with get_brief, because the user may have ticked items since. Times are RFC 3339; dates are YYYY-MM-DD in the user's time zone.` + journalInstructions

// withContent is a tool's result with more for the model to take in than
// the JSON: a picture.
type withContent struct {
	result  any
	content []map[string]any
}

// mcpCall is one tool call.
type mcpCall struct {
	args json.RawMessage
	by   string // who the change is credited to
	base string // where this Daybook is reached, for the links handed back
	tok  Token
}

// into reads the arguments. What is wrong with them is told to the model as
// the tool's result, so that it can correct the call.
func (c *mcpCall) into(v any) error {
	if len(bytes.TrimSpace(c.args)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(c.args))
	if err := dec.Decode(v); err != nil {
		return usageErr("check the tool's input schema", "the arguments do not fit: %v", err)
	}
	return nil
}

// mcpTool is one tool. A token sees it when it holds any of Scopes.
type mcpTool struct {
	Name        string
	Title       string
	Description string
	Scopes      []string
	Schema      map[string]any
	ReadOnly    bool
	Idempotent  bool
	Destructive bool // it takes something away; such a tool also takes dry_run
	// Also are arguments taken without being offered: another spelling of
	// one that is, which an agent may send from what it saw elsewhere.
	Also []string
	Run  func(c *mcpCall) (any, error)
}

// unknownArgs refuses an argument the tool does not have. Left alone, a
// misspelt one is dropped without a word and the tool does something other
// than what was meant: a file sent as "data_base64" would be answered with
// an upload address, as if no file had come.
func (t mcpTool) unknownArgs(raw json.RawMessage) error {
	var given map[string]json.RawMessage
	if json.Unmarshal(orObject(raw), &given) != nil {
		return nil // the tool says what is wrong with it
	}
	known, _ := t.Schema["properties"].(props)
	var names, extra []string
	for k := range known {
		names = append(names, k)
	}
	for k := range given {
		if _, ok := known[k]; !ok && !contains(t.Also, k) {
			extra = append(extra, k)
		}
	}
	if len(extra) == 0 {
		return nil
	}
	sort.Strings(names)
	sort.Strings(extra)
	takes := "it takes no arguments"
	if len(names) > 0 {
		takes = "it takes: " + strings.Join(names, ", ")
	}
	for i, k := range extra {
		extra[i] = fmt.Sprintf("%q", cut(k, 60))
	}
	return usageErr(takes, "%s has no argument %s.", t.Name, strings.Join(extra, ", "))
}

func (t mcpTool) allowed(tok Token) bool {
	if tok.Area != "" && !sidedTools[t.Name] {
		return false
	}
	for _, s := range t.Scopes {
		if tok.can(s) {
			return true
		}
	}
	return len(t.Scopes) == 0
}

// ---- JSON Schema, written short ----

type props = map[string]any

func schemaObject(p props, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": p}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func schemaString(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func schemaList(items map[string]any, desc string) map[string]any {
	return map[string]any{"type": "array", "items": items, "description": desc}
}

var (
	sectionSchema = schemaObject(props{
		"heading": schemaString("What this part is, in a few words. Leave it out for a part that needs none: a piece that reads straight through can be one section with sub-headings of its own."),
		"body_md": schemaString("Its text, in Markdown, as free as the content asks: sub-headings (## and ###), lists, tables, quotes (>), links, emphasis. " +
			"To place a picture, a video or a recording in the text, give it a line of its own: ![caption](att_…), with the id upload_attachment returned or one get_brief lists. " +
			"Several such lines in a row are laid out side by side. A picture from another site is not shown; upload it. " +
			"To mention another brief, write [[brief_…]] with its id: it is shown as a link with that brief's current title, and that brief lists this one. [[brief_…|words]] shows your words instead."),
		"display_mode": map[string]any{"type": "string", "enum": []string{showToStaff}, "description": "Set only on a section the user will hold up to another person: it is shown full screen in large type."},
	}, "body_md")
	checkSchema = schemaObject(props{
		"text": schemaString("One action for the user, on one short line."),
		"id":   schemaString("Optional. A short id of your choice; one is given otherwise."),
		"done": map[string]any{"type": "boolean", "description": "Leave out unless it is already done."},
	}, "text")
	briefIDSchema = schemaString("The brief's id, e.g. brief_0a1b2c3d4e5f.")
)

// bare is a schema without its descriptions: the shape alone.
func bare(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, inner := range t {
			if _, isText := inner.(string); k == "description" && isText {
				continue
			}
			out[k] = bare(inner)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, inner := range t {
			out[i] = bare(inner)
		}
		return out
	}
	return v
}

func briefFields(creating bool) props {
	p := props{
		"title": schemaString("What the brief is for, the way the user would look for it later."),
		"sections": schemaList(sectionSchema, "The content. For an errand: one headed part per purpose, kept short. For something to read (a travelogue, a plan, a guide): "+
			"write it the way it reads best, in chapters or as one part, with its pictures placed in the text where they belong. No fixed shape is expected."),
		"checklist":   schemaList(checkSchema, "The user's own actions, in the order they will be done. Leave it out when there is nothing to tick."),
		"attachments": schemaList(schemaString("An attachment id from upload_attachment."), "Files the user has to open or print. A file placed in a section's text is one of the brief's files by that alone, and is shown there instead of in the list of files."),
		"cover":       schemaString("The id of one of its pictures, to show large under the title and small in lists: for a travelogue or anything read more than acted on. An empty string removes it."),
		"deadline":    schemaString("When it has to be done by, if there is a real deadline: a date (the end of that day) or an RFC 3339 time. An empty string removes it."),
		"date_range":  schemaList(schemaString("YYYY-MM-DD"), "First and last day it is about, for a trip or anything that spans days."),
		"tags": schemaList(schemaString("A topic, e.g. car, returns, travel. Without the #."), "One to three topics to find it by. They are the same topics the journal uses, "+
			"and each has a page that lists what carries it. Reuse the user's own topics (list_tags) before making a new one."),
		"project":     schemaString("The project it belongs to, when it belongs to one of the user's projects."),
		"pinned":      map[string]any{"type": "boolean", "description": "Keeps a long-lived brief on the user's home page. Leave it out unless the user asks for that: a brief in progress is on the home page anyway, and so is one that waits on somebody or has money still open. Default false."},
		"kind":        schemaString("The kind the user sorts it into: one of the names list_briefs returns under kinds, and only one of those. Leave it out when none fits; an empty string takes it out of its kind."),
		"standing":    map[string]any{"type": "boolean", "description": "True for what is kept for the long run and is never done in a few days: goals for the year, a bucket list, a reference the user comes back to. It is listed apart from what is in progress, and no deadline chases it. Default false: most briefs are for one errand. Only for a brief without a kind: one with a kind is long-lived when its kind is kept."},
		"area":        map[string]any{"type": "string", "enum": []string{areaWork, areaLife, ""}, "description": "The side of the user's life it belongs to, when that is plain: work or life. They filter by it, and a guest or a token held to work sees only work. Leave it out when unsure; an empty string removes it."},
		"linked_task": schemaObject(props{"app": schemaString("The task manager it is in."), "ref": schemaString("The task's id there.")}, "app", "ref"),
		"waiting": schemaObject(props{
			"on":             schemaString("Who or what the brief waits on, in a few words: \"the shop, for the refund\". Left out, the wait it has goes on with what else you say here."),
			"since":          schemaString("YYYY-MM-DD, the day the wait began. Default: today, or the day it already had."),
			"follow_up_days": map[string]any{"type": "integer", "description": "After this many days without a word it is time to ask again, and the brief comes first on the user's home page. Default 7."},
			"followed_up":    schemaString("YYYY-MM-DD, the day the user, or you for them, asked again. The days count from it; since is kept, so the brief still says how long the wait has been in all."),
		}),
	}
	p["waiting"].(map[string]any)["description"] = "Set while the next move is somebody else's: a refund to arrive, a reply, a parcel. The brief then says on whom it waits and for how long, and is brought up when it is time to ask again. {} (all fields empty) ends the wait; so does finishing or archiving the brief."
	if creating {
		p["idempotency_key"] = schemaString("Any string unique to this request. A retry with the same key returns the brief the first call filed.")
		p["source_agent"] = schemaString("Your name, as the user knows you. Defaults to the name of the token.")
		return p
	}
	// A change takes what filing takes, and create_brief has said what each
	// field means: saying it all again would cost every conversation a
	// second copy. Here a field says only what is particular to changing it.
	for k, v := range p {
		p[k] = bare(v)
	}
	for k, d := range map[string]string{
		"sections":    "Every section, in place of the ones there. To add to them instead, use add_sections.",
		"checklist":   "The whole checklist, in place of the one there. To add to it instead, use add_checklist.",
		"attachments": "Every attachment id, in place of the ones there. To add to them instead, use add_attachments.",
		"tags":        "All its topics, in place of the ones there.",
		"cover":       "An empty string removes it.",
		"deadline":    "An empty string removes it.",
		"kind":        "An empty string takes it out of its kind.",
		"area":        "An empty string removes it.",
		"waiting":     "{} ends the wait. Fields left out of it keep what the wait already has.",
	} {
		p[k].(map[string]any)["description"] = d
	}
	p["brief_id"] = briefIDSchema
	p["status"] = map[string]any{"type": "string", "enum": []string{briefActive, briefDone, briefArchived}, "description": "active brings a finished or archived brief back to the inbox."}
	p["add_sections"] = schemaList(bare(sectionSchema).(map[string]any), "Sections to add after the ones there, without resending those.")
	p["add_checklist"] = schemaList(bare(checkSchema).(map[string]any), "Items to add to the end of the checklist, without resending the list.")
	p["add_attachments"] = schemaList(schemaString("An attachment id."), "Attachments to add to the ones there.")
	p["mark_steps"] = schemaList(schemaObject(props{
		"step":  schemaString("The step's title, or its number over the whole brief (1 is the first step)."),
		"state": map[string]any{"type": "string", "enum": []string{stepDone, stepNow, stepNext}},
	}, "step", "state"), "Moves a timeline along without resending any text: each step named gets its state (done; now, for the one under way; next, for one still to come) and every other line stays as it is.")
	p["if_version"] = map[string]any{"type": "integer", "description": "The version you read. The change is refused if the brief has changed since."}
	return p
}

// mcpTools is every tool there is; a token may use the ones its scopes
// cover, and is listed them all or the everyday ones (mcp_short.go).
func mcpTools() []mcpTool {
	return append(append(append(append(briefTools(), hubTools()...), journalTools()...), tagTools()...), moreTools()...)
}

func toolNamed(name string) (mcpTool, bool) {
	for _, t := range mcpTools() {
		if t.Name == name {
			return t, true
		}
	}
	return mcpTool{}, false
}

func briefTools() []mcpTool {
	return []mcpTool{
		{
			Name:  "create_brief",
			Title: "File a brief",
			Description: "File a brief in the user's Daybook inbox: something you prepared for them to act on later, away from this conversation " +
				"(a shopping list with a page to show the shop assistant, a return with its labels and deadline, the details of a trip, installation steps), " +
				"or something you wrote for them to read, keep and share (a travelogue with their photos, a plan, a guide). " +
				"They open it on their phone, tick the checklist if it has one and put it away; it stays searchable, and they can hand it on with a share link. " +
				"Its text is free Markdown with pictures placed where they belong; see sections. " +
				"Needs a title and at least one of sections, checklist, attachments. Returns the brief with its url: give that to the user. " +
				"Not for a one-line reminder or a task (their task manager), nor for recording what happened today (add_note).",
			Scopes: []string{"briefs:write"},
			Schema: schemaObject(briefFields(true), "title"),
			Run: func(c *mcpCall) (any, error) {
				var in BriefInput
				if err := c.into(&in); err != nil {
					return nil, err
				}
				in.Status, in.IfVersion, in.AddSections, in.AddChecklist, in.AddAttachments = nil, 0, nil, nil, nil
				b, created, err := createBrief(in, c.by)
				if err != nil {
					return nil, err
				}
				return warnLinks(map[string]any{"created": created, "brief": b.linked(c.base)}, b, c.tok.Area, c.base), nil
			},
			Idempotent: true,
		},
		{
			Name:  "update_brief",
			Title: "Change a brief",
			Description: "Change a brief that is already filed. Fields you leave out stay as they are. sections, checklist, attachments and tags replace " +
				"what is there; add_sections, add_checklist and add_attachments add to it. Items the user already ticked stay ticked unless you send done for them. " +
				"The earlier text is kept as a version. Read the brief first (get_brief), and pass its version as if_version when you rewrite content. " +
				"Every field it shares with create_brief means what it means there and is written the same way; they are described there, not again here. In the text, [[brief_…]] or [[brief_…|words]] links to another brief; keep a [[other-…]] you read as it is.",
			Scopes: []string{"briefs:write"},
			Schema: schemaObject(briefFields(false), "brief_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					BriefInput
					ID string `json:"brief_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				in.SourceAgent, in.IdempotencyKey = nil, ""
				b, err := updateBrief(in.ID, in.BriefInput, c.by)
				if err != nil {
					return nil, err
				}
				res := map[string]any{"brief": b.linked(c.base)}
				if in.Sections != nil || len(in.AddSections) > 0 || in.Checklist != nil || len(in.AddChecklist) > 0 {
					warnLinks(res, b, c.tok.Area, c.base)
				}
				return res, nil
			},
		},
		{
			Name:        "complete_checklist_item",
			Title:       "Tick a checklist item",
			Description: "Tick one item of a brief's checklist, because the user told you it is done. done false unticks it. Normally the user ticks items themselves on the page.",
			Scopes:      []string{"briefs:write"},
			Schema: schemaObject(props{
				"brief_id": briefIDSchema,
				"item_id":  schemaString("The item's id, as get_brief lists it (c1, c2…)."),
				"done":     map[string]any{"type": "boolean", "description": "Default true."},
			}, "brief_id", "item_id"),
			Idempotent: true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID   string `json:"brief_id"`
					Item string `json:"item_id"`
					Done *bool  `json:"done"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				b, err := checkItem(in.ID, in.Item, in.Done == nil || *in.Done, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"brief": b.linked(c.base)}, nil
			},
		},
		{
			Name:  "archive_brief",
			Title: "Finish or put away a brief",
			Description: "Take a brief out of the inbox, when the user says it is finished or no longer needed. outcome done: they did what it was for. " +
				"outcome archived: put away without that. It is kept, filed under today, and can still be found by search. update_brief with status active brings it back.",
			Scopes: []string{"briefs:write"},
			Schema: schemaObject(props{
				"brief_id": briefIDSchema,
				"outcome":  map[string]any{"type": "string", "enum": []string{briefDone, briefArchived}, "description": "Default archived."},
			}, "brief_id"),
			Idempotent: true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID      string `json:"brief_id"`
					Outcome string `json:"outcome"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Outcome == "" {
					in.Outcome = briefArchived
				}
				if in.Outcome != briefDone && in.Outcome != briefArchived {
					return nil, usageErr("", "outcome is done or archived, not %q.", in.Outcome)
				}
				b, err := updateBrief(in.ID, BriefInput{Status: &in.Outcome}, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"brief": b.linked(c.base)}, nil
			},
		},
		{
			Name:        "list_briefs",
			Title:       "List briefs",
			Description: "List the user's briefs, without their text: title, status, checklist progress, deadline, what each waits on (and follow_up_due when it is time to ask again), url. By default the ones still in the inbox. Use it to find a brief to update before filing a second one on the same subject. It also returns kinds: the kinds the user sorts briefs into, in their order, each with keep and how many briefs it holds; each brief says its kind, and one without is unsorted.",
			Scopes:      []string{"briefs:read"},
			Schema: schemaObject(props{
				"status":  map[string]any{"type": "string", "enum": []string{briefActive, briefDone, briefArchived, "all"}, "description": "Default active."},
				"project": schemaString("Only the briefs that belong to this project."),
				"kind":    schemaString("Only the briefs of this kind, by its name."),
			}),
			ReadOnly: true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Status  string `json:"status"`
					Project string `json:"project"`
					Kind    string `json:"kind"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Status == "" {
					in.Status = briefActive
				}
				list := []BriefSummary{}
				for _, b := range listBriefs(in.Status) {
					if c.tok.Area != "" && b.Area != c.tok.Area || in.Project != "" && b.Project != in.Project || in.Kind != "" && kindKey(in.Kind) != kindKey(b.Kind) {
						continue
					}
					list = append(list, b.linked(c.base).summary())
				}
				kinds, loose := kindInfos(c.tok.Area)
				return map[string]any{"briefs": list, "kinds": kinds, "unsorted": loose}, nil
			},
		},
		{
			Name:        "get_brief",
			Title:       "Read a brief",
			Description: "Read one brief in full: sections, checklist with what is ticked, attachments, deadline, what it waits on, status and version; and, under ledgers, what each ledger in its text comes to; under links_to and linked_from, the briefs its text links to and those that link to it. To see what one of its pictures shows, get_brief_photo.",
			Scopes:      []string{"briefs:read"},
			Schema:      schemaObject(props{"brief_id": briefIDSchema}, "brief_id"),
			ReadOnly:    true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID string `json:"brief_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				b, err := readBrief(in.ID)
				if err != nil {
					return nil, err
				}
				res := addLinks(map[string]any{"brief": b.linked(c.base)}, b, c.tok.Area, c.base)
				// What its ledgers come to, so that nobody adds them up again.
				if sums := briefLedgers(b); len(sums) > 0 {
					res["ledgers"] = sums
				}
				return res, nil
			},
		},
		{
			Name:  "get_brief_photo",
			Title: "Look at a picture of a brief",
			Description: "Hands you one picture among a brief's files as a picture, so that you can write about what it shows, caption it and place it where it belongs. " +
				"For when the user put photos into a brief and asked you to write it up. Give the brief and the id of a file get_brief lists. " +
				"Only pictures: a video, a recording or a document cannot be shown to you.",
			Scopes:   []string{"briefs:read"},
			ReadOnly: true,
			Schema:   schemaObject(props{"brief_id": briefIDSchema, "attachment_id": schemaString("The file's id, att_….")}, "brief_id", "attachment_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Brief string `json:"brief_id"`
					ID    string `json:"attachment_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				b, err := readBrief(in.Brief)
				if err != nil {
					return nil, err
				}
				// Only a file this brief shows: an id is no way to a file of
				// another brief, a note or the journal.
				a, ok := b.file(strings.TrimSpace(in.ID))
				m, there := attachmentMeta(a.ID)
				if !ok || !there || m.Use == useJournal {
					return nil, fail("its files are in get_brief", "%s has no file %q.", b.ID, in.ID)
				}
				if !strings.HasPrefix(m.Mime, "image/") {
					return nil, fail("go by its name and by what the user wrote", "%s is %s, not a picture, and cannot be shown to you.", m.Name, m.Mime)
				}
				if m.Size > maxInlinePhoto {
					return nil, fail("go by its name and by what the user wrote", "%s is %d MB, too large to hand over as a picture.", m.Name, m.Size>>20)
				}
				raw, err := os.ReadFile(attachData(m.ID))
				if err != nil {
					return nil, err
				}
				ref := m.ref()
				ref.URL = c.base + "/api/attachments/" + m.ID
				return withContent{result: map[string]any{"attachment": ref, "placed": contains(placedFiles(b.Sections), m.ID), "cover": b.Cover == m.ID},
					content: []map[string]any{{"type": "image", "data": base64.StdEncoding.EncodeToString(raw), "mimeType": m.Mime}}}, nil
			},
		},
		{
			Name:  "upload_attachment",
			Title: "Upload a file for a brief",
			Description: "Store a file the user will open or print from a brief (a return label, a ticket, a confirmation), at most 25 MB. Three ways: " +
				"text, for a file you write yourself; content_base64, for a small binary file you hold (up to about 2 MB); or neither, and you get an upload_url: " +
				"send the bytes there with one HTTP PUT within 15 minutes (curl -T label.pdf '<upload_url>'), which answers with the attachment. " +
				"With brief_id the file is added to that brief; otherwise pass the returned id in attachments when you create the brief. " +
				"For the user's journal, pass journal: true (a photo, or a video or recording of up to 100 MB by upload_url), then name the id in add_journal_material.",
			Scopes: []string{"briefs:write", "journal:write"},
			Schema: schemaObject(props{
				"name":           schemaString("The file's name with its extension, e.g. return-label.pdf."),
				"mime":           schemaString("Its media type, e.g. application/pdf. Told from the name when left out."),
				"text":           schemaString("The file's contents, when it is text."),
				"content_base64": schemaString("The file's bytes in base64, when it is small."),
				"brief_id":       schemaString("Add it to this brief."),
				"journal":        map[string]any{"type": "boolean", "description": "true: the file is for the journal, not for a brief."},
			}, "name"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Name    string  `json:"name"`
					Mime    string  `json:"mime"`
					Text    *string `json:"text"`
					Base64  *string `json:"content_base64"`
					Brief   string  `json:"brief_id"`
					Journal bool    `json:"journal"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if strings.TrimSpace(in.Name) == "" {
					return nil, usageErr("", "the file needs a name.")
				}
				if in.Brief != "" {
					if !c.tok.can("briefs:write") {
						return nil, fail("", "this token files nothing with a brief: it lacks briefs:write.")
					}
					if _, err := readBrief(in.Brief); err != nil {
						return nil, err
					}
				}
				// A token that writes only the journal uploads for the journal:
				// the file is the journal's from the start.
				use := ""
				if in.Journal || !c.tok.can("briefs:write") {
					if !c.tok.can("journal:write") || in.Brief != "" {
						return nil, fail("", "a file is for a brief or for the journal, and this token has to write the one it is for.")
					}
					use = useJournal
				}
				var body io.Reader
				switch {
				case in.Text != nil && in.Base64 != nil:
					return nil, usageErr("", "give text or content_base64, not both.")
				case in.Text != nil:
					body = strings.NewReader(*in.Text)
				case in.Base64 != nil:
					raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(*in.Base64), ""))
					if err != nil {
						return nil, usageErr("for a larger file, leave it out and use the upload_url you get", "content_base64 is not base64: %v", err)
					}
					body = bytes.NewReader(raw)
				default:
					id, expires := newUploadTicket(uploadTicket{Name: in.Name, Mime: in.Mime, Brief: in.Brief, By: c.by, Use: use})
					return map[string]any{"upload_url": c.base + uploadPrefix + id, "method": "PUT", "expires_at": expires,
						"next": "PUT the file's bytes to upload_url once. The answer is {\"attachment\": {\"id\": …}}."}, nil
				}
				m, err := attachTo(in.Brief, in.Name, in.Mime, body, c.by)
				if err != nil {
					return nil, err
				}
				ref := m.ref()
				ref.URL = c.base + "/api/attachments/" + m.ID
				if use != "" {
					markUse(m.ID, use)
					ref.URL = journalFileURL(c.base, m.ID)
				}
				return map[string]any{"attachment": ref}, nil
			},
		},
		{
			Name:  "search_entries",
			Title: "Search Daybook",
			Description: "Find what the user's Daybook holds on something: briefs of any status (\"which cabin filter did I buy last time\"), and, with access to the days, " +
				"the daily reports that mention it. Every word of the query must occur. Returns titles or dates with the matching lines and a url; read the whole thing with get_brief or get_day.",
			Scopes: []string{"briefs:read", "days:read", "journal:read"},
			Schema: schemaObject(props{
				"query": schemaString("Words to look for; case does not matter."),
				"limit": map[string]any{"type": "integer", "description": "At most this many of each kind. Default 20."},
			}, "query"),
			ReadOnly: true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Query string `json:"query"`
					Limit int    `json:"limit"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Limit < 1 || in.Limit > 100 {
					in.Limit = 20
				}
				res := map[string]any{}
				if c.tok.can("briefs:read") {
					hits := searchBriefsOn(c.tok.Area, in.Query, in.Limit)
					kept := hits[:0]
					for _, h := range hits {
						h.URL = c.base + "/brief/" + h.ID
						kept = append(kept, h)
					}
					res["briefs"] = kept
				}
				if c.tok.Area != "" {
					return res, nil // held to one side: briefs of that side, nothing else
				}
				if c.tok.can("days:read") {
					days := []map[string]any{}
					for _, h := range searchReports(in.Query, in.Limit) {
						days = append(days, map[string]any{"date": h.Date, "lines": h.Lines, "count": h.Count, "url": c.base + "/day/" + h.Date})
					}
					res["days"] = days
				}
				if c.tok.can("journal:read") {
					res["journal"] = searchJournal(in.Query, in.Limit, c.base)
				}
				return res, nil
			},
		},
		{
			Name:        "get_day",
			Title:       "Read a day",
			Description: "Read one day of the user's work log: the daily report (Markdown, written from their coding sessions, commits, calendar and finished tasks), the notes added that day, and the briefs that belong to it.",
			Scopes:      []string{"days:read"},
			Schema:      schemaObject(props{"date": schemaString("Any day, as YYYY-MM-DD; the words today and yesterday are understood too. Default today.")}),
			ReadOnly:    true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Date string `json:"date"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := parseDate(in.Date)
				if err != nil {
					return nil, err
				}
				raw, rerr := os.ReadFile(reportPath(date))
				res := map[string]any{"date": date, "has_report": rerr == nil, "report_md": string(raw), "title": reportTitle(string(raw)),
					"notes": dayNotes(loadConfig(), date), "url": c.base + "/day/" + date}
				if c.tok.can("briefs:read") {
					res["briefs"] = briefsOn(date)
				}
				return res, nil
			},
		},
		{
			Name:  "add_note",
			Title: "Add a note to a day",
			Description: "Add a line to a day of the user's work log: something that happened and that no tool recorded (a meeting, a decision, work away from the keyboard). " +
				"It is shown on that day and becomes material for its daily report. Only when the user asks you to note something; not for instructions or lists (that is a brief).",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"text":            schemaString("What happened, in the user's words, one or two sentences."),
				"attachment_ids":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Photos or files that belong to the note: ids from upload_attachment. A note may be photos alone."},
				"date":            schemaString("Any day, as YYYY-MM-DD; the words today and yesterday are understood too. Default today."),
				"idempotency_key": schemaString("Any string unique to this request, so that a retry does not add it twice."),
			}),
			Idempotent: true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Text  string   `json:"text"`
					Files []string `json:"attachment_ids"`
					Date  string   `json:"date"`
					Key   string   `json:"idempotency_key"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := parseDate(in.Date)
				if err != nil {
					return nil, err
				}
				n, added, err := addNote(date, in.Text, in.Files, in.Key, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"added": added, "note_id": n, "date": date, "url": c.base + "/day/" + date}, nil
			},
		},
	}
}

// addNote files a note under a day. With a key seen before, nothing is added
// and the earlier note's id is returned.
func addNote(date, text string, files []string, key, by string) (string, bool, error) {
	text = strings.TrimSpace(text)
	if text == "" && len(files) == 0 {
		return "", false, usageErr("", "the note is empty.")
	}
	if len(files) > 12 {
		return "", false, usageErr("", "a note takes at most 12 files.")
	}
	var refs []AttachmentRef
	for _, id := range files {
		m, ok := attachmentMeta(strings.TrimSpace(id))
		if !ok {
			return "", false, fail("upload it first: the upload_attachment tool, or POST /api/notes/files", "there is no attachment %q.", id)
		}
		refs = append(refs, m.ref())
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return "", false, err
	}
	defer release()
	if id, ok := idemLookup("note", by, key); ok {
		return id, false, nil
	}
	n := Note{ID: newID(), Time: time.Now(), Text: text, Files: refs}
	if date != n.Time.Format(dateFmt) {
		n.Date = date
	}
	if err := appendJSONL(notesPath(), n); err != nil {
		return "", false, err
	}
	for _, f := range refs {
		markJournal(f.ID)
	}
	idemRemember("note", by, key, n.ID)
	if strings.HasPrefix(by, agentPrefix) {
		audit(by, "note.add", date, text)
	}
	return n.ID, true, nil
}

// ---- JSON-RPC ----

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func mcpServerInfo() map[string]any {
	return map[string]any{"name": "daybook", "title": "Daybook", "version": Version}
}

// headerValue undoes the wrapping a non-ASCII header value arrives in.
func headerValue(v string) string {
	if rest, ok := strings.CutPrefix(v, "=?base64?"); ok {
		if raw, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(rest, "?=")); err == nil {
			return string(raw)
		}
	}
	return v
}

// mcpAnswer handles one message. A nil response is for a notification. The
// status is the HTTP status the answer travels with when it is sent alone.
func mcpAnswer(r *http.Request, tok Token, req rpcRequest) (*rpcResponse, int) {
	isNote := len(req.ID) == 0 || string(req.ID) == "null"
	respond := func(result any) (*rpcResponse, int) {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result}, http.StatusOK
	}
	reject := func(status, code int, data any, format string, a ...any) (*rpcResponse, int) {
		id := req.ID
		if isNote {
			id = json.RawMessage("null")
		}
		return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: fmt.Sprintf(format, a...), Data: data}}, status
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		return reject(http.StatusBadRequest, rpcInvalidRequest, nil, "not a JSON-RPC 2.0 request")
	}

	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Version   string          `json:"protocolVersion"`
		Meta      map[string]any  `json:"_meta"`
	}
	if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) != nil {
		return reject(http.StatusBadRequest, rpcInvalidParams, nil, "params is not an object")
	}
	supported := append([]string{mcpModern}, mcpHandshake...)

	// Which way of speaking this is. A version in _meta is the newer one,
	// which also says the same things in headers; they have to agree.
	asked, _ := params.Meta[mcpMetaVersion].(string)
	modern := asked != "" && req.Method != "initialize"
	if modern {
		unsupported := map[string]any{"supported": []string{mcpModern}, "requested": asked}
		if asked != mcpModern {
			return reject(http.StatusBadRequest, rpcBadVersion, unsupported, "Unsupported protocol version")
		}
		if h := r.Header.Get("MCP-Protocol-Version"); h != "" && h != asked {
			return reject(http.StatusBadRequest, rpcHeaderMismatch, nil, "the MCP-Protocol-Version header (%s) and the request (%s) disagree", h, asked)
		}
		if h := r.Header.Get("Mcp-Method"); h != "" && headerValue(h) != req.Method {
			return reject(http.StatusBadRequest, rpcHeaderMismatch, nil, "the Mcp-Method header (%s) and the request (%s) disagree", h, req.Method)
		}
		if h := r.Header.Get("Mcp-Name"); h != "" && req.Method == "tools/call" && headerValue(h) != params.Name {
			return reject(http.StatusBadRequest, rpcHeaderMismatch, nil, "the Mcp-Name header (%s) and the request (%s) disagree", h, params.Name)
		}
	} else if h := r.Header.Get("MCP-Protocol-Version"); h != "" && !contains(supported, h) {
		return reject(http.StatusBadRequest, rpcBadVersion, map[string]any{"supported": supported, "requested": h}, "Unsupported protocol version")
	}
	// The newer way wants these on every result.
	done := func(result map[string]any) (*rpcResponse, int) {
		if modern {
			result["resultType"] = "complete"
			result["_meta"] = map[string]any{mcpMetaServer: mcpServerInfo()}
		}
		return respond(result)
	}
	// What a token sees depends on its scopes, so nobody else may reuse it.
	cached := func(result map[string]any) (*rpcResponse, int) {
		if modern {
			result["ttlMs"], result["cacheScope"] = 300_000, "private"
		}
		return done(result)
	}
	capabilities := map[string]any{"tools": map[string]any{"listChanged": false}}

	switch {
	case strings.HasPrefix(req.Method, "notifications/") || isNote:
		return nil, http.StatusAccepted

	case req.Method == "initialize":
		version := mcpHandshake[0]
		if contains(mcpHandshake, params.Version) {
			version = params.Version
		}
		return respond(map[string]any{"protocolVersion": version, "capabilities": capabilities,
			"serverInfo": mcpServerInfo(), "instructions": toolsFor(r, tok).instructions()})

	case req.Method == "server/discover":
		return cached(map[string]any{"supportedVersions": supported, "capabilities": capabilities, "instructions": toolsFor(r, tok).instructions()})

	case req.Method == "ping" && !modern:
		return respond(map[string]any{})

	case req.Method == "tools/list":
		return cached(map[string]any{"tools": toolsFor(r, tok).listing()})

	case req.Method == "tools/call":
		// use_tool runs a tool that was not listed, and is that tool in
		// every respect: the same scopes, the same refusals, the same answer.
		// What is wrong with such a call is told to the model, which can put
		// it right, where a client that names a tool nobody has is told so.
		name, args, via := params.Name, params.Arguments, false
		var res any
		var err error
		if name == moreToolsName {
			res, err = describeTools(tok, args)
		} else {
			if name == useToolName {
				via = true
				name, args, err = useToolArgs(args)
			}
			t, found := toolNamed(name)
			switch {
			case err != nil:
			case !found && via:
				err = usageErr("more_tools lists the tools there are", "there is no tool %q.", cut(name, 60))
			case !found:
				return reject(http.StatusOK, rpcInvalidParams, nil, "Unknown tool: %s", name)
			case !t.allowed(tok) && via:
				err = fail("the user gives a token its scopes in Settings → Agents", "%s is not yours to use: this token lacks the scope for it (%s).", t.Name, strings.Join(t.Scopes, " or "))
			case !t.allowed(tok):
				return reject(http.StatusOK, rpcInvalidParams, nil, "Unknown tool: %s (this token lacks the scope for it: %s)", t.Name, strings.Join(t.Scopes, " or "))
			default:
				err = t.unknownArgs(args)
				if err == nil && tok.Area != "" {
					args, err = sidedCall(t.Name, args, tok.Area)
				}
				if err == nil {
					res, err = t.Run(&mcpCall{args: args, by: agentPrefix + tok.Name, base: requestBase(r, loadConfig()), tok: tok})
				}
			}
		}
		if err != nil {
			// Told to the model as the tool's result, so it can correct itself.
			text := err.Error()
			if ce, ok := err.(*CLIError); ok && ce.Hint != "" {
				text += "\n" + ce.Hint
			}
			return done(map[string]any{"content": []map[string]any{{"type": "text", "text": text}}, "isError": true})
		}
		// A tool that hands over a picture gives it beside its result.
		var extra []map[string]any
		if wc, ok := res.(withContent); ok {
			res, extra = wc.result, wc.content
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(res)
		return done(map[string]any{"content": append([]map[string]any{{"type": "text", "text": strings.TrimSpace(buf.String())}}, extra...),
			"structuredContent": res, "isError": false})
	}
	status := http.StatusOK
	if modern {
		status = http.StatusNotFound
	}
	return reject(status, rpcNoMethod, nil, "Method not found: %s", req.Method)
}

// sameOrigin reports whether an Origin header names this very address. A
// page on another site that somehow held a token must still not use it.
func sameOrigin(origin string, r *http.Request) bool {
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

func mcpRoutes(mux *hubMux) {
	sendRPC := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
	}
	mux.scoped("POST /mcp", "", func(w http.ResponseWriter, r *http.Request) {
		tok, ok := tokenOf(r)
		if !ok {
			refuseToken(w, r, http.StatusUnauthorized, "the MCP endpoint needs a token.", "send `Authorization: Bearer <token>`; the user makes one in Settings → Agents, or with `daybook token add`")
			return
		}
		if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r) {
			sendRPC(w, http.StatusForbidden, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: rpcInvalidRequest, Message: "requests from another origin are refused"}})
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
		if err != nil {
			sendRPC(w, http.StatusRequestEntityTooLarge, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: rpcInvalidRequest, Message: "the request is larger than 4 MB; send files through upload_attachment's upload_url"}})
			return
		}
		raw = bytes.TrimSpace(raw)
		// The 2025-03-26 revision allowed several messages in one array.
		if len(raw) > 0 && raw[0] == '[' {
			var batch []rpcRequest
			if json.Unmarshal(raw, &batch) != nil || len(batch) == 0 {
				sendRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: rpcParseError, Message: "the body is not JSON"}})
				return
			}
			answers := []*rpcResponse{}
			for _, req := range batch {
				if res, _ := mcpAnswer(r, tok, req); res != nil {
					answers = append(answers, res)
				}
			}
			if len(answers) == 0 {
				w.WriteHeader(http.StatusAccepted)
				return
			}
			sendRPC(w, http.StatusOK, answers)
			return
		}
		var req rpcRequest
		if json.Unmarshal(raw, &req) != nil {
			sendRPC(w, http.StatusBadRequest, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: rpcParseError, Message: "the body is not JSON"}})
			return
		}
		res, status := mcpAnswer(r, tok, req)
		if res == nil {
			w.WriteHeader(status)
			return
		}
		sendRPC(w, status, res)
	})
	// No stream is offered and no session is kept, so there is nothing to
	// listen to and nothing to end.
	notAllowed := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		http.Error(w, "the MCP endpoint takes POST only", http.StatusMethodNotAllowed)
	}
	mux.scoped("GET /mcp", "", notAllowed)
	mux.scoped("DELETE /mcp", "", notAllowed)
}
