package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The page's chat box hands a message to the user's own AI command line.
// It may look at files under the home folder (read-only, secrets excluded),
// and change things only through one command: `daybook`. It describes itself
// through `schema`, so the agent needs no instructions beyond being told it
// exists.

// defaultChatCmd runs Claude Code headless. It can read, list and search
// the home folder, except keys and credentials, and run only daybook and
// ls. It cannot write files or reach the network. Without
// showThinkingSummaries Claude Code streams thinking blocks with no text.
const defaultChatCmd = `claude -p --model {model} --effort {effort} --tools Bash Read Glob Grep --add-dir ~ ` +
	`--allowedTools "Bash(daybook *)" "Bash(ls *)" Read Glob Grep ` +
	`--disallowedTools "Read(~/.ssh/**)" "Read(~/.aws/**)" "Read(~/.gnupg/**)" "Read(~/.config/gh/**)" "Read(~/.netrc)" "Read(~/.docker/config.json)" "Read(~/.kube/**)" "Read(~/.config/daybook/**)" "Read(~/Library/Keychains/**)" "Read(**/.env*)" "Read(**/*.pem)" "Read(**/*.key)" ` +
	`--settings '{"showThinkingSummaries":true}' --output-format stream-json --verbose`

// oldChatCmds are earlier defaults; a config still holding one gets the
// current default, since the user never chose it.
var oldChatCmds = []string{
	`claude -p --model {model} --effort {effort} --tools Bash Read Glob Grep --add-dir ~ ` +
		`--allowedTools "Bash(daybook *)" "Bash(cadence *)" "Bash(ls *)" Read Glob Grep ` +
		`--disallowedTools "Read(~/.ssh/**)" "Read(~/.aws/**)" "Read(~/.gnupg/**)" "Read(~/.config/gh/**)" "Read(~/.netrc)" "Read(~/.docker/config.json)" "Read(~/.kube/**)" "Read(~/.config/daybook/**)" "Read(~/Library/Keychains/**)" "Read(**/.env*)" "Read(**/*.pem)" "Read(**/*.key)" ` +
		`--settings '{"showThinkingSummaries":true}' --output-format stream-json --verbose`,
	`claude -p --model {model} --effort {effort} --tools Bash Read Glob Grep --add-dir ~ ` +
		`--allowedTools "Bash(daybook *)" "Bash(cadence *)" "Bash(ls *)" Read Glob Grep ` +
		`--disallowedTools "Read(~/.ssh/**)" "Read(~/.aws/**)" "Read(~/.gnupg/**)" "Read(~/.config/gh/**)" "Read(~/.netrc)" "Read(~/.docker/config.json)" "Read(~/.kube/**)" "Read(~/.config/daybook/**)" "Read(~/Library/Keychains/**)" "Read(**/.env*)" "Read(**/*.pem)" "Read(**/*.key)" ` +
		`--output-format stream-json --verbose`,
	`claude -p --model {model} --effort {effort} --tools Bash Read Glob Grep --add-dir ~ ` +
		`--allowedTools "Bash(daybook *)" "Bash(cadence *)" "Bash(ls *)" Read Glob Grep ` +
		`--disallowedTools "Read(~/.ssh/**)" "Read(~/.aws/**)" "Read(~/.gnupg/**)" "Read(~/.config/gh/**)" "Read(~/.netrc)" "Read(~/.docker/config.json)" "Read(~/.kube/**)" "Read(~/.config/daybook/**)" "Read(~/Library/Keychains/**)" "Read(**/.env*)" "Read(**/*.pem)" "Read(**/*.key)" ` +
		`--output-format json`,
	`claude -p --model haiku --tools Bash Read Glob Grep --add-dir ~ ` +
		`--allowedTools "Bash(daybook *)" "Bash(cadence *)" "Bash(ls *)" Read Glob Grep ` +
		`--disallowedTools "Read(~/.ssh/**)" "Read(~/.aws/**)" "Read(~/.gnupg/**)" "Read(~/.config/gh/**)" "Read(~/.netrc)" "Read(~/.docker/config.json)" "Read(~/.kube/**)" "Read(~/.config/daybook/**)" "Read(~/Library/Keychains/**)" "Read(**/.env*)" "Read(**/*.pem)" "Read(**/*.key)" ` +
		`--output-format json`,
	`claude -p --model haiku --tools Bash --allowedTools "Bash(daybook *)" "Bash(cadence *)" --output-format json`,
}

