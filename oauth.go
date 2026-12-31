package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// OAuth, for the clients that will not take a pasted token: claude.ai,
// ChatGPT and other MCP connectors sign in the way the MCP authorization
// spec describes. The hub is its own authorization server.
//
// A client introduces itself, by a metadata document at its client id or by
// registering here. The user approves it on a page of this hub while signed
// in, and chooses there what it may reach. The client then holds a token of
// the ordinary kind that lasts an hour, and another that renews it. Clients
// are public ones: there is no client secret, and PKCE is required.
//
// Nothing here widens what a token can do: what was approved is a list of
// the same scopes a pasted token has, checked in the same place.

const (
	oauthAccessLife = time.Hour
	oauthCodeLife   = 5 * time.Minute
	// A connection nobody renewed for this long is dropped.
	oauthIdleLife = 90 * 24 * time.Hour
	// A client that registered and was never approved is forgotten after this.
	oauthUnusedLife = 30 * 24 * time.Hour
	// How long the renewing token before the current one still works: a
	// client whose answer was lost on the way asks again with the old one.
	oauthGrace      = 2 * time.Minute
	oauthMaxClients = 200
	refreshPrefix   = "dbr_"
)

// OAuthClient is a program that registered here. One that names itself by a
// metadata document is read from there each time and not kept.
type OAuthClient struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Redirects []string  `json:"redirect_uris"`
	URI       string    `json:"client_uri,omitempty"`
	Created   time.Time `json:"created_at"`
	// Document is set for a client read from its own address.
	Document bool `json:"-"`
}

// OAuthGrant is one approval: a client the user let in, and what for. Name
// is what its writes are credited to.
type OAuthGrant struct {
	ID       string    `json:"id"`
	Client   string    `json:"client_id"`
	Name     string    `json:"name"`
	Scopes   []string  `json:"scopes"`
	Refresh  string    `json:"refresh"`
	Previous string    `json:"previous,omitempty"`
	Rotated  time.Time `json:"rotated_at,omitzero"`
	Created  time.Time `json:"created_at"`
	LastUsed time.Time `json:"last_used_at,omitzero"`
}

func (g OAuthGrant) public() map[string]any {
	m := map[string]any{"id": g.ID, "name": g.Name, "client": g.Client, "scopes": g.Scopes, "created_at": g.Created}
	if !g.LastUsed.IsZero() {
		m["last_used_at"] = g.LastUsed
	}
	return m
}

type oauthStore struct {
	Clients []OAuthClient `json:"clients"`
	Grants  []OAuthGrant  `json:"grants"`
}

func oauthPath() string { return filepath.Join(homeDir(), "oauth.json") }

func loadOAuth() oauthStore {
	var s oauthStore
	readJSONFile(oauthPath(), &s)
	return s
}

// changeOAuth reads, changes and writes the clients, the approvals and the
// tokens together, under the hub lock: an approval and its tokens are one
// thing in two files.
func changeOAuth(change func(s *oauthStore, tokens *[]Token) error) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	s, tokens := loadOAuth(), loadTokens()
	if err := change(&s, &tokens); err != nil {
		return err
	}
	if tokens == nil {
		tokens = []Token{}
	}
	if err := writeJSON(tokensPath(), tokens); err != nil {
		return err
	}
	return writeJSON(oauthPath(), s)
}

// dropGrant removes an approval and every token made from it.
func dropGrant(s *oauthStore, tokens *[]Token, id string) (OAuthGrant, bool) {
	for i, g := range s.Grants {
		if g.ID != id {
			continue
		}
		s.Grants = append(s.Grants[:i], s.Grants[i+1:]...)
		kept := (*tokens)[:0]
		for _, t := range *tokens {
			if t.Grant != id {
				kept = append(kept, t)
			}
		}
		*tokens = kept
		return g, true
	}
	return OAuthGrant{}, false
}

// removeGrant disconnects an app, by the approval's id or its name.
func removeGrant(which, by string) (OAuthGrant, error) {
	var gone OAuthGrant
	err := changeOAuth(func(s *oauthStore, tokens *[]Token) error {
		for _, g := range s.Grants {
			if g.ID == which || g.Name == which {
				gone, _ = dropGrant(s, tokens, g.ID)
				return nil
			}
		}
		return fail("daybook token list", "there is no connected app %q.", which)
	})
	if err == nil {
		audit(by, "oauth.rm", gone.ID, gone.Name)
	}
	return gone, err
}

// connectedApps lists the approvals, the newest first.
func connectedApps() []map[string]any {
	grants := loadOAuth().Grants
	sort.SliceStable(grants, func(i, j int) bool { return grants[i].Created.After(grants[j].Created) })
	out := []map[string]any{}
	for _, g := range grants {
		out = append(out, g.public())
	}
	return out
}

