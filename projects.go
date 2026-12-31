package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// A project is a repository the user worked in. Its name comes from the
// collected records, never from report text, so a heading the model invented
// does not become a project.
//
// Two things are kept per project: a timeline, read out of the daily reports
// at no cost, and a roadmap, which is the user's own Markdown file. A model
// can draft the roadmap on request, but only the user saves it.

// ProjectSummary is one row of the project list.
type ProjectSummary struct {
	Name       string `json:"name"`
	Days       int    `json:"days"`
	First      string `json:"first"`
	Last       string `json:"last"`
	Prompts    int    `json:"prompts"`
	Commits    int    `json:"commits"`
	HasRoadmap bool   `json:"hasRoadmap"`
}

// ProjectDay is what happened in a project on one day.
type ProjectDay struct {
	Date    string   `json:"date"`
	Prompts int      `json:"prompts"`
	Commits int      `json:"commits"`
	Lines   []string `json:"lines"` // the report's bullets for this project, as written
	// Raw is what the records hold for the day, shown when the report has
	// nothing under this project: the user's prompts and commit subjects.
	Raw []string `json:"raw"`
}

// ProjectPath is where a project lives on one machine.
type ProjectPath struct {
	Host  string `json:"host"`
	Path  string `json:"path"`
	Local bool   `json:"local"` // on this machine, so it can be shown in Finder
}

// ProjectDetail is everything the project page shows.
type ProjectDetail struct {
	ProjectSummary
	Paths    []ProjectPath `json:"paths"`
	Roadmap  string        `json:"roadmap"`
	Timeline []ProjectDay  `json:"timeline"` // newest first
}

func roadmapPath(name string) string {
	return filepath.Join(homeDir(), "projects", safeName(name), "roadmap.md")
}

// projectStats counts activity per project per day across all records.
func projectStats(cfg Config) map[string]map[string]*ProjectDay {
	out := map[string]map[string]*ProjectDay{}
	touch := func(project, date string) *ProjectDay {
		if out[project] == nil {
			out[project] = map[string]*ProjectDay{}
		}
		if out[project][date] == nil {
			out[project][date] = &ProjectDay{Date: date, Lines: []string{}, Raw: []string{}}
		}
		return out[project][date]
	}
	for _, date := range listDays() {
		for _, r := range readRecords(date, cfg.Host) {
			for _, s := range r.Sessions {
				name, ok := cfg.sessionProject(s, r.Host)
				if !ok {
					continue
				}
				d := touch(name, date)
				d.Prompts += len(s.Prompts)
				for _, p := range s.Prompts {
					d.Raw = append(d.Raw, oneLine(p.Text, 160))
				}
			}
			for _, c := range r.Commits {
				name, ok := cfg.projectName(c.Project)
				if !ok {
					continue
				}
				d := touch(name, date)
				d.Commits++
				d.Raw = append(d.Raw, "commit: "+oneLine(c.Subject, 160))
			}
		}
	}
	return out
}

func listProjects(cfg Config) []ProjectSummary {
	out := []ProjectSummary{}
	for name, days := range projectStats(cfg) {
		p := ProjectSummary{Name: name, Days: len(days), HasRoadmap: fileExists(roadmapPath(name))}
		for date, d := range days {
			p.Prompts += d.Prompts
			p.Commits += d.Commits
			if p.First == "" || date < p.First {
				p.First = date
			}
			if date > p.Last {
				p.Last = date
			}
		}
		out = append(out, p)
	}
	// Most recently active first; among those, the busiest.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Last != out[j].Last {
			return out[i].Last > out[j].Last
		}
		return out[i].Prompts+out[i].Commits > out[j].Prompts+out[j].Commits
	})
	return out
}

// projectName applies the user's corrections to a collected name. The second
// result is false for a project the user stopped counting.
func (c Config) projectName(name string) (string, bool) {
	for i := 0; i < 5; i++ { // a short chain of renames, never a loop
		to, ok := c.ProjectNames[name]
		if !ok {
			break
		}
		if to == "-" {
			return name, false
		}
		name = to
	}
	return name, true
}

