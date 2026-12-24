package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// The chat assistant cannot change what Daybook runs (the AI command lines,
// the update source) and cannot run arbitrary commands: its input includes
// report text and files, which may carry someone else's words. Instead it
// proposes. A proposal shows up in the chat box as a card with the exact
// change or command; it takes effect only when the user clicks Apply or
// Run there. The click comes from the page, never from the assistant.

// Proposal is one change or command waiting for the user.
type Proposal struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"` // setting or command
	Key     string    `json:"key,omitempty"`
	Value   string    `json:"value,omitempty"`
	Op      string    `json:"op,omitempty"` // set, add, rm
	Command string    `json:"command,omitempty"`
	Why     string    `json:"why"`
	Time    time.Time `json:"t"`
	Status  string    `json:"status"` // pending, running, applied, failed, declined
	Output  string    `json:"output,omitempty"`
	Current string    `json:"current,omitempty"` // the setting's value when proposed
	Decided time.Time `json:"decided,omitzero"`  // when the user clicked
}

func proposalsPath() string { return filepath.Join(homeDir(), "proposals.jsonl") }

func readProposals() []Proposal {
	f, err := os.Open(proposalsPath())
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Proposal
	byID := map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<22)
	for sc.Scan() {
		var p Proposal
		if json.Unmarshal(sc.Bytes(), &p) != nil {
			continue
		}
		// A later line for the same id is an update.
		if i, ok := byID[p.ID]; ok {
			out[i] = p
			continue
		}
		byID[p.ID] = len(out)
		out = append(out, p)
	}
	return out
}

// appendProposal records a new proposal or an update to one. Appending
// keeps the assistant's process and the server from overwriting each other.
func appendProposal(p Proposal) error {
	f, err := os.OpenFile(proposalsPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	line, _ := json.Marshal(p)
	_, err = f.Write(append(line, '\n'))
	return err
}

func proposeCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"propose", "list"},
			Summary: "List the proposals of this conversation and what became of them.",
			Discussion: "pending: the card still waits for a click. applied: the user clicked and the change was saved, or the command ran. " +
				"failed: it was clicked and went wrong; output says how. declined: the user does not want it. `config get <key>` prints a setting's value now.",
			Run: func(c *Ctx) (any, string, error) {
				var st ChatState
				if raw, err := os.ReadFile(chatPath()); err == nil {
					_ = json.Unmarshal(raw, &st)
				}
				ps := proposalsSince(st.Started)
				var b strings.Builder
				for _, p := range ps {
					what := p.Command
					if p.Kind == "setting" {
						what = p.Op + " " + p.Key + " " + p.Value
					}
					fmt.Fprintf(&b, "%-9s %s  %s\n", p.Status, p.Time.Format("2006-01-02 15:04"), what)
					if p.Status == "failed" && p.Output != "" {
						fmt.Fprintf(&b, "          %s\n", cut(p.Output, 300))
					}
				}
				if len(ps) == 0 {
					b.WriteString("No proposals in this conversation.\n")
				}
				return map[string]any{"proposals": ps}, b.String(), nil
			},
		},
		{
			Path:    []string{"propose", "setting"},
			Summary: "Ask the user to approve a change to a setting the chat box may not change itself.",
			Discussion: "For summarizer_cmd, review_cmd, chat_cmd, chat_models_cmd, source_cmds, update_repo and update_channel. The change shows up in the chat box as a card " +
				"with the old and new value; it takes effect only when the user clicks Apply. Say in your reply that it is waiting for them.",
			Args: []Arg{{Name: "key", Summary: "Setting name."}, {Name: "value", Summary: "New value."}},
			Opts: []Opt{
				{Name: "why", Value: "text", Summary: "One sentence, in the user's language, on what this changes."},
				{Name: "op", Value: "set|add|rm", Summary: "For list settings. Default set."},
			},
			Examples: []string{`daybook propose setting chat_cmd "my-ai -p --model {model} --json" --why "用你的 wrapper 回答对话"`},
			Run: func(c *Ctx) (any, string, error) {
				key, value, op := c.Arg(0), c.Arg(1), c.Str("op")
				if op == "" {
					op = "set"
				}
				cfg := loadConfig()
				f, err := configField(&cfg, key)
				if err != nil {
					return nil, "", err
				}
				current := fmt.Sprint(f.Interface())
				// Check the value now, so the user is never offered a change that cannot apply.
				trial := cfg
				if err := setConfigValue(&trial, key, value, op); err != nil {
					return nil, "", err
				}
				p := Proposal{ID: newID(), Kind: "setting", Key: key, Value: value, Op: op, Why: c.Str("why"),
					Time: time.Now(), Status: "pending", Current: current}
				if err := appendProposal(p); err != nil {
					return nil, "", err
				}
				return p, "Proposed. The user sees a card in the chat box and applies it with one click; it has not changed yet.", nil
			},
		},
		{
			Path:    []string{"propose", "run"},
			Summary: "Ask the user to approve running a command on this computer.",
			Discussion: "For what daybook and cadence cannot do: installing a tool (brew install ...), logging a tool in, checking something with git or the shell. " +
				"The command shows up in the chat box as a card; it runs only when the user clicks Run, in their login shell from the home folder, for up to 10 minutes. " +
				"Its output comes back to you as the next message, so you can carry on. Propose one command at a time, as short and plain as possible, and never " +
				"anything that deletes, uploads or sends data unless the user asked for exactly that.",
			Opts: []Opt{
				{Name: "cmd", Value: "command", Summary: "The shell command."},
				{Name: "why", Value: "text", Summary: "One sentence, in the user's language, on what it does."},
			},
			Examples: []string{`daybook propose run --cmd "brew install lark-cli" --why "安装飞书命令行，用来读取日历"`},
			Run: func(c *Ctx) (any, string, error) {
				command := strings.TrimSpace(c.Str("cmd"))
				if command == "" {
					return nil, "", usageErr("", "--cmd is empty.")
				}
				p := Proposal{ID: newID(), Kind: "command", Command: command, Why: c.Str("why"), Time: time.Now(), Status: "pending"}
				if err := appendProposal(p); err != nil {
					return nil, "", err
				}
				return p, "Proposed. It runs when the user clicks Run in the chat box; its output will come back to you as the next message.", nil
			},
		},
	}
}

