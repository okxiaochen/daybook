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
description: Record a work note, or read, write and fix the user's daily work report. Use when the user says things like "note that I…", "记一下", "what did I do today/yesterday", "show/update my daily report", "补一下日报", wants a list, steps or files kept as a brief to use later on their phone ("整理成一份资料", "存到 Daybook", "file a brief"), says who is using a shared resource or asks who is ("序列 Q 被 project-x 占用了", "记一下这个端口我在用", "is sequence Q free", "who has the staging environment"), wants a number kept or charted ("把这个指标记下来", "track this metric"), or asks to set up or troubleshoot Daybook.
---

Daybook is the user's work journal. It collects their coding sessions, commits,
calendar and finished tasks from every machine and writes one report per day.

Every command is non-interactive and takes ` + "`--json`" + `.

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
- Find when something happened: ` + "`daybook search <words>`" + ` (days whose report mentions all the words, and briefs).
- A brief, for something the user will act on away from the keyboard (a shopping list with a page to show the shop
  assistant, a return with its labels and deadline, travel details, installation steps): ` + "`daybook brief add --help`" + `
  has the format (sections, a checklist, attachments, a deadline). ` + "`daybook brief list`" + `, ` + "`daybook brief show <id>`" + `,
  ` + "`daybook brief check <id> <item>`" + `, ` + "`daybook brief status <id> done|archived|active`" + `. Give the user the link it prints.