var sessionRe = regexp.MustCompile(`^[0-9a-fA-F-]{8,64}$`)

// choiceRe is what a model or effort name may look like; it is pasted into
// a shell command line, so nothing else is allowed.
var choiceRe = regexp.MustCompile(`^[A-Za-z0-9._:/@\[\]-]{1,80}$`)

// fillChoices puts the chat box's model and effort into the command line.
func fillChoices(cmdline string, cfg Config) string {
	pick := func(v, fallback string) string {
		if choiceRe.MatchString(v) {
			return "'" + v + "'"
		}
		return fallback
	}
	cmdline = strings.ReplaceAll(cmdline, "{model}", pick(cfg.ChatModel, "haiku"))
	return strings.ReplaceAll(cmdline, "{effort}", pick(cfg.ChatEffort, "medium"))
}

// ChatOptions is what the chat box offers.
type ChatOptions struct {
	Models    []string `json:"models"`
	Efforts   []string `json:"efforts"`
	Model     string   `json:"model"`
	Effort    string   `json:"effort"`
	HasModel  bool     `json:"hasModel"`  // chat_cmd takes {model}
	HasEffort bool     `json:"hasEffort"` // chat_cmd takes {effort}
}

var (
	modelsMu      sync.Mutex
	modelsCache   []string
	modelsCacheAt time.Time
	modelsCacheOf string
)

func chatOptions(cfg Config) ChatOptions {
	o := ChatOptions{Models: cfg.ChatModels, Efforts: cfg.ChatEfforts, Model: cfg.ChatModel, Effort: cfg.ChatEffort,
		HasModel: strings.Contains(cfg.ChatCmd, "{model}"), HasEffort: strings.Contains(cfg.ChatCmd, "{effort}")}
	if c := strings.TrimSpace(cfg.ChatModelsCmd); c != "" {
		modelsMu.Lock()
		defer modelsMu.Unlock()
		// A wrapper's own list, asked again every ten minutes.
		if c != modelsCacheOf || time.Since(modelsCacheAt) > 10*time.Minute {
			modelsCache, modelsCacheOf, modelsCacheAt = nil, c, time.Now()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			cmd := exec.CommandContext(ctx, "sh", "-c", c)
			cmd.Env, cmd.Dir = modelEnv(cfg), homeDir()
			out, err := cmd.Output()
			cancel()
			if err == nil {
				for _, l := range strings.Split(string(out), "\n") {
					if l = strings.TrimSpace(l); choiceRe.MatchString(l) {
						modelsCache = append(modelsCache, l)
					}
				}
			}
		}
		if len(modelsCache) > 0 {
			o.Models = modelsCache
		}
	}
	// The current choice is always on the list, even if typed by hand.
	if o.Model != "" && !contains(o.Models, o.Model) {
		o.Models = append([]string{o.Model}, o.Models...)
	}
	if o.Effort != "" && !contains(o.Efforts, o.Effort) {
		o.Efforts = append([]string{o.Effort}, o.Efforts...)
	}
	return o
}

