package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"
)

var dateArg = Arg{Name: "date", Summary: "Any day: YYYY-MM-DD, or the word today or yesterday. Defaults to today.", Optional: true}

func commands() []*Cmd {
	var all []*Cmd
	all = []*Cmd{
		{
			Path:    []string{"init"},
			Summary: "Set this machine up. Safe to run again.",
			Discussion: "Asks nothing. On a Mac it sets up a hub: the daily run and the web page are registered with launchd. " +
				"On Linux it sets up a collector, which only gathers: a hub pulls from it over ssh, or it sends to one after `daybook join`. " +
				"`--role hub` on Linux makes a server of it instead: the page is kept running by systemd and writes the reports at the report times; " +
				"docs/self-hosting.md has the rest (HTTPS in front, public_url, listen public, daybook access).\n\n" +
				"Also installs a Claude Code skill so agents on this machine know when to call daybook.",
			Opts: []Opt{
				{Name: "role", Value: "hub|collector", Summary: "Override the role chosen from the platform."},
				{Name: "host", Value: "name", Summary: "Name this machine is shown under. Defaults to the hostname."},
				{Name: "time", Value: "HH:MM", Summary: "When the daily run happens; several times are separated by commas. Default 18:30."},
				{Name: "port", Value: "n", Summary: "Port of the web page. Default 7788."},
				{Name: "summarizer", Value: "command", Summary: "Command that reads the prompt on stdin and prints the report. Default: claude, when it is installed."},
				{Name: "no-schedule", Summary: "Do not register anything with launchd or systemd."},
				{Name: "no-skill", Summary: "Do not install the Claude Code skill."},
			},
			Examples: []string{"daybook init", "daybook init --time 19:00 --json"},
			Run:      cmdInit,
		},
		{
			Path:       []string{"doctor"},
			Summary:    "Check every part and print the fix for each problem.",
			Discussion: "States are ok, off (a source that is absent or disabled, which is fine) and problem. Exit code is 1 when there is a problem.",
			Opts: []Opt{
				{Name: "remotes", Summary: "Also connect to every remote instead of reporting the last pull."},
				{Name: "model", Summary: "Also send the summarizer a one-line prompt, to prove the command and its login work. Costs a few tokens."},
			},
			Run: cmdDoctor,
		},
		{
			Path:     []string{"note"},
			Summary:  "Add material for a day's report: a meeting, a decision, work away from the keyboard.",
			Args:     []Arg{{Name: "text", Summary: "What happened."}},
			Opts:     []Opt{{Name: "date", Value: "date", Summary: "File it under an earlier day."}},
			Examples: []string{`daybook note "Design review with the payments team, agreed to drop v1 API"`, `daybook note --date yesterday "Interviewed two candidates"`},
			Run:      cmdNote,
		},
		{
			Path:    []string{"show"},
			Summary: "Print a day's report.",
			Args:    []Arg{dateArg},
			Run:     cmdShow,
		},
		{
			Path:    []string{"days"},
			Summary: "List days that have a report or collected material.",
			Opts:    []Opt{{Name: "limit", Value: "n", Summary: "Newest n days. Default 30."}},
			Run:     cmdDays,
		},
		{
			Path:    []string{"edit"},
			Summary: "Change a day's report.",
			Discussion: "Give exactly one of --file, --append, --title, or --find with --replace. An edited report is never rewritten by later runs; " +
				"material that arrives afterwards is appended to it. A title is the exception: giving the day one leaves the report free to be rewritten, and the title is kept.",
			Args: []Arg{dateArg},
			Opts: []Opt{
				{Name: "file", Value: "path", Summary: "Replace the whole report with this file. `-` reads stdin."},
				{Name: "append", Value: "markdown", Summary: "Add this to the end."},
				{Name: "find", Value: "text", Summary: "Exact text to replace. It must occur once."},
				{Name: "replace", Value: "text", Summary: "What --find is replaced with."},
				{Name: "title", Value: "text", Summary: "The day's title, a few words shown in every list of days. \"\" hands it back to whoever writes the report."},
			},
			Examples: []string{
				`daybook edit --append "## Offline\n- Whiteboard session on the sync design"`,
				`daybook edit yesterday --find "fixed the login bug" --replace "found the cause of the login bug; fix is not merged"`,
				`daybook edit yesterday --title "Checkout page out to 10%"`,
				`daybook show --json | jq -r .report | sed 's/foo/bar/' | daybook edit --file -`,
			},
			Run: cmdEdit,
		},
		{
			Path:    []string{"build"},
			Summary: "Collect and write the report for a day or a range of days.",
			Discussion: "One model call per day that has new material, none otherwise. A report that was edited is appended to, not rewritten, unless --force. " +
				"Past days work the same as today, as long as their sessions still exist or were collected before.",
			Args: []Arg{dateArg},
			Opts: []Opt{
				{Name: "from", Value: "date", Summary: "First day of a range."},
				{Name: "to", Value: "date", Summary: "Last day of a range. Defaults to today."},
				{Name: "force", Summary: "Rewrite the report from scratch, discarding edits."},
				{Name: "no-model", Summary: "Write a plain outline without calling a model."},
				{Name: "no-collect", Summary: "Build from what was already collected."},
			},
			Examples: []string{"daybook build", "daybook build 2026-12-16", "daybook build --from 2026-12-14 --to 2026-12-16"},
			Run:      cmdBuild,
		},
		{
			Path:       []string{"collect"},
			Summary:    "Gather material without writing a report. Calls no model.",
			Discussion: "On a hub this also pulls every remote.",
			Args:       []Arg{dateArg},
			Opts: []Opt{
				{Name: "from", Value: "date", Summary: "First day of a range."},
				{Name: "to", Value: "date", Summary: "Last day of a range. Defaults to today."},
			},
			Run: cmdCollect,
		},
		{
			Path:       []string{"run"},
			Summary:    "The scheduled job: collect the last few days and write any report that is missing or behind.",
			Discussion: "Covers `catchup_days` back from today, so days missed while the machine was off, and material from a remote that was unreachable, are filled in.",
			Opts: []Opt{
				{Name: "no-model", Summary: "Write plain outlines without calling a model."},
				{Name: "if-due", Summary: "Do nothing unless a report time has passed since the last completed run. Used at login."},
				{Name: "close", Summary: "Do nothing unless a day has ended that no run has brought up to date since. Started by the page's server after midnight, or when the machine is next on."},
			},
			Run: cmdRun,
		},
		{
			Path:    []string{"serve"},
			Summary: "Serve the web page on localhost. Normally started by launchd.",
			Opts:    []Opt{{Name: "port", Value: "n", Summary: "Port. Defaults to the `port` setting."}},
			Run:     cmdServe,
		},
		{
			Path:       []string{"remote", "add"},
			Summary:    "Start pulling from another machine over ssh.",
			Discussion: "Copies the collector to the remote, sets it up there, and records it here. Nothing has to be done on the remote by hand. Adding the same target again reinstalls it.",
			Args:       []Arg{{Name: "target", Summary: "user@host, or an alias from ~/.ssh/config. ssh must work without a password prompt."}},
			Opts: []Opt{
				{Name: "name", Value: "name", Summary: "Name shown in reports. Defaults to the remote's hostname."},
				{Name: "binary", Value: "path", Summary: "daybook build for the remote's platform, when it cannot be found automatically."},
			},
			Examples: []string{"daybook remote add me@devbox", "daybook remote add devbox --name dev"},
			Run:      cmdRemoteAdd,
		},
		{
			Path:    []string{"remote", "list"},
			Summary: "List remotes and when each was last pulled.",
			Run:     cmdRemoteList,
		},
		{
			Path:    []string{"remote", "check"},
			Summary: "Connect to a remote, or all of them, and report.",
			Args:    []Arg{{Name: "name", Summary: "Remote to check. All when omitted.", Optional: true}},
			Run:     cmdRemoteCheck,
		},
		{
			Path:    []string{"remote", "rm"},
			Summary: "Stop pulling from a remote. Its collected records are kept.",
			Args:    []Arg{{Name: "name", Summary: "Remote name."}},
			Run:     cmdRemoteRm,
		},
		{
			Path:    []string{"config", "list"},
			Summary: "List every setting with its value, its recommended value and its meaning.",
			Run: func(c *Ctx) (any, string, error) {
				keys := configKeys(loadConfig())
				var b strings.Builder
				for _, k := range keys {
					fmt.Fprintf(&b, "%-18s %v\n%-18s   %s\n", k.Key, k.Value, "", k.Help)
					if k.Changed {
						fmt.Fprintf(&b, "%-18s   recommended: %v\n", "", k.Default)
					}
				}
				return map[string]any{"path": configPath(), "settings": keys}, b.String(), nil
			},
		},
		{
			Path:    []string{"config", "get"},
			Summary: "Print one setting.",
			Args:    []Arg{{Name: "key", Summary: "Setting name."}},
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				f, err := configField(&cfg, c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"key": c.Arg(0), "value": f.Interface()}, fmt.Sprint(f.Interface()), nil
			},
		},
		{
			Path:       []string{"config", "reset"},
			Summary:    "Put one setting back to its recommended value.",
			Discussion: "`config list` shows each setting's recommended value as `default`, and `changed` when the current value differs.",
			Args:       []Arg{{Name: "key", Summary: "Setting name."}},
			Examples:   []string{"daybook config reset review_cmd"},
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				if c.Arg(0) == "push_detail" && cfg.HeldDetail != "" {
					cfg.HeldDetail = ""
					return map[string]any{"ok": true, "key": "push_detail"}, "This machine sends each day's whole record from the next push on.", saveConfig(cfg)
				}
				if err := configReset(&cfg, c.Arg(0)); err != nil {
					return nil, "", err
				}
				if err := saveConfig(cfg); err != nil {
					return nil, "", err
				}
				if _, err := refreshSchedule(cfg, c.Arg(0)); err != nil {
					return nil, "", err
				}
				f, _ := configField(&cfg, c.Arg(0))
				return map[string]any{"ok": true, "key": c.Arg(0), "value": f.Interface()}, fmt.Sprintf("%s = %v", c.Arg(0), f.Interface()), nil
			},
		},
		{
			Path:       []string{"config", "set"},
			Summary:    "Change one setting.",
			Discussion: "For a list, the value is comma-separated and replaces the list; use `config add` and `config rm` to change one entry. Changing report_times, run_on_login or port re-registers the schedule.",
			Args:       []Arg{{Name: "key", Summary: "Setting name."}, {Name: "value", Summary: "New value."}},
			Examples:   []string{"daybook config set language zh", "daybook config set report_times 18:30,22:30", "daybook config set run_on_login on", "daybook config set summarizer_cmd none"},
			Run:        func(c *Ctx) (any, string, error) { return cmdConfigChange(c, "set") },
		},
		{
			Path:     []string{"config", "add"},
			Summary:  "Add an entry to a list setting.",
			Args:     []Arg{{Name: "key", Summary: "repos, exclude, scan_roots, report_times or disabled_sources."}, {Name: "value", Summary: "Entry to add."}},
			Examples: []string{"daybook config add repos ~/work/infra", "daybook config add exclude ~/personal", "daybook config add disabled_sources lark"},
			Run:      func(c *Ctx) (any, string, error) { return cmdConfigChange(c, "add") },
		},
		{
			Path:    []string{"config", "rm"},
			Summary: "Remove an entry from a list setting.",
			Args:    []Arg{{Name: "key", Summary: "repos, exclude, scan_roots, report_times or disabled_sources."}, {Name: "value", Summary: "Entry to remove."}},
			Run:     func(c *Ctx) (any, string, error) { return cmdConfigChange(c, "rm") },
		},
		{
			Path:    []string{"project", "list"},
			Summary: "List the projects that have been worked on, most recently active first.",
			Discussion: "A project is a git repository found in the collected sessions and commits, named after the repository's main folder, so every worktree of a repository is one project. " +
				"Sessions in a folder that is no repository (the home folder, ~/Code) still go into the report but are not a project; sessions in temporary folders are skipped. " +
				"Wrong or unwanted names are fixed with `project rename` and `project hide`.",
			Run: cmdProjectList,
		},
		{
			Path:    []string{"project", "show"},
			Summary: "Show one project: its roadmap, and what each day's report says about it.",
			Args:    []Arg{{Name: "name", Summary: "Project name, as `project list` prints it."}},
			Opts:    []Opt{{Name: "days", Value: "n", Summary: "Only the newest n days of the timeline. Default 30."}},
			Run:     cmdProjectShow,
		},
		{
			Path:    []string{"project", "roadmap"},
			Summary: "Print, replace or draft a project's roadmap.",
			Discussion: "The roadmap is the user's own Markdown: what is next, in progress and done. With no option it is printed. " +
				"--draft asks the model to update it from the project's history and prints the result without saving, so it can be reviewed; add --save to keep it. " +
				"A draft keeps every planned item of the current roadmap unless the history shows it finished.",
			Args: []Arg{{Name: "name", Summary: "Project name."}},
			Opts: []Opt{
				{Name: "file", Value: "path", Summary: "Replace the roadmap with this file. `-` reads stdin."},
				{Name: "draft", Summary: "Have the model write an updated roadmap. One model call."},
				{Name: "save", Summary: "With --draft, save the result instead of only printing it."},
				{Name: "clear", Summary: "Remove the roadmap."},
			},
			Examples: []string{
				"daybook project roadmap Cadence",
				"daybook project roadmap Cadence --draft",
				`printf '## Next\n- Calendar sync\n' | daybook project roadmap Cadence --file -`,
			},
			Run: cmdProjectRoadmap,
		},
		{
			Path:    []string{"summary", "list"},
			Summary: "List the months, quarters and years that can be summarised, and which already are.",
			Run:     cmdSummaryList,
		},
		{
			Path:    []string{"summary", "show"},
			Summary: "Print the summary of a month, quarter or year.",
			Args:    []Arg{{Name: "period", Summary: "2026, 2026-Q4, 2026-12, or this-quarter, last-quarter, this-year, last-year, this-month, last-month."}},
			Run:     cmdSummaryShow,
		},
		{
			Path:    []string{"summary", "build"},
			Summary: "Write the summary of a month, quarter or year from its daily reports.",
			Discussion: "One model call, made only when asked; nothing is summarised on a schedule. A year is written from its quarters' summaries where they exist, " +
				"so build the quarters first for the best result. Days without a report contribute nothing: fill them in first with `daybook build --from --to`.",
			Args: []Arg{{Name: "period", Summary: "2026, 2026-Q4, 2026-12, or a relative name such as last-quarter."}},
			Opts: []Opt{
				{Name: "force", Summary: "Write it again when one exists, discarding edits."},
			},
			Examples: []string{"daybook summary build last-quarter", "daybook summary build 2026-Q4 --force", "daybook summary build 2026"},
			Run:      cmdSummaryBuild,
		},
		{
			Path:    []string{"summary", "edit"},
			Summary: "Replace a summary with your own text.",
			Args:    []Arg{{Name: "period", Summary: "Period name."}},
			Opts:    []Opt{{Name: "file", Value: "path", Summary: "The new text. `-` reads stdin."}},
			Run:     cmdSummaryEdit,
		},
		{
			Path:    []string{"instructions"},
			Summary: "Show or change your own requirements for how reports are written.",
			Discussion: "Free text, added after the built-in rules and followed where the two disagree: a fixed template, what to leave out, tone, grouping. " +
				"With no option it prints the current text. It applies from the next report; use `daybook build --force` to rewrite an existing one.",
			Opts: []Opt{
				{Name: "set", Value: "text", Summary: "Replace the requirements with this text."},
				{Name: "file", Value: "path", Summary: "Replace them with this file. `-` reads stdin."},
				{Name: "clear", Summary: "Remove them and go back to the built-in rules only."},
			},
			Examples: []string{
				`daybook instructions --set "Group work by OKR. Leave out anything about personal projects. End with tomorrow's plan."`,
				"daybook instructions --file ~/report-template.md",
			},
			Run: cmdInstructions,
		},
		{
			Path:    []string{"update", "check"},
			Summary: "Ask whether a newer version has been released.",
			Run: func(c *Ctx) (any, string, error) {
				info := checkUpdate(loadConfig())
				if info.Error != "" {
					return nil, "", fail("check the network and the update_repo setting", "could not check for updates: %s", info.Error)
				}
				text := "Daybook " + info.Current + " is the newest version."
				if info.Available {
					text = fmt.Sprintf("Daybook %s is available (installed: %s). Install it with `daybook update install`.\n\n%s", info.Latest, info.Current, info.Notes)
				}
				return info, text, nil
			},
		},
		{
			Path:    []string{"update", "install"},
			Summary: "Download the newest version, verify it and install it in place.",
			Discussion: "The download must carry a signature made with the Daybook release key, or nothing is installed. The version being replaced is kept under the data folder's backup directory, along with the one before it. " +
				"Reports, settings and collected records are not touched. Remote collectors are replaced automatically on the next pull.",
			Run: func(c *Ctx) (any, string, error) {
				res, err := applyUpdate(loadConfig())
				if err != nil {
					return nil, "", err
				}
				if res["updated"] != true {
					return res, "Daybook " + Version + " is already the newest version.", nil
				}
				return res, fmt.Sprintf("Updated %v → %v. The previous version is kept at %v.", res["from"], res["version"], res["kept"]), nil
			},
		},
		{
			Path:       []string{"export"},
			Summary:    "Print what this machine did in a period, as JSON. This is what a hub asks a collector for.",
			Discussion: "Reads only this machine and stores nothing.",
			Opts: []Opt{
				{Name: "from", Value: "time", Summary: "Start, RFC 3339."},
				{Name: "to", Value: "time", Summary: "End, RFC 3339."},
			},
			Run: cmdExport,
		},
		{
			Path:    []string{"uninstall"},
			Summary: "Remove the schedule and the skill from this machine. Reports and config are kept.",
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				removeSchedule()
				_ = os.RemoveAll(strings.TrimSuffix(skillPath(cfg), "/SKILL.md"))
				return map[string]any{"ok": true, "kept": homeDir()}, "Removed the schedule and the skill. Your reports are still in " + homeDir() + ".", nil
			},
		},
		{
			Path:    []string{"schema"},
			Summary: "Print every command, argument, option and example as JSON.",
			Run: func(c *Ctx) (any, string, error) {
				s := schema(all)
				b, _ := json.MarshalIndent(s, "", "  ")
				return s, string(b), nil
			},
		},
	}
	all = append(all, themeCommands()...)
	all = append(all, issueCommand(), searchCommand(), statsCommand())
	all = append(all, projectFixCommands()...)
	all = append(all, historyCommand())
	all = append(all, sourceCommands()...)
	all = append(all, letterCommand())
	all = append(all, briefCommands()...)
	all = append(all, kindCommands()...)
	all = append(all, journalCommands()...)
	all = append(all, tagCommands()...)
	all = append(all, toolCommands()...)
	all = append(all, shareCommands()...)
	all = append(all, tokenCommands()...)
	all = append(all, accessCommands()...)
	all = append(all, deviceCommands()...)
	all = append(all, stateCommands()...)
	all = append(all, metricCommands()...)
	all = append(all, boardCommands()...)
	all = append(all, backupCommands()...)
	return all
}

