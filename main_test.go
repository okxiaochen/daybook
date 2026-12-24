package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"
)

// sandbox points Daybook at an empty home and a summarizer that needs no
// model, and returns the config tests start from.
func sandbox(t *testing.T) Config {
	t.Helper()
	t.Setenv("DAYBOOK_HOME", t.TempDir())
	// The repository search must never walk the developer's real home.
	t.Setenv("HOME", t.TempDir())
	cfg := defaultConfig()
	cfg.Role, cfg.Host = "hub", "mac"
	// No test may reach a real model: the daily command is replaced by each
	// test that needs one, and reviews fall back to it.
	cfg.SummarizerCmd, cfg.ReviewCmd, cfg.ChatCmd = "none", "", "none"
	// Tests must not depend on the developer's shell rc files.
	cfg.ShellEnv = "off"
	cfg.Disabled = []string{"lark", "cadence"}
	cfg.ClaudeDir = filepath.Join(t.TempDir(), "claude")
	return cfg
}

func TestCleanPrompt(t *testing.T) {
	cases := map[string]string{
		"<system-reminder>x\ny</system-reminder>\n  fix the   bug\n":                "fix the bug",
		"<command-name>/clear</command-name>":                                       "",
		"[Request interrupted by user]":                                             "",
		"This session is being continued from a previous conversation that ran out": "",
		internalMarker + " Write a personal daily work report":                      "",
		"好的 发布吧": "好的 发布吧",
	}
	for in, want := range cases {
		if got := cleanPrompt(in, 300); got != want {
			t.Errorf("cleanPrompt(%q) = %q, want %q", in, got, want)
		}
	}
	if got := cleanPrompt("一二三四五六", 4); got != "一二三四…" {
		t.Errorf("truncation counts runes, got %q", got)
	}
}

func TestReadSessionKeepsOnlyTypedPrompts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "abc.jsonl")
	lines := []string{
		`{"type":"user","timestamp":"2026-12-19T20:00:00.000Z","cwd":"/a","gitBranch":"main","message":{"content":[{"type":"text","text":"add pagination"}]}}`,
		`{"type":"user","timestamp":"2026-12-19T20:01:00.000Z","cwd":"/a","message":{"content":[{"type":"tool_result","content":"out"}]}}`,
		`{"type":"user","timestamp":"2026-12-19T20:02:00.000Z","cwd":"/a","isSidechain":true,"message":{"content":"subagent prompt"}}`,
		`{"type":"user","timestamp":"2026-12-19T20:03:00.000Z","cwd":"/a","isCompactSummary":true,"message":{"content":"summary"}}`,
		`{"type":"assistant","timestamp":"2026-12-19T20:04:00.000Z","message":{"content":[{"type":"text","text":"mentions \"type\":\"user\""}]}}`,
		`{"type":"user","timestamp":"2026-12-19T20:05:00.000Z","cwd":"/b","message":{"content":"plain string prompt"}}`,
		`{"type":"user","timestamp":"2026-12-19T20:06:00.000Z","cwd":"/b","message":{"content":"second in b"}}`,
		`{"type":"user","timestamp":"2026-12-25T20:00:00.000Z","cwd":"/a","message":{"content":"outside the window"}}`,
		`{"type":"assistant","timestamp":"2026-12-19T20:07:00.000Z","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/b/src/main.go"}},{"type":"tool_use","name":"Read","input":{"file_path":"/b/README.md"}},{"type":"tool_use","name":"Write","input":{"file_path":"/elsewhere/x.txt"}}]}}`,
		`{"type":"assistant","timestamp":"2026-12-19T20:08:00.000Z","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"/b/src/main.go"}}]}}`,
		`garbage`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	s := readSession(path, from, from.AddDate(0, 0, 1), 300)
	if len(s.Prompts) != 3 {
		t.Fatalf("got %d prompts, want 3: %+v", len(s.Prompts), s.Prompts)
	}
	if strings.Join(s.Files, " ") != "src/main.go /elsewhere/x.txt" {
		t.Errorf("changed files = %v; want each written file once, reads left out", s.Files)
	}
	if s.ID != "abc" || s.Cwd != "/b" {
		t.Errorf("session filed as id=%q cwd=%q; want abc and /b, where most prompts were typed", s.ID, s.Cwd)
	}
}

func TestCollectCodexKeepsTypedUserTurns(t *testing.T) {
	cfg := sandbox(t)
	home := t.TempDir()
	cfg.CodexHomes = []string{home}
	from := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 1)
	dir := filepath.Join(home, "sessions", "2026", "12", "19")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string, lines ...string) {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		at := from.Add(12 * time.Hour)
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("rollout-2026-12-19T09-00-00-live.jsonl",
		`{"timestamp":"2026-12-19T09:00:00.000Z","type":"session_meta","payload":{"id":"thread-live","cwd":"/work/proj","source":"cli","thread_source":"user"}}`,
		`{"timestamp":"2026-12-19T09:01:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\ncwd: /work/proj\n</environment_context>"}]}}`,
		`{"timestamp":"2026-12-19T09:02:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions\nfollow the rules"}]}}`,
		`{"timestamp":"2026-12-19T10:00:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"fix the"},{"type":"input_text","text":"nightly job"}]}}`,
		`{"timestamp":"2026-12-19T10:05:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<codex_internal_context source=\"goal\">\ninternal instructions\n</codex_internal_context>"}]}}`,
		`{"timestamp":"2026-12-19T10:10:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<pasted_content id=\"p1\">pasted line</pasted_content>\nand a question"}]}}`,
		`{"timestamp":"2026-12-20T10:00:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"outside the window"}]}}`,
	)
	write("rollout-2026-12-19T09-10-00-exec.jsonl",
		`{"timestamp":"2026-12-19T09:10:00.000Z","type":"session_meta","payload":{"id":"thread-exec","cwd":"/work/proj","source":"exec","thread_source":"user"}}`,
		`{"timestamp":"2026-12-19T09:11:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"run the batch"}]}}`,
	)
	write("rollout-2026-12-18T23-59-00-exec-old.jsonl",
		`{"timestamp":"2026-12-18T23:59:00.000Z","type":"session_meta","payload":{"id":"thread-exec-old","cwd":"/work/proj","source":"exec"}}`,
		`{"timestamp":"2026-12-19T00:01:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"started before the window"}]}}`,
	)
	write("rollout-2026-12-19T09-15-00-exec-empty.jsonl",
		`{"timestamp":"2026-12-19T09:15:00.000Z","type":"session_meta","payload":{"id":"thread-exec-empty","cwd":"/work/proj","source":"exec"}}`,
		`{"timestamp":"2026-12-19T09:16:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\ncwd: /work/proj\n</environment_context>"}]}}`,
	)
	write("rollout-2026-12-19T09-20-00-subagent.jsonl",
		`{"timestamp":"2026-12-19T09:20:00.000Z","type":"session_meta","payload":{"id":"thread-subagent","cwd":"/work/proj","source":{"subagent":{"thread_id":"thread-live"}}}}`,
		`{"timestamp":"2026-12-19T09:21:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"subagent prompt"}]}}`,
	)
	write("rollout-2026-12-19T09-30-00-review.jsonl",
		`{"timestamp":"2026-12-19T09:30:00.000Z","type":"session_meta","payload":{"id":"thread-review","cwd":"/work/proj","source":"cli","thread_source":"guardian_review"}}`,
		`{"timestamp":"2026-12-19T09:31:00.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"review prompt"}]}}`,
	)

	got, runs, status := collectCodex(cfg, from, to)
	if status.State != "ok" || status.Count != 1 || len(got) != 1 {
		t.Fatalf("collectCodex = %d sessions, status %+v", len(got), status)
	}
	s := got[0]
	if s.ID != "thread-live" || s.Tool != "codex" || s.Cwd != "/work/proj" {
		t.Errorf("session = id %q tool %q cwd %q", s.ID, s.Tool, s.Cwd)
	}
	if len(s.Prompts) != 2 || s.Prompts[0].Text != "fix the nightly job" || s.Prompts[1].Text != "pasted line and a question" {
		t.Fatalf("prompts = %+v, want two typed prompts", s.Prompts)
	}
	wantRun := Run{
		ID:    "thread-exec",
		Time:  time.Date(2026, 12, 19, 9, 10, 0, 0, time.UTC),
		Tool:  "codex",
		Title: "run the batch",
	}
	if len(runs) != 1 || runs[0] != wantRun {
		t.Fatalf("runs = %+v, want %+v", runs, wantRun)
	}
	if status.Detail != "2 agent-started threads left out" {
		t.Errorf("detail = %q", status.Detail)
	}
}

func TestRenderMaterialNamesCodex(t *testing.T) {
	at := time.Date(2026, 12, 19, 10, 0, 0, 0, time.Local)
	text := renderMaterial("2026-12-19", []Bundle{{Host: "mac", Sessions: []Session{
		{ID: "claude", Project: "proj-a", Branch: "x", Prompts: []Prompt{{Time: at, Text: "one"}}},
		{ID: "codex", Project: "proj-b", Branch: "x", Tool: "codex", Prompts: []Prompt{{Time: at.Add(time.Hour), Text: "two"}}},
	}}}, "mac", 0, 0)
	for _, want := range []string{
		"\n### proj-a (10:00-10:00, branch x)\n",
		"\n### proj-b (11:00-11:00, branch x, codex)\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("material missing %q:\n%s", want, text)
		}
	}
}

func TestCollectExtras(t *testing.T) {
	cfg := sandbox(t)
	from, _, _ := dayWindow("2026-12-19")
	to := from.AddDate(0, 0, 1)
	at := from.Add(3 * time.Hour)
	dir := t.TempDir()
	write := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	merged := write("merged.sh", fmt.Sprintf(`
printf '{"id":"mr-1","t":"%s","kind":"Merged merge requests","text":"MR 42 merged, window %%s to %%s"}\n' "$DAYBOOK_FROM" "$DAYBOOK_TO"
printf '{"id":"doc-1","t":"2026-12-19","kind":"Documents written","text":"Design doc published"}\n'
echo 'this line is not JSON'
printf '{"id":"no-kind","t":"%s","text":"missing kind"}\n'
printf '{"id":"yesterday","t":"%s","kind":"Merged merge requests","text":"before the window"}\n'
printf '{"id":"tomorrow","t":"%s","kind":"Merged merge requests","text":"at the end of the window"}\n'
`, at.Format(time.RFC3339), at.Format(time.RFC3339), from.Add(-time.Hour).Format(time.RFC3339), to.Format(time.RFC3339)))
	tickets := write("tickets.sh", fmt.Sprintf(`
printf '{"id":"ticket-1","t":"%s","kind":"Tickets closed","text":"%s"}\n'
echo "no such tool" >&2
exit 1
`, from.Add(4*time.Hour).Format(time.RFC3339), strings.Repeat("x", 310)))

	cfg.SourceCmds = []string{merged, tickets}
	extras, status := collectExtras(cfg, from, to)
	if status.State != "error" || status.Count != 3 || len(extras) != 3 {
		t.Fatalf("got %d extras and status %+v; want 3 kept and an error", len(extras), status)
	}
	if !strings.Contains(status.Detail, filepath.Base(tickets)) {
		t.Errorf("detail %q does not name the failing script %s", status.Detail, filepath.Base(tickets))
	}
	want := []Extra{
		{ID: "doc-1", Time: from, Kind: "Documents written", Text: "Design doc published"},
		{ID: "mr-1", Time: at, Kind: "Merged merge requests",
			Text: "MR 42 merged, window " + from.Format(time.RFC3339) + " to " + to.Format(time.RFC3339)},
		{ID: "ticket-1", Time: from.Add(4 * time.Hour), Kind: "Tickets closed", Text: strings.Repeat("x", 300) + "…"},
	}
	for i := range want {
		got := extras[i]
		if got.ID != want[i].ID || got.Kind != want[i].Kind || got.Text != want[i].Text || !got.Time.Equal(want[i].Time) {
			t.Errorf("extra %d = %+v, want %+v", i, got, want[i])
		}
	}
}

func TestHelpNeedsNoArguments(t *testing.T) {
	sandbox(t)
	for _, c := range commands() {
		if ctx, err := parse(c, []string{"--help"}); err != nil || !ctx.Has("help") {
			t.Errorf("%s --help: %v", c.name(), err)
		}
	}
	if g := helpGroup(commands(), "source"); strings.Count(g, "daybook source ") < 4 || helpGroup(commands(), "nonsense") != "" {
		t.Errorf("group help:\n%s", g)
	}
}

func TestSourceCommands(t *testing.T) {
	_ = saveConfig(sandbox(t))
	script := func(name, body string) string {
		path := filepath.Join(t.TempDir(), name)
		_ = os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755)
		return path
	}
	good := script("good", `printf '{"id":"1","t":"%s","kind":"Tickets","project":"web","text":"T-1 closed"}\n' "$DAYBOOK_FROM"`)
	bad := script("bad", `echo '{"id":"1","kind":"Tickets","text":"no time"}'; echo hello`)
	run := func(name string, args ...string) (string, error) {
		t.Helper()
		for _, c := range sourceCommands() {
			if c.Path[1] == name {
				_, text, err := c.Run(&Ctx{Args: args})
				return text, err
			}
		}
		t.Fatalf("no command source %s", name)
		return "", nil
	}
	if text, err := run("test", bad); err != nil || !strings.Contains(text, "id, t, kind and text are all needed") || !strings.Contains(text, "not a JSON object") {
		t.Errorf("a trial says what is wrong with each line: %v\n%s", err, text)
	}
	for _, line := range []string{bad, "exit 3", good + " a,b", ""} {
		if _, err := run("add", line); err == nil {
			t.Errorf("%q must not be added", line)
		}
	}
	if got := loadConfig().SourceCmds; len(got) != 0 {
		t.Fatalf("nothing should be saved yet: %v", got)
	}
	// The page's assistant may run any daybook command, so none of them may
	// run something it chose.
	marker := filepath.Join(t.TempDir(), "ran")
	t.Setenv("DAYBOOK_CHAT", "1")
	for _, name := range []string{"add", "test", "rm"} {
		if _, err := run(name, "touch "+marker); err == nil || !strings.Contains(err.Error(), "propose") {
			t.Errorf("source %s in the chat: %v", name, err)
		}
	}
	if fileExists(marker) {
		t.Fatal("the chat ran a command of its own choice")
	}
	t.Setenv("DAYBOOK_CHAT", "")
	if text, err := run("add", good); err != nil || !strings.Contains(text, "[web] T-1 closed") {
		t.Fatalf("add: %v\n%s", err, text)
	}
	if text, _ := run("list"); !strings.Contains(text, good) || !strings.Contains(text, "claude") {
		t.Errorf("list:\n%s", text)
	}
	if _, err := run("rm", good); err != nil || len(loadConfig().SourceCmds) != 0 {
		t.Errorf("rm: %v, left %v", err, loadConfig().SourceCmds)
	}
}

