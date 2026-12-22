package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Collection never calls a model. It reads what is already on disk and keeps
// only the small part worth summarising.

// runTool runs an external command with a timeout and returns its stdout.
func runTool(timeout time.Duration, stdin []byte, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return out.Bytes(), fmt.Errorf("%s timed out after %s", filepath.Base(name), timeout)
		}
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 300 {
			msg = msg[:300]
		}
		return out.Bytes(), fmt.Errorf("%s: %v: %s", filepath.Base(name), err, msg)
	}
	return out.Bytes(), nil
}

// ---- Claude Code sessions ----

func claudeDir(cfg Config) string {
	if cfg.ClaudeDir != "" {
		return expandPath(cfg.ClaudeDir)
	}
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		return v
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".claude")
}

// internalMarker opens every prompt Daybook itself sends to a model, so its
// own summarising never shows up as work in the next report.
const internalMarker = "[daybook]"

var (
	reminderRe = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	spaceRe    = regexp.MustCompile(`\s+`)
	// Records that look like user turns but were not typed by the user.
	machinePrefixes = []string{
		"<command-name>", "<command-message>", "<local-command", "<task-notification",
		"<bash-", "<user-memory-input>", "Caveat: The messages below", "[Request interrupted",
		"This session is being continued from a previous conversation", internalMarker,
	}
)

// cleanPrompt reduces a user turn to the text the user typed, or "" when the
// turn was produced by the harness.
func cleanPrompt(s string, limit int) string {
	s = strings.TrimSpace(reminderRe.ReplaceAllString(s, ""))
	for _, p := range machinePrefixes {
		if strings.HasPrefix(s, p) {
			return ""
		}
	}
	s = spaceRe.ReplaceAllString(s, " ")
	if r := []rune(s); limit > 0 && len(r) > limit {
		s = string(r[:limit]) + "…"
	}
	return s
}

// userText pulls the typed text out of a message's content, which is either
// a string or a list of blocks. Tool results are blocks too and are skipped.
func userText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

var userTypeMarks = [][]byte{[]byte(`"type":"user"`), []byte(`"type": "user"`)}

var (
	assistantMark = []byte(`"type":"assistant"`)
	toolUseMark   = []byte(`"tool_use"`)
	editTools     = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}
)

// maxFiles bounds how many changed files are kept per session.
const maxFiles = 60

