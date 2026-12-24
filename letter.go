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
					log = append(log, entry{q.Time, "typed" + where + ": " + oneLine(q.Text, 140), true})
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

// A change in how someone talks and when they work is what they cannot see
// from inside the year. These are counted, so that the letter can rest on it.
var habitWords = []struct {
	name string
	re   *regexp.Regexp
}{
	{"say what they themselves think or feel (我觉得, I think)", regexp.MustCompile(`(?i)觉得|感觉|\bi (think|feel)\b`)},
	{"mention users or other people using it", regexp.MustCompile(`(?i)用户|别人|其他人|\busers?\b|other people`)},
	{"ask to commit, publish or release", regexp.MustCompile(`(?i)发布|发版|提交|推送|\b(publish|release|commit|push|ship)\b`)},
	{"thank or praise", regexp.MustCompile(`(?i)谢谢|很好|非常好|厉害|太好|喜欢|\b(thanks|thank you|great|love)\b`)},
	{"ask a question", regexp.MustCompile(`[?？]|吗|为什么`)},
}

// yearHabits compares the quarters: how the user talked, and when they worked.
func yearHabits(cfg Config, p Period) string {
	type quarter struct {
		typed, night, commits, weekend int
		words                          []int
	}
	var qs [4]quarter
	seen := map[string]bool{}
	for _, date := range listDays() {
		if date < p.From || date > p.To {
			continue
		}
		for _, b := range cfg.applyNames(readRecords(date, cfg.Host)) {
			for _, c := range b.Commits {
				if seen[c.Hash] || underAny(c.Repo, cfg.Exclude) {
					continue
				}
				seen[c.Hash] = true
				t := c.Time.In(time.Local)
				q := &qs[(t.Month()-1)/3]
				q.commits++
				if d := t.Weekday(); d == time.Saturday || d == time.Sunday {
					q.weekend++
				}
			}
			for _, x := range b.Sessions {
				if underAny(x.Cwd, cfg.Exclude) {
					continue
				}
				for _, l := range x.Prompts {
					t := l.Time.In(time.Local)
					q := &qs[(t.Month()-1)/3]
					if q.words == nil {
						q.words = make([]int, len(habitWords))
					}
					q.typed++
					if h := t.Hour(); h >= 21 || h < 4 {
						q.night++
					}
					for i, w := range habitWords {
						if w.re.MatchString(l.Text) {
							q.words[i]++
						}
					}
				}
			}
		}
	}
	var out strings.Builder
	for i, q := range qs {
		if q.typed >= 50 { // fewer say nothing about a habit
			fmt.Fprintf(&out, "- Q%d, of %d lines typed: %d between 21:00 and 04:00", i+1, q.typed, q.night)
			for k, w := range habitWords {
				fmt.Fprintf(&out, "; %d %s", q.words[k], w.name)
			}
			out.WriteString(".\n")
		}
		if q.commits >= 50 {
			fmt.Fprintf(&out, "- Q%d, of %d commits: %d on a weekend.\n", i+1, q.commits, q.weekend)
		}
	}
	return out.String()
}