func cmdInit(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	if v := c.Str("role"); v != "" {
		if err := configSet(&cfg, "role", v, "set"); err != nil {
			return nil, "", err
		}
	}
	if v := c.Str("host"); v != "" {
		cfg.Host = v
	}
	if v := c.Str("time"); v != "" {
		if err := configSet(&cfg, "report_times", v, "set"); err != nil {
			return nil, "", err
		}
	}
	if v := c.Str("port"); v != "" {
		if err := configSet(&cfg, "port", v, "set"); err != nil {
			return nil, "", err
		}
	}
	// Choose the AI command line. An explicit choice, now or earlier, is kept;
	// otherwise the first one found on this machine is used.
	if v := c.Str("summarizer"); v != "" {
		cfg.SummarizerCmd = v
		// A hand-picked command line usually means claude is not the entry
		// point here, so the review default would not work either.
		if !fileExists(configPath()) {
			cfg.ReviewCmd = ""
		}
	} else if (cfg.Role == "hub" && !fileExists(configPath())) || cfg.SummarizerCmd == "" {
		if found, ok := detectSummarizer(); ok {
			cfg.SummarizerCmd = found
		}
	}
	ensureScanRoots(&cfg)
	if err := saveConfig(cfg); err != nil {
		return nil, "", err
	}
	var warnings []string
	if !c.Has("no-skill") {
		if err := installSkill(cfg); err != nil {
			warnings = append(warnings, "skill not installed: "+err.Error())
		}
	}
	if cfg.Role == "hub" && !c.Has("no-schedule") {
		if err := installSchedule(cfg); err != nil {
			warnings = append(warnings, "schedule not installed: "+err.Error())
		} else {
			// Give the page a moment to come up before doctor looks for it.
			for i := 0; i < 20 && !serverUp(cfg.Port); i++ {
				time.Sleep(150 * time.Millisecond)
			}
		}
	}
	// A collector that sends to a hub: start what sends again, so that after
	// an update it is the new version that runs.
	if cfg.joined() && pusherInstalled() && !c.Has("no-schedule") {
		warnings = append(warnings, restartKept(cfg)...)
	}
	checks := doctor(cfg, false)
	res := map[string]any{
		"ok": true, "role": cfg.Role, "host": cfg.Host, "home": homeDir(), "version": Version,
		"checks": checks, "warnings": warnings,
	}
	text := fmt.Sprintf("Daybook %s is set up as a %s named %q.\n\n%s", Version, cfg.Role, cfg.Host, renderChecks(checks))
	res["scan_roots"] = cfg.ScanRoots
	if len(cfg.ScanRoots) > 0 {
		n := 0
		for _, r := range cfg.ScanRoots {
			n += len(findRepos(r, cfg.Exclude))
		}
		text += fmt.Sprintf("\nCommits are also looked for in %d repositories under %s. Change with `daybook config set scan_roots ...`.\n", n, strings.Join(cfg.ScanRoots, ", "))
	} else {
		text += "\nNo folders with git repositories were found in your home folder; add one with `daybook config add scan_roots <folder>`.\n"
	}
	if cfg.Role == "hub" {
		res["url"] = pageURL(cfg.Port)
		res["summarizer"] = cfg.SummarizerCmd
		text += fmt.Sprintf("\nReports: %s   First report: daybook build\n", pageURL(cfg.Port))
		if next := serverNextSteps(cfg, runtime.GOOS); next != "" {
			res["next"] = next
			text += "\n" + next
		}
	}
	for _, w := range warnings {
		text += "warning: " + w + "\n"
	}
	return res, text, nil
}

