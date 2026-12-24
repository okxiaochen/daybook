package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ---- Claude Code skill ----

// skillText tells an agent on this machine that daybook exists and when to
// reach for it, so the user only has to say what they want.
const skillText = `---
name: daybook
description: Record a to-do or a work note, or read, write and fix the user's daily work report. Use when the user says things like "记个 todo", "remind me to", "add to my to-do", "note that I…", "记一下", "what did I do today/yesterday", "show/update my daily report", "补一下日报", or asks to set up or troubleshoot Daybook.
---

Daybook is the user's work journal. It collects their coding sessions, commits,
calendar and finished tasks from every machine and writes one report per day.

Every command is non-interactive and takes ` + "`--json`" + `.

- To-do: ` + "`daybook todo \"<text>\"`" + ` — goes to the user's task manager (on a remote
  machine it is queued and picked up automatically).
- Note for the report (a meeting, a decision, work done away from the keyboard):
  ` + "`daybook note \"<text>\"`" + `, or ` + "`--date YYYY-MM-DD`" + ` for an earlier day.
- Read a report: ` + "`daybook show [date]`" + `. List days: ` + "`daybook days`" + `.
- Change a report: ` + "`daybook edit [date] --find \"<old>\" --replace \"<new>\"`" + `,
  ` + "`--append \"<markdown>\"`" + `, or ` + "`--file -`" + ` to replace it from stdin.
- Write or refresh a report: ` + "`daybook build [date]`" + ` (also ` + "`--from`/`--to`" + ` for a range).
- Per project: ` + "`daybook project list`" + `, ` + "`daybook project show <name>`" + ` (timeline across days), and
  ` + "`daybook project roadmap <name>`" + ` (` + "`--draft`" + ` to have it updated from history, ` + "`--file -`" + ` to set it).
- Month, quarter and year reviews: ` + "`daybook summary build <period>`" + ` with 2026-Q4, 2026, 2026-12 or
  last-quarter / this-year; ` + "`daybook summary show <period>`" + ` to read one. A short personal letter about a year: ` + "`daybook summary letter <year> --write`" + `.
- Time per project over a period: ` + "`daybook stats --from <date> --to <date>`" + `.
- Who changed a report, roadmap or review and when, with every old version: ` + "`daybook history <date|project:<name>|review:<period>>`" + `.
- Fix a project's name or merge two: ` + "`daybook project rename <name> <new>`" + `; stop counting one: ` + "`daybook project hide <name>`" + `.
- Find when something happened: ` + "`daybook search <words>`" + ` (days whose report mentions all the words).
- How reports should be written (template, grouping, what to leave out): ` + "`daybook instructions --set \"<requirements>\"`" + `;
  with no option it prints the current ones.
- The look of the page: ` + "`daybook theme`" + ` lists themes, ` + "`daybook theme use <id>`" + ` switches, and
  ` + "`daybook theme add <name> --css '<css>'`" + ` makes a new one (its help lists the CSS variables). Light or dark:
  ` + "`daybook config set appearance auto|light|dark`" + `. The user reloads the page to see it.
- Settings come with recommendations: ` + "`daybook config list --json`" + ` gives each one's ` + "`default`" + ` (the
  recommended value) and ` + "`help`" + ` (why). Keep them unless the user asks otherwise; in particular the
  daily report uses a small model on purpose (it runs every day) and reviews use a stronger one.
  ` + "`daybook config reset <key>`" + ` restores a recommendation.
- Where the material comes from: ` + "`daybook source list`" + `. To add another tool (merge requests, tickets, documents), read
  ` + "`daybook source add --help`" + ` for the format, write a small script, try it with ` + "`daybook source test <script>`" + `,
  then ` + "`daybook source add <script>`" + `.
- New version: ` + "`daybook update check`" + `, then ` + "`daybook update install`" + ` (verifies the signature, keeps the old version as a backup).
- Something not working: ` + "`daybook doctor --json`" + ` lists each problem with the
  command that fixes it. Settings: ` + "`daybook config list --json`" + `.
- Everything else: ` + "`daybook schema`" + ` prints the whole command surface.

Dates are YYYY-MM-DD, ` + "`today`" + ` or ` + "`yesterday`" + `. Do not paraphrase the user's
to-do or note beyond tidying it; record what they said.
`

