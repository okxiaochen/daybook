package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// What the menu bar shows: things worth a glance during the day, none of
// which needs a model. The report itself stays on the page.

// ProjectActivity is how much happened in one project today.
type ProjectActivity struct {
	Project  string    `json:"project"`
	Host     string    `json:"host,omitempty"` // empty for this machine
	First    time.Time `json:"first"`
	Last     time.Time `json:"last"`
	Sessions int       `json:"sessions"`
	Prompts  int       `json:"prompts"`
	Commits  int       `json:"commits"`
}

// liveRecords is a day's records with this machine's sessions and commits
// read now, and what was last collected of the rest: the remotes, and the
// calendar, which is slow to ask.
func liveRecords(cfg Config, date string) []Bundle {
	from, to, _ := dayWindow(date)
	local := Bundle{Host: cfg.Host}
	local.Sessions, _ = collectClaude(cfg, from, to)
	codex, runs, _ := collectCodex(cfg, from, to)
	local.Sessions, local.Runs = append(local.Sessions, codex...), runs
	local.Sessions = append(local.Sessions, liveCursor(cfg, from, to)...)
	var dirs []string
	for _, s := range local.Sessions {
		dirs = append(dirs, sessionDir(s))
	}
	local.Commits, _, _ = collectGit(cfg, dirs, from, to)

	bundles := []Bundle{local}
	for _, r := range readRecords(date, cfg.Host) {
		if r.Host != cfg.Host {
			bundles = append(bundles, r)
		} else {
			bundles[0].Events = r.Events
		}
	}
	return bundles
}

func todayActivity(cfg Config) []ProjectActivity {
	bundles := liveRecords(cfg, time.Now().Format(dateFmt))
	byKey := map[string]*ProjectActivity{}
	var order []string
	touch := func(project, host string, t time.Time) *ProjectActivity {
		if host == cfg.Host {
			host = ""
		}
		key := host + "\x00" + project
		a, ok := byKey[key]
		if !ok {
			a = &ProjectActivity{Project: project, Host: host, First: t, Last: t}
			byKey[key] = a
			order = append(order, key)
		}
		if t.Before(a.First) {
			a.First = t
		}
		if t.After(a.Last) {
			a.Last = t
		}
		return a
	}
	for _, b := range bundles {
		for _, s := range b.Sessions {
			for i, p := range s.Prompts {
				a := touch(s.Project, b.Host, p.Time)
				a.Prompts++
				if i == 0 {
					a.Sessions++
				}
			}
		}
		for _, c := range b.Commits {
			touch(c.Project, b.Host, c.Time).Commits++
		}
	}
	out := []ProjectActivity{}
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Prompts+out[i].Commits > out[j].Prompts+out[j].Commits
	})
	return out
}

// openMarker is the line the model is asked to put above the open-items
// section, so the section can be found whatever language its heading is in.
const openMarker = "<!-- open-items -->"

// A model now and then dresses the marker up as a heading or in bold, and it
// then shows on the page as text. tidyMarker puts it back on a line of its own.
var dressedMarker = regexp.MustCompile("(?m)^[ \\t]*(?:#{1,6}[ \\t]*)?[*_`]*<!--[ \\t]*open-items[ \\t]*-->[*_`]*[ \\t]*$")

func tidyMarker(report string) string { return dressedMarker.ReplaceAllString(report, openMarker) }

// Reports written before the marker existed are recognised by their heading.
var openHeadingRe = regexp.MustCompile(`(?i)遗留|未完成|待跟进|待办|未尽|open items|follow[- ]?ups?|unfinished|pending`)

// sections cuts a report into its level-2 sections.
func sections(report string) (headings []string, bodies [][]string) {
	for _, line := range strings.Split(tidyMarker(report), "\n") {
		if strings.HasPrefix(line, "## ") {
			headings = append(headings, strings.TrimSpace(line[3:]))
			bodies = append(bodies, nil)
		} else if len(bodies) > 0 {
			bodies[len(bodies)-1] = append(bodies[len(bodies)-1], line)
		}
	}
	return
}

// openItems returns the bullets of a report's open-items section.
func openItems(report string) []string {
	report = tidyMarker(report)
	target := -1
	if i := strings.Index(report, openMarker); i >= 0 {
		report = report[i+len(openMarker):]
		target = 0
	}
	headings, bodies := sections(report)
	if target < 0 {
		for i := len(headings) - 1; i >= 0; i-- {
			if openHeadingRe.MatchString(headings[i]) {
				target = i
				break
			}
		}
	}
	if target < 0 || target >= len(bodies) {
		return nil
	}
	var items []string
	for _, line := range bodies[target] {
		if !strings.HasPrefix(line, "- ") && !strings.HasPrefix(line, "* ") {
			continue // nested bullets and prose belong to the item above
		}
		text := strings.TrimSpace(line[2:])
		text = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(text, "[ ]"), "[x]"))
		if text != "" {
			items = append(items, text)
		}
	}
	return items
}