func letterPrompt(cfg Config, p Period, moments []Moment, habits, material, log, note string) string {
	var facts strings.Builder
	for _, m := range moments {
		facts.WriteString("- " + m.sentence() + "\n")
	}
	when := "The year is over."
	if today := time.Now().Format(dateFmt); today <= p.To {
		when = "Today is " + today + "; the year is nearly but not quite over."
	}
	own := ""
	if note != "" {
		own = `
What the user told you themselves. It matters more than anything on record; build the letter around it:
"""
` + note + `
"""
`
	}
	return internalMarker + ` Write a letter to the user about their year ` + p.Name + `. ` + when + ` You have read everything on record below. Now tell them what you see.

The reader lived this year. A list of what they did is worthless to them: they know. The letter is worth reading only if it tells them something true about themselves that they had not put into words. So do not report; say what you think, warmly and straight, like a close friend who watched the whole year and is not afraid to have an opinion.

Before writing, work out for yourself (do not write this part down):
1. What is the one thing that really changed in this person between January and now? Not which project: how they work, what they care about, who they do it for. Compare the quarters below and read the "typed" lines side by side.
2. What are they unusually good at, or stubborn about, that shows again and again in unrelated projects?
3. What did it cost, or what do they keep doing that does not serve them? Things started in a burst and left, the same complaint coming back, what they put off.
4. What is the question this year leaves them with?

Then write:
- Open with the change, as a claim, in the first two sentences. No date, no scene-setting.
- Make the reader believe it: the before and the after, each with one concrete moment or their own words. If they changed or lost a job, moved or were ill, and wrote that down themselves, that is the hinge; say it plainly and say what you see on either side of it.
- Then what they are good at, said outright, with the proof from at least two different places. Real recognition, the kind that could only be about them.
- Then the uncomfortable one, honest and kind, also with proof.
- End with what you would want them to take into next year: one specific suggestion or question that follows from this letter and that they could act on. Then one last short sentence.

Rules:
- ` + languageRule(cfg) + ` Address the reader directly (你 in Chinese); you may say "I think" (我觉得).
- 700 to 1100 characters in Chinese, 450 to 700 words in other languages; six to nine short paragraphs of plain prose, no headings, lists, emoji, backticks or signature.
- Every claim about them needs something on record behind it, and the letter shows it. Interpreting is your job; inventing is not: no made-up events, scenes, conversations or reasons. When you read something into the facts, let it sound like your reading ("我猜", "看起来"), once or twice, not in every sentence.
- One idea per paragraph, with one or two details. Leave out every project and fact that does not serve an idea; most of the year will not be mentioned, and that is right.
- Quote two to four short sentences of theirs, exactly, from "typed" lines that are clearly their own words and not pasted. Choose the ones where a person can be heard, and use each to show something.
- Numbers only where the number itself is the surprise, three at most, said the way one would say it aloud ("五百句话里，只有六句").
- No sentence that would fit anybody ("you worked hard", "never gave up", "the best is yet to come"), no coaching tone, no "it was not X but Y", no glorifying of late nights.
- Everyday words: no library names, protocols, acronyms or version numbers. Projects by what they are, with the name only where it helps.
- Leave out names of clients, employers, colleagues and people, legal case content, security problems, and anything about immigration, taxes, money troubles or health unless the user's own note brings it up.
- Never speak about the letter, the records or these rules; say "you", not "the log shows".

The voice, from a letter to somebody else about other things:
"今年你最大的变化，是开始敢把东西给别人看了。
春天你写了三十几篇，全锁在一个叫「先放着」的文件夹里。朋友问起，你说「还不行，等我改完」。八月你把第一篇发出去，凌晨改了两个错字，然后又发了第二篇。
我觉得你一直低估了一件事：你很会听人说话。你最好的几篇，开头都是别人的一句抱怨。
但你也总在快写完的时候去开新的一篇。十一篇停在最后一段。那一段往往是你得说出自己怎么想的地方。"
` + own + `
How the year shifted, counted from the records:
` + habits + `
Facts, computed from the records (local time):
` + facts.String() + `
What the year was about:
` + material + `
The log. "commit" is a commit message; "typed" is what the user typed to a coding agent, sometimes with text pasted from elsewhere:
` + log
}

var headingLine = regexp.MustCompile(`(?m)^#{1,6} .*\n*`)

// letterCmd is the model for the letter. Seeing what changed in a person takes
// the strongest one, and it runs a few times a year; a command the user chose
// for reviews themselves is respected.
func letterCmd(cfg Config) string {
	if cfg.ReviewCmd == defaultReviewCmd {
		return strings.Replace(defaultReviewCmd, "--model sonnet", "--model opus", 1)
	}
	return cfg.ReviewCmd
}

func writeAsLetter(cfg Config, prompt string) (string, error) {
	strong := cfg
	strong.ReviewCmd = letterCmd(cfg)
	text, err := review(strong, prompt)
	if err != nil && strong.ReviewCmd != cfg.ReviewCmd {
		return review(cfg, prompt) // not every plan has the stronger model
	}
	return text, err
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
	text, err := writeAsLetter(cfg, letterPrompt(cfg, p, moments, yearHabits(cfg, p), material, yearLog(cfg, p, 140000), letterNote(p.Name)))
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
		Summary: "Print or write the letter about a year: what changed in you, what you are good at, and what to take along, with the proof.",
		Discussion: "Besides the review, which is for looking things up. With no option the letter is printed. --write has the model write it, one call, " +
			"from moments computed from the records (first commits, the busiest day, the longest run) and the year's reviews; build the quarters first for the best result. " +
			"It stays on this machine. `daybook history letter:<year>` lists its versions.",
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
