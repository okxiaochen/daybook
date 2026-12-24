package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// A year can have a letter besides its review. The review is for looking
// things up; the letter is only for the user, and is warm by being exact: it
// is written from moments computed here, not from what a model imagines a
// year was like. Written on request, kept on this machine.

func letterPath(year string) string {
	return filepath.Join(homeDir(), "letters", safeName(year)+".md")
}

func parseYear(s string) (Period, error) {
	p, err := parsePeriod(s)
	if err == nil && p.Kind != "year" {
		err = usageErr("examples: 2026, last-year", "a letter is written for a year, not for %s.", p.Name)
	}
	return p, err
}

// Moment is one thing that can be said for certain about a year.
type Moment struct {
	Kind    string `json:"kind"` // totals, start, first, busiest, late, streak
	Date    string `json:"date"`
	Until   string `json:"until,omitempty"`
	Clock   string `json:"clock,omitempty"`
	Project string `json:"project,omitempty"`
	Text    string `json:"text,omitempty"` // the subject of the commit
	Days    int    `json:"days,omitempty"`
	Commits int    `json:"commits,omitempty"`
	// Projects and Versions are what a busy day was about.
	Projects []string `json:"projects,omitempty"`
	Versions []string `json:"versions,omitempty"`
}

// yearMoments reads the year's records. Hidden and excluded projects are left
// out. Times are local.
func yearMoments(cfg Config, p Period) []Moment {
	type mine struct {
		Commit
		host string
	}
	seen := map[string]bool{}
	active := map[string]bool{}
	byDay := map[string][]mine{}
	versions := map[string][]string{}
	var all []mine
	for _, date := range listDays() {
		if date < p.From || date > p.To {
			continue
		}
		for _, b := range cfg.applyNames(readRecords(date, cfg.Host)) {
			for _, s := range b.Sessions {
				if _, ok := cfg.effortName(s, b.Host); ok {
					active[date] = true
				}
			}
			for _, c := range b.Commits {
				if seen[c.Hash] || underAny(c.Repo, cfg.Exclude) {
					continue
				}
				seen[c.Hash], active[date] = true, true
				c.Time = c.Time.In(time.Local)
				m := mine{c, b.Host}
				all, byDay[date] = append(all, m), append(byDay[date], m)
			}
			for _, x := range b.Extras {
				if x.Kind == releaseKind && !seen[x.ID] {
					seen[x.ID] = true
					versions[date] = append(versions[date], x.Project+" "+strings.Fields(x.Text + " ")[0])
				}
			}
		}
	}
	out := []Moment{}
	if len(active) == 0 {
		return out
	}
	var days []string
	for d := range active {
		days = append(days, d)
	}
	sort.Strings(days)
	sort.SliceStable(all, func(i, j int) bool { return all[i].Time.Before(all[j].Time) })
	out = append(out, Moment{Kind: "totals", Date: days[0], Until: days[len(days)-1], Days: len(days), Commits: len(all)})
	if len(all) == 0 {
		return out
	}
	moment := func(kind string, m mine) Moment {
		return Moment{Kind: kind, Date: m.Time.Format(dateFmt), Clock: m.Time.Format("15:04"), Project: m.Project, Text: m.Subject}
	}
	out = append(out, moment("start", all[0]))

	// A project began this year if its earliest commit here is the first one
	// its repository has; the first one on record may only be where the
	// records start.
	begun := map[string]bool{}
	for _, m := range all {
		if begun[m.Project] {
			continue
		}
		begun[m.Project] = true
		if m.host != cfg.Host || !fileExists(m.Repo) {
			continue
		}
		roots, err := runTool(10*time.Second, nil, "git", "-C", m.Repo, "rev-list", "--max-parents=0", "--all")
		if err != nil {
			continue
		}
		for _, r := range strings.Fields(string(roots)) {
			if strings.HasPrefix(r, m.Hash) {
				out = append(out, moment("first", m))
				break
			}
		}
	}

	busiest := days[0]
	for _, d := range days {
		if len(byDay[d]) > len(byDay[busiest]) {
			busiest = d
		}
	}
	if n := len(byDay[busiest]); n > 1 {
		m := Moment{Kind: "busiest", Date: busiest, Commits: n, Versions: versions[busiest]}
		for _, c := range byDay[busiest] {
			if !contains(m.Projects, c.Project) {
				m.Projects = append(m.Projects, c.Project)
			}
		}
		out = append(out, m)
	}

	late := -1
	for i, m := range all {
		if m.Time.Hour() < 5 && (late < 0 || m.Time.Format("15:04") > all[late].Time.Format("15:04")) {
			late = i
		}
	}
	if late >= 0 {
		out = append(out, moment("late", all[late]))
	}

	run, best := 1, Moment{Kind: "streak"}
	for i := 1; i < len(days); i++ {
		if datesBetween(days[i-1], days[i])[1] == days[i] {
			run++
		} else {
			run = 1
		}
		if run > best.Days {
			best.Days, best.Date, best.Until = run, days[i-run+1], days[i]
		}
	}
	if best.Days >= 5 {
		out = append(out, best)
	}
	return out
}

