package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// State is what the user wants every machine and every agent to agree on:
// which project is using the shared sequence Q, which port is taken, what
// the staging environment is on. A value is any JSON; Daybook gives it no
// meaning. What it adds is one place, a history, and a claim that only one
// holder can have at a time, which a note in a file cannot give.

// StateEntry is one value under a namespace and a key.
type StateEntry struct {
	Namespace string          `json:"namespace"`
	Key       string          `json:"key"`
	Value     json.RawMessage `json:"value"`
	ClaimedBy string          `json:"claimed_by,omitempty"`
	ClaimedAt time.Time       `json:"claimed_at,omitzero"`
	Expires   time.Time       `json:"expires_at,omitzero"`
	Note      string          `json:"note,omitempty"`
	Project   string          `json:"project,omitempty"`
	Updated   time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by"`
	Device    string          `json:"updated_by_device,omitempty"`
	Version   int             `json:"version"`
}

// StateEvent is one line of an entry's history.
type StateEvent struct {
	Time    time.Time       `json:"t"`
	Action  string          `json:"action"` // set, claim, release, transfer, expire
	By      string          `json:"by"`
	Device  string          `json:"device,omitempty"`
	Holder  string          `json:"holder,omitempty"` // who holds it after this
	Value   json.RawMessage `json:"value,omitempty"`
	Note    string          `json:"note,omitempty"`
	Version int             `json:"version"`
}

var stateNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func statesDir() string { return filepath.Join(homeDir(), "states") }

func statePaths(ns, key string) (entry, log string, err error) {
	if !stateNameRe.MatchString(ns) || !stateNameRe.MatchString(key) {
		return "", "", usageErr("letters, digits, dots, dashes and underscores, e.g. shared-sequence/Q",
			"a state is named <namespace>/<key>, each a short plain name; %q/%q is not.", ns, key)
	}
	dir := filepath.Join(statesDir(), ns)
	return filepath.Join(dir, key+".json"), filepath.Join(dir, key+".log.jsonl"), nil
}

// splitState reads "namespace/key".
func splitState(s string) (string, string, error) {
	ns, key, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return "", "", usageErr("e.g. shared-sequence/Q", "a state is named <namespace>/<key>, not %q.", s)
	}
	_, _, err := statePaths(ns, key)
	return ns, key, err
}

func noState(ns, key string) error {
	return &CLIError{Msg: fmt.Sprintf("there is no state %s/%s.", ns, key), Hint: "daybook state list", Code: exitFailure, HTTP: http.StatusNotFound}
}

// held reports whether the entry is claimed now. A claim that ran out is not.
func (e StateEntry) held() bool {
	return e.ClaimedBy != "" && (e.Expires.IsZero() || time.Now().Before(e.Expires))
}

// current is the entry as it is to be shown: without a claim that ran out.
func (e StateEntry) current() StateEntry {
	if e.ClaimedBy != "" && !e.held() {
		e.ClaimedBy, e.ClaimedAt, e.Expires = "", time.Time{}, time.Time{}
	}
	if len(e.Value) == 0 {
		e.Value = json.RawMessage("null")
	}
	return e
}

func readState(ns, key string) (StateEntry, bool, error) {
	path, _, err := statePaths(ns, key)
	if err != nil {
		return StateEntry{}, false, err
	}
	var e StateEntry
	if !readJSONFile(path, &e) {
		return StateEntry{Namespace: ns, Key: key}, false, nil
	}
	return e, true, nil
}

func getState(ns, key string) (StateEntry, error) {
	e, ok, err := readState(ns, key)
	if err != nil {
		return e, err
	}
	if !ok {
		return e, noState(ns, key)
	}
	return e.current(), nil
}