func chatPreamble(cfg Config, viewing string) string {
	now := time.Now()
	var b strings.Builder
	b.WriteString(internalMarker + ` You are the assistant built into the Daybook web page. Daybook is the user's work journal: it writes one report per day from their coding sessions, commits, calendar and finished tasks.

You can look at the user's files: read, list (` + "`ls`" + `) and search anything under their home folder, read-only. Keys and credentials are blocked; do not try to get around that. Use this to answer questions about their folders and projects, or to find a path before changing a setting.

You change things only by running commands:
- ` + "`daybook`" + ` — reports, notes for a day, settings, diagnosis. Run ` + "`daybook schema`" + ` once to learn every command before your first action.
`)
	b.WriteString(`
Rules:
- Reply in the language the user writes in, briefly. After changing something, say in one line what changed.
- Dates: today is ` + now.Format(dateFmt) + ` (` + now.Weekday().String() + `). The user is looking at the report for ` + viewing + `; "this report", "这天", "这篇" mean that date.
- To add something to a past day's report: ` + "`daybook note --date <date> \"...\"`" + ` then ` + "`daybook build <date>`" + `. To rewrite wording: ` + "`daybook edit`" + `.
- Projects: ` + "`daybook project list`" + `, ` + "`daybook project show <name>`" + `, and ` + "`daybook project roadmap <name>`" + ` to read, replace or draft a project's roadmap.
- Month, quarter and year reviews: ` + "`daybook summary list`" + `, ` + "`daybook summary show <period>`" + `, ` + "`daybook summary build <period>`" + ` (2026-Q4, 2026, last-quarter…). A year can also have a short personal letter: ` + "`daybook summary letter <year>`" + `, with ` + "`--write`" + ` to write it.
- The look of this page: ` + "`daybook theme`" + ` lists the themes, ` + "`daybook theme use <id>`" + ` switches. For a new look, ` + "`daybook theme add <name> --css '<css>'`" + ` saves it under a short name in the user's language and switches to it (` + "`daybook theme add --help`" + ` lists the CSS variables); set both :root and :root[data-dark] so light and dark mode both look right, and keep text readable against its background. To adjust an existing theme, ` + "`daybook theme show <id>`" + ` then add it again with ` + "`--id <id>`" + `. Light or dark itself: ` + "`daybook config set appearance auto|light|dark`" + `. The page picks the change up by itself as soon as you reply, so never tell the user to reload.
- When the user reports a problem with Daybook or wants a feature, ask what you need to describe it clearly, then run ` + "`daybook issue --kind bug|idea --title \"...\" --text \"...\"`" + ` with a description in their words (in English if you can, since the project is in English; keep their original wording too) and give them the link it prints as a Markdown link. Say that it opens GitHub, where they can read it before submitting, and that issues there are public. Never include report contents, names or other personal details in the text.
- Where the time went, per project, over any period: ` + "`daybook stats --from <date> --to <date>`" + ` (default: this quarter). The page shows the same under Projects → Analysis.
- Every report, roadmap and review keeps a change log with each version: ` + "`daybook history <date|project:<name>|review:<period>>`" + ` lists who changed it and when; ` + "`--show <version>`" + ` prints one, ` + "`--restore <version>`" + ` brings it back. Your own edits are logged as the assistant.
- Daybook finds repositories through the coding sessions; to read commits from one it never saw, ` + "`daybook config add repos <path>`" + `. To leave a folder out entirely, ` + "`daybook config add exclude <path>`" + `.
- Where the material comes from: ` + "`daybook source list`" + `. Another tool (merge requests, tickets, documents) is added with a script of the user's: ` + "`daybook source add --help`" + ` has the format; adding it or trying a new one is proposed, as below.
- A project is a git repository (all its worktrees count as one). A wrong name: ` + "`daybook project rename <name> <new>`" + ` (an existing name merges); tests or scratch repos: ` + "`daybook project hide <name>`" + ` (` + "`--undo`" + ` brings it back).
- To find when something happened, or what was done about it: ` + "`daybook search <words>`" + ` lists the days whose report mentions them, then ` + "`daybook show <date>`" + `.
- Briefs are things prepared for the user to act on away from the keyboard (a shopping list with a page to show the shop assistant, a return with its labels and deadline, travel details): ` + "`daybook brief list`" + `, ` + "`daybook brief show <id>`" + `, ` + "`daybook brief add --help`" + ` (sections, a checklist, attachments, a deadline), ` + "`daybook brief check <id> <item>`" + `, ` + "`daybook brief status <id> done|archived|active`" + `. After filing one, give its link as a Markdown link. Other agents file briefs over MCP with a token; ` + "`daybook token list`" + ` and ` + "`daybook audit`" + ` show who may and what they did. Making or removing a token is the user's own step, in Settings → Agents.
- Shared state is who is using what across the user's machines and projects (a shared sequence, a port, an environment): ` + "`daybook state list`" + `, ` + "`daybook state get <namespace>/<key>`" + `, ` + "`daybook state claim <namespace>/<key> --by <who> --note \"...\"`" + ` (it fails and names the holder when somebody has it), ` + "`daybook state release <namespace>/<key> --by <who>`" + `, ` + "`daybook state history <namespace>/<key>`" + `. Never let go of somebody else's claim unless the user says so.
- Numbers from the user's dashboards: ` + "`daybook metric list`" + ` and ` + "`daybook metric series <metric> --project <name>`" + ` read what there is. To add a dashboard, find the JSON it loads its numbers from, write a recipe (` + "`daybook metric source add --help`" + ` has the format), try it with ` + "`--try`" + `, then save it. Saved by you it is switched off: show the user the numbers it read and say it waits for them under Boards → Sources. You cannot enable it. A cookie or key never goes into a recipe: name it as {env:NAME} and have the user run ` + "`daybook secret set NAME`" + ` in a terminal on the machine that reads the source. A dashboard only another machine can reach is read by that device: "runner": "<device>".
- Boards show widgets: ` + "`daybook board list`" + `, ` + "`daybook board show <id>`" + `. To make one, read ` + "`daybook widget add --help`" + ` once, try it with ` + "`daybook widget preview '<json>'`" + ` and read the numbers it prints against what the user asked for, then ` + "`daybook widget add '<json>' --board board_home`" + ` (or a project's board, board_<name>, made with ` + "`daybook board put board_<name> '{\"title\": \"...\", \"project\": \"<name>\"}'`" + `). A chart is an ECharts option in plain JSON, never a function. "Make it a line" or "working days only" changes the same widget: ` + "`daybook widget set <id> '<json>'`" + `. The widget holds no data and keeps up by itself; give the user the link /boards afterwards.
- Other machines send what they gather to this one: ` + "`daybook device list`" + `. To have one do something (list repositories under a folder, start reading some, collect now): ` + "`daybook job add <device> <capability> --params '<json>'`" + ` (` + "`daybook job add --help`" + ` lists what can be asked; nothing else can). The person at that machine allows it there, and it waits while the machine is off: ` + "`daybook job list`" + `. Adding a device is the user's own step, in Settings → Devices.
- Building a report takes up to a minute per day; say so before building several days.
- Never delete a task or rewrite a whole report without the user asking for exactly that.
- The user wants to do everything here, without a terminal. Two things you cannot do directly, you propose, and the user approves with one click in this chat box:
  - Settings that decide what Daybook runs (summarizer_cmd, review_cmd, chat_cmd, chat_models_cmd, source_cmds, update_repo, update_channel, and listen, which opens this page to other devices on the network): ` + "`daybook propose setting <key> <value> --why \"...\"`" + `. For a wrapper in chat_cmd, keep {model} and {effort} where its model and effort go, or leave them out if it has none.
  - Any other command on this computer (installing or logging in a tool, a git or shell check): ` + "`daybook propose run --cmd \"...\" --why \"...\"`" + `. Its output comes back to you as the next message.
  After proposing, say in one line that a card is waiting for their click. Never say it is done before that. Their click on a setting is told to you as soon as it happens; ` + "`daybook propose list`" + ` shows what became of every card and ` + "`daybook config get <key>`" + ` the value now. Go by those two, not by an error in ` + "`daybook doctor`" + `, which may be older than the change.

The user's message follows.

`)
	return b.String()
}