// sentence is the moment as the model and the command line read it.
func (m Moment) sentence() string {
	switch m.Kind {
	case "totals":
		return fmt.Sprintf("Something is on record for %d days between %s and %s, with %d commits.", m.Days, m.Date, m.Until, m.Commits)
	case "start":
		return fmt.Sprintf("The first commit on record this year: %s, in %s: %q.", m.Date, m.Project, m.Text)
	case "first":
		return fmt.Sprintf("%s: the very first commit of %s: %q.", m.Date, m.Project, m.Text)
	case "busiest":
		s := fmt.Sprintf("The day with the most commits: %s, %d of them, in %s.", m.Date, m.Commits, strings.Join(m.Projects, ", "))
		if len(m.Versions) > 0 {
			s += fmt.Sprintf(" %d versions were released that day: %s.", len(m.Versions), strings.Join(m.Versions, ", "))
		}
		return s
	case "late":
		return fmt.Sprintf("The commit deepest in the night: %s at %s, in %s: %q.", m.Date, m.Clock, m.Project, m.Text)
	case "streak":
		return fmt.Sprintf("The longest run of days in a row with something on record: %d, from %s to %s.", m.Days, m.Date, m.Until)
	}
	return ""
}

func letterPrompt(cfg Config, p Period, moments []Moment, material string) string {
	var facts strings.Builder
	for _, m := range moments {
		facts.WriteString("- " + m.sentence() + "\n")
	}
	when := "The year is over."
	if today := time.Now().Format(dateFmt); today <= p.To {
		when = "Today is " + today + "; the year is not over yet, so do not close it."
	}
	return internalMarker + ` Write a letter to the user about their year ` + p.Name + `, from the facts and reviews below. ` + when + `

How it should sound: like a friend who was there and remembers the small things, talking across a table. Calm, a little amused, fond without saying so.

Rules:
- ` + languageRule(cfg) + ` Address the reader directly (你 in Chinese).
- 400 to 550 characters in Chinese, 250 to 350 words in other languages; four to six short paragraphs of plain prose. No title, headings, lists, tables, emoji, backticks or signature.
- This is not a timeline and not release notes. Choose five or six things out of the whole year and leave the rest out, however important. Prefer what is odd, human or telling: something built and later taken out, a change of mind, a plan redone because of the weather, a commit message of two words, a day when too much happened at once. Skip features and improvements that any product has.
- Say things in everyday words. Name a project, then say what it is as you would to someone who does not program. No library names, protocols, acronyms or version numbers; "thirteen versions in one day" is enough.
- Dates are for the few days that matter; elsewhere a month or "that same week" will do. At most one paragraph may open with a date. At most three other numbers.
- Let one thing lead to the next, and vary the sentences; a short one now and then.
- Leave out every sentence that could be written to anybody ("you worked hard", "thank you for not giving up", "the best is yet to come"). Do not praise, judge or explain what something means; let what happened speak.
- Do not glorify long hours. A late night gets half a sentence in passing, or nothing.
- Never speak about the letter, these rules, or what you chose to mention ("just a mention", "enough of that").
- You know only what is written below. Never add a feeling, thought, motive, conversation or scene, neither the reader's nor your own ("I thought you were asleep"). Do not say whether something was work or spare time. Never call something the first, the last or the only one unless a fact below does.
- A stretch with nothing on record means only that nothing was recorded. Do not guess at it or call it rest or a standstill.
- Leave out customers, legal cases, people's names, security problems and anything a person would not want read over their shoulder.
- End on one particular thing that is still unfinished, in one plain sentence or two, without a moral.

The tone, from a letter to somebody else about other things:
"三月你给厨房的灯写了个开关，提交信息是「应该可以了」。第二天又有一条：「这次真的可以了」。那个开关后来一直没再动过。夏天你花了两个星期做一个记账本，九月把它删得只剩一页，那一页现在还在用。"

Facts, computed from the records (local time):
` + facts.String() + `
What the year was about:
` + material
}