func skillPath(cfg Config) string {
	return filepath.Join(claudeDir(cfg), "skills", "daybook", "SKILL.md")
}

func installSkill(cfg Config) error {
	return writeFile(skillPath(cfg), []byte(skillText))
}

// ---- launchd ----

const (
	labelRun   = "com.daybook.run"
	labelServe = "com.daybook.serve"
)

// launchDir can be redirected for tests; when it is, launchctl is not called.
func launchDir() (string, bool) {
	if v := os.Getenv("DAYBOOK_LAUNCH_DIR"); v != "" {
		return v, false
	}
	h, _ := os.UserHomeDir()
	// A Daybook home other than the default is a test or a second copy: it
	// must never replace the real jobs, which would stop the real server.
	if v := os.Getenv("DAYBOOK_HOME"); v != "" && filepath.Clean(v) != filepath.Join(h, ".daybook") {
		return filepath.Join(v, "launchagents"), false
	}
	return filepath.Join(h, "Library", "LaunchAgents"), true
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func plist(label string, args []string, extra string) string {
	var a strings.Builder
	for _, x := range args {
		fmt.Fprintf(&a, "    <string>%s</string>\n", xmlEscape(x))
	}
	logs := filepath.Join(homeDir(), "logs", label+".log")
	env := ""
	if v := os.Getenv("DAYBOOK_HOME"); v != "" {
		env = fmt.Sprintf("    <key>DAYBOOK_HOME</key><string>%s</string>\n", xmlEscape(v))
	}
	// launchd starts jobs with a bare PATH. The tools Daybook calls (claude,
	// lark-cli and the node it runs on, cadence, git, ssh) are found through
	// the PATH of the shell that ran `daybook init`.
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key><string>%s</string>
%s  </dict>
  <key>StandardOutPath</key><string>%s</string>
  <key>StandardErrorPath</key><string>%s</string>
%s</dict>
</plist>
`, label, a.String(), xmlEscape(os.Getenv("PATH")), env, xmlEscape(logs), xmlEscape(logs), extra)
}

func selfPath() string {
	exe, err := os.Executable()
	if err != nil {
		return "daybook"
	}
	return exe
}

// runTrigger is the daily run's command line and when launchd starts it.
//
// RunAtLoad fires at login, but also whenever the job is registered again (a
// changed setting, an update). --if-due tells these apart from a missed time.
func runTrigger(cfg Config) (args []string, when string, err error) {
	times, err := cleanTimes(cfg.ReportTimes)
	if err != nil {
		return nil, "", err
	}
	var b strings.Builder
	b.WriteString("  <key>StartCalendarInterval</key>\n  <array>\n")
	for _, t := range times {
		hh, mm, _ := parseClock(t)
		fmt.Fprintf(&b, "    <dict><key>Hour</key><integer>%d</integer><key>Minute</key><integer>%d</integer></dict>\n", hh, mm)
	}
	b.WriteString("  </array>\n")
	args = []string{"run", "--json"}
	if cfg.RunOnLogin == "on" {
		args = append(args, "--if-due")
		b.WriteString("  <key>RunAtLoad</key><true/>\n")
	}
	return args, b.String(), nil
}

// lastDue is the most recent report time at or before now.
func lastDue(times []string, now time.Time) time.Time {
	var last time.Time
	for _, t := range times {
		hh, mm, err := parseClock(t)
		if err != nil {
			continue
		}
		at := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
		if at.After(now) {
			at = time.Date(now.Year(), now.Month(), now.Day()-1, hh, mm, 0, 0, now.Location())
		}
		if at.After(last) {
			last = at
		}
	}
	return last
}

// refreshSchedule registers the daily run again after a setting it is made
// from changed, and reports whether it did.
func refreshSchedule(cfg Config, key string) (bool, error) {
	if key != "report_time" && key != "report_times" && key != "run_on_login" {
		return false, nil
	}
	if cfg.Role != "hub" || !scheduleInstalled() {
		return false, nil
	}
	return true, installSchedule(cfg, labelRun)
}

// waitForNetwork gives Wi-Fi time to come up: at login the run can start
// before it, and would find neither the remotes nor the model.
func waitForNetwork(limit time.Duration) {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(2 * time.Second) {
		addrs, _ := net.InterfaceAddrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.IsGlobalUnicast() {
				return
			}
		}
	}
}

// installSchedule registers the given jobs with launchd; with no labels, both
// the daily run and the web page. A caller inside the server must name only
// the run, or it would restart itself in the middle of a request.
func installSchedule(cfg Config, only ...string) error {
	if runtime.GOOS != "darwin" {
		return fail("on Linux a hub is not scheduled automatically; run `daybook run` from cron", "scheduling is only set up on macOS.")
	}
	dir, real := launchDir()
	runArgs, runWhen, err := runTrigger(cfg)
	if err != nil {
		return err
	}
	_ = os.MkdirAll(filepath.Join(homeDir(), "logs"), 0o755)
	jobs := map[string]string{
		labelRun: plist(labelRun, append([]string{selfPath()}, runArgs...), runWhen),
		labelServe: plist(labelServe, []string{selfPath(), "serve"},
			// AbandonProcessGroup lets the updater, which the server starts,
			// outlive the server it is about to replace.
			"  <key>RunAtLoad</key><true/>\n  <key>KeepAlive</key><true/>\n  <key>AbandonProcessGroup</key><true/>\n"),
	}
	uid := fmt.Sprint(os.Getuid())
	for label, body := range jobs {
		if len(only) > 0 && !contains(only, label) {
			continue
		}
		path := filepath.Join(dir, label+".plist")
		if err := writeFile(path, []byte(body)); err != nil {
			return err
		}
		if !real {
			continue
		}
		_, _ = runTool(20*time.Second, nil, "launchctl", "bootout", "gui/"+uid+"/"+label)
		if _, err := runTool(20*time.Second, nil, "launchctl", "bootstrap", "gui/"+uid, path); err != nil {
			return fail("run `launchctl bootstrap gui/"+uid+" "+path+"` to see why", "launchd refused %s: %v", label, err)
		}
	}
	return nil
}

func removeSchedule() {
	dir, real := launchDir()
	uid := fmt.Sprint(os.Getuid())
	for _, label := range []string{labelRun, labelServe} {
		if real {
			_, _ = runTool(20*time.Second, nil, "launchctl", "bootout", "gui/"+uid+"/"+label)
		}
		_ = os.Remove(filepath.Join(dir, label+".plist"))
	}
}

func scheduleInstalled() bool {
	dir, _ := launchDir()
	return fileExists(filepath.Join(dir, labelRun+".plist"))
}

func serverUp(port int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// ---- doctor ----

// Check is one line of `daybook doctor`: a state and, when something is
// wrong, the command that fixes it.
type Check struct {
	Name   string `json:"name"`
	State  string `json:"state"` // ok, off, problem
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
	// Source is set on checks of an optional source, which the user may
	// switch off; Ignored says it is switched off.
	Source  string `json:"source,omitempty"`
	Ignored bool   `json:"ignored,omitempty"`
}

// optionalSources maps check names to the sources disabled_sources takes.
var optionalSources = map[string]string{"claude sessions": "claude", "codex sessions": "codex", "cursor chats": "cursor", "git": "git", "lark calendar": "lark", "cadence": "cadence"}

func doctor(cfg Config, checkRemotes bool) []Check {
	var out []Check
	add := func(name, state, detail, fix string) {
		c := Check{Name: name, State: state, Detail: detail, Fix: fix}
		if src, ok := optionalSources[name]; ok && cfg.Role == "hub" {
			c.Source, c.Ignored = src, cfg.disabled(src)
		}
		out = append(out, c)
	}
	hub := cfg.Role == "hub"

	if fileExists(configPath()) {
		add("setup", "ok", fmt.Sprintf("%s named %q, data in %s", cfg.Role, cfg.Host, homeDir()), "")
	} else {
		add("setup", "problem", "daybook has not been set up on this machine", "daybook init")
	}

	projects := filepath.Join(claudeDir(cfg), "projects")
	switch {
	case cfg.disabled("claude"):
		add("claude sessions", "off", "disabled in config", "daybook config rm disabled_sources claude")
	case fileExists(projects):
		files, _ := filepath.Glob(filepath.Join(projects, "*", "*.jsonl"))
		add("claude sessions", "ok", fmt.Sprintf("%d session files in %s", len(files), projects), "")
	default:
		add("claude sessions", "off", "nothing at "+projects, "daybook config set claude_dir <path>   # only if Claude Code keeps its data elsewhere")
	}

	var readHomes, roots []string
	files := 0
	for _, home := range codexHomes(cfg) {
		root := filepath.Join(home, "sessions")
		roots = append(roots, root)
		if !fileExists(root) {
			continue
		}
		readHomes = append(readHomes, home)
		found, _ := filepath.Glob(filepath.Join(root, "*", "*", "*", "rollout-*.jsonl"))
		files += len(found)
	}
	switch {
	case cfg.disabled("codex"):
		add("codex sessions", "off", "disabled in config", "daybook config rm disabled_sources codex")
	case len(readHomes) > 0:
		add("codex sessions", "ok", fmt.Sprintf("%d session files in %s", files, strings.Join(readHomes, ", ")), "")
	default:
		add("codex sessions", "off", "nothing at "+strings.Join(roots, ", "), "daybook config add codex_homes <path>")
	}

	_, noSqlite := exec.LookPath("sqlite3")
	switch {
	case cfg.disabled("cursor"):
		add("cursor chats", "off", "disabled in config", "daybook config rm disabled_sources cursor")
	case !fileExists(cursorDB()):
		add("cursor chats", "off", "nothing at "+cursorDB(), "")
	case noSqlite != nil:
		add("cursor chats", "off", "sqlite3 is not installed", "install sqlite3")
	default:
		add("cursor chats", "ok", "read from "+cursorDB(), "")
	}

	if len(cfg.SourceCmds) == 0 {
		add("source commands", "off", "none configured", `daybook source add "<command>"`)
	} else {
		add("source commands", "ok", fmt.Sprintf("%d configured", len(cfg.SourceCmds)), "")
	}

	if _, err := exec.LookPath("git"); err != nil {
		add("git", "off", "git is not installed; commits are left out", "")
	} else {
		add("git", "ok", fmt.Sprintf("repositories are found through sessions, plus %d listed in config", len(cfg.Repos)), "")
	}

	if skillInstalled := fileExists(skillPath(cfg)); skillInstalled {
		add("agent skill", "ok", skillPath(cfg), "")
	} else {
		add("agent skill", "off", "Claude Code on this machine has not been told about daybook", "daybook init")
	}

	// What matters is what an agent in a terminal gets for `daybook`: look
	// it up on the login shell's PATH, through links, and compare.
	self := resolved(selfPath())
	onPath := ""
	for _, dir := range filepath.SplitList(envValue(modelEnv(cfg), "PATH")) {
		if p := filepath.Join(dir, "daybook"); fileExists(p) {
			onPath = p
			break
		}
	}
	link := fmt.Sprintf(`mkdir -p ~/.local/bin && ln -sf "%s" ~/.local/bin/daybook`, self)
	switch {
	case onPath == "":
		add("path", "problem", "`daybook` is not on PATH, so agents cannot call it by name",
			link+` && echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc`)
	case resolved(onPath) != self:
		add("path", "problem", fmt.Sprintf("`daybook` on PATH is %s, a different copy from this one (%s)", onPath, self), link)
	default:
		add("path", "ok", onPath, "")
	}

	if !hub {
		return out
	}

	// Summarizer.
	sum := strings.TrimSpace(cfg.SummarizerCmd)
	switch {
	case sum == "none":
		add("summarizer", "off", "reports are plain outlines, no model is called", "daybook config set summarizer_cmd '"+defaultSummarizer+"'")
	default:
		prog := strings.Fields(sum)[0]
		if !onModelPath(cfg, prog) {
			detail := prog + " is not on PATH"
			if found := installedOtherAIs(); len(found) > 0 {
				detail += "; found " + strings.Join(found, ", ") + ", which can be used instead"
			}
			add("summarizer", "problem", detail,
				`daybook config set summarizer_cmd "<command that reads the prompt on stdin and prints the answer>" && daybook doctor --model`)
		} else if st := loadState(); st.LastBuildError != "" && st.LastBuildCmd != "" && st.LastBuildCmd != cfg.SummarizerCmd {
			add("summarizer", "ok", sum+" (changed since the last report failed, and not used yet; try it with `daybook build`)", "")
		} else if last := st.LastBuildError; last != "" {
			fix := "if it is a login problem, run `claude` once and log in; then: daybook build"
			if strings.Contains(last, tooSlow) {
				fix = "use a faster model or a lower effort in summarizer_cmd; then: daybook build"
			}
			add("summarizer", "problem", "the last report could not be written: "+last, fix)
		} else {
			add("summarizer", "ok", sum, "")
		}
	}

	// A review command that silently falls back or is missing its program
	// would only be discovered at the end of a quarter.
	if rc := strings.TrimSpace(cfg.ReviewCmd); rc == "" {
		add("review model", "ok", "uses summarizer_cmd; a stronger model is recommended for reviews and roadmaps", "")
	} else if !onModelPath(cfg, strings.Fields(rc)[0]) {
		add("review model", "problem", strings.Fields(rc)[0]+" is not on PATH",
			`daybook config set review_cmd "<command>"   # or leave it empty to use summarizer_cmd`)
	} else {
		add("review model", "ok", rc, "")
	}

	// Lark calendar: the only way to know the login works is to ask.
	switch {
	case cfg.disabled("lark"):
		add("lark calendar", "off", "disabled in config", "daybook config rm disabled_sources lark")
	case larkBin(cfg) == "":
		add("lark calendar", "off", "lark-cli is not installed", "npm install -g @larksuite/cli && lark-cli auth login --domain calendar")
	default:
		now := time.Now()
		_, st := collectLark(cfg, now.Add(-time.Hour), now)
		if st.State == "ok" {
			add("lark calendar", "ok", larkBin(cfg), "")
		} else {
			add("lark calendar", "problem", st.Detail, "lark-cli auth login --domain calendar")
		}
	}

	switch {
	case cfg.disabled("cadence"):
		add("cadence", "off", "disabled in config", "daybook config rm disabled_sources cadence")
	case cadenceBin(cfg) == "":
		add("cadence", "off", "not installed; to-dos go to "+filepath.Join(homeDir(), "todo.md"), "daybook config set cadence_bin <path>   # if it is installed somewhere unusual")
	default:
		if _, err := runTool(20*time.Second, nil, cadenceBin(cfg), "task", "list", "--limit", "1", "--json"); err != nil {
			add("cadence", "problem", err.Error(), "daybook config set cadence_bin <path>")
		} else {
			add("cadence", "ok", cadenceBin(cfg), "")
		}
	}

	if runtime.GOOS == "darwin" {
		if scheduleInstalled() {
			detail := "runs every day at " + strings.Join(cfg.ReportTimes, ", ")
			if cfg.RunOnLogin == "on" {
				detail += ", and at login when a time was missed"
			}
			add("schedule", "ok", detail, "")
		} else {
			add("schedule", "problem", "the daily run is not scheduled", "daybook init")
		}
		if serverUp(cfg.Port) {
			add("web page", "ok", pageURL(cfg.Port), "")
		} else {
			add("web page", "problem", fmt.Sprintf("nothing is listening on port %d", cfg.Port), "daybook init   # or run `daybook serve` yourself")
		}
	}

	if up := lastCheck(cfg); up.Latest != "" && newerThan(up.Latest, Version) {
		add("version", "ok", fmt.Sprintf("%s installed; %s is available", Version, up.Latest), "")
		out[len(out)-1].Fix = "daybook update install"
	} else {
		add("version", "ok", Version, "")
	}

	state := loadState()
	for _, r := range cfg.Remotes {
		name := "remote " + r.Name
		if !checkRemotes {
			st := state.Remotes[r.Name]
			switch {
			case st.LastError != "":
				add(name, "problem", "last pull failed: "+st.LastError, "daybook remote check "+r.Name)
			case st.LastOK.IsZero():
				add(name, "ok", r.Target+", not pulled yet", "")
			default:
				add(name, "ok", r.Target+", last pulled "+st.LastOK.Format("2006-01-02 15:04"), "")
			}
			continue
		}
		c := checkRemote(r)
		c.Name = name
		out = append(out, c)
	}
	return out
}

