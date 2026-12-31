package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A summary covers a month, a quarter or a year. It is written from the
// daily reports on request, never on a schedule: one model call each.
// A year is written from its quarters' summaries where they exist, so its
// input stays small however many days it spans.

// Period is a named span of days: 2026, 2026-Q4 or 2026-12.
type Period struct {
	Name string `json:"name"`
	Kind string `json:"kind"` // year, quarter, month
	From string `json:"from"` // first day
	To   string `json:"to"`   // last day
}

var (
	yearRe    = regexp.MustCompile(`^(\d{4})$`)
	quarterRe = regexp.MustCompile(`^(\d{4})-?[Qq]([1-4])$`)
	monthRe   = regexp.MustCompile(`^(\d{4})-(0[1-9]|1[0-2])$`)
)

func periodBetween(name, kind string, first time.Time, months int) Period {
	return Period{Name: name, Kind: kind, From: first.Format(dateFmt), To: first.AddDate(0, months, -1).Format(dateFmt)}
}

func quarterOf(t time.Time) Period {
	q := (int(t.Month())-1)/3 + 1
	first := time.Date(t.Year(), time.Month((q-1)*3+1), 1, 0, 0, 0, 0, time.Local)
	return periodBetween(fmt.Sprintf("%d-Q%d", t.Year(), q), "quarter", first, 3)
}

// parsePeriod accepts 2026, 2026-Q4, 2026-12, and the relative names
// this-quarter, last-quarter, this-year, last-year, this-month, last-month.
func parsePeriod(s string) (Period, error) {
	now := time.Now()
	day := func(y int, m time.Month) time.Time { return time.Date(y, m, 1, 0, 0, 0, 0, time.Local) }
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "this-quarter":
		return quarterOf(now), nil
	case "last-quarter":
		return quarterOf(day(now.Year(), time.Month((int(now.Month())-1)/3*3+1)).AddDate(0, -1, 0)), nil
	case "this-year":
		return periodBetween(strconv.Itoa(now.Year()), "year", day(now.Year(), 1), 12), nil
	case "last-year":
		return periodBetween(strconv.Itoa(now.Year()-1), "year", day(now.Year()-1, 1), 12), nil
	case "this-month":
		return periodBetween(now.Format("2006-01"), "month", day(now.Year(), now.Month()), 1), nil
	case "last-month":
		prev := day(now.Year(), now.Month()).AddDate(0, -1, 0)
		return periodBetween(prev.Format("2006-01"), "month", prev, 1), nil
	}
	if m := yearRe.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		return periodBetween(m[1], "year", day(y, 1), 12), nil
	}
	if m := quarterRe.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		q, _ := strconv.Atoi(m[2])
		return periodBetween(fmt.Sprintf("%d-Q%d", y, q), "quarter", day(y, time.Month((q-1)*3+1)), 3), nil
	}
	if m := monthRe.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		return periodBetween(s, "month", day(y, time.Month(mo)), 1), nil
	}
	return Period{}, usageErr("examples: 2026, 2026-Q4, 2026-12, this-quarter, last-year", "%q is not a period.", s)
}

func summaryPath(name string) string {
	return filepath.Join(homeDir(), "summaries", safeName(name)+".md")
}

