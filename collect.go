package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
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
	return runToolIn(timeout, stdin, "", nil, name, args...)
}

// runToolIn is runTool for a command that needs a working directory and an
// environment of its own: a source command.
func runToolIn(timeout time.Duration, stdin []byte, dir string, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env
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

// codexHomes lists the Codex home folders to read, expanded.
func codexHomes(cfg Config) []string {
	homes := cfg.CodexHomes
	if len(homes) == 0 {
		if v := os.Getenv("CODEX_HOME"); v != "" {
			homes = []string{v}
		} else {
			h, _ := os.UserHomeDir()
			homes = []string{filepath.Join(h, ".codex")}
		}
	}
	out := make([]string, len(homes))
	for i, h := range homes {
		out[i] = expandPath(h)
	}
	return out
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
// secretRe matches access tokens and keys in their well-known shapes. People
// paste them into a prompt; they have no business in a record, a report, or
// what a model is sent.
var secretRe = regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|xox[abprs]-[A-Za-z0-9-]{10,}|-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?(-----END [A-Z ]*PRIVATE KEY-----|$)`)

func cleanPrompt(s string, limit int) string {
	s = strings.TrimSpace(reminderRe.ReplaceAllString(s, ""))
	s = secretRe.ReplaceAllString(s, "[secret]")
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

// prepareSession applies the filters and project assignment shared by all
// session sources.
func prepareSession(cfg Config, s Session) (Session, bool) {
	if len(s.Prompts) == 0 || s.Cwd == homeDir() || underAny(s.Cwd, cfg.Exclude) || inTempDir(s.Cwd) {
		return s, false
	}
	if s.Cwd == "" {
		s.Loose = true
		return s, true
	}
	s.Project = repoOf(s.Cwd).Project
	if repoOf(s.Cwd).Root == "" {
		if r, ok := repoOfFiles(s); ok {
			s.Project, s.Repo = r.Project, r.Root
		} else if r, ok := movedRepo(cfg, s.Cwd); ok {
			s.Project, s.Repo = r.Project, r.Root
		} else {
			s.Loose = true
		}
	}
	name, keep := cfg.projectName(s.Project)
	if !keep {
		return s, false
	}
	s.Project = name
	return s, true
}

// prepareRun applies the filters and project assignment for non-interactive
// runs. Scratch folders stay in: delegated runs often work there.
func prepareRun(cfg Config, r Run, cwd string) (Run, bool) {
	if underAny(cwd, cfg.Exclude) {
		return r, false
	}
	if repo := repoOf(cwd); repo.Root != "" {
		name, keep := cfg.projectName(repo.Project)
		if !keep {
			return r, false
		}
		r.Project = name
	}
	return r, true
}

var slashRe = regexp.MustCompile(`^/[a-zA-Z][\w:.-]*(\s|$)`)

// typedHistory reads the prompts of sessions whose own file is gone. Claude
// Code deletes a session's file after a month by default, but keeps a line for
// everything typed at its prompt.
func typedHistory(cfg Config, files []string, have []Session, from, to time.Time) []Session {
	f, err := os.Open(filepath.Join(claudeDir(cfg), "history.jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	kept := map[string]bool{}
	for _, p := range files {
		kept[strings.TrimSuffix(filepath.Base(p), ".jsonl")] = true
	}
	// A resumed session can carry earlier prompts over into a new file.
	typed := map[string][]time.Time{}
	for _, s := range have {
		for _, p := range s.Prompts {
			typed[p.Text] = append(typed[p.Text], p.Time)
		}
	}
	sessions := map[string]*Session{}
	var order []string
	r := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := r.ReadBytes('\n')
		var rec struct {
			Display   string `json:"display"`
			Timestamp int64  `json:"timestamp"`
			Project   string `json:"project"`
			SessionID string `json:"sessionId"`
		}
		if len(line) > 0 && json.Unmarshal(line, &rec) == nil && !kept[rec.SessionID] {
			t := time.UnixMilli(rec.Timestamp)
			text := cleanPrompt(rec.Display, cfg.PromptChars)
			known := slices.ContainsFunc(typed[text], func(o time.Time) bool { return o.Sub(t).Abs() < 10*time.Second })
			if !t.Before(from) && t.Before(to) && text != "" && !known && !slashRe.MatchString(text) && !strings.HasPrefix(text, "!") {
				id := rec.SessionID
				if id == "" { // written by an old version
					id = "typed:" + t.Format(dateFmt) + ":" + rec.Project
				}
				s := sessions[id]
				if s == nil {
					s = &Session{ID: id, Cwd: rec.Project}
					sessions[id] = s
					order = append(order, id)
				}
				s.Prompts = append(s.Prompts, Prompt{Time: t, Text: text})
			}
		}
		if err != nil {
			break
		}
	}
	var out []Session
	for _, id := range order {
		if s, keep := prepareSession(cfg, *sessions[id]); keep {
			out = append(out, s)
		}
	}
	return out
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
		s, keep := prepareSession(cfg, s)
		if !keep {
			continue
		}
		out = append(out, s)
	}
	out = append(out, typedHistory(cfg, files, out, from, to)...)
	sort.Slice(out, func(i, j int) bool { return out[i].Prompts[0].Time.Before(out[j].Prompts[0].Time) })
	return out, SourceStatus{State: "ok", Count: len(out)}
}

// ---- Codex sessions ----

var (
	codexTagRe    = regexp.MustCompile(`^<[a-z][a-z0-9_]*[\s>]`)
	codexPastedRe = regexp.MustCompile(`</?pasted_content\b[^>]*>`)

	codexMetaMark  = []byte(`"session_meta"`)
	codexUserMarks = [][]byte{[]byte(`"role":"user"`), []byte(`"role": "user"`)}
)

type codexRead struct {
	session Session
	run     Run
	exec    bool
	leftOut bool
}

// readCodexSession extracts the user's prompts inside [from, to) from one
// Codex thread, or the first surviving task from an exec run.
func readCodexSession(path string, from, to time.Time, limit int) codexRead {
	out := codexRead{session: Session{ID: strings.TrimSuffix(filepath.Base(path), ".jsonl"), Tool: "codex"}}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && (bytes.Contains(line, codexMetaMark) || bytes.Contains(line, codexUserMarks[0]) || bytes.Contains(line, codexUserMarks[1])) {
			var rec struct {
				Type      string `json:"type"`
				Timestamp string `json:"timestamp"`
				Payload   struct {
					ID           string `json:"id"`
					Cwd          string `json:"cwd"`
					Source       any    `json:"source"`
					ThreadSource string `json:"thread_source"`
					Type         string `json:"type"`
					Role         string `json:"role"`
					Content      []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &rec) == nil {
				switch rec.Type {
				case "session_meta":
					src, isString := rec.Payload.Source.(string)
					if !isString || (rec.Payload.ThreadSource != "" && rec.Payload.ThreadSource != "user") {
						out.leftOut = true
						return out
					}
					out.session.ID, out.session.Cwd = rec.Payload.ID, rec.Payload.Cwd
					if src == "exec" {
						t, terr := time.Parse(time.RFC3339Nano, rec.Timestamp)
						if terr != nil || t.Before(from) || !t.Before(to) {
							return out
						}
						out.exec = true
						out.run = Run{ID: rec.Payload.ID, Time: t, Tool: "codex"}
					}
				case "response_item":
					if rec.Payload.Type != "message" || rec.Payload.Role != "user" {
						break
					}
					t, terr := time.Parse(time.RFC3339Nano, rec.Timestamp)
					if !out.exec && (terr != nil || t.Before(from) || !t.Before(to)) {
						break
					}
					var parts []string
					for _, c := range rec.Payload.Content {
						if c.Type == "input_text" {
							parts = append(parts, c.Text)
						}
					}
					text := codexPastedRe.ReplaceAllString(strings.TrimSpace(strings.Join(parts, "\n")), "")
					if text == "" || strings.HasPrefix(text, "# AGENTS.md instructions") || codexTagRe.MatchString(text) {
						break
					}
					text = cleanPrompt(text, limit)
					if text == "" {
						break
					}
					if out.exec {
						out.run.Title = text
						return out
					}
					out.session.Prompts = append(out.session.Prompts, Prompt{Time: t, Text: text})
				}
			}
		}
		if err != nil {
			break
		}
	}
	return out
}

func collectCodex(cfg Config, from, to time.Time) ([]Session, []Run, SourceStatus) {
	if cfg.disabled("codex") {
		return nil, nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	var roots []string
	for _, home := range codexHomes(cfg) {
		roots = append(roots, filepath.Join(home, "sessions"))
	}
	var out []Session
	var runs []Run
	leftOut := 0
	found := false
	for _, root := range roots {
		if !fileExists(root) {
			continue
		}
		found = true
		files, _ := filepath.Glob(filepath.Join(root, "*", "*", "*", "rollout-*.jsonl"))
		for _, f := range files {
			st, err := os.Stat(f)
			// A file last written before the window cannot hold anything in it.
			if err != nil || st.ModTime().Before(from) {
				continue
			}
			got := readCodexSession(f, from, to, cfg.PromptChars)
			if got.leftOut {
				leftOut++
				continue
			}
			if got.exec {
				if got.run.Title == "" {
					continue
				}
				run, keep := prepareRun(cfg, got.run, got.session.Cwd)
				if !keep {
					continue
				}
				runs = append(runs, run)
				continue
			}
			s, keep := prepareSession(cfg, got.session)
			if !keep {
				continue
			}
			out = append(out, s)
		}
	}
	if !found {
		return nil, nil, SourceStatus{State: "skipped", Detail: "no Codex sessions at " + strings.Join(roots, ", ")}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Prompts[0].Time.Before(out[j].Prompts[0].Time) })
	sort.Slice(runs, func(i, j int) bool { return runs[i].Time.Before(runs[j].Time) })
	status := SourceStatus{State: "ok", Count: len(out)}
	if leftOut > 0 {
		status.Detail = fmt.Sprintf("%d agent-started threads left out", leftOut)
	}
	return out, runs, status
}

// ---- source commands ----

// collectExtras runs the user's source commands and keeps the items they print
// inside [from, to). A command that fails or times out still delivers what it
// printed before that.
func collectExtras(cfg Config, from, to time.Time) ([]Extra, SourceStatus) {
	if len(cfg.SourceCmds) == 0 {
		return nil, SourceStatus{State: "skipped", Detail: "no source commands configured"}
	}
	var out []Extra
	failed := ""
	for _, line := range cfg.SourceCmds {
		items, _, err := runSource(cfg, line, from, to)
		if err != nil && failed == "" {
			failed = cmdName(line) + ": " + err.Error()
		}
		out = append(out, items...)
	}
	sortExtras(out)
	st := SourceStatus{State: "ok", Count: len(out)}
	if failed != "" {
		st.State, st.Detail = "error", failed
	}
	return out, st
}

// cmdName names a source command in a status line: its first word, base name only.
func cmdName(line string) string {
	if f := strings.Fields(line); len(f) > 0 {
		return filepath.Base(f[0])
	}
	return line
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

// movedRepo finds where the repository in a folder that is gone went: the only
// one of that name under the folders Daybook searches.
func movedRepo(cfg Config, dir string) (repoInfo, bool) {
	if fileExists(dir) {
		return repoInfo{}, false
	}
	movedMu.Lock()
	defer movedMu.Unlock()
	if r, ok := movedCache[dir]; ok {
		return r, r.Root != ""
	}
	var found []string
	for _, root := range cfg.ScanRoots {
		for _, r := range findRepos(expandPath(root), cfg.Exclude) {
			if filepath.Base(r) == filepath.Base(dir) && !contains(found, r) {
				found = append(found, r)
			}
		}
	}
	info := repoInfo{}
	if len(found) == 1 {
		info = repoOf(found[0])
	}
	movedCache[dir] = info
	return info, info.Root != ""
}

var (
	movedMu    sync.Mutex
	movedCache = map[string]repoInfo{}
)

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

// collectGit reads the user's own commits and version tags in [from, to).
func collectGit(cfg Config, dirs []string, from, to time.Time) ([]Commit, []Extra, SourceStatus) {
	if cfg.disabled("git") {
		return nil, nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	if _, err := exec.LookPath("git"); err != nil {
		return nil, nil, SourceStatus{State: "skipped", Detail: "git is not installed"}
	}
	ensureScanRoots(&cfg)
	me := whoAmI(cfg)
	seen := map[string]bool{}
	hashes := map[string]bool{}
	var out []Commit
	var tags []Extra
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
		args := []string{"-C", r.Root, "log", "--all",
			// --since compares the committer date; widen it a day and filter on the author date below.
			"--since=" + from.AddDate(0, 0, -1).Format(time.RFC3339),
			"--pretty=format:%H%x1f%aI%x1f%an%x1f%ae%x1f%P%x1f%s"}
		log, err := runTool(30*time.Second, nil, "git", args...)
		if err != nil {
			continue
		}
		mine := me.with(r.Root)
		tags = append(tags, versionTags(r, mine, from, to)...)
		for _, line := range strings.Split(string(log), "\n") {
			p := strings.SplitN(line, "\x1f", 6)
			if len(p) != 6 || hashes[p[0]] || !mine.is(p[2], p[3]) {
				continue
			}
			// Bringing a branch up to date is no work of its own; taking in
			// a pull request is a decision, and often the day's release.
			if strings.Contains(p[4], " ") && !strings.HasPrefix(p[5], "Merge pull request ") {
				continue
			}
			p = []string{p[0], p[1], p[5]}
			t, err := time.Parse(time.RFC3339, p[1])
			if err != nil || t.Before(from) || !t.Before(to) {
				continue
			}
			hashes[p[0]] = true
			out = append(out, Commit{Project: r.Project, Repo: r.Root, Hash: p[0][:min(12, len(p[0]))], Time: t, Subject: p[2]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	sort.SliceStable(tags, func(i, j int) bool { return tags[i].Time.Before(tags[j].Time) })
	return out, tags, SourceStatus{State: "ok", Count: len(out)}
}

// versionTags lists the tags the user made in [from, to). Nothing else says
// for certain that a version went out: prompts only say what was planned. A
// tag without an author of its own counts by the commit it is on.
func versionTags(r repoInfo, mine identity, from, to time.Time) []Extra {
	raw, err := runTool(30*time.Second, nil, "git", "-C", r.Root, "for-each-ref", "refs/tags",
		"--format=%(refname:short)%1f%(objectname)%1f%(creatordate:iso-strict)%1f%(taggername)%(authorname)%1f%(taggeremail)%(authoremail)")
	if err != nil {
		return nil
	}
	var out []Extra
	for _, line := range strings.Split(string(raw), "\n") {
		p := strings.Split(line, "\x1f")
		if len(p) != 5 || !mine.is(p[3], strings.Trim(p[4], "<>")) {
			continue
		}
		t, err := time.Parse(time.RFC3339, p[2])
		if err != nil || t.Before(from) || !t.Before(to) {
			continue
		}
		out = append(out, Extra{ID: "tag:" + p[0] + "@" + p[1][:min(12, len(p[1]))], Time: t, Kind: releaseKind, Project: r.Project,
			Text: cut(p[0], 100) + " at " + clock(t)})
	}
	return out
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
// A hub also reads the calendar and Cadence, and so does a collector that
// sends to a hub; a collector that is pulled from over ssh does not.
func gatherLocal(cfg Config, from, to time.Time) Bundle {
	b := Bundle{Host: cfg.Host, Version: Version, From: from, To: to, Sources: map[string]SourceStatus{}}
	var st SourceStatus
	b.Sessions, st = collectClaude(cfg, from, to)
	b.Sources["claude"] = st
	codex, runs, st := collectCodex(cfg, from, to)
	b.Sources["codex"] = st
	b.Sessions = append(b.Sessions, codex...)
	b.Runs = runs
	cursor, st := collectCursor(cfg, from, to)
	b.Sources["cursor"] = st
	b.Sessions = append(b.Sessions, cursor...)
	sort.Slice(b.Sessions, func(i, j int) bool { return b.Sessions[i].Prompts[0].Time.Before(b.Sessions[j].Prompts[0].Time) })
	b.Extras, st = collectExtras(cfg, from, to)
	b.Sources["extra"] = st
	var dirs []string
	for _, s := range b.Sessions {
		dirs = append(dirs, sessionDir(s))
	}
	var tags []Extra
	b.Commits, tags, st = collectGit(cfg, dirs, from, to)
	b.Extras = append(b.Extras, tags...)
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

	// A collector that sends to a hub is the only machine that can read these
	// for it; one a hub pulls from over ssh leaves them to the hub.
	if cfg.Role == "hub" || cfg.joined() {
		b.Events, st = collectLark(cfg, from, to)
		b.Sources["lark"] = st
		b.Tasks, st = collectCadence(cfg, from, to)
		b.Sources["cadence"] = st
	}
	return b
}
