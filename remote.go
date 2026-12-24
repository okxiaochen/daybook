package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// A remote is reached only over ssh. The hub installs the collector binary
// there, asks it for a bundle on every run, and replaces the binary whenever
// its version falls behind, so nothing on the remote needs looking after.

// remoteBin is relative to the remote home directory, where ssh starts.
const remoteBin = ".local/bin/daybook"

func sshProgram() string {
	if v := os.Getenv("DAYBOOK_SSH"); v != "" {
		return v
	}
	return "ssh"
}

func ssh(timeout time.Duration, stdin []byte, target, command string) ([]byte, error) {
	return runTool(timeout, stdin, sshProgram(),
		"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", target, command)
}

// shellQuote makes a string safe as one word of a remote shell command.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func remotePlatform(target string) (string, string, error) {
	out, err := ssh(30*time.Second, nil, target, "uname -sm")
	if err != nil {
		return "", "", fail("check that `ssh "+target+"` works without a password prompt (key or agent)",
			"cannot reach %s over ssh: %v", target, err)
	}
	f := strings.Fields(strings.ToLower(string(out)))
	if len(f) < 2 {
		return "", "", fail("", "%s answered `uname -sm` with %q.", target, strings.TrimSpace(string(out)))
	}
	arch := map[string]string{"x86_64": "amd64", "amd64": "amd64", "aarch64": "arm64", "arm64": "arm64"}[f[1]]
	if arch == "" {
		return "", "", fail("", "%s has an unsupported CPU: %s.", target, f[1])
	}
	return f[0], arch, nil
}

// binaryFor finds a daybook build for another platform. Release archives
// ship them next to the executable; `make dist` puts them in ./dist.
func binaryFor(goos, goarch, explicit string) (string, error) {
	if explicit != "" {
		if !fileExists(explicit) {
			return "", fail("", "there is no file at %s.", explicit)
		}
		return explicit, nil
	}
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if goos == runtime.GOOS && goarch == runtime.GOARCH {
		return exe, nil
	}
	name := fmt.Sprintf("daybook-%s-%s", goos, goarch)
	candidates := []string{
		filepath.Join(os.Getenv("DAYBOOK_DIST"), name),
		filepath.Join(filepath.Dir(exe), name),
		filepath.Join(filepath.Dir(exe), "dist", name),
		filepath.Join(filepath.Dir(exe), "..", "libexec", "daybook", name),
		filepath.Join(homeDir(), "dist", name),
	}
	for _, c := range candidates {
		if fileExists(c) {
			return c, nil
		}
	}
	return "", fail("pass it with `--binary <path>`, or put it at "+filepath.Join(homeDir(), "dist", name),
		"no %s/%s build of daybook was found to install on the remote.", goos, goarch)
}

func installRemote(target, explicit string) error {
	goos, goarch, err := remotePlatform(target)
	if err != nil {
		return err
	}
	path, err := binaryFor(goos, goarch, explicit)
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Written beside the old one and renamed, so a failed copy leaves the
	// working binary in place.
	cmd := "mkdir -p .local/bin && cat > " + remoteBin + ".new && chmod +x " + remoteBin + ".new && mv " + remoteBin + ".new " + remoteBin
	if _, err := ssh(5*time.Minute, bin, target, cmd); err != nil {
		return fail("", "could not copy daybook to %s: %v", target, err)
	}
	return nil
}

func remoteAdd(cfg *Config, target, name, explicit string) (map[string]any, error) {
	if err := installRemote(target, explicit); err != nil {
		return nil, err
	}
	out, err := ssh(60*time.Second, nil, target, remoteBin+" init --role collector --json")
	if err != nil {
		return nil, fail("", "daybook was copied to %s but would not start there: %v", target, err)
	}
	var info map[string]any
	_ = json.Unmarshal(out, &info)
	if name == "" {
		name, _ = info["host"].(string)
	}
	if name == "" {
		name = target[strings.LastIndex(target, "@")+1:]
	}
	if name == cfg.Host {
		name += "-remote"
	}
	kept := cfg.Remotes[:0:0]
	for _, r := range cfg.Remotes {
		if r.Name != name && r.Target != target {
			kept = append(kept, r)
		}
	}
	cfg.Remotes = append(kept, Remote{Name: name, Target: target, Bin: remoteBin})
	if err := saveConfig(*cfg); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "name": name, "target": target, "remote": info}, nil
}

