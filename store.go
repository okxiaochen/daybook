package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Layout under homeDir():
//
//	config.json
//	notes.jsonl                    notes written on this machine
//	todos.jsonl                    to-dos queued by a version before 0.1.26; a hub keeps them as notes
//	state.json                     when each remote was pulled, and which of those to-dos were kept
//	days/<date>/records/<host>.json   what each machine did that day
//	days/<date>/report.md             the report
//	days/<date>/build.json            what the report was built from

const dateFmt = "2006-01-02"

type Prompt struct {
	Time time.Time `json:"t"`
	Text string    `json:"text"`
}

// Session is one coding-agent conversation, reduced to what the user typed.
type Session struct {
	ID      string   `json:"id"`
	Project string   `json:"project"`
	Cwd     string   `json:"cwd"`
	Tool    string   `json:"tool,omitempty"`
	Branch  string   `json:"branch,omitempty"`
	Prompts []Prompt `json:"prompts"`
	// Files the assistant created or changed, relative to Cwd where possible.
	// Names only: they show that work happened even when nothing was committed.
	Files []string `json:"files,omitempty"`
	// Repo is set when the session ran outside any repository but its edits
	// landed in one: the work belongs to that repository.
	Repo string `json:"repo,omitempty"`
	// Loose is set when the session belongs to no repository (a home or
	// parent folder): it still feeds the report but is not a project.
	Loose bool `json:"loose,omitempty"`
}

// Run is one non-interactive coding-agent run: a task handed to an agent by a
// script or by another agent for the user, not typed into a session.
type Run struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"t"` // when the run started
	Project string    `json:"project,omitempty"`
	Tool    string    `json:"tool"`
	Title   string    `json:"title"` // the task it was given, cut like a prompt
}

// Extra is one item of a kind that needs no handling of its own: what a source
// command printed, from a tool Daybook does not read by itself, or a version
// tag. An item with a project is renamed and hidden along with it.
type Extra struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"t"`
	Kind    string    `json:"kind"`
	Project string    `json:"project,omitempty"`
	Text    string    `json:"text"`
}

// releaseKind is the kind of the version tags collectGit finds.
const releaseKind = "Releases (version tags created)"

type Commit struct {
	Project string    `json:"project"`
	Repo    string    `json:"repo"`
	Hash    string    `json:"hash"`
	Time    time.Time `json:"t"`
	Subject string    `json:"subject"`
}

type Note struct {
	ID   string    `json:"id"`
	Time time.Time `json:"t"`
	Date string    `json:"date,omitempty"` // set when the note is filed under a day other than the one it was written on
	Text string    `json:"text"`
	// Photos and files that belong to the note. They stay on the machine
	// the note was written on.
	Files []AttachmentRef `json:"files,omitempty"`
}

type Todo struct {
	ID   string    `json:"id"`
	Time time.Time `json:"t"`
	Text string    `json:"text"`
}

type Event struct {
	Title  string    `json:"title"`
	Start  time.Time `json:"start"`
	End    time.Time `json:"end"`
	AllDay bool      `json:"allDay,omitempty"`
}

type Task struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Project     string    `json:"project,omitempty"`
	CompletedAt time.Time `json:"completedAt"`
	Minutes     int       `json:"trackedMinutes,omitempty"`
}

// SourceStatus says whether one source could be read, for doctor and the page.
type SourceStatus struct {
	State  string `json:"state"` // ok, skipped, error
	Detail string `json:"detail,omitempty"`
	Count  int    `json:"count"`
}

// Bundle is what one machine did in a period. A collector prints one for the
// hub; the hub cuts it into days and stores each as a record.
type Bundle struct {
	Host     string                  `json:"host"`
	Version  string                  `json:"version"`
	Date     string                  `json:"date,omitempty"`
	From     time.Time               `json:"from"`
	To       time.Time               `json:"to"`
	Sessions []Session               `json:"sessions,omitempty"`
	Runs     []Run                   `json:"runs,omitempty"`
	Extras   []Extra                 `json:"extras,omitempty"`
	Commits  []Commit                `json:"commits,omitempty"`
	Notes    []Note                  `json:"notes,omitempty"`
	Todos    []Todo                  `json:"todos,omitempty"`
	Events   []Event                 `json:"events,omitempty"`
	Tasks    []Task                  `json:"tasks,omitempty"`
	Sources  map[string]SourceStatus `json:"sources,omitempty"`
}

func (b *Bundle) empty() bool {
	return len(b.Sessions)+len(b.Runs)+len(b.Extras)+len(b.Commits)+len(b.Notes)+len(b.Events)+len(b.Tasks) == 0
}

func dayDir(date string) string     { return filepath.Join(homeDir(), "days", date) }
func reportPath(date string) string { return filepath.Join(dayDir(date), "report.md") }
func buildPath(date string) string  { return filepath.Join(dayDir(date), "build.json") }
func recordPath(date, host string) string {
	return filepath.Join(dayDir(date), "records", safeName(host)+".json")
}

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r == 0 {
			return '-'
		}
		return r
	}, s)
	if s == "" || s == "." || s == ".." {
		return "unknown"
	}
	return s
}

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// dayWindow is the local-time start and end of a date.
func dayWindow(date string) (time.Time, time.Time, error) {
	t, err := time.ParseInLocation(dateFmt, date, time.Local)
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	return t, t.AddDate(0, 0, 1), nil
}