// reportDays lists the days in a period that have a report, oldest first.
func (p Period) reportDays() []string {
	var out []string
	for _, d := range listDays() {
		if d >= p.From && d <= p.To && fileExists(reportPath(d)) {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// PeriodInfo is a period as the list shows it.
type PeriodInfo struct {
	Period
	Reports int  `json:"reports"` // daily reports available to write it from
	Exists  bool `json:"exists"`
}

// listPeriods returns every year, quarter and month that has daily reports
// or a summary already, newest first: a year, then each of its quarters
// followed by that quarter's months, which is how the page indents them.
func listPeriods() []PeriodInfo {
	names := map[string]bool{}
	for _, d := range listDays() {
		if !fileExists(reportPath(d)) {
			continue
		}
		t, _ := time.ParseInLocation(dateFmt, d, time.Local)
		names[d[:4]] = true
		names[quarterOf(t).Name] = true
		names[d[:7]] = true
	}
	files, _ := filepath.Glob(filepath.Join(homeDir(), "summaries", "*.md"))
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".md")
		names[name] = true
		// A month always has its quarter above it, or it would seem to
		// belong to the one before.
		if p, err := parsePeriod(name); err == nil && p.Kind == "month" {
			t, _ := time.ParseInLocation(dateFmt, p.From, time.Local)
			names[quarterOf(t).Name] = true
		}
	}
	out := []PeriodInfo{}
	for n := range names {
		p, err := parsePeriod(n)
		if err != nil {
			continue
		}
		out = append(out, PeriodInfo{Period: p, Reports: len(p.reportDays()), Exists: fileExists(summaryPath(p.Name))})
	}
	// Newest end first puts a year before its quarters and a quarter before
	// its months, except where they end on the same day: the longer one leads.
	sort.Slice(out, func(i, j int) bool {
		if out[i].To != out[j].To {
			return out[i].To > out[j].To
		}
		return out[i].From < out[j].From
	})
	return out
}

// statRows is how many projects the figures name; the rest are one line.
const statRows = 8

// periodStats counts activity per project inside a period, from the records,
// most time first: days alone would hide a project done in one long week.
// Prompts are often missing for older days, because Claude Code deletes its
// sessions after a while; that is said, never shown as zero.
func periodStats(cfg Config, p Period) string {
	type row struct {
		name             string
		days             int
		prompts, commits int
		minutes          int
	}
	minutes := map[string]int{}
	for _, d := range effortHistory(cfg, p.From, p.To) {
		for name, m := range d.Projects {
			minutes[name] += m
		}
	}
	var rows []row
	active := map[string]bool{}
	firstPrompt := ""
	for name, days := range projectStats(cfg) {
		r := row{name: name, minutes: minutes[name]}
		for date, d := range days {
			if date >= p.From && date <= p.To {
				r.days++
				r.prompts += d.Prompts
				r.commits += d.Commits
				active[date] = true
				if d.Prompts > 0 && (firstPrompt == "" || date < firstPrompt) {
					firstPrompt = date
				}
			}
		}
		if r.days > 0 {
			rows = append(rows, r)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.minutes != b.minutes {
			return a.minutes > b.minutes
		}
		if a.days != b.days {
			return a.days > b.days
		}
		if a.prompts+a.commits != b.prompts+b.commits {
			return a.prompts+a.commits > b.prompts+b.commits
		}
		return a.name < b.name
	})
	var b strings.Builder
	fmt.Fprintf(&b, "Days with activity: %d\n", len(active))
	line := func(name string, minutes, prompts, commits int) {
		b.WriteString("- " + name)
		if minutes >= 30 {
			fmt.Fprintf(&b, ", about %d h", (minutes+30)/60)
		} else if minutes > 0 {
			b.WriteString(", under half an hour")
		}
		if commits > 0 {
			fmt.Fprintf(&b, ", %d commits", commits)
		}
		if prompts > 0 {
			fmt.Fprintf(&b, ", %d prompts to the AI assistant", prompts)
		}
		b.WriteString("\n")
	}
	shown := rows
	if len(rows) > statRows+1 { // one leftover project is named, not counted
		shown = rows[:statRows]
	}
	for _, r := range shown {
		line(fmt.Sprintf("%s: %d days", r.name, r.days), r.minutes, r.prompts, r.commits)
	}
	if rest := rows[len(shown):]; len(rest) > 0 {
		minutes, prompts, commits := 0, 0, 0
		for _, r := range rest {
			minutes, prompts, commits = minutes+r.minutes, prompts+r.prompts, commits+r.commits
		}
		line(fmt.Sprintf("%d other projects", len(rest)), minutes, prompts, commits)
	}
	earlier := false
	for d := range active {
		earlier = earlier || firstPrompt == "" || d < firstPrompt
	}
	if earlier && firstPrompt != "" {
		fmt.Fprintf(&b, "Prompts are on record only from %s; earlier ones were not kept.\n", firstPrompt)
	} else if earlier {
		b.WriteString("No prompts are on record for this period.\n")
	}
	return b.String()
}

// ownHeadings is how many projects a review treats at length.
var ownHeadings = map[string]int{"year": 6, "quarter": 5, "month": 4}

// withoutOpenItems drops a report's open-items section: what was open on one
// day is noise months later, and the later reports say what became of it.
func withoutOpenItems(report string) string {
	report = tidyMarker(report)
	if i := strings.Index(report, openMarker); i >= 0 {
		rest := report[i+len(openMarker):]
		// Cut from the marker to the next section after the one it labels.
		if j := strings.Index(rest, "\n## "); j >= 0 {
			if k := strings.Index(rest[j+1:], "\n## "); k >= 0 {
				return report[:i] + rest[j+1+k:]
			}
		}
		return report[:i]
	}
	return report
}

// summaryMaterial gathers what a period's summary is written from, shrinking
// it until it fits: whole reports, then only each day's summary paragraph.
func summaryMaterial(cfg Config, p Period) (string, int) {
	days := p.reportDays()
	limit := cfg.MaxInputChars
	if limit <= 0 {
		limit = 60000
	}
	render := func(full bool) string {
		var b strings.Builder
		if p.Kind == "year" {
			// A quarter that already has a summary stands in for its days.
			covered := map[string]bool{}
			for q := 1; q <= 4; q++ {
				qp, _ := parsePeriod(fmt.Sprintf("%s-Q%d", p.Name, q))
				raw, err := os.ReadFile(summaryPath(qp.Name))
				if err != nil {
					continue
				}
				fmt.Fprintf(&b, "\n===== Summary of %s =====\n%s\n", qp.Name, strings.TrimSpace(string(raw)))
				for _, d := range qp.reportDays() {
					covered[d] = true
				}
			}
			var rest []string
			for _, d := range days {
				if !covered[d] {
					rest = append(rest, d)
				}
			}
			days = rest
		}
		for _, d := range days {
			raw, err := os.ReadFile(reportPath(d))
			if err != nil {
				continue
			}
			text := strings.TrimSpace(withoutOpenItems(string(raw)))
			if !full {
				text = summaryOf(string(raw))
			}
			fmt.Fprintf(&b, "\n===== %s =====\n%s\n", d, text)
		}
		return b.String()
	}
	all := p.reportDays()
	text := render(true)
	if len([]rune(text)) > limit {
		days = all
		text = render(false)
	}
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit])
	}
	return text, len(all)
}