// pullRemote asks a remote for what happened in [from, to). When the remote
// runs another version, the binary is replaced and the question asked again.
func pullRemote(r Remote, from, to time.Time) (Bundle, error) {
	bin := r.Bin
	if bin == "" {
		bin = remoteBin
	}
	ask := func() (Bundle, error) {
		var b Bundle
		cmd := fmt.Sprintf("%s export --from %s --to %s --json", bin,
			shellQuote(from.Format(time.RFC3339)), shellQuote(to.Format(time.RFC3339)))
		out, err := ssh(3*time.Minute, nil, r.Target, cmd)
		if err != nil {
			return b, err
		}
		if err := json.Unmarshal(out, &b); err != nil {
			return b, fmt.Errorf("the remote did not answer with JSON")
		}
		return b, nil
	}
	b, err := ask()
	if (err != nil || b.Version != Version) && installRemote(r.Target, "") == nil {
		b, err = ask()
	}
	if err != nil {
		return b, err
	}
	b.Host = r.Name
	return b, nil
}

// State is what the hub remembers between runs.
type State struct {
	ImportedTodos map[string]time.Time    `json:"importedTodos"`
	Remotes       map[string]RemoteStatus `json:"remotes"`
	LastRun       time.Time               `json:"lastRun"`
	// CaughtUp is when the last `daybook run` that finished without a failure
	// started: every report time up to then is taken care of.
	CaughtUp time.Time `json:"caughtUp"`
	// LastBuildError is the most recent failure to write a report, kept so
	// doctor can show a problem that happened during an unattended run.
	LastBuildError string `json:"lastBuildError,omitempty"`
	// LastBuildCmd is the summarizer_cmd that failed: the error says nothing
	// about a command set since.
	LastBuildCmd string     `json:"lastBuildCmd,omitempty"`
	Update       UpdateInfo `json:"update"`
}

type RemoteStatus struct {
	LastOK    time.Time `json:"lastOK"`
	LastTry   time.Time `json:"lastTry"`
	LastError string    `json:"lastError,omitempty"`
}

func statePath() string { return filepath.Join(homeDir(), "state.json") }

func loadState() State {
	var s State
	if raw, err := os.ReadFile(statePath()); err == nil {
		_ = json.Unmarshal(raw, &s)
	}
	if s.ImportedTodos == nil {
		s.ImportedTodos = map[string]time.Time{}
	}
	if s.Remotes == nil {
		s.Remotes = map[string]RemoteStatus{}
	}
	return s
}