// parseDate accepts YYYY-MM-DD, today and yesterday; empty means today.
func parseDate(s string) (string, error) {
	now := time.Now()
	switch strings.ToLower(s) {
	case "", "today":
		return now.Format(dateFmt), nil
	case "yesterday":
		return now.AddDate(0, 0, -1).Format(dateFmt), nil
	}
	if _, err := time.ParseInLocation(dateFmt, s, time.Local); err != nil {
		return "", usageErr("a day is written YYYY-MM-DD; the words today and yesterday work too", "%q is not a date.", s)
	}
	return s, nil
}

func datesBetween(from, to string) []string {
	a, _ := time.ParseInLocation(dateFmt, from, time.Local)
	b, _ := time.ParseInLocation(dateFmt, to, time.Local)
	var out []string
	for d := a; !d.After(b) && len(out) < 400; d = d.AddDate(0, 0, 1) {
		out = append(out, d.Format(dateFmt))
	}
	return out
}

func appendJSONL(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

func readJSONL[T any](path string) []T {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []T
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var v T
		if json.Unmarshal(sc.Bytes(), &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func notesPath() string { return filepath.Join(homeDir(), "notes.jsonl") }
func todosPath() string { return filepath.Join(homeDir(), "todos.jsonl") }

// noteDate is the day a note belongs to, as the hub sees it.
func noteDate(n Note) string {
	if n.Date != "" {
		return n.Date
	}
	return n.Time.In(time.Local).Format(dateFmt)
}

// splitDay keeps the part of a bundle that falls on one local day.
func splitDay(b Bundle, date string) Bundle {
	from, to, _ := dayWindow(date)
	in := func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	out := Bundle{Host: b.Host, Version: b.Version, Date: date, From: from, To: to, Sources: b.Sources}
	for _, s := range b.Sessions {
		kept := s
		kept.Prompts = nil
		for _, p := range s.Prompts {
			if in(p.Time) {
				kept.Prompts = append(kept.Prompts, p)
			}
		}
		if len(kept.Prompts) > 0 {
			out.Sessions = append(out.Sessions, kept)
		}
	}
	for _, r := range b.Runs {
		if in(r.Time) {
			out.Runs = append(out.Runs, r)
		}
	}
	for _, x := range b.Extras {
		if in(x.Time) {
			out.Extras = append(out.Extras, x)
		}
	}
	for _, c := range b.Commits {
		if in(c.Time) {
			out.Commits = append(out.Commits, c)
		}
	}
	for _, n := range b.Notes {
		if noteDate(n) == date {
			out.Notes = append(out.Notes, n)
		}
	}
	for _, e := range b.Events {
		if e.Start.Before(to) && e.End.After(from) {
			out.Events = append(out.Events, e)
		}
	}
	for _, t := range b.Tasks {
		if in(t.CompletedAt) {
			out.Tasks = append(out.Tasks, t)
		}
	}
	return out
}

func writeRecord(b Bundle) error { return writeJSON(recordPath(b.Date, b.Host), b) }

// readRecords returns every machine's record for a day, this machine first.
func readRecords(date, self string) []Bundle {
	files, _ := filepath.Glob(filepath.Join(dayDir(date), "records", "*.json"))
	var out []Bundle
	for _, f := range files {
		var b Bundle
		if raw, err := os.ReadFile(f); err == nil && json.Unmarshal(raw, &b) == nil {
			out = append(out, b)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].Host == self) != (out[j].Host == self) {
			return out[i].Host == self
		}
		return out[i].Host < out[j].Host
	})
	return out
}

// listDays returns every date that has a folder, newest first.
func listDays() []string {
	entries, _ := os.ReadDir(filepath.Join(homeDir(), "days"))
	var out []string
	for _, e := range entries {
		if _, err := time.Parse(dateFmt, e.Name()); err == nil && e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

// lockFile waits until no other Daybook process holds the named lock, and
// takes it. The system drops it if the process dies.
func lockFile(name string) (release func(), err error) {
	path := filepath.Join(homeDir(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// ---- whose files these are ----
//
// Daybook runs as one account. A file left in its folder by another (a
// command run with sudo, or as root in a container) is one the page can read
// but no longer add to, and nothing says so: the audit log just stops.

// ownerOf is the account a path belongs to.
func ownerOf(path string) (int, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return int(st.Uid), true
}

// accountName is an account's name, or its number when it has none here.
func accountName(uid int) string {
	id := strconv.Itoa(uid)
	if u, err := user.LookupId(id); err == nil && u.Username != "" {
		return u.Username
	}
	return id
}

// rootInAnothersFolder refuses root in a folder that is somebody's: what it
// wrote there would be root's. Root in root's own folder is left alone.
func rootInAnothersFolder(euid int, dir string) error {
	if euid != 0 {
		return nil
	}
	uid, ok := ownerOf(dir)
	if !ok || uid == 0 {
		return nil
	}
	name := accountName(uid)
	return fail("run it as "+name+": `sudo -u "+name+" daybook …`, or `docker exec -u "+name+" …` in a container",
		"%s belongs to %s and this is root: what a command wrote there as root, the page could not add to afterwards.", dir, name)
}

// strangersIn lists what under dir belongs to an account other than uid, at
// most max of them, as paths inside dir.
func strangersIn(dir string, uid, max int) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != uid {
			if rel, err := filepath.Rel(dir, p); err == nil {
				p = rel
			}
			out = append(out, p)
			if len(out) >= max {
				return filepath.SkipAll
			}
		}
		return nil
	})
	return out
}