// buildSummary writes a period's summary. An existing one is kept unless force.
func buildSummary(cfg Config, p Period, force bool) (map[string]any, error) {
	path := summaryPath(p.Name)
	res := map[string]any{"ok": true, "period": p.Name, "path": path}
	if fileExists(path) && !force {
		return nil, fail("use --force to write it again; that discards any edits", "there is already a summary for %s.", p.Name)
	}
	material, n := summaryMaterial(cfg, p)
	if n == 0 {
		return nil, fail("daybook build --from "+p.From+" --to "+p.To,
			"there are no daily reports between %s and %s to summarise.", p.From, p.To)
	}
	label := map[string]string{"year": "the year", "quarter": "the quarter", "month": "the month"}[p.Kind]
	prompt := internalMarker + ` Write a review of ` + label + ` ` + p.Name + ` (` + p.From + ` to ` + p.To + `) from the daily work reports below.

Rules:
- Output only the review in Markdown. No preamble, no closing remarks, no top-level title.
- ` + languageRule(cfg) + ` Section headings too.
- Level-2 sections, in this order, leaving out any that would be empty:
  1. an overview of the period in three to five sentences: where the effort went and what changed between its start and its end;
  2. achievements, grouped by project under level-3 headings, most significant project first. State milestones and outcomes with the month they happened; merge day-level detail into them. This is not a changelog: two to four bullets per project, each something that still matters at the end of the period. At most ` + fmt.Sprint(ownHeadings[p.Kind]) + ` projects get a heading of their own, chosen by what came out of them, not by how many days they took. Put the others under one last heading, one line each, and leave out those that came to nothing worth remembering.
  3. the numbers: restate the activity figures given below as one table in the order given, with the total of active days above it. The hours are estimates from when prompts and commits happened; say so in the column heading. Use only those figures. Put a dash where a figure is not given, never a zero, and add the note on what is on record in one plain sentence if there is one.
  4. what carries over into the next period, judged from the latest reports only: at most five unfinished pieces of project work or decisions that someone planning the next period needs. Leave out trouble with a computer or a tool, one-off questions and small chores, and anything a later report or a release shows as done. Leave the section out when nothing qualifies.
- Word the section headings the same every time. In Chinese they are exactly 概述, 主要成果, 数据, 留到之后的事, with 其他项目 for the last group of achievements; in English, Overview, Achievements, Numbers, Carried over, and Other projects; in another language, the plain translation of those.
- Write it as the user's own review. Never say "you", "the user", "the AI" or "the reports".
- Never invent work, numbers, dates or outcomes. Where the reports are thin, the review is short.

Activity figures for the period:
` + periodStats(cfg, p) + `
Daily reports (` + fmt.Sprint(n) + ` days):
` + material
	text, err := review(cfg, prompt)
	if err != nil {
		return nil, err
	}
	body := fmt.Sprintf("# %s\n\n%s\n", p.Name, strings.TrimSpace(text))
	action := "written"
	if fileExists(path) {
		action = "rewritten"
	}
	if err := saveTracked(path, body, byAI, action, ""); err != nil {
		return nil, err
	}
	res["summary"], res["reports"] = body, n
	return res, nil
}