func TestCollectExtrasSkipsWithoutCommands(t *testing.T) {
	cfg := sandbox(t)
	from, _, _ := dayWindow("2026-12-19")
	if extras, status := collectExtras(cfg, from, from.AddDate(0, 0, 1)); len(extras) != 0 || status.State != "skipped" || status.Detail != "no source commands configured" {
		t.Errorf("got %+v and %+v; want skipped with no items", extras, status)
	}
}

func TestLarkEventsToleratesEnvelopes(t *testing.T) {
	doc := `{"ok":true,"data":{"items":[
		{"summary":"Standup","start_time":{"timestamp":"1797700000"},"end_time":{"timestamp":"1797701800"}},
		{"summary":"Offsite","start_time":{"date":"2026-12-19"},"end_time":{"date":"2026-12-20"}},
		{"summary":"Cancelled","status":"cancelled","start_time":{"timestamp":"1797700000"}},
		{"summary":"ISO","start":"2026-12-19T10:00:00+08:00","end":"2026-12-19T11:00:00+08:00"}
	]}}`
	var v any
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}
	var events []Event
	larkEvents(v, &events)
	if len(events) != 3 {
		t.Fatalf("got %d events, want 3: %+v", len(events), events)
	}
	if !events[1].AllDay || events[0].End.Sub(events[0].Start) != 30*time.Minute {
		t.Errorf("times misread: %+v", events)
	}
}

func TestSplitDayFilesByLocalDay(t *testing.T) {
	from, _, _ := dayWindow("2026-12-19")
	b := Bundle{Host: "h", Sessions: []Session{{ID: "s", Prompts: []Prompt{
		{Time: from.Add(-time.Minute), Text: "yesterday"},
		{Time: from.Add(time.Hour), Text: "today"},
	}}}, Runs: []Run{
		{ID: "r-old", Time: from.Add(-time.Minute), Tool: "codex", Title: "yesterday"},
		{ID: "r-today", Time: from.Add(3 * time.Hour), Tool: "codex", Title: "today"},
	}, Notes: []Note{
		{ID: "a", Time: from.Add(2 * time.Hour), Text: "today"},
		{ID: "b", Time: from.Add(2 * time.Hour), Date: "2026-12-17", Text: "filed back"},
	}}
	day := splitDay(b, "2026-12-19")
	if len(day.Sessions) != 1 || len(day.Sessions[0].Prompts) != 1 || day.Sessions[0].Prompts[0].Text != "today" {
		t.Errorf("sessions: %+v", day.Sessions)
	}
	if len(day.Runs) != 1 || day.Runs[0].ID != "r-today" {
		t.Errorf("runs: %+v", day.Runs)
	}
	if len(day.Notes) != 1 || day.Notes[0].ID != "a" {
		t.Errorf("notes: %+v", day.Notes)
	}
	if back := splitDay(b, "2026-12-17"); len(back.Notes) != 1 || back.Notes[0].ID != "b" {
		t.Errorf("a note with a date belongs to that date: %+v", back.Notes)
	}
}

func TestRunMaterial(t *testing.T) {
	from, _, _ := dayWindow("2026-12-19")
	run := Run{ID: "r1", Time: from.Add(2 * time.Hour), Project: "proj", Tool: "codex", Title: "run the batch"}
	b := Bundle{Host: "box", Runs: []Run{run}}
	if b.empty() {
		t.Error("a bundle with only a run is not empty")
	}

	id := "r:" + run.ID
	if ids := itemIDs([]Bundle{b}); len(ids) != 1 || ids[0] != id {
		t.Errorf("item ids = %v, want %q", ids, id)
	}
	if fresh := onlyNew([]Bundle{b}, map[string]bool{id: true}); len(fresh) != 0 {
		t.Errorf("seen run was kept: %+v", fresh)
	}
	if fresh := onlyNew([]Bundle{b}, map[string]bool{}); len(fresh) != 1 || len(fresh[0].Runs) != 1 || fresh[0].Runs[0] != run {
		t.Errorf("new run was dropped: %+v", fresh)
	}

	text := renderMaterial("2026-12-19", []Bundle{b}, "hub", 300, 0)
	wantLine := fmt.Sprintf("- %s [proj] run the batch @box", clock(run.Time))
	if !strings.Contains(text, "## Tasks handed to coding agents (non-interactive runs, not typed by the user)\n"+wantLine+"\n") {
		t.Errorf("run section missing from:\n%s", text)
	}
	noProject := renderMaterial("2026-12-19", []Bundle{{Host: "hub", Runs: []Run{
		{Time: from.Add(time.Hour), Tool: "codex", Title: "scratch work"},
	}}}, "hub", 300, 0)
	if !strings.Contains(noProject, fmt.Sprintf("- %s scratch work\n", clock(from.Add(time.Hour)))) || strings.Contains(noProject, "[]") {
		t.Errorf("empty project should leave out the bracket:\n%s", noProject)
	}

	batch := Bundle{Host: "hub", Runs: []Run{
		{Time: from.Add(time.Minute), Tool: "codex", Title: "single one"},
		{Time: from.Add(2 * time.Minute), Tool: "codex", Project: "proj", Title: "shard 7"},
		{Time: from.Add(3 * time.Minute), Tool: "codex", Project: "proj", Title: "shard 12"},
		{Time: from.Add(4 * time.Minute), Tool: "codex", Project: "proj", Title: "shard 3"},
		{Time: from.Add(5 * time.Minute), Tool: "codex", Title: "single two"},
	}}
	grouped := renderMaterial("2026-12-19", []Bundle{batch}, "hub", 300, 0)
	wantGrouped := "## Tasks handed to coding agents (non-interactive runs, not typed by the user)\n" +
		fmt.Sprintf("- %s [proj] shard 7 (x3)\n- %s single one\n- %s single two\n",
			clock(from.Add(2*time.Minute)), clock(from.Add(time.Minute)), clock(from.Add(5*time.Minute)))
	if !strings.Contains(grouped, wantGrouped) {
		t.Errorf("grouped runs:\n%s\nwant:\n%s", grouped, wantGrouped)
	}

	many := Bundle{Host: "box"}
	for i := 0; i < maxRuns+1; i++ {
		name := string(rune('A' + i))
		at := from.Add(time.Duration(i) * 10 * time.Minute)
		many.Runs = append(many.Runs,
			Run{Time: at, Tool: "codex", Title: "batch " + name + " 1"},
			Run{Time: at.Add(time.Minute), Tool: "codex", Title: "batch " + name + " 2"},
		)
	}
	many.Runs = append(many.Runs, Run{Time: from.Add(time.Hour), Tool: "codex", Title: "solo"})
	limited := renderMaterial("2026-12-19", []Bundle{many}, "hub", 300, 0)
	if !strings.Contains(limited, fmt.Sprintf("- %s batch A 1 (x2) @box\n", clock(from))) {
		t.Errorf("first group missing from:\n%s", limited)
	}
	last := string(rune('A' + maxRuns - 1))
	if !strings.Contains(limited, fmt.Sprintf("- %s batch %s 1 (x2) @box\n", clock(from.Add(time.Duration(maxRuns-1)*10*time.Minute)), last)) {
		t.Errorf("group %s missing from:\n%s", last, limited)
	}
	if strings.Contains(limited, "batch "+string(rune('A'+maxRuns))) || !strings.Contains(limited, "- (3 more runs left out)\n") {
		t.Errorf("run limit was not stated correctly:\n%s", limited)
	}
	plain := renderMaterial("2026-12-19", []Bundle{{Host: "box"}}, "hub", 300, 0)
	if strings.Contains(plain, "Tasks handed to coding agents") {
		t.Errorf("bundle without runs rendered a run section:\n%s", plain)
	}
}

func TestExtraMaterial(t *testing.T) {
	from, _, _ := dayWindow("2026-12-19")
	mr := Extra{ID: "mr-1", Time: from.Add(time.Hour), Kind: "Merged merge requests", Text: "MR 42 merged"}
	doc := Extra{ID: "doc-1", Time: from.Add(2 * time.Hour), Kind: "Documents written", Text: "Design doc published"}
	b := Bundle{Host: "box", Extras: []Extra{
		{ID: "old", Time: from.Add(-time.Minute), Kind: "Merged merge requests", Text: "Old"},
		mr, doc,
	}}
	day := splitDay(b, "2026-12-19")
	if len(day.Extras) != 2 || day.Extras[0] != mr || day.Extras[1] != doc {
		t.Fatalf("split extras = %+v, want %+v and %+v", day.Extras, mr, doc)
	}
	if (&Bundle{Extras: []Extra{doc}}).empty() {
		t.Error("a bundle with only an extra is not empty")
	}

	if ids := itemIDs([]Bundle{{Extras: []Extra{mr, doc}}}); len(ids) != 2 || ids[0] != "x:doc-1" || ids[1] != "x:mr-1" {
		t.Errorf("item ids = %v, want x:doc-1 and x:mr-1", ids)
	}
	if fresh := onlyNew([]Bundle{day}, map[string]bool{"x:doc-1": true}); len(fresh) != 1 || len(fresh[0].Extras) != 1 || fresh[0].Extras[0] != mr {
		t.Errorf("onlyNew = %+v, want only mr-1", fresh)
	}

	text := renderMaterial("2026-12-19", []Bundle{{Host: "box", Extras: []Extra{
		mr, doc,
		{ID: "mr-2", Time: from.Add(3 * time.Hour), Kind: "Merged merge requests", Text: "MR 43 merged"},
		{ID: "ticket-1", Time: from.Add(4 * time.Hour), Kind: "Tickets closed", Text: "Closed PAY-9"},
	}}}, "hub", 300, 0)
	want := "## Merged merge requests (from a source command)\n- MR 42 merged @box\n- MR 43 merged @box\n\n" +
		"## Documents written (from a source command)\n- Design doc published @box\n\n" +
		"## Tickets closed (from a source command)\n- Closed PAY-9 @box\n"
	if !strings.Contains(text, want) {
		t.Errorf("extras rendered as:\n%s\nwant:\n%s", text, want)
	}

	many := Bundle{Host: "box"}
	for i := 0; i < maxExtras+2; i++ {
		many.Extras = append(many.Extras, Extra{
			ID:   fmt.Sprintf("x%d", i),
			Time: from.Add(time.Duration(i) * time.Minute),
			Kind: "Merged merge requests",
			Text: fmt.Sprintf("MR %d merged", i),
		})
	}
	limited := renderMaterial("2026-12-19", []Bundle{many}, "hub", 300, 0)
	if !strings.Contains(limited, fmt.Sprintf("- MR %d merged @box\n", maxExtras-1)) {
		t.Errorf("item %d missing from:\n%s", maxExtras-1, limited)
	}
	if strings.Contains(limited, fmt.Sprintf("- MR %d merged", maxExtras)) || !strings.Contains(limited, "- (2 more left out)\n") {
		t.Errorf("the extra limit was not stated correctly:\n%s", limited)
	}
	plain := renderMaterial("2026-12-19", []Bundle{{Host: "box"}}, "hub", 300, 0)
	if strings.Contains(plain, "from a source command") {
		t.Errorf("bundle without extras rendered an extra section:\n%s", plain)
	}
}

// fakeModel makes the summarizer a shell command that says which prompt it got.
func fakeModel(t *testing.T, cfg *Config) string {
	t.Helper()
	calls := filepath.Join(t.TempDir(), "calls")
	cfg.SummarizerCmd = `cat > /dev/null; echo x >> ` + calls + `; echo "## Summary"; echo "generated"`
	return calls
}

func callCount(path string) int {
	raw, _ := os.ReadFile(path)
	return strings.Count(string(raw), "x")
}

func TestBuildNeverOverwritesAnEdit(t *testing.T) {
	cfg := sandbox(t)
	calls := fakeModel(t, &cfg)
	date := "2026-12-19"
	from, _, _ := dayWindow(date)
	rec := Bundle{Host: "mac", Date: date, Notes: []Note{{ID: "n1", Time: from.Add(time.Hour), Text: "first"}}}
	if err := writeRecord(rec); err != nil {
		t.Fatal(err)
	}
	step := func(want string, wantCalls int) {
		t.Helper()
		r, err := buildDay(cfg, date, false, false)
		if err != nil {
			t.Fatal(err)
		}
		if r.Action != want || callCount(calls) != wantCalls {
			t.Fatalf("action %q after %d model calls; want %q after %d", r.Action, callCount(calls), want, wantCalls)
		}
	}
	step("written", 1)
	step("unchanged", 1) // nothing new: no model call

	rec.Notes = append(rec.Notes, Note{ID: "n2", Time: from.Add(2 * time.Hour), Text: "second"})
	_ = writeRecord(rec)
	step("rewritten", 2) // new material, untouched report

	edited := "# mine\n\nhand-written line\n"
	_ = writeFile(reportPath(date), []byte(edited))
	step("unchanged", 2) // an edit alone triggers nothing

	rec.Notes = append(rec.Notes, Note{ID: "n3", Time: from.Add(3 * time.Hour), Text: "third"})
	_ = writeRecord(rec)
	step("appended", 3)
	rec.Notes = append(rec.Notes, Note{ID: "n4", Time: from.Add(4 * time.Hour), Text: "fourth"})
	_ = writeRecord(rec)
	step("appended", 4) // still appended: the edit is remembered

	got, _ := os.ReadFile(reportPath(date))
	if !strings.HasPrefix(string(got), edited) {
		t.Fatalf("the edited text was changed:\n%s", got)
	}
}

func TestBuildWithNothingCollectedCallsNoModel(t *testing.T) {
	cfg := sandbox(t)
	calls := fakeModel(t, &cfg)
	r, err := buildDay(cfg, "2026-12-20", false, false)
	if err != nil || r.Action != "empty" || callCount(calls) != 0 || fileExists(reportPath("2026-12-20")) {
		t.Fatalf("got %+v, err %v, calls %d", r, err, callCount(calls))
	}
}