var headingLine = regexp.MustCompile(`(?m)^#{1,6} .*\n*`)

// buildLetter writes a year's letter. An existing one is kept unless force.
func buildLetter(cfg Config, p Period, force bool) (map[string]any, error) {
	path := letterPath(p.Name)
	existed := fileExists(path)
	if existed && !force {
		return nil, fail("use --force to write it again; the current one stays in its history", "there is already a letter for %s.", p.Name)
	}
	material, n := summaryMaterial(cfg, p)
	moments := yearMoments(cfg, p)
	if n == 0 || len(moments) == 0 {
		return nil, fail("daybook build --from "+p.From+" --to "+p.To, "there is not enough on record for %s to write about.", p.Name)
	}
	text, err := review(cfg, letterPrompt(cfg, p, moments, material))
	if err != nil {
		return nil, err
	}
	if text = strings.TrimSpace(strings.ReplaceAll(headingLine.ReplaceAllString(text+"\n", ""), "`", "")); text == "" {
		return nil, fail("try again", "the model wrote nothing.")
	}
	action := "written"
	if existed {
		action = "rewritten"
	}
	if err := saveTracked(path, text+"\n", byAI, action, ""); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "period": p.Name, "path": path, "letter": text, "moments": moments}, nil
}

func letterCommand() *Cmd {
	return &Cmd{
		Path:    []string{"summary", "letter"},
		Summary: "Print or write the letter about a year: short, personal, made only of things that happened.",
		Discussion: "Besides the review, which is for looking things up. With no option the letter is printed. --write has the model write it, one call, " +
			"from moments computed from the records (first commits, the busiest day, the longest run) and the year's reviews; build the quarters first for the best result. " +
			"It stays on this machine. `daybook history letter:<year>` lists its versions.",
		Args:     []Arg{{Name: "year", Summary: "2026, this-year or last-year."}},
		Opts:     []Opt{{Name: "write", Summary: "Write it."}, {Name: "force", Summary: "With --write, replace the one there is."}},
		Examples: []string{"daybook summary letter 2026 --write", "daybook summary letter last-year"},
		Run: func(c *Ctx) (any, string, error) {
			cfg := loadConfig()
			p, err := parseYear(c.Arg(0))
			if err != nil {
				return nil, "", err
			}
			if c.Has("write") {
				if err := requireHub(cfg); err != nil {
					return nil, "", err
				}
				res, err := buildLetter(cfg, p, c.Has("force"))
				if err != nil {
					return nil, "", err
				}
				return res, res["letter"].(string), nil
			}
			raw, err := os.ReadFile(letterPath(p.Name))
			if err != nil {
				return nil, "", fail("daybook summary letter "+p.Name+" --write", "there is no letter for %s yet.", p.Name)
			}
			return map[string]any{"period": p.Name, "letter": string(raw), "moments": yearMoments(cfg, p)}, string(raw), nil
		},
	}
}

// letterRoutes serves the letter. building is held while a model writes, so the
// page runs one at a time.
func letterRoutes(mux *http.ServeMux, building *sync.Mutex) {
	mux.HandleFunc("GET /api/letter/{year}", func(w http.ResponseWriter, r *http.Request) {
		p, err := parseYear(r.PathValue("year"))
		if err != nil {
			sendErr(w, err)
			return
		}
		raw, rerr := os.ReadFile(letterPath(p.Name))
		moments := []Moment{}
		if rerr == nil {
			moments = yearMoments(loadConfig(), p)
		}
		sendJSON(w, 200, map[string]any{"exists": rerr == nil, "letter": string(raw), "moments": moments})
	})
	mux.HandleFunc("PUT /api/letter/{year}", func(w http.ResponseWriter, r *http.Request) {
		p, err := parseYear(r.PathValue("year"))
		var body struct {
			Letter string `json:"letter"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err == nil && strings.TrimSpace(body.Letter) == "" {
			err = usageErr("", "the letter is empty; nothing was saved.")
		}
		if err == nil {
			err = saveTracked(letterPath(p.Name), strings.TrimSpace(body.Letter)+"\n", byYou, "edited", "")
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/letter/{year}/build", func(w http.ResponseWriter, r *http.Request) {
		p, err := parseYear(r.PathValue("year"))
		var body struct {
			Force bool `json:"force"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		var res map[string]any
		if err == nil {
			building.Lock()
			res, err = buildLetter(loadConfig(), p, body.Force)
			building.Unlock()
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})
}
