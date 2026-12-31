package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// BuildMeta records what a report was written from, so a later run can tell
// new material from old and an edited report from an untouched one.
type BuildMeta struct {
	BuiltAt    time.Time `json:"builtAt"`
	ReportHash string    `json:"reportHash"`
	Items      []string  `json:"items"`
	Summarizer string    `json:"summarizer"`
	// Edited stays true once a person's changes were found, so every later
	// update appends and none rewrites.
	Edited bool `json:"edited,omitempty"`
	// KeptTitle is a title the user gave the day. A rewrite keeps it.
	KeptTitle string `json:"keptTitle,omitempty"`
}

func hashOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func readBuildMeta(date string) (BuildMeta, bool) {
	var m BuildMeta
	raw, err := os.ReadFile(buildPath(date))
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return m, false
	}
	return m, true
}

// itemIDs names every piece of material in a day's records.
func itemIDs(records []Bundle) []string {
	var ids []string
	for _, b := range records {
		for _, s := range b.Sessions {
			for _, p := range s.Prompts {
				ids = append(ids, fmt.Sprintf("p:%s:%d", s.ID, p.Time.UnixMilli()))
			}
		}
		for _, r := range b.Runs {
			ids = append(ids, "r:"+r.ID)
		}
		for _, x := range b.Extras {
			ids = append(ids, "x:"+x.ID)
		}
		for _, c := range b.Commits {
			ids = append(ids, "c:"+c.Hash)
		}
		for _, n := range b.Notes {
			ids = append(ids, "n:"+n.ID)
		}
		for _, e := range b.Events {
			ids = append(ids, "e:"+e.Title+"@"+e.Start.UTC().Format(time.RFC3339))
		}
		for _, t := range b.Tasks {
			ids = append(ids, "t:"+t.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

// onlyNew keeps the material whose id is not in seen.
func onlyNew(records []Bundle, seen map[string]bool) []Bundle {
	var out []Bundle
	for _, b := range records {
		nb := Bundle{Host: b.Host, Date: b.Date}
		for _, s := range b.Sessions {
			ns := s
			ns.Prompts = nil
			for _, p := range s.Prompts {
				if !seen[fmt.Sprintf("p:%s:%d", s.ID, p.Time.UnixMilli())] {
					ns.Prompts = append(ns.Prompts, p)
				}
			}
			if len(ns.Prompts) > 0 {
				nb.Sessions = append(nb.Sessions, ns)
			}
		}
		for _, r := range b.Runs {
			if !seen["r:"+r.ID] {
				nb.Runs = append(nb.Runs, r)
			}
		}
		for _, x := range b.Extras {
			if !seen["x:"+x.ID] {
				nb.Extras = append(nb.Extras, x)
			}
		}
		for _, c := range b.Commits {
			if !seen["c:"+c.Hash] {
				nb.Commits = append(nb.Commits, c)
			}
		}
		for _, n := range b.Notes {
			if !seen["n:"+n.ID] {
				nb.Notes = append(nb.Notes, n)
			}
		}
		for _, e := range b.Events {
			if !seen["e:"+e.Title+"@"+e.Start.UTC().Format(time.RFC3339)] {
				nb.Events = append(nb.Events, e)
			}
		}
		for _, t := range b.Tasks {
			if !seen["t:"+t.ID] {
				nb.Tasks = append(nb.Tasks, t)
			}
		}
		if !nb.empty() {
			out = append(out, nb)
		}
	}
	return out
}

func clock(t time.Time) string { return t.In(time.Local).Format("15:04") }

func cut(s string, n int) string {
	if r := []rune(s); n > 0 && len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// maxRuns bounds how many run groups one day sends to the model.
const maxRuns = 40

// runDigitsRe collapses digit runs so batch runs that differ only in a shard
// number or a path tail share a key.
var runDigitsRe = regexp.MustCompile(`\d+`)

// runGroup is one task handed to coding agents, with the runs that share its
// project and title key.
type runGroup struct {
	run   Run
	count int
}

func runKey(title string) string {
	r := []rune(runDigitsRe.ReplaceAllString(title, "N"))
	if len(r) > 80 {
		r = r[:80]
	}
	return string(r)
}

// groupRuns folds runs into groups by project and title key, largest group
// first, ties by the earliest run.
func groupRuns(runs []Run) []runGroup {
	index := map[[2]string]int{}
	var groups []runGroup
	for _, run := range runs {
		key := [2]string{run.Project, runKey(run.Title)}
		i, ok := index[key]
		if !ok {
			index[key] = len(groups)
			groups = append(groups, runGroup{run: run, count: 1})
			continue
		}
		groups[i].count++
		if run.Time.Before(groups[i].run.Time) {
			groups[i].run = run
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if groups[i].count != groups[j].count {
			return groups[i].count > groups[j].count
		}
		return groups[i].run.Time.Before(groups[j].run.Time)
	})
	return groups
}

// maxExtras bounds how many items of one kind one day sends to the model.
const maxExtras = 40

// renderMaterial lays a day's records out as text. promptChars and
// maxPrompts shrink it when a day is too large to send whole.
func renderMaterial(date string, records []Bundle, self string, promptChars, maxPrompts int) string {
	var b strings.Builder
	d, _ := time.ParseInLocation(dateFmt, date, time.Local)
	fmt.Fprintf(&b, "Date: %s (%s)\n", date, d.Weekday())
	section := func(title string) { fmt.Fprintf(&b, "\n## %s\n", title) }
	hostTag := func(h string) string {
		if h == self || h == "" {
			return ""
		}
		return " @" + h
	}

	var events []Event
	var tasks []Task
	for _, r := range records {
		events = append(events, r.Events...)
		tasks = append(tasks, r.Tasks...)
	}
	if len(events) > 0 {
		section("Calendar")
		for _, e := range events {
			if e.AllDay {
				fmt.Fprintf(&b, "- all day: %s\n", e.Title)
			} else {
				fmt.Fprintf(&b, "- %s-%s %s\n", clock(e.Start), clock(e.End), e.Title)
			}
		}
	}
	if len(tasks) > 0 {
		section("Tasks completed (task manager)")
		for _, t := range tasks {
			extra := ""
			if t.Project != "" {
				extra += " [" + t.Project + "]"
			}
			if t.Minutes > 0 {
				extra += fmt.Sprintf(" (%d min tracked)", t.Minutes)
			}
			fmt.Fprintf(&b, "- %s%s\n", t.Title, extra)
		}
	}
	first := true
	for _, r := range records {
		for _, n := range r.Notes {
			if first {
				section("Notes written by the user")
				first = false
			}
			text := n.Text
			if len(n.Files) > 0 {
				text = strings.TrimSpace(fmt.Sprintf("%s [with %d photo(s) or file(s)]", text, len(n.Files)))
			}
			fmt.Fprintf(&b, "- %s%s\n", text, hostTag(r.Host))
		}
	}
	first = true
	for _, r := range records {
		for _, s := range r.Sessions {
			if first {
				section("AI coding sessions (only what the user asked for)")
				first = false
			}
			branch := ""
			if s.Branch != "" && s.Branch != "HEAD" {
				branch = ", branch " + s.Branch
			}
			if s.Tool != "" {
				branch += ", " + s.Tool
			}
			fmt.Fprintf(&b, "\n### %s%s (%s-%s%s)\n", s.Project, hostTag(r.Host),
				clock(s.Prompts[0].Time), clock(s.Prompts[len(s.Prompts)-1].Time), branch)
			prompts := s.Prompts
			skipped := 0
			if maxPrompts > 0 && len(prompts) > maxPrompts {
				skipped = len(prompts) - maxPrompts
				head := maxPrompts * 2 / 3
				prompts = append(append([]Prompt{}, prompts[:head]...), prompts[len(prompts)-(maxPrompts-head):]...)
			}
			for _, p := range prompts {
				fmt.Fprintf(&b, "- %s %s\n", clock(p.Time), cut(p.Text, promptChars))
			}
			if skipped > 0 {
				fmt.Fprintf(&b, "- (%d more prompts left out)\n", skipped)
			}
			if n := len(s.Files); n > 0 {
				shown := s.Files[:min(n, 10)]
				more := ""
				if n > len(shown) {
					more = fmt.Sprintf(", and %d more", n-len(shown))
				}
				fmt.Fprintf(&b, "  Files the assistant created or changed here: %s%s\n", strings.Join(shown, ", "), more)
			}
		}
	}
	var kinds []string
	for _, r := range records {
		for _, x := range r.Extras {
			if !contains(kinds, x.Kind) {
				kinds = append(kinds, x.Kind)
			}
		}
	}
	for _, k := range kinds {
		if k == releaseKind {
			section(k)
		} else {
			section(k + " (from a source command)")
		}
		for _, r := range records {
			var items []Extra
			for _, x := range r.Extras {
				if x.Kind == k {
					items = append(items, x)
				}
			}
			skipped := 0
			if len(items) > maxExtras {
				skipped = len(items) - maxExtras
				items = items[:maxExtras]
			}
			for _, x := range items {
				project := ""
				if x.Project != "" {
					project = "[" + x.Project + "] "
				}
				fmt.Fprintf(&b, "- %s%s%s\n", project, x.Text, hostTag(r.Host))
			}
			if skipped > 0 {
				fmt.Fprintf(&b, "- (%d more left out)\n", skipped)
			}
		}
	}
	first = true
	for _, r := range records {
		groups := groupRuns(r.Runs)
		skipped := 0
		if len(groups) > maxRuns {
			for _, g := range groups[maxRuns:] {
				skipped += g.count
			}
			groups = groups[:maxRuns]
		}
		for _, g := range groups {
			if first {
				section("Tasks handed to coding agents (non-interactive runs, not typed by the user)")
				first = false
			}
			project := ""
			if g.run.Project != "" {
				project = " [" + g.run.Project + "]"
			}
			count := ""
			if g.count > 1 {
				count = fmt.Sprintf(" (x%d)", g.count)
			}
			fmt.Fprintf(&b, "- %s%s %s%s%s\n", clock(g.run.Time), project, cut(g.run.Title, promptChars), count, hostTag(r.Host))
		}
		if skipped > 0 {
			fmt.Fprintf(&b, "- (%d more runs left out)\n", skipped)
		}
	}
	first = true
	for _, r := range records {
		byProject := map[string][]Commit{}
		var order []string
		for _, c := range r.Commits {
			if _, ok := byProject[c.Project]; !ok {
				order = append(order, c.Project)
			}
			byProject[c.Project] = append(byProject[c.Project], c)
		}
		for _, p := range order {
			if first {
				section("Commits")
				first = false
			}
			fmt.Fprintf(&b, "\n### %s%s\n", p, hostTag(r.Host))
			for _, c := range byProject[p] {
				fmt.Fprintf(&b, "- %s %s\n", clock(c.Time), cut(c.Subject, 200))
			}
		}
	}
	return b.String()
}

// fitMaterial renders the day, shrinking prompts until it fits the limit.
func fitMaterial(cfg Config, date string, records []Bundle) string {
	steps := []struct{ chars, prompts int }{{0, 0}, {200, 0}, {200, 40}, {120, 24}, {80, 12}, {60, 6}}
	var text string
	for _, s := range steps {
		text = renderMaterial(date, records, cfg.Host, s.chars, s.prompts)
		if cfg.MaxInputChars <= 0 || len([]rune(text)) <= cfg.MaxInputChars {
			return text
		}
	}
	return string([]rune(text)[:cfg.MaxInputChars])
}

func languageRule(cfg Config) string {
	if cfg.Language != "" && cfg.Language != "auto" {
		return "Write in this language: " + cfg.Language + "."
	}
	if writesChinese(cfg) {
		return "Write in Chinese, the way the user writes it, even where the material is in English; keep names, commands and code as they are."
	}
	return "Write in the language the user's own prompts and notes are mostly written in."
}

// writesChinese reports whether most of the user's latest prompts and notes
// are in Chinese. The material alone cannot tell: a day of commits, or a
// quarter from before sessions were kept, is all English whoever wrote it.
func writesChinese(cfg Config) bool {
	const enough = 200
	seen, chinese := 0, 0
	look := func(text string) {
		seen++
		han := false
		for _, r := range text {
			if unicode.In(r, unicode.Hiragana, unicode.Katakana) {
				return
			}
			han = han || unicode.Is(unicode.Han, r)
		}
		if han {
			chinese++
		}
	}
	for _, date := range listDays() {
		for _, b := range readRecords(date, cfg.Host) {
			for _, s := range b.Sessions {
				for _, p := range s.Prompts {
					look(p.Text)
				}
			}
			for _, n := range b.Notes {
				look(n.Text)
			}
		}
		if seen >= enough {
			break
		}
	}
	return seen >= 10 && chinese*2 > seen
}

func instructionsPath() string { return filepath.Join(homeDir(), "instructions.md") }

// userInstructions is what the user wants of their reports, in their own
// words. It is added after the built-in rules and wins where they disagree,
// so the built-in prompt can keep improving without anyone rewriting theirs.
func userInstructions() string {
	raw, _ := os.ReadFile(instructionsPath())
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return ""
	}
	return "\nThe user's own requirements for the report follow. Where they conflict with the rules above, follow these:\n\n" + text + "\n"
}

func reportPrompt(cfg Config, material string) string {
	return internalMarker + ` Write a personal daily work report from the activity log below.

Rules:
- The first line is "Title: " followed by a title for the day: the one or two things the day was about, as a phrase one would say to a colleague, not a sentence and not a list of projects. At most 16 Chinese characters or 8 words. No date, no Markdown, no full stop. It names what was done ("Checkout page out to 10%"), never how the day felt ("A productive day").
- Then a blank line, then the report body in Markdown. No preamble, no closing remarks, no top-level heading.
- ` + languageRule(cfg) + ` The title and the section headings too.
- Sections, in this order, leaving out any that would be empty:
  1. a summary of the day in two to four sentences;
  2. the work done, grouped by project, as bullets that state outcomes;
  3. meetings and calendar events;
  4. open items. Put the line ` + openMarker + ` by itself directly above this section's heading, exactly as given: it is a hidden comment, not a heading, so no # in front of it. Write each item as one top-level bullet that makes sense on its own.
- Use level-2 headings (##) for sections and level-3 (###) for projects.
- Word the section headings the same every day. In Chinese they are exactly 摘要, 完成的工作, 会议与日程, 未完成事项; in English, Summary, Work done, Meetings, Open items; in another language, the plain translation of those.
- Write it as the user's own report. Never address the reader as "you" and never mention "the user", "the AI", "the log" or "the session".
- The coding sessions list instructions the user gave an AI assistant. Infer what was worked on and what was achieved; do not replay the prompts one by one, and do not quote them.
- Evidence that work was done: commits, completed tasks, and "files the assistant created or changed". Describe that work as done. Uncommitted file changes are still real work.
- A version tag proves that version was released; say under its project which versions were released that day, as a range when there are more than three (v1.0.0 to v1.0.8). What was done outweighs what was said: a prompt such as "do not release yet" holds only for that moment, so never report something as not done, not released or pending when a later commit, tag or prompt shows otherwise.
- Say what changed for the project, not which or how many files were edited.
- Say what happened, never what is missing. Do not write that there are no commits, no code, no record or no conclusion, and do not speculate about what was not done.
- A project heading is the folder a session ran in, written exactly as the log names it and nothing else: not translated, not described, nothing in brackets after it. When the topic plainly has nothing to do with that project (general questions, research, chat), put it under one final group instead, in one or two bullets at most. Name that group with the word for "miscellaneous" in the report's language, never the English word unless the report is in English.
- Completed tasks belong under the project they relate to; those that fit none go in that final group.
- Open items: only things explicitly put off, said to be done later, or left broken at the end of the day. A question that was asked and answered is not an open item. At most five; leave the section out when unsure.
- "@name" after an item means it happened on that remote machine; mention the machine only where it helps.
- Never invent work, numbers or outcomes. Keep it concise: a reader should finish it in a minute.
` + userInstructions() + `
Activity log:

` + material
}

func latePrompt(cfg Config, material string) string {
	return internalMarker + ` A daily work report was already written. The activity below arrived afterwards.

Write one short Markdown section that covers only this new activity:
- Start with a level-2 heading (##) that means "Late additions".
- Then a few bullets stating what was done, grouped by project where that helps.
- ` + languageRule(cfg) + `
- Output only that section. Do not invent anything the log does not support.
` + userInstructions() + `
New activity:

` + material
}

// reportWriter says who writes the reports here: "here" for this machine's
// own AI command line, the name of a device that lends its own, "" when
// nobody does and a report is a plain outline of what was gathered.
func reportWriter(cfg Config) string {
	if cfg.Role == "hub" && cfg.SummarizerDevice != "" {
		return cfg.SummarizerDevice
	}
	if strings.TrimSpace(cfg.SummarizerCmd) == "none" {
		return ""
	}
	return "here"
}

// What a hub asks a device to write. It names the kind of writing and never a
// command: which of its own commands that means is the device's to decide.
const (
	writeReport = ""       // the daily report and a day's title: summarizer_cmd
	writeReview = "review" // reviews, roadmaps and the journal: review_cmd
	writeLetter = "letter" // the year's letter: the strongest model there is
)

// summarize sends a prompt to the configured command and returns its output.
func summarize(cfg Config, prompt string) (string, error) {
	// A hub on a server may have no AI command line of its own, and a device
	// that does: that one writes, from the text it is sent.
	if cfg.Role == "hub" && cfg.SummarizerDevice != "" {
		return modelOnDevice(cfg, prompt, writeReport)
	}
	cmdline := strings.TrimSpace(cfg.SummarizerCmd)
	if cmdline == "" {
		cmdline = defaultSummarizer
	}
	return runModel(cfg, cmdline, prompt)
}

// review sends a prompt to the command used for work that has to weigh many
// days against each other: period reviews and roadmaps. It runs rarely, so it
// defaults to a stronger model than the daily report does.
func review(cfg Config, prompt string) (string, error) {
	// The device that writes the reports for a hub writes these too, with the
	// command it keeps for them.
	if cfg.Role == "hub" && cfg.SummarizerDevice != "" {
		return modelOnDevice(cfg, prompt, writeReview)
	}
	return reviewHere(cfg, prompt)
}

// reviewHere is review with this machine's own command.
func reviewHere(cfg Config, prompt string) (string, error) {
	cmdline := strings.TrimSpace(cfg.ReviewCmd)
	if cmdline == "" {
		cmdline = strings.TrimSpace(cfg.SummarizerCmd)
	}
	if cmdline == "" || cmdline == "none" {
		return "", fail("daybook config reset review_cmd", "reviews and roadmap drafts need a model, and none is configured.")
	}
	return runModel(cfg, cmdline, prompt)
}

// modelLimit only catches a model command that hangs: the daily run has nobody
// watching, and would otherwise hold the day's lock and never get to the next
// day. It is far above what a slow model needs.
var modelLimit = 30 * time.Minute

// tooSlow marks the error of a model command that ran into modelLimit, so
// doctor can tell it from a login problem.
const tooSlow = "the model command gave no answer within"

func runModel(cfg Config, cmdline, prompt string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), modelLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdline)
	// Its own process group: a wrapper starts the real AI command as a child,
	// which would otherwise live on and keep the output open.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A neutral directory, so the model picks up no project instructions.
	cmd.Dir = homeDir()
	cmd.Env = modelEnv(cfg)
	cmd.Stdin = strings.NewReader(prompt)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			// Whatever is on stderr by now is a warning, not the reason.
			return "", fail("use a faster model or a lower effort in summarizer_cmd or review_cmd",
				tooSlow+" %s and was stopped.", modelLimit)
		}
		detail := strings.TrimSpace(errb.String())
		if detail == "" {
			detail = strings.TrimSpace(out.String())
		}
		return "", fail("check it with `daybook doctor --model`; the commands are the settings summarizer_cmd and review_cmd",
			"the model command failed (%v): %s", err, cut(detail, 300))
	}
	text := strings.TrimSpace(out.String())
	if text == "" {
		return "", fail("run `daybook doctor --model`", "the model command printed nothing.")
	}
	return text, nil
}