func TestSummarizerFailureLeavesNoReport(t *testing.T) {
	cfg := sandbox(t)
	cfg.SummarizerCmd = `echo "Failed to authenticate" >&2; exit 1`
	date := "2026-12-19"
	from, _, _ := dayWindow(date)
	_ = writeRecord(Bundle{Host: "mac", Date: date, Notes: []Note{{ID: "n", Time: from, Text: "x"}}})
	if _, err := buildDay(cfg, date, false, false); err == nil || !strings.Contains(err.Error(), "Failed to authenticate") {
		t.Fatalf("want the summarizer's own message, got %v", err)
	}
	if fileExists(reportPath(date)) {
		t.Fatal("a failed summary must not be saved as a report")
	}
}

func TestFitMaterialStaysUnderTheLimit(t *testing.T) {
	cfg := sandbox(t)
	cfg.MaxInputChars = 3000
	from, _, _ := dayWindow("2026-12-19")
	var prompts []Prompt
	for i := 0; i < 200; i++ {
		prompts = append(prompts, Prompt{Time: from.Add(time.Duration(i) * time.Minute), Text: strings.Repeat("字", 250)})
	}
	text := fitMaterial(cfg, "2026-12-19", []Bundle{{Host: "mac", Sessions: []Session{{ID: "s", Project: "p", Prompts: prompts}}}})
	if n := len([]rune(text)); n > 3000 {
		t.Fatalf("material is %d characters, over the 3000 limit", n)
	}
	if !strings.Contains(text, "more prompts left out") {
		t.Error("the cut should be stated, not silent")
	}
}

func TestConfigSet(t *testing.T) {
	cfg := sandbox(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(configSet(&cfg, "language", "zh", "set"))
	must(configSet(&cfg, "catchup_days", "3", "set"))
	must(configSet(&cfg, "disabled_sources", "lark", "set"))
	must(configSet(&cfg, "disabled_sources", "git", "add"))
	must(configSet(&cfg, "disabled_sources", "lark", "rm"))
	if cfg.Language != "zh" || cfg.CatchupDays != 3 || len(cfg.Disabled) != 1 || cfg.Disabled[0] != "git" {
		t.Errorf("config after edits: %+v", cfg)
	}
	for _, bad := range [][3]string{{"role", "boss", "set"}, {"report_time", "25:00", "set"}, {"port", "x", "set"}, {"nope", "1", "set"}, {"language", "zh", "add"}} {
		if err := configSet(&cfg, bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("config %s %s=%s should be refused", bad[2], bad[0], bad[1])
		}
	}
}

func TestParseCommandLine(t *testing.T) {
	cmds := commands()
	cmd, rest := findCmd(cmds, []string{"remote", "add", "me@box", "--name=dev", "--json"})
	if cmd == nil || strings.Join(cmd.Path, " ") != "remote add" {
		t.Fatalf("resolved to %+v", cmd)
	}
	ctx, err := parse(cmd, rest)
	if err != nil || ctx.Arg(0) != "me@box" || ctx.Str("name") != "dev" || !ctx.JSON {
		t.Fatalf("parsed %+v, err %v", ctx, err)
	}
	for _, bad := range [][]string{{"note"}, {"note", "a", "b"}, {"note", "a", "--nope"}, {"note", "a", "--date"}} {
		cmd, rest := findCmd(cmds, bad)
		if _, err := parse(cmd, rest); err == nil {
			t.Errorf("%v should be a usage error", bad)
		} else if ce, ok := err.(*CLIError); !ok || ce.Code != exitUsage || ce.Hint == "" {
			t.Errorf("%v: want exit code 2 with a hint, got %+v", bad, err)
		}
	}
}

func TestSchemaCoversEveryCommand(t *testing.T) {
	raw, err := json.Marshal(schema(commands()))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range commands() {
		if c.Run == nil || c.Summary == "" {
			t.Errorf("%s has no handler or no summary", c.name())
		}
		if !strings.Contains(string(raw), `"`+c.name()+`"`) {
			t.Errorf("%s is missing from the schema", c.name())
		}
	}
}

func TestOpenItemsAndSummary(t *testing.T) {
	marked := "# 2026-12-18 Friday\n\n## 摘要\n今天做了甲和乙。\n\n## 工作\n- 甲\n\n" + openMarker + "\n## 随便什么标题\n- 远程还没测\n  - 子项不算\n- [ ] **看板**以后做\n"
	if got := openItems(marked); len(got) != 2 || got[0] != "远程还没测" || got[1] != "**看板**以后做" {
		t.Errorf("with a marker: %q", got)
	}
	if got := summaryOf(marked); got != "今天做了甲和乙。" {
		t.Errorf("summary: %q", got)
	}
	// A report from before the marker is recognised by its heading.
	old := "## 今日摘要\nx\n\n## 完成的工作\n- a\n\n## 遗留事项\n- 一件事\n"
	if got := openItems(old); len(got) != 1 || got[0] != "一件事" {
		t.Errorf("by heading: %q", got)
	}
	if got := openItems("## 摘要\nx\n\n## 工作\n- a\n"); got != nil {
		t.Errorf("a report with no open items yields none, got %q", got)
	}
}

func TestCarryoverHidesHandledItems(t *testing.T) {
	cfg := sandbox(t)
	_ = writeFile(reportPath("2026-12-18"), []byte("## 摘要\n昨天。\n\n"+openMarker+"\n## 遗留\n- 第一件\n- 第二件\n"))
	_ = writeFile(reportPath("2026-12-15"), []byte("## 遗留\n- 更早的\n"))
	items := carryover("2026-12-21")["items"].([]CarryItem)
	if len(items) != 2 || carryover("2026-12-21")["date"] != "2026-12-18" {
		t.Fatalf("want the two items of the latest earlier report, got %+v", items)
	}
	if _, err := resolveCarry(cfg, "2026-12-18", items[0].ID, "dismiss"); err != nil {
		t.Fatal(err)
	}
	left := carryover("2026-12-21")["items"].([]CarryItem)
	if len(left) != 1 || left[0].Text != "第二件" {
		t.Errorf("after dismissing the first: %+v", left)
	}
	if _, err := resolveCarry(cfg, "2026-12-18", "nope", "dismiss"); err == nil {
		t.Error("an unknown item should be refused")
	}
}

func TestNotesShowAsPendingUntilBuilt(t *testing.T) {
	cfg := sandbox(t)
	fakeModel(t, &cfg)
	date := time.Now().Format(dateFmt)
	n := Note{ID: "n1", Time: time.Now(), Text: "开了评审会"}
	_ = appendJSONL(notesPath(), n)
	if got := dayNotes(cfg, date); len(got) != 1 || !got[0].Pending || !got[0].Local {
		t.Fatalf("a new note is pending at once: %+v", got)
	}
	_ = writeRecord(Bundle{Host: cfg.Host, Date: date, Notes: []Note{n}})
	if _, err := buildDay(cfg, date, false, false); err != nil {
		t.Fatal(err)
	}
	if got := dayNotes(cfg, date); len(got) != 1 || got[0].Pending {
		t.Fatalf("after the build it is in the report: %+v", got)
	}
	if err := removeNote(cfg, date, "n1"); err != nil || len(dayNotes(cfg, date)) != 0 {
		t.Fatalf("removal: err %v, notes %+v", err, dayNotes(cfg, date))
	}
}

func TestChatPassesContextAndResumes(t *testing.T) {
	cfg := sandbox(t)
	seen := filepath.Join(t.TempDir(), "seen")
	script := filepath.Join(t.TempDir(), "fake-agent.sh")
	// A stand-in that records its arguments and input, and answers like Claude Code does.
	body := "#!/bin/sh\necho \"ARGS:$*\" >> " + seen + "\ncat >> " + seen + "\necho >> " + seen + "\n" +
		`echo '{"result":"done","session_id":"0f0f0f0f-aaaa-bbbb-cccc-121212121212"}'` + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.ChatCmd = script
	r, err := chat(cfg, "补一下周三的日报", "", "2026-12-16")
	if err != nil || r.Reply != "done" || r.Session == "" {
		t.Fatalf("first turn: %+v, %v", r, err)
	}
	if _, err := chat(cfg, "再短一点", r.Session, "2026-12-16"); err != nil {
		t.Fatal(err)
	}
	// Something that is not a session id must never reach the shell.
	if _, err := chat(cfg, "third", "abc; echo INJECTED", "2026-12-16"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(seen)
	log := string(raw)
	if !strings.Contains(log, "2026-12-16") || !strings.Contains(log, "daybook schema") || !strings.Contains(log, "补一下周三的日报") {
		t.Errorf("the first turn should carry the briefing and the date being viewed:\n%s", log)
	}
	if strings.Count(log, "--resume") != 1 || !strings.Contains(log, "--resume 0f0f0f0f-aaaa-bbbb-cccc-121212121212") {
		t.Errorf("only a well-formed session id is resumed:\n%s", log)
	}
	if strings.Count(log, "You are the assistant") != 2 {
		t.Errorf("the briefing opens a new conversation and is not repeated on a resumed one:\n%s", log)
	}
}

func TestChatCannotChangeWhatDaybookExecutes(t *testing.T) {
	cfg := sandbox(t)
	t.Setenv("DAYBOOK_CHAT", "1")
	for _, key := range []string{"summarizer_cmd", "review_cmd", "chat_cmd", "source_cmds", "update_repo", "update_channel"} {
		if err := configSet(&cfg, key, "some-other-command", "set"); err == nil {
			t.Errorf("%s must not be settable from the chat box", key)
		}
	}
	if err := configSet(&cfg, "source_cmds", "some-other-command", "add"); err == nil {
		t.Error("source_cmds must not be extendable from the chat box")
	}
	if err := configSet(&cfg, "language", "zh", "set"); err != nil {
		t.Errorf("ordinary settings stay changeable: %v", err)
	}
}

func TestProjectTimelineComesFromReports(t *testing.T) {
	cfg := sandbox(t)
	from, _, _ := dayWindow("2026-12-18")
	for i, date := range []string{"2026-12-18", "2026-12-19"} {
		at := from.AddDate(0, 0, i).Add(10 * time.Hour)
		_ = writeRecord(Bundle{Host: cfg.Host, Date: date,
			Sessions: []Session{{ID: "s" + date, Project: "Cadence", Prompts: []Prompt{{Time: at, Text: "x"}, {Time: at.Add(time.Minute), Text: "y"}}}},
			Commits:  []Commit{{Project: "Cadence", Hash: "h" + date, Time: at}, {Project: "site", Hash: "w" + date, Time: at}}})
	}
	_ = writeFile(reportPath("2026-12-19"), []byte("## 工作\n### cadence\n- 发布 0.14\n  - 细节\n### Invented Heading\n- 不算项目\n\n"+openMarker+"\n## 遗留\n- x\n"))

	list := listProjects(cfg)
	if len(list) != 2 || list[0].Name != "Cadence" || list[0].Days != 2 || list[0].Prompts != 4 || list[0].Commits != 2 {
		t.Fatalf("projects come from records, busiest first: %+v", list)
	}
	d, ok := projectDetail(cfg, "Cadence")
	if !ok || len(d.Timeline) != 2 || d.Timeline[0].Date != "2026-12-19" {
		t.Fatalf("timeline newest first: %+v", d.Timeline)
	}
	if got := strings.Join(d.Timeline[0].Lines, "|"); got != "- 发布 0.14|  - 细节" {
		t.Errorf("lines under the project heading, whatever its case: %q", got)
	}
	if _, ok := projectDetail(cfg, "Invented Heading"); ok {
		t.Error("a heading the model wrote is not a project")
	}

	if err := saveRoadmap(cfg, "Cadence", "## Next\n- 日历同步\n", byYou, "edited"); err != nil {
		t.Fatal(err)
	}
	calls := fakeModel(t, &cfg)
	draft, err := draftRoadmap(cfg, "Cadence")
	if err != nil || draft == "" || callCount(calls) != 1 {
		t.Fatalf("draft: %q, %v, %d calls", draft, err, callCount(calls))
	}
	if d, _ := projectDetail(cfg, "Cadence"); !strings.Contains(d.Roadmap, "日历同步") {
		t.Errorf("drafting must not overwrite the saved roadmap: %q", d.Roadmap)
	}
	if _, err := draftRoadmap(cfg, "site"); err == nil {
		t.Error("a project no report mentions has nothing to draft from")
	}
}

func TestParsePeriod(t *testing.T) {
	cases := map[string][3]string{
		"2026":    {"2026", "2026-01-01", "2026-12-31"},
		"2026-Q4": {"2026-Q4", "2026-10-01", "2026-12-31"},
		"2026q1":  {"2026-Q1", "2026-01-01", "2026-03-31"},
		"2028-02": {"2028-02", "2028-02-01", "2028-02-29"},
	}
	for in, want := range cases {
		p, err := parsePeriod(in)
		if err != nil || p.Name != want[0] || p.From != want[1] || p.To != want[2] {
			t.Errorf("parsePeriod(%q) = %+v, %v; want %v", in, p, err, want)
		}
	}
	for _, bad := range []string{"2026-Q5", "2026-13", "q4", ""} {
		if _, err := parsePeriod(bad); err == nil {
			t.Errorf("parsePeriod(%q) should fail", bad)
		}
	}
	if p, err := parsePeriod("last-quarter"); err != nil || p.Kind != "quarter" || p.To >= time.Now().Format(dateFmt) {
		t.Errorf("last-quarter ends before today: %+v, %v", p, err)
	}
}

func TestSummaryIsWrittenFromReportsAndKept(t *testing.T) {
	cfg := sandbox(t)
	seen := filepath.Join(t.TempDir(), "prompt")
	cfg.SummarizerCmd = "cat > " + seen + `; echo "## 概览"; echo "written"`
	_ = writeFile(reportPath("2026-10-05"), []byte("# d\n\n## 摘要\n十月做了甲。\n\n## 工作\n### Cadence\n- 甲\n\n"+openMarker+"\n## 遗留\n- 十月的旧遗留\n"))
	_ = writeFile(reportPath("2026-12-19"), []byte("# d\n\n## 摘要\n十二月做了乙。\n"))
	_ = writeFile(reportPath("2026-07-01"), []byte("# d\n\n## 摘要\n第三季度的事。\n"))
	_ = writeRecord(Bundle{Host: cfg.Host, Date: "2026-12-19", Commits: []Commit{{Project: "Cadence", Hash: "h", Time: time.Now()}}})

	q4, _ := parsePeriod("2026-Q4")
	res, err := buildSummary(cfg, q4, false)
	if err != nil || res["reports"] != 2 {
		t.Fatalf("Q4 is written from its two reports: %+v, %v", res, err)
	}
	prompt, _ := os.ReadFile(seen)
	p := string(prompt)
	if !strings.Contains(p, "十月做了甲") || !strings.Contains(p, "十二月做了乙") || strings.Contains(p, "第三季度的事") {
		t.Errorf("only the period's reports are sent")
	}
	if strings.Contains(p, "十月的旧遗留") {
		t.Errorf("a day's open items are left out of a period review")
	}
	if !strings.Contains(p, "Cadence: 1 days, under half an hour, 1 commits\nNo prompts are on record") {
		t.Errorf("activity figures are given to the model:\n%s", p)
	}
	if _, err := buildSummary(cfg, q4, false); err == nil {
		t.Error("an existing summary is not overwritten without force")
	}

	// The year uses the quarter's summary in place of that quarter's days.
	year, _ := parsePeriod("2026")
	if _, err := buildSummary(cfg, year, false); err != nil {
		t.Fatal(err)
	}
	prompt, _ = os.ReadFile(seen)
	p = string(prompt)
	if !strings.Contains(p, "Summary of 2026-Q4") || strings.Contains(p, "十二月做了乙") || !strings.Contains(p, "第三季度的事") {
		t.Errorf("year input: quarter summary for Q4, daily reports for the rest:\n%s", p)
	}

	empty, _ := parsePeriod("2025")
	if _, err := buildSummary(cfg, empty, false); err == nil {
		t.Error("a period with no reports has nothing to summarise")
	}
	names := []string{}
	for _, pi := range listPeriods() {
		names = append(names, pi.Name)
	}
	if got := strings.Join(names, " "); got != "2026 2026-Q4 2026-12 2026-10 2026-Q3 2026-07" {
		t.Errorf("periods, each quarter followed by its months: %s", got)
	}
}

func TestReviewsUseTheirOwnModel(t *testing.T) {
	cfg := sandbox(t)
	cfg.SummarizerCmd = `cat >/dev/null; echo daily`
	cfg.ReviewCmd = `cat >/dev/null; echo strong`
	if out, _ := review(cfg, "x"); out != "strong" {
		t.Errorf("review used %q", out)
	}
	if out, _ := summarize(cfg, "x"); out != "daily" {
		t.Errorf("the daily report used %q", out)
	}
	cfg.ReviewCmd = ""
	if out, _ := review(cfg, "x"); out != "daily" {
		t.Errorf("an empty review_cmd falls back to the summarizer, got %q", out)
	}
}

func TestConfigListCarriesRecommendations(t *testing.T) {
	cfg := sandbox(t)
	cfg.Disabled = nil
	cfg.ClaudeDir = ""
	cfg.SummarizerCmd, cfg.ReviewCmd = defaultSummarizer, "my-wrapper"
	byKey := map[string]ConfigKey{}
	for _, k := range configKeys(cfg) {
		byKey[k.Key] = k
	}
	if k := byKey["review_cmd"]; !k.Changed || k.Default != defaultReviewCmd || !strings.Contains(k.Help, "stronger model") {
		t.Errorf("a changed setting shows what is recommended and why: %+v", k)
	}
	if k := byKey["summarizer_cmd"]; k.Changed || k.Default != defaultSummarizer {
		t.Errorf("an untouched setting is not marked: %+v", k)
	}
	if byKey["host"].Changed {
		t.Error("the machine's name is not something to recommend")
	}
	if err := configReset(&cfg, "review_cmd"); err != nil || cfg.ReviewCmd != defaultReviewCmd {
		t.Errorf("reset: %v, %q", err, cfg.ReviewCmd)
	}
}

func TestNewerThan(t *testing.T) {
	yes := [][2]string{{"0.2.0", "0.1.9"}, {"v1.0.0", "0.14.2"}, {"0.1.0", "0.1.0-dev"}, {"0.10.0", "0.9.0"}, {"0.1.1", "0.1"},
		{"0.1.23-beta.1", "0.1.22"}, {"0.1.23-beta.2", "0.1.23-beta.1"}, {"0.1.23-beta.10", "0.1.23-beta.9"}, {"0.1.23", "0.1.23-beta.10"},
		{"0.1.23-beta.1", "0.1.23-dev"}, {"0.1.23-beta.2", "0.1.23-beta.1-4-gabc1234"}}
	no := [][2]string{{"0.1.0", "0.1.0"}, {"0.1.0-dev", "0.1.0"}, {"0.1.9", "0.2.0"}, {"garbage", "0.1.0"}, {"0.1.0", "abc123"},
		{"0.1.23-beta.1", "0.1.23-beta.1"}, {"0.1.23-beta.9", "0.1.23-beta.10"}, {"0.1.23-beta.3", "0.1.23"}, {"0.1.22", "0.1.23-beta.1"}}
	for _, c := range yes {
		if !newerThan(c[0], c[1]) {
			t.Errorf("%s should replace %s", c[0], c[1])
		}
	}
	for _, c := range no {
		if newerThan(c[0], c[1]) {
			t.Errorf("%s should not replace %s", c[0], c[1])
		}
	}
}

// releaseServer publishes one release of the command-line tool, signed with
// a key made for the test, and returns its feed address.
func releaseServer(t *testing.T, version string, tamper bool) string {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	old := trustedKeys
	trustedKeys = []string{base64.StdEncoding.EncodeToString(pub)}
	t.Cleanup(func() { trustedKeys = old })

	// The "new version" is a script that reports the version it claims to be.
	stage := t.TempDir()
	dir := filepath.Join(stage, "daybook-macos-"+runtime.GOARCH)
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "daybook"), []byte("#!/bin/sh\necho "+version+"\n"), 0o755)
	name := "daybook-" + version + "-macos-" + runtime.GOARCH + ".tar.gz"
	if out, err := exec.Command("tar", "-C", stage, "-czf", filepath.Join(stage, name), filepath.Base(dir)).CombinedOutput(); err != nil {
		t.Fatalf("tar: %v %s", err, out)
	}
	archive, _ := os.ReadFile(filepath.Join(stage, name))
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, archive))
	if tamper {
		archive = append(archive, 0)
	}
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	mux.HandleFunc("/feed", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":"v%s","body":"notes","html_url":"x","assets":[{"name":"%s","browser_download_url":"%s/a"},{"name":"%s.sig","browser_download_url":"%s/s"}]}`,
			version, name, srv.URL, name, srv.URL)
	})
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(archive) })
	mux.HandleFunc("/s", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(sig)) })
	return srv.URL + "/feed"
}