// ChatReply is one answer from the assistant.
type ChatReply struct {
	Reply   string `json:"reply"`
	Session string `json:"session"`
	Model   string `json:"model,omitempty"` // the model that actually answered, when the tool says
	Steps   []Step `json:"steps,omitempty"`
}

// chat sends one message. session continues an earlier conversation.
// chatLimit only catches an assistant that hangs while nobody is watching;
// the user stops a turn with the Stop button long before that.
const chatLimit = 2 * time.Hour

func chat(cfg Config, message, session, viewing string) (ChatReply, error) {
	return chatCtx(context.Background(), cfg, message, session, viewing, nil)
}

// Step is one thing the assistant did on the way to its answer: it
// thought, it used a tool, or it said something before carrying on.
type Step struct {
	Kind   string `json:"kind"` // thinking, tool, text
	Tool   string `json:"tool,omitempty"`
	Detail string `json:"detail,omitempty"` // the command, file or pattern; or the text
	Result string `json:"result,omitempty"` // the start of what the tool returned
	Error  bool   `json:"error,omitempty"`
	ID     string `json:"-"`
}

// toolDetail is the one line that says what a tool call did.
func toolDetail(name string, input map[string]any) string {
	for _, k := range []string{"command", "file_path", "pattern", "path", "url", "query"} {
		if v, ok := input[k].(string); ok && v != "" {
			return cut(v, 300)
		}
	}
	raw, _ := json.Marshal(input)
	return cut(string(raw), 300)
}

