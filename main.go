// Daybook is a work journal that writes itself.
//
// The command surface is declared once, in commands(), and both `--help` and
// `daybook schema` are generated from it, so an agent can learn the whole
// tool from a single call and the two can never drift.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	// The time zones travel with the binary: a small server image has none.
	_ "time/tzdata"
)

// Version is overridden at release time with -ldflags "-X main.Version=...".
var Version = "0.1.0-dev"

// Exit codes: 0 success, 1 failure, 2 malformed command line.
const (
	exitFailure = 1
	exitUsage   = 2
)

// CLIError is an error an agent can act on: what went wrong and the command
// that would fix it.
type CLIError struct {
	Msg  string
	Hint string
	Code int
	// HTTP is the status the API answers with, when the usual one (400 for a
	// malformed request, 500 for a failure) says too little.
	HTTP int
}

func (e *CLIError) Error() string { return e.Msg }

func fail(hint, format string, a ...any) error {
	return &CLIError{Msg: fmt.Sprintf(format, a...), Hint: hint, Code: exitFailure}
}

func usageErr(hint, format string, a ...any) error {
	return &CLIError{Msg: fmt.Sprintf(format, a...), Hint: hint, Code: exitUsage}
}

// Opt declares one option. An empty Value makes it a boolean flag.
type Opt struct {
	Name    string `json:"name"`
	Value   string `json:"value,omitempty"`
	Summary string `json:"summary"`
	Repeat  bool   `json:"repeatable,omitempty"`
}

// Arg declares one positional argument.
type Arg struct {
	Name     string `json:"name"`
	Summary  string `json:"summary"`
	Optional bool   `json:"optional,omitempty"`
	// Rest takes every remaining word; only the last argument may.
	Rest bool `json:"rest,omitempty"`
}

// Cmd declares one command.
type Cmd struct {
	Path       []string `json:"path"`
	Summary    string   `json:"summary"`
	Discussion string   `json:"discussion,omitempty"`
	Args       []Arg    `json:"arguments,omitempty"`
	Opts       []Opt    `json:"options,omitempty"`
	Examples   []string `json:"examples,omitempty"`

	// Run returns the JSON result and the plain-text rendering of it.
	Run func(c *Ctx) (any, string, error) `json:"-"`
}

func (c *Cmd) name() string { return "daybook " + strings.Join(c.Path, " ") }

func (c *Cmd) usage() string {
	var b strings.Builder
	b.WriteString(c.name())
	for _, a := range c.Args {
		if a.Optional {
			fmt.Fprintf(&b, " [<%s>]", a.Name)
		} else {
			fmt.Fprintf(&b, " <%s>", a.Name)
		}
	}
	for _, o := range c.Opts {
		if o.Value == "" {
			fmt.Fprintf(&b, " [--%s]", o.Name)
		} else {
			fmt.Fprintf(&b, " [--%s <%s>]", o.Name, o.Value)
		}
	}
	return b.String()
}

// Ctx is a parsed command line.
type Ctx struct {
	Args []string
	opts map[string][]string
	JSON bool
}

func (c *Ctx) Has(name string) bool { _, ok := c.opts[name]; return ok }

func (c *Ctx) Str(name string) string {
	if v := c.opts[name]; len(v) > 0 {
		return v[len(v)-1]
	}
	return ""
}

func (c *Ctx) List(name string) []string { return c.opts[name] }

func (c *Ctx) Arg(i int) string {
	if i < len(c.Args) {
		return c.Args[i]
	}
	return ""
}

var globalOpts = []Opt{
	{Name: "json", Summary: "Emit JSON. This is the contract; the plain text is for reading."},
	{Name: "help", Summary: "Show usage for the command."},
}