// sweepOAuth forgets what is no longer in use: approvals nobody renewed in
// a long while, tokens that ran out, and clients that were never approved.
func sweepOAuth(s *oauthStore, tokens *[]Token, now time.Time) {
	for _, g := range append([]OAuthGrant{}, s.Grants...) {
		last := g.LastUsed
		if last.IsZero() {
			last = g.Created
		}
		if now.Sub(last) > oauthIdleLife {
			dropGrant(s, tokens, g.ID)
		}
	}
	kept := (*tokens)[:0]
	for _, t := range *tokens {
		if t.Grant != "" && !t.Expires.IsZero() && now.After(t.Expires) {
			continue
		}
		kept = append(kept, t)
	}
	*tokens = kept
	inUse := map[string]bool{}
	for _, g := range s.Grants {
		inUse[g.Client] = true
	}
	clients := s.Clients[:0]
	for _, c := range s.Clients {
		if inUse[c.ID] || now.Sub(c.Created) < oauthUnusedLife {
			clients = append(clients, c)
		}
	}
	s.Clients = clients
}

// ---- who a client is ----

// loopbackHost says a host names the machine the browser runs on.
func loopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

var schemeRe = regexp.MustCompile(`^[a-z][a-z0-9+.-]{2,40}$`)

// noRedirectSchemes can run something, read a file or stay in the browser
// instead of handing the answer to a program.
var noRedirectSchemes = []string{"javascript", "data", "vbscript", "file", "about", "blob", "view-source", "ws", "wss", "ftp", "mailto", "tel", "sms", "chrome", "resource", "jar"}

// redirectOK checks an address a client wants the answer sent back to:
// HTTPS, or plain HTTP on the machine the browser runs on, or an app's own
// scheme.
func redirectOK(raw string) error {
	if len(raw) > 400 || strings.ContainsAny(raw, " \t\r\n\"'<>\\`") {
		return fmt.Errorf("%q is not a usable redirect address", cut(raw, 80))
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Fragment != "" || strings.Contains(raw, "#") || u.User != nil {
		return fmt.Errorf("%q is not a usable redirect address", cut(raw, 80))
	}
	scheme := strings.ToLower(u.Scheme)
	switch {
	case scheme == "https":
		if u.Hostname() == "" {
			return fmt.Errorf("%q names no host", raw)
		}
	case scheme == "http":
		if !loopbackHost(u.Hostname()) {
			return fmt.Errorf("%q is plain HTTP to another machine; a redirect address is HTTPS, or HTTP on localhost", raw)
		}
	case !schemeRe.MatchString(scheme) || contains(noRedirectSchemes, scheme):
		return fmt.Errorf("%q is not a kind of address an answer can be sent to", raw)
	}
	return nil
}

// redirectMatches compares an address with the ones a client listed. They
// match as written; on the machine itself any port does, since a program
// there listens wherever it finds room.
func redirectMatches(listed []string, given string) bool {
	if redirectOK(given) != nil {
		return false
	}
	g, _ := url.Parse(given)
	for _, l := range listed {
		if l == given {
			return true
		}
		u, err := url.Parse(l)
		if err != nil || u.Scheme != "http" || g.Scheme != "http" {
			continue
		}
		if loopbackHost(u.Hostname()) && loopbackHost(g.Hostname()) && u.Hostname() == g.Hostname() && u.Path == g.Path && u.RawQuery == g.RawQuery {
			return true
		}
	}
	return false
}

// plainName keeps a name a client gave itself to one short line.
func plainName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' || r == '\u202e' {
			return ' '
		}
		return r
	}, s)
	return cut(strings.Join(strings.Fields(s), " "), 60)
}

// documentID says a client id is the address of a metadata document.
func documentID(id string) bool { return strings.HasPrefix(id, "https://") }

// fetchClientDoc reads a client's metadata document. It is a variable so
// that a test can stand in for the internet.
var fetchClientDoc = func(address string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "Daybook/"+Version)
	// The address comes from whoever wrote the link, so it is read the way
	// a source is: never from inside a private network.
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: guardDial(false)}
	tr := &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 8 * time.Second, DisableKeepAlives: true}
	if p, _ := http.ProxyFromEnvironment(req); p != nil {
		if err := checkHost(ctx, req.URL.Hostname(), false); err != nil {
			return nil, err
		}
		tr.Proxy = http.ProxyFromEnvironment
		tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second}).DialContext
	}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be reached", req.URL.Hostname())
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %d", req.URL.Hostname(), res.StatusCode)
	}
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10+1))
	if len(raw) > 64<<10 {
		return nil, fmt.Errorf("the document at %s is too large", req.URL.Hostname())
	}
	return raw, nil
}

var clientDocs sync.Map // address -> docEntry

type docEntry struct {
	client OAuthClient
	at     time.Time
}