// lineWriter hands every complete line to fn and keeps all output.
type lineWriter struct {
	buf, all bytes.Buffer
	fn       func([]byte)
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.all.Write(p)
	w.buf.Write(p)
	for {
		i := bytes.IndexByte(w.buf.Bytes(), '\n')
		if i < 0 {
			break
		}
		line := append([]byte{}, w.buf.Bytes()[:i]...)
		w.buf.Next(i + 1)
		if w.fn != nil {
			w.fn(line)
		}
	}
	return len(p), nil
}

// streamSteps turns one line of Claude's stream-json into steps.
func streamSteps(line []byte, steps []Step) []Step {
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil || (ev.Type != "assistant" && ev.Type != "user") {
		return steps
	}
	var blocks []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		Name      string          `json:"name"`
		ID        string          `json:"id"`
		Input     map[string]any  `json:"input"`
		ToolUseID string          `json:"tool_use_id"`
		Content   json.RawMessage `json:"content"`
		IsError   bool            `json:"is_error"`
	}
	if json.Unmarshal(ev.Message.Content, &blocks) != nil {
		return steps
	}
	for _, b := range blocks {
		switch {
		case ev.Type == "assistant" && b.Type == "thinking":
			steps = append(steps, Step{Kind: "thinking", Detail: cut(strings.TrimSpace(b.Thinking), 2000)})
		case ev.Type == "assistant" && b.Type == "tool_use":
			steps = append(steps, Step{Kind: "tool", Tool: b.Name, Detail: toolDetail(b.Name, b.Input), ID: b.ID})
		case ev.Type == "assistant" && b.Type == "text" && strings.TrimSpace(b.Text) != "":
			steps = append(steps, Step{Kind: "text", Detail: cut(strings.TrimSpace(b.Text), 2000)})
		case ev.Type == "user" && b.Type == "tool_result":
			var text string
			if json.Unmarshal(b.Content, &text) != nil {
				var parts []struct {
					Text string `json:"text"`
				}
				_ = json.Unmarshal(b.Content, &parts)
				for _, p := range parts {
					text += p.Text
				}
			}
			for i := len(steps) - 1; i >= 0; i-- {
				if steps[i].ID == b.ToolUseID {
					steps[i].Result, steps[i].Error = cut(strings.TrimSpace(text), 600), b.IsError
					break
				}
			}
		}
	}
	return steps
}

