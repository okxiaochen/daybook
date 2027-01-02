package main

import (
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// The page's front: what needs a decision now, today so far, this week, and
// the last few reports. Nothing here calls a model. It comes in two parts,
// because reading today's sessions live takes a moment and the rest does not.

// Attention is one thing that went wrong or is waiting. The page words it.
type Attention struct {
	Kind   string    `json:"kind"`             // build, overdue, remote, review, proposed, source, device, job
	Name   string    `json:"name,omitempty"`   // the remote, or the period
	Detail string    `json:"detail,omitempty"` // the error
	Since  time.Time `json:"since,omitzero"`
	// CanCatchUp says turning run_on_login on would settle an overdue run.
	CanCatchUp bool `json:"canCatchUp,omitempty"`
}

const (
	remoteStaleAfter = 48 * time.Hour // a devbox that is off overnight is not news
	overdueAfter     = time.Hour      // a run may take a while
	reviewOfferDays  = 14             // how long a finished period asks for its review
)

func attention(cfg Config, now time.Time) []Attention {
	out := []Attention{}
	state := loadState()
	if state.LastBuildError != "" {
		out = append(out, Attention{Kind: "build", Detail: cut(state.LastBuildError, 300)})
	} else if due := lastDue(cfg.ReportTimes, now); scheduleInstalled() && !state.CaughtUp.IsZero() &&
		state.CaughtUp.Before(due) && now.Sub(due) > overdueAfter {
		out = append(out, Attention{Kind: "overdue", Since: due, CanCatchUp: cfg.RunOnLogin != "on"})
	}
	for _, r := range cfg.Remotes {
		st := state.Remotes[r.Name]
		if st.LastError != "" && now.Sub(st.LastOK) > remoteStaleAfter {
			out = append(out, Attention{Kind: "remote", Name: r.Name, Detail: cut(st.LastError, 300), Since: st.LastOK})
		}
	}
	for _, p := range endedPeriods(now) {
		if !fileExists(summaryPath(p.Name)) && len(p.reportDays()) > 0 {
			out = append(out, Attention{Kind: "review", Name: p.Name})
		}
	}
	return append(out, hubAttention(now)...)
}

// hubAttention is what the hub's own parts are waiting for: a number source
// that somebody proposed and nobody enabled, one that stopped answering, a
// device not heard from for days, a job somebody has to allow at its machine.
func hubAttention(now time.Time) []Attention {
	out := []Attention{}
	for _, s := range loadMetricSources() {
		switch s.freshness(now) {
		case "proposed":
			out = append(out, Attention{Kind: "proposed", Name: s.Name, Detail: s.ID})
		case "error":
			out = append(out, Attention{Kind: "source", Name: s.Name, Detail: cut(s.LastRun.Error, 300), Since: s.LastOK})
		case "stale":
			out = append(out, Attention{Kind: "source", Name: s.Name, Since: s.LastOK})
		}
	}
	for _, d := range loadDevices() {
		if !d.LastSeen.IsZero() && now.Sub(d.LastSeen) > remoteStaleAfter {
			out = append(out, Attention{Kind: "device", Name: d.Name, Since: d.LastSeen})
		}
	}
	for _, j := range loadJobs() {
		if j.Status == jobAwaiting && now.Before(j.Expires) {
			out = append(out, Attention{Kind: "job", Name: j.Device, Detail: cut(describeJob(j), 300), Since: j.Created})
		}
	}
	return out
}

// endedPeriods are the month, quarter and year that ended in the last two
// weeks. The shorter ones come first: a year is written from its quarters.
func endedPeriods(now time.Time) []Period {
	var out []Period
	last := time.Date(now.Year(), now.Month(), 0, 0, 0, 0, 0, now.Location()) // the previous month's last day
	if now.Day() > reviewOfferDays {
		return nil
	}
	names := []string{last.Format("2006-01")}
	if last.Month()%3 == 0 {
		names = append(names, quarterOf(last).Name)
	}
	if last.Month() == time.December {
		names = append(names, last.Format("2006"))
	}
	for _, n := range names {
		if p, err := parsePeriod(n); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// nextDue is the first report time after now.
func nextDue(times []string, now time.Time) time.Time {
	var next time.Time
	for _, t := range times {
		hh, mm, err := parseClock(t)
		if err != nil {
			continue
		}
		at := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
		if !at.After(now) {
			at = time.Date(now.Year(), now.Month(), now.Day()+1, hh, mm, 0, 0, now.Location())
		}
		if next.IsZero() || at.Before(next) {
			next = at
		}
	}
	return next
}

// RecentDay is one of the last reports, in a line or two.
type RecentDay struct {
	Date    string `json:"date"`
	Title   string `json:"title,omitempty"`
	Summary string `json:"summary"`
}

func recentReports(n int) []RecentDay {
	out := []RecentDay{}
	for _, d := range listDays() {
		if len(out) == n {
			break
		}
		raw, err := os.ReadFile(reportPath(d))
		if err != nil {
			continue
		}
		// Only a title the report carries: one made of the summary's first
		// words would say the line next to it twice.
		out = append(out, RecentDay{d, givenTitle(string(raw)), cut(strings.Join(strings.Fields(summaryOf(string(raw))), " "), 220)})
	}
	return out
}

// homeBriefs are the briefs that want something of the user: the ones in
// progress, and of the long-lived ones those that wait on somebody, have a
// line of a ledger still open, or were pinned there. What is most pressing
// comes first: a follow-up that is due, a deadline passed or within three
// days, money still open, then the rest; what waits on somebody else, with
// nothing for the user to do yet, comes last.
func homeBriefs() []BriefSummary {
	type row struct {
		s    BriefSummary
		rank int
	}
	now := time.Now()
	var rows []row
	for _, b := range listBriefs(briefActive) {
		s := b.summary()
		waits := b.Waiting != nil
		if b.Standing && !waits && s.OpenLines == 0 && !b.Pinned {
			continue
		}
		rank := 4
		switch {
		case waits && b.Waiting.Due:
			rank = 0
		case !b.Standing && !b.Deadline.IsZero() && b.Deadline.Before(now):
			rank = 1
		case !b.Standing && !b.Deadline.IsZero() && b.Deadline.Before(now.Add(72*time.Hour)):
			rank = 2
		case s.OpenLines > 0:
			rank = 3
		case waits:
			rank = 5
		}
		rows = append(rows, row{s, rank})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].rank < rows[j].rank })
	out := make([]BriefSummary, len(rows))
	for i, r := range rows {
		out[i] = r.s
	}
	return out
}

func homeInfo(cfg Config, now time.Time) map[string]any {
	today := now.Format(dateFmt)
	res := map[string]any{
		"today":     today,
		"attention": attention(cfg, now),
		"carryover": carryover(today),
		"notes":     dayNotes(cfg, today),
		"report":    fileExists(reportPath(today)),
		"recent":    recentReports(5),
		"briefs":    homeBriefs(),
	}
	if scheduleInstalled() {
		res["nextRun"] = nextDue(cfg.ReportTimes, now)
	}
	return res
}

// WeekProject is a project's time this week, and by the same day last week.
type WeekProject struct {
	Project string `json:"project"`
	Minutes int    `json:"minutes"`
	Last    int    `json:"last"`
}

// Week compares Monday until today with the same days a week earlier, so a
// Tuesday is not measured against a whole week.
type Week struct {
	From     string        `json:"from"`
	Minutes  int           `json:"minutes"`
	Last     int           `json:"last"`
	Meetings int           `json:"meetings"`
	Projects []WeekProject `json:"projects"`
}

// weekOf adds up the week today is in. today's own figures are given, as
// they are read live.
func weekOf(cfg Config, now time.Time, today DayEffort) Week {
	back := (int(now.Weekday()) + 6) % 7 // days since Monday
	w := Week{From: now.AddDate(0, 0, -back).Format(dateFmt), Projects: []WeekProject{}}
	at := map[string]int{}
	add := func(e DayEffort, last bool) {
		for _, p := range e.Projects {
			if last {
				w.Last += p.Minutes
			} else {
				w.Minutes += p.Minutes
			}
			if p.Kind == "meetings" && !last {
				w.Meetings += p.Minutes
			}
			if p.Kind != "work" {
				continue
			}
			i, ok := at[p.Project]
			if !ok {
				i = len(w.Projects)
				at[p.Project] = i
				w.Projects = append(w.Projects, WeekProject{Project: p.Project})
			}
			if last {
				w.Projects[i].Last += p.Minutes
			} else {
				w.Projects[i].Minutes += p.Minutes
			}
		}
	}
	for i := back; i >= 0; i-- {
		if i == 0 {
			add(today, false)
		} else {
			add(dayEffort(cfg, now.AddDate(0, 0, -i).Format(dateFmt)), false)
		}
		add(dayEffort(cfg, now.AddDate(0, 0, -i-7).Format(dateFmt)), true)
	}
	sort.SliceStable(w.Projects, func(i, j int) bool { return w.Projects[i].Minutes > w.Projects[j].Minutes })
	return w
}

func homeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/home", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, homeInfo(loadConfig(), time.Now()))
	})
	mux.HandleFunc("GET /api/home/effort", func(w http.ResponseWriter, r *http.Request) {
		cfg, now := loadConfig(), time.Now()
		date := now.Format(dateFmt)
		today := effortOf(cfg, liveRecords(cfg, date), dayNotes(cfg, date))
		sendJSON(w, 200, map[string]any{"today": today, "week": weekOf(cfg, now, today)})
	})
}