- Who is using what, across every machine and project (a shared sequence, a port, an environment, a slot): before
  taking one, ` + "`daybook state claim <namespace>/<key> --by <project> --note \"<what for>\"`" + `. Exit code 1 means somebody
  else holds it, and the message says who and since when: tell the user, do not use it. When done,
  ` + "`daybook state release <namespace>/<key> --by <project>`" + `. ` + "`daybook state list [namespace]`" + ` and
  ` + "`daybook state get <namespace>/<key>`" + ` answer "is it free" and "who has it"; ` + "`daybook state history`" + ` who had it before.
  A plain shared value: ` + "`daybook state set <namespace>/<key> '<json>'`" + `. On a machine joined to a hub these all go to the hub.
- A number worth keeping over time: ` + "`daybook metric report <metric> <value> --project <name>`" + `; several read off a
  dashboard at once: ` + "`daybook metric snapshot --help`" + `. ` + "`daybook metric series <metric>`" + ` reads them back.
  A place Daybook should read by itself every day (a dashboard's JSON, a page, a command of the user's):
  ` + "`daybook metric source add --help`" + ` has the recipe format and ` + "`--try`" + ` reads it once without saving.
- A chart, a number or a table on the user's home page or a project's page ("put project A's DAU of the last 30 days
  on my home page as a heatmap"): ` + "`daybook widget add --help`" + ` has the format; check it with
  ` + "`daybook widget preview '<json>'`" + ` before ` + "`daybook widget add '<json>' --board board_home`" + `. A widget holds no
  data and redraws itself from new numbers. ` + "`daybook board show board_home`" + ` prints what is there.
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
note beyond tidying it; record what they said. Daybook keeps no to-do list:
a reminder belongs in the user's task manager.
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
		// One service: the page. It starts the daily run itself at the report
		// times (see tend), so there is nothing to register for the run.
		if len(only) > 0 && !contains(only, labelServe) {
			return nil
		}
		return installService(unitServe, "Daybook", []string{selfPath(), "serve"})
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
		if err := launchdLoad(label, path); err != nil {
			return fail("run `launchctl bootstrap gui/"+uid+" "+path+"` to see why", "launchd refused %s: %v", label, err)
		}
	}
	return nil
}

// launchdLoad loads a launch agent, in place of the one of that name if
// there is one. bootout answers before the old one is gone, and launchd
// refuses to load over one that is still leaving ("Bootstrap failed: 5:
// Input/output error"), which left a machine joined a second time with
// nothing sending. So it waits for the old one to leave, and asks again if
// refused.
func launchdLoad(label, path string) error {
	uid := fmt.Sprint(os.Getuid())
	_, _ = runTool(20*time.Second, nil, "launchctl", "bootout", "gui/"+uid+"/"+label)
	// launchd gives a job 20 seconds to stop before it kills it.
	for end := time.Now().Add(25 * time.Second); launchdLoaded(label) && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
	}
	var err error
	for try := 0; try < 5; try++ {
		if _, err = runTool(20*time.Second, nil, "launchctl", "bootstrap", "gui/"+uid, path); err == nil {
			return nil
		}
		time.Sleep(time.Second)
	}
	return err
}

// launchdLoaded reports whether launchd has a launch agent of this user's.
func launchdLoaded(label string) bool {
	_, err := runTool(5*time.Second, nil, "launchctl", "print", "gui/"+fmt.Sprint(os.Getuid())+"/"+label)
	return err == nil
}

func removeSchedule() {
	if runtime.GOOS != "darwin" {
		removeService(unitServe, labelServe)
		return
	}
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
	if runtime.GOOS != "darwin" {
		dir, _ := systemdDir()
		return fileExists(filepath.Join(dir, unitServe))
	}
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
	// Kind is "source" on the checks of what this machine gathers from, so
	// the page can tell them from the checks of how it runs.
	Kind string `json:"kind,omitempty"`
}

// sourceChecks are the checks of what this machine gathers from.
var sourceChecks = map[string]bool{"claude sessions": true, "codex sessions": true, "cursor chats": true, "source commands": true, "git": true, "lark calendar": true, "cadence": true}

// optionalSources maps check names to the sources disabled_sources takes.
var optionalSources = map[string]string{"claude sessions": "claude", "codex sessions": "codex", "cursor chats": "cursor", "git": "git", "lark calendar": "lark", "cadence": "cadence"}

func doctor(cfg Config, checkRemotes bool) []Check {
	var out []Check
	add := func(name, state, detail, fix string) {
		c := Check{Name: name, State: state, Detail: detail, Fix: fix}
		if sourceChecks[name] {
			c.Kind = "source"
		}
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

	if others := strangersIn(homeDir(), os.Geteuid(), 3); len(others) > 0 {
		me := accountName(os.Geteuid())
		add("data folder", "problem", fmt.Sprintf("another account owns: %s (in %s). Daybook can read what it does not own but not add to it, and the audit log is the first to stop",
			strings.Join(others, ", "), homeDir()), "sudo chown -R "+me+" "+homeDir())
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
	case resolved(onPath) != self && onPath != os.Getenv("DAYBOOK_WRAPPER"):
		// DAYBOOK_WRAPPER names a script on PATH that starts this program, as
		// the container image has: that is this copy, by another door.
		add("path", "problem", fmt.Sprintf("`daybook` on PATH is %s, a different copy from this one (%s)", onPath, self), link)
	default:
		add("path", "ok", onPath, "")
	}

	if cfg.joined() {
		out = append(out, collectorChecks(cfg)...)
	}
	if !hub {
		return out
	}

	// Summarizer.
	sum := strings.TrimSpace(cfg.SummarizerCmd)
	switch {
	case cfg.SummarizerDevice != "":
		// Another machine writes the reports with its own AI command line.
		var writer *Device
		for _, d := range loadDevices() {
			if d.Name == cfg.SummarizerDevice {
				writer = &d
			}
		}
		switch {
		case writer == nil:
			add("summarizer", "problem", fmt.Sprintf("summarizer_device names %q, which is not a joined device", cfg.SummarizerDevice),
				"daybook device list   # then: daybook config set summarizer_device <name>, or reset it to write here")
		case !contains(writer.Can, "model"):
			add("summarizer", "problem", cfg.SummarizerDevice+" writes the reports but does not lend its AI command line",
				"on "+cfg.SummarizerDevice+": daybook config set lend_model on")
		case time.Since(writer.LastSeen) > remoteStaleAfter:
			add("summarizer", "problem", fmt.Sprintf("%s writes the reports and was last heard from %s; days wait for it as plain outlines", cfg.SummarizerDevice, writer.LastSeen.Local().Format("2006-01-02 15:04")),
				"start it, or write here instead: daybook config reset summarizer_device")
		default:
			add("summarizer", "ok", "reports are written by "+cfg.SummarizerDevice+" with its own AI command line", "")
		}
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
	if rc := strings.TrimSpace(cfg.ReviewCmd); cfg.Role == "hub" && cfg.SummarizerDevice != "" {
		add("review model", "ok", "reviews, roadmaps and the journal are written by "+cfg.SummarizerDevice+" with the command it keeps for them", "")
	} else if rc == "" {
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
		add("cadence", "off", "not installed", "daybook config set cadence_bin <path>   # if it is installed somewhere unusual")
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
	} else {
		// Elsewhere the page is the one thing kept running, and it starts
		// the daily run itself.
		switch {
		case serverUp(cfg.Port) && scheduleInstalled():
			add("web page", "ok", pageURL(cfg.Port)+", kept running by systemd; reports at "+strings.Join(cfg.ReportTimes, ", "), "")
		case serverUp(cfg.Port):
			add("web page", "ok", pageURL(cfg.Port)+"; reports at "+strings.Join(cfg.ReportTimes, ", ")+" for as long as `daybook serve` runs", "")
		default:
			add("web page", "problem", fmt.Sprintf("nothing is listening on port %d, so no report is written either", cfg.Port), "daybook init   # or keep `daybook serve` running yourself")
		}
	}
	out = append(out, hubChecks(cfg)...)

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
		c.Fix = modelFix(err.Error())
	case len([]rune(out)) > 200:
		// A test answer this long means the command prints more than the answer.
		c.State, c.Detail = "problem", "the command answered, but with "+fmt.Sprint(len([]rune(out)))+" characters for a one-word reply; it prints more than the answer: "+cut(out, 120)
		c.Fix = "make the command print only the model's answer on stdout, then: daybook config set summarizer_cmd <command>"
	default:
		c.State, c.Detail = "ok", cfg.SummarizerCmd+" answered: "+cut(strings.ReplaceAll(out, "\n", " "), 60)
	}
	return c
}

// modelFix says what to do about a model command that failed. A sign-in that
// failed where a plan token was handed over gets its own answer: nobody can
// log in by hand on a server, and there are two reasons it happens.
func modelFix(detail string) string {
	low := strings.ToLower(detail)
	login := strings.Contains(low, "not logged in") || strings.Contains(low, "/login") || strings.Contains(low, "authentication") ||
		strings.Contains(low, "unauthorized") || strings.Contains(low, "invalid api key") || strings.Contains(low, "oauth")
	if login && os.Getenv("CLAUDE_CODE_OAUTH_TOKEN") != "" && os.Getenv("ANTHROPIC_API_KEY") == "" {
		return "the command line was handed a plan token (CLAUDE_CODE_OAUTH_TOKEN) and did not sign in with it. " +
			"Either the token ran out (it lasts a year; `claude setup-token` makes a new one), " +
			"or this version of Claude Code does not read it for `claude -p` (its bare mode never does): " +
			"go back to the version Daybook's image fixes, or sign in with ANTHROPIC_API_KEY. docs/self-hosting.md says how"
	}
	return "if it is a login problem, run the AI command once and log in; otherwise: daybook config set summarizer_cmd <command>"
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

// serverNextSteps is what is left to do by hand on a hub that is a server:
// nobody sits at it, so it has to be reachable, and reachable safely.
func serverNextSteps(cfg Config, goos string) string {
	if goos == "darwin" || cfg.Role != "hub" {
		return ""
	}
	if cfg.Listen == "public" && strings.HasPrefix(cfg.PublicURL, "https://") {
		return ""
	}
	var b strings.Builder
	b.WriteString("This hub is a server. To open it from your phone and let agents and collectors in:\n")
	fmt.Fprintf(&b, "  1. Put HTTPS in front of port %d (Caddy, Tailscale Serve, a tunnel): docs/self-hosting.md\n", cfg.Port)
	b.WriteString("  2. daybook config set public_url https://<the address>\n")
	b.WriteString("  3. daybook config set bind 127.0.0.1    # when the proxy runs on this machine\n")
	b.WriteString("  4. daybook config set listen public\n")
	b.WriteString("  5. daybook access                       # the link to open once; then add a passkey in Settings\n")
	if cfg.SummarizerCmd == "" || cfg.SummarizerCmd == "none" {
		b.WriteString("No AI command line was found here to write the reports. Log in to one on this machine, or let a machine of yours write them:\n")
		b.WriteString("  daybook device add <name>, join it with --lend-model, then: daybook config set summarizer_device <name>\n")
	}
	return b.String()
}

// hubChecks look at what other machines and agents rely on this one for.
func hubChecks(cfg Config) []Check {
	var out []Check
	now := time.Now()
	access := loadAccess()
	switch cfg.Listen {
	case "public":
		u := strings.TrimSpace(cfg.PublicURL)
		switch {
		case u == "":
			out = append(out, Check{Name: "network access", State: "problem", Detail: "listen is public but public_url is empty, so the links handed to agents and devices name this machine itself",
				Fix: "daybook config set public_url https://<the address people reach it at>"})
		case !strings.HasPrefix(u, "https://"):
			out = append(out, Check{Name: "network access", State: "problem", Detail: "public_url is not HTTPS: passkeys, offline copies and apps that sign in by themselves all need it",
				Fix: "put a proxy that speaks HTTPS in front (docs/self-hosting.md has two), then: daybook config set public_url https://…"})
		case len(access.Passkeys) == 0:
			out = append(out, Check{Name: "network access", State: "ok", Detail: "public at " + u + "; signing in is by the access link only",
				Fix: "add a passkey on the page: Settings → Sign-in"})
		default:
			out = append(out, Check{Name: "network access", State: "ok", Detail: fmt.Sprintf("public at %s; %d passkey(s), %d browser(s) signed in", u, len(access.Passkeys), len(access.Sessions))})
		}
	case "lan":
		out = append(out, Check{Name: "network access", State: "ok", Detail: "devices on the same network, with the access link"})
	default:
		out = append(out, Check{Name: "network access", State: "ok", Detail: "this computer only"})
	}

	devices := loadDevices()
	if len(devices) == 0 {
		out = append(out, Check{Name: "devices", State: "off", Detail: "no other machine sends here", Fix: "daybook device add <name>"})
	} else {
		var quiet []string
		for _, d := range devices {
			if d.LastSeen.IsZero() || now.Sub(d.LastSeen) > remoteStaleAfter {
				quiet = append(quiet, d.Name)
			}
		}
		detail := fmt.Sprintf("%d joined", len(devices))
		if len(quiet) > 0 {
			detail += "; not heard from in two days: " + strings.Join(quiet, ", ")
		}
		waiting := 0
		for _, j := range loadJobs() {
			if j.Status == jobAwaiting && now.Before(j.Expires) {
				waiting++
			}
		}
		if waiting > 0 {
			detail += fmt.Sprintf("; %d job(s) wait for a yes at their machine", waiting)
		}
		out = append(out, Check{Name: "devices", State: "ok", Detail: detail})
	}

	sources := loadMetricSources()
	if len(sources) > 0 {
		var failing, late []string
		proposed := 0
		for _, s := range sources {
			switch s.freshness(now) {
			case "error":
				failing = append(failing, s.Name+": "+cut(s.LastRun.Error, 120))
			case "stale":
				late = append(late, s.Name)
			case "proposed":
				proposed++
			}
		}
		c := Check{Name: "metric sources", State: "ok", Detail: fmt.Sprintf("%d configured", len(sources))}
		if proposed > 0 {
			c.Detail += fmt.Sprintf("; %d proposed by an agent and waiting for you", proposed)
			c.Fix = "look at them on the page: Boards → Sources"
		}
		if len(late) > 0 {
			c.State, c.Detail = "problem", c.Detail+"; not read when due: "+strings.Join(late, ", ")
			c.Fix = "daybook metric source list   # a source read by a device waits for that device"
		}
		if len(failing) > 0 {
			c.State, c.Detail = "problem", c.Detail+"; failing: "+strings.Join(failing, "; ")
			c.Fix = "daybook metric source run <id>   # shows what the address answers now"
		}
		out = append(out, c)
	}

	tokens := 0
	for _, t := range loadTokens() {
		if t.Grant == "" && !contains(t.Scopes, "device:write") {
			tokens++
		}
	}
	if apps := len(loadOAuth().Grants); tokens+apps > 0 {
		out = append(out, Check{Name: "agents", State: "ok", Detail: fmt.Sprintf("%d token(s), %d app(s) that signed in; `daybook audit` shows what they changed", tokens, apps)})
	}
	out = append(out, storageChecks(cfg)...)
	return out
}

// storageChecks says how much room the files of briefs and notes take, once
// there are any, and makes a problem of room that is about to run out.
func storageChecks(cfg Config) []Check {
	n, used := filesKept()
	limit := int64(cfg.AttachmentsMaxMB) << 20
	free, known := diskFree()
	detail := fmt.Sprintf("%d file(s), %d MB", n, used>>20)
	if limit > 0 {
		detail += fmt.Sprintf(" of %d MB", cfg.AttachmentsMaxMB)
	}
	if known {
		detail += fmt.Sprintf("; %d MB free on the disk", free>>20)
	}
	if t := len(listTrash()); t > 0 {
		detail += fmt.Sprintf("; %d deleted brief(s) in the trash", t)
	}
	c := Check{Name: "files", State: "ok", Detail: detail}
	switch {
	case known && free < 2*minFreeDisk:
		c.State, c.Detail = "problem", detail+". The disk is nearly full: uploads are refused below "+fmt.Sprint(minFreeDisk>>20)+" MB, and the reports need room too"
		c.Fix = "delete briefs you no longer need on the page (their files go with them), or give the hub a larger disk"
	case limit > 0 && used > limit*9/10:
		c.State, c.Detail = "problem", detail+". Uploads are refused once the limit is reached"
		c.Fix = "delete briefs you no longer need on the page, or: daybook config set attachments_max_mb <more>"
	case n == 0:
		return nil
	}
	return []Check{c}
}

// collectorChecks look at a machine that sends to a hub: that the hub still
// knows it, that something keeps it sending, and whether a job waits here.
func collectorChecks(cfg Config) []Check {
	var out []Check
	var res map[string]any
	if err := hubCall(cfg, "POST", "/api/device/hello", myHello(cfg), &res, 15*time.Second); err != nil {
		fix := "check the address and the network: daybook config get hub_url"
		if strings.Contains(err.Error(), "401") || strings.Contains(err.Error(), "token") {
			fix = "the hub no longer knows this machine; on the hub: daybook device add " + cfg.Host + ", then here: daybook join <address> --token <token>"
		}
		out = append(out, Check{Name: "hub", State: "problem", Detail: cut(err.Error(), 240), Fix: fix})
	} else {
		out = append(out, Check{Name: "hub", State: "ok", Detail: "joined to " + cfg.HubURL})
	}
	if err := heldBack(cfg); err != nil {
		c := Check{Name: "sending", State: "problem", Detail: err.Error()}
		if ce, ok := err.(*CLIError); ok {
			c.Fix = ce.Hint
		}
		out = append(out, c)
	} else if pusherInstalled() && !pusherLoaded() {
		out = append(out, Check{Name: "sending", State: "problem", Detail: "`daybook push --watch` is set up but launchd is not running it, so the hub hears from this machine only when you run `daybook push`",
			Fix: "daybook join " + cfg.HubURL + "   # loads it again, with the token already here"})
	} else if pusherInstalled() {
		out = append(out, Check{Name: "sending", State: "ok", Detail: "`daybook push --watch` is kept running; it sends every quarter of an hour and takes the hub's jobs"})
	} else {
		out = append(out, Check{Name: "sending", State: "problem", Detail: "nothing keeps `daybook push --watch` running, so the hub hears from this machine only when you run `daybook push`",
			Fix: "daybook join " + cfg.HubURL + "   # registers it again with the token already here"})
	}
	waiting := 0
	for _, j := range loadLocalJobs() {
		if j.Status == jobAwaiting && j.Decision == "" && time.Now().Before(j.Expires) {
			waiting++
		}
	}
	if waiting > 0 {
		out = append(out, Check{Name: "jobs", State: "ok", Detail: fmt.Sprintf("%d job(s) from the hub wait for your yes or no", waiting), Fix: "daybook job list"})
	}
	return out
}

// pusherInstalled says something was registered to keep the collector sending.
func pusherInstalled() bool {
	if runtime.GOOS != "darwin" {
		dir, _ := systemdDir()
		return fileExists(filepath.Join(dir, unitPush))
	}
	dir, _ := launchDir()
	return fileExists(filepath.Join(dir, labelPush+".plist"))
}

// serveInstalled reports whether something keeps the page's server running
// here.
func serveInstalled() bool {
	if runtime.GOOS != "darwin" {
		dir, _ := systemdDir()
		return fileExists(filepath.Join(dir, unitServe))
	}
	dir, _ := launchDir()
	return fileExists(filepath.Join(dir, labelServe+".plist"))
}

// restartKept starts again what is kept running on a machine that sends to a
// hub, so that after an update it is the new version that runs: the sender,
// and the page's server where there is one. A machine that was a hub before
// it joined keeps its page, and an update used to leave that page on the old
// version until the next login. It returns what could not be restarted.
func restartKept(cfg Config) (warnings []string) {
	if err := installPusher(); err != nil {
		warnings = append(warnings, "sending not restarted: "+err.Error())
	}
	if serveInstalled() {
		if err := installSchedule(cfg, labelServe); err != nil {
			warnings = append(warnings, "the page's server not restarted: "+err.Error())
		}
	}
	return warnings
}

// pusherLoaded reports whether the sender that is set up is also running
// under launchd. Where that cannot be asked (not a Mac, or a sandbox whose
// launch folder is not the real one) it is taken to be.
func pusherLoaded() bool {
	if runtime.GOOS != "darwin" {
		return true
	}
	if _, real := launchDir(); !real {
		return true
	}
	return launchdLoaded(labelPush)
}
