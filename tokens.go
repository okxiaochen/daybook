package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The page is opened by the user: on this computer, or on a device that has
// the access link. Anything else that talks to Daybook (an agent over MCP, a
// script) carries a token instead. A token is made for one holder, says what
// it may touch, and can be taken back; only its hash is kept, so the secret
// is shown once, when it is made. What a token does is written to the audit
// log under its holder's name.

// scopeAreas are the parts of Daybook a token can be let into. A scope is
// "<area>:read" or "<area>:write"; write includes read.
var scopeAreas = [][2]string{
	{"briefs", "briefs and their attachments: read lists what is there; write files new ones, changes them, ticks items and puts them away"},
	{"days", "the days: read is the daily reports and notes, the projects and period reviews made from them, and searching them; write adds a note to a day and changes a report, a roadmap or a review, whose earlier text is kept"},
	{"state", "shared state: read looks values up and lists who holds what; write sets values, claims and releases"},
	{"metrics", "numbers over time and where they come from: read queries them; write reports values and snapshots and proposes sources"},
	{"boards", "boards and their widgets: read shows them; write makes and changes widgets and places them"},
}

// specialAreas are not part of "all": each has to be named. journal is the
// user's private diary; admin is for an assistant trusted with the hub
// itself; device is what a collector holds.
var specialAreas = [][2]string{
	{"journal", "the private journal, apart from the work reports: read is its entries, material and photos; write adds material and writes a day's entry"},
	{"admin", "the hub itself: read lists settings, devices and jobs; write changes settings that run no command, asks a collector to do one of its listed jobs, and has a report written again"},
	{"device", "a collector's own: write sends what the machine gathered and takes the jobs meant for it"},
}

// allScopes is what "all" stands for.
func allScopes() []string {
	var out []string
	for _, a := range scopeAreas {
		out = append(out, a[0]+":write")
	}
	sort.Strings(out)
	return out
}

// Token is one holder's access. Hash is the SHA-256 of the secret.
type Token struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Hash     string    `json:"hash"`
	Scopes   []string  `json:"scopes"`
	Created  time.Time `json:"created_at"`
	Expires  time.Time `json:"expires_at,omitzero"`
	LastUsed time.Time `json:"last_used_at,omitzero"`
	// Area holds the token to one side, work or life: it then reaches the
	// briefs and boards marked with it, and nothing else (see sides.go).
	Area string `json:"area,omitempty"`
	// Grant names the approval an app's token was made from (see oauth.go).
	// Such a token is the app's for an hour, and is listed with the app.
	Grant string `json:"grant,omitempty"`
}

// can reports whether the token holds a scope. Write includes read.
func (t Token) can(scope string) bool {
	if scope == "" {
		return true
	}
	area, _, _ := strings.Cut(scope, ":")
	return contains(t.Scopes, scope) || contains(t.Scopes, area+":write")
}

// public is the token as lists show it: without the hash.
func (t Token) public() map[string]any {
	m := map[string]any{"id": t.ID, "name": t.Name, "scopes": t.Scopes, "created_at": t.Created}
	if t.Area != "" {
		m["area"] = t.Area
	}
	if !t.Expires.IsZero() {
		m["expires_at"] = t.Expires
	}
	if !t.LastUsed.IsZero() {
		m["last_used_at"] = t.LastUsed
	}
	return m
}

const tokenPrefix = "dbk_"

func tokensPath() string { return filepath.Join(homeDir(), "tokens.json") }

func loadTokens() []Token {
	var out []Token
	readJSONFile(tokensPath(), &out)
	return out
}

