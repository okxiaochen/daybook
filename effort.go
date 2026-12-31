package main

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// How much of a day went where. Coding work is estimated from when things
// happened: prompts and commits less than half an hour apart count as one
// stretch of work, and a longer gap counts as ten minutes. Meetings take their
// length from the calendar. A note counts only when it says how long it took
// ("design review 1h", "调研 40 分钟"); others are listed as untimed rather than
// guessed at.

const (
	effortGap     = 30 * time.Minute
	effortLoneMin = 10
)

type ProjectEffort struct {
	Project string `json:"project"`
	Kind    string `json:"kind"` // work, meetings, notes
	Minutes int    `json:"minutes"`
	Prompts int    `json:"prompts,omitempty"`
	Commits int    `json:"commits,omitempty"`
	Items   int    `json:"items,omitempty"` // meetings, or timed notes
	Host    string `json:"host,omitempty"`
}

type DayEffort struct {
	Projects []ProjectEffort `json:"projects"`
	Minutes  int             `json:"minutes"`
	Untimed  int             `json:"untimed"` // notes that do not say how long
}

// activeMinutes estimates working time from the moments something happened.
func activeMinutes(times []time.Time) int {
	if len(times) == 0 {
		return 0
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	total := time.Duration(0)
	for i := 1; i < len(times); i++ {
		gap := times[i].Sub(times[i-1])
		if gap <= effortGap {
			total += gap
		} else {
			total += effortLoneMin * time.Minute
		}
	}
	total += effortLoneMin * time.Minute // the last stretch
	return int(total.Round(time.Minute).Minutes())
}

// \b only works next to ASCII letters, so the Chinese units go without it.
var durationRe = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(?:(hours?|hrs?|h|minutes?|mins?|m)\b|(个?小时|分钟))|半小时|half an hour`)

// noteMinutes reads a duration written in a note, or 0 when there is none.
func noteMinutes(text string) int {
	total := 0.0
	for _, m := range durationRe.FindAllStringSubmatch(text, -1) {
		if m[1] == "" {
			total += 30
			continue
		}
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		unit := strings.ToLower(m[2] + m[3])
		if strings.HasPrefix(unit, "h") || strings.Contains(unit, "小时") {
			total += n * 60
		} else {
			total += n
		}
	}
	if total > 16*60 {
		return 0 // not a duration this note could mean
	}
	return int(total + 0.5)
}

func dayEffort(cfg Config, date string) DayEffort {
	return effortOf(cfg, readRecords(date, cfg.Host), dayNotes(cfg, date))
}

func effortOf(cfg Config, records []Bundle, dayNoted []DayNote) DayEffort {
	out := DayEffort{Projects: []ProjectEffort{}}
	type acc struct {
		e     ProjectEffort
		times []time.Time
	}
	work := map[string]*acc{}
	var order []string
	get := func(project, host string) *acc {
		if host == cfg.Host {
			host = ""
		}
		key := host + "\x00" + project
		if work[key] == nil {
			work[key] = &acc{e: ProjectEffort{Project: project, Kind: "work", Host: host}}
			order = append(order, key)
		}
		return work[key]
	}
	meetings := ProjectEffort{Project: "meetings", Kind: "meetings"}
	seenEvent := map[string]bool{}
	for _, r := range records {
		for _, s := range r.Sessions {
			name, ok := cfg.effortName(s, r.Host)
			if !ok {
				continue
			}
			a := get(name, r.Host)
			for _, p := range s.Prompts {
				a.e.Prompts++
				a.times = append(a.times, p.Time)
			}
		}
		for _, c := range r.Commits {
			name, ok := cfg.projectName(c.Project)
			if !ok {
				continue
			}
			a := get(name, r.Host)
			a.e.Commits++
			a.times = append(a.times, c.Time)
		}
		for _, ev := range r.Events {
			key := ev.Title + ev.Start.String()
			if ev.AllDay || seenEvent[key] || !ev.End.After(ev.Start) {
				continue
			}
			seenEvent[key] = true
			meetings.Items++
			meetings.Minutes += int(ev.End.Sub(ev.Start).Minutes())
		}
	}
	for _, k := range order {
		a := work[k]
		a.e.Minutes = activeMinutes(a.times)
		out.Projects = append(out.Projects, a.e)
	}
	if meetings.Items > 0 {
		out.Projects = append(out.Projects, meetings)
	}
	notes := ProjectEffort{Project: "notes", Kind: "notes"}
	for _, n := range dayNoted {
		if m := noteMinutes(n.Text); m > 0 {
			notes.Items++
			notes.Minutes += m
		} else {
			out.Untimed++
		}
	}
	if notes.Items > 0 {
		out.Projects = append(out.Projects, notes)
	}
	sort.SliceStable(out.Projects, func(i, j int) bool { return out.Projects[i].Minutes > out.Projects[j].Minutes })
	for _, p := range out.Projects {
		out.Minutes += p.Minutes
	}
	return out
}

func fmtMinutes(m int) string {
	if m < 60 {
		return fmt.Sprintf("%dm", m)
	}
	if m%60 == 0 {
		return fmt.Sprintf("%dh", m/60)
	}
	return fmt.Sprintf("%dh%02dm", m/60, m%60)
}

// ---- finding things across days ----

// DayBrief is what the list of days shows when the pointer rests on a day.
type DayBrief struct {
	Date     string          `json:"date"`
	Title    string          `json:"title,omitempty"`
	Summary  string          `json:"summary"`
	Projects []ProjectEffort `json:"projects"`
}

func dayBrief(cfg Config, date string) DayBrief {
	b := DayBrief{Date: date, Projects: dayEffort(cfg, date).Projects}
	if raw, err := os.ReadFile(reportPath(date)); err == nil {
		b.Summary = cut(strings.Join(strings.Fields(summaryOf(string(raw))), " "), 220)
		b.Title = reportTitle(string(raw))
	}
	return b
}

type SearchHit struct {
	Date  string   `json:"date"`
	Lines []string `json:"lines"`
	Count int      `json:"count"`
}

// searchReports finds the reports that contain every word of the query,
// newest first, with the lines that matched.
func searchReports(query string, limit int) []SearchHit {
	words := strings.Fields(strings.ToLower(query))
	hits := []SearchHit{}
	if len(words) == 0 {
		return hits
	}
	for _, date := range listDays() {
		raw, err := os.ReadFile(reportPath(date))
		if err != nil {
			continue
		}
		lower := strings.ToLower(string(raw))
		all := true
		for _, w := range words {
			if !strings.Contains(lower, w) {
				all = false
				break
			}
		}
		if !all {
			continue
		}
		h := SearchHit{Date: date, Lines: []string{}}
		for _, line := range strings.Split(string(raw), "\n") {
			l := strings.ToLower(line)
			for _, w := range words {
				if strings.Contains(l, w) {
					h.Count++
					if len(h.Lines) < 3 {
						h.Lines = append(h.Lines, cut(strings.TrimSpace(strings.TrimLeft(line, "#-* ")), 200))
					}
					break
				}
			}
		}
		hits = append(hits, h)
		if len(hits) >= limit {
			break
		}
	}
	return hits
}

func searchCommand() *Cmd {
	return &Cmd{
		Path:     []string{"search"},
		Summary:  "Find the reports and briefs that mention all of the given words, newest first.",
		Args:     []Arg{{Name: "words", Summary: "Words to look for; case does not matter.", Rest: true}},
		Opts:     []Opt{{Name: "limit", Value: "n", Summary: "At most this many days. Default 50."}},
		Examples: []string{"daybook search rate limit", "daybook search 评审 --json"},
		Run: func(c *Ctx) (any, string, error) {
			limit := 50
			if v := c.Str("limit"); v != "" {
				n, err := strconv.Atoi(v)
				if err != nil || n < 1 {
					return nil, "", usageErr("", "--limit needs a positive number, not %q.", v)
				}
				limit = n
			}
			var found struct {
				Days   []SearchHit `json:"days"`
				Briefs []BriefHit  `json:"briefs"`
			}
			if handled, err := onHub("search_entries", map[string]any{"query": strings.Join(c.Args, " "), "limit": min(limit, 100)}, &found); err != nil {
				return nil, "", err
			} else if !handled {
				found.Days = searchReports(strings.Join(c.Args, " "), limit)
				found.Briefs = searchBriefs(strings.Join(c.Args, " "), limit)
			}
			hits, briefs := found.Days, found.Briefs
			var b strings.Builder
			for _, h := range briefs {
				fmt.Fprintf(&b, "%s  %s  [%s]\n", h.ID, h.Title, h.Status)
				for _, l := range h.Lines {
					fmt.Fprintf(&b, "    %s\n", l)
				}
			}
			for _, h := range hits {
				fmt.Fprintf(&b, "%s\n", h.Date)
				for _, l := range h.Lines {
					fmt.Fprintf(&b, "    %s\n", l)
				}
			}
			if len(hits)+len(briefs) == 0 {
				b.WriteString("No report or brief mentions that.\n")
			}
			return map[string]any{"ok": true, "hits": hits, "briefs": briefs}, b.String(), nil
		},
	}
}

func effortRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/brief/{date}", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, dayBrief(loadConfig(), date))
	})
	mux.HandleFunc("GET /api/analysis", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"days": effortHistory(loadConfig(), "", "")})
	})
	mux.HandleFunc("GET /api/search", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"hits": searchReports(r.URL.Query().Get("q"), 100), "briefs": searchBriefs(r.URL.Query().Get("q"), 50),
			"journal": searchJournal(r.URL.Query().Get("q"), 50, "")})
	})
}

// ---- across days ----

// EffortDay is one day of the analysis: minutes per project, and the time
// that belongs to no project.
type EffortDay struct {
	Date     string         `json:"date"`
	Projects map[string]int `json:"projects"`
	Prompts  map[string]int `json:"prompts"`
	Commits  map[string]int `json:"commits"`
	Meetings int            `json:"meetings,omitempty"`
	Notes    int            `json:"notes,omitempty"`
}

// effortHistory is every day with material, oldest first. Projects on other
// machines count under the project's own name: the question is where the
// time went, not on which computer.
func effortHistory(cfg Config, from, to string) []EffortDay {
	days := listDays()
	sort.Strings(days)
	out := []EffortDay{}
	for _, date := range days {
		if (from != "" && date < from) || (to != "" && date > to) {
			continue
		}
		e := dayEffort(cfg, date)
		d := EffortDay{Date: date, Projects: map[string]int{}, Prompts: map[string]int{}, Commits: map[string]int{}}
		for _, p := range e.Projects {
			switch p.Kind {
			case "meetings":
				d.Meetings += p.Minutes
			case "notes":
				d.Notes += p.Minutes
			default:
				d.Projects[p.Project] += p.Minutes
				d.Prompts[p.Project] += p.Prompts
				d.Commits[p.Project] += p.Commits
			}
		}
		if len(d.Projects)+d.Meetings+d.Notes > 0 {
			out = append(out, d)
		}
	}
	return out
}

func statsCommand() *Cmd {
	return &Cmd{
		Path:    []string{"stats"},
		Summary: "Time per project over a period, from the same estimate the reports show.",
		Discussion: "Time is estimated from when prompts and commits happened (gaps over half an hour count as ten minutes); " +
			"meetings come from the calendar and notes count when they state a duration. --json gives every day.",
		Opts: []Opt{
			{Name: "from", Value: "date", Summary: "First day, YYYY-MM-DD. Default: the start of this quarter."},
			{Name: "to", Value: "date", Summary: "Last day. Default: today."},
		},
		Examples: []string{"daybook stats", "daybook stats --from 2026-10-01 --to 2026-12-31 --json"},
		Run: func(c *Ctx) (any, string, error) {
			// Every machine's records are on the hub: a collector asks it, so
			// that the figures are the whole of the work and not this machine's.
			var got struct {
				From string      `json:"from"`
				To   string      `json:"to"`
				Days []EffortDay `json:"days"`
			}
			if handled, err := onHub("get_effort", map[string]any{"from": c.Str("from"), "to": c.Str("to")}, &got); err != nil {
				return nil, "", err
			} else if !handled {
				if got.From, got.To, got.Days, err = effortBetween(loadConfig(), c.Str("from"), c.Str("to")); err != nil {
					return nil, "", err
				}
			}
			from, to, days := got.From, got.To, got.Days
			total := map[string]int{}
			active := map[string]int{}
			meetings, notes, all := 0, 0, 0
			for _, d := range days {
				for p, m := range d.Projects {
					total[p] += m
					active[p]++
					all += m
				}
				meetings += d.Meetings
				notes += d.Notes
			}
			names := make([]string, 0, len(total))
			for p := range total {
				names = append(names, p)
			}
			sort.Slice(names, func(i, j int) bool { return total[names[i]] > total[names[j]] })
			var b strings.Builder
			fmt.Fprintf(&b, "%s → %s: %s on projects over %d days", from, to, fmtMinutes(all), len(days))
			if meetings+notes > 0 {
				fmt.Fprintf(&b, ", plus %s in meetings and %s from notes", fmtMinutes(meetings), fmtMinutes(notes))
			}
			b.WriteString("\n\n")
			for _, p := range names {
				fmt.Fprintf(&b, "%-28s %8s  %3.0f%%  %d days\n", p, fmtMinutes(total[p]), 100*float64(total[p])/float64(max(all, 1)), active[p])
			}
			return map[string]any{"ok": true, "from": from, "to": to, "days": days}, b.String(), nil
		},
	}
}