func parse(cmd *Cmd, argv []string) (*Ctx, error) {
	ctx := &Ctx{opts: map[string][]string{}}
	known := map[string]Opt{}
	for _, o := range append(append([]Opt{}, cmd.Opts...), globalOpts...) {
		known[o.Name] = o
	}
	hint := "usage: " + cmd.usage()
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--" {
			ctx.Args = append(ctx.Args, argv[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "--") {
			ctx.Args = append(ctx.Args, a)
			continue
		}
		name, val, hasVal := strings.Cut(a[2:], "=")
		o, ok := known[name]
		if !ok {
			return nil, usageErr(hint, "%s does not take --%s.", cmd.name(), name)
		}
		if o.Value == "" {
			if hasVal {
				return nil, usageErr(hint, "--%s is a flag and takes no value.", name)
			}
			ctx.opts[name] = append(ctx.opts[name], "true")
			continue
		}
		if !hasVal {
			if i+1 >= len(argv) {
				return nil, usageErr(hint, "--%s needs a value (<%s>).", name, o.Value)
			}
			i++
			val = argv[i]
		}
		ctx.opts[name] = append(ctx.opts[name], val)
	}
	ctx.JSON = ctx.Has("json")
	if ctx.Has("help") {
		return ctx, nil // asking how a command is used needs no arguments
	}
	required := 0
	for _, a := range cmd.Args {
		if !a.Optional {
			required++
		}
	}
	if len(ctx.Args) < required {
		return nil, usageErr(hint, "%s needs <%s>.", cmd.name(), cmd.Args[len(ctx.Args)].Name)
	}
	if len(ctx.Args) > len(cmd.Args) && !(len(cmd.Args) > 0 && cmd.Args[len(cmd.Args)-1].Rest) {
		return nil, usageErr(hint+" (quote text that contains spaces)", "%s got an unexpected argument %q.", cmd.name(), ctx.Args[len(cmd.Args)])
	}
	return ctx, nil
}

// helpGroup lists the commands that start with word, such as `source`.
func helpGroup(cmds []*Cmd, word string) string {
	var b strings.Builder
	for _, c := range cmds {
		if c.Path[0] == word {
			fmt.Fprintf(&b, "%s\n    %s\n", c.usage(), c.Summary)
		}
	}
	return b.String()
}

func findCmd(cmds []*Cmd, argv []string) (*Cmd, []string) {
	var best *Cmd
	for _, c := range cmds {
		if len(c.Path) > len(argv) {
			continue
		}
		match := true
		for i, p := range c.Path {
			if argv[i] != p {
				match = false
				break
			}
		}
		if match && (best == nil || len(c.Path) > len(best.Path)) {
			best = c
		}
	}
	if best == nil {
		return nil, argv
	}
	return best, argv[len(best.Path):]
}

func helpAll(cmds []*Cmd) string {
	var b strings.Builder
	fmt.Fprintf(&b, "daybook %s — a work journal that writes itself.\n\n", Version)
	b.WriteString("Commands:\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "  %-22s %s\n", strings.Join(c.Path, " "), c.Summary)
	}
	b.WriteString("\nEvery command takes --json and --help. `daybook schema` prints all of this as JSON.\n")
	return b.String()
}

func helpCmd(c *Cmd) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nUsage: %s\n", c.Summary, c.usage())
	if c.Discussion != "" {
		fmt.Fprintf(&b, "\n%s\n", c.Discussion)
	}
	if len(c.Args) > 0 {
		b.WriteString("\nArguments:\n")
		for _, a := range c.Args {
			fmt.Fprintf(&b, "  %-18s %s\n", a.Name, a.Summary)
		}
	}
	if len(c.Opts) > 0 {
		b.WriteString("\nOptions:\n")
		for _, o := range c.Opts {
			fmt.Fprintf(&b, "  --%-16s %s\n", o.Name, o.Summary)
		}
	}
	if len(c.Examples) > 0 {
		b.WriteString("\nExamples:\n")
		for _, e := range c.Examples {
			fmt.Fprintf(&b, "  %s\n", e)
		}
	}
	return b.String()
}