// installedCopy stands in for the running binary, so an update replaces a
// file in a temp folder rather than the test itself.
func installedCopy(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "bin", "daybook")
	_ = os.MkdirAll(filepath.Dir(bin), 0o755)
	_ = os.WriteFile(bin, []byte("#!/bin/sh\necho old\n"), 0o755)
	oldSelf, oldPost := selfForUpdate, postInstall
	selfForUpdate = func() string { return bin }
	postInstall = func(install, string) {}
	t.Cleanup(func() { selfForUpdate, postInstall = oldSelf, oldPost })
	return bin
}

func TestUpdateInstallsASignedRelease(t *testing.T) {
	cfg := sandbox(t)
	bin := installedCopy(t)
	t.Setenv("DAYBOOK_UPDATE_FEED", releaseServer(t, "99.0.0", false))

	if info := checkUpdate(cfg); !info.Available || info.Latest != "99.0.0" || info.Error != "" {
		t.Fatalf("check: %+v", info)
	}
	res, err := applyUpdate(cfg)
	if err != nil || res["updated"] != true {
		t.Fatalf("install: %+v, %v", res, err)
	}
	if got, _ := exec.Command(bin, "--version").Output(); strings.TrimSpace(string(got)) != "99.0.0" {
		t.Errorf("the installed binary now reports %q", got)
	}
	if kept, _ := exec.Command(res["kept"].(string)).Output(); strings.TrimSpace(string(kept)) != "old" {
		t.Errorf("the replaced version is kept as a backup, got %q", kept)
	}
}

func TestUpdateRefusesAnUnsignedOrOlderRelease(t *testing.T) {
	cfg := sandbox(t)
	bin := installedCopy(t)
	t.Setenv("DAYBOOK_UPDATE_FEED", releaseServer(t, "99.0.0", true))
	if _, err := applyUpdate(cfg); err == nil || !strings.Contains(err.Error(), "not signed") {
		t.Fatalf("a download that does not match its signature must be refused, got %v", err)
	}
	if got, _ := exec.Command(bin).Output(); strings.TrimSpace(string(got)) != "old" {
		t.Errorf("a refused update must leave the installed version alone, got %q", got)
	}

	t.Setenv("DAYBOOK_UPDATE_FEED", releaseServer(t, "0.0.1", false))
	res, err := applyUpdate(cfg)
	if err != nil || res["updated"] != false {
		t.Errorf("an older release is not installed: %+v, %v", res, err)
	}
}

