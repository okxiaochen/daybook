package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// Source commands add material from tools Daybook does not read by itself. A
// source is any command that prints one JSON object per line. The contract is
// in the help of `source add`, so an agent can write one without this code.

const sourceContract = `The command runs under "sh -c" on every collection, for up to 5 minutes, with the period in $DAYBOOK_FROM and $DAYBOOK_TO (RFC 3339; the end is not included; it may span several days). ` +
	`It prints one JSON object per line on stdout:

{"id":"mr-42","t":"2026-12-19T15:04:05+08:00","kind":"Merged merge requests","project":"web","text":"MR 42: faster search"}

id: the same every time for the same item, so it is not counted as new again. ` +
	`t: when it happened, RFC 3339 or YYYY-MM-DD; items outside the period are dropped. ` +
	`kind: the heading it is listed under. ` +
	`text: what happened, one line, cut at 300 characters. ` +
	`project: optional; the project it belongs to, as "daybook project list" prints it. The item then follows that project's renaming and is left out when the project is hidden.

What it prints is sent to the AI command as material for the report, so print no secrets.`

// runSource runs one source command. It returns the items inside [from, to)
// and, for each other line, why it was not used. A command that fails still
// delivers what it printed before that.
func runSource(cfg Config, line string, from, to time.Time) (items []Extra, unused []string, err error) {
	env := append(modelEnv(cfg),
		"DAYBOOK_FROM="+from.Format(time.RFC3339),
		"DAYBOOK_TO="+to.Format(time.RFC3339))
	raw, err := runToolIn(5*time.Minute, nil, homeDir(), env, "sh", "-c", line)
	for _, text := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(text) == "" {
			continue
		}
		skip := func(why string) { unused = append(unused, why+": "+cut(text, 160)) }
		var rec struct {
			ID      string `json:"id"`
			T       string `json:"t"`
			Kind    string `json:"kind"`
			Project string `json:"project"`
			Text    string `json:"text"`
		}
		if json.Unmarshal([]byte(text), &rec) != nil {
			skip("not a JSON object with text values")
			continue
		}
		if rec.ID == "" || rec.T == "" || rec.Kind == "" || rec.Text == "" {
			skip("id, t, kind and text are all needed")
			continue
		}
		t, terr := time.Parse(time.RFC3339, rec.T)
		if terr != nil {
			t, terr = time.ParseInLocation(dateFmt, rec.T, time.Local)
		}
		if terr != nil {
			skip("t is neither RFC 3339 nor YYYY-MM-DD")
			continue
		}
		if t.Before(from) || !t.Before(to) {
			skip("outside the period")
			continue
		}
		items = append(items, Extra{ID: rec.ID, Time: t, Kind: rec.Kind, Project: rec.Project, Text: cut(rec.Text, 300)})
	}
	return items, unused, err
}

// builtinSources are the sources Daybook reads by itself, as disabled_sources
// names them.
var builtinSources = [][2]string{
	{"claude", "Claude Code sessions"},
	{"codex", "Codex sessions"},
	{"cursor", "Cursor chats"},
	{"git", "commits and version tags"},
	{"lark", "Lark calendar"},
	{"cadence", "tasks finished in Cadence"},
}

// sourceTry is what a trial run of one command gave.
type sourceTry struct {
	Command string   `json:"command"`
	Items   []Extra  `json:"items"`
	Unused  []string `json:"unused"`
	Error   string   `json:"error,omitempty"`
}

func trySource(cfg Config, line string, from, to time.Time) sourceTry {
	r := sourceTry{Command: line, Items: []Extra{}, Unused: []string{}}
	items, unused, err := runSource(cfg, line, from, to)
	r.Items, r.Unused = append(r.Items, items...), append(r.Unused, unused...)
	if err != nil {
		r.Error = err.Error()
	}
	return r
}

func (r sourceTry) text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n  %d items, %d lines not used\n", r.Command, len(r.Items), len(r.Unused))
	for _, x := range r.Items[:min(10, len(r.Items))] {
		project := ""
		if x.Project != "" {
			project = "[" + x.Project + "] "
		}
		fmt.Fprintf(&b, "  + %s  %s: %s%s\n", x.Time.In(time.Local).Format("2006-01-02 15:04"), x.Kind, project, x.Text)
	}
	if n := len(r.Items) - 10; n > 0 {
		fmt.Fprintf(&b, "  + and %d more\n", n)
	}
	for _, u := range r.Unused[:min(5, len(r.Unused))] {
		fmt.Fprintf(&b, "  - %s\n", u)
	}
	if r.Error != "" {
		fmt.Fprintf(&b, "  failed: %s\n", r.Error)
	}
	return b.String()
}

// refuseInChat keeps the page's assistant from running a command of its own
// choice through a source: it may run every daybook command without asking.
func refuseInChat(hint string) error {
	if os.Getenv("DAYBOOK_CHAT") != "1" {
		return nil
	}
	return fail(hint, "a source command is run or changed only with the user's click: propose it instead.")
}

