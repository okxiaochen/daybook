package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// What a client that signs in by itself may rely on, and what it may not do.
// docs/hub.md says the same in words.

const testVerifier = "a-verifier-that-is-long-enough-to-be-allowed-0123456789"

func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func form(pairs ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Set(pairs[i], pairs[i+1])
	}
	return v.Encode()
}

// tokenAsk posts to the token endpoint the way a client anywhere does.
func (s *hub) tokenAsk(pairs ...string) (map[string]any, int) {
	s.t.Helper()
	rec := s.agent("", "POST", "/oauth/token", form(pairs...), "Content-Type", "application/x-www-form-urlencoded")
	return decode(s.t, rec), rec.Code
}

// register introduces a client and returns its id.
func (s *hub) register(name string, redirects ...string) string {
	s.t.Helper()
	rec := s.agent("", "POST", "/oauth/register", map[string]any{"client_name": name, "redirect_uris": redirects})
	id, _ := decode(s.t, rec)["client_id"].(string)
	if rec.Code != 201 || !strings.HasPrefix(id, "cli_") {
		s.t.Fatalf("registering: %d %s", rec.Code, rec.Body)
	}
	return id
}

// approve answers the approval page as the user and returns the code.
func (s *hub) approve(client, redirect, choice, scope string) string {
	s.t.Helper()
	rec := s.page("POST", "/api/oauth/approve", map[string]any{"client_id": client, "redirect_uri": redirect, "state": "st-1", "response_type": "code",
		"code_challenge": challengeOf(testVerifier), "code_challenge_method": "S256", "scope": scope, "choice": choice, "approve": true})
	to, _ := decode(s.t, rec)["redirect"].(string)
	u, err := url.Parse(to)
	if rec.Code != 200 || err != nil || u.Query().Get("code") == "" {
		s.t.Fatalf("approving: %d %s", rec.Code, rec.Body)
	}
	if u.Query().Get("state") != "st-1" || u.Query().Get("iss") != "http://localhost:7788" || !strings.HasPrefix(to, redirect) {
		s.t.Fatalf("the answer goes back with the state and the issuer: %s", to)
	}
	return u.Query().Get("code")
}

func TestOAuthDiscovery(t *testing.T) {
	s := newHub(t)
	// Without a token the endpoint says where to read how to get one.
	rec := s.agent("", "POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "Content-Type", "application/json")
	challenge := rec.Header().Get("WWW-Authenticate")
	if rec.Code != 401 || !strings.Contains(challenge, `resource_metadata="http://hub.example/.well-known/oauth-protected-resource"`) {
		t.Fatalf("the challenge: %d %q", rec.Code, challenge)
	}
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		rec = s.agent("", "GET", path, nil)
		m := decode(t, rec)
		if rec.Code != 200 || m["resource"] != "http://hub.example/mcp" || at(m, "authorization_servers", 0) != "http://hub.example" {
			t.Fatalf("%s: %d %v", path, rec.Code, m)
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s is readable from a browser client", path)
		}
		if strings.Contains(rec.Body.String(), "admin") || strings.Contains(rec.Body.String(), "device") {
			t.Fatalf("%s offers scopes that are named on purpose only: %s", path, rec.Body)
		}
	}
	m := decode(t, s.agent("", "GET", "/.well-known/oauth-authorization-server", nil))
	for key, want := range map[string]string{"issuer": "http://hub.example", "authorization_endpoint": "http://hub.example/oauth/authorize",
		"token_endpoint": "http://hub.example/oauth/token", "registration_endpoint": "http://hub.example/oauth/register"} {
		if m[key] != want {
			t.Errorf("%s = %v, want %s", key, m[key], want)
		}
	}
	if at(m, "code_challenge_methods_supported", 0) != "S256" || m["client_id_metadata_document_supported"] != true || at(m, "token_endpoint_auth_methods_supported", 0) != "none" {
		t.Fatalf("the server's description: %v", m)
	}
	if rec := s.agent("", "OPTIONS", "/oauth/token", nil, "Origin", "https://inspector.example", "Access-Control-Request-Method", "POST"); rec.Code != 204 || rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("a preflight: %d", rec.Code)
	}
	// The public address is the one handed out, whatever name the request came by.
	cfg := loadConfig()
	cfg.PublicURL = "https://daybook.example.com/"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if m := decode(t, s.agent("", "GET", "/.well-known/oauth-authorization-server", nil)); m["issuer"] != "https://daybook.example.com" {
		t.Fatalf("issuer with a public address: %v", m["issuer"])
	}
}

