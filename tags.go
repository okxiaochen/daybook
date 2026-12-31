package main

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Topics. A journal entry and a brief can each carry a few tags; a tag is a
// way to bring together what was written about one thing, across both. The
// tags live with what they mark (an entry's in its meta.json, a brief's in
// brief.json): there is no list of topics to keep, and a topic that nothing
// carries any more is gone.
//
// Who asks decides what is counted. The journal is read only by a caller
// with the journal scope that is not held to one side; briefs by one with
// briefs:read, and of its side only.

// TagCount is a topic and how much carries it.
type TagCount struct {
	Tag     string `json:"tag"`
	Count   int    `json:"count"`
	Journal int    `json:"journal"`
	Briefs  int    `json:"briefs"`
}

// tagReader is what a caller may read of the topics.
type tagReader struct {
	journal, briefs bool
	area            string
}

var everything = tagReader{journal: true, briefs: true}

func tagReaderOf(r *http.Request) tagReader {
	side := sideOf(r)
	return tagReader{journal: side == "" && may(r, "journal:read"), briefs: may(r, "briefs:read"), area: side}
}

func (t Token) tagReader() tagReader {
	return tagReader{journal: t.Area == "" && t.can("journal:read"), briefs: t.can("briefs:read"), area: t.Area}
}

// oneTag is a tag as it is stored, from however it was typed.
func oneTag(s string) (string, error) {
	tags, err := cleanTags([]string{s})
	if err != nil {
		return "", err
	}
	if len(tags) == 0 {
		return "", usageErr("", "which tag?")
	}
	return tags[0], nil
}

// journalTags are the topics of a day's entry; a day without an entry has none.
func journalTags(date string) []string {
	if !fileExists(journalPath(date)) {
		return nil
	}
	var meta journalMeta
	readJSONFile(journalMetaPath(date), &meta)
	return meta.Tags
}

// tagCounts lists the topics in use, the most used first.
func tagCounts(who tagReader) []TagCount {
	at := map[string]*TagCount{}
	get := func(t string) *TagCount {
		if at[t] == nil {
			at[t] = &TagCount{Tag: t}
		}
		return at[t]
	}
	if who.journal {
		for _, date := range journalDates() {
			for _, t := range journalTags(date) {
				get(t).Journal++
			}
		}
	}
	if who.briefs {
		for _, b := range listBriefs("all") {
			if who.area != "" && b.Area != who.area {
				continue
			}
			for _, t := range b.Tags {
				get(t).Briefs++
			}
		}
	}
	out := []TagCount{}
	for _, c := range at {
		c.Count = c.Journal + c.Briefs
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Tag < out[j].Tag
	})
	return out
}

// Tagged is what carries one topic.
type Tagged struct {
	Tag     string           `json:"tag"`
	Journal []JournalSummary `json:"journal"`
	Briefs  []BriefSummary   `json:"briefs"`
}

func tagged(tag string, who tagReader, base string) Tagged {
	out := Tagged{Tag: tag, Journal: []JournalSummary{}, Briefs: []BriefSummary{}}
	if who.journal {
		for _, d := range listJournal("", "", 0, base) {
			if contains(d.Tags, tag) {
				out.Journal = append(out.Journal, d)
			}
		}
	}
	if who.briefs {
		for _, b := range listBriefs("all") {
			if (who.area != "" && b.Area != who.area) || !contains(b.Tags, tag) {
				continue
			}
			out.Briefs = append(out.Briefs, b.linked(base).summary())
		}
	}
	return out
}

// setJournalTags changes an entry's topics and nothing else of it.
func setJournalTags(date string, tags []string, by string) (JournalDay, error) {
	tags, err := cleanTags(tags)
	if err != nil {
		return JournalDay{}, err
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return JournalDay{}, err
	}
	defer release()
	if !fileExists(journalPath(date)) {
		return JournalDay{}, &CLIError{Msg: "there is no entry for " + date + ": topics are an entry's.", Hint: "write the entry first, or give the tags with it",
			Code: exitFailure, HTTP: http.StatusNotFound}
	}
	var meta journalMeta
	readJSONFile(journalMetaPath(date), &meta)
	meta.Tags = tags
	if err := writeJSON(journalMetaPath(date), meta); err != nil {
		return JournalDay{}, err
	}
	if isAgent(by) {
		audit(by, "journal.tags", date, "#"+strings.Join(tags, " #"))
	}
	return readJournalDay(date, ""), nil
}