func cmdDoctor(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	checks := doctor(cfg, c.Has("remotes"))
	if c.Has("model") && cfg.Role == "hub" {
		probe := modelCheck(cfg)
		replaced := false
		for i := range checks {
			if checks[i].Name == probe.Name {
				checks[i], replaced = probe, true
			}
		}
		if !replaced {
			checks = append(checks, probe)
		}
	}
	problems := 0
	for _, ch := range checks {
		if ch.State == "problem" {
			problems++
		}
	}
	res := map[string]any{"ok": problems == 0, "problems": problems, "checks": checks}
	if problems > 0 {
		// Still print the full list: the checks are the answer, not an error.
		if c.JSON {
			printJSON(os.Stdout, res)
		} else {
			fmt.Print(renderChecks(checks))
		}
		os.Exit(exitFailure)
	}
	return res, renderChecks(checks), nil
}

func cmdNote(c *Ctx) (any, string, error) {
	text := strings.TrimSpace(c.Arg(0))
	if text == "" {
		return nil, "", usageErr("", "the note is empty.")
	}
	n := Note{ID: newID(), Time: time.Now(), Text: text}
	date := n.Time.Format(dateFmt)
	if c.Has("date") {
		d, err := parseDate(c.Str("date"))
		if err != nil {
			return nil, "", err
		}
		if d != date {
			n.Date = d
		}
		date = d
	}
	if err := appendJSONL(notesPath(), n); err != nil {
		return nil, "", err
	}
	// On a machine that joined a hub a note travels in the machine's record
	// of the day. That is sent now, so that the note is on the hub at once;
	// with the hub out of reach it goes with the next push, as before.
	if cfg := loadConfig(); cfg.joined() {
		day, _ := time.ParseInLocation(dateFmt, date, time.Local)
		back := int(time.Since(day).Hours()/24) + 1
		sent := false
		if back <= 60 {
			_, err := pushOnce(cfg, max(back, 1))
			sent = err == nil
		}
		if !sent {
			return map[string]any{"ok": true, "id": n.ID, "date": date, "sent": false, "detail": "the hub was not reached; it goes with the next push"},
				"Noted for " + date + ". The hub was not reached just now; it goes with the next push.", nil
		}
		return map[string]any{"ok": true, "id": n.ID, "date": date, "sent": true, "detail": "it is on the hub, and reaches the report when that is next written"},
			"Noted for " + date + ", and sent to the hub. It reaches the report when that is next written.", nil
	}
	return map[string]any{"ok": true, "id": n.ID, "date": date, "detail": "it reaches the report at the next build or scheduled run"},
		"Noted for " + date + ". It reaches the report at the next build.", nil
}

