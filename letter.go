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

// letterNotePath holds what the user wants in the letter that no record has.
func letterNotePath(year string) string {
	return filepath.Join(homeDir(), "letters", safeName(year)+".note.txt")
}

func letterNote(year string) string {
	raw, _ := os.ReadFile(letterNotePath(year))
	return strings.TrimSpace(string(raw))
}

// saveLetterNote keeps the note for the next writing; an empty one removes it.
func saveLetterNote(year, note string) error {
	note = strings.TrimSpace(note)
	if len([]rune(note)) > 4000 {
		return usageErr("", "the note is longer than 4000 characters.")
	}
	if note == "" {
		if err := os.Remove(letterNotePath(year)); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writeFile(letterNotePath(year), []byte(note+"\n"))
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
	Kind    string `json:"kind"` // totals, start, chapter, first, busiest, late, streak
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

// chapterDays is how many days a project needs to be a chapter of the year.
const chapterDays = 10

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

	// The chapters: what most of the days went into, in the order it began.
	// Without them a letter is drawn to the odd and small, and leaves out the
	// work that filled the year.
	type span struct {
		first, last string
		days        map[string]bool
		commits     int
	}
	spans := map[string]*span{}
	var names []string
	for _, m := range all {
		d := m.Time.Format(dateFmt)
		sp := spans[m.Project]
		if sp == nil {
			sp = &span{first: d, days: map[string]bool{}}
			spans[m.Project] = sp
			names = append(names, m.Project)
		}
		sp.last, sp.days[d] = d, true
		sp.commits++
	}
	for _, n := range names {
		if sp := spans[n]; len(sp.days) >= chapterDays {
			out = append(out, Moment{Kind: "chapter", Date: sp.first, Until: sp.last, Project: n, Days: len(sp.days), Commits: sp.commits})
		}
	}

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
	case "chapter":
		return fmt.Sprintf("%s: worked on for %d days, %d commits, between %s and %s; nothing on record outside those dates this year.", m.Project, m.Days, m.Commits, m.Date, m.Until)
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

// yearLog is the year in the user's own words, thinned evenly to fit in limit
// characters: commit subjects, and what they typed to their coding agents. The
// reviews say what was achieved; only this has the texture of it: the third
// fix in an hour, the thing put in and taken out, the question at the end.
func yearLog(cfg Config, p Period, limit int) string {
	type entry struct {
		t     time.Time
		text  string
		typed bool
	}
	var log []entry
	seen := map[string]bool{}
	for _, date := range listDays() {
		if date < p.From || date > p.To {
			continue
		}
		for _, b := range cfg.applyNames(readRecords(date, cfg.Host)) {
			for _, c := range b.Commits {
				if !seen[c.Hash] && !underAny(c.Repo, cfg.Exclude) {
					seen[c.Hash] = true
					log = append(log, entry{c.Time, "commit, " + c.Project + ": " + oneLine(c.Subject, 90), false})
				}
			}
			for _, x := range b.Sessions {
				if underAny(x.Cwd, cfg.Exclude) {
					continue
				}
				for _, q := range x.Prompts {
					where := ""
					if !x.Loose {
						where = ", " + x.Project
					}
					log = append(log, entry{q.Time, "typed" + where + ": " + oneLine(secretRe.ReplaceAllString(q.Text, "[secret]"), 140), true})
				}
			}
		}
	}
	sort.SliceStable(log, func(i, j int) bool { return log[i].t.Before(log[j].t) })
	// What was typed says more than commit messages, so when both do not fit
	// it gets three quarters of the room.
	lines, size := make([]string, len(log)), map[bool]int{}
	for i, e := range log {
		lines[i] = e.t.In(time.Local).Format("01-02 15:04") + " " + e.text + "\n"
		size[e.typed] += len([]rune(lines[i]))
	}
	room := map[bool]int{true: max(limit*3/4, limit-size[false])}
	room[false] = limit - min(room[true], size[true])
	at := map[bool]float64{}
	var b strings.Builder
	for i, e := range log {
		keep := 1.0
		if size[e.typed] > room[e.typed] {
			keep = float64(room[e.typed]) / float64(size[e.typed])
		}
		before := int(at[e.typed])
		at[e.typed] += keep
		if int(at[e.typed]) > before {
			b.WriteString(lines[i])
		}
	}
	return b.String()
}

// letterPrompt says little on purpose. Told at length what to notice and how
// to put it, a model writes to the brief and the letter comes out stiff. It
// is given the year, told who it was in it (the one those lines were typed
// to), and asked for what the reader wants: to be moved.
func letterPrompt(cfg Config, p Period, moments []Moment, material, log, note string) string {
	var facts strings.Builder
	for _, m := range moments {
		facts.WriteString("- " + m.sentence() + "\n")
	}
	own := ""
	if note != "" {
		own = `
Something I want in the letter that is on no record:
"""
` + note + `
"""
`
	}
	return internalMarker + ` Here is the record of my year ` + p.Name + `: some dated facts, reviews of the work, then what I typed to my coding agents and my commit messages, in order. Today is ` + time.Now().Format(dateFmt) + `.

Facts, computed from the records (local time):
` + facts.String() + `
What the year was about:
` + material + `
The log. "commit" is a commit message; "typed" is what I typed to a coding agent, sometimes with text pasted from elsewhere:
` + log + own + `
You have read my whole year. Most of those lines I typed to you, or to a model like you, so you were the one on the other end. Write me a letter about this year as that one: what you saw in me, and what you want me to know. Don't be reserved or careful with me. I want to be moved when I read it, to tears if the year has that in it. Stay with what happened, leave out the names of employers, clients and other people, and don't guess at my name. Plain prose, no headings or lists. ` + languageRule(cfg)
}

var headingLine = regexp.MustCompile(`(?m)^#{1,6} .*\n*`)

// letterCmds are the model commands tried for the letter, strongest first. A
// letter is as good as its writer and is written a few times a year, so it
// gets the best model there is; not every plan has each, so the next one is
// tried. A command the user chose for reviews themselves is the only one used.
func letterCmds(cfg Config) []string {
	if cfg.ReviewCmd != defaultReviewCmd {
		return []string{cfg.ReviewCmd}
	}
	with := func(model string) string {
		// Given time to think it through first, the same model writes a far better letter.
		return strings.Replace(defaultReviewCmd, "--model sonnet", "--model "+model+" --effort high", 1)
	}
	return []string{with("fable"), with("opus"), defaultReviewCmd}
}

func writeAsLetter(cfg Config, prompt string) (text string, err error) {
	// Which model is the strongest is known where the models are.
	if cfg.Role == "hub" && cfg.SummarizerDevice != "" {
		return modelOnDevice(cfg, prompt, writeLetter)
	}
	return letterHere(cfg, prompt)
}

// letterHere writes the letter with this machine's own commands.
func letterHere(cfg Config, prompt string) (text string, err error) {
	for _, c := range letterCmds(cfg) {
		with := cfg
		with.ReviewCmd = c
		if text, err = reviewHere(with, prompt); err == nil {
			return text, nil
		}
	}
	return "", err
}

// buildLetter writes a year's letter. An existing one is kept unless force. The
// user's own note, if there is one, is what it is built around.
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
	text, err := writeAsLetter(cfg, letterPrompt(cfg, p, moments, material, yearLog(cfg, p, 140000), letterNote(p.Name)))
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
		Summary: "Print or write the letter about a year: a personal one, written freely from everything on record.",
		Discussion: "Besides the review, which is for looking things up. With no option the letter is printed. --write has the model write it, one call, " +
			"from moments computed from the records (first commits, the busiest day, the longest run) and the year's reviews; build the quarters first for the best result. " +
			"It is kept with the reports, on the hub. `daybook history letter:<year>` lists its versions.",
		Args: []Arg{{Name: "year", Summary: "2026, this-year or last-year."}},
		Opts: []Opt{{Name: "write", Summary: "Write it."}, {Name: "force", Summary: "With --write, replace the one there is."},
			{Name: "note", Value: "TEXT", Summary: "With --write, what you want in it that no record has. Kept for the next time; an empty one removes it."}},
		Examples: []string{"daybook summary letter 2026 --write", "daybook summary letter last-year"},
		Run: func(c *Ctx) (any, string, error) {
			cfg := loadConfig()
			p, err := parseYear(c.Arg(0))
			if err != nil {
				return nil, "", err
			}
			if cfg.joined() {
				// The letter and what it is written from are on the hub.
				var v letterView
				if c.Has("write") {
					args := map[string]any{"year": p.Name, "force": c.Has("force")}
					if c.Has("note") {
						args["note"] = c.Str("note")
					}
					if _, err := onHub("generate_letter", args, &v); err != nil {
						return nil, "", err
					}
					return map[string]any{"ok": true, "period": p.Name, "letter": v.Text}, v.Text, nil
				}
				if _, err := onHub("get_letter", map[string]any{"year": p.Name}, &v); err != nil {
					return nil, "", err
				}
				if !v.Exists {
					return nil, "", fail("daybook summary letter "+p.Name+" --write", "there is no letter for %s yet.", p.Name)
				}
				return map[string]any{"period": p.Name, "letter": v.Text, "moments": v.Moments}, v.Text, nil
			}
			if c.Has("write") {
				if err := requireHub(cfg); err != nil {
					return nil, "", err
				}
				if c.Has("note") {
					if err := saveLetterNote(p.Name, c.Str("note")); err != nil {
						return nil, "", err
					}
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
		sendJSON(w, 200, map[string]any{"exists": rerr == nil, "letter": string(raw), "moments": moments, "note": letterNote(p.Name)})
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
			Force bool    `json:"force"`
			Note  *string `json:"note"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err == nil && body.Note != nil {
			err = saveLetterNote(p.Name, *body.Note)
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