func tagRoutes(mux *hubMux) {
	base := func(r *http.Request) string { return requestBase(r, loadConfig()) }
	// Any token gets in; what it is shown is what its scopes read.
	mux.scoped("GET /api/tags", "", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"tags": tagCounts(tagReaderOf(r))})
	})
	mux.scoped("GET /api/tags/{tag}", "", func(w http.ResponseWriter, r *http.Request) {
		tag, err := oneTag(r.PathValue("tag"))
		if err != nil {
			sendErr(w, err)
			return
		}
		who := tagReaderOf(r)
		res := tagged(tag, who, base(r))
		sendJSON(w, 200, map[string]any{"tag": res.Tag, "journal": res.Journal, "briefs": res.Briefs, "tags": tagCounts(who)})
	})
	mux.scoped("PUT /api/journal/{date}/tags", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		date, err := journalDate(r.PathValue("date"))
		var body struct {
			Tags []string `json:"tags"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err == nil {
			_, err = setJournalTags(date, body.Tags, actorOf(r))
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "day": readJournalDay(date, base(r))})
	})
}

func tagTools() []mcpTool {
	return []mcpTool{
		{
			Name:  "list_tags",
			Title: "List the user's topics",
			Description: "The topics (tags) the user's journal entries and briefs carry, the most used first, with how many of each. " +
				"Read it before tagging something, and reuse a topic that is there rather than making a near-duplicate (travel, not trip). You see the journal's topics only with the journal scope.",
			Scopes:   []string{"briefs:read", "journal:read"},
			ReadOnly: true,
			Schema:   schemaObject(props{}),
			Run: func(c *mcpCall) (any, error) {
				return map[string]any{"tags": tagCounts(c.tok.tagReader())}, nil
			},
		},
		{
			Name:        "get_tag",
			Title:       "What carries a topic",
			Description: "The journal entries (date, title, the start of the text) and the briefs that carry one topic. To read one in full: get_journal_day, get_brief.",
			Scopes:      []string{"briefs:read", "journal:read"},
			ReadOnly:    true,
			Schema:      schemaObject(props{"tag": schemaString("The topic, with or without the #.")}, "tag"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Tag string `json:"tag"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				tag, err := oneTag(in.Tag)
				if err != nil {
					return nil, err
				}
				return tagged(tag, c.tok.tagReader(), c.base), nil
			},
		},
		{
			Name:  "set_journal_tags",
			Title: "Set a journal entry's topics",
			Description: "Give the entry of one day its topics, replacing the ones it has; an empty list takes them all off. The entry's text is not touched. " +
				"When you are writing the entry anyway, give the tags to write_journal instead.",
			Scopes: []string{"journal:write"},
			Schema: schemaObject(props{
				"date": schemaString("The day, YYYY-MM-DD; today and yesterday are understood too. Default today."),
				"tags": schemaList(schemaString("A topic, without the #."), "All of the entry's topics."),
			}, "tags"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Date string   `json:"date"`
					Tags []string `json:"tags"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := journalDate(in.Date)
				if err != nil {
					return nil, err
				}
				d, err := setJournalTags(date, in.Tags, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"saved": true, "date": date, "tags": d.Entry.Tags}, nil
			},
		},
	}
}

// ---- commands ----

func tagLines(list []TagCount) string {
	if len(list) == 0 {
		return "No topics yet. A journal entry or a brief gets them with --tag."
	}
	var b strings.Builder
	for _, t := range list {
		var parts []string
		if t.Journal > 0 {
			parts = append(parts, plural(t.Journal, "entry", "entries"))
		}
		if t.Briefs > 0 {
			parts = append(parts, plural(t.Briefs, "brief", "briefs"))
		}
		fmt.Fprintf(&b, "#%-24s %s\n", t.Tag, strings.Join(parts, ", "))
	}
	return strings.TrimRight(b.String(), "\n")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func tagCommands() []*Cmd {
	const anywhere = " On a collector it is asked of the hub."
	return []*Cmd{
		{
			Path:       []string{"tag", "list"},
			Summary:    "List the topics that journal entries and briefs carry, the most used first.",
			Discussion: "A topic is a tag: `daybook journal write --tag travel`, `daybook journal tag travel`, `daybook brief add --tag travel`, `daybook brief tag <id> travel`. Nothing else has to be set up." + anywhere,
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				if !cfg.joined() {
					list := tagCounts(everything)
					return map[string]any{"tags": list}, tagLines(list), nil
				}
				var out struct {
					Tags []TagCount `json:"tags"`
				}
				if err := hubCall(cfg, "GET", "/api/tags", nil, &out, time.Minute); err != nil {
					return nil, "", err
				}
				if out.Tags == nil {
					out.Tags = []TagCount{}
				}
				return map[string]any{"tags": out.Tags}, tagLines(out.Tags), nil
			},
		},
		{
			Path:       []string{"tag", "show"},
			Summary:    "List the journal entries and the briefs that carry one topic.",
			Discussion: "Read one of them with `daybook journal show <date>` or `daybook brief show <id>`." + anywhere,
			Args:       []Arg{{Name: "tag", Summary: "The topic, with or without the #."}},
			Examples:   []string{"daybook tag show travel"},
			Run: func(c *Ctx) (any, string, error) {
				tag, err := oneTag(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				var res Tagged
				if cfg.joined() {
					if err := hubCall(cfg, "GET", "/api/tags/"+url.PathEscape(tag), nil, &res, time.Minute); err != nil {
						return nil, "", err
					}
				} else {
					res = tagged(tag, everything, baseURL(cfg))
				}
				if len(res.Journal)+len(res.Briefs) == 0 {
					return res, "Nothing carries #" + tag + ". `daybook tag list` shows the topics there are.", nil
				}
				var b strings.Builder
				if len(res.Journal) > 0 {
					b.WriteString("Journal:\n")
				}
				for _, d := range res.Journal {
					title := d.Title
					if title == "" {
						title = cut(d.Excerpt, 60)
					}
					fmt.Fprintf(&b, "  %s  %s\n", d.Date, title)
				}
				if len(res.Briefs) > 0 {
					b.WriteString("Briefs:\n")
				}
				for _, x := range res.Briefs {
					fmt.Fprintf(&b, "  %s  %s\n", x.ID, x.Title)
				}
				return res, strings.TrimRight(b.String(), "\n"), nil
			},
		},
	}
}