// dayInfo is everything known about one day, for `show` and the page.
func dayInfo(cfg Config, date string) map[string]any {
	info := map[string]any{"date": date, "exists": false, "report": "", "path": reportPath(date)}
	if raw, err := os.ReadFile(reportPath(date)); err == nil {
		info["exists"] = true
		info["report"] = string(raw)
		info["title"] = reportTitle(string(raw))
		info["titleGiven"] = givenTitle(string(raw)) != ""
		if meta, ok := readBuildMeta(date); ok {
			info["builtAt"] = meta.BuiltAt
			info["edited"] = meta.Edited || meta.ReportHash != hashOf(raw)
			// What was gathered since the report was written and is not in it.
			in := map[string]bool{}
			for _, id := range meta.Items {
				in[id] = true
			}
			behind := 0
			for _, id := range itemIDs(cfg.applyNames(readRecords(date, cfg.Host))) {
				if !in[id] {
					behind++
				}
			}
			info["behind"] = behind
		} else {
			info["edited"] = true
		}
	}
	type hostSum struct {
		Host     string `json:"host"`
		Sessions int    `json:"sessions"`
		Prompts  int    `json:"prompts"`
		Commits  int    `json:"commits"`
		Notes    int    `json:"notes"`
		Events   int    `json:"events"`
		Tasks    int    `json:"tasks"`
	}
	var hosts []hostSum
	for _, r := range readRecords(date, cfg.Host) {
		h := hostSum{Host: r.Host, Sessions: len(r.Sessions), Commits: len(r.Commits), Notes: len(r.Notes), Events: len(r.Events), Tasks: len(r.Tasks)}
		for _, s := range r.Sessions {
			h.Prompts += len(s.Prompts)
		}
		hosts = append(hosts, h)
	}
	info["material"] = hosts
	info["notes"] = dayNotes(cfg, date)
	info["briefs"] = briefsOn(date)
	return info
}