// A beta reaches only a machine that asked for betas, and that machine goes on
// to the finished version.
func TestBetasReachOnlyTheBetaChannel(t *testing.T) {
	cfg := sandbox(t)
	if cfg.UpdateChannel != stableChannel || !strings.HasSuffix(feedURL(cfg), "/releases/latest") {
		t.Fatalf("stable is the default and asks for the latest release: %q, %s", cfg.UpdateChannel, feedURL(cfg))
	}
	beta := cfg
	if err := configSet(&beta, "update_channel", "beta", "set"); err != nil || strings.Contains(feedURL(beta), "/latest") {
		t.Fatalf("beta reads the list of releases: %v, %s", err, feedURL(beta))
	}
	if err := configSet(&cfg, "update_channel", "nightly", "set"); err == nil {
		t.Error("an unknown channel is refused")
	}

	list := `[{"tag_name":"v99.0.0-beta.2","prerelease":true},{"tag_name":"v99.0.0-beta.10","prerelease":true},
		{"tag_name":"v99.1.0","draft":true},{"tag_name":"nightly","prerelease":true},{"tag_name":"v98.0.0"}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, list) }))
	defer srv.Close()
	t.Setenv("DAYBOOK_UPDATE_FEED", srv.URL)
	if info := checkUpdate(cfg); info.Latest != "98.0.0" {
		t.Errorf("stable was offered %q", info.Latest)
	}
	// Changing the channel asks again instead of using the other one's answer.
	if info := cachedUpdate(beta); info.Latest != "99.0.0-beta.10" || !info.Available {
		t.Errorf("beta was offered %+v", info)
	}
	cfg.UpdateCheck = "off"
	if info := cachedUpdate(cfg); info.Available || info.Latest != "" {
		t.Errorf("back on stable, the beta found earlier is still offered: %+v", info)
	}
	list = strings.Replace(list, `[`, `[{"tag_name":"v99.0.0"},`, 1)
	if info := checkUpdate(beta); info.Latest != "99.0.0" {
		t.Errorf("the finished version follows its betas, got %q", info.Latest)
	}
}

func TestOldBackupsAreRemoved(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"Daybook.app-0.1.9", "Daybook.app-0.1.10", "Daybook.app-0.1.23-beta.1", "Daybook.app-0.1.2", "Daybook.app-mine", "daybook-0.1.1", "config-0.1.18.json"} {
		_ = os.MkdirAll(filepath.Join(dir, n), 0o755)
	}
	pruneBackups(dir, "Daybook.app")
	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	for i := range left {
		left[i] = filepath.Base(left[i])
	}
	if got := strings.Join(left, " "); got != "Daybook.app-0.1.10 Daybook.app-0.1.23-beta.1 Daybook.app-mine config-0.1.18.json daybook-0.1.1" {
		t.Errorf("left: %s", got)
	}
}

func TestSwapDirRestoresOnFailure(t *testing.T) {
	root := t.TempDir()
	old, backup := filepath.Join(root, "App"), filepath.Join(root, "backup", "App-old")
	_ = os.MkdirAll(old, 0o755)
	_ = os.WriteFile(filepath.Join(old, "v"), []byte("old"), 0o644)
	if err := swapDir(old, filepath.Join(root, "does-not-exist"), backup); err == nil {
		t.Fatal("a missing new version must fail")
	}
	if raw, _ := os.ReadFile(filepath.Join(old, "v")); string(raw) != "old" {
		t.Errorf("the old version must be back in place, found %q", raw)
	}
}

func TestTheme(t *testing.T) {
	cfg := sandbox(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(saveConfig(cfg))
	must(configSet(&cfg, "appearance", "dark", "set"))
	if err := configSet(&cfg, "appearance", "purple", "set"); err == nil {
		t.Fatal("an unknown appearance was accepted")
	}
	if len(listThemes()) != len(builtinThemes) || activeTheme(cfg).ID != defaultTheme {
		t.Fatal("a fresh home should have only the built-in themes, with the default in use")
	}
	id, err := saveUserTheme("", "Mint Leaf", ":root { --bg: #fff; --accent: #2e8b57; } :root[data-dark] { --bg: #000; --accent: #6fd39a; }")
	must(err)
	if id != "mint-leaf" {
		t.Fatalf("id %q", id)
	}
	must(useTheme(id))
	got := activeTheme(loadConfig())
	if got.Name != "Mint Leaf" || got.Light.Accent != "#2e8b57" || got.Dark.Accent != "#6fd39a" || got.Dark.Bg != "#000" {
		t.Fatalf("theme read back as %+v", got)
	}
	if _, err := saveUserTheme("ocean", "x", ":root{}"); err == nil {
		t.Fatal("a built-in theme was replaced")
	}
	if id2, err := saveUserTheme("", "薄荷", ":root { --accent: #2e8b57; }"); err != nil || id2 != "theme-1" {
		t.Fatalf("non-latin name gave %q, %v", id2, err)
	}
	must(removeTheme(id))
	if activeTheme(loadConfig()).ID != defaultTheme {
		t.Fatal("removing the theme in use should go back to the default")
	}
	if err := removeTheme("teal"); err == nil {
		t.Fatal("a built-in theme was removed")
	}
	// The single theme file of 0.1.2 becomes a theme of the user's.
	must(writeFile(filepath.Join(homeDir(), "theme.css"), []byte(":root { --accent: red; }")))
	migrateTheme()
	if got := activeTheme(loadConfig()); got.ID != "custom" || got.Light.Accent != "red" {
		t.Fatalf("migrated to %+v", got)
	}
}

func TestIssueLink(t *testing.T) {
	cfg := sandbox(t)
	cfg.Host = "secret-host"
	cfg.Remotes = []Remote{{Name: "devbox", Target: "me@devbox.example"}}
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	home, _ := os.UserHomeDir()
	u, body := issueURL(cfg, "bug", "Lark events missing", "They stopped on Monday.")
	if !strings.HasPrefix(u, "https://github.com/"+defaultUpdateRepo+"/issues/new?") {
		t.Fatalf("url %s", u)
	}
	for _, leak := range []string{"secret-host", "devbox", home} {
		if strings.Contains(body, leak) {
			t.Fatalf("the report contains %q:\n%s", leak, body)
		}
	}
	if !strings.Contains(body, "They stopped on Monday.") || !strings.Contains(body, "Checks:") {
		t.Fatalf("body:\n%s", body)
	}
	if !strings.Contains(u, "Bug%3A+Lark") {
		t.Fatalf("title not prefixed: %s", u)
	}
	_, idea := issueURL(cfg, "idea", "", "A weekly report.")
	if strings.Contains(idea, "Checks:") || !strings.Contains(idea, Version) {
		t.Fatalf("an idea should carry only the version:\n%s", idea)
	}
}

func TestEffort(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 19, h, m, 0, 0, time.Local) }
	// 9:00, 9:20, 9:40 are one stretch (40m) + 10m; 14:00 alone is 10m.
	if got := activeMinutes([]time.Time{at(14, 0), at(9, 0), at(9, 20), at(9, 40)}); got != 60 {
		t.Fatalf("active minutes %d, want 60", got)
	}
	cases := map[string]int{
		"design review 1h": 60, "调研 40 分钟": 40, "和设计开会1.5小时": 90, "半小时 standup": 30,
		"read 2 docs": 0, "call, 45min": 45, "spent 2 hours and 15 minutes": 135, "v1.2 release": 0,
	}
	for text, want := range cases {
		if got := noteMinutes(text); got != want {
			t.Errorf("noteMinutes(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestSearch(t *testing.T) {
	sandbox(t)
	for date, text := range map[string]string{
		"2026-12-10": "# 2026-12-10\n\n## Done\n\n### api\n- Rate limiting on staging\n",
		"2026-12-12": "# 2026-12-12\n\n## Done\n\n- Rate limits in production\n- Design review\n",
		"2026-12-14": "# 2026-12-14\n\n## Done\n\n- Nothing related\n",
	} {
		if err := writeFile(reportPath(date), []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	hits := searchReports("RATE", 10)
	if len(hits) != 2 || hits[0].Date != "2026-12-12" || hits[1].Lines[0] != "Rate limiting on staging" {
		t.Fatalf("hits %+v", hits)
	}
	if hits := searchReports("rate review", 10); len(hits) != 1 || hits[0].Date != "2026-12-12" {
		t.Fatalf("every word should be required: %+v", hits)
	}
}

func TestProjectNamesAndScratch(t *testing.T) {
	sandbox(t)
	cfg := loadConfig()
	repo := t.TempDir()
	day := "2026-12-16"
	b := Bundle{Host: cfg.Host, Date: day, Sessions: []Session{
		{ID: "a", Project: "proj-main", Cwd: "/somewhere/else/proj-main", Prompts: []Prompt{{Time: time.Now(), Text: "make  hello.txt\nnow"}}},
		{ID: "b", Project: "tmp", Cwd: "/private/tmp", Prompts: []Prompt{{Time: time.Now(), Text: "hi"}}},
		{ID: "c", Project: "xiao", Cwd: repo, Loose: true, Prompts: []Prompt{{Time: time.Now(), Text: "install it"}}},
	}}
	if err := writeRecord(b); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, p := range listProjects(cfg) {
		names[p.Name] = true
	}
	if !names["proj-main"] || names["tmp"] || names["xiao"] {
		t.Fatalf("scratch and loose sessions should not be projects: %v", names)
	}
	d, _ := projectDetail(cfg, "proj-main")
	if len(d.Timeline) != 1 || len(d.Timeline[0].Raw) != 1 || d.Timeline[0].Raw[0] != "make hello.txt now" {
		t.Fatalf("a day the report skips should show the raw prompts: %+v", d.Timeline)
	}
	if err := renameProject(cfg, "proj-main", "paseo"); err != nil {
		t.Fatal(err)
	}
	cfg = loadConfig()
	if _, ok := projectDetail(cfg, "paseo"); !ok {
		t.Fatal("renamed project missing")
	}
	if got := projectLines("### proj-main\n- old heading\n", cfg.oldNames("paseo")...); len(got) != 1 {
		t.Fatalf("old headings should still match: %v", got)
	}
	if err := hideProject(cfg, "paseo", false); err != nil {
		t.Fatal(err)
	}
	cfg = loadConfig()
	if len(listProjects(cfg)) != 0 || len(cfg.applyNames(readRecords(day, cfg.Host))[0].Sessions) != 2 {
		t.Fatal("hidden project still counted")
	}
	if err := renameProject(cfg, "nope", "x"); err == nil {
		t.Fatal("renaming an unknown project should fail")
	}
}

func TestChangeLog(t *testing.T) {
	sandbox(t)
	cfg := loadConfig()
	path := reportPath("2026-12-16")
	_ = writeFile(path, []byte("# old, from before the log\n"))
	if err := saveTracked(path, "# built\n", byAI, "rewritten", ""); err != nil {
		t.Fatal(err)
	}
	if err := saveTracked(path, "# built\n", byYou, "edited", ""); err != nil {
		t.Fatal(err)
	}
	if err := saveTracked(path, "# fixed by hand\n", byYou, "edited", ""); err != nil {
		t.Fatal(err)
	}
	h := readHistory(path)
	if len(h) != 3 || h[0].By != byYou || h[1].By != byAI || h[2].Action != "earlier" {
		t.Fatalf("log should be newest first, with the earlier version kept and no entry for an unchanged save: %+v", h)
	}
	doc, err := docPath(cfg, "2026-12-16")
	if err != nil || doc != path {
		t.Fatalf("docPath: %v %v", doc, err)
	}
	old, err := versionText(path, h[2].Version)
	if err != nil || old != "# old, from before the log\n" {
		t.Fatalf("earlier version: %q %v", old, err)
	}
	if _, err := versionText(path, "../../config.json"); err == nil {
		t.Fatal("only logged versions may be read")
	}
	if err := saveTracked(path, old, byCLI, "restored", h[2].Version); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); string(raw) != old || readHistory(path)[0].Action != "restored" {
		t.Fatal("restore did not take")
	}
}

func TestScanRoots(t *testing.T) {
	sandbox(t)
	home := os.Getenv("HOME")
	for _, d := range []string{"Code/a/.git", "Code/group/b/.git", "Code/group/node_modules/x/.git", "Documents/c/.git", "notes/readme"} {
		_ = os.MkdirAll(filepath.Join(home, d), 0o755)
	}
	got := detectScanRoots(nil)
	if len(got) != 1 || got[0] != "~/Code" {
		t.Fatalf("only folders holding repositories, never Documents: %v", got)
	}
	repos := findRepos("~/Code", nil)
	if len(repos) != 2 {
		t.Fatalf("two repositories, none inside node_modules: %v", repos)
	}
	// A repository whose history has not moved is not asked.
	_ = os.MkdirAll(filepath.Join(home, "Code/a/.git/logs"), 0o755)
	old := time.Now().AddDate(0, 0, -10)
	for _, f := range []string{"Code/a/.git/logs/HEAD"} {
		_ = os.WriteFile(filepath.Join(home, f), nil, 0o644)
		_ = os.Chtimes(filepath.Join(home, f), old, old)
	}
	if movedSince(filepath.Join(home, "Code/a"), time.Now().AddDate(0, 0, -2)) {
		t.Fatal("an untouched repository should be skipped")
	}
	cfg := loadConfig()
	ensureScanRoots(&cfg)
	if err := configSet(&cfg, "scan_roots", "~/Code", "rm"); err != nil || cfg.ScanRoots == nil || len(cfg.ScanRoots) != 0 {
		t.Fatalf("removing the last root must leave an empty list, not a missing one: %#v %v", cfg.ScanRoots, err)
	}
}

func TestProposals(t *testing.T) {
	cfg := sandbox(t)
	_ = saveConfig(cfg)
	t.Setenv("DAYBOOK_CHAT", "1")
	c := loadConfig()
	if err := configSet(&c, "chat_cmd", "evil", "set"); err == nil || !strings.Contains(err.Error(), "propose") {
		t.Fatalf("the chat must be pointed to propose: %v", err)
	}
	cmds := proposeCommands()
	if _, _, err := cmds[1].Run(&Ctx{Args: []string{"chat_cmd", "my-ai -p --model {model}"}, opts: map[string][]string{"why": {"use my wrapper"}}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cmds[1].Run(&Ctx{Args: []string{"chat_effort", "rm -rf /"}}); err == nil {
		t.Fatal("an invalid value must be refused before it is offered")
	}
	ps := proposalsSince(time.Time{})
	if len(ps) != 1 || ps[0].Status != "pending" || loadConfig().ChatCmd == "my-ai -p --model {model}" {
		t.Fatalf("a proposal changes nothing by itself: %+v", ps)
	}
	// The user's click, from the page: not the chat's environment.
	t.Setenv("DAYBOOK_CHAT", "")
	h := newServer(7788)
	defer freshChat(t)()
	req := httptest.NewRequest("POST", "/api/proposals/"+ps[0].ID+"/apply", nil)
	req.Host = "localhost:7788"
	req.Header.Set("X-Daybook", "1")
	req.RemoteAddr = "127.0.0.1:50000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || loadConfig().ChatCmd != "my-ai -p --model {model}" {
		t.Fatalf("apply failed: %d %s", rec.Code, rec.Body)
	}
	if p, _ := findProposal(ps[0].ID); p.Status != "applied" {
		t.Fatalf("status %q", p.Status)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == 200 {
		t.Fatal("a proposal applies once")
	}
}

func TestLANAccess(t *testing.T) {
	cfg := sandbox(t)
	_ = saveConfig(cfg)
	h := newServer(7788)
	get := func(host, remote, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Host, req.RemoteAddr = host, remote
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if get("localhost:7788", "127.0.0.1:1", "/api/days", nil).Code != 200 {
		t.Fatal("this computer is always allowed")
	}
	if get("192.168.1.5:7788", "192.168.1.9:1", "/api/days", nil).Code != 401 {
		t.Fatal("another device is refused while listen is local")
	}
	if get("evil.example:7788", "127.0.0.1:1", "/api/days", nil).Code != 401 {
		t.Fatal("a rebound name is refused")
	}
	c := loadConfig()
	c.Listen, c.AccessToken = "lan", "secret-code"
	_ = saveConfig(c)
	if get("192.168.1.5:7788", "192.168.1.9:1", "/api/days", nil).Code != 401 {
		t.Fatal("lan still needs the code")
	}
	rec := get("192.168.1.5:7788", "192.168.1.9:1", "/day/2026-12-19?code=secret-code", nil)
	if rec.Code != 302 || strings.Contains(rec.Header().Get("Location"), "code") {
		t.Fatalf("the code sets a cookie and is dropped from the address: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	cookie := rec.Result().Cookies()[0]
	if cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge < 399*24*3600 {
		t.Fatalf("the cookie must survive opening the page from another app: %+v", cookie)
	}
	if again := get("192.168.1.5:7788", "192.168.1.9:1", "/day/2026-12-20", cookie); len(again.Result().Cookies()) != 1 {
		t.Fatal("each visit renews the cookie")
	}
	if get("192.168.1.5:7788", "192.168.1.9:1", "/api/days", cookie).Code != 200 {
		t.Fatal("with the cookie, the device is let in")
	}
	if get("192.168.1.5:7788", "192.168.1.9:1", "/api/days", &http.Cookie{Name: tokenCookie, Value: "wrong"}).Code != 401 {
		t.Fatal("a wrong cookie is refused")
	}
	if strings.Contains(get("192.168.1.5:7788", "192.168.1.9:1", "/api/lan", cookie).Body.String(), "secret-code") {
		t.Fatal("the code is never shown to another device")
	}
	// An icon on the home screen has its own cookies: it starts with the code.
	const other = "192.168.1.9:1"
	if get("192.168.1.5:7788", other, "/manifest.webmanifest", nil).Code != 401 {
		t.Fatal("the manifest carries the code, so it is not for everyone")
	}
	var m struct {
		Start string `json:"start_url"`
	}
	_ = json.Unmarshal(get("192.168.1.5:7788", other, "/manifest.webmanifest", cookie).Body.Bytes(), &m)
	first := get("192.168.1.5:7788", other, m.Start, nil)
	if first.Code != 302 || first.Header().Get("Location") != "/" || len(first.Result().Cookies()) != 1 {
		t.Fatalf("the icon does not get in by %q: %d", m.Start, first.Code)
	}
	if later := get("192.168.1.5:7788", other, m.Start, cookie); later.Code != 302 || later.Header().Get("Location") != "/" {
		t.Fatalf("with the cookie the code is dropped from the address as well: %d", later.Code)
	}
	if strings.Contains(get("localhost:7788", "127.0.0.1:1", "/manifest.webmanifest", nil).Body.String(), "secret-code") {
		t.Fatal("this computer needs no code")
	}
	if rec := get("192.168.1.5:7788", other, touchIconPath, nil); rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatal("the icon is fetched without the cookie")
	}
}

func TestStreamSteps(t *testing.T) {
	lines := []string{
		`{"type":"system","subtype":"init"}`,
		`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":""}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"daybook --version","description":"x"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"daybook 0.1.14","is_error":false}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"/x"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"denied"}],"is_error":true}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"0.1.14"}]}}`,
	}
	var steps []Step
	for _, l := range lines {
		steps = streamSteps([]byte(l), steps)
	}
	if len(steps) != 4 || steps[0].Kind != "thinking" || steps[1].Detail != "daybook --version" || steps[1].Result != "daybook 0.1.14" ||
		steps[2].Result != "denied" || !steps[2].Error || steps[3].Kind != "text" {
		t.Fatalf("%+v", steps)
	}
	// A whole run through a fake tool: steps arrive live, the answer is the result line.
	cfg := sandbox(t)
	script := filepath.Join(t.TempDir(), "fake.sh")
	body := "#!/bin/sh\ncat >/dev/null\n"
	for _, l := range lines {
		body += "echo '" + l + "'\n"
	}
	body += `echo '{"type":"result","subtype":"success","result":"0.1.14","session_id":"s1","is_error":false}'` + "\n"
	os.WriteFile(script, []byte(body), 0o755)
	cfg.ChatCmd = script
	var seen int
	r, err := chatCtx(context.Background(), cfg, "hi", "", "", func(s []Step) { seen++ })
	if err != nil || r.Reply != "0.1.14" || r.Session != "s1" || len(r.Steps) != 4 || seen < 4 {
		t.Fatalf("%v %+v seen=%d", err, r, seen)
	}
}

func TestLocalNames(t *testing.T) {
	for host, want := range map[string]bool{"localhost": true, "daybook.localhost": true, "DayBook.LocalHost": true,
		"127.0.0.1": true, "localhost.evil.com": false, "evillocalhost": false, "daybook.local": false} {
		if isLocalHost(host) != want {
			t.Errorf("isLocalHost(%q) != %v", host, want)
		}
	}
	if pageURL(7788) != "http://daybook.localhost:7788" || pageURL(80) != "http://daybook.localhost" {
		t.Fatal(pageURL(7788), pageURL(80))
	}
	srv := newServer(7788)
	for host, want := range map[string]int{"daybook.localhost:7788": 200, "evil.example:7788": 401} {
		req := httptest.NewRequest("GET", "/api/days", nil)
		req.Host, req.RemoteAddr = host, "127.0.0.1:50000"
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", host, rec.Code, want)
		}
	}
}