// modelCheck sends the summarizer one line and looks at what comes back.
// It is the only check that proves the command, its flags and its login.
func modelCheck(cfg Config) Check {
	c := Check{Name: "summarizer"}
	if strings.TrimSpace(cfg.SummarizerCmd) == "none" {
		c.State, c.Detail = "off", "reports are plain outlines, no model is called"
		return c
	}
	out, err := summarize(cfg, internalMarker+" This is a connection test. Reply with the single word: ok")
	switch {
	case err != nil:
		c.State, c.Detail = "problem", err.Error()
		c.Fix = "if it is a login problem, run the AI command once and log in; otherwise: daybook config set summarizer_cmd <command>"
	case len([]rune(out)) > 200:
		// A test answer this long means the command prints more than the answer.
		c.State, c.Detail = "problem", "the command answered, but with "+fmt.Sprint(len([]rune(out)))+" characters for a one-word reply; it prints more than the answer: "+cut(out, 120)
		c.Fix = "make the command print only the model's answer on stdout, then: daybook config set summarizer_cmd <command>"
	default:
		c.State, c.Detail = "ok", cfg.SummarizerCmd+" answered: "+cut(strings.ReplaceAll(out, "\n", " "), 60)
	}
	return c
}

func checkRemote(r Remote) Check {
	out, err := ssh(30*time.Second, nil, r.Target, remoteBin+" --version")
	if err != nil {
		return Check{Name: r.Name, State: "problem", Detail: err.Error(),
			Fix: "make `ssh " + r.Target + "` work without a prompt, then: daybook remote add " + r.Target + " --name " + r.Name}
	}
	v := strings.TrimSpace(string(out))
	if v != Version {
		return Check{Name: r.Name, State: "ok", Detail: fmt.Sprintf("%s runs %s; it is replaced with %s on the next pull", r.Target, v, Version)}
	}
	return Check{Name: r.Name, State: "ok", Detail: r.Target + " runs " + v}
}

func renderChecks(checks []Check) string {
	var b strings.Builder
	mark := map[string]string{"ok": "ok     ", "off": "off    ", "problem": "PROBLEM"}
	for _, c := range checks {
		fmt.Fprintf(&b, "%s  %-16s %s\n", mark[c.State], c.Name, c.Detail)
		if c.Fix != "" && c.State != "ok" {
			fmt.Fprintf(&b, "         %-16s fix: %s\n", "", c.Fix)
		}
	}
	return b.String()
}

// resolved follows links, so two paths to one file compare equal.
func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}