// onHub calls one of the hub's tools from a collector and reads its answer
// into out. handled is false on a hub, where the command goes on by itself.
func onHub(tool string, args, out any) (handled bool, err error) {
	cfg := loadConfig()
	if !cfg.joined() {
		return false, nil
	}
	raw, err := hubTool(cfg, tool, args)
	if err != nil || out == nil {
		return true, err
	}
	return true, json.Unmarshal(raw, out)
}

func cmdShow(c *Ctx) (any, string, error) {
	date, err := parseDate(c.Arg(0))
	if err != nil {
		return nil, "", err
	}
	// The reports are on the hub: a collector asks it.
	var day struct {
		Has    bool   `json:"has_report"`
		Report string `json:"report_md"`
		Title  string `json:"title"`
		Notes  any    `json:"notes"`
		URL    string `json:"url"`
	}
	if handled, err := onHub("get_day", map[string]any{"date": date}, &day); handled {
		if err != nil {
			return nil, "", err
		}
		info := map[string]any{"date": date, "exists": day.Has, "report": day.Report, "title": day.Title, "notes": day.Notes, "url": day.URL}
		if !day.Has && !c.JSON {
			return nil, "", fail("it is written on the hub: "+day.URL, "there is no report for %s yet.", date)
		}
		return info, day.Report, nil
	}
	info := dayInfo(loadConfig(), date)
	if info["exists"] != true {
		if c.JSON {
			return info, "", nil
		}
		return nil, "", fail("daybook build "+date, "there is no report for %s yet.", date)
	}
	return info, info["report"].(string), nil
}

func cmdDays(c *Ctx) (any, string, error) {
	limit := 30
	if v := c.Str("limit"); v != "" {
		fmt.Sscan(v, &limit)
	}
	var res struct {
		Days []map[string]any `json:"days"`
	}
	if handled, err := onHub("list_days", map[string]any{"limit": limit}, &res); err != nil {
		return nil, "", err
	} else if !handled {
		res.Days = dayList(limit)
	}
	var b strings.Builder
	for _, d := range res.Days {
		mark := "report"
		if d["report"] != true {
			mark = "material only"
		}
		if t, _ := d["title"].(string); t != "" {
			mark = t
		}
		fmt.Fprintf(&b, "%v  %s\n", d["date"], mark)
	}
	if res.Days == nil {
		res.Days = []map[string]any{}
	}
	return map[string]any{"days": res.Days}, b.String(), nil
}

func cmdEdit(c *Ctx) (any, string, error) {
	date, err := parseDate(c.Arg(0))
	if err != nil {
		return nil, "", err
	}
	modes := 0
	for _, m := range []string{"file", "append", "find", "title"} {
		if c.Has(m) {
			modes++
		}
	}
	if modes != 1 || c.Has("find") != c.Has("replace") {
		return nil, "", usageErr("see `daybook edit --help`", "give exactly one of --file, --append, --title, or --find together with --replace.")
	}
	// Shells pass "\n" literally; turn it into a line break so one-line commands can carry Markdown.
	unescape := func(s string) *string { s = strings.ReplaceAll(s, `\n`, "\n"); return &s }
	var e reportEdit
	switch {
	case c.Has("title"):
		t := c.Str("title")
		e.Title = &t
	case c.Has("file"):
		var raw []byte
		if c.Str("file") == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(c.Str("file"))
		}
		if err != nil {
			return nil, "", fail("", "cannot read the new report: %v", err)
		}
		text := string(raw)
		e.Text = &text
	case c.Has("append"):
		e.Append = unescape(c.Str("append"))
	default:
		e.Find, e.Replace = unescape(c.Str("find")), unescape(c.Str("replace"))
	}
	// On a collector the report is the hub's, and is changed there.
	var saved struct {
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	args := map[string]any{"date": date}
	raw, _ := json.Marshal(e)
	_ = json.Unmarshal(raw, &args)
	args["date"] = date
	if handled, err := onHub("update_report", args, &saved); handled {
		if err != nil {
			return nil, "", err
		}
		return map[string]any{"ok": true, "date": date, "title": saved.Title, "url": saved.URL}, "Saved on the hub: " + saved.URL, nil
	}
	if err := editReport(date, e, cliAuthor()); err != nil {
		return nil, "", err
	}
	if e.Title != nil {
		title := dayTitle(date)
		return map[string]any{"ok": true, "date": date, "title": title}, date + "  " + title, nil
	}
	return map[string]any{"ok": true, "date": date, "path": reportPath(date)}, "Saved " + reportPath(date), nil
}

// rangeOf reads a single date, or --from/--to, into a list of days.
func rangeOf(c *Ctx) ([]string, error) {
	if c.Has("from") || c.Has("to") {
		if c.Arg(0) != "" {
			return nil, usageErr("", "give a date or a --from/--to range, not both.")
		}
		to, err := parseDate(c.Str("to"))
		if err != nil {
			return nil, err
		}
		from := to
		if c.Has("from") {
			if from, err = parseDate(c.Str("from")); err != nil {
				return nil, err
			}
		}
		if from > to {
			return nil, usageErr("", "--from %s is after --to %s.", from, to)
		}
		return datesBetween(from, to), nil
	}
	d, err := parseDate(c.Arg(0))
	if err != nil {
		return nil, err
	}
	return []string{d}, nil
}

func requireHub(cfg Config) error {
	if cfg.Role != "hub" {
		return fail("reports are written on the hub; here use `daybook note`", "this machine is a collector.")
	}
	return nil
}