// listStates returns every entry, or one namespace's, sorted by name.
func listStates(ns string) []StateEntry {
	out := []StateEntry{}
	dirs, _ := os.ReadDir(statesDir())
	for _, d := range dirs {
		if !d.IsDir() || (ns != "" && d.Name() != ns) {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(statesDir(), d.Name()))
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".json") {
				continue
			}
			var e StateEntry
			if readJSONFile(filepath.Join(statesDir(), d.Name(), f.Name()), &e) && e.Key != "" {
				out = append(out, e.current())
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Key < out[j].Key
	})
	return out
}

func stateHistory(ns, key string, limit int) ([]StateEvent, error) {
	_, log, err := statePaths(ns, key)
	if err != nil {
		return nil, err
	}
	all := readJSONL[StateEvent](log)
	out := []StateEvent{}
	for i := len(all) - 1; i >= 0 && (limit <= 0 || len(out) < limit); i-- {
		out = append(out, all[i])
	}
	return out, nil
}

// stateWho says who made a change and from which machine.
type stateWho struct{ by, device string }

func whoOf(r *http.Request) stateWho {
	w := stateWho{by: actorOf(r)}
	if d, ok := deviceOf(r); ok {
		w.by, w.device = "device:"+d.Name, d.Name
	}
	return w
}

// changeState reads an entry, changes it and writes it with its history
// line, all under the lock: this is what makes a claim atomic.
func changeState(ns, key string, w stateWho, change func(e *StateEntry, exists bool) (action string, err error)) (StateEntry, error) {
	path, log, err := statePaths(ns, key)
	if err != nil {
		return StateEntry{}, err
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return StateEntry{}, err
	}
	defer release()
	e, exists, _ := readState(ns, key)
	now := time.Now()
	// A claim that ran out is let go before anything else happens, so that
	// the history says so.
	if e.ClaimedBy != "" && !e.held() {
		_ = appendJSONL(log, StateEvent{Time: e.Expires, Action: "expire", By: byDaybook, Note: e.ClaimedBy + "'s claim ran out", Version: e.Version})
		e.ClaimedBy, e.ClaimedAt, e.Expires = "", time.Time{}, time.Time{}
	}
	action, err := change(&e, exists)
	if err != nil {
		return e.current(), err
	}
	if action == "" {
		return e.current(), nil
	}
	e.Namespace, e.Key = ns, key
	e.Version++
	e.Updated, e.UpdatedBy, e.Device = now, w.by, w.device
	if len(e.Value) == 0 {
		e.Value = json.RawMessage("null")
	}
	if err := writeJSON(path, e); err != nil {
		return e, err
	}
	_ = appendJSONL(log, StateEvent{Time: now, Action: action, By: w.by, Device: w.device, Holder: e.ClaimedBy, Value: e.Value, Note: e.Note, Version: e.Version})
	if strings.HasPrefix(w.by, agentPrefix) || strings.HasPrefix(w.by, "device:") {
		detail := e.ClaimedBy
		if v := string(e.Value); v != "" && v != "null" {
			detail = strings.TrimSpace(detail + " " + cut(v, 120))
		}
		audit(w.by, "state."+action, ns+"/"+key, detail)
	}
	return e, nil
}

func cleanValue(v json.RawMessage) (json.RawMessage, error) {
	if len(v) == 0 {
		return nil, nil
	}
	if !json.Valid(v) || len(v) > 64<<10 {
		return nil, usageErr("", "a state's value is JSON of at most 64 KB.")
	}
	return v, nil
}

// StateInput is what a write may carry.
type StateInput struct {
	Value     json.RawMessage `json:"value"`
	Note      *string         `json:"note"`
	Project   *string         `json:"project"`
	IfVersion int             `json:"if_version"`
	By        string          `json:"by"`          // the holder: who claims, or whose claim is released
	Minutes   int             `json:"ttl_minutes"` // how long a claim lasts; 0 is until released
	Force     bool            `json:"force"`
	To        string          `json:"to"`
}