func schema(cmds []*Cmd) any {
	type entry struct {
		*Cmd
		Command string `json:"command"`
		Usage   string `json:"usage"`
	}
	var out []entry
	for _, c := range cmds {
		out = append(out, entry{Cmd: c, Command: c.name(), Usage: c.usage()})
	}
	return map[string]any{
		"tool":        "daybook",
		"version":     Version,
		"description": "A work journal that writes itself: collects coding sessions, commits, calendar and tasks from every machine, and writes one daily report.",
		"notes": []string{
			"Every command is non-interactive and takes --json. Errors are JSON on stderr with a `hint` naming the command that fixes them.",
			"Dates are YYYY-MM-DD, or `today` / `yesterday`. Default is today.",
			"`daybook doctor --json` lists every problem with its fix. `daybook config list --json` lists every setting with its recommended value (`default`) and whether it was changed.",
			"Recommended models: a small fast one for the daily report (summarizer_cmd, default Claude Haiku), a stronger one for reviews and roadmaps (review_cmd, default Claude Sonnet). Recommend against a larger model for the daily report unless the user finds the reports lacking: it runs every day. `daybook config reset <key>` restores a recommendation; `daybook doctor --model` proves a command works after changing it.",
			"A report is plain Markdown. Edits made by a person or an agent are never overwritten unless `daybook build --force` is used.",
		},
		"globalOptions": globalOpts,
		"exitCodes":     map[string]string{"0": "success", "1": "failure", "2": "malformed command line"},
		"commands":      out,
	}
}

func printJSON(w *os.File, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func main() { os.Exit(run(os.Args[1:])) }

func run(argv []string) int {
	// A hub on a server cuts its days in the user's time zone, not the server's.
	useZone(loadConfig())
	cmds := commands()
	wantJSON := false
	for _, a := range argv {
		if a == "--json" {
			wantJSON = true
		}
	}
	report := func(err error) int {
		var ce *CLIError
		if !errors.As(err, &ce) {
			ce = &CLIError{Msg: err.Error(), Code: exitFailure}
		}
		if wantJSON {
			printJSON(os.Stderr, map[string]any{"ok": false, "error": ce.Msg, "hint": ce.Hint, "exitCode": ce.Code})
		} else {
			fmt.Fprintln(os.Stderr, "error:", ce.Msg)
			if ce.Hint != "" {
				fmt.Fprintln(os.Stderr, "hint: ", ce.Hint)
			}
		}
		return ce.Code
	}

	if len(argv) == 0 || argv[0] == "--help" || argv[0] == "help" {
		fmt.Print(helpAll(cmds))
		return 0
	}
	if argv[0] == "--version" {
		fmt.Println(Version)
		return 0
	}
	cmd, rest := findCmd(cmds, argv)
	if cmd == nil {
		if group := helpGroup(cmds, argv[0]); group != "" && (len(argv) == 1 || argv[1] == "--help") {
			fmt.Print(group)
			return 0
		}
		if argv[0] == "todo" {
			return report(usageErr("add it in your task manager; for something that happened, `daybook note \"...\"`", "Daybook no longer files to-dos."))
		}
		return report(usageErr("run `daybook --help` or `daybook schema`", "unknown command %q.", argv[0]))
	}
	ctx, err := parse(cmd, rest)
	if err != nil {
		return report(err)
	}
	if ctx.Has("help") {
		fmt.Print(helpCmd(cmd))
		return 0
	}
	if err := rootInAnothersFolder(os.Geteuid(), homeDir()); err != nil {
		return report(err)
	}
	res, text, err := cmd.Run(ctx)
	if err != nil {
		return report(err)
	}
	if ctx.JSON {
		printJSON(os.Stdout, res)
	} else if text != "" {
		fmt.Println(strings.TrimRight(text, "\n"))
	}
	return 0
}