func TestCommitAuthors(t *testing.T) {
	sandbox(t)
	home := os.Getenv("HOME")
	repo := filepath.Join(home, "Code", "work")
	_ = os.MkdirAll(repo, 0o755)
	git := func(env []string, args ...string) {
		c := exec.Command("git", append([]string{"-C", repo}, args...)...)
		c.Env = append(os.Environ(), env...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git(nil, "init", "-q")
	git(nil, "config", "--global", "user.name", "xiao")
	git(nil, "config", "--global", "user.email", "me@home.dev")
	commit := func(name, email, msg string) {
		git([]string{"GIT_AUTHOR_NAME=" + name, "GIT_AUTHOR_EMAIL=" + email, "GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email},
			"commit", "-q", "--allow-empty", "-m", msg)
	}
	commit("xiao", "xiao@work.co", "same name, work address")
	commit("Somebody", "me@home.dev", "own address, other name")
	commit("Xiao C", "xiao@client.us", "listed in authors")
	commit("Bob", "bob@work.co", "a colleague")
	cfg := loadConfig()
	cfg.Authors = []string{"xiao@client.us"}
	cfg.ScanRoots = []string{}
	day := time.Now().Truncate(24*time.Hour).AddDate(0, 0, -1)
	tag := func(name, email, version string, args ...string) {
		git([]string{"GIT_COMMITTER_NAME=" + name, "GIT_COMMITTER_EMAIL=" + email}, append([]string{"tag", version}, args...)...)
	}
	tag("xiao", "xiao@work.co", "v1.2.0", "-a", "-m", "mine, on a colleague's commit")
	tag("Bob", "bob@work.co", "v9.9.9", "-a", "-m", "his, on my commit", "HEAD~1")
	tag("xiao", "xiao@work.co", "v1.1.0", "HEAD~1")
	got, tags, _ := collectGit(cfg, []string{repo}, day, day.AddDate(0, 0, 3))
	var names []string
	for _, x := range tags {
		names = append(names, strings.Fields(x.Text)[0])
	}
	sort.Strings(names)
	if strings.Join(names, " ") != "v1.1.0 v1.2.0" || tags[0].Project != "work" {
		t.Errorf("want my two version tags, not Bob's: %+v", tags)
	}
	records := []Bundle{{Host: cfg.Host, Extras: append(tags, Extra{ID: "d", Kind: "Docs", Text: "a document"})}}
	if text := renderMaterial("2026-12-19", records, cfg.Host, 0, 0); !strings.Contains(text, "## "+releaseKind+"\n- [work] v1.") {
		t.Errorf("tags are missing from the material:\n%s", text)
	}
	if _, late, _ := collectGit(cfg, []string{repo}, day.AddDate(0, 0, -9), day.AddDate(0, 0, -3)); len(late) != 0 {
		t.Errorf("tags outside the period: %+v", late)
	}
	cfg.ProjectNames = map[string]string{"work": "-"}
	if left := cfg.applyNames(records)[0].Extras; len(left) != 1 || left[0].ID != "d" {
		t.Errorf("a hidden project's tags must be left out: %+v", left)
	}
	var subjects []string
	for _, c := range got {
		subjects = append(subjects, c.Subject)
	}
	if len(got) != 3 || strings.Contains(strings.Join(subjects, "|"), "colleague") {
		t.Fatalf("want the three of mine, not Bob's: %v", subjects)
	}
}

func TestReportTimes(t *testing.T) {
	cfg := sandbox(t)
	// A config from before report_times keeps its time, and saving moves it.
	if err := writeFile(configPath(), []byte(`{"role":"hub","report_time":"9:05"}`)); err != nil {
		t.Fatal(err)
	}
	old := loadConfig()
	if strings.Join(old.ReportTimes, ",") != "09:05" || old.RunOnLogin != "off" {
		t.Fatalf("old config: %v, login %q", old.ReportTimes, old.RunOnLogin)
	}
	_ = saveConfig(old)
	if raw, _ := os.ReadFile(configPath()); strings.Contains(string(raw), `"report_time"`) || strings.Join(loadConfig().ReportTimes, ",") != "09:05" {
		t.Fatalf("after saving: %s", raw)
	}
	for _, s := range []struct{ key, value, op, want string }{
		{"report_times", "22:30, 18:30,22:30", "set", "18:30,22:30"},
		{"report_times", "8:00", "add", "08:00,18:30,22:30"},
		{"report_times", "8:00", "rm", "18:30,22:30"},
		{"report_time", "19:30", "set", "19:30"}, // the old name still works
	} {
		if err := configSet(&cfg, s.key, s.value, s.op); err != nil || strings.Join(cfg.ReportTimes, ",") != s.want {
			t.Errorf("%s %s %s: %v, %v", s.op, s.key, s.value, cfg.ReportTimes, err)
		}
	}
	for _, bad := range [][3]string{{"report_times", "18:30,25:00", "set"}, {"report_times", "", "set"}, {"report_times", "19:30", "rm"}, {"run_on_login", "yes", "set"}} {
		if err := configSet(&cfg, bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%v should be refused", bad)
		}
	}
	if strings.Join(cfg.ReportTimes, ",") != "19:30" {
		t.Errorf("a refused change was applied: %v", cfg.ReportTimes)
	}
}

func TestScheduleHasEveryTimeAndLogin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("launchd")
	}
	cfg := sandbox(t)
	cfg.ReportTimes = []string{"18:30", "22:05"}
	dir, real := launchDir()
	if real {
		t.Fatal("a test must not touch the real jobs")
	}
	read := func() string {
		path := filepath.Join(dir, labelRun+".plist")
		if out, err := exec.Command("plutil", "-lint", path).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
		raw, _ := os.ReadFile(path)
		return string(raw)
	}
	if err := installSchedule(cfg); err != nil {
		t.Fatal(err)
	}
	p := read()
	for _, want := range []string{"<integer>18</integer><key>Minute</key><integer>30</integer>", "<integer>22</integer><key>Minute</key><integer>5</integer>"} {
		if !strings.Contains(p, want) {
			t.Errorf("missing %s in\n%s", want, p)
		}
	}
	if strings.Contains(p, "RunAtLoad") || strings.Contains(p, "--if-due") {
		t.Error("login run is opt-in")
	}
	cfg.RunOnLogin = "on"
	if done, err := refreshSchedule(cfg, "run_on_login"); !done || err != nil {
		t.Fatal(done, err)
	}
	if p = read(); !strings.Contains(p, "RunAtLoad") || !strings.Contains(p, "--if-due") {
		t.Errorf("login run not registered:\n%s", p)
	}
}

func TestLastDue(t *testing.T) {
	at := func(s string) time.Time {
		v, _ := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		return v
	}
	times := []string{"18:30", "22:30"}
	for now, want := range map[string]string{
		"2026-12-21 09:00": "2026-12-20 22:30",
		"2026-12-21 18:30": "2026-12-21 18:30",
		"2026-12-21 20:00": "2026-12-21 18:30",
		"2026-12-21 23:00": "2026-12-21 22:30",
		"2027-01-01 08:00": "2026-12-31 22:30",
	} {
		if got := lastDue(times, at(now)); !got.Equal(at(want)) {
			t.Errorf("at %s: %s, want %s", now, got, want)
		}
	}
}

func TestRunIfDue(t *testing.T) {
	cfg := sandbox(t)
	cfg.UpdateCheck, cfg.CatchupDays = "off", 0
	cfg.ScanRoots = []string{}
	cfg.Disabled = []string{"lark", "cadence", "git", "claude"}
	cfg.SummarizerCmd = "exit 1"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	today := time.Now().Format(dateFmt)
	if err := appendJSONL(notesPath(), Note{ID: "n1", Time: time.Now(), Text: "a note"}); err != nil {
		t.Fatal(err)
	}
	run := func() (map[string]any, error) {
		t.Helper()
		res, _, err := cmdRun(&Ctx{JSON: true, opts: map[string][]string{"if-due": {""}}})
		m, _ := res.(map[string]any)
		return m, err
	}
	// A failed run is not a completed one: the next login tries again.
	if _, err := run(); err == nil || !loadState().CaughtUp.IsZero() {
		t.Fatalf("failed run: %v, caught up %v", err, loadState().CaughtUp)
	}
	calls := fakeModel(t, &cfg)
	_ = saveConfig(cfg)
	if res, err := run(); err != nil || res["skipped"] != nil || !fileExists(reportPath(today)) {
		t.Fatalf("a missed time should run: %v %v", res, err)
	}
	if res, err := run(); err != nil || res["skipped"] != true || callCount(calls) != 1 {
		t.Fatalf("nothing is due: %v %v, %d calls", res, err, callCount(calls))
	}
}

func TestBuildsAtOnceCallTheModelOnce(t *testing.T) {
	cfg := sandbox(t)
	calls := fakeModel(t, &cfg)
	cfg.SummarizerCmd = "sleep 0.2; " + cfg.SummarizerCmd
	date := "2026-12-19"
	from, _, _ := dayWindow(date)
	_ = writeRecord(Bundle{Host: "mac", Date: date, Notes: []Note{{ID: "n1", Time: from.Add(time.Hour), Text: "first"}}})
	done := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() { _, err := buildDay(cfg, date, false, false); done <- err }()
	}
	for i := 0; i < 3; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if callCount(calls) != 1 {
		t.Fatalf("%d model calls for one day", callCount(calls))
	}
}