func sourceCommands() []*Cmd {
	return []*Cmd{
		{
			Path:       []string{"source", "list"},
			Summary:    "List where the material comes from: the built-in sources and your own commands.",
			Discussion: "A built-in source is turned off with `daybook config add disabled_sources <name>` and on with `config rm`. `daybook doctor` says whether each one works.",
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				var b strings.Builder
				builtin := []map[string]any{}
				for _, s := range builtinSources {
					state := "on"
					if cfg.disabled(s[0]) {
						state = "off"
					}
					builtin = append(builtin, map[string]any{"name": s[0], "reads": s[1], "enabled": state == "on"})
					fmt.Fprintf(&b, "%-8s %-3s  %s\n", s[0], state, s[1])
				}
				for _, line := range cfg.SourceCmds {
					fmt.Fprintf(&b, "command  on   %s\n", line)
				}
				if len(cfg.SourceCmds) == 0 {
					b.WriteString("\nNo commands of your own. `daybook source add --help` says how to write one.\n")
				}
				return map[string]any{"builtin": builtin, "commands": append([]string{}, cfg.SourceCmds...)}, b.String(), nil
			},
		},
		{
			Path:    []string{"source", "add"},
			Summary: "Add material from another tool (merge requests, tickets, documents, meetings) with a command of yours.",
			Discussion: sourceContract + "\n\nThe command is tried on the last 7 days first and added only if it succeeds and its lines can be used. Printing nothing is fine. " +
				"Give an absolute path; put anything longer, or with a comma in it, in a script file.",
			Args:     []Arg{{Name: "command", Summary: "The command line, quoted as one word."}},
			Examples: []string{"daybook source add ~/bin/merged-mrs.sh"},
			Run: func(c *Ctx) (any, string, error) {
				line := strings.TrimSpace(c.Arg(0))
				if err := refuseInChat(`daybook propose setting source_cmds "<command>" --op add --why "..."`); err != nil {
					return nil, "", err
				}
				if line == "" || strings.Contains(line, ",") {
					// Lists are typed with commas between the entries, here and on the page.
					return nil, "", usageErr("put it in a script file and add that", "a source command cannot be empty or contain a comma.")
				}
				cfg := loadConfig()
				if contains(cfg.SourceCmds, line) {
					return map[string]any{"ok": true, "added": false, "commands": cfg.SourceCmds}, "It is already there.", nil
				}
				from, to, _ := dayWindow(time.Now().Format(dateFmt))
				try := trySource(cfg, line, from.AddDate(0, 0, -6), to)
				wrong := 0
				for _, u := range try.Unused {
					if !strings.HasPrefix(u, "outside the period") {
						wrong++
					}
				}
				if try.Error != "" || wrong > 0 {
					return nil, "", fail("fix it, and check with `daybook source test \"<command>\"`; the format is in `daybook source add --help`", "not added.\n%s", try.text())
				}
				// Read again: the trial can take minutes.
				cfg = loadConfig()
				if err := configSet(&cfg, "source_cmds", line, "add"); err != nil {
					return nil, "", err
				}
				if err := saveConfig(cfg); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "added": true, "commands": cfg.SourceCmds, "trial": try}, "Added; it is read from the next collection on.\n" + try.text(), nil
			},
		},
		{
			Path:       []string{"source", "test"},
			Summary:    "Run a source command and show what a report would get from it. Saves nothing.",
			Discussion: "Without a command, the ones already added are run. Each line that cannot be used is shown with the reason.\n\n" + sourceContract,
			Args:       []Arg{{Name: "command", Summary: "The command line, quoted as one word.", Optional: true}},
			Opts: []Opt{
				{Name: "from", Value: "date", Summary: "First day. Default: 6 days before --to."},
				{Name: "to", Value: "date", Summary: "Last day. Default today."},
			},
			Examples: []string{"daybook source test ~/bin/merged-mrs.sh --from 2026-12-01"},
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				lines := cfg.SourceCmds
				if line := strings.TrimSpace(c.Arg(0)); line != "" {
					if !contains(lines, line) {
						if err := refuseInChat(`daybook propose run --cmd "daybook source test '<command>'" --why "..."`); err != nil {
							return nil, "", err
						}
					}
					lines = []string{line}
				}
				last, err := parseDate(c.Str("to"))
				if err != nil {
					return nil, "", err
				}
				from, to, _ := dayWindow(last)
				from = from.AddDate(0, 0, -6)
				if c.Has("from") {
					first, err := parseDate(c.Str("from"))
					if err != nil {
						return nil, "", err
					}
					if from, _, _ = dayWindow(first); !from.Before(to) {
						return nil, "", usageErr("", "--from %s is after --to %s.", first, last)
					}
				}
				if len(lines) == 0 {
					return nil, "", fail("daybook source add --help", "no source command is configured.")
				}
				tries, ok := []sourceTry{}, true
				var b strings.Builder
				for _, line := range lines {
					r := trySource(cfg, line, from, to)
					ok = ok && r.Error == ""
					tries = append(tries, r)
					b.WriteString(r.text())
				}
				return map[string]any{"ok": ok, "from": from, "to": to, "results": tries}, b.String(), nil
			},
		},
		{
			Path:       []string{"source", "rm"},
			Summary:    "Stop using a source command. What it collected so far is kept.",
			Discussion: "The command itself, a script for instance, is not deleted.",
			Args:       []Arg{{Name: "command", Summary: "The command line as `source list` prints it."}},
			Run: func(c *Ctx) (any, string, error) {
				line := strings.TrimSpace(c.Arg(0))
				if err := refuseInChat(`daybook propose setting source_cmds "<command>" --op rm --why "..."`); err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				kept := []string{}
				for _, l := range cfg.SourceCmds {
					if l != line {
						kept = append(kept, l)
					}
				}
				if len(kept) == len(cfg.SourceCmds) {
					return nil, "", fail("daybook source list", "there is no source command %q.", line)
				}
				cfg.SourceCmds = kept
				if err := saveConfig(cfg); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "commands": kept}, "Removed.", nil
			},
		},
	}
}

func sortExtras(xs []Extra) {
	sort.Slice(xs, func(i, j int) bool {
		if !xs[i].Time.Equal(xs[j].Time) {
			return xs[i].Time.Before(xs[j].Time)
		}
		return xs[i].ID < xs[j].ID
	})
}