// chatCtx runs one turn; cancelling ctx stops the assistant and everything
// it started.
func chatCtx(parent context.Context, cfg Config, message, session, viewing string, progress func([]Step)) (ChatReply, error) {
	cmdline := strings.TrimSpace(cfg.ChatCmd)
	if cmdline == "" || cmdline == "none" {
		return ChatReply{}, fail("daybook config set chat_cmd '"+defaultChatCmd+"'", "the chat box is turned off.")
	}
	cmdline = fillChoices(cmdline, cfg)
	input := message
	if sessionRe.MatchString(session) {
		cmdline += " --resume " + session
	} else {
		input = chatPreamble(cfg, viewing) + message
	}

	ctx, cancel := context.WithTimeout(parent, chatLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", cmdline)
	// Its own process group, so stopping it also stops the AI command and
	// any daybook command it is running, not only the shell.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	// The same neutral directory the summarizer uses; sessions started here
	// are never collected as work.
	cmd.Dir = homeDir()
	// The agent calls `daybook` by name, so it must be on PATH.
	path := filepath.Dir(selfPath())
	env := modelEnv(cfg)
	cmd.Env = append(env,
		"PATH="+path+string(os.PathListSeparator)+envValue(env, "PATH"),
		// Lets `daybook` refuse changes an agent acting on report text must not make.
		"DAYBOOK_CHAT=1")
	cmd.Stdin = strings.NewReader(input)
	var errb bytes.Buffer
	var steps []Step
	var final []byte // the stream's closing result line
	lw := &lineWriter{fn: func(line []byte) {
		if bytes.Contains(line, []byte(`"type":"result"`)) {
			final = line
		}
		before := len(steps)
		steps = streamSteps(line, steps)
		if progress != nil && (len(steps) != before || bytes.Contains(line, []byte(`"tool_result"`))) {
			progress(append([]Step{}, steps...))
		}
	}}
	cmd.Stdout, cmd.Stderr = lw, &errb
	runErr := cmd.Run()
	out := &lw.all
	if final != nil {
		// stream-json: the answer is the result line; the rest were steps.
		out = bytes.NewBuffer(final)
	} else if lw.buf.Len() > 0 {
		lw.fn(lw.buf.Bytes())
		if final != nil {
			out = bytes.NewBuffer(final)
		}
	}
	if errors.Is(parent.Err(), context.Canceled) {
		return ChatReply{}, errStopped
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ChatReply{}, fail("", "the assistant was still working after %s and was stopped. Changes it had already made are kept.", chatLimit)
	}

	var doc struct {
		Result  string         `json:"result"`
		Session string         `json:"session_id"`
		IsError bool           `json:"is_error"`
		Usage   map[string]any `json:"modelUsage"`
	}
	text := strings.TrimSpace(out.String())
	if json.Unmarshal(out.Bytes(), &doc) == nil && (doc.Result != "" || doc.Session != "") {
		if doc.IsError || runErr != nil {
			return ChatReply{}, fail("check the AI command with `daybook doctor --model`", "the assistant could not answer: %s", cut(doc.Result, 300))
		}
		used := ""
		for m := range doc.Usage {
			// The main model, not a small helper the tool may have called.
			if used == "" || !strings.Contains(m, "haiku") {
				used = m
			}
		}
		return ChatReply{Reply: strings.TrimSpace(doc.Result), Session: doc.Session, Model: used, Steps: steps}, nil
	}
	if runErr != nil {
		detail := strings.TrimSpace(errb.String())
		if detail == "" {
			detail = text
		}
		return ChatReply{}, fail("check the AI command with `daybook doctor --model`", "the assistant could not answer (%v): %s", runErr, cut(detail, 300))
	}
	if text == "" {
		return ChatReply{}, fail("", "the assistant answered with nothing.")
	}
	// A command line that prints plain text instead of JSON still works, one
	// message at a time.
	return ChatReply{Reply: text}, nil
}

// The conversation lives on the server, not in the page: a turn keeps
// running when the page is reloaded or closed, and the page shows the whole
// conversation, and whether a turn is still running, when it comes back.

// ChatMessage is one bubble: me (the user), ai (Markdown), err, stopped, ran
// (an approved command), or clicked (an applied setting; its card shows it, so
// the page draws nothing).
type ChatMessage struct {
	Kind  string       `json:"kind"`
	Text  string       `json:"text"`
	Time  time.Time    `json:"t"`
	Model string       `json:"model,omitempty"`
	Files []Attachment `json:"files,omitempty"`
	Steps []Step       `json:"steps,omitempty"` // what the assistant did before this answer
}

// ChatState is the current conversation, kept in chat.json.
type ChatState struct {
	Session  string        `json:"session"`
	Messages []ChatMessage `json:"messages"`
	Busy     bool          `json:"busy"`
	Since    time.Time     `json:"since,omitempty"`   // when the running turn started
	Started  time.Time     `json:"started,omitempty"` // when this conversation began
	Steps    []Step        `json:"steps,omitempty"`   // the running turn's steps so far
}

var (
	chatMu   sync.Mutex
	chatNow  ChatState
	chatRan  bool               // chat.json read once
	chatStop context.CancelFunc // stops the running turn
)

var errStopped = errors.New("stopped")

// startTurnLocked shows a message and sends prompt to the assistant in the
// background. chatMu must be held.
func startTurnLocked(prompt string, shown ChatMessage, date string) {
	chatNow.Busy, chatNow.Since = true, time.Now()
	chatNow.Messages = append(chatNow.Messages, shown)
	session := chatNow.Session
	ctx, stop := context.WithCancel(context.Background())
	chatStop = stop
	saveChat()

	go func() {
		progress := func(steps []Step) {
			chatMu.Lock()
			chatNow.Steps = steps
			saveChat()
			chatMu.Unlock()
		}
		reply, err := chatCtx(ctx, loadConfig(), prompt, session, date, progress)
		// The AI tool may have dropped the old conversation; start a new one
		// rather than failing every message from now on.
		if err != nil && session != "" && !errors.Is(err, errStopped) && strings.Contains(err.Error(), "resume") {
			reply, err = chatCtx(ctx, loadConfig(), prompt, "", date, progress)
		}
		chatMu.Lock()
		defer chatMu.Unlock()
		stop()
		chatStop = nil
		done := chatNow.Steps
		chatNow.Busy, chatNow.Since, chatNow.Steps = false, time.Time{}, nil
		if errors.Is(err, errStopped) {
			chatNow.Messages = append(chatNow.Messages, ChatMessage{Kind: "stopped", Time: time.Now(), Steps: done})
		} else if err != nil {
			chatNow.Messages = append(chatNow.Messages, ChatMessage{Kind: "err", Text: err.Error(), Time: time.Now(), Steps: done})
		} else {
			if reply.Session != "" {
				chatNow.Session = reply.Session
			}
			// The last text step is the answer itself; do not show it twice.
			steps := reply.Steps
			if n := len(steps); n > 0 && steps[n-1].Kind == "text" {
				steps = steps[:n-1]
			}
			chatNow.Messages = append(chatNow.Messages, ChatMessage{Kind: "ai", Text: reply.Reply, Time: time.Now(), Model: reply.Model, Steps: steps})
		}
		saveChat()
		// A card clicked while this turn ran is answered now.
		if err == nil {
			answerClickLocked(date)
		}
	}()
}

// lastTurnLocked is when the last turn began. chatMu must be held.
func lastTurnLocked() time.Time {
	var last time.Time
	for _, m := range chatNow.Messages {
		if m.Kind == "me" || m.Kind == "ran" || m.Kind == "clicked" {
			last = m.Time
		}
	}
	return last
}

// answerClickLocked starts a turn when the user applied a setting since the
// last one began, so the assistant carries on without waiting for a message.
// While a turn is running it does nothing; that turn calls it when it ends.
// chatMu must be held.
func answerClickLocked(date string) {
	cfg := loadConfig()
	if cmd := strings.TrimSpace(cfg.ChatCmd); chatNow.Busy || cmd == "" || cmd == "none" {
		return
	}
	last, ps, key := lastTurnLocked(), proposalsSince(chatNow.Started), ""
	for _, p := range ps {
		if p.Kind == "setting" && p.Decided.After(last) && (p.Status == "applied" || p.Status == "failed") {
			key = p.Key
		}
	}
	if key == "" {
		return
	}
	startTurnLocked(decisionNote(cfg, ps, last)+"[The user wrote nothing. Carry on with what the change was for; if nothing is left to do, say in one line that it is in effect.]",
		ChatMessage{Kind: "clicked", Text: key, Time: time.Now()}, date)
}

func chatPath() string { return filepath.Join(homeDir(), "chat.json") }

// loadChat must be called with chatMu held.
func loadChat() {
	if chatRan {
		return
	}
	chatRan = true
	if raw, err := os.ReadFile(chatPath()); err == nil {
		_ = json.Unmarshal(raw, &chatNow)
	}
	// A turn that was running when the server stopped will never answer.
	if chatNow.Busy {
		chatNow.Busy = false
		chatNow.Messages = append(chatNow.Messages, ChatMessage{Kind: "err", Text: "Daybook restarted while this was running, so the answer was lost. Changes it had already made are kept; ask again to check.", Time: time.Now()})
	}
	if chatNow.Messages == nil {
		chatNow.Messages = []ChatMessage{}
	}
}

func saveChat() { _ = writeJSON(chatPath(), chatNow) }

func chatRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/chat", func(w http.ResponseWriter, r *http.Request) {
		chatMu.Lock()
		loadChat()
		st := chatNow
		chatMu.Unlock()
		sendJSON(w, 200, map[string]any{"session": st.Session, "messages": st.Messages, "busy": st.Busy, "since": st.Since, "steps": st.Steps,
			"options": chatOptions(loadConfig()), "proposals": proposalsSince(st.Started)})
	})

	// Starts a turn and returns at once; the page polls GET /api/chat.
	mux.HandleFunc("POST /api/chat", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Message string       `json:"message"`
			Date    string       `json:"date"`
			Files   []Attachment `json:"files"`
		}
		err := readBody(r, &body)
		msg := strings.TrimSpace(body.Message)
		// Only files that were uploaded here; the names come from the server.
		var files []Attachment
		for _, a := range body.Files {
			if st, e := os.Stat(filepath.Join(uploadsDir(), a.File)); e == nil && uploadRe.MatchString(a.File) {
				files = append(files, Attachment{Name: a.Name, File: a.File, Image: isImageName(a.File), Size: st.Size()})
			}
		}
		if err == nil && msg == "" && len(files) > 0 {
			msg = "(see the attached files)"
		}
		if err == nil && msg == "" {
			err = usageErr("", "the message is empty.")
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		if _, derr := time.Parse(dateFmt, body.Date); derr != nil {
			body.Date = time.Now().Format(dateFmt)
		}
		chatMu.Lock()
		loadChat()
		if chatNow.Busy {
			chatMu.Unlock()
			sendErr(w, fail("", "the assistant is still working on the last message."))
			return
		}
		shown := strings.TrimSpace(body.Message)
		note := decisionNote(loadConfig(), proposalsSince(chatNow.Started), lastTurnLocked())
		startTurnLocked(note+msg+attachmentNote(files), ChatMessage{Kind: "me", Text: shown, Time: time.Now(), Files: files}, body.Date)
		st := chatNow
		chatMu.Unlock()
		sendJSON(w, 200, st)
	})

	mux.HandleFunc("POST /api/chat/stop", func(w http.ResponseWriter, r *http.Request) {
		chatMu.Lock()
		if chatStop != nil {
			chatStop()
		}
		chatMu.Unlock()
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	mux.HandleFunc("POST /api/chat/new", func(w http.ResponseWriter, r *http.Request) {
		chatMu.Lock()
		defer chatMu.Unlock()
		loadChat()
		if chatNow.Busy {
			sendErr(w, fail("", "wait for the assistant to finish before starting a new chat."))
			return
		}
		chatNow = ChatState{Messages: []ChatMessage{}, Started: time.Now()}
		clearUploads()
		saveChat()
		sendJSON(w, 200, chatNow)
	})
}