// editedFiles returns the files an assistant turn wrote to, if the turn
// falls inside [from, to).
func editedFiles(line []byte, from, to time.Time) []string {
	var rec struct {
		Type        string `json:"type"`
		Timestamp   string `json:"timestamp"`
		IsSidechain bool   `json:"isSidechain"`
		Message     struct {
			Content []struct {
				Type  string `json:"type"`
				Name  string `json:"name"`
				Input struct {
					FilePath     string `json:"file_path"`
					NotebookPath string `json:"notebook_path"`
				} `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "assistant" || rec.IsSidechain {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if err != nil || t.Before(from) || !t.Before(to) {
		return nil
	}
	var out []string
	for _, c := range rec.Message.Content {
		if c.Type != "tool_use" || !editTools[c.Name] {
			continue
		}
		if p := c.Input.FilePath + c.Input.NotebookPath; p != "" {
			out = append(out, p)
		}
	}
	return out
}

// readSession extracts the user's prompts inside [from, to) from one session
// file. The format is internal to Claude Code, so anything unexpected is
// skipped rather than treated as an error.
func readSession(path string, from, to time.Time, limit int) Session {
	s := Session{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl")}
	f, err := os.Open(path)
	if err != nil {
		return s
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 256*1024)
	where := map[string]int{}
	var files []string
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && (bytes.Contains(line, userTypeMarks[0]) || bytes.Contains(line, userTypeMarks[1])) {
			var rec struct {
				Type        string `json:"type"`
				Timestamp   string `json:"timestamp"`
				Cwd         string `json:"cwd"`
				GitBranch   string `json:"gitBranch"`
				IsSidechain bool   `json:"isSidechain"`
				IsMeta      bool   `json:"isMeta"`
				IsSummary   bool   `json:"isCompactSummary"`
				Hidden      bool   `json:"isVisibleInTranscriptOnly"`
				Message     struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "user" && !rec.IsSidechain && !rec.IsMeta && !rec.IsSummary && !rec.Hidden {
				t, terr := time.Parse(time.RFC3339Nano, rec.Timestamp)
				if terr == nil && !t.Before(from) && t.Before(to) {
					if text := cleanPrompt(userText(rec.Message.Content), limit); text != "" {
						s.Prompts = append(s.Prompts, Prompt{Time: t, Text: text})
						// A session can move between directories; it is filed
						// under the one most of its prompts were typed in.
						if rec.Cwd != "" {
							where[rec.Cwd]++
							if where[rec.Cwd] > where[s.Cwd] {
								s.Cwd, s.Branch = rec.Cwd, rec.GitBranch
							}
						}
					}
				}
			}
		}
		if len(line) > 0 && bytes.Contains(line, assistantMark) && bytes.Contains(line, toolUseMark) {
			for _, p := range editedFiles(line, from, to) {
				if !contains(files, p) && len(files) < maxFiles {
					files = append(files, p)
				}
			}
		}
		if err != nil {
			break
		}
	}
	for _, p := range files {
		if rel, err := filepath.Rel(s.Cwd, p); err == nil && s.Cwd != "" && !strings.HasPrefix(rel, "..") {
			p = rel
		}
		s.Files = append(s.Files, p)
	}
	return s
}

// inTempDir reports a folder that is scratch space: test runs and one-off
// sessions there are not work worth a report.
func inTempDir(path string) bool {
	return underAny(path, []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders", os.TempDir()})
}

func underAny(path string, roots []string) bool {
	for _, r := range roots {
		r = expandPath(r)
		if path == r || strings.HasPrefix(path, strings.TrimSuffix(r, "/")+"/") {
			return true
		}
	}
	return false
}

func collectClaude(cfg Config, from, to time.Time) ([]Session, SourceStatus) {
	if cfg.disabled("claude") {
		return nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	root := filepath.Join(claudeDir(cfg), "projects")
	if !fileExists(root) {
		return nil, SourceStatus{State: "skipped", Detail: "no Claude Code sessions at " + root}
	}
	files, _ := filepath.Glob(filepath.Join(root, "*", "*.jsonl"))
	var out []Session
	for _, f := range files {
		st, err := os.Stat(f)
		// A file last written before the window cannot hold anything in it.
		if err != nil || st.ModTime().Before(from) {
			continue
		}
		s := readSession(f, from, to, cfg.PromptChars)
		if len(s.Prompts) == 0 || s.Cwd == homeDir() || underAny(s.Cwd, cfg.Exclude) || inTempDir(s.Cwd) {
			continue
		}
		s.Project = repoOf(s.Cwd).Project
		if repoOf(s.Cwd).Root == "" {
			if r, ok := repoOfFiles(s); ok {
				s.Project, s.Repo = r.Project, r.Root
			} else {
				s.Loose = true
			}
		}
		name, keep := cfg.projectName(s.Project)
		if !keep {
			continue
		}
		s.Project = name
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Prompts[0].Time.Before(out[j].Prompts[0].Time) })
	return out, SourceStatus{State: "ok", Count: len(out)}
}

// ---- agent memory ----

func memoryDirs(cfg Config) []string {
	matches, _ := filepath.Glob(filepath.Join(claudeDir(cfg), "projects", "*", "memory"))
	all := append(matches, cfg.MemoryDirs...)
	var out []string
	for _, dir := range all {
		dir = filepath.Clean(expandPath(dir))
		if underAny(dir, cfg.Exclude) {
			continue
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			continue
		}
		out = append(out, dir)
	}
	return out
}

func tildePath(path string) string {
	home, _ := os.UserHomeDir()
	rel, _ := filepath.Rel(home, path)
	if !strings.HasPrefix(rel, "..") {
		return filepath.Join("~", rel)
	}
	return path
}

func memoTitle(raw string) string {
	lines := strings.Split(raw, "\n")
	body := lines
	var description, name string
	if strings.TrimSpace(lines[0]) == "---" {
		for i, line := range lines[1:] {
			if strings.TrimSpace(line) == "---" {
				body = lines[i+2:]
				break
			}
			key, value, _ := strings.Cut(line, ":")
			value = strings.TrimSpace(value)
			if len(value) > 1 && value[0] == value[len(value)-1] && (value[0] == '"' || value[0] == '\'') {
				value = strings.TrimSpace(value[1 : len(value)-1])
			}
			switch strings.TrimSpace(key) {
			case "description":
				description = value
			case "name":
				name = value
			}
		}
	}
	title := description
	if title == "" {
		title = name
	}
	if title == "" {
		for _, line := range body {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") {
				title = strings.TrimSpace(strings.TrimLeft(line, "#"))
				break
			}
		}
	}
	if title == "" {
		for _, line := range body {
			if line = strings.TrimSpace(line); line != "" {
				title = line
				break
			}
		}
	}
	return cut(spaceRe.ReplaceAllString(strings.TrimSpace(title), " "), 200)
}

func readMemoTitle(path string) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4*1024))
	if err != nil {
		return "", false
	}
	return memoTitle(string(raw)), true
}

func collectMemory(cfg Config, from, to time.Time) ([]Memo, SourceStatus) {
	if cfg.disabled("memory") {
		return nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	dirs := memoryDirs(cfg)
	if len(dirs) == 0 {
		return nil, SourceStatus{State: "skipped", Detail: "no agent memory folders found"}
	}
	var out []Memo
	for _, root := range dirs {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if strings.HasPrefix(d.Name(), ".") {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Name() == "MEMORY.md" || !strings.HasSuffix(d.Name(), ".md") {
				return nil
			}
			st, err := d.Info()
			if err != nil || st.ModTime().Before(from) || !st.ModTime().Before(to) {
				return nil
			}
			title, ok := readMemoTitle(path)
			if !ok {
				return nil
			}
			out = append(out, Memo{Time: st.ModTime(), Path: tildePath(path), Title: title})
			return nil
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, SourceStatus{State: "ok", Count: len(out)}
}

// ---- git ----

type repoInfo struct {
	Root    string // working tree
	Common  string // shared .git directory; the same for every worktree of a repo
	Project string
}

// The web server looks repositories up from many requests at once.
var (
	repoCache   = map[string]repoInfo{}
	repoCacheMu sync.Mutex
)

// repoOf resolves a directory to its repository. A worktree is named after
// the repository it belongs to, not after its own folder.
func repoOf(dir string) repoInfo {
	repoCacheMu.Lock()
	r, ok := repoCache[dir]
	repoCacheMu.Unlock()
	if ok {
		return r
	}
	info := repoInfo{Project: filepath.Base(dir)}
	if out, err := runTool(10*time.Second, nil, "git", "-C", dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--git-common-dir"); err == nil {
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		if len(lines) == 2 {
			info.Root, info.Common = lines[0], lines[1]
			info.Project = filepath.Base(info.Root)
			if filepath.Base(info.Common) == ".git" {
				info.Project = filepath.Base(filepath.Dir(info.Common))
			}
		}
	}
	repoCacheMu.Lock()
	repoCache[dir] = info
	repoCacheMu.Unlock()
	return info
}

// repoOfFiles finds the repository most of a session's edited files are in.
// A session started from a parent folder (~/Code, say) and working inside one
// project is filed under that project rather than under the folder's name.
func repoOfFiles(s Session) (repoInfo, bool) {
	count := map[string]int{}
	info := map[string]repoInfo{}
	for _, f := range s.Files {
		if !filepath.IsAbs(f) {
			f = filepath.Join(s.Cwd, f)
		}
		r := repoOf(filepath.Dir(f))
		if r.Root == "" {
			continue
		}
		count[r.Common]++
		info[r.Common] = r
	}
	best, n := "", 0
	for k, c := range count {
		if c > n || (c == n && k < best) {
			best, n = k, c
		}
	}
	// More than half, so one stray edit elsewhere does not decide it.
	if n == 0 || n*2 <= len(s.Files) {
		return repoInfo{}, false
	}
	return info[best], true
}

func collectGit(cfg Config, dirs []string, from, to time.Time) ([]Commit, SourceStatus) {
	if cfg.disabled("git") {
		return nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	if _, err := exec.LookPath("git"); err != nil {
		return nil, SourceStatus{State: "skipped", Detail: "git is not installed"}
	}
	ensureScanRoots(&cfg)
	me := whoAmI(cfg)
	seen := map[string]bool{}
	hashes := map[string]bool{}
	var out []Commit
	all := append(append([]string{}, dirs...), cfg.Repos...)
	all = append(all, scannedRepos(cfg, from)...)
	for _, d := range all {
		d = expandPath(d)
		if underAny(d, cfg.Exclude) {
			continue
		}
		r := repoOf(d)
		if r.Root == "" || seen[r.Common] {
			continue
		}
		seen[r.Common] = true
		args := []string{"-C", r.Root, "log", "--all", "--no-merges",
			// --since compares the committer date; widen it a day and filter on the author date below.
			"--since=" + from.AddDate(0, 0, -1).Format(time.RFC3339),
			"--pretty=format:%H%x1f%aI%x1f%an%x1f%ae%x1f%s"}
		log, err := runTool(30*time.Second, nil, "git", args...)
		if err != nil {
			continue
		}
		mine := me.with(r.Root)
		for _, line := range strings.Split(string(log), "\n") {
			p := strings.SplitN(line, "\x1f", 5)
			if len(p) != 5 || hashes[p[0]] || !mine.is(p[2], p[3]) {
				continue
			}
			p = []string{p[0], p[1], p[4]}
			t, err := time.Parse(time.RFC3339, p[1])
			if err != nil || t.Before(from) || !t.Before(to) {
				continue
			}
			hashes[p[0]] = true
			out = append(out, Commit{Project: r.Project, Repo: r.Root, Hash: p[0][:min(12, len(p[0]))], Time: t, Subject: p[2]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, SourceStatus{State: "ok", Count: len(out)}
}

// identity is who counts as the user in git history: any of their names
// or email addresses. People commit under several (a work address, a
// personal one, a full name in one repo and a nickname in another), so
// one address from git config is not enough.
type identity struct{ names, emails map[string]bool }

func (id identity) add(v string) {
	v = strings.ToLower(strings.TrimSpace(v))
	switch {
	case v == "":
	case strings.Contains(v, "@"):
		id.emails[v] = true
	default:
		id.names[v] = true
	}
}

func (id identity) is(name, email string) bool {
	return id.emails[strings.ToLower(strings.TrimSpace(email))] || id.names[strings.ToLower(strings.TrimSpace(name))]
}

// whoAmI gathers the user's identities: git's global name and email, this
// computer's account name, and the authors setting.
func whoAmI(cfg Config) identity {
	id := identity{names: map[string]bool{}, emails: map[string]bool{}}
	for _, key := range []string{"user.name", "user.email"} {
		if out, err := runTool(10*time.Second, nil, "git", "config", "--global", "--get-all", key); err == nil {
			for _, v := range strings.Split(string(out), "\n") {
				id.add(v)
			}
		}
	}
	if u, err := user.Current(); err == nil {
		id.add(u.Name)
	}
	for _, v := range cfg.Authors {
		id.add(v)
	}
	return id
}

// with adds the name and email a repository is set to commit as.
func (id identity) with(repo string) identity {
	out := identity{names: maps.Clone(id.names), emails: maps.Clone(id.emails)}
	for _, key := range []string{"user.name", "user.email"} {
		if v, err := runTool(10*time.Second, nil, "git", "-C", repo, "config", key); err == nil {
			out.add(string(v))
		}
	}
	return out
}

// ---- Lark / Feishu calendar ----

func findBin(configured string, names ...string) string {
	if configured != "" {
		return expandPath(configured)
	}
	for _, n := range names {
		if strings.Contains(n, "/") {
			if p := expandPath(n); fileExists(p) {
				return p
			}
		} else if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

func larkBin(cfg Config) string { return findBin(cfg.LarkBin, "lark-cli") }

// larkTime reads the several shapes a time takes in Lark output: an object
// with a unix `timestamp` or an all-day `date`, an RFC 3339 string, or unix
// seconds.
func larkTime(v any) (time.Time, bool, bool) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range []string{"timestamp", "datetime", "date_time"} {
			if t, _, ok := larkTime(x[k]); ok {
				return t, false, true
			}
		}
		if d, ok := x["date"].(string); ok {
			if t, err := time.ParseInLocation(dateFmt, d, time.Local); err == nil {
				return t, true, true
			}
		}
	case string:
		if n, err := strconv.ParseInt(x, 10, 64); err == nil && n > 1e9 {
			return time.Unix(n, 0), false, true
		}
		for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02 15:04"} {
			if t, err := time.ParseInLocation(layout, x, time.Local); err == nil {
				return t, false, true
			}
		}
		if t, err := time.ParseInLocation(dateFmt, x, time.Local); err == nil {
			return t, true, true
		}
	case float64:
		if x > 1e9 {
			return time.Unix(int64(x), 0), false, true
		}
	}
	return time.Time{}, false, false
}

// larkEvents walks any JSON for objects that look like calendar events, so a
// change in the envelope around them does not break collection.
func larkEvents(v any, out *[]Event) {
	switch x := v.(type) {
	case []any:
		for _, e := range x {
			larkEvents(e, out)
		}
	case map[string]any:
		title, _ := x["summary"].(string)
		if title == "" {
			title, _ = x["title"].(string)
		}
		var start, end time.Time
		var allDay, ok bool
		for _, k := range []string{"start_time", "start"} {
			if start, allDay, ok = larkTime(x[k]); ok {
				break
			}
		}
		if ok && title != "" {
			if status, _ := x["status"].(string); status == "cancelled" {
				return
			}
			for _, k := range []string{"end_time", "end"} {
				if t, _, ok := larkTime(x[k]); ok {
					end = t
					break
				}
			}
			if end.IsZero() {
				end = start
			}
			*out = append(*out, Event{Title: title, Start: start, End: end, AllDay: allDay})
			return
		}
		for _, e := range x {
			larkEvents(e, out)
		}
	}
}

func collectLark(cfg Config, from, to time.Time) ([]Event, SourceStatus) {
	if cfg.disabled("lark") {
		return nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	bin := larkBin(cfg)
	if bin == "" {
		return nil, SourceStatus{State: "skipped", Detail: "lark-cli is not installed"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "calendar", "+agenda",
		"--start", from.Format(time.RFC3339), "--end", to.Format(time.RFC3339), "--format", "json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	// On failure lark-cli describes the error as JSON on stderr.
	var doc any
	if json.Unmarshal(stdout.Bytes(), &doc) != nil && json.Unmarshal(stderr.Bytes(), &doc) != nil {
		detail := "lark-cli printed something that is not JSON"
		if err != nil {
			detail = "lark-cli: " + err.Error() + ": " + cut(strings.TrimSpace(stderr.String()), 200)
		}
		return nil, SourceStatus{State: "error", Detail: detail}
	}
	if m, ok := doc.(map[string]any); ok {
		if okv, has := m["ok"].(bool); has && !okv {
			detail := "lark-cli reported an error"
			if e, ok := m["error"].(map[string]any); ok {
				if sub, _ := e["subtype"].(string); sub == "token_missing" {
					detail = "not logged in to Lark; run: lark-cli auth login --domain calendar"
				} else if msg, _ := e["message"].(string); msg != "" {
					detail = msg
				}
			}
			return nil, SourceStatus{State: "error", Detail: detail}
		}
		delete(m, "_notice")
	}
	var events []Event
	larkEvents(doc, &events)
	seen := map[string]bool{}
	var uniq []Event
	for _, e := range events {
		key := e.Title + e.Start.Format(time.RFC3339)
		if !seen[key] {
			seen[key] = true
			uniq = append(uniq, e)
		}
	}
	sort.Slice(uniq, func(i, j int) bool { return uniq[i].Start.Before(uniq[j].Start) })
	return uniq, SourceStatus{State: "ok", Count: len(uniq)}
}

// ---- Cadence ----

func cadenceBin(cfg Config) string {
	return findBin(cfg.CadenceBin, "cadence",
		"/Applications/Cadence.app/Contents/Helpers/cadence",
		"~/Applications/Cadence.app/Contents/Helpers/cadence")
}

func collectCadence(cfg Config, from, to time.Time) ([]Task, SourceStatus) {
	if cfg.disabled("cadence") {
		return nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	bin := cadenceBin(cfg)
	if bin == "" {
		return nil, SourceStatus{State: "skipped", Detail: "Cadence is not installed"}
	}
	out, err := runTool(30*time.Second, nil, bin, "task", "list", "--list", "logbook", "--limit", "500", "--json")
	if err != nil {
		return nil, SourceStatus{State: "error", Detail: err.Error()}
	}
	var doc struct {
		Sections []struct {
			Tasks []struct {
				ID          string `json:"id"`
				Title       string `json:"title"`
				Status      string `json:"status"`
				Project     any    `json:"project"`
				CompletedAt string `json:"completedAt"`
				Minutes     int    `json:"trackedMinutes"`
			} `json:"tasks"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, SourceStatus{State: "error", Detail: "cadence printed something that is not JSON"}
	}
	var tasks []Task
	for _, s := range doc.Sections {
		for _, t := range s.Tasks {
			done, err := time.Parse(time.RFC3339, t.CompletedAt)
			if err != nil || t.Status != "done" || done.Before(from) || !done.Before(to) {
				continue
			}
			project := ""
			switch p := t.Project.(type) {
			case string:
				project = p
			case map[string]any:
				project, _ = p["name"].(string)
			}
			tasks = append(tasks, Task{ID: t.ID, Title: t.Title, Project: project, CompletedAt: done, Minutes: t.Minutes})
		}
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].CompletedAt.Before(tasks[j].CompletedAt) })
	return tasks, SourceStatus{State: "ok", Count: len(tasks)}
}