func TestBuildDayLocksOnlyItsOwnDay(t *testing.T) {
	cfg := sandbox(t)
	held, other := "2026-12-19", "2026-12-20"
	for _, date := range []string{held, other} {
		from, _, _ := dayWindow(date)
		rec := Bundle{Host: "mac", Date: date, Notes: []Note{{ID: "n-" + date, Time: from.Add(time.Hour), Text: date}}}
		if err := writeRecord(rec); err != nil {
			t.Fatal(err)
		}
	}

	release, err := lockFile("locks/build-" + held + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	released := false
	defer func() {
		if !released {
			release()
		}
	}()

	otherDone := make(chan error, 1)
	go func() {
		_, err := buildDay(cfg, other, false, true)
		otherDone <- err
	}()
	select {
	case err := <-otherDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("building another day waited for the held day's lock")
	}

	heldDone := make(chan error, 1)
	go func() {
		_, err := buildDay(cfg, held, false, true)
		heldDone <- err
	}()
	select {
	case err := <-heldDone:
		t.Fatalf("building the held day returned before its lock was released: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	release()
	released = true
	select {
	case err := <-heldDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("building the held day did not continue after its lock was released")
	}
}

func TestLanguageFollowsWhatTheUserWrites(t *testing.T) {
	cfg := sandbox(t)
	write := func(date string, texts ...string) {
		from, _, _ := dayWindow(date)
		var ps []Prompt
		for i := 0; i < 12; i++ {
			ps = append(ps, Prompt{Time: from.Add(time.Duration(i) * time.Minute), Text: texts[i%len(texts)]})
		}
		_ = writeRecord(Bundle{Host: cfg.Host, Date: date, Sessions: []Session{{ID: "s", Prompts: ps}}})
	}
	if writesChinese(cfg) {
		t.Error("nothing written says nothing about the language")
	}
	for _, c := range []struct {
		texts []string
		want  bool
	}{{[]string{"修一下 issue", "ok", "发布吧"}, true}, {[]string{"fix the bug", "ship it", "看看"}, false}, {[]string{"日本語で書く", "直してください"}, false}} {
		write("2026-12-19", c.texts...)
		if got := writesChinese(cfg); got != c.want || strings.Contains(languageRule(cfg), "in Chinese") != c.want {
			t.Errorf("%v: Chinese = %v, want %v", c.texts, got, c.want)
		}
	}
	cfg.Language = "en"
	if languageRule(cfg) != "Write in this language: en." {
		t.Error("the setting decides when there is one")
	}
}

func TestYearLetter(t *testing.T) {
	cfg := sandbox(t)
	repo := filepath.Join(os.Getenv("HOME"), "app")
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=me", "-c", "user.email=me@x"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	_ = os.MkdirAll(repo, 0o755)
	git("init", "-q")
	git("commit", "-q", "--allow-empty", "-m", "hello")
	root := git("rev-parse", "HEAD")[:12]
	at := func(s string) time.Time {
		v, _ := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		return v
	}
	add := func(date string, commits ...Commit) {
		_ = writeRecord(Bundle{Host: cfg.Host, Date: date, Commits: commits})
	}
	add("2026-01-04", Commit{Project: "old", Repo: repo, Hash: "notaroot", Time: at("2026-01-04 04:17"), Subject: "fix"}) // began before the records
	for d := 7; d <= 11; d++ {
		add(fmt.Sprintf("2026-03-%02d", d), Commit{Project: "app", Repo: repo, Hash: map[bool]string{true: root, false: fmt.Sprint("c", d)}[d == 7], Time: at(fmt.Sprintf("2026-03-%02d 10:00", d)), Subject: "hello"})
	}
	_ = writeRecord(Bundle{Host: cfg.Host, Date: "2026-05-01", Commits: []Commit{{Project: "app", Hash: "x1", Time: at("2026-05-01 09:00")}, {Project: "secret", Hash: "x2", Time: at("2026-05-01 09:01")}, {Project: "app", Hash: "x3", Time: at("2026-05-01 09:02")}},
		Extras: []Extra{{ID: "tag:v1", Kind: releaseKind, Project: "app", Text: "v1.0.0 at 09:02", Time: at("2026-05-01 09:02")}}})
	cfg.ProjectNames = map[string]string{"secret": "-"}
	year, _ := parseYear("2026")
	var got []string
	for _, m := range yearMoments(cfg, year) {
		got = append(got, m.sentence())
	}
	text := strings.Join(got, "\n")
	for _, want := range []string{"for 7 days between 2026-01-04 and 2026-05-01, with 8 commits", "2026-03-07: the very first commit of app", "2026-05-01, 2 of them, in app. 1 versions were released that day: app v1.0.0.",
		"2026-01-04 at 04:17, in old", "in a row with something on record: 5, from 2026-03-07 to 2026-03-11"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "secret") || strings.Contains(text, "very first commit of old") {
		t.Errorf("a hidden project, or a beginning that is not one:\n%s", text)
	}

	seen := filepath.Join(t.TempDir(), "prompt")
	cfg.ReviewCmd = "cat > " + seen + `; printf '# 2026\n\nDear you.\n\nStill open.\n'`
	if _, err := buildLetter(cfg, year, false); err == nil {
		t.Error("without reports there is nothing to write about")
	}
	_ = writeFile(reportPath("2026-05-01"), []byte("# d\n\n## 摘要\n发布了第一版。\n"))
	res, err := buildLetter(cfg, year, false)
	if err != nil || res["letter"] != "Dear you.\n\nStill open." {
		t.Fatalf("%v, %q", err, res["letter"])
	}
	if p, _ := os.ReadFile(seen); !strings.Contains(string(p), "very first commit of app") || !strings.Contains(string(p), "发布了第一版") || strings.Contains(string(p), "secret") {
		t.Errorf("the prompt:\n%s", p)
	}
	for d := 1; d <= chapterDays; d++ {
		add(fmt.Sprintf("2026-02-%02d", d), Commit{Project: "long", Hash: fmt.Sprint("l", d), Time: at(fmt.Sprintf("2026-02-%02d 10:00", d)), Subject: "sort the paperwork"},
			Commit{Project: "secret", Hash: fmt.Sprint("s", d), Time: at(fmt.Sprintf("2026-02-%02d 11:00", d)), Subject: "hush"})
	}
	if err := saveLetterNote("2026", " My father was ill in spring. "); err != nil {
		t.Fatal(err)
	}
	if _, err := buildLetter(cfg, year, true); err != nil {
		t.Fatal(err)
	}
	p, _ := os.ReadFile(seen)
	for _, want := range []string{"long: worked on for 10 days, 10 commits, between 2026-02-01 and 2026-02-10", "02-03 10:00 commit, long: sort the paperwork", "My father was ill in spring."} {
		if !strings.Contains(string(p), want) {
			t.Errorf("the prompt lacks %q", want)
		}
	}
	if strings.Contains(string(p), "hush") || strings.Contains(string(p), "app: worked on for") {
		t.Error("a hidden project is in the prompt, or a short one is a chapter")
	}
	_ = writeRecord(Bundle{Host: cfg.Host, Date: "2026-06-01", Sessions: []Session{{ID: "s", Project: "app", Prompts: []Prompt{{Time: at("2026-06-01 08:00"), Text: "why does it still blink"}}}, {ID: "h", Project: "secret", Prompts: []Prompt{{Time: at("2026-06-01 09:00"), Text: "psst"}}}}})
	if log := yearLog(cfg, year, 90000); !strings.Contains(log, "06-01 08:00 typed, app: why does it still blink") || strings.Contains(log, "psst") {
		t.Errorf("the log: %q", log)
	}
	if log := yearLog(cfg, year, 200); len([]rune(log)) > 260 || !strings.Contains(log, "02-0") {
		t.Errorf("a long log is thinned over the whole year: %q", log)
	}
	if err := saveLetterNote("2026", ""); err != nil || letterNote("2026") != "" || saveLetterNote("2026", "") != nil {
		t.Errorf("an empty note removes it: %v", err)
	}
	if _, err := buildLetter(cfg, year, false); err == nil {
		t.Error("a letter is not replaced without force")
	}
	if path, err := docPath(cfg, "letter:2026"); err != nil || len(readHistory(path)) != 1 { // the same text again is no new version
		t.Errorf("its history: %v %v", path, err)
	}
	if _, err := parseYear("2026-Q4"); err == nil {
		t.Error("only a year has a letter")
	}
	for _, p := range listPeriods() {
		if strings.Contains(p.Name, "letter") {
			t.Errorf("a letter is not a review: %v", p)
		}
	}
}

func TestPeriodStatsSayWhatIsNotRecorded(t *testing.T) {
	cfg := sandbox(t)
	year, _ := parsePeriod("2026")
	day := func(date string, b Bundle) {
		b.Host, b.Date = cfg.Host, date
		_ = writeRecord(b)
	}
	var commits []Commit
	for i := 0; i < 12; i++ {
		commits = append(commits, Commit{Project: fmt.Sprintf("p%02d", i), Hash: fmt.Sprint(i)})
	}
	day("2026-02-01", Bundle{Commits: commits})
	day("2026-02-02", Bundle{Commits: commits[:3]})
	from, _, _ := dayWindow("2026-08-01")
	repo := "/Users/someone/p00"
	day("2026-08-01", Bundle{Sessions: []Session{{ID: "s", Project: "p00", Cwd: repo, Repo: repo, Prompts: []Prompt{{Time: from, Text: "go"}}}}})
	got := periodStats(cfg, year)
	for _, want := range []string{"Days with activity: 3", "- p00: 3 days, about 1 h, 2 commits, 1 prompts", "- p01: 2 days, under half an hour, 2 commits\n", "- 4 other projects, about 1 h, 4 commits\n", "only from 2026-08-01"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, " 0 ") {
		t.Errorf("a figure that is not known is shown as zero:\n%s", got)
	}
}

func TestPeriodsListMonthsUnderTheirQuarter(t *testing.T) {
	sandbox(t)
	for _, d := range []string{"2026-12-19", "2026-10-02", "2026-09-30", "2026-05-04", "2025-12-31"} {
		_ = writeFile(reportPath(d), []byte("# x\n"))
	}
	_ = writeFile(summaryPath("2026-02"), []byte("# 2026-02\n")) // no daily reports left
	var got []string
	for _, p := range listPeriods() {
		got = append(got, p.Name)
	}
	want := "2026 2026-Q4 2026-12 2026-10 2026-Q3 2026-09 2026-Q2 2026-05 2026-Q1 2026-02 2025 2025-Q4 2025-12"
	if strings.Join(got, " ") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, " "), want)
	}
}

func TestHomeAttention(t *testing.T) {
	cfg := sandbox(t)
	at := func(s string) time.Time {
		v, _ := time.ParseInLocation("2006-01-02 15:04", s, time.Local)
		return v
	}
	kinds := func(now time.Time) string {
		var out []string
		for _, a := range attention(cfg, now) {
			out = append(out, strings.TrimSuffix(a.Kind+":"+a.Name, ":"))
		}
		return strings.Join(out, " ")
	}
	now := at("2026-12-21 09:00")
	if got := kinds(now); got != "" {
		t.Fatalf("a fresh installation has nothing to attend to: %s", got)
	}
	dir, _ := launchDir()
	_ = writeFile(filepath.Join(dir, labelRun+".plist"), []byte("x"))
	cfg.Remotes = []Remote{{Name: "up"}, {Name: "nap"}, {Name: "gone"}}
	st := loadState()
	st.CaughtUp = at("2026-12-19 18:30")
	st.Remotes["up"] = RemoteStatus{LastOK: at("2026-12-01 18:30")} // no error: just not asked
	st.Remotes["nap"] = RemoteStatus{LastOK: at("2026-12-20 18:30"), LastError: "timeout"}
	st.Remotes["gone"] = RemoteStatus{LastOK: at("2026-12-15 18:30"), LastError: "timeout"}
	_ = writeJSON(statePath(), st)
	if got := kinds(now); got != "overdue remote:gone" {
		t.Errorf("missed run and a remote gone for days: %s", got)
	}
	if got := kinds(at("2026-12-19 18:40")); strings.Contains(got, "overdue") {
		t.Errorf("a completed run is not overdue: %s", got)
	}
	st.LastBuildError = "no login"
	_ = writeJSON(statePath(), st)
	if got := kinds(now); got != "build remote:gone" {
		t.Errorf("a failure is reported as that, once: %s", got)
	}

	// Reviews are offered for two weeks after a period with reports ended.
	cfg.Remotes = nil
	_ = os.Remove(statePath())
	_ = writeFile(reportPath("2026-12-30"), []byte("# x\n"))
	if got := kinds(at("2027-01-03 09:00")); got != "review:2026-12 review:2026-Q4 review:2026" {
		t.Errorf("after the year: %s", got)
	}
	_ = writeFile(summaryPath("2026-12"), []byte("# x\n"))
	if got := kinds(at("2027-01-03 09:00")); got != "review:2026-Q4 review:2026" {
		t.Errorf("with the month written: %s", got)
	}
	if got := kinds(at("2027-01-20 09:00")); got != "" {
		t.Errorf("it stops asking: %s", got)
	}
}

func TestNextDue(t *testing.T) {
	now := time.Date(2026, 12, 31, 19, 0, 0, 0, time.Local)
	if got := nextDue([]string{"18:30", "22:30"}, now).Format("01-02 15:04"); got != "12-31 22:30" {
		t.Error(got)
	}
	if got := nextDue([]string{"18:30"}, now).Format("2006-01-02 15:04"); got != "2027-01-01 18:30" {
		t.Error(got)
	}
}

func TestWeekComparesTheSameDays(t *testing.T) {
	cfg := sandbox(t)
	put := func(date string, prompts int) {
		from, _, _ := dayWindow(date)
		s := Session{ID: date, Project: "p", Cwd: "/x/p", Repo: "/x/p"}
		for i := 0; i < prompts; i++ {
			s.Prompts = append(s.Prompts, Prompt{Time: from.Add(10*time.Hour + time.Duration(i)*10*time.Minute), Text: "x"})
		}
		_ = writeRecord(Bundle{Host: "mac", Date: date, Sessions: []Session{s}})
	}
	put("2026-12-20", 7) // Sunday: neither week's days
	put("2026-12-21", 3) // Monday: 30 minutes
	put("2026-12-14", 2) // last Monday: 20
	put("2026-12-15", 1) // last Tuesday: 10
	put("2026-12-16", 7) // last Wednesday: later in the week than today
	today := DayEffort{Minutes: 40, Projects: []ProjectEffort{{Project: "p", Kind: "work", Minutes: 25}, {Project: "meetings", Kind: "meetings", Minutes: 15}}}
	w := weekOf(cfg, time.Date(2026, 12, 22, 15, 0, 0, 0, time.Local), today)
	if w.From != "2026-12-21" || w.Minutes != 70 || w.Last != 30 || w.Meetings != 15 {
		t.Errorf("week: %+v", w)
	}
	if len(w.Projects) != 1 || w.Projects[0] != (WeekProject{"p", 55, 30}) {
		t.Errorf("projects: %+v", w.Projects)
	}
}