// buildDates builds each day in turn. With progress, a range reports each day
// on stderr as it finishes, and the text is a tally instead of the full list.
func buildDates(cfg Config, dates []string, force, noModel, collect, progress bool) (map[string]any, string, error) {
	res := map[string]any{}
	if collect {
		res["collected"] = syncDates(cfg, dates)
	}
	var results []BuildResult
	var b strings.Builder
	var firstErr error
	progress = progress && len(dates) > 1
	tally := map[string]int{}
	for i, d := range dates {
		r, err := buildDay(cfg, d, force, noModel)
		if err != nil {
			r.Action, r.Detail = "failed", err.Error()
			if firstErr == nil {
				firstErr = err
			}
		}
		results = append(results, r)
		tally[r.Action]++
		line := fmt.Sprintf("%s  %-9s %s\n", r.Date, r.Action, r.Detail)
		if progress {
			fmt.Fprintf(os.Stderr, "[%d/%d] %s", i+1, len(dates), line)
		}
		if !progress || r.Action == "failed" {
			b.WriteString(line)
		}
	}
	if progress {
		var parts []string
		for _, a := range []string{"written", "rewritten", "appended", "unchanged", "empty", "failed"} {
			if tally[a] > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", tally[a], a))
			}
		}
		fmt.Fprintf(&b, "%d days: %s\n", len(dates), strings.Join(parts, ", "))
	}
	if n := tally["failed"]; n > 0 && len(dates) > 1 && !force {
		res["hint"] = "run the same command again: days already written are skipped"
		fmt.Fprintf(&b, "%d failed; run the same command again: days already written are skipped.\n", n)
	}
	state := loadState()
	state.LastBuildError, state.LastBuildCmd = "", ""
	if firstErr != nil {
		state.LastBuildError, state.LastBuildCmd = firstErr.Error(), cfg.SummarizerCmd
	}
	_ = writeJSON(statePath(), state)
	res["days"] = results
	res["ok"] = firstErr == nil
	if firstErr != nil && len(dates) == 1 {
		return nil, "", firstErr
	}
	return res, b.String(), nil
}

func cmdBuild(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	if err := requireHub(cfg); err != nil {
		return nil, "", err
	}
	dates, err := rangeOf(c)
	if err != nil {
		return nil, "", err
	}
	return buildDates(cfg, dates, c.Has("force"), c.Has("no-model"), !c.Has("no-collect"), !c.JSON)
}

func cmdCollect(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	dates, err := rangeOf(c)
	if err != nil {
		return nil, "", err
	}
	res := syncDates(cfg, dates)
	var b strings.Builder
	for name, s := range res.Sources {
		fmt.Fprintf(&b, "%-10s %-8s %d %s\n", name, s.State, s.Count, s.Detail)
	}
	for name, s := range res.Remotes {
		fmt.Fprintf(&b, "@%-9s %-8s %d %s\n", name, s.State, s.Count, s.Detail)
	}
	return res, b.String(), nil
}

func cmdRun(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	if err := requireHub(cfg); err != nil {
		return nil, "", err
	}
	// One run at a time. A second one waits, so that it can tell whether the
	// first already did its work.
	release, err := lockFile("run.lock")
	if err != nil {
		return nil, "", err
	}
	defer release()
	if c.Has("if-due") {
		if due := lastDue(cfg.ReportTimes, time.Now()); !loadState().CaughtUp.Before(due) {
			text := "Nothing to catch up on: the run due at " + due.Format("2006-01-02 15:04") + " is done."
			return map[string]any{"ok": true, "skipped": true, "due": due}, text, nil
		}
		waitForNetwork(2 * time.Minute)
	}
	if c.Has("close") {
		if !closeDue(loadState(), time.Now()) {
			return map[string]any{"ok": true, "skipped": true}, "Nothing to close: every day that is over is up to date.", nil
		}
		waitForNetwork(2 * time.Minute)
	}
	if cfg.UpdateCheck != "off" {
		checkUpdate(cfg) // only looks; installing is the user's decision
	}
	now := time.Now()
	from := now.AddDate(0, 0, -max(cfg.CatchupDays, 0)).Format(dateFmt)
	res, text, err := buildDates(cfg, datesBetween(from, now.Format(dateFmt)), false, c.Has("no-model"), true, !c.JSON)
	if err == nil && res["ok"] == true {
		state := loadState()
		state.CaughtUp = now
		if d := closedBy(now); d > state.Closed {
			state.Closed = d
		}
		_ = writeJSON(statePath(), state)
	}
	return res, text, err
}

// closeGrace is how long after midnight a day is taken to be over. A
// collector sends every quarter of an hour, so by then what was done just
// before midnight has arrived.
const closeGrace = 20 * time.Minute

// closedBy is the last day a run starting at t leaves closed: the latest one
// that was over, with the grace, when it started.
func closedBy(t time.Time) string { return t.Add(-closeGrace).AddDate(0, 0, -1).Format(dateFmt) }

// closeDue reports whether a day has ended that no run has brought up to date
// since. A report is written at the report times, and work goes on after the
// last of them: this is what gets the evening into the day's report, once,
// after midnight, or whenever the machine is next on.
func closeDue(st State, now time.Time) bool { return st.Closed < closedBy(now) }

// writerAround reports whether a run started now could write. A hub that has
// a device write for it waits for that device rather than asking, waiting
// twelve minutes and failing every half hour of the night.
func writerAround(cfg Config, now time.Time) bool {
	if cfg.Role != "hub" || cfg.SummarizerDevice == "" {
		return true
	}
	d, ok := deviceNamed(cfg.SummarizerDevice)
	return ok && now.Sub(d.LastSeen) < 2*time.Minute
}

func cmdExport(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	to := time.Now()
	from := to.AddDate(0, 0, -1)
	var err error
	if c.Has("from") {
		if from, err = time.Parse(time.RFC3339, c.Str("from")); err != nil {
			return nil, "", usageErr("", "--from is not an RFC 3339 time: %q.", c.Str("from"))
		}
	}
	if c.Has("to") {
		if to, err = time.Parse(time.RFC3339, c.Str("to")); err != nil {
			return nil, "", usageErr("", "--to is not an RFC 3339 time: %q.", c.Str("to"))
		}
	}
	cfg.Role = "collector" // export never reads the hub-only sources
	b := gatherLocal(cfg, from, to)
	// To-dos queued here by a version that still had `daybook todo`; the hub
	// keeps them as notes. Older than two months, they went long ago.
	cutoff := time.Now().AddDate(0, -2, 0)
	var todos []Todo
	for _, t := range b.Todos {
		if t.Time.After(cutoff) {
			todos = append(todos, t)
		}
	}
	b.Todos = todos
	raw, _ := json.MarshalIndent(b, "", "  ")
	return b, string(raw), nil
}

func cmdRemoteAdd(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	if err := requireHub(cfg); err != nil {
		return nil, "", err
	}
	res, err := remoteAdd(&cfg, c.Arg(0), c.Str("name"), c.Str("binary"))
	if err != nil {
		return nil, "", err
	}
	return res, fmt.Sprintf("Added %s as %q. It is pulled on every run; try `daybook collect`.", c.Arg(0), res["name"]), nil
}

