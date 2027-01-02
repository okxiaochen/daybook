package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

// A collector's command line is a client of its hub, exactly as an agent
// with a token is: what it may do there is what the device's token is scoped
// for, and what it does is logged under the device's name. Nothing new is
// opened on the hub for it. A command either asks one of the routes a token
// may use, or calls one of the hub's tools.
//
// That keeps the two ways in level with each other: whatever a tool can do,
// `daybook tool call` can do from any machine, and the commands people type
// (`daybook journal add`, `daybook board show`) end in the same place as the
// tool an agent would call.

// hubRPC sends one MCP request to the hub this collector joined.
func hubRPC(cfg Config, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	// A command names the tool it wants, so it asks for the whole list and
	// not the short one an AI is given (mcp_short.go).
	req, err := http.NewRequest("POST", strings.TrimRight(cfg.HubURL, "/")+"/mcp?tools="+toolsAll, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.HubToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	res, err := hubDo(req, timeout)
	if err != nil {
		return nil, fail("check the address with `daybook config get hub_url`, and that the hub is up", "the hub cannot be reached: %v", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if res.StatusCode == http.StatusUnauthorized {
		return nil, &CLIError{Msg: "the hub does not know this machine's token.", Code: exitFailure, HTTP: res.StatusCode,
			Hint: "it was taken back; add the device again on the hub and run `daybook join` with the new token"}
	}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fail("is the hub older than this machine? `daybook device list` on the hub shows the versions", "the hub answered %d, and not with what a tool call gets.", res.StatusCode)
	}
	if out.Error != nil {
		return nil, notAllowedHere(out.Error.Message)
	}
	return out.Result, nil
}

// notAllowedHere words a refusal for the person at a collector: the hub
// says a token lacks a scope, and here that token is this machine's.
func notAllowedHere(msg string) error {
	if strings.Contains(msg, "lacks the scope") || strings.Contains(msg, "may not") {
		hint := "what a machine's command line may do is set on the hub: `daybook device scope <name> all,journal`, or Settings → Devices"
		if strings.Contains(msg, "admin:") {
			// The hub's own settings are never a device's.
			hint = "this is done on the hub itself, or by an agent with a token of its own: `daybook token add <name> --scope admin:write`"
		}
		return &CLIError{Msg: "the hub does not let this machine do that. " + msg, Code: exitFailure, HTTP: http.StatusForbidden, Hint: hint}
	}
	return &CLIError{Msg: msg, Code: exitFailure}
}

// hubTool calls one of the hub's tools with this machine's token and gives
// back what the tool answered.
func hubTool(cfg Config, name string, args any) (json.RawMessage, error) {
	if args == nil {
		args = map[string]any{}
	}
	raw, err := hubRPC(cfg, "tools/call", map[string]any{"name": name, "arguments": args}, 20*time.Minute)
	if err != nil {
		return nil, err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Structured json.RawMessage `json:"structuredContent"`
		IsError    bool            `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	if res.IsError {
		text := "the tool failed."
		if len(res.Content) > 0 {
			text = res.Content[0].Text
		}
		msg, hint, _ := strings.Cut(text, "\n")
		return nil, &CLIError{Msg: msg, Hint: hint, Code: exitFailure}
	}
	if len(res.Structured) == 0 && len(res.Content) > 0 {
		return json.RawMessage(res.Content[0].Text), nil
	}
	return res.Structured, nil
}

// localToken stands for the command line of the hub itself in a tool call:
// the person at the hub's own keyboard, who may use every tool.
func localToken() Token {
	scopes := allScopes()
	for _, a := range specialAreas {
		if a[0] != "device" {
			scopes = append(scopes, a[0]+":write")
		}
	}
	return Token{Name: "cli", Scopes: scopes}
}

// callTool calls a tool where the data is: in this process on a hub, on the
// hub over the network from a collector. The answer is the tool's result.
func callTool(cfg Config, name string, args json.RawMessage) (json.RawMessage, error) {
	if cfg.joined() {
		var v any
		if err := json.Unmarshal(orObject(args), &v); err != nil {
			return nil, usageErr("", "the arguments are not JSON: %v", err)
		}
		return hubTool(cfg, name, v)
	}
	for _, t := range mcpTools() {
		if t.Name != name {
			continue
		}
		if err := t.unknownArgs(args); err != nil {
			return nil, err
		}
		res, err := t.Run(&mcpCall{args: orObject(args), by: cliAuthor(), base: baseURL(cfg), tok: localToken()})
		if err != nil {
			return nil, err
		}
		if wc, ok := res.(withContent); ok {
			res = wc.result
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(res); err != nil {
			return nil, err
		}
		return bytes.TrimSpace(buf.Bytes()), nil
	}
	return nil, fail("daybook tool list", "there is no tool %q.", name)
}

// toolInfo is a tool as `daybook tool list` shows it.
type toolInfo struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	Scopes      []string       `json:"scopes,omitempty"`
	Schema      map[string]any `json:"inputSchema,omitempty"`
}

// toolsHere lists the tools this machine's command line may call.
func toolsHere(cfg Config) ([]toolInfo, error) {
	out := []toolInfo{}
	if cfg.joined() {
		raw, err := hubRPC(cfg, "tools/list", map[string]any{}, time.Minute)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools []toolInfo `json:"tools"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		out = res.Tools
	} else {
		for _, t := range mcpTools() {
			out = append(out, toolInfo{Name: t.Name, Title: t.Title, Description: t.Description, Scopes: t.Scopes, Schema: t.Schema})
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Name < out[k].Name })
	return out, nil
}

func toolCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"tool", "list"},
			Summary: "List the tools an agent reaches this Daybook with, which the command line can call too.",
			Discussion: "These are the tools of the hub's MCP server. On a collector the list is what the hub lets this machine use. " +
				"`daybook tool show <name>` prints one with the arguments it takes.",
			Run: func(c *Ctx) (any, string, error) {
				tools, err := toolsHere(loadConfig())
				if err != nil {
					return nil, "", err
				}
				var b strings.Builder
				for _, t := range tools {
					what := t.Title
					if what == "" {
						what, _, _ = strings.Cut(t.Description, ". ")
					}
					fmt.Fprintf(&b, "%-26s %s\n", t.Name, cut(what, 90))
				}
				slim := make([]map[string]any, len(tools))
				for i, t := range tools {
					slim[i] = map[string]any{"name": t.Name, "title": t.Title, "description": t.Description}
				}
				return map[string]any{"tools": slim}, strings.TrimRight(b.String(), "\n"), nil
			},
		},
		{
			Path:    []string{"tool", "show"},
			Summary: "Print one tool: what it is for and the arguments it takes.",
			Args:    []Arg{{Name: "name", Summary: "The tool's name, e.g. create_brief."}},
			Run: func(c *Ctx) (any, string, error) {
				tools, err := toolsHere(loadConfig())
				if err != nil {
					return nil, "", err
				}
				for _, t := range tools {
					if t.Name != c.Arg(0) {
						continue
					}
					schema, _ := json.MarshalIndent(t.Schema, "", "  ")
					return t, t.Name + "\n\n" + t.Description + "\n\nArguments:\n" + string(schema), nil
				}
				return nil, "", fail("daybook tool list", "there is no tool %q, or this machine may not use it.", c.Arg(0))
			},
		},
		{
			Path:    []string{"tool", "call"},
			Summary: "Call a tool with its arguments as JSON, and print what it answers.",
			Discussion: "Everything an agent can do over MCP can be done this way from the command line, on the hub or on any machine that joined it. " +
				"The arguments are one JSON object: given on the line, read from --file, or from standard input with -.",
			Args: []Arg{
				{Name: "name", Summary: "The tool's name."},
				{Name: "arguments", Summary: "A JSON object, or - for standard input. Left out: no arguments.", Optional: true},
			},
			Opts: []Opt{{Name: "file", Value: "path", Summary: "Read the arguments from this file."}},
			Examples: []string{
				`daybook tool call list_briefs '{"status":"active"}'`,
				`daybook tool call claim_state '{"name":"shared-sequence/Q","by":"project-x"}'`,
				`daybook tool call create_brief --file brief.json`,
			},
			Run: func(c *Ctx) (any, string, error) {
				args := []byte(c.Arg(1))
				switch {
				case c.Str("file") != "":
					raw, err := os.ReadFile(expandPath(c.Str("file")))
					if err != nil {
						return nil, "", err
					}
					args = raw
				case c.Arg(1) == "-":
					raw, err := io.ReadAll(os.Stdin)
					if err != nil {
						return nil, "", err
					}
					args = raw
				}
				if len(bytes.TrimSpace(args)) > 0 && !json.Valid(args) {
					return nil, "", usageErr(`e.g. daybook tool call list_briefs '{"status":"active"}'`, "the arguments are not a JSON object.")
				}
				res, err := callTool(loadConfig(), c.Arg(0), args)
				if err != nil {
					return nil, "", err
				}
				var pretty bytes.Buffer
				if json.Indent(&pretty, res, "", "  ") != nil {
					pretty.Write(res)
				}
				return json.RawMessage(res), pretty.String(), nil
			},
		},
	}
}