// sessionProject is the project a recorded session counts toward. Sessions
// in no repository and in scratch folders are not projects; records written
// before that was marked are checked against this machine's folders.
func (c Config) sessionProject(s Session, host string) (string, bool) {
	if s.Loose || inTempDir(s.Cwd) || underAny(s.Cwd, c.Exclude) {
		return "", false
	}
	if s.Repo == "" && host == c.Host && fileExists(s.Cwd) && repoOf(s.Cwd).Root == "" {
		return "", false
	}
	return c.projectName(s.Project)
}

// applyNames renames and drops sessions and commits as the user corrected
// them, so a rebuilt report uses the new names and leaves hidden work out.
func (c Config) applyNames(records []Bundle) []Bundle {
	if len(c.ProjectNames) == 0 {
		return records
	}
	for i := range records {
		r := &records[i]
		var ss []Session
		for _, s := range r.Sessions {
			if name, ok := c.projectName(s.Project); ok {
				s.Project = name
				ss = append(ss, s)
			}
		}
		var cs []Commit
		for _, cm := range r.Commits {
			if name, ok := c.projectName(cm.Project); ok {
				cm.Project = name
				cs = append(cs, cm)
			}
		}
		var xs []Extra
		for _, x := range r.Extras {
			if x.Project != "" {
				name, ok := c.projectName(x.Project)
				if !ok {
					continue
				}
				x.Project = name
			}
			xs = append(xs, x)
		}
		r.Sessions, r.Commits, r.Extras = ss, cs, xs
	}
	return records
}

// looseProject is the name time is filed under when a session belongs to
// no repository; the page shows it translated.
const looseProject = "(no project)"

// effortName is what a session's time counts toward: its project, or
// looseProject for work outside any repository. Hidden, excluded and
// scratch sessions are not counted.
func (c Config) effortName(s Session, host string) (string, bool) {
	if inTempDir(s.Cwd) || underAny(s.Cwd, c.Exclude) {
		return "", false
	}
	if n, ok := c.sessionProject(s, host); ok {
		return n, true
	}
	if _, keep := c.projectName(s.Project); !keep {
		return "", false
	}
	return looseProject, true
}