func cmdRemoteList(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	state := loadState()
	type row struct {
		Remote
		RemoteStatus
	}
	rows := []row{}
	var b strings.Builder
	for _, r := range cfg.Remotes {
		st := state.Remotes[r.Name]
		rows = append(rows, row{r, st})
		last := "never pulled"
		if !st.LastOK.IsZero() {
			last = "last pulled " + st.LastOK.Format("2006-01-02 15:04")
		}
		if st.LastError != "" {
			last += ", last error: " + st.LastError
		}
		fmt.Fprintf(&b, "%-14s %-28s %s\n", r.Name, r.Target, last)
	}
	if len(rows) == 0 {
		b.WriteString("No remotes. Add one with `daybook remote add user@host`.")
	}
	return map[string]any{"remotes": rows}, b.String(), nil
}

func cmdRemoteCheck(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	var checks []Check
	for _, r := range cfg.Remotes {
		if c.Arg(0) == "" || c.Arg(0) == r.Name {
			checks = append(checks, checkRemote(r))
		}
	}
	if len(checks) == 0 {
		return nil, "", fail("daybook remote list", "no remote called %q.", c.Arg(0))
	}
	return map[string]any{"checks": checks}, renderChecks(checks), nil
}

func cmdRemoteRm(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	var kept []Remote
	for _, r := range cfg.Remotes {
		if r.Name != c.Arg(0) {
			kept = append(kept, r)
		}
	}
	if len(kept) == len(cfg.Remotes) {
		return nil, "", fail("daybook remote list", "no remote called %q.", c.Arg(0))
	}
	cfg.Remotes = kept
	if err := saveConfig(cfg); err != nil {
		return nil, "", err
	}
	return map[string]any{"ok": true}, "Removed. Records already collected from it are kept.", nil
}

func cmdConfigChange(c *Ctx, op string) (any, string, error) {
	cfg := loadConfig()
	key := c.Arg(0)
	if err := configSet(&cfg, key, c.Arg(1), op); err != nil {
		return nil, "", err
	}
	if err := saveConfig(cfg); err != nil {
		return nil, "", err
	}
	note := ""
	// The run carries the times, and the server the port and the address it
	// listens on, so they are re-registered.
	done, err := refreshSchedule(cfg, key)
	restarted := false
	if (key == "port" || key == "listen" || key == "bind") && cfg.Role == "hub" && scheduleInstalled() {
		done, err = true, installSchedule(cfg)
		restarted = key != "port"
	}
	if err != nil {
		note = " (schedule not updated: " + err.Error() + ")"
	} else if restarted {
		note = " (the page was started again to listen there)"
	} else if done {
		note = " (schedule updated)"
	}
	f, _ := configField(&cfg, key)
	return map[string]any{"ok": true, "key": key, "value": f.Interface()}, fmt.Sprintf("%s = %v%s", key, f.Interface(), note), nil
}

func cmdInstructions(c *Ctx) (any, string, error) {
	modes := 0
	for _, m := range []string{"set", "file", "clear"} {
		if c.Has(m) {
			modes++
		}
	}
	if modes > 1 {
		return nil, "", usageErr("see `daybook instructions --help`", "give only one of --set, --file and --clear.")
	}
	path := instructionsPath()
	switch {
	case c.Has("clear"):
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return nil, "", err
		}
	case c.Has("set"), c.Has("file"):
		text := strings.ReplaceAll(c.Str("set"), `\n`, "\n")
		if c.Has("file") {
			var raw []byte
			var err error
			if c.Str("file") == "-" {
				raw, err = io.ReadAll(os.Stdin)
			} else {
				raw, err = os.ReadFile(expandPath(c.Str("file")))
			}
			if err != nil {
				return nil, "", fail("", "cannot read the requirements: %v", err)
			}
			text = string(raw)
		}
		if strings.TrimSpace(text) == "" {
			return nil, "", usageErr("use --clear to remove them", "the requirements are empty.")
		}
		if err := writeFile(path, []byte(strings.TrimSpace(text)+"\n")); err != nil {
			return nil, "", err
		}
	}
	raw, _ := os.ReadFile(path)
	text := strings.TrimSpace(string(raw))
	shown := text
	if shown == "" {
		shown = "No requirements of your own; reports follow the built-in rules. Add some with `daybook instructions --set \"...\"`."
	}
	return map[string]any{"ok": true, "path": path, "instructions": text}, shown, nil
}

func cmdProjectList(c *Ctx) (any, string, error) {
	// The projects are made from the reports, which are on the hub.
	var res struct {
		Projects []ProjectSummary `json:"projects"`
	}
	if handled, err := onHub("list_projects", nil, &res); err != nil {
		return nil, "", err
	} else if !handled {
		res.Projects = listProjects(loadConfig())
	}
	projects := res.Projects
	if projects == nil {
		projects = []ProjectSummary{}
	}
	var b strings.Builder
	for _, p := range projects {
		mark := ""
		if p.HasRoadmap {
			mark = "  roadmap"
		}
		fmt.Fprintf(&b, "%-28s %3d days  %s → %s  %d prompts, %d commits%s\n", p.Name, p.Days, p.First, p.Last, p.Prompts, p.Commits, mark)
	}
	if len(projects) == 0 {
		b.WriteString("No projects yet. They appear after the first `daybook build` or `daybook collect`.")
	}
	return map[string]any{"projects": projects}, b.String(), nil
}