func (in StateInput) meta(e *StateEntry) error {
	if in.Note != nil {
		if len([]rune(*in.Note)) > 500 {
			return usageErr("", "a note is at most 500 characters.")
		}
		e.Note = strings.TrimSpace(*in.Note)
	}
	if in.Project != nil {
		e.Project = strings.TrimSpace(*in.Project)
	}
	return nil
}

func staleVersion(e StateEntry, want int) error {
	return &CLIError{Msg: fmt.Sprintf("%s/%s changed since version %d was read; it is at version %d.", e.Namespace, e.Key, want, e.Version),
		Hint: "read it again", Code: exitFailure, HTTP: http.StatusConflict}
}

// setState writes a value. A claim on the entry stays as it is.
func setState(ns, key string, in StateInput, w stateWho) (StateEntry, error) {
	value, err := cleanValue(in.Value)
	if err != nil {
		return StateEntry{}, err
	}
	if value == nil {
		return StateEntry{}, usageErr("", "set needs a value.")
	}
	return changeState(ns, key, w, func(e *StateEntry, exists bool) (string, error) {
		if in.IfVersion != 0 && in.IfVersion != e.Version {
			return "", staleVersion(*e, in.IfVersion)
		}
		e.Value = value
		return "set", in.meta(e)
	})
}

// claimConflict is the answer to a claim on something already held.
func claimConflict(e StateEntry) error {
	since := e.ClaimedAt.Local().Format("2006-01-02 15:04")
	msg := fmt.Sprintf("%s/%s is held by %s since %s.", e.Namespace, e.Key, e.ClaimedBy, since)
	if e.Note != "" {
		msg += " Note: " + e.Note
	}
	return &CLIError{Msg: msg, Hint: "pick another, or have " + e.ClaimedBy + " release it", Code: exitFailure, HTTP: http.StatusConflict}
}

// claimState takes an entry for one holder. It fails, naming the holder,
// when somebody else has it. The same holder claiming again keeps it.
func claimState(ns, key string, in StateInput, w stateWho) (e StateEntry, already bool, err error) {
	holder := strings.TrimSpace(in.By)
	if holder == "" || len([]rune(holder)) > 80 {
		return e, false, usageErr("e.g. --by project-x", "a claim names who holds it, in at most 80 characters.")
	}
	value, err := cleanValue(in.Value)
	if err != nil {
		return e, false, err
	}
	e, err = changeState(ns, key, w, func(e *StateEntry, exists bool) (string, error) {
		if e.held() && e.ClaimedBy != holder {
			return "", claimConflict(*e)
		}
		already = e.held()
		if !already {
			e.ClaimedBy, e.ClaimedAt = holder, time.Now()
			// What the holder before wrote about its own use is not this one's.
			e.Note = ""
		}
		e.Expires = time.Time{}
		if in.Minutes > 0 {
			e.Expires = time.Now().Add(time.Duration(in.Minutes) * time.Minute)
		}
		if value != nil {
			e.Value = value
		}
		return "claim", in.meta(e)
	})
	return e, already, err
}

// releaseState lets a claim go. The holder has to be named, so that nobody
// lets go of a claim they took for another's; force is for the user.
func releaseState(ns, key string, in StateInput, w stateWho) (StateEntry, error) {
	return changeState(ns, key, w, func(e *StateEntry, exists bool) (string, error) {
		if !exists {
			return "", noState(ns, key)
		}
		if !e.held() {
			return "", nil
		}
		if holder := strings.TrimSpace(in.By); holder != e.ClaimedBy && !in.Force {
			if holder == "" {
				return "", &CLIError{Msg: fmt.Sprintf("%s/%s is held by %s; say whose claim you are releasing.", ns, key, e.ClaimedBy),
					Hint: "--by " + e.ClaimedBy, Code: exitUsage, HTTP: http.StatusBadRequest}
			}
			return "", &CLIError{Msg: fmt.Sprintf("%s/%s is held by %s, not by %s.", ns, key, e.ClaimedBy, holder),
				Hint: "only the holder's claim can be released; the user can force it", Code: exitFailure, HTTP: http.StatusConflict}
		}
		// The note said what the claim was for; it goes with the claim,
		// unless the one releasing leaves a line of their own.
		e.ClaimedBy, e.ClaimedAt, e.Expires, e.Note = "", time.Time{}, time.Time{}, ""
		return "release", in.meta(e)
	})
}