// addTodo files a to-do: in Cadence when it is installed, otherwise in a
// plain todo.md.
func addTodo(cfg Config, text string) (map[string]any, error) {
	if bin := cadenceBin(cfg); bin != "" && !cfg.disabled("cadence") {
		out, err := runTool(30*time.Second, nil, bin, "task", "add", text, "--json")
		if err != nil {
			return nil, fail("check Cadence with `daybook doctor`", "Cadence did not take the to-do: %v", err)
		}
		var doc struct {
			Task struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"task"`
		}
		_ = json.Unmarshal(out, &doc)
		return map[string]any{"ok": true, "where": "cadence", "id": doc.Task.ID, "title": doc.Task.Title}, nil
	}
	path := filepath.Join(homeDir(), "todo.md")
	old, _ := os.ReadFile(path)
	if err := writeFile(path, append(old, []byte("- [ ] "+strings.ReplaceAll(text, "\n", " ")+"\n")...)); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "where": path}, nil
}

// SyncResult reports one round of collection.
type SyncResult struct {
	From          string                  `json:"from"`
	To            string                  `json:"to"`
	Sources       map[string]SourceStatus `json:"sources"`
	Remotes       map[string]SourceStatus `json:"remotes,omitempty"`
	TodosImported int                     `json:"todosImported"`
}

// keepRecorded adds to a day collected again what its earlier record has and
// the sources no longer do: tools delete old sessions, and repositories get
// removed. A commit missing from a repository that is still there was amended
// or dropped, and stays out.
func keepRecorded(cfg Config, day Bundle) Bundle {
	var old Bundle
	raw, err := os.ReadFile(recordPath(day.Date, day.Host))
	if err != nil || json.Unmarshal(raw, &old) != nil {
		return day
	}
	at := map[string]int{}
	for i, s := range day.Sessions {
		at[s.ID] = i
	}
	for _, s := range old.Sessions {
		if i, ok := at[s.ID]; ok {
			if len(s.Prompts) > len(day.Sessions[i].Prompts) {
				day.Sessions[i] = s
			}
		} else if !underAny(s.Cwd, cfg.Exclude) {
			day.Sessions = append(day.Sessions, s)
		}
	}
	sort.SliceStable(day.Sessions, func(i, j int) bool {
		a, b := day.Sessions[i].Prompts, day.Sessions[j].Prompts
		return len(a) > 0 && len(b) > 0 && a[0].Time.Before(b[0].Time)
	})
	runs := map[string]bool{}
	for _, r := range day.Runs {
		runs[r.ID] = true
	}
	for _, r := range old.Runs {
		if !runs[r.ID] {
			day.Runs = append(day.Runs, r)
		}
	}
	if day.Host == cfg.Host {
		hashes := map[string]bool{}
		for _, c := range day.Commits {
			hashes[c.Hash] = true
		}
		for _, c := range old.Commits {
			if !hashes[c.Hash] && c.Repo != "" && !fileExists(c.Repo) && !underAny(c.Repo, cfg.Exclude) {
				day.Commits = append(day.Commits, c)
			}
		}
		sort.SliceStable(day.Commits, func(i, j int) bool { return day.Commits[i].Time.Before(day.Commits[j].Time) })
	}
	return day
}

// syncDates collects the given days from this machine and, on a hub, from
// every remote, and stores one record per machine per day. A remote that
// cannot be reached keeps its earlier records and is tried again next run.
func syncDates(cfg Config, dates []string) SyncResult {
	sort.Strings(dates)
	from, _, _ := dayWindow(dates[0])
	_, to, _ := dayWindow(dates[len(dates)-1])
	res := SyncResult{From: dates[0], To: dates[len(dates)-1], Remotes: map[string]SourceStatus{}}

	store := func(b Bundle) {
		for _, d := range dates {
			day := keepRecorded(cfg, splitDay(b, d))
			if !day.empty() || fileExists(recordPath(d, b.Host)) {
				_ = writeRecord(day)
			}
		}
	}
	local := gatherLocal(cfg, from, to)
	res.Sources = local.Sources
	store(local)

	if cfg.Role != "hub" {
		return res
	}
	state := loadState()
	for _, r := range cfg.Remotes {
		st := state.Remotes[r.Name]
		st.LastTry = time.Now()
		b, err := pullRemote(r, from, to)
		if err != nil {
			st.LastError = err.Error()
			state.Remotes[r.Name] = st
			res.Remotes[r.Name] = SourceStatus{State: "error", Detail: err.Error()}
			continue
		}
		st.LastOK, st.LastError = time.Now(), ""
		state.Remotes[r.Name] = st
		store(b)
		for _, t := range b.Todos {
			key := r.Name + ":" + t.ID
			if _, done := state.ImportedTodos[key]; done {
				continue
			}
			if _, err := addTodo(cfg, t.Text); err == nil {
				state.ImportedTodos[key] = time.Now()
				res.TodosImported++
			}
		}
		res.Remotes[r.Name] = SourceStatus{State: "ok", Count: len(b.Sessions) + len(b.Runs) + len(b.Extras) + len(b.Commits) + len(b.Notes)}
	}
	state.LastRun = time.Now()
	_ = writeJSON(statePath(), state)
	return res
}