// summaryOf returns the prose of a report's first section.
func summaryOf(report string) string {
	_, bodies := sections(report)
	if len(bodies) == 0 {
		return ""
	}
	var lines []string
	for _, l := range bodies[0] {
		if l = strings.TrimSpace(l); l != "" && l != openMarker {
			lines = append(lines, l)
		}
	}
	return strings.Join(lines, "\n")
}

// lastReportBefore finds the most recent report older than date: yesterday's
// on a Tuesday, Friday's on a Monday.
func lastReportBefore(date string) (string, string, bool) {
	for _, d := range listDays() {
		if d >= date {
			continue
		}
		if raw, err := os.ReadFile(reportPath(d)); err == nil {
			return d, string(raw), true
		}
	}
	return "", "", false
}

func carriedPath(date string) string { return filepath.Join(dayDir(date), "carried.json") }

func itemID(text string) string { return hashOf([]byte(text))[:10] }

// CarryItem is one open item of the previous report still waiting for a decision.
type CarryItem struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// carryover is what the previous report left open and has not been
// dismissed since.
func carryover(today string) map[string]any {
	res := map[string]any{"date": "", "items": []CarryItem{}, "summary": ""}
	date, report, ok := lastReportBefore(today)
	if !ok {
		return res
	}
	var handled []string
	if raw, err := os.ReadFile(carriedPath(date)); err == nil {
		_ = json.Unmarshal(raw, &handled)
	}
	items := []CarryItem{}
	for _, text := range openItems(report) {
		if id := itemID(text); !contains(handled, id) {
			items = append(items, CarryItem{ID: id, Text: text})
		}
	}
	res["date"], res["items"], res["summary"] = date, items, summaryOf(report)
	return res
}

// resolveCarry dismisses an open item: it stops being shown.
func resolveCarry(cfg Config, date, id, action string) (map[string]any, error) {
	raw, err := os.ReadFile(reportPath(date))
	if err != nil {
		return nil, fail("", "there is no report for %s.", date)
	}
	text := ""
	for _, t := range openItems(string(raw)) {
		if itemID(t) == id {
			text = t
		}
	}
	if text == "" {
		return nil, fail("", "that item is no longer in the report for %s.", date)
	}
	if action != "dismiss" {
		return nil, usageErr("", "action is dismiss, not %q.", action)
	}
	res := map[string]any{"ok": true, "action": action}
	var handled []string
	if raw, err := os.ReadFile(carriedPath(date)); err == nil {
		_ = json.Unmarshal(raw, &handled)
	}
	if !contains(handled, id) {
		handled = append(handled, id)
	}
	return res, writeJSON(carriedPath(date), handled)
}

// DayNote is a note as the page shows it.
type DayNote struct {
	ID      string          `json:"id"`
	Time    time.Time       `json:"t"`
	Text    string          `json:"text"`
	Host    string          `json:"host,omitempty"`
	Files   []AttachmentRef `json:"files,omitempty"`
	Pending bool            `json:"pending"` // added, but not yet in the report
	Local   bool            `json:"local"`   // written on this machine, so it can be removed here
}

// dayNotes lists a day's notes: those written here, read straight from the
// notes file so a new one shows at once, and those pulled from remotes.
func dayNotes(cfg Config, date string) []DayNote {
	inReport := map[string]bool{}
	if fileExists(reportPath(date)) {
		if meta, ok := readBuildMeta(date); ok {
			for _, id := range meta.Items {
				inReport[id] = true
			}
		}
	}
	out := []DayNote{}
	for _, n := range readJSONL[Note](notesPath()) {
		if noteDate(n) == date {
			out = append(out, DayNote{ID: n.ID, Time: n.Time, Text: n.Text, Files: n.Files, Pending: !inReport["n:"+n.ID], Local: true})
		}
	}
	for _, r := range readRecords(date, cfg.Host) {
		if r.Host == cfg.Host {
			continue
		}
		for _, n := range r.Notes {
			out = append(out, DayNote{ID: n.ID, Time: n.Time, Text: n.Text, Host: r.Host, Pending: !inReport["n:"+n.ID]})
		}
	}
	return out
}

// removeNote deletes a note written on this machine. A report that already
// used it is not changed.
func removeNote(cfg Config, date, id string) error {
	notes := readJSONL[Note](notesPath())
	var kept []byte
	found := false
	for _, n := range notes {
		if n.ID == id {
			found = true
			continue
		}
		line, _ := json.Marshal(n)
		kept = append(append(kept, line...), '\n')
	}
	if !found {
		return fail("", "that note does not exist any more.")
	}
	if err := writeFile(notesPath(), kept); err != nil {
		return err
	}
	// Also drop it from the day's record, or the next build would still see it.
	path := recordPath(date, cfg.Host)
	var rec Bundle
	if raw, err := os.ReadFile(path); err == nil && json.Unmarshal(raw, &rec) == nil {
		var left []Note
		for _, n := range rec.Notes {
			if n.ID != id {
				left = append(left, n)
			}
		}
		rec.Notes = left
		return writeJSON(path, rec)
	}
	return nil
}