// transferState hands a claim to another holder.
func transferState(ns, key string, in StateInput, w stateWho) (StateEntry, error) {
	to := strings.TrimSpace(in.To)
	if to == "" || len([]rune(to)) > 80 {
		return StateEntry{}, usageErr("", "a transfer names who gets it.")
	}
	return changeState(ns, key, w, func(e *StateEntry, exists bool) (string, error) {
		if !e.held() {
			return "", fail("claim it instead", "%s/%s is not held by anyone.", ns, key)
		}
		if from := strings.TrimSpace(in.By); from != e.ClaimedBy && !in.Force {
			return "", &CLIError{Msg: fmt.Sprintf("%s/%s is held by %s; say whose claim you are handing over.", ns, key, e.ClaimedBy),
				Hint: "--by " + e.ClaimedBy, Code: exitFailure, HTTP: http.StatusConflict}
		}
		e.ClaimedBy, e.ClaimedAt = to, time.Now()
		return "transfer", in.meta(e)
	})
}

// removeState takes an entry away. Its history file stays.
func removeState(ns, key string) error {
	path, log, err := statePaths(ns, key)
	if err != nil {
		return err
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	if !fileExists(path) {
		return noState(ns, key)
	}
	_ = appendJSONL(log, StateEvent{Time: time.Now(), Action: "remove", By: byYou})
	return os.Remove(path)
}

// ---- routes ----

func stateRoutes(mux *hubMux) {
	mux.scoped("GET /api/state", "state:read", func(w http.ResponseWriter, r *http.Request) {
		all := listStates(r.URL.Query().Get("namespace"))
		names := []string{}
		for _, e := range all {
			if !contains(names, e.Namespace) {
				names = append(names, e.Namespace)
			}
		}
		sendJSON(w, 200, map[string]any{"states": all, "namespaces": names})
	})
	mux.scoped("GET /api/state/{ns}/{key}", "state:read", func(w http.ResponseWriter, r *http.Request) {
		e, err := getState(r.PathValue("ns"), r.PathValue("key"))
		if err != nil {
			sendErr(w, err)
			return
		}
		hist, _ := stateHistory(e.Namespace, e.Key, 50)
		sendJSON(w, 200, map[string]any{"state": e, "history": hist})
	})
	write := func(pattern string, do func(ns, key string, in StateInput, w stateWho) (map[string]any, error)) {
		mux.scoped(pattern, "state:write", func(w http.ResponseWriter, r *http.Request) {
			var in StateInput
			if err := readBody(r, &in); err != nil {
				sendErr(w, err)
				return
			}
			// Letting go of somebody else's claim is the user's to decide.
			if _, isToken := tokenOf(r); isToken {
				in.Force = false
			}
			res, err := do(r.PathValue("ns"), r.PathValue("key"), in, whoOf(r))
			if err != nil {
				// A refused claim says who holds it, as data too.
				if ce, ok := err.(*CLIError); ok && ce.HTTP == http.StatusConflict {
					if e, gerr := getState(r.PathValue("ns"), r.PathValue("key")); gerr == nil {
						sendJSON(w, http.StatusConflict, map[string]any{"ok": false, "error": ce.Msg, "hint": ce.Hint, "state": e})
						return
					}
				}
				sendErr(w, err)
				return
			}
			res["ok"] = true
			sendJSON(w, 200, res)
		})
	}
	write("PUT /api/state/{ns}/{key}", func(ns, key string, in StateInput, w stateWho) (map[string]any, error) {
		e, err := setState(ns, key, in, w)
		return map[string]any{"state": e}, err
	})
	write("POST /api/state/{ns}/{key}/claim", func(ns, key string, in StateInput, w stateWho) (map[string]any, error) {
		e, already, err := claimState(ns, key, in, w)
		return map[string]any{"state": e, "already_held": already}, err
	})
	write("POST /api/state/{ns}/{key}/release", func(ns, key string, in StateInput, w stateWho) (map[string]any, error) {
		e, err := releaseState(ns, key, in, w)
		return map[string]any{"state": e}, err
	})
	write("POST /api/state/{ns}/{key}/transfer", func(ns, key string, in StateInput, w stateWho) (map[string]any, error) {
		e, err := transferState(ns, key, in, w)
		return map[string]any{"state": e}, err
	})
	mux.HandleFunc("DELETE /api/state/{ns}/{key}", func(w http.ResponseWriter, r *http.Request) {
		if err := removeState(r.PathValue("ns"), r.PathValue("key")); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}

// ---- commands ----

// stateLine is an entry on one line.
func stateLine(e StateEntry) string {
	s := fmt.Sprintf("%s/%s", e.Namespace, e.Key)
	if e.held() {
		s += "  held by " + e.ClaimedBy + " since " + e.ClaimedAt.Local().Format("2006-01-02 15:04")
		if !e.Expires.IsZero() {
			s += " until " + e.Expires.Local().Format("2006-01-02 15:04")
		}
	} else {
		s += "  free"
	}
	if v := string(e.Value); v != "" && v != "null" {
		s += "  " + cut(v, 100)
	}
	if e.Note != "" {
		s += "  (" + e.Note + ")"
	}
	return s
}

// stateResult is what the hub answers a state command with, here or there.
type stateResult struct {
	State   StateEntry   `json:"state"`
	States  []StateEntry `json:"states"`
	History []StateEvent `json:"history"`
	Already bool         `json:"already_held"`
}

// stateDo runs a state operation on the hub: this machine, or the hub a
// collector is joined to, where the state lives.
func stateDo(method, path string, in any, local func() (stateResult, error)) (stateResult, error) {
	cfg := loadConfig()
	if !cfg.joined() {
		return local()
	}
	var res stateResult
	err := hubCall(cfg, method, path, in, &res, 30*time.Second)
	return res, err
}

// jsonOrText takes what was typed as a value: JSON when it is JSON, else the
// text itself.
func jsonOrText(s string) json.RawMessage {
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	raw, _ := json.Marshal(s)
	return raw
}

func stateCommands() []*Cmd {
	name := Arg{Name: "name", Summary: "<namespace>/<key>, e.g. shared-sequence/Q."}
	cli := func() stateWho { return stateWho{by: cliAuthor(), device: loadConfig().Host} }
	return []*Cmd{
		{
			Path:    []string{"state", "list"},
			Summary: "List the shared state: values every machine and agent sees, and who holds what.",
			Discussion: "State is for what has to be agreed on across machines and projects: a shared resource in use, a port, an environment. " +
				"On a collector these commands ask the hub it is joined to, so every machine sees the same.",
			Args: []Arg{{Name: "namespace", Summary: "Only this namespace.", Optional: true}},
			Run: func(c *Ctx) (any, string, error) {
				ns := c.Arg(0)
				res, err := stateDo("GET", "/api/state?namespace="+ns, nil, func() (stateResult, error) { return stateResult{States: listStates(ns)}, nil })
				if err != nil {
					return nil, "", err
				}
				var b strings.Builder
				for _, e := range res.States {
					b.WriteString(stateLine(e) + "\n")
				}
				if len(res.States) == 0 {
					b.WriteString("Nothing yet. `daybook state claim <namespace>/<key> --by <who>` takes something; `daybook state set` writes a value.\n")
				}
				return map[string]any{"states": res.States}, b.String(), nil
			},
		},
		{
			Path:    []string{"state", "get"},
			Summary: "Print one state: its value, who holds it and since when.",
			Args:    []Arg{name},
			Run: func(c *Ctx) (any, string, error) {
				ns, key, err := splitState(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				res, err := stateDo("GET", "/api/state/"+ns+"/"+key, nil, func() (stateResult, error) {
					e, err := getState(ns, key)
					return stateResult{State: e}, err
				})
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"state": res.State}, stateLine(res.State), nil
			},
		},
		{
			Path:    []string{"state", "set"},
			Summary: "Write a value. Whoever holds the state keeps holding it.",
			Args:    []Arg{name, {Name: "value", Summary: "JSON, or plain text."}},
			Opts:    []Opt{{Name: "note", Value: "text", Summary: "A line of explanation."}, {Name: "project", Value: "name", Summary: "The project it belongs to."}},
			Examples: []string{`daybook state set env/staging '{"branch": "main", "deployed": "2026-12-24"}'`,
				`daybook state set ports/8080 "api gateway"`},
			Run: func(c *Ctx) (any, string, error) {
				ns, key, err := splitState(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				in := StateInput{Value: jsonOrText(c.Arg(1))}
				if c.Has("note") {
					in.Note = ptrTo(c.Str("note"))
				}
				if c.Has("project") {
					in.Project = ptrTo(c.Str("project"))
				}
				res, err := stateDo("PUT", "/api/state/"+ns+"/"+key, in, func() (stateResult, error) {
					e, err := setState(ns, key, in, cli())
					return stateResult{State: e}, err
				})
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "state": res.State}, stateLine(res.State), nil
			},
		},
		{
			Path:    []string{"state", "claim"},
			Summary: "Take a state for one holder. Fails, naming the holder, when somebody else has it.",
			Discussion: "Only one holder at a time, on whatever machine: this is what to use for a shared sequence, a port, an environment, a slot. " +
				"The exit code is 1 when it is taken. Claiming again as the same holder keeps it.",
			Args: []Arg{name},
			Opts: []Opt{
				{Name: "by", Value: "who", Summary: "Who holds it, usually the project. Required."},
				{Name: "note", Value: "text", Summary: "What for."},
				{Name: "value", Value: "json", Summary: "A value to store with it."},
				{Name: "for", Value: "duration", Summary: "Let go by itself after this long, e.g. 2h, 30m, 3d. Default: until released."},
				{Name: "project", Value: "name", Summary: "The project it belongs to."},
			},
			Examples: []string{`daybook state claim shared-sequence/Q --by project-x --note "load test until Friday"`},
			Run: func(c *Ctx) (any, string, error) {
				ns, key, err := splitState(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				in := StateInput{By: c.Str("by")}
				if strings.TrimSpace(in.By) == "" {
					return nil, "", usageErr("--by project-x", "a claim names who holds it.")
				}
				if c.Has("value") {
					in.Value = jsonOrText(c.Str("value"))
				}
				if c.Has("note") {
					in.Note = ptrTo(c.Str("note"))
				}
				if c.Has("project") {
					in.Project = ptrTo(c.Str("project"))
				}
				if c.Has("for") {
					d, err := parseSpan(c.Str("for"))
					if err != nil {
						return nil, "", err
					}
					in.Minutes = int(d.Minutes())
				}
				res, err := stateDo("POST", "/api/state/"+ns+"/"+key+"/claim", in, func() (stateResult, error) {
					e, already, err := claimState(ns, key, in, cli())
					return stateResult{State: e, Already: already}, err
				})
				if err != nil {
					return nil, "", err
				}
				text := "Claimed: " + stateLine(res.State)
				if res.Already {
					text = "Already yours: " + stateLine(res.State)
				}
				return map[string]any{"ok": true, "state": res.State, "already_held": res.Already}, text, nil
			},
		},
		{
			Path:    []string{"state", "release"},
			Summary: "Let a claim go.",
			Args:    []Arg{name},
			Opts: []Opt{
				{Name: "by", Value: "who", Summary: "Whose claim it is. It has to be the holder."},
				{Name: "force", Summary: "Release it whoever holds it. For you, not for an agent."},
				{Name: "note", Value: "text", Summary: "A line to leave with it."},
			},
			Run: func(c *Ctx) (any, string, error) {
				ns, key, err := splitState(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				in := StateInput{By: c.Str("by"), Force: c.Has("force")}
				if in.Force {
					if err := userOnly("somebody else's claim is released"); err != nil {
						return nil, "", err
					}
					if loadConfig().joined() {
						return nil, "", fail("run it on the hub, or use the page", "--force is given on the hub itself.")
					}
				}
				if c.Has("note") {
					in.Note = ptrTo(c.Str("note"))
				}
				res, err := stateDo("POST", "/api/state/"+ns+"/"+key+"/release", in, func() (stateResult, error) {
					e, err := releaseState(ns, key, in, cli())
					return stateResult{State: e}, err
				})
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "state": res.State}, "Released: " + stateLine(res.State), nil
			},
		},
		{
			Path:    []string{"state", "transfer"},
			Summary: "Hand a claim to another holder.",
			Args:    []Arg{name},
			Opts:    []Opt{{Name: "by", Value: "who", Summary: "Whose claim it is now."}, {Name: "to", Value: "who", Summary: "Who gets it."}},
			Run: func(c *Ctx) (any, string, error) {
				ns, key, err := splitState(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				in := StateInput{By: c.Str("by"), To: c.Str("to")}
				res, err := stateDo("POST", "/api/state/"+ns+"/"+key+"/transfer", in, func() (stateResult, error) {
					e, err := transferState(ns, key, in, cli())
					return stateResult{State: e}, err
				})
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "state": res.State}, stateLine(res.State), nil
			},
		},
		{
			Path:    []string{"state", "history"},
			Summary: "Print who held or changed a state, newest first.",
			Args:    []Arg{name},
			Opts:    []Opt{{Name: "limit", Value: "n", Summary: "At most this many lines. Default 30."}},
			Run: func(c *Ctx) (any, string, error) {
				ns, key, err := splitState(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				limit := 30
				fmt.Sscan(c.Str("limit"), &limit)
				res, err := stateDo("GET", "/api/state/"+ns+"/"+key, nil, func() (stateResult, error) {
					h, err := stateHistory(ns, key, limit)
					return stateResult{History: h}, err
				})
				if err != nil {
					return nil, "", err
				}
				var b strings.Builder
				for i, h := range res.History {
					if i >= limit {
						break
					}
					holder := ""
					if h.Holder != "" {
						holder = "  holder " + h.Holder
					}
					fmt.Fprintf(&b, "%s  %-8s by %s%s  %s\n", h.Time.Local().Format("2006-01-02 15:04"), h.Action, h.By, holder, h.Note)
				}
				if len(res.History) == 0 {
					b.WriteString("No history.\n")
				}
				return map[string]any{"history": res.History}, b.String(), nil
			},
		},
		{
			Path:    []string{"state", "rm"},
			Summary: "On the hub: take a state away. Its history is kept.",
			Args:    []Arg{name},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a state is removed"); err != nil {
					return nil, "", err
				}
				ns, key, err := splitState(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				if err := removeState(ns, key); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Removed.", nil
			},
		},
	}
}

func ptrTo[T any](v T) *T { return &v }

// parseSpan reads 30m, 2h or 3d.
func parseSpan(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if n, ok := strings.CutSuffix(s, "d"); ok {
		var days int
		if _, err := fmt.Sscan(n, &days); err == nil && days > 0 {
			return time.Duration(days) * 24 * time.Hour, nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= time.Minute {
		return d, nil
	}
	return 0, usageErr("e.g. 30m, 2h, 3d", "%q is not a length of time.", s)
}