// projectPaths lists the folders a project was worked in, per machine:
// the repository root where it can be resolved here, else the folder the
// session ran in.
func projectPaths(cfg Config, name string, dates []string) []ProjectPath {
	seen := map[string]bool{}
	out := []ProjectPath{}
	add := func(host, path string) {
		if path == "" || seen[host+"\x00"+path] {
			return
		}
		seen[host+"\x00"+path] = true
		local := host == cfg.Host
		out = append(out, ProjectPath{Host: host, Path: path, Local: local && fileExists(path)})
	}
	for _, date := range dates {
		for _, r := range readRecords(date, cfg.Host) {
			for _, s := range r.Sessions {
				if n, ok := cfg.sessionProject(s, r.Host); !ok || n != name {
					continue
				}
				p := s.Repo
				if p == "" {
					p = s.Cwd
					if r.Host == cfg.Host {
						if root := repoOf(s.Cwd).Root; root != "" {
							p = root
						}
					}
				}
				add(r.Host, p)
			}
			for _, cm := range r.Commits {
				if n, ok := cfg.projectName(cm.Project); ok && n == name {
					add(r.Host, cm.Repo)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Local != out[j].Local {
			return out[i].Local
		}
		return out[i].Host+out[i].Path < out[j].Host+out[j].Path
	})
	return out
}

// oldNames lists name and the names renamed to it, so report headings
// written before a rename still match.
func (c Config) oldNames(name string) []string {
	out := []string{name}
	for from := range c.ProjectNames {
		if n, ok := c.projectName(from); ok && n == name && from != name {
			out = append(out, from)
		}
	}
	return out
}

// bracketedHeading is a heading with a few words in brackets at its end:
// "个人主页（my-site）", "my-site (personal site)".
var bracketedHeading = regexp.MustCompile(`^(.+?)\s*[（(]([^（()）]+)[)）]$`)

// headingIs reports whether a report's heading names the project. The
// heading is a model's text: asked for the name alone, it sometimes explains
// the project next to it, in brackets, and the name is then either part.
// "name @host" is the same project on another machine. The page reads a
// heading the same way (headingProject in web/index.html).
func headingIs(heading, name string) bool {
	heading, _, _ = strings.Cut(heading, " @")
	heading = strings.TrimSpace(heading)
	if strings.EqualFold(heading, name) {
		return true
	}
	m := bracketedHeading.FindStringSubmatch(heading)
	return m != nil && (strings.EqualFold(strings.TrimSpace(m[1]), name) || strings.EqualFold(strings.TrimSpace(m[2]), name))
}

// projectLines returns what a report says under a project's headings.
func projectLines(report string, names ...string) []string {
	lines := []string{}
	inside := false
	for _, line := range strings.Split(report, "\n") {
		if strings.HasPrefix(line, "#") {
			heading := strings.TrimSpace(strings.TrimLeft(line, "#"))
			inside = false
			for _, name := range names {
				if strings.HasPrefix(line, "### ") && headingIs(heading, name) {
					inside = true
				}
			}
			continue
		}
		if inside && strings.TrimSpace(line) != "" && strings.TrimSpace(line) != openMarker {
			lines = append(lines, strings.TrimRight(line, " "))
		}
	}
	return lines
}

func projectDetail(cfg Config, name string) (ProjectDetail, bool) {
	days := projectStats(cfg)[name]
	if days == nil {
		return ProjectDetail{}, false
	}
	d := ProjectDetail{}
	for _, p := range listProjects(cfg) {
		if p.Name == name {
			d.ProjectSummary = p
		}
	}
	if raw, err := os.ReadFile(roadmapPath(name)); err == nil {
		d.Roadmap = string(raw)
	}
	for date, day := range days {
		if raw, err := os.ReadFile(reportPath(date)); err == nil {
			day.Lines = projectLines(string(raw), cfg.oldNames(name)...)
		}
		// The report is the real content; the raw list is a fallback for
		// days it skipped this project, kept short.
		if len(day.Lines) > 0 {
			day.Raw = []string{}
		} else if len(day.Raw) > 20 {
			day.Raw = day.Raw[:20]
		}
		d.Timeline = append(d.Timeline, *day)
	}
	sort.Slice(d.Timeline, func(i, j int) bool { return d.Timeline[i].Date > d.Timeline[j].Date })
	var dates []string
	for _, day := range d.Timeline {
		dates = append(dates, day.Date)
	}
	d.Paths = projectPaths(cfg, name, dates)
	return d, true
}

// oneLine flattens text to one line of at most n runes.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// renameProject records old -> to. Renaming onto an existing project merges
// the two. Reports keep their headings; the page matches both names.
func renameProject(cfg Config, old, to string) error {
	to = strings.TrimSpace(to)
	if to == "" || to == "-" || strings.ContainsAny(to, "/\\\n") {
		return fail("daybook project rename <name> <new name>", "the new name must be a plain name, without slashes.")
	}
	if _, ok := projectStats(cfg)[old]; !ok {
		return noProject(old)
	}
	if cfg.ProjectNames == nil {
		cfg.ProjectNames = map[string]string{}
	}
	delete(cfg.ProjectNames, to) // renaming back undoes an earlier rename
	for from, n := range cfg.ProjectNames {
		if n == old { // anything renamed to old follows it
			cfg.ProjectNames[from] = to
		}
	}
	if old != to {
		cfg.ProjectNames[old] = to
	}
	return saveConfig(cfg)
}

// hideProject stops counting a project, or with undo counts it again.
func hideProject(cfg Config, name string, undo bool) error {
	if undo {
		if cfg.ProjectNames[name] != "-" {
			return fail("daybook project hide <name>", "%q is not hidden.", name)
		}
		delete(cfg.ProjectNames, name)
		return saveConfig(cfg)
	}
	if _, ok := projectStats(cfg)[name]; !ok {
		return noProject(name)
	}
	if cfg.ProjectNames == nil {
		cfg.ProjectNames = map[string]string{}
	}
	for _, from := range cfg.oldNames(name) {
		cfg.ProjectNames[from] = "-"
	}
	return saveConfig(cfg)
}

func noProject(name string) error {
	return fail("daybook project list", "there is no project called %q.", name)
}

func saveRoadmap(cfg Config, name, text, by, action string) error {
	if _, ok := projectDetail(cfg, name); !ok {
		return noProject(name)
	}
	if strings.TrimSpace(text) == "" {
		return removeTracked(roadmapPath(name), by)
	}
	return saveTracked(roadmapPath(name), strings.TrimSpace(text)+"\n", by, action, "")
}

// draftRoadmap asks the model for an updated roadmap from the project's
// history and the roadmap as it stands. One model call, made only on request.
// The result is returned, not saved: the roadmap is the user's document.
func draftRoadmap(cfg Config, name string) (string, error) {
	d, ok := projectDetail(cfg, name)
	if !ok {
		return "", noProject(name)
	}
	var hist strings.Builder
	days := 0
	for _, day := range d.Timeline { // newest first
		if len(day.Lines) == 0 {
			continue
		}
		if days++; days > 60 {
			break
		}
		hist.WriteString("\n" + day.Date + "\n" + strings.Join(day.Lines, "\n") + "\n")
	}
	if days == 0 {
		return "", fail("daybook build --from "+d.First+" --to "+d.Last,
			"no report mentions %s yet, so there is nothing to draft a roadmap from.", name)
	}
	history := hist.String()
	if r := []rune(history); cfg.MaxInputChars > 0 && len(r) > cfg.MaxInputChars {
		history = string(r[:cfg.MaxInputChars])
	}
	current := strings.TrimSpace(d.Roadmap)
	if current == "" {
		current = "(none yet)"
	}
	prompt := internalMarker + ` Update the roadmap of the project "` + name + `" from its work history.

Rules:
- Output only the roadmap in Markdown. No preamble, no closing remarks, no top-level title.
- ` + languageRule(cfg) + ` Section headings too.
- Exactly three level-2 sections, in this order, with headings that mean:
  1. "Next": what is planned or was put off. Keep every item the current roadmap plans, in the user's wording, unless the history shows it was finished. Add items the history explicitly defers. Never invent plans.
  2. "In progress": work the most recent days show as started and not finished.
  3. "Done": milestones, newest first, each with the date it was reached. Merge related bullets into one milestone; this is not a changelog.
- One line per item. Leave a section empty rather than padding it.
- Never invent work, dates or outcomes the history does not support.

Current roadmap:

` + current + `

Work history, newest day first:
` + history
	return review(cfg, prompt)
}

func projectFixCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"project", "rename"},
			Summary: "Give a project another name, or merge it into an existing project.",
			Discussion: "The new name is used everywhere from now on: the project list, timelines, time per project and reports built from now. " +
				"Reports already written keep their headings; the project page still finds them. Renaming back to the old name undoes it.",
			Args:     []Arg{{Name: "name", Summary: "Current name."}, {Name: "new", Summary: "New name, or the name of a project to merge into."}},
			Examples: []string{"daybook project rename proj-main paseo"},
			Run: func(c *Ctx) (any, string, error) {
				if handled, err := onHub("rename_project", map[string]any{"name": c.Arg(0), "new_name": c.Arg(1)}, nil); err != nil {
					return nil, "", err
				} else if !handled {
					if err := renameProject(loadConfig(), c.Arg(0), c.Arg(1)); err != nil {
						return nil, "", err
					}
				}
				return map[string]any{"ok": true, "from": c.Arg(0), "to": c.Arg(1)}, fmt.Sprintf("%s is now %s.", c.Arg(0), c.Arg(1)), nil
			},
		},
		{
			Path:       []string{"project", "hide"},
			Summary:    "Stop counting a project: tests, scratch repositories, anything that is not work.",
			Discussion: "A hidden project leaves the project list, the time figures and reports built from now; its records are kept. --undo counts it again.",
			Args:       []Arg{{Name: "name", Summary: "Project name."}},
			Opts:       []Opt{{Name: "undo", Summary: "Count the project again."}},
			Examples:   []string{"daybook project hide notes-empty", "daybook project hide notes-empty --undo"},
			Run: func(c *Ctx) (any, string, error) {
				undo := c.Has("undo")
				if handled, err := onHub("hide_project", map[string]any{"name": c.Arg(0), "undo": undo}, nil); err != nil {
					return nil, "", err
				} else if !handled {
					if err := hideProject(loadConfig(), c.Arg(0), undo); err != nil {
						return nil, "", err
					}
				}
				msg := c.Arg(0) + " is hidden. `daybook project hide " + c.Arg(0) + " --undo` brings it back."
				if undo {
					msg = c.Arg(0) + " is counted again."
				}
				return map[string]any{"ok": true, "project": c.Arg(0), "hidden": !undo}, msg, nil
			},
		},
	}
}