// documentClient reads the client a metadata document describes. The
// document has to name the address it was read from, which is what ties the
// name on the approval page to the site that serves it.
func documentClient(id string) (OAuthClient, error) {
	u, err := url.Parse(id)
	if err != nil || len(id) > 400 || u.Scheme != "https" || u.Hostname() == "" || u.Path == "" || u.Path == "/" ||
		u.Fragment != "" || u.User != nil || strings.ContainsAny(id, " \t\r\n{}\"'<>\\`") || strings.Contains(u.Path, "/../") || strings.Contains(u.Path, "/./") {
		return OAuthClient{}, fmt.Errorf("the client id is not the address of a metadata document")
	}
	if e, ok := clientDocs.Load(id); ok && time.Since(e.(docEntry).at) < time.Hour {
		return e.(docEntry).client, nil
	}
	raw, err := fetchClientDoc(id)
	if err != nil {
		return OAuthClient{}, fmt.Errorf("the client's own description could not be read: %v", err)
	}
	var doc struct {
		ClientID  string   `json:"client_id"`
		Name      string   `json:"client_name"`
		URI       string   `json:"client_uri"`
		Redirects []string `json:"redirect_uris"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return OAuthClient{}, fmt.Errorf("the client's own description at %s is not JSON", u.Hostname())
	}
	if doc.ClientID != id {
		return OAuthClient{}, fmt.Errorf("the description at %s is for another client id", u.Hostname())
	}
	if len(doc.Redirects) == 0 || len(doc.Redirects) > 20 {
		return OAuthClient{}, fmt.Errorf("the description at %s lists no redirect address", u.Hostname())
	}
	for _, r := range doc.Redirects {
		if err := redirectOK(r); err != nil {
			return OAuthClient{}, err
		}
	}
	c := OAuthClient{ID: id, Name: plainName(doc.Name), Redirects: doc.Redirects, URI: doc.URI, Document: true}
	if c.Name == "" {
		c.Name = u.Hostname()
	}
	clientDocs.Store(id, docEntry{c, time.Now()})
	return c, nil
}

// clientFor finds the client an id stands for.
func clientFor(id string) (OAuthClient, error) {
	if id == "" {
		return OAuthClient{}, fmt.Errorf("the request names no client")
	}
	if documentID(id) {
		return documentClient(id)
	}
	for _, c := range loadOAuth().Clients {
		if c.ID == id {
			return c, nil
		}
	}
	return OAuthClient{}, fmt.Errorf("this client is not known here; it has to register again")
}

// registrations is a brake on a route anybody can call.
var registrations = struct {
	sync.Mutex
	times []time.Time
}{}

func registrationAllowed(now time.Time) bool {
	registrations.Lock()
	defer registrations.Unlock()
	kept := registrations.times[:0]
	for _, t := range registrations.times {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	registrations.times = kept
	if len(kept) >= 60 {
		return false
	}
	registrations.times = append(registrations.times, now)
	return true
}

// registerClient keeps a client that introduced itself. Its name is its own
// word for itself, which the approval page says.
func registerClient(name, uri string, redirects []string) (OAuthClient, error) {
	if len(redirects) == 0 || len(redirects) > 10 {
		return OAuthClient{}, fmt.Errorf("redirect_uris must list between one and ten addresses")
	}
	for _, r := range redirects {
		if err := redirectOK(r); err != nil {
			return OAuthClient{}, err
		}
	}
	c := OAuthClient{ID: "cli_" + randomHex(12), Name: plainName(name), Redirects: redirects, Created: time.Now()}
	if u, err := url.Parse(uri); err == nil && u.Scheme == "https" && len(uri) < 200 {
		c.URI = uri
	}
	if c.Name == "" {
		c.Name = "An app"
	}
	err := changeOAuth(func(s *oauthStore, tokens *[]Token) error {
		sweepOAuth(s, tokens, c.Created)
		if len(s.Clients) >= oauthMaxClients {
			// The oldest that nobody approved makes room.
			inUse := map[string]bool{}
			for _, g := range s.Grants {
				inUse[g.Client] = true
			}
			for i, old := range s.Clients {
				if !inUse[old.ID] {
					s.Clients = append(s.Clients[:i], s.Clients[i+1:]...)
					break
				}
			}
		}
		if len(s.Clients) >= oauthMaxClients {
			return fmt.Errorf("too many apps are connected; disconnect one in Settings first")
		}
		s.Clients = append(s.Clients, c)
		return nil
	})
	return c, err
}

// ---- what is being asked ----

// authRequest is what a client's link asks for. The approval page sends it
// back unchanged with the user's answer, and it is checked again then.
type authRequest struct {
	ClientID  string `json:"client_id"`
	Redirect  string `json:"redirect_uri"`
	State     string `json:"state"`
	Challenge string `json:"code_challenge"`
	Method    string `json:"code_challenge_method"`
	Type      string `json:"response_type"`
	Resource  string `json:"resource"`
	Scope     string `json:"scope"`
}

func authRequestOf(q url.Values) authRequest {
	return authRequest{ClientID: q.Get("client_id"), Redirect: q.Get("redirect_uri"), State: q.Get("state"), Challenge: q.Get("code_challenge"),
		Method: q.Get("code_challenge_method"), Type: q.Get("response_type"), Resource: q.Get("resource"), Scope: q.Get("scope")}
}

var challengeRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// oursResource says a resource a client names is this hub.
func oursResource(resource, base string) bool {
	if resource == "" {
		return true
	}
	got, err1 := url.Parse(resource)
	want, err2 := url.Parse(base)
	if err1 != nil || err2 != nil || !strings.EqualFold(got.Scheme, want.Scheme) || !strings.EqualFold(got.Host, want.Host) {
		return false
	}
	p := strings.TrimRight(got.Path, "/")
	return p == "" || p == "/mcp"
}

// check looks a request over. A wrong client or redirect address is an
// error to show the user, never to send anywhere: the address cannot be
// trusted then. Anything else wrong is told to the client, as code.
func (a authRequest) check(base string) (client OAuthClient, code string, err error) {
	client, err = clientFor(a.ClientID)
	if err != nil {
		return client, "", err
	}
	if a.Redirect == "" || !redirectMatches(client.Redirects, a.Redirect) {
		return client, "", fmt.Errorf("the address to go back to is not one %s listed for itself", client.Name)
	}
	if len(a.State) > 2000 {
		return client, "", fmt.Errorf("the request is too long")
	}
	switch {
	case a.Type != "code":
		return client, "unsupported_response_type", nil
	case a.Method != "S256" || !challengeRe.MatchString(a.Challenge):
		return client, "invalid_request", nil
	case !oursResource(a.Resource, base):
		return client, "invalid_target", nil
	}
	return client, "", nil
}

// answerURL is the redirect address with the answer added.
func answerURL(redirect, base string, add map[string]string) string {
	u, err := url.Parse(redirect)
	if err != nil {
		return redirect
	}
	q := u.Query()
	for k, v := range add {
		if v != "" {
			q.Set(k, v)
		}
	}
	q.Set("iss", base)
	u.RawQuery = q.Encode()
	return u.String()
}

// grantChoice is one line of the approval page.
type grantChoice struct {
	Key    string
	Scopes []string
	ZH, EN string
}

// grantChoices are what the user picks from. A client's own list is offered
// first when it is none of these.
func grantChoices(asked string) (list []grantChoice, picked string) {
	list = []grantChoice{
		{"briefs", []string{"briefs:write"}, "只管资料：写入、修改、勾选、归档", "Briefs only: file them, change them, tick items, put them away"},
		{"journal", []string{"journal:write"}, "只管日记：加素材、看照片、把一天写成日记", "The journal only: add to a day, look at its photos, write the day up"},
		{"work", []string{"boards:write", "briefs:write", "metrics:write", "state:write"}, "资料、共享状态、指标和面板", "Briefs, shared state, numbers and boards"},
		{"all", allScopes(), "以上全部，再加上每天的日报和手记", "All of that, and the days: reports and notes"},
		{"admin", append(allScopes(), "admin:write"), "以上全部，再加上设置、设备和派给设备的任务", "All of that, and settings, devices and jobs for them"},
	}
	picked = "work"
	scopes, err := cleanScopes(strings.Fields(asked))
	if asked == "" || err != nil || contains(scopes, "device:write") || contains(scopes, "device:read") {
		return list, picked
	}
	// The journal is never part of what is ticked for the user: a client that
	// asks for it with other things is offered those, and the journal is the
	// box below them.
	rest := scopes[:0:0]
	for _, sc := range scopes {
		if !strings.HasPrefix(sc, "journal:") {
			rest = append(rest, sc)
		}
	}
	if len(rest) == 0 {
		return list, "journal"
	}
	scopes = rest
	for _, c := range list {
		if strings.Join(c.Scopes, " ") == strings.Join(scopes, " ") {
			return list, c.Key
		}
	}
	text := strings.Join(scopes, " ")
	return append([]grantChoice{{"asked", scopes, "只给它要的：" + text, "Only what it asked for: " + text}}, list...), "asked"
}

// pendingCode is an approval on its way back to the client.
type pendingCode struct {
	client, name, redirect, challenge string
	scopes                            []string
	expires                           time.Time
}

var pendingCodes = struct {
	sync.Mutex
	m map[string]pendingCode
}{m: map[string]pendingCode{}}

func keepCode(p pendingCode) string {
	code := randomHex(32)
	pendingCodes.Lock()
	defer pendingCodes.Unlock()
	now := time.Now()
	for k, v := range pendingCodes.m {
		if now.After(v.expires) {
			delete(pendingCodes.m, k)
		}
	}
	pendingCodes.m[hashToken(code)] = p
	return code
}

// takeCode hands a code's approval over once.
func takeCode(code string) (pendingCode, bool) {
	pendingCodes.Lock()
	defer pendingCodes.Unlock()
	key := hashToken(code)
	p, ok := pendingCodes.m[key]
	delete(pendingCodes.m, key)
	return p, ok && time.Now().Before(p.expires)
}

// ---- tokens ----

func newSecret(prefix string) string {
	raw := make([]byte, 24)
	_, _ = rand.Read(raw)
	return prefix + hex.EncodeToString(raw)
}

// freeName makes a name no other holder has: Claude, Claude 2, …
func freeName(want string, s *oauthStore, tokens []Token) string {
	taken := map[string]bool{}
	for _, g := range s.Grants {
		taken[g.Name] = true
	}
	for _, t := range tokens {
		taken[t.Name] = true
	}
	name := want
	for i := 2; taken[name]; i++ {
		name = fmt.Sprintf("%s %d", want, i)
	}
	return name
}

// issue makes an approval's next pair: a token for an hour and the one
// that renews it. narrowed is a shorter list the client asked for this time.
func issue(g *OAuthGrant, tokens *[]Token, narrowed []string, now time.Time) (access, refresh string) {
	access, refresh = newSecret(tokenPrefix), newSecret(refreshPrefix)
	scopes := g.Scopes
	if narrowed != nil {
		scopes = narrowed
	}
	*tokens = append(*tokens, Token{ID: "tok_" + newID(), Name: g.Name, Hash: hashToken(access), Scopes: scopes, Created: now, Expires: now.Add(oauthAccessLife), Grant: g.ID})
	g.Previous, g.Refresh, g.Rotated, g.LastUsed = g.Refresh, hashToken(refresh), now, now
	return access, refresh
}

type oauthError struct {
	code, text string
	status     int
}

func (e *oauthError) Error() string { return e.text }

func oauthFail(code, format string, a ...any) *oauthError {
	return &oauthError{code: code, text: fmt.Sprintf(format, a...), status: http.StatusBadRequest}
}

// within says every scope in want is covered by have.
func within(want, have []string) bool {
	t := Token{Scopes: have}
	for _, s := range want {
		if !t.can(s) {
			return false
		}
	}
	return true
}

// exchangeCode turns an approval's code into its first tokens.
func exchangeCode(code, clientID, redirect, verifier string) (map[string]any, error) {
	p, ok := takeCode(code)
	if !ok {
		return nil, oauthFail("invalid_grant", "the code is not known, was used already, or is older than five minutes.")
	}
	if p.client != clientID {
		return nil, oauthFail("invalid_grant", "the code was given to another client.")
	}
	if redirect != "" && redirect != p.redirect {
		return nil, oauthFail("invalid_grant", "redirect_uri is not the one the code was sent to.")
	}
	sum := sha256.Sum256([]byte(verifier))
	if len(verifier) < 43 || len(verifier) > 128 || subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(p.challenge)) != 1 {
		return nil, oauthFail("invalid_grant", "code_verifier does not match the code_challenge the request began with.")
	}
	now := time.Now()
	var g OAuthGrant
	var access, refresh string
	err := changeOAuth(func(s *oauthStore, tokens *[]Token) error {
		sweepOAuth(s, tokens, now)
		g = OAuthGrant{ID: "app_" + newID(), Client: clientID, Name: freeName(p.name, s, *tokens), Scopes: p.scopes, Created: now}
		access, refresh = issue(&g, tokens, nil, now)
		g.Previous = ""
		s.Grants = append(s.Grants, g)
		return nil
	})
	if err != nil {
		return nil, err
	}
	audit(agentPrefix+g.Name, "oauth.connect", g.ID, strings.Join(g.Scopes, " "))
	return tokenAnswer(access, refresh, g.Scopes), nil
}

// renew trades the renewing token for the next pair. Each one works once;
// one brought back long after it was traded was copied by somebody, and the
// whole approval ends there.
func renew(secret, clientID, scope string) (map[string]any, error) {
	if !strings.HasPrefix(secret, refreshPrefix) {
		return nil, oauthFail("invalid_grant", "the refresh token is not known here.")
	}
	hash := hashToken(secret)
	now := time.Now()
	var access, refresh string
	var scopes []string
	var failure error
	var stolen *OAuthGrant
	err := changeOAuth(func(s *oauthStore, tokens *[]Token) error {
		sweepOAuth(s, tokens, now)
		for i := range s.Grants {
			g := &s.Grants[i]
			current := subtle.ConstantTimeCompare([]byte(g.Refresh), []byte(hash)) == 1
			previous := g.Previous != "" && subtle.ConstantTimeCompare([]byte(g.Previous), []byte(hash)) == 1
			if !current && !previous {
				continue
			}
			if clientID != "" && clientID != g.Client {
				failure = oauthFail("invalid_grant", "the refresh token was given to another client.")
				return nil
			}
			if previous && now.Sub(g.Rotated) > oauthGrace {
				gone, _ := dropGrant(s, tokens, g.ID)
				stolen = &gone
				failure = oauthFail("invalid_grant", "this refresh token was already traded for a newer one; the connection was ended, and the user has to approve it again.")
				return nil
			}
			var narrowed []string
			if scope != "" {
				want, err := cleanScopes(strings.Fields(scope))
				if err != nil || !within(want, g.Scopes) {
					failure = oauthFail("invalid_scope", "the connection was approved for: %s.", strings.Join(g.Scopes, " "))
					return nil
				}
				narrowed = want
			}
			keep := g.Previous
			access, refresh = issue(g, tokens, narrowed, now)
			if previous {
				// The one in between was never received; the one just
				// used stays the one before.
				g.Previous = keep
			}
			scopes = g.Scopes
			if narrowed != nil {
				scopes = narrowed
			}
			return nil
		}
		failure = oauthFail("invalid_grant", "the refresh token is not known here; the user may have disconnected the app.")
		return nil
	})
	if stolen != nil {
		audit(byDaybook, "oauth.rm", stolen.ID, stolen.Name+": a refresh token was used twice")
	}
	if err != nil {
		return nil, err
	}
	if failure != nil {
		return nil, failure
	}
	return tokenAnswer(access, refresh, scopes), nil
}

func tokenAnswer(access, refresh string, scopes []string) map[string]any {
	return map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(oauthAccessLife.Seconds()), "refresh_token": refresh, "scope": strings.Join(scopes, " ")}
}

// revoke ends what a token stands for: the whole approval for a renewing
// token, the one token for the other kind. Unknown ones are not an error.
func revoke(secret string) {
	hash := hashToken(secret)
	var gone *OAuthGrant
	_ = changeOAuth(func(s *oauthStore, tokens *[]Token) error {
		for _, g := range s.Grants {
			if g.Refresh == hash || g.Previous != "" && g.Previous == hash {
				d, _ := dropGrant(s, tokens, g.ID)
				gone = &d
				return nil
			}
		}
		kept := (*tokens)[:0]
		for _, t := range *tokens {
			if t.Grant != "" && t.Hash == hash {
				continue
			}
			kept = append(kept, t)
		}
		*tokens = kept
		return nil
	})
	if gone != nil {
		audit(agentPrefix+gone.Name, "oauth.rm", gone.ID, gone.Name+" disconnected itself")
	}
}

// ---- what a request is told ----

// bearerChallenge is what a request without a usable token is told: that a
// token is wanted, and where a client that signs in by itself can read how.
func bearerChallenge(r *http.Request) string {
	base := strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", "").Replace(requestBase(r, loadConfig()))
	return `Bearer realm="daybook", resource_metadata="` + base + `/.well-known/oauth-protected-resource"`
}

// grantableScopes are the ones a client is told about. admin can be asked
// for by name; it is not offered.
func grantableScopes() []string {
	var out []string
	for _, a := range scopeAreas {
		out = append(out, a[0]+":read", a[0]+":write")
	}
	return out
}

func anyOrigin(w http.ResponseWriter) {
	// No cookie is read on these routes, so any page may call them: a
	// client that runs in a browser has to.
	w.Header().Set("Access-Control-Allow-Origin", "*")
}

func sendOAuthErr(w http.ResponseWriter, err error) {
	if e, ok := err.(*oauthError); ok {
		sendJSON(w, e.status, map[string]any{"error": e.code, "error_description": e.text})
		return
	}
	sendJSON(w, http.StatusInternalServerError, map[string]any{"error": "server_error", "error_description": err.Error()})
}

// speaksChinese picks the language of a page served outside the app.
func speaksChinese(r *http.Request, cfg Config) bool {
	switch cfg.UILanguage {
	case "zh":
		return true
	case "en":
		return false
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Accept-Language"))), "zh")
}

const consentStyle = `:root{color-scheme:light dark}
body{font:16px/1.6 -apple-system,system-ui,sans-serif;max-width:480px;margin:64px auto;padding:0 20px}
h2{font-size:22px;line-height:1.35;margin:0 0 20px}
p{margin:0 0 14px}.dim{opacity:.68;font-size:14px}
.where{word-break:break-all;font:13px/1.5 ui-monospace,SFMono-Regular,Menlo,monospace;opacity:.75}
fieldset{border:0;padding:0;margin:22px 0}legend{padding:0;margin:0 0 8px;font-weight:600}
label{display:flex;gap:10px;align-items:baseline;padding:7px 0}
label.also{margin-top:10px;padding-top:14px;border-top:1px solid color-mix(in srgb,currentColor 16%,transparent)}
.row{display:flex;gap:10px;margin:26px 0 18px}
button{font:inherit;padding:9px 18px;border-radius:8px;border:1px solid color-mix(in srgb,currentColor 28%,transparent);background:none;color:inherit}
button.go{background:#2f6f4f;border-color:#2f6f4f;color:#fff}
#err{color:#c0392b}`

// consentPage is where the user says yes or no. It is the hub's own page,
// shown only to a browser that is signed in, and it cannot be put in a frame.
func consentPage(a authRequest, c OAuthClient, zh bool, nonce string) string {
	say := func(z, e string) string {
		if zh {
			return z
		}
		return e
	}
	esc := html.EscapeString
	back, _ := url.Parse(a.Redirect)
	var b strings.Builder
	b.WriteString(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="referrer" content="no-referrer">`)
	b.WriteString("<title>Daybook</title><style>" + consentStyle + "</style>")
	fmt.Fprintf(&b, "<h2>%s</h2>", esc(say("让「"+c.Name+"」接入这个 Daybook？", "Let “"+c.Name+"” use this Daybook?")))
	if c.Document {
		u, _ := url.Parse(c.ID)
		fmt.Fprintf(&b, "<p>%s</p>", esc(say("它的说明读自 "+u.Hostname()+"，名字是那个网站给的。", "Its description was read from "+u.Hostname()+", and the name is that site's.")))
	} else {
		fmt.Fprintf(&b, "<p>%s</p>", esc(say("这个名字是它自己登记的，Daybook 无法核实。请看下面它要把你带回哪里。", "It gave itself that name, which Daybook cannot check. Look at where it sends you back, below.")))
	}
	switch {
	case back.Scheme == "http":
		fmt.Fprintf(&b, "<p>%s</p>", esc(say("同意后会回到这台设备上正在运行的一个程序：", "Allowing it goes back to a program running on this device:")))
	case back.Scheme == "https":
		fmt.Fprintf(&b, "<p>%s <b>%s</b></p>", esc(say("同意后会回到", "Allowing it goes back to")), esc(back.Hostname()))
	default:
		fmt.Fprintf(&b, "<p>%s</p>", esc(say("同意后会打开这台设备上的一个应用：", "Allowing it opens an app on this device:")))
	}
	fmt.Fprintf(&b, `<p class="where">%s</p>`, esc(a.Redirect))
	choices, picked := grantChoices(a.Scope)
	fmt.Fprintf(&b, "<fieldset><legend>%s</legend>", esc(say("它可以碰什么", "What it may reach")))
	for _, ch := range choices {
		checked := ""
		if ch.Key == picked {
			checked = " checked"
		}
		fmt.Fprintf(&b, `<label><input type="radio" name="choice" value="%s"%s><span>%s</span></label>`, esc(ch.Key), checked, esc(say(ch.ZH, ch.EN)))
	}
	fmt.Fprintf(&b, `<label class="also"><input type="checkbox" id="journal"><span>%s</span></label>`, esc(say(
		"也让它读写我的日记（私人内容，和工作日报分开存放）", "Also let it read and write my journal (private, kept apart from the work reports)")))
	b.WriteString("</fieldset>")
	fmt.Fprintf(&b, `<p class="dim">%s</p>`, esc(say(
		"它不能在你的机器上执行命令。它做的每次改动都会记入审计日志，随时可以在 设置 → Agent 接入 里断开。",
		"It cannot run commands on your machines. Each change it makes is logged, and it can be disconnected at any time under Settings → Agents.")))
	fmt.Fprintf(&b, `<div class="row"><button class="go" id="yes" type="button">%s</button><button id="no" type="button">%s</button></div><p id="err" hidden></p>`,
		esc(say("允许", "Allow")), esc(say("不允许", "Don’t allow")))
	ask, _ := json.Marshal(a)
	fmt.Fprintf(&b, `<script nonce="%s">
(() => {
  const ask = %s, err = document.getElementById('err');
  const send = async approve => {
    err.hidden = true;
    const choice = (document.querySelector('input[name=choice]:checked') || {}).value || '';
    try {
      const r = await fetch('/api/oauth/approve', { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Daybook': '1' }, body: JSON.stringify({ ...ask, choice, approve, journal: document.getElementById('journal').checked }) });
      const d = await r.json();
      if (!r.ok || !d.redirect) throw new Error(d.error || r.status);
      location.href = d.redirect;
    } catch (e) { err.textContent = e.message; err.hidden = false; }
  };
  document.getElementById('yes').onclick = () => send(true);
  document.getElementById('no').onclick = () => send(false);
})();
</script>`, nonce, ask)
	return b.String()
}

func consentHeaders(w http.ResponseWriter, nonce string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'nonce-"+nonce+"'; style-src 'unsafe-inline'; connect-src 'self'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'")
}

func oauthRoutes(mux *hubMux) {
	// Preflights, and the routes they are for.
	public := func(pattern string, h http.HandlerFunc) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.open(pattern, func(w http.ResponseWriter, r *http.Request) {
			anyOrigin(w)
			h(w, r)
		})
		mux.open("OPTIONS "+path, func(w http.ResponseWriter, r *http.Request) {
			anyOrigin(w)
			w.Header().Set("Access-Control-Allow-Methods", method+", OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, MCP-Protocol-Version")
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
		})
	}

	// Where a client that was told 401 reads who can let it in.
	resource := func(w http.ResponseWriter, r *http.Request) {
		base := requestBase(r, loadConfig())
		sendJSON(w, 200, map[string]any{
			"resource": base + "/mcp", "authorization_servers": []string{base}, "scopes_supported": grantableScopes(),
			"bearer_methods_supported": []string{"header"}, "resource_name": "Daybook",
		})
	}
	public("GET /.well-known/oauth-protected-resource", resource)
	public("GET /.well-known/oauth-protected-resource/mcp", resource)
	public("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		base := requestBase(r, loadConfig())
		sendJSON(w, 200, map[string]any{
			"issuer": base, "authorization_endpoint": base + "/oauth/authorize", "token_endpoint": base + "/oauth/token",
			"registration_endpoint": base + "/oauth/register", "revocation_endpoint": base + "/oauth/revoke",
			"response_types_supported": []string{"code"}, "response_modes_supported": []string{"query"},
			"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":               []string{"S256"},
			"token_endpoint_auth_methods_supported":          []string{"none"},
			"revocation_endpoint_auth_methods_supported":     []string{"none"},
			"scopes_supported":                               grantableScopes(),
			"client_id_metadata_document_supported":          true,
			"authorization_response_iss_parameter_supported": true,
		})
	})

	public("POST /oauth/register", func(w http.ResponseWriter, r *http.Request) {
		if !registrationAllowed(time.Now()) {
			w.Header().Set("Retry-After", "600")
			sendJSON(w, http.StatusTooManyRequests, map[string]any{"error": "temporarily_unavailable", "error_description": "too many apps registered in the last hour."})
			return
		}
		var body struct {
			Name      string   `json:"client_name"`
			URI       string   `json:"client_uri"`
			Redirects []string `json:"redirect_uris"`
		}
		r.Body = http.MaxBytesReader(nil, r.Body, 64<<10)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			sendJSON(w, 400, map[string]any{"error": "invalid_client_metadata", "error_description": "the body is not JSON."})
			return
		}
		c, err := registerClient(body.Name, body.URI, body.Redirects)
		if err != nil {
			sendJSON(w, 400, map[string]any{"error": "invalid_redirect_uri", "error_description": err.Error()})
			return
		}
		sendJSON(w, http.StatusCreated, map[string]any{
			"client_id": c.ID, "client_id_issued_at": c.Created.Unix(), "client_name": c.Name, "redirect_uris": c.Redirects,
			"grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none",
		})
	})

	// The approval page. It is one of the hub's own pages: the guard has
	// already seen to it that the browser is the user's, signed in in full.
	mux.HandleFunc("GET /oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		base := requestBase(r, cfg)
		a := authRequestOf(r.URL.Query())
		nonce := randomHex(16)
		consentHeaders(w, nonce)
		zh := speaksChinese(r, cfg)
		c, code, err := a.check(base)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			title, more := "This link cannot be used", "Nothing was allowed. Start again from the app that sent you here."
			if zh {
				title, more = "这个链接不能用", "没有授权任何东西。请回到把你带到这里的那个应用，重新开始。"
			}
			fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Daybook</title><style>%s</style><h2>%s</h2><p>%s</p><p class="dim">%s</p>`,
				consentStyle, html.EscapeString(title), html.EscapeString(err.Error()), html.EscapeString(more))
			return
		}
		if code != "" {
			w.Header().Del("Content-Security-Policy")
			http.Redirect(w, r, answerURL(a.Redirect, base, map[string]string{"error": code, "state": a.State}), http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, consentPage(a, c, zh, nonce))
	})

	// The answer. Like every write of the page it needs the page's header,
	// which no other site can send; a token or a limited session never
	// reaches it, so nothing approves itself.
	mux.HandleFunc("POST /api/oauth/approve", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			authRequest
			Choice  string `json:"choice"`
			Journal bool   `json:"journal"`
			Approve bool   `json:"approve"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		base := requestBase(r, loadConfig())
		c, code, err := body.check(base)
		if err != nil {
			sendErr(w, fail("", "%v.", err))
			return
		}
		switch {
		case code != "":
			sendJSON(w, 200, map[string]any{"ok": true, "redirect": answerURL(body.Redirect, base, map[string]string{"error": code, "state": body.State})})
			return
		case !body.Approve:
			sendJSON(w, 200, map[string]any{"ok": true, "redirect": answerURL(body.Redirect, base, map[string]string{"error": "access_denied", "state": body.State})})
			return
		}
		choices, _ := grantChoices(body.Scope)
		var scopes []string
		for _, ch := range choices {
			if ch.Key == body.Choice {
				scopes = ch.Scopes
			}
		}
		if scopes == nil {
			sendErr(w, usageErr("", "choose what it may reach."))
			return
		}
		scopes = append([]string{}, scopes...)
		if body.Journal && !contains(scopes, "journal:write") {
			scopes = append(scopes, "journal:write")
		}
		sort.Strings(scopes)
		grant := keepCode(pendingCode{client: c.ID, name: c.Name, redirect: body.Redirect, challenge: body.Challenge, scopes: scopes, expires: time.Now().Add(oauthCodeLife)})
		audit(byYou, "oauth.approve", c.ID, c.Name+": "+strings.Join(scopes, " "))
		sendJSON(w, 200, map[string]any{"ok": true, "redirect": answerURL(body.Redirect, base, map[string]string{"code": grant, "state": body.State})})
	})

	public("POST /oauth/token", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(nil, r.Body, 64<<10)
		if err := r.ParseForm(); err != nil {
			sendOAuthErr(w, oauthFail("invalid_request", "the body is not a form."))
			return
		}
		f := r.PostForm
		w.Header().Set("Pragma", "no-cache")
		if !oursResource(f.Get("resource"), requestBase(r, loadConfig())) {
			sendOAuthErr(w, oauthFail("invalid_target", "resource names another server."))
			return
		}
		var res map[string]any
		var err error
		switch f.Get("grant_type") {
		case "authorization_code":
			res, err = exchangeCode(f.Get("code"), f.Get("client_id"), f.Get("redirect_uri"), f.Get("code_verifier"))
		case "refresh_token":
			res, err = renew(f.Get("refresh_token"), f.Get("client_id"), f.Get("scope"))
		default:
			err = oauthFail("unsupported_grant_type", "grant_type is authorization_code or refresh_token.")
		}
		if err != nil {
			sendOAuthErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})

	public("POST /oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(nil, r.Body, 64<<10)
		if err := r.ParseForm(); err == nil && r.PostForm.Get("token") != "" {
			revoke(r.PostForm.Get("token"))
		}
		sendJSON(w, 200, map[string]any{})
	})

	// The page's: the apps that were let in, and taking one out.
	mux.HandleFunc("DELETE /api/apps/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := removeGrant(r.PathValue("id"), byYou); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}