func TestOAuthRedirects(t *testing.T) {
	for _, ok := range []string{"https://claude.ai/api/mcp/auth_callback", "http://localhost:3118/callback", "http://127.0.0.1/cb", "http://[::1]:9/cb", "cursor://anysphere.cursor-mcp/oauth/callback", "com.example.app:/cb"} {
		if err := redirectOK(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "javascript:alert(1)", "JavaScript://x/%0aalert(1)", "data:text/html,<script>1</script>", "http://evil.example/cb", "https:///cb",
		"https://a.example/cb#frag", "https://user:pw@a.example/cb", "file:///etc/passwd", "about:blank", "https://a.example/c b", "//a.example/cb", "/cb", "x:/cb",
		"https://a.example/" + strings.Repeat("a", 400)} {
		if err := redirectOK(bad); err == nil {
			t.Errorf("%q was taken as a redirect address", bad)
		}
	}
	listed := []string{"https://app.example/cb", "http://localhost/callback", "http://127.0.0.1:7000/cb"}
	for given, want := range map[string]bool{
		"https://app.example/cb": true, "https://app.example/cb/": false, "https://app.example/cb?x=1": false, "https://app.example.evil.example/cb": false,
		"http://localhost:51234/callback": true, "http://localhost:51234/other": false, "http://127.0.0.1:1/cb": true, "http://127.0.0.1:1/callback": false,
		"http://localhost.evil.example/callback": false, "https://localhost/callback": false,
	} {
		if got := redirectMatches(listed, given); got != want {
			t.Errorf("%s matches: %v, want %v", given, got, want)
		}
	}
}

func TestOAuthRegistering(t *testing.T) {
	s := newHub(t)
	for _, bad := range [][]string{nil, {"javascript:alert(1)"}, {"http://evil.example/cb"}, {"https://ok.example/cb", "data:text/html,x"}} {
		rec := s.agent("", "POST", "/oauth/register", map[string]any{"client_name": "x", "redirect_uris": bad})
		if rec.Code != 400 || decode(t, rec)["error"] == nil {
			t.Errorf("registering with %v: %d %s", bad, rec.Code, rec.Body)
		}
	}
	id := s.register("  Claude\n<b>bold</b>\u202e  ", "https://claude.ai/api/mcp/auth_callback")
	c, err := clientFor(id)
	if err != nil || c.Name != "Claude <b>bold</b>" || strings.ContainsAny(c.Name, "\n\u202e") {
		t.Fatalf("a registered client: %+v %v", c, err)
	}
	if _, err := clientFor("cli_nobody"); err == nil {
		t.Fatal("an unknown client was found")
	}
	// A client nobody approved is forgotten in time; one in use is kept.
	used := s.register("Used", "https://used.example/cb")
	code := s.approve(used, "https://used.example/cb", "briefs", "")
	if _, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", used, "code_verifier", testVerifier); status != 200 {
		t.Fatal("exchange")
	}
	err = changeOAuth(func(st *oauthStore, tokens *[]Token) error {
		for i := range st.Clients {
			st.Clients[i].Created = time.Now().Add(-oauthUnusedLife - time.Hour)
		}
		sweepOAuth(st, tokens, time.Now())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clientFor(id); err == nil {
		t.Fatal("a client nobody approved was kept for good")
	}
	if _, err := clientFor(used); err != nil {
		t.Fatal("a client in use was forgotten")
	}
}

func TestOAuthApproval(t *testing.T) {
	s := newHub(t)
	const back = "https://claude.ai/api/mcp/auth_callback"
	id := s.register(`Claude<script>alert(1)</script>`, back)
	ask := func(pairs ...string) string {
		all := map[string]string{"client_id": id, "redirect_uri": back, "response_type": "code", "state": "st-1", "code_challenge": challengeOf(testVerifier), "code_challenge_method": "S256"}
		for i := 0; i+1 < len(pairs); i += 2 {
			if pairs[i+1] == "" {
				delete(all, pairs[i])
			} else {
				all[pairs[i]] = pairs[i+1]
			}
		}
		v := url.Values{}
		for k, val := range all {
			v.Set(k, val)
		}
		return "/oauth/authorize?" + v.Encode()
	}
	// The page: the user's own, never in a frame, and nothing a client wrote runs on it.
	rec := s.page("GET", ask(), nil)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "claude.ai") || !strings.Contains(body, "/api/oauth/approve") {
		t.Fatalf("the approval page: %d %s", rec.Code, body)
	}
	if strings.Contains(body, "<script>alert(1)") || !strings.Contains(body, "Claude&lt;script&gt;") {
		t.Fatal("a client's name is shown as text")
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if rec.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "script-src 'nonce-") || strings.Contains(csp, "unsafe-inline' 'nonce") {
		t.Fatalf("the approval page can be framed or scripted: %q", csp)
	}
	// Somebody who is not signed in gets the locked page, not the question.
	if rec := s.agent("", "GET", ask(), nil); rec.Code != 401 || strings.Contains(rec.Body.String(), "/api/oauth/approve") {
		t.Fatalf("the approval page without signing in: %d", rec.Code)
	}
	tok := s.token("an-agent", "all", "admin:write")
	if rec := s.agent(tok, "GET", ask(), nil); rec.Code != 403 {
		t.Fatalf("a token opened the approval page: %d", rec.Code)
	}
	// A wrong client or address is told to the user and sent nowhere.
	for _, wrong := range []string{ask("redirect_uri", "https://evil.example/cb"), ask("redirect_uri", ""), ask("client_id", "cli_nobody"), ask("client_id", ""),
		ask("redirect_uri", "javascript:alert(1)")} {
		rec := s.page("GET", wrong, nil)
		if rec.Code != 400 || rec.Header().Get("Location") != "" || strings.Contains(rec.Body.String(), "/api/oauth/approve") {
			t.Errorf("%s: %d, Location %q", wrong, rec.Code, rec.Header().Get("Location"))
		}
	}
	// Anything else wrong goes back to the client as an error, with its state.
	for wrong, want := range map[string]string{ask("code_challenge", ""): "invalid_request", ask("code_challenge_method", "plain"): "invalid_request",
		ask("response_type", "token"): "unsupported_response_type", ask("resource", "https://other.example/mcp"): "invalid_target"} {
		rec := s.page("GET", wrong, nil)
		u, _ := url.Parse(rec.Header().Get("Location"))
		if rec.Code != 302 || u.Query().Get("error") != want || u.Query().Get("state") != "st-1" || u.Host != "claude.ai" || u.Query().Get("code") != "" {
			t.Errorf("%s: %d %s, want %s", wrong, rec.Code, rec.Header().Get("Location"), want)
		}
	}
	if rec := s.page("GET", ask("resource", "http://localhost:7788/mcp"), nil); rec.Code != 200 {
		t.Fatalf("naming this hub as the resource: %d", rec.Code)
	}

	// The answer is the page's alone.
	answer := map[string]any{"client_id": id, "redirect_uri": back, "state": "st-1", "response_type": "code", "code_challenge": challengeOf(testVerifier),
		"code_challenge_method": "S256", "choice": "briefs", "approve": true}
	if rec := s.agent(tok, "POST", "/api/oauth/approve", answer, "X-Daybook", "1"); rec.Code != 403 {
		t.Fatalf("a token approved an app: %d %s", rec.Code, rec.Body)
	}
	if rec := s.agent("", "POST", "/api/oauth/approve", answer, "X-Daybook", "1"); rec.Code != 401 {
		t.Fatalf("an app was approved without signing in: %d", rec.Code)
	}
	// Another site's form cannot send the page's header.
	req := httptest.NewRequest("POST", "/api/oauth/approve", reqBody(t, answer))
	req.Host, req.RemoteAddr = "localhost:7788", "127.0.0.1:1"
	raw := httptest.NewRecorder()
	s.h.ServeHTTP(raw, req)
	if raw.Code != 403 {
		t.Fatalf("an approval without the page's header: %d", raw.Code)
	}
	// It is checked again when answered: the address cannot be swapped then.
	swapped := map[string]any{}
	for k, v := range answer {
		swapped[k] = v
	}
	swapped["redirect_uri"] = "https://evil.example/cb"
	if rec := s.page("POST", "/api/oauth/approve", swapped); rec.Code == 200 {
		t.Fatalf("an approval was sent to an address the client never listed: %s", rec.Body)
	}
	swapped["redirect_uri"], swapped["choice"] = back, "everything"
	if rec := s.page("POST", "/api/oauth/approve", swapped); rec.Code == 200 {
		t.Fatal("an approval without a choice of what to reach")
	}
	// No.
	answer["approve"] = false
	rec = s.page("POST", "/api/oauth/approve", answer)
	to, _ := url.Parse(fmt.Sprint(decode(t, rec)["redirect"]))
	if rec.Code != 200 || to.Query().Get("error") != "access_denied" || to.Query().Get("code") != "" || to.Query().Get("state") != "st-1" {
		t.Fatalf("refusing: %d %s", rec.Code, rec.Body)
	}
	if len(loadOAuth().Grants) != 0 {
		t.Fatal("nothing was approved yet")
	}

	// What is offered: a client's own list first, when it is not one of ours.
	list, picked := grantChoices("")
	if picked != "work" || len(list) != 5 {
		t.Fatalf("choices with nothing asked: %s %d", picked, len(list))
	}
	if _, picked := grantChoices("briefs:write"); picked != "briefs" {
		t.Fatalf("asking for briefs: %s", picked)
	}
	if list, picked := grantChoices("briefs:read state:read"); picked != "asked" || strings.Join(list[0].Scopes, " ") != "briefs:read state:read" {
		t.Fatalf("asking for less: %s %v", picked, list[0])
	}
	if _, picked := grantChoices("nonsense device:write"); picked != "work" {
		t.Fatalf("asking for what is not there: %s", picked)
	}
	if list, picked := grantChoices("device:write"); picked != "work" || len(list) != 5 {
		t.Fatal("a collector's scope is never offered to an app")
	}
	// The journal is never ticked on the user's behalf: asked for with other
	// things, those are what is offered; asked for alone, it is its own line.
	if _, picked := grantChoices("briefs:write journal:write"); picked != "briefs" {
		t.Fatalf("asking for briefs and the journal: %s", picked)
	}
	if list, picked := grantChoices("briefs:read state:read journal:read"); picked != "asked" || strings.Join(list[0].Scopes, " ") != "briefs:read state:read" {
		t.Fatalf("asking for less, and the journal: %s %v", picked, list[0])
	}
	if _, picked := grantChoices("journal:write"); picked != "journal" {
		t.Fatalf("asking for the journal alone: %s", picked)
	}
	for _, c := range list {
		if c.Key != "journal" && (contains(c.Scopes, "journal:write") || contains(c.Scopes, "journal:read")) {
			t.Fatalf("%s holds the journal without saying so", c.Key)
		}
	}
	for _, sc := range grantableScopes() {
		if strings.HasPrefix(sc, "journal") {
			t.Fatal("the journal is advertised to every client")
		}
	}
	// It is given only by the box the user ticks.
	app := s.register("Claude", "https://claude.example/cb")
	scopesOf := func(journal bool) string {
		rec := s.page("POST", "/api/oauth/approve", map[string]any{"client_id": app, "redirect_uri": "https://claude.example/cb", "state": "st-1", "response_type": "code",
			"code_challenge": challengeOf(testVerifier), "code_challenge_method": "S256", "scope": "briefs:write journal:write", "choice": "briefs", "journal": journal, "approve": true})
		to, _ := url.Parse(fmt.Sprint(decode(t, rec)["redirect"]))
		res, status := s.tokenAsk("grant_type", "authorization_code", "code", to.Query().Get("code"), "client_id", app, "code_verifier", testVerifier, "redirect_uri", "https://claude.example/cb")
		if status != 200 {
			t.Fatalf("trading the code: %d %v", status, res)
		}
		return fmt.Sprint(res["scope"])
	}
	if got := scopesOf(false); got != "briefs:write" {
		t.Fatalf("without the box: %q", got)
	}
	if got := scopesOf(true); got != "briefs:write journal:write" {
		t.Fatalf("with the box: %q", got)
	}
}

func TestOAuthTokens(t *testing.T) {
	s := newHub(t)
	const back = "http://localhost:3118/callback"
	id := s.register("Claude Code", "http://localhost/callback")

	// The verifier is what proves the one asking began the request.
	code := s.approve(id, back, "briefs", "")
	if res, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", "another-verifier-that-is-long-enough-but-not-the-one"); status != 400 || res["error"] != "invalid_grant" {
		t.Fatalf("a wrong verifier: %d %v", status, res)
	}
	if _, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", testVerifier); status != 400 {
		t.Fatal("a code that was tried once is spent")
	}
	other := s.register("Other", "https://other.example/cb")
	code = s.approve(id, back, "briefs", "")
	if _, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", other, "code_verifier", testVerifier); status != 400 {
		t.Fatal("a code was traded by another client")
	}
	code = s.approve(id, back, "briefs", "")
	if _, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", testVerifier, "redirect_uri", "http://localhost:1/other"); status != 400 {
		t.Fatal("a code was traded with another redirect address")
	}
	code = s.approve(id, back, "briefs", "")
	if res, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", testVerifier, "resource", "https://other.example/mcp"); status != 400 || res["error"] != "invalid_target" {
		t.Fatalf("a token for another server: %d %v", status, res)
	}
	if res, status := s.tokenAsk("grant_type", "password", "username", "x"); status != 400 || res["error"] != "unsupported_grant_type" {
		t.Fatalf("another grant type: %d %v", status, res)
	}
	if len(loadOAuth().Grants) != 0 {
		t.Fatal("nothing was handed out yet")
	}

	// The real thing.
	code = s.approve(id, back, "briefs", "")
	res, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", testVerifier, "redirect_uri", back, "resource", "http://hub.example/mcp")
	access, _ := res["access_token"].(string)
	refresh, _ := res["refresh_token"].(string)
	if status != 200 || !strings.HasPrefix(access, tokenPrefix) || !strings.HasPrefix(refresh, refreshPrefix) || res["token_type"] != "Bearer" || res["expires_in"] != float64(3600) || res["scope"] != "briefs:write" {
		t.Fatalf("the tokens: %d %v", status, res)
	}
	if _, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", testVerifier); status != 400 {
		t.Fatal("a code worked twice")
	}
	for _, path := range []string{tokensPath(), oauthPath()} {
		kept, _ := os.ReadFile(path)
		if strings.Contains(string(kept), access) || strings.Contains(string(kept), refresh) {
			t.Fatalf("%s keeps a secret itself, not its hash", path)
		}
	}
	// It is a token like any other, held to what was approved.
	list, _ := s.rpc(access, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, "MCP-Protocol-Version", "2025-06-18")
	if names := toolNames(list); !strings.Contains(names, "create_brief") || strings.Contains(names, "claim_state") || strings.Contains(names, "add_note") {
		t.Fatalf("tools for an app approved for briefs: %s", names)
	}
	made, isErr := s.call(access, "create_brief", map[string]any{"title": "Filed by an app", "checklist": []string{"one thing"}})
	if isErr || at(made, "brief", "source_agent") != "Claude Code" {
		t.Fatalf("an app files a brief: %v", made)
	}
	if rec := s.agent(access, "GET", "/api/state", nil); rec.Code != 403 {
		t.Fatalf("an app reached past what was approved: %d", rec.Code)
	}
	if rec := s.agent(access, "GET", "/api/tokens", nil); rec.Code != 403 {
		t.Fatalf("an app listed the tokens: %d", rec.Code)
	}
	if rec := s.agent(refresh, "GET", "/api/briefs", nil); rec.Code != 401 {
		t.Fatalf("the renewing token was taken as a token: %d", rec.Code)
	}
	var credited, connected bool
	for _, e := range recentAudit(50) {
		credited = credited || e.Actor == "agent:Claude Code" && e.Action == "brief.created"
		connected = connected || e.Action == "oauth.connect" && e.Actor == "agent:Claude Code"
	}
	if !credited || !connected {
		t.Fatalf("what an app does is logged under its name: %+v", recentAudit(50))
	}
	// The page lists it as an app, not among the tokens.
	shown := decode(t, s.page("GET", "/api/tokens", nil))
	if at(shown, "apps", 0, "name") != "Claude Code" || at(shown, "apps", 0, "scopes", 0) != "briefs:write" {
		t.Fatalf("connected apps: %v", shown["apps"])
	}
	for _, tk := range shown["tokens"].([]any) {
		if at(tk, "name") == "Claude Code" {
			t.Fatal("an app's hourly token is listed as a token")
		}
	}

	// Renewing: a new pair each time, and less can be asked for but not more.
	if res, status := s.tokenAsk("grant_type", "refresh_token", "refresh_token", refresh, "client_id", id, "scope", "briefs:write state:write"); status != 400 || res["error"] != "invalid_scope" {
		t.Fatalf("renewing for more: %d %v", status, res)
	}
	if res, status := s.tokenAsk("grant_type", "refresh_token", "refresh_token", refresh, "client_id", other); status != 400 || res["error"] != "invalid_grant" {
		t.Fatalf("renewing by another client: %d %v", status, res)
	}
	res, status = s.tokenAsk("grant_type", "refresh_token", "refresh_token", refresh, "client_id", id, "scope", "briefs:read")
	narrow, _ := res["access_token"].(string)
	second, _ := res["refresh_token"].(string)
	if status != 200 || res["scope"] != "briefs:read" || second == refresh || narrow == access {
		t.Fatalf("renewing for less: %d %v", status, res)
	}
	if rec := s.agent(narrow, "GET", "/api/briefs", nil); rec.Code != 200 {
		t.Fatalf("the narrower token reads: %d", rec.Code)
	}
	if rec := s.agent(narrow, "POST", "/api/briefs", map[string]any{"title": "x"}); rec.Code != 403 {
		t.Fatalf("the narrower token wrote: %d", rec.Code)
	}
	if rec := s.agent(access, "GET", "/api/briefs", nil); rec.Code != 200 {
		t.Fatal("the token before lasts its hour")
	}
	// The one before still works for a moment, for an answer lost on the way.
	res, status = s.tokenAsk("grant_type", "refresh_token", "refresh_token", refresh)
	third, _ := res["refresh_token"].(string)
	if status != 200 || res["scope"] != "briefs:write" || third == "" {
		t.Fatalf("the renewing token before, right away: %d %v", status, res)
	}
	if _, status := s.tokenAsk("grant_type", "refresh_token", "refresh_token", second); status != 400 {
		t.Fatal("the pair that was never received still worked")
	}
	if len(loadOAuth().Grants) != 1 {
		t.Fatal("the connection is still there")
	}
	// Long after, it was copied by somebody: the connection ends.
	if err := changeOAuth(func(st *oauthStore, _ *[]Token) error {
		st.Grants[0].Rotated = time.Now().Add(-oauthGrace - time.Minute)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if res, status := s.tokenAsk("grant_type", "refresh_token", "refresh_token", refresh); status != 400 || res["error"] != "invalid_grant" {
		t.Fatalf("a renewing token used long after it was traded: %d %v", status, res)
	}
	if len(loadOAuth().Grants) != 0 {
		t.Fatal("a copied renewing token left the connection open")
	}
	for _, dead := range []string{access, narrow} {
		rec := s.agent(dead, "GET", "/api/briefs", nil)
		if rec.Code != 401 || !strings.Contains(rec.Header().Get("WWW-Authenticate"), "resource_metadata=") {
			t.Fatalf("a token of an ended connection: %d", rec.Code)
		}
	}
	if _, status := s.tokenAsk("grant_type", "refresh_token", "refresh_token", third); status != 400 {
		t.Fatal("the newest renewing token of an ended connection worked")
	}

	// Two connections of one client stand side by side, each under its own name.
	pair := func() (string, string) {
		code := s.approve(id, back, "work", "")
		res, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", testVerifier)
		if status != 200 {
			t.Fatalf("exchange: %v", res)
		}
		return res["access_token"].(string), res["refresh_token"].(string)
	}
	a1, r1 := pair()
	a2, r2 := pair()
	grants := loadOAuth().Grants
	if len(grants) != 2 || grants[0].Name != "Claude Code" || grants[1].Name != "Claude Code 2" {
		t.Fatalf("two connections: %+v", grants)
	}
	// The app disconnects itself.
	if rec := s.agent("", "POST", "/oauth/revoke", form("token", r1), "Content-Type", "application/x-www-form-urlencoded"); rec.Code != 200 {
		t.Fatalf("revoking: %d", rec.Code)
	}
	if rec := s.agent(a1, "GET", "/api/briefs", nil); rec.Code != 401 {
		t.Fatal("a token outlived its connection")
	}
	if rec := s.agent("", "POST", "/oauth/revoke", form("token", "dbr_unknown"), "Content-Type", "application/x-www-form-urlencoded"); rec.Code != 200 {
		t.Fatal("revoking an unknown token is not an error")
	}
	// The user disconnects the other, which a token cannot do.
	if rec := s.agent(a2, "DELETE", "/api/apps/"+grants[1].ID, nil); rec.Code != 403 {
		t.Fatalf("an app disconnected an app: %d", rec.Code)
	}
	if rec := s.page("DELETE", "/api/apps/"+grants[1].ID, nil); rec.Code != 200 {
		t.Fatalf("disconnecting: %d %s", rec.Code, rec.Body)
	}
	if rec := s.agent(a2, "GET", "/api/briefs", nil); rec.Code != 401 {
		t.Fatal("a disconnected app still reads")
	}
	if _, status := s.tokenAsk("grant_type", "refresh_token", "refresh_token", r2); status != 400 {
		t.Fatal("a disconnected app renewed")
	}
	if rec := s.page("DELETE", "/api/apps/app_nothing", nil); rec.Code == 200 {
		t.Fatal("disconnecting what is not there")
	}

	// An hour is an hour, and an idle connection is dropped in time.
	a3, r3 := pair()
	if err := changeOAuth(func(_ *oauthStore, tokens *[]Token) error {
		for i := range *tokens {
			if (*tokens)[i].Grant != "" {
				(*tokens)[i].Expires = time.Now().Add(-time.Minute)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rec := s.agent(a3, "GET", "/api/briefs", nil); rec.Code != 401 {
		t.Fatalf("a token past its hour: %d", rec.Code)
	}
	res, status = s.tokenAsk("grant_type", "refresh_token", "refresh_token", r3)
	if status != 200 {
		t.Fatalf("renewing after the hour: %v", res)
	}
	for _, tk := range loadTokens() {
		if tk.Grant != "" && time.Now().After(tk.Expires) {
			t.Fatal("tokens past their hour pile up")
		}
	}
	if err := changeOAuth(func(st *oauthStore, _ *[]Token) error {
		st.Grants[0].LastUsed = time.Now().Add(-oauthIdleLife - time.Hour)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, status := s.tokenAsk("grant_type", "refresh_token", "refresh_token", res["refresh_token"].(string)); status != 400 {
		t.Fatal("a connection idle for months renewed")
	}
	// A token made by hand is none of this, and is not swept with it.
	hand := s.token("by-hand", "briefs:read")
	if _, err := removeGrant("by-hand", byYou); err == nil {
		t.Fatal("a token made by hand was disconnected as an app")
	}
	if rec := s.agent("", "POST", "/oauth/revoke", form("token", hand), "Content-Type", "application/x-www-form-urlencoded"); rec.Code != 200 {
		t.Fatal("revoke")
	}
	if rec := s.agent(hand, "GET", "/api/briefs", nil); rec.Code != 200 {
		t.Fatal("anybody could revoke a token made by hand")
	}
}

func TestOAuthClientDocuments(t *testing.T) {
	s := newHub(t)
	const id = "https://client.example/oauth/client.json"
	asked := 0
	docs := map[string]string{
		id:                                 `{"client_id":"https://client.example/oauth/client.json","client_name":"Example App","redirect_uris":["https://client.example/cb"]}`,
		"https://liar.example/client.json": `{"client_id":"https://client.example/oauth/client.json","client_name":"Example App","redirect_uris":["https://liar.example/cb"]}`,
		"https://bad.example/client.json":  `{"client_id":"https://bad.example/client.json","client_name":"Bad","redirect_uris":["javascript:alert(1)"]}`,
		"https://html.example/client.json": `<html>not json</html>`,
	}
	old := fetchClientDoc
	t.Cleanup(func() { fetchClientDoc = old; clientDocs.Clear() })
	fetchClientDoc = func(address string) ([]byte, error) {
		asked++
		if d, ok := docs[address]; ok {
			return []byte(d), nil
		}
		return nil, fmt.Errorf("not found")
	}
	link := func(client, back string) string {
		return "/oauth/authorize?" + form("client_id", client, "redirect_uri", back, "response_type", "code", "state", "st-1", "code_challenge", challengeOf(testVerifier), "code_challenge_method", "S256")
	}
	rec := s.page("GET", link(id, "https://client.example/cb"), nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Example App") || !strings.Contains(rec.Body.String(), "client.example") {
		t.Fatalf("a client that describes itself: %d %s", rec.Code, rec.Body)
	}
	if s.page("GET", link(id, "https://client.example/cb"), nil); asked != 1 {
		t.Fatalf("the description is read once an hour, not %d times", asked)
	}
	if rec := s.page("GET", link(id, "https://elsewhere.example/cb"), nil); rec.Code != 400 {
		t.Fatalf("an address the description does not list: %d", rec.Code)
	}
	for _, wrong := range []string{"https://liar.example/client.json", "https://bad.example/client.json", "https://html.example/client.json", "https://gone.example/client.json"} {
		if rec := s.page("GET", link(wrong, "https://liar.example/cb"), nil); rec.Code != 400 || strings.Contains(rec.Body.String(), "/api/oauth/approve") {
			t.Errorf("%s: %d", wrong, rec.Code)
		}
	}
	// Addresses that are never read at all.
	before := asked
	for _, never := range []string{"https://client.example", "https://client.example/", "https://user:pw@client.example/c.json", "https://client.example/{env:SECRET}/c.json",
		"https://client.example/a/../c.json", "https://client.example/c.json#x", "https://client.example/" + strings.Repeat("a", 400)} {
		if _, err := clientFor(never); err == nil {
			t.Errorf("%s was taken as a client", never)
		}
	}
	if asked != before {
		t.Fatal("an address that cannot be a client id was fetched")
	}
	// From there on it is a connection like any other.
	code := s.approve(id, "https://client.example/cb", "briefs", "")
	res, status := s.tokenAsk("grant_type", "authorization_code", "code", code, "client_id", id, "code_verifier", testVerifier)
	if status != 200 || loadOAuth().Grants[0].Name != "Example App" || len(loadOAuth().Clients) != 0 {
		t.Fatalf("a described client connects and is not kept as a registration: %d %v", status, res)
	}
	// The real reader never goes inside a private network.
	fetchClientDoc = old
	inside := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("an inside address was read") }))
	defer inside.Close()
	if _, err := fetchClientDoc(strings.Replace(inside.URL, "http://", "https://", 1) + "/c.json"); err == nil {
		t.Fatal("a description was read from this machine")
	}
	if _, err := fetchClientDoc("https://169.254.169.254/latest/meta-data"); err == nil {
		t.Fatal("a description was read from a link-local address")
	}
}

func TestOAuthSignInComesBack(t *testing.T) {
	// The locked page keeps an app's request through signing in.
	if !strings.Contains(lockedPage, "/oauth/authorize") || !strings.Contains(passkeyButton, "/oauth/authorize") {
		t.Fatal("signing in loses the request of an app waiting to be approved")
	}
	cfg := sandbox(t)
	cfg.Listen, cfg.PublicURL = "public", "https://daybook.example.com"
	ensureToken(&cfg)
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	s := &hub{t: t, h: newServer(7788)}
	c, err := registerClient("Claude", "", []string{"https://claude.ai/api/mcp/auth_callback"})
	if err != nil {
		t.Fatal(err)
	}
	link := "/oauth/authorize?" + form("client_id", c.ID, "redirect_uri", c.Redirects[0], "response_type", "code", "state", "s", "code_challenge", challengeOf(testVerifier), "code_challenge_method", "S256")
	ask := func(method, path string, cookie *http.Cookie, body any) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, reqBody(t, body))
		req.Host, req.RemoteAddr = "daybook.example.com", "127.0.0.1:1"
		req.Header.Set("X-Forwarded-Proto", "https")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if method != "GET" {
			req.Header.Set("X-Daybook", "1")
		}
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, req)
		return rec
	}
	if rec := ask("GET", link, nil, nil); rec.Code != 401 || strings.Contains(rec.Body.String(), "/api/oauth/approve") {
		t.Fatalf("public: the approval page without signing in: %d", rec.Code)
	}
	// The access link, given on the locked page, comes back to the request.
	rec := ask("GET", link+"&code="+cfg.AccessToken, nil, nil)
	var in *http.Cookie
	for _, ck := range rec.Result().Cookies() {
		if ck.Value != "" {
			in = ck
		}
	}
	to, _ := url.Parse(rec.Header().Get("Location"))
	if rec.Code != 302 || in == nil || to.Path != "/oauth/authorize" || to.Query().Get("client_id") != c.ID || to.Query().Get("code") != "" {
		t.Fatalf("signing in on the way: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	rec = ask("GET", link, in, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "/api/oauth/approve") {
		t.Fatalf("the approval page once signed in: %d", rec.Code)
	}
	// A browser that was only invited to read cannot let an app in.
	code, err := newInvite("work laptop", limitedScopes, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	var guest *http.Cookie
	for _, ck := range ask("GET", "/?invite="+code, nil, nil).Result().Cookies() {
		if ck.Name == sessionCookie {
			guest = ck
		}
	}
	if guest == nil {
		t.Fatal("no guest session")
	}
	if rec := ask("GET", link, guest, nil); rec.Code != 403 {
		t.Fatalf("a guest opened the approval page: %d", rec.Code)
	}
	answer := map[string]any{"client_id": c.ID, "redirect_uri": c.Redirects[0], "state": "s", "response_type": "code", "code_challenge": challengeOf(testVerifier),
		"code_challenge_method": "S256", "choice": "all", "approve": true}
	if rec := ask("POST", "/api/oauth/approve", guest, answer); rec.Code != 403 {
		t.Fatalf("a guest approved an app: %d %s", rec.Code, rec.Body)
	}
	rec = ask("POST", "/api/oauth/approve", in, answer)
	back, _ := url.Parse(fmt.Sprint(decode(t, rec)["redirect"]))
	if rec.Code != 200 || back.Query().Get("iss") != "https://daybook.example.com" || back.Query().Get("code") == "" {
		t.Fatalf("the user approved: %d %s", rec.Code, rec.Body)
	}
}