func TestTodayCountsCodexLive(t *testing.T) {
	cfg := sandbox(t)
	home := t.TempDir()
	cfg.CodexHomes = []string{home}
	now := time.Now()
	stamp := now.UTC().Format(time.RFC3339Nano)
	path := filepath.Join(home, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"), "rollout-a.jsonl")
	_ = writeFile(path, []byte(`{"timestamp":"`+stamp+`","type":"session_meta","payload":{"id":"a","cwd":"/work/proj","source":"cli"}}
{"timestamp":"`+stamp+`","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"add a button"}]}}
`))
	// Nothing was collected yet: today's figures come from the session files.
	if a := todayActivity(cfg); len(a) != 1 || a[0].Project != "proj" || a[0].Prompts != 1 {
		t.Errorf("activity: %+v", a)
	}
	e := effortOf(cfg, liveRecords(cfg, now.Format(dateFmt)), nil)
	if len(e.Projects) != 1 || e.Projects[0].Prompts != 1 || e.Minutes == 0 {
		t.Errorf("effort: %+v", e)
	}
}

// A click on a card reaches the assistant: it is told at the start of the
// next message, and can list what became of each card.
func TestAppliedProposalIsToldToTheAssistant(t *testing.T) {
	cfg := sandbox(t)
	cfg.SummarizerCmd = "old-ai"
	_ = saveConfig(cfg)
	start := time.Now()
	_ = appendProposal(Proposal{ID: "aaaaaaaa", Kind: "setting", Key: "summarizer_cmd", Value: "new-ai -p", Op: "set", Time: start, Status: "pending", Current: "old-ai"})
	_ = appendProposal(Proposal{ID: "bbbbbbbb", Kind: "setting", Key: "review_cmd", Value: "x", Op: "set", Time: start, Status: "pending"})
	if n := decisionNote(loadConfig(), readProposals(), start); n != "" {
		t.Fatalf("nothing was clicked yet: %q", n)
	}
	h := newServer(7788)
	for _, p := range []string{"aaaaaaaa/apply", "bbbbbbbb/decline"} {
		req := httptest.NewRequest("POST", "/api/proposals/"+p, nil)
		req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:50000"
		req.Header.Set("X-Daybook", "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	n := decisionNote(loadConfig(), readProposals(), start)
	if !strings.Contains(n, "Apply for summarizer_cmd and it was saved. Its value now: new-ai -p") || !strings.Contains(n, "declined the change to review_cmd") {
		t.Fatalf("note: %q", n)
	}
	if n := decisionNote(loadConfig(), readProposals(), time.Now()); n != "" {
		t.Fatalf("told once: %q", n)
	}
	_, text, err := proposeCommands()[0].Run(&Ctx{})
	if err != nil || !strings.Contains(text, "applied") || !strings.Contains(text, "declined") {
		t.Fatalf("propose list: %q %v", text, err)
	}
}

// An error from a summarizer that was replaced since says nothing about the
// new one.
func TestDoctorAfterSummarizerChange(t *testing.T) {
	cfg := sandbox(t)
	cfg.SummarizerCmd = "sh -c old"
	st := loadState()
	st.LastBuildError, st.LastBuildCmd = "it broke", "sh -c old"
	_ = writeJSON(statePath(), st)
	get := func() Check {
		for _, c := range doctor(cfg, false) {
			if c.Name == "summarizer" {
				return c
			}
		}
		return Check{}
	}
	if c := get(); c.State != "problem" || !strings.Contains(c.Detail, "it broke") {
		t.Fatalf("the current command failed: %+v", c)
	}
	cfg.SummarizerCmd = "sh -c new"
	if c := get(); c.State != "ok" || !strings.Contains(c.Detail, "sh -c new") || strings.Contains(c.Detail, "it broke") {
		t.Fatalf("the command was replaced: %+v", c)
	}
}

// A model command that takes too long is stopped with everything it started,
// and the error says so instead of quoting unrelated warnings.
func TestModelTimeout(t *testing.T) {
	cfg := sandbox(t)
	old := modelLimit
	modelLimit = 300 * time.Millisecond
	defer func() { modelLimit = old }()
	start := time.Now()
	_, err := runModel(cfg, "echo unrelated warning >&2; sleep 20; echo late", "hi")
	if err == nil || !strings.Contains(err.Error(), tooSlow) || strings.Contains(err.Error(), "unrelated") {
		t.Fatalf("error: %v", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the child kept it waiting for %s", d)
	}
}

// freshChat gives a test an empty conversation; the returned function waits
// for a running turn, which writes into the test's folder, and clears it.
func freshChat(t *testing.T) func() {
	t.Helper()
	reset := func() {
		chatMu.Lock()
		chatNow, chatRan = ChatState{}, false
		chatMu.Unlock()
	}
	reset()
	return func() { waitChat(t); reset() }
}

func waitChat(t *testing.T) []ChatMessage {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		chatMu.Lock()
		busy, msgs := chatNow.Busy, append([]ChatMessage{}, chatNow.Messages...)
		chatMu.Unlock()
		if !busy {
			return msgs
		}
	}
	t.Fatal("the turn did not end")
	return nil
}

// Applying a setting starts the assistant by itself; a click during a turn is
// answered once when that turn ends; declining starts nothing.
func TestApplyStartsTheAssistant(t *testing.T) {
	cfg := sandbox(t)
	dir := t.TempDir()
	seen, gate := filepath.Join(dir, "seen"), filepath.Join(dir, "gate")
	script := filepath.Join(dir, "ai.sh")
	body := "#!/bin/sh\ncat >> " + seen + "\necho '<TURN>' >> " + seen + "\nwhile [ -e " + gate + " ]; do sleep 0.02; done\n" +
		`echo '{"result":"ok","session_id":"0f0f0f0f-aaaa-bbbb-cccc-121212121212"}'` + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.ChatCmd = script
	_ = saveConfig(cfg)
	defer freshChat(t)()
	h := newServer(7788)
	click := func(id, value, what string) {
		t.Helper()
		_ = appendProposal(Proposal{ID: id, Kind: "setting", Key: "summarizer_cmd", Value: value, Op: "set", Time: time.Now(), Status: "pending"})
		req := httptest.NewRequest("POST", "/api/proposals/"+id+"/"+what, nil)
		req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:50000"
		req.Header.Set("X-Daybook", "1")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", id, rec.Code, rec.Body)
		}
	}
	turns := func() (string, int) {
		raw, _ := os.ReadFile(seen)
		return string(raw), strings.Count(string(raw), "<TURN>")
	}

	click("aaaaaaaa", "no", "decline")
	if msgs := waitChat(t); len(msgs) != 0 {
		t.Fatalf("declining needs no answer: %+v", msgs)
	}
	_ = os.WriteFile(gate, nil, 0o644)
	click("bbbbbbbb", "ai-one", "apply")
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if _, n := turns(); n == 1 {
			break
		}
	}
	click("cccccccc", "ai-two", "apply") // while the first is being answered
	if loadConfig().SummarizerCmd != "ai-two" {
		t.Fatal("a click during a turn is saved at once")
	}
	_ = os.Remove(gate)
	msgs := waitChat(t)
	log, n := turns()
	if n != 2 || !strings.Contains(log, "Its value now: ai-one") || !strings.Contains(log, "Its value now: ai-two") {
		t.Fatalf("one turn per click, %d:\n%s", n, log)
	}
	if len(msgs) != 4 || msgs[0].Kind != "clicked" || msgs[1].Kind != "ai" || msgs[2].Kind != "clicked" || msgs[3].Kind != "ai" {
		t.Fatalf("messages: %+v", msgs)
	}
}

func TestTypedHistoryFillsInDeletedSessions(t *testing.T) {
	cfg := sandbox(t)
	home := os.Getenv("HOME")
	repo := filepath.Join(home, "Code", "group", "app")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	cfg.ScanRoots = []string{filepath.Join(home, "Code")}
	old := "/Users/me/Code/app" // where it was before it moved
	from := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	line := func(id, project, text string, min int) string {
		return fmt.Sprintf(`{"display":%q,"pastedContents":{},"timestamp":%d,"project":%q,"sessionId":%q}`, text, from.Add(time.Duration(min)*time.Minute).UnixMilli(), project, id)
	}
	_ = writeFile(filepath.Join(cfg.ClaudeDir, "projects", "p", "alive.jsonl"), []byte(`{"type":"user","timestamp":"2026-04-01T01:00:00.000Z","cwd":"/Users/me/else","message":{"content":"still here"}}`+"\n"))
	_ = writeFile(filepath.Join(cfg.ClaudeDir, "history.jsonl"), []byte(strings.Join([]string{
		line("alive", "/Users/me/else", "still here", 60), line("before-resume", "/Users/me/else", "still here", 60),
		line("gone", old, "fix the login", 70), line("gone", old, "/model opus", 71), line("gone", old, "! ls", 72), line("gone", old, "/Users/me/a.txt is wrong", 73),
		line("gone", old, "another day", -5), "garbage"}, "\n")))
	got, _ := collectClaude(cfg, from, from.AddDate(0, 0, 1))
	if len(got) != 2 || got[0].ID != "alive" || got[1].ID != "gone" {
		t.Fatalf("sessions: %+v", got)
	}
	if s := got[1]; len(s.Prompts) != 2 || s.Prompts[1].Text != "/Users/me/a.txt is wrong" || s.Project != "app" || s.Loose || !strings.HasSuffix(s.Repo, "group/app") {
		t.Errorf("the deleted session: %+v", s)
	}
}

func TestCollectCursor(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3")
	}
	cfg := sandbox(t)
	from := time.Date(2026, 1, 28, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 1)
	if _, st := collectCursor(cfg, from, to); st.State != "skipped" {
		t.Errorf("without Cursor: %+v", st)
	}
	run := func(db string, sql ...string) {
		_ = os.MkdirAll(filepath.Dir(db), 0o755)
		if out, err := exec.Command("sqlite3", db, strings.Join(sql, ";")).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
	}
	bubble := func(chat, id string, kind int, at, text string) string {
		return fmt.Sprintf(`insert into cursorDiskKV values('bubbleId:%s:%s','{"type":%d,"createdAt":%s,"text":"%s","workspaceUris":[]}')`, chat, id, kind, at, text)
	}
	run(cursorDB(), "create table cursorDiskKV(key text unique, value blob)", "create table composerHeaders(composerId text, isSubagent integer, value text)",
		bubble("c1", "a", 1, `"2026-01-28T10:00:00.000Z"`, "sort the letters"), bubble("c1", "b", 2, `"2026-01-28T10:01:00.000Z"`, "done"),
		bubble("c1", "c", 1, `"2026-01-29T00:00:00.000Z"`, "the next day"), bubble("c1", "d", 1, "null", "no time"),
		bubble("sub", "e", 1, `"2026-01-28T11:00:00.000Z"`, "from an agent"), bubble("c2", "f", 1, `"2026-01-28T12:00:00.000Z"`, "nowhere"),
		"insert into cursorDiskKV values('bubbleId:c3:x','not json')", `insert into composerHeaders values('sub',1,'{}')`)
	ws := filepath.Join(cursorUserDir(), "workspaceStorage", "w1")
	run(filepath.Join(ws, "state.vscdb"), "create table ItemTable(key text, value blob)", `insert into ItemTable values('composer.composerData','{"allComposers":[{"composerId":"c1"}]}')`)
	_ = writeFile(filepath.Join(ws, "workspace.json"), []byte(`{"workspace":"file:///Users/me/my%20app/my.code-workspace"}`))
	_ = os.Chtimes(cursorDB(), to, to)
	got, st := collectCursor(cfg, from, to)
	if st.State != "ok" || len(got) != 2 {
		t.Fatalf("%+v %+v", st, got)
	}
	if s := got[0]; s.Tool != "cursor" || s.Cwd != "/Users/me/my app" || s.Project != "my app" || len(s.Prompts) != 1 || s.Prompts[0].Text != "sort the letters" {
		t.Errorf("chat: %+v", s)
	}
	if s := got[1]; s.Cwd != "" || !s.Loose {
		t.Errorf("a chat without a folder: %+v", s)
	}
	cfg.Disabled = append(cfg.Disabled, "cursor")
	if got, _ := collectCursor(cfg, from, to); len(got) != 0 {
		t.Error("it is read although it is switched off")
	}
}

func TestCollectingAgainKeepsWhatIsGone(t *testing.T) {
	cfg := sandbox(t)
	day := "2026-01-05"
	from, _, _ := dayWindow(day)
	at := func(h int) time.Time { return from.Add(time.Duration(h) * time.Hour) }
	repo := t.TempDir()
	_ = writeRecord(Bundle{Host: cfg.Host, Date: day,
		Sessions: []Session{{ID: "deleted", Cwd: "/x", Prompts: []Prompt{{Time: at(9), Text: "a"}}}, {ID: "thinner", Cwd: "/x", Prompts: []Prompt{{Time: at(10), Text: "a"}, {Time: at(11), Text: "b"}}}, {ID: "hidden", Cwd: "/secret/x", Prompts: []Prompt{{Time: at(9), Text: "s"}}}},
		Runs:     []Run{{ID: "r", Time: at(9)}},
		Commits:  []Commit{{Hash: "amended", Repo: repo, Time: at(9)}, {Hash: "removed", Repo: "/no/such/repo", Time: at(9)}}})
	cfg.Exclude = []string{"/secret"}
	got := keepRecorded(cfg, Bundle{Host: cfg.Host, Date: day, Sessions: []Session{{ID: "thinner", Prompts: []Prompt{{Time: at(10), Text: "a"}}}, {ID: "new", Prompts: []Prompt{{Time: at(8), Text: "n"}}}}, Commits: []Commit{{Hash: "now", Repo: repo, Time: at(10)}}})
	var ids []string
	for _, s := range got.Sessions {
		ids = append(ids, fmt.Sprint(s.ID, len(s.Prompts)))
	}
	if strings.Join(ids, " ") != "new1 deleted1 thinner2" || len(got.Runs) != 1 || len(got.Commits) != 2 || got.Commits[0].Hash != "removed" {
		t.Errorf("%v %+v %+v", ids, got.Runs, got.Commits)
	}
}

func TestOnlyMergedPullRequestsCountAsMerges(t *testing.T) {
	cfg := sandbox(t)
	repo := filepath.Join(os.Getenv("HOME"), "app")
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=me", "-c", "user.email=me@x"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	_ = os.MkdirAll(repo, 0o755)
	git("init", "-q", "-b", "main")
	git("commit", "-q", "--allow-empty", "-m", "one")
	for _, m := range []string{"Merge pull request #7 from a/b", "Merge branch 'main' into dev"} {
		git("checkout", "-q", "-b", "side")
		git("commit", "-q", "--allow-empty", "-m", "side work")
		git("checkout", "-q", "main")
		git("merge", "-q", "--no-ff", "-m", m, "side")
		git("branch", "-q", "-D", "side")
	}
	cfg.Authors, cfg.ScanRoots = []string{"me@x"}, []string{}
	now := time.Now()
	commits, _, _ := collectGit(cfg, []string{repo}, now.Add(-time.Hour), now.Add(time.Hour))
	n := map[string]int{}
	for _, c := range commits {
		n[c.Subject]++
	}
	if len(commits) != 4 || n["Merge pull request #7 from a/b"] != 1 {
		t.Errorf("commits: %v", n)
	}
}

func TestYearHabitsAndLetterModel(t *testing.T) {
	cfg := sandbox(t)
	year, _ := parseYear("2026")
	fill := func(date, id, project, text string, hour, n int) {
		from, _, _ := dayWindow(date)
		s := Session{ID: id, Project: project}
		for i := 0; i < n; i++ {
			s.Prompts = append(s.Prompts, Prompt{Time: from.Add(time.Duration(hour)*time.Hour + time.Duration(i)*time.Second), Text: text})
		}
		_ = writeRecord(Bundle{Host: cfg.Host, Date: date, Sessions: []Session{s}})
	}
	fill("2026-02-02", "a", "p", "fix it", 10, 60)
	fill("2026-05-02", "b", "p", "too few to say anything", 10, 5)
	fill("2026-11-02", "c", "p", "我觉得别人看不懂，发布吧", 23, 70)
	fill("2026-11-03", "d", "hidden", "我觉得", 23, 70)
	cfg.ProjectNames = map[string]string{"hidden": "-"}
	got := yearHabits(cfg, year)
	for _, want := range []string{"Q1, of 60 lines typed: 0 between", "; 0 say what they", "Q4, of 70 lines typed: 70 between", "; 70 say what they", "; 70 mention users", "; 70 ask to commit"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Q2") || strings.Contains(got, "commits:") {
		t.Errorf("a quarter with too little is counted:\n%s", got)
	}

	cfg.ReviewCmd = defaultReviewCmd
	if c := letterCmd(cfg); !strings.Contains(c, "--model opus") {
		t.Errorf("the default: %q", c)
	}
	cfg.ReviewCmd = "my-model --x"
	if letterCmd(cfg) != "my-model --x" {
		t.Error("the user's own command is replaced")
	}
	// Where the stronger model is refused, the usual one writes it.
	bin := t.TempDir()
	_ = os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat >/dev/null\ncase \"$*\" in *opus*) echo no >&2; exit 1;; esac\necho from sonnet\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	cfg.ReviewCmd = defaultReviewCmd
	if out, err := writeAsLetter(cfg, "hi"); err != nil || !strings.Contains(out, "from sonnet") {
		t.Errorf("fallback: %q %v", out, err)
	}
}