// sessionDir is where a session's commits are looked for.
func sessionDir(s Session) string {
	if s.Repo != "" {
		return s.Repo
	}
	return s.Cwd
}

// ---- everything on this machine ----

// gatherLocal reads every source available on this machine for [from, to).
// A hub also reads the calendar and Cadence; a collector does not.
func gatherLocal(cfg Config, from, to time.Time) Bundle {
	b := Bundle{Host: cfg.Host, Version: Version, From: from, To: to, Sources: map[string]SourceStatus{}}
	var st SourceStatus
	b.Sessions, st = collectClaude(cfg, from, to)
	b.Sources["claude"] = st
	b.Memos, st = collectMemory(cfg, from, to)
	b.Sources["memory"] = st
	var dirs []string
	for _, s := range b.Sessions {
		dirs = append(dirs, sessionDir(s))
	}
	b.Commits, st = collectGit(cfg, dirs, from, to)
	b.Sources["git"] = st

	fromDay, toDay := from.Format(dateFmt), to.Format(dateFmt)
	for _, n := range readJSONL[Note](notesPath()) {
		inWindow := !n.Time.Before(from) && n.Time.Before(to)
		if n.Date != "" {
			inWindow = n.Date >= fromDay && n.Date <= toDay
		}
		if inWindow {
			b.Notes = append(b.Notes, n)
		}
	}
	b.Todos = readJSONL[Todo](todosPath())

	if cfg.Role == "hub" {
		b.Events, st = collectLark(cfg, from, to)
		b.Sources["lark"] = st
		b.Tasks, st = collectCadence(cfg, from, to)
		b.Sources["cadence"] = st
	}
	return b
}