// decisionNote tells the assistant what the user clicked since the last turn
// began. The click goes to the server, so without this the assistant only
// knows that it proposed something, and guesses. An approved command is left
// out: its output is a message of its own.
func decisionNote(cfg Config, ps []Proposal, since time.Time) string {
	var b strings.Builder
	for _, p := range ps {
		if !p.Decided.After(since) {
			continue
		}
		switch {
		case p.Kind == "command" && p.Status == "declined":
			fmt.Fprintf(&b, "- The user declined to run: %s\n", p.Command)
		case p.Kind != "setting":
		case p.Status == "declined":
			fmt.Fprintf(&b, "- The user declined the change to %s.\n", p.Key)
		case p.Status == "failed":
			fmt.Fprintf(&b, "- The user clicked Apply for %s, and it failed: %s\n", p.Key, p.Output)
		case p.Status == "applied":
			now := ""
			if f, err := configField(&cfg, p.Key); err == nil {
				now = fmt.Sprint(f.Interface())
			}
			fmt.Fprintf(&b, "- The user clicked Apply for %s and it was saved. Its value now: %s\n", p.Key, now)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "[From Daybook, since the last message:\n" + b.String() + "]\n\n"
}

// proposalsSince lists the proposals made in the current conversation.
func proposalsSince(t time.Time) []Proposal {
	out := []Proposal{}
	for _, p := range readProposals() {
		if !p.Time.Before(t) {
			out = append(out, p)
		}
	}
	return out
}

func findProposal(id string) (Proposal, bool) {
	for _, p := range readProposals() {
		if p.ID == id {
			return p, true
		}
	}
	return Proposal{}, false
}

// runProposed runs an approved command the way a terminal would.
func runProposed(cfg Config, command string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	cmd := exec.CommandContext(ctx, sh, "-l", "-c", command)
	cmd.Dir = homeDirOS()
	cmd.Env = modelEnv(cfg)
	out, err := cmd.CombinedOutput()
	text := string(out)
	if len(text) > 20000 {
		text = text[:8000] + "\n…\n" + text[len(text)-8000:]
	}
	if ctx.Err() != nil {
		return text, fmt.Errorf("still running after 10 minutes, so it was stopped")
	}
	return text, err
}

func proposalRoutes(mux *http.ServeMux) {
	// Apply or Run: only the page calls this, on the user's click.
	mux.HandleFunc("POST /api/proposals/{id}/apply", func(w http.ResponseWriter, r *http.Request) {
		chatMu.Lock()
		loadChat()
		p, ok := findProposal(r.PathValue("id"))
		if !ok || p.Status != "pending" {
			chatMu.Unlock()
			sendErr(w, fail("", "that proposal is no longer waiting."))
			return
		}
		if p.Kind == "setting" {
			defer chatMu.Unlock()
			cfg := loadConfig()
			err := setConfigValue(&cfg, p.Key, p.Value, p.Op)
			if err == nil {
				err = saveConfig(cfg)
			}
			if err == nil {
				_, err = refreshSchedule(cfg, p.Key)
			}
			p.Status, p.Decided = "applied", time.Now()
			if err != nil {
				p.Status, p.Output = "failed", err.Error()
			}
			_ = appendProposal(p)
			answerClickLocked(time.Now().Format(dateFmt))
			sendJSON(w, 200, p)
			return
		}
		if chatNow.Busy {
			chatMu.Unlock()
			sendErr(w, fail("", "wait for the assistant to finish first."))
			return
		}
		p.Status, p.Decided = "running", time.Now()
		_ = appendProposal(p)
		chatNow.Busy, chatNow.Since = true, time.Now()
		saveChat()
		date := time.Now().Format(dateFmt)
		chatMu.Unlock()

		go func() {
			out, err := runProposed(loadConfig(), p.Command)
			p.Output, p.Status = out, "applied"
			result := "exit 0"
			if err != nil {
				p.Status, result = "failed", err.Error()
			}
			_ = appendProposal(p)
			chatMu.Lock()
			chatNow.Busy = false
			// Hand the result to the assistant so it can carry on.
			msg := fmt.Sprintf("[The user approved and ran: %s]\nResult: %s\nOutput:\n%s", p.Command, result, cut(out, 6000))
			startTurnLocked(msg, ChatMessage{Kind: "ran", Text: p.Command, Time: time.Now()}, date)
			chatMu.Unlock()
		}()
		sendJSON(w, 200, p)
	})

	mux.HandleFunc("POST /api/proposals/{id}/decline", func(w http.ResponseWriter, r *http.Request) {
		chatMu.Lock()
		defer chatMu.Unlock()
		p, ok := findProposal(r.PathValue("id"))
		if !ok || p.Status != "pending" {
			sendErr(w, fail("", "that proposal is no longer waiting."))
			return
		}
		p.Status, p.Decided = "declined", time.Now()
		_ = appendProposal(p)
		sendJSON(w, 200, p)
	})
}