func hashToken(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// cleanScopes checks a list of scopes and puts it in a fixed order. "all"
// stands for every area; a write scope makes the read scope beside it
// unnecessary.
func cleanScopes(in []string) ([]string, error) {
	var names []string
	for _, a := range append(append([][2]string{}, scopeAreas...), specialAreas...) {
		names = append(names, a[0]+":read", a[0]+":write")
	}
	set := map[string]bool{}
	for _, s := range in {
		for _, p := range splitList(s) {
			if p == "all" {
				for _, a := range allScopes() {
					set[a] = true
				}
				continue
			}
			if !contains(names, p) {
				return nil, usageErr("one of: all, "+strings.Join(names, ", "), "there is no scope %q.", p)
			}
			set[p] = true
		}
	}
	var out []string
	for s := range set {
		if area, kind, _ := strings.Cut(s, ":"); kind == "read" && set[area+":write"] {
			continue
		}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, usageErr("for an agent that files briefs: --scope briefs:write", "a token needs at least one scope.")
	}
	sort.Strings(out)
	return out, nil
}

// addToken makes a token and returns it with its secret, which is not kept.
// days is how long it lasts; 0 is until it is removed.
func addToken(name string, scopes []string, days int, by string) (Token, string, error) {
	return addTokenOn(name, scopes, days, "", by)
}

// addTokenOn makes a token, held to one side when area says so.
func addTokenOn(name string, scopes []string, days int, area, by string) (Token, string, error) {
	area, err := cleanArea(area)
	if err != nil {
		return Token{}, "", err
	}
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 60 || strings.ContainsAny(name, "\n\r\t") {
		return Token{}, "", usageErr("name it after who will hold it, e.g. muse", "a token needs a name of at most 60 characters.")
	}
	scopes, err = cleanScopes(scopes)
	if err != nil {
		return Token{}, "", err
	}
	if days < 0 {
		return Token{}, "", usageErr("", "a token cannot expire in the past.")
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return Token{}, "", err
	}
	defer release()
	all := loadTokens()
	for _, t := range all {
		if t.Name == name {
			return Token{}, "", fail("remove it first with `daybook token rm "+t.ID+"`, or pick another name", "there is already a token called %q.", name)
		}
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return Token{}, "", err
	}
	secret := tokenPrefix + hex.EncodeToString(raw)
	t := Token{ID: "tok_" + newID(), Name: name, Hash: hashToken(secret), Scopes: scopes, Area: area, Created: time.Now()}
	if days > 0 {
		t.Expires = t.Created.AddDate(0, 0, days)
	}
	if err := writeJSON(tokensPath(), append(all, t)); err != nil {
		return Token{}, "", err
	}
	audit(by, "token.add", t.ID, name+": "+strings.Join(scopes, " "))
	return t, secret, nil
}

// removeToken takes a token back, by its id or its name.
func removeToken(which, by string) (Token, error) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return Token{}, err
	}
	defer release()
	devices := deviceTokens()
	var kept []Token
	var gone *Token
	for _, t := range loadTokens() {
		if (t.ID == which || t.Name == which) && devices[t.ID] != "" {
			return Token{}, fail("daybook device rm "+devices[t.ID], "%q is the token of a device that sends here; it goes when the device is removed.", which)
		}
		if gone == nil && t.Grant == "" && (t.ID == which || t.Name == which) {
			gone = &t
			continue
		}
		kept = append(kept, t)
	}
	if gone == nil {
		return Token{}, fail("daybook token list", "there is no token %q.", which)
	}
	if kept == nil {
		kept = []Token{}
	}
	if err := writeJSON(tokensPath(), kept); err != nil {
		return Token{}, err
	}
	audit(by, "token.rm", gone.ID, gone.Name)
	return *gone, nil
}

// findToken looks a secret up. Now and then it also notes that the token was
// used, so a forgotten one can be told from one in use.
func findToken(secret string) (Token, bool) {
	if !strings.HasPrefix(secret, tokenPrefix) {
		return Token{}, false
	}
	hash := []byte(hashToken(secret))
	now := time.Now()
	for _, t := range loadTokens() {
		if subtle.ConstantTimeCompare(hash, []byte(t.Hash)) != 1 {
			continue
		}
		if !t.Expires.IsZero() && now.After(t.Expires) {
			return Token{}, false
		}
		if now.Sub(t.LastUsed) > 10*time.Minute {
			touchToken(t.ID, now)
		}
		return t, true
	}
	return Token{}, false
}

func touchToken(id string, now time.Time) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return
	}
	defer release()
	all := loadTokens()
	for i := range all {
		if all[i].ID == id {
			all[i].LastUsed = now
			_ = writeJSON(tokensPath(), all)
			return
		}
	}
}

// ---- who is asking ----

type tokenKey struct{}

// bearer is the secret a request brought in its Authorization header.
func bearer(r *http.Request) (string, bool) {
	kind, secret, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(kind, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(secret), true
}

func withToken(r *http.Request, t Token) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), tokenKey{}, t))
}

// tokenOf is the token a request came with; none means the page itself.
func tokenOf(r *http.Request) (Token, bool) {
	t, ok := r.Context().Value(tokenKey{}).(Token)
	return t, ok
}

// may reports whether a request may use a scope. The page may use all of them.
func may(r *http.Request, scope string) bool {
	t, ok := tokenOf(r)
	return !ok || t.can(scope)
}

// actorOf is who a request's changes are credited to: the token's holder,
// or the user on the page.
func actorOf(r *http.Request) string {
	if t, ok := tokenOf(r); ok {
		return agentPrefix + t.Name
	}
	return byYou
}

// auditToken logs what a request did when it came with a token. What the
// user does on the page is not logged: the log is of what others changed.
func auditToken(r *http.Request, action, target, detail string) {
	if t, ok := tokenOf(r); ok {
		audit(agentPrefix+t.Name, action, target, detail)
	}
}