func cmdProjectShow(c *Ctx) (any, string, error) {
	limit := 30
	if v := c.Str("days"); v != "" {
		fmt.Sscan(v, &limit)
	}
	var d ProjectDetail
	if handled, err := onHub("get_project", map[string]any{"name": c.Arg(0), "days": limit}, &d); err != nil {
		return nil, "", err
	} else if !handled {
		if d, err = projectView(loadConfig(), c.Arg(0), limit); err != nil {
			return nil, "", err
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n%d days, %s → %s, %d prompts, %d commits\n", d.Name, d.Days, d.First, d.Last, d.Prompts, d.Commits)
	if strings.TrimSpace(d.Roadmap) != "" {
		fmt.Fprintf(&b, "\n%s\n", strings.TrimSpace(d.Roadmap))
	}
	for _, p := range d.Paths {
		fmt.Fprintf(&b, "path: %s (%s)\n", p.Path, p.Host)
	}
	for _, day := range d.Timeline {
		fmt.Fprintf(&b, "\n%s  (%d prompts, %d commits)\n", day.Date, day.Prompts, day.Commits)
		for _, l := range day.Lines {
			b.WriteString(l + "\n")
		}
		if len(day.Lines) == 0 && len(day.Raw) > 0 {
			b.WriteString("(the report has no section for it; recorded that day:)\n")
			for _, l := range day.Raw {
				b.WriteString("- " + l + "\n")
			}
		}
	}
	return d, b.String(), nil
}

func cmdProjectRoadmap(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	name := c.Arg(0)
	var d ProjectDetail
	if cfg.joined() {
		// The roadmap is kept on the hub, with the reports it is drawn from.
		if _, err := onHub("get_project", map[string]any{"name": name, "days": 1}, &d); err != nil {
			return nil, "", err
		}
	} else {
		var ok bool
		if d, ok = projectDetail(cfg, name); !ok {
			return nil, "", noProject(name)
		}
	}
	// save puts a roadmap in place, here or on the hub.
	save := func(text, by, action string) error {
		if cfg.joined() {
			args := map[string]any{"name": name, "roadmap_md": text}
			if strings.TrimSpace(text) == "" {
				args = map[string]any{"name": name, "clear": true}
			}
			_, err := onHub("write_roadmap", args, nil)
			return err
		}
		return saveRoadmap(cfg, name, text, by, action)
	}
	modes := 0
	for _, m := range []string{"file", "draft", "clear"} {
		if c.Has(m) {
			modes++
		}
	}
	if modes > 1 || (c.Has("save") && !c.Has("draft")) {
		return nil, "", usageErr("see `daybook project roadmap --help`", "give one of --file, --draft and --clear; --save goes with --draft.")
	}
	res := map[string]any{"ok": true, "project": name, "path": roadmapPath(name), "saved": false}
	text := d.Roadmap
	switch {
	case c.Has("clear"):
		if err := save("", cliAuthor(), "cleared"); err != nil {
			return nil, "", err
		}
		text, res["saved"] = "", true
	case c.Has("file"):
		var raw []byte
		var err error
		if c.Str("file") == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(expandPath(c.Str("file")))
		}
		if err != nil {
			return nil, "", fail("", "cannot read the roadmap: %v", err)
		}
		if strings.TrimSpace(string(raw)) == "" {
			return nil, "", usageErr("use --clear to remove it", "the roadmap is empty.")
		}
		if err := save(string(raw), cliAuthor(), "edited"); err != nil {
			return nil, "", err
		}
		text, res["saved"] = string(raw), true
	case c.Has("draft"):
		if cfg.joined() {
			// The hub's own model drafts it, from the history it holds.
			var out struct {
				Text string `json:"roadmap_md"`
			}
			if _, err := onHub("draft_roadmap", map[string]any{"name": name, "save": c.Has("save")}, &out); err != nil {
				return nil, "", err
			}
			text, res["saved"] = out.Text, c.Has("save")
			break
		}
		draft, err := draftRoadmap(cfg, name)
		if err != nil {
			return nil, "", err
		}
		text = draft
		if c.Has("save") {
			if err := saveRoadmap(cfg, name, draft, byAI, "drafted"); err != nil {
				return nil, "", err
			}
			res["saved"] = true
		}
	}
	text = strings.TrimSpace(text)
	res["roadmap"] = text
	shown := text
	if shown == "" {
		shown = "No roadmap for " + name + " yet. Draft one with `daybook project roadmap " + name + " --draft`."
	}
	return res, shown, nil
}

func cmdSummaryList(c *Ctx) (any, string, error) {
	var res struct {
		Periods []PeriodInfo `json:"periods"`
	}
	if handled, err := onHub("list_summaries", nil, &res); err != nil {
		return nil, "", err
	} else if !handled {
		res.Periods = listPeriods()
	}
	periods := res.Periods
	if periods == nil {
		periods = []PeriodInfo{}
	}
	var b strings.Builder
	for _, p := range periods {
		state := "not written"
		if p.Exists {
			state = "written"
		}
		fmt.Fprintf(&b, "%-9s %s → %s  %3d daily reports  %s\n", p.Name, p.From, p.To, p.Reports, state)
	}
	if len(periods) == 0 {
		b.WriteString("Nothing to summarise yet: there are no daily reports.")
	}
	return map[string]any{"periods": periods}, b.String(), nil
}

func cmdSummaryShow(c *Ctx) (any, string, error) {
	var v summaryView
	if handled, err := onHub("get_summary", map[string]any{"period": c.Arg(0)}, &v); err != nil {
		return nil, "", err
	} else if !handled {
		if v, err = readSummary(c.Arg(0)); err != nil {
			return nil, "", err
		}
	}
	p := v.Period
	res := map[string]any{"period": p, "exists": v.Exists, "summary": v.Text, "reports": v.Reports}
	if !v.Exists {
		if c.JSON {
			return res, "", nil
		}
		return nil, "", fail("daybook summary build "+p.Name, "there is no summary for %s yet.", p.Name)
	}
	return res, v.Text, nil
}

func cmdSummaryBuild(c *Ctx) (any, string, error) {
	cfg := loadConfig()
	// The reports and the model that reads them are on the hub.
	var out struct {
		Period string `json:"period"`
		Text   string `json:"summary_md"`
	}
	if handled, err := onHub("generate_summary", map[string]any{"period": c.Arg(0), "force": c.Has("force")}, &out); err != nil {
		return nil, "", err
	} else if handled {
		return map[string]any{"ok": true, "period": out.Period, "summary": out.Text}, out.Text, nil
	}
	if err := requireHub(cfg); err != nil {
		return nil, "", err
	}
	p, err := parsePeriod(c.Arg(0))
	if err != nil {
		return nil, "", err
	}
	res, err := buildSummary(cfg, p, c.Has("force"))
	if err != nil {
		return nil, "", err
	}
	return res, res["summary"].(string), nil
}

func cmdSummaryEdit(c *Ctx) (any, string, error) {
	p, err := parsePeriod(c.Arg(0))
	if err != nil {
		return nil, "", err
	}
	if !c.Has("file") {
		return nil, "", usageErr("daybook summary edit "+p.Name+" --file -", "give the new text with --file.")
	}
	var raw []byte
	if c.Str("file") == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(expandPath(c.Str("file")))
	}
	if err != nil {
		return nil, "", fail("", "cannot read the new text: %v", err)
	}
	if handled, err := onHub("write_summary", map[string]any{"period": p.Name, "summary_md": string(raw)}, nil); err != nil {
		return nil, "", err
	} else if handled {
		return map[string]any{"ok": true, "period": p.Name}, "Saved the review of " + p.Name + " on the hub.", nil
	}
	if _, err := writeSummary(p.Name, string(raw), cliAuthor()); err != nil {
		return nil, "", err
	}
	return map[string]any{"ok": true, "period": p.Name, "path": summaryPath(p.Name)}, "Saved " + summaryPath(p.Name), nil
}