// BuildResult reports what building one day did.
type BuildResult struct {
	Date   string `json:"date"`
	Action string `json:"action"` // written, rewritten, appended, unchanged, empty
	Detail string `json:"detail,omitempty"`
	Path   string `json:"path,omitempty"`
	Items  int    `json:"items"`
}

// buildDay writes or updates the report for one day from the stored records.
//
// A report is generated once. If material arrives later and the report was
// not edited, it is regenerated; if it was edited, only the new material is
// summarised and appended, so nothing a person wrote is lost.
func buildDay(cfg Config, date string, force, noModel bool) (BuildResult, error) {
	// The scheduled run, the page and a terminal can all build the same day;
	// whoever comes second waits, then finds the report written and has
	// nothing left to ask a model. Other days build alongside it.
	release, err := lockFile("locks/build-" + date + ".lock")
	if err != nil {
		return BuildResult{Date: date}, err
	}
	defer release()
	records := cfg.applyNames(readRecords(date, cfg.Host))
	ids := itemIDs(records)
	res := BuildResult{Date: date, Items: len(ids), Path: reportPath(date)}

	existing, readErr := os.ReadFile(reportPath(date))
	hasReport := readErr == nil
	meta, hasMeta := readBuildMeta(date)

	if len(ids) == 0 {
		res.Action, res.Detail = "empty", "nothing was collected for this day"
		if !hasReport {
			res.Path = ""
		}
		return res, nil
	}
	// A hub in a container has no AI command line of its own (summarizer_cmd
	// none) and may still have a writer: a device that lends its own.
	useModel := !noModel && reportWriter(cfg) != ""

	write := func(body, action string, edited bool) (BuildResult, error) {
		by := byAI
		if !useModel {
			by = byDaybook
		}
		if err := saveTracked(reportPath(date), body, by, action, ""); err != nil {
			return res, err
		}
		name := cfg.SummarizerCmd
		if w := reportWriter(cfg); w != "" && w != "here" {
			name = "device:" + w
		}
		if !useModel {
			name = "none"
		}
		if err := writeJSON(buildPath(date), BuildMeta{BuiltAt: time.Now(), ReportHash: hashOf([]byte(body)), Items: ids, Summarizer: name, Edited: edited, KeptTitle: meta.KeptTitle}); err != nil {
			return res, err
		}
		res.Action = action
		return res, nil
	}
	full := func(action string) (BuildResult, error) {
		material := fitMaterial(cfg, date, records)
		body, title := material, ""
		if useModel {
			out, err := summarize(cfg, reportPrompt(cfg, material))
			if err != nil {
				return res, err
			}
			title, body = splitModelTitle(out)
			body = tidyMarker(body)
		}
		// A title the user gave the day outlives the report it was given to.
		if meta.KeptTitle != "" {
			title = meta.KeptTitle
		}
		return write(reportHead(date, title)+"\n\n"+strings.TrimSpace(body)+"\n", action, false)
	}

	if !hasReport {
		return full("written")
	}
	if force {
		return full("rewritten")
	}
	seen := map[string]bool{}
	for _, id := range meta.Items {
		seen[id] = true
	}
	fresh := onlyNew(records, seen)
	if !hasMeta {
		// A report with no build record was written by hand; leave it alone.
		res.Action, res.Detail = "unchanged", "the report was written by hand; use --force to replace it"
		return res, nil
	}
	if len(fresh) == 0 {
		res.Action = "unchanged"
		return res, nil
	}
	if !meta.Edited && hashOf(existing) == meta.ReportHash {
		return full("rewritten")
	}
	material := fitMaterial(cfg, date, fresh)
	section := "## Late additions\n\n" + material
	if useModel {
		out, err := summarize(cfg, latePrompt(cfg, material))
		if err != nil {
			return res, err
		}
		section = tidyMarker(out)
	}
	body := strings.TrimRight(string(existing), "\n") + "\n\n" + strings.TrimSpace(section) + "\n"
	res.Detail = "the report had been edited, so new material was appended instead of rewriting it"
	return write(body, "appended", true)
}