// agentPrefix starts the author name of something done with a token.
const agentPrefix = "agent:"

// refuseToken answers a request whose token is missing, wrong or too narrow.
func refuseToken(w http.ResponseWriter, r *http.Request, status int, msg, hint string) {
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", bearerChallenge(r))
	}
	sendJSON(w, status, map[string]any{"ok": false, "error": msg, "hint": hint})
}

// ---- the audit log ----

// AuditEntry is one thing done to the hub that is worth being able to look
// up afterwards: every write made with a token, and every token made or
// removed.
type AuditEntry struct {
	Time   time.Time `json:"t"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Target string    `json:"target,omitempty"`
	Detail string    `json:"detail,omitempty"`
}

func auditPath() string { return filepath.Join(homeDir(), "audit.jsonl") }

func audit(actor, action, target, detail string) {
	_ = appendJSONL(auditPath(), AuditEntry{Time: time.Now(), Actor: actor, Action: action, Target: target, Detail: cut(detail, 300)})
}

// recentAudit returns the newest entries first.
func recentAudit(limit int) []AuditEntry {
	all := readJSONL[AuditEntry](auditPath())
	out := []AuditEntry{}
	for i := len(all) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, all[i])
	}
	return out
}

// ---- commands ----

// userOnly refuses a command to the page's assistant: its input includes
// report text and files, which may carry someone else's words, and a token
// is access to hand out.
func userOnly(what string) error {
	if os.Getenv("DAYBOOK_CHAT") != "1" {
		return nil
	}
	return fail("tell the user to open Settings → Agents on the page", "%s only by the user.", what)
}

func scopeHelp() string {
	var b strings.Builder
	b.WriteString("Scopes are <area>:read or <area>:write (write includes read), or all:\n")
	for _, a := range scopeAreas {
		fmt.Fprintf(&b, "  %-7s %s\n", a[0], a[1])
	}
	b.WriteString("Not part of all, to be named on purpose:\n")
	for _, a := range specialAreas {
		fmt.Fprintf(&b, "  %-7s %s\n", a[0], a[1])
	}
	return strings.TrimRight(b.String(), "\n")
}

func tokenCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"token", "list"},
			Summary: "List the tokens agents and scripts use to reach this Daybook.",
			Run: func(c *Ctx) (any, string, error) {
				list := []map[string]any{}
				var b strings.Builder
				devices := deviceTokens()
				for _, t := range loadTokens() {
					if t.Grant != "" || devices[t.ID] != "" {
						continue
					}
					list = append(list, t.public())
					used := "never used"
					if !t.LastUsed.IsZero() {
						used = "last used " + t.LastUsed.Local().Format("2006-01-02 15:04")
					}
					if !t.Expires.IsZero() {
						used += ", expires " + t.Expires.Local().Format(dateFmt)
					}
					fmt.Fprintf(&b, "%s  %-16s %s  (%s)\n", t.ID, t.Name, strings.Join(t.Scopes, " "), used)
				}
				if len(list) == 0 {
					b.WriteString("No tokens. `daybook token add <name> --scope briefs:write` makes one for an agent that files briefs.\n")
				}
				apps := connectedApps()
				if len(apps) > 0 {
					b.WriteString("\nApps that signed in by themselves, and were approved on the page:\n")
				}
				for _, g := range loadOAuth().Grants {
					used := "never used"
					if !g.LastUsed.IsZero() {
						used = "last renewed " + g.LastUsed.Local().Format("2006-01-02 15:04")
					}
					fmt.Fprintf(&b, "%s  %-16s %s  (%s)\n", g.ID, g.Name, strings.Join(g.Scopes, " "), used)
				}
				return map[string]any{"tokens": list, "apps": apps}, b.String(), nil
			},
		},
		{
			Path:    []string{"token", "add"},
			Summary: "Make a token for an agent or a script. The secret is printed once and not kept.",
			Discussion: "The holder sends it as `Authorization: Bearer <token>`, to the MCP endpoint (/mcp) or the REST API. " +
				"It reaches only what its scopes name, and what it changes is logged under its name (`daybook audit`).\n\n" + scopeHelp(),
			Args: []Arg{{Name: "name", Summary: "Who will hold it, e.g. muse. Shown as the author of what it writes."}},
			Opts: []Opt{
				{Name: "scope", Value: "scope", Summary: "What it may do. Repeat, or separate with commas.", Repeat: true},
				{Name: "days", Value: "n", Summary: "Stop working after this many days. Default: until removed."},
				{Name: "area", Value: "work|life", Summary: "Hold it to one side: it then reaches the briefs and boards marked with it, and nothing else."},
			},
			Examples: []string{"daybook token add muse --scope briefs:write", "daybook token add reader --scope briefs:read,days:read --days 90", "daybook token add work-agent --scope briefs:write,boards:read --area work"},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a token is made"); err != nil {
					return nil, "", err
				}
				days := 0
				if v := c.Str("days"); v != "" {
					n, err := strconv.Atoi(v)
					if err != nil || n < 1 {
						return nil, "", usageErr("", "--days needs a positive number, not %q.", v)
					}
					days = n
				}
				t, secret, err := addTokenOn(c.Arg(0), c.List("scope"), days, c.Str("area"), cliAuthor())
				if err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				res := t.public()
				res["ok"], res["token"], res["mcp"] = true, secret, baseURL(cfg)+"/mcp"
				text := fmt.Sprintf("%s\n\nThis is the only time it is shown. %s may: %s.\nMCP endpoint: %s/mcp  (header: Authorization: Bearer <token>)",
					secret, t.Name, strings.Join(t.Scopes, ", "), baseURL(cfg))
				return res, text, nil
			},
		},
		{
			Path:    []string{"token", "rm"},
			Summary: "Take a token back, or disconnect an app that signed in. Whoever holds it is refused from then on.",
			Args:    []Arg{{Name: "token", Summary: "Its id (tok_… or app_…) or its name, as `token list` prints them."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a token is removed"); err != nil {
					return nil, "", err
				}
				for _, g := range loadOAuth().Grants {
					if g.ID == c.Arg(0) || g.Name == c.Arg(0) {
						if _, err := removeGrant(g.ID, cliAuthor()); err != nil {
							return nil, "", err
						}
						return map[string]any{"ok": true, "removed": g.public()}, "Disconnected " + g.Name + ".", nil
					}
				}
				t, err := removeToken(c.Arg(0), cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "removed": t.public()}, "Removed " + t.Name + ".", nil
			},
		},
		{
			Path:       []string{"audit"},
			Summary:    "Show what agents changed with their tokens, and which tokens were made or removed, newest first.",
			Discussion: "Each line has the time, who did it (agent:<token name>, you on the page, cli, or assistant), what, and to which brief, attachment, day or token.",
			Opts:       []Opt{{Name: "limit", Value: "n", Summary: "At most this many entries. Default 50."}},
			Run: func(c *Ctx) (any, string, error) {
				limit := 50
				if v := c.Str("limit"); v != "" {
					n, err := strconv.Atoi(v)
					if err != nil || n < 1 {
						return nil, "", usageErr("", "--limit needs a positive number, not %q.", v)
					}
					limit = n
				}
				entries := recentAudit(limit)
				var b strings.Builder
				for _, e := range entries {
					fmt.Fprintf(&b, "%s  %-14s %-18s %s  %s\n", e.Time.Local().Format("2006-01-02 15:04"), e.Actor, e.Action, e.Target, e.Detail)
				}
				if len(entries) == 0 {
					b.WriteString("Nothing logged yet.\n")
				}
				return map[string]any{"entries": entries}, b.String(), nil
			},
		},
	}
}

// ---- routes ----

// tokenRoutes are the page's: a token cannot list, make or remove tokens.
func tokenRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tokens", func(w http.ResponseWriter, r *http.Request) {
		list := []map[string]any{}
		// A device's token is listed with the device, an app's with the app.
		devices := deviceTokens()
		for _, t := range loadTokens() {
			if t.Grant == "" && devices[t.ID] == "" {
				list = append(list, t.public())
			}
		}
		areas := []map[string]string{}
		for _, a := range scopeAreas {
			areas = append(areas, map[string]string{"area": a[0], "what": a[1]})
		}
		sendJSON(w, 200, map[string]any{"tokens": list, "apps": connectedApps(), "areas": areas, "mcp": requestBase(r, loadConfig()) + "/mcp", "audit": recentAudit(20)})
	})
	mux.HandleFunc("POST /api/tokens", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name   string   `json:"name"`
			Scopes []string `json:"scopes"`
			Days   int      `json:"days"`
			Area   string   `json:"area"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		t, secret, err := addTokenOn(body.Name, body.Scopes, body.Days, body.Area, byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		res := t.public()
		res["ok"], res["token"] = true, secret
		sendJSON(w, 200, res)
	})
	mux.HandleFunc("DELETE /api/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := removeToken(r.PathValue("id"), byYou); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}

// ---- addresses handed out ----

// baseURL is where this Daybook is reached, for links made outside a request.
func baseURL(cfg Config) string {
	if u := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/"); u != "" {
		return u
	}
	return pageURL(cfg.Port)
}

// requestBase is where this Daybook is reached, as the asker reached it.
func requestBase(r *http.Request, cfg Config) string {
	if u := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/"); u != "" {
		return u
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
