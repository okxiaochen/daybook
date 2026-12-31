package main

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A hub that left the desk it was installed on is reached by people who are
// not sitting at it. Three things let a browser in besides the access link:
//
//   - a session: a device that signed in with a passkey. It is the user, with
//     everything the page can do, until it is signed out.
//   - an invitation: a link that makes a limited session, which may only
//     read what its scopes name (the briefs and the boards, for a computer
//     that should not show the journal).
//   - a passkey: how a session is made without carrying a link around.
//
// With listen set to public nothing is trusted for where it comes from: a
// reverse proxy on the same machine makes every visitor look local.

const sessionCookie = "daybook_session"

// WebSession is one browser that was let in.
type WebSession struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"` // what it said it was: "Safari on iPhone"
	Hash     string    `json:"hash"`
	Via      string    `json:"via"` // passkey or invite
	Scopes   []string  `json:"scopes,omitempty"`
	Area     string    `json:"area,omitempty"` // a guest held to one side (see sides.go)
	Created  time.Time `json:"created_at"`
	LastSeen time.Time `json:"last_seen_at,omitzero"`
}

// limited reports whether the session may only read what its scopes name.
func (s WebSession) limited() bool { return len(s.Scopes) > 0 }

func (s WebSession) public() map[string]any {
	m := map[string]any{"id": s.ID, "name": s.Name, "via": s.Via, "limited": s.limited(), "created_at": s.Created}
	if s.limited() {
		m["scopes"] = s.Scopes
	}
	if s.Area != "" {
		m["area"] = s.Area
	}
	if !s.LastSeen.IsZero() {
		m["last_seen_at"] = s.LastSeen
	}
	return m
}

// Invite is a link that makes a limited session, once.
type Invite struct {
	Hash    string    `json:"hash"`
	Name    string    `json:"name"`
	Scopes  []string  `json:"scopes"`
	Area    string    `json:"area,omitempty"`
	Expires time.Time `json:"expires_at"`
}

// Passkey is a public key a device proved it holds the other half of.
type Passkey struct {
	ID       string    `json:"id"` // the credential id, base64url
	Name     string    `json:"name"`
	Key      string    `json:"key"`   // SubjectPublicKeyInfo, base64
	RPID     string    `json:"rp_id"` // the host name it was made for
	Count    uint32    `json:"sign_count"`
	Created  time.Time `json:"created_at"`
	LastUsed time.Time `json:"last_used_at,omitzero"`
}

// accessStore is everything in access.json.
type accessStore struct {
	UserID   string       `json:"user_id"` // what passkeys are filed under on the device
	Sessions []WebSession `json:"sessions"`
	Invites  []Invite     `json:"invites"`
	Passkeys []Passkey    `json:"passkeys"`
}

func accessPath() string { return filepath.Join(homeDir(), "access.json") }

func loadAccess() accessStore {
	var s accessStore
	readJSONFile(accessPath(), &s)
	return s
}

// changeAccess reads, changes and writes access.json under the hub lock.
func changeAccess(change func(*accessStore) error) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	s := loadAccess()
	if err := change(&s); err != nil {
		return err
	}
	return writeJSON(accessPath(), s)
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// limitedScopes is what an invitation gives by default: reading the briefs
// and the boards, nothing of the journal, no writing.
var limitedScopes = []string{"boards:read", "briefs:read", "metrics:read", "state:read"}

// newSession makes a session and returns the secret for its cookie.
func newSession(name, via string, scopes []string) (WebSession, string, error) {
	return newSessionOn(name, via, scopes, "")
}

func newSessionOn(name, via string, scopes []string, area string) (WebSession, string, error) {
	secret := randomHex(32)
	s := WebSession{ID: "ses_" + newID(), Name: cut(strings.TrimSpace(name), 80), Hash: hashToken(secret), Via: via, Scopes: scopes, Area: area, Created: time.Now()}
	if s.Name == "" {
		s.Name = "a browser"
	}
	err := changeAccess(func(a *accessStore) error {
		a.Sessions = append(a.Sessions, s)
		return nil
	})
	if err == nil {
		audit(byYou, "session.add", s.ID, s.Name+" ("+via+")")
	}
	return s, secret, err
}

var sessionSeen sync.Map // id -> when LastSeen was last written

// sessionOf is the session a request's cookie belongs to.
func sessionOf(r *http.Request) (WebSession, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil || len(c.Value) < 32 {
		return WebSession{}, false
	}
	hash := hashToken(c.Value)
	for _, s := range loadAccess().Sessions {
		if subtle.ConstantTimeCompare([]byte(s.Hash), []byte(hash)) != 1 {
			continue
		}
		// Written at most every ten minutes: a page load makes many requests.
		now := time.Now()
		if last, ok := sessionSeen.Load(s.ID); !ok || now.Sub(last.(time.Time)) > 10*time.Minute {
			sessionSeen.Store(s.ID, now)
			_ = changeAccess(func(a *accessStore) error {
				for i := range a.Sessions {
					if a.Sessions[i].ID == s.ID {
						a.Sessions[i].LastSeen = now
					}
				}
				return nil
			})
		}
		return s, true
	}
	return WebSession{}, false
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, secret string) {
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") || strings.HasPrefix(requestBase(r, loadConfig()), "https://") && sameHost(r)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: secret, Path: "/", HttpOnly: true, Secure: secure,
		SameSite: http.SameSiteLaxMode, MaxAge: 400 * 24 * 3600})
}

// sameHost says the request came by the public address itself, where a
// cookie can be held to HTTPS without locking out the same browser on the
// local network.
func sameHost(r *http.Request) bool {
	u, err := url.Parse(strings.TrimSpace(loadConfig().PublicURL))
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// removeSession signs a browser out, by the session's id.
func removeSession(id string) error {
	return changeAccess(func(a *accessStore) error {
		for i, s := range a.Sessions {
			if s.ID == id {
				a.Sessions = append(a.Sessions[:i], a.Sessions[i+1:]...)
				audit(byYou, "session.rm", s.ID, s.Name)
				return nil
			}
		}
		return fail("daybook access", "there is no session %q.", id)
	})
}

// newInvite makes a link code for a limited session, good for some days.
func newInvite(name string, scopes []string, days int, area string) (string, error) {
	scopes, err := cleanScopes(scopes)
	if err != nil {
		return "", err
	}
	if area, err = cleanArea(area); err != nil {
		return "", err
	}
	for _, s := range scopes {
		if strings.HasSuffix(s, ":write") {
			return "", usageErr("", "an invitation only reads: %s is not for a browser that is not yours.", s)
		}
	}
	if days < 1 || days > 30 {
		days = 2
	}
	code := randomHex(20)
	err = changeAccess(func(a *accessStore) error {
		kept := a.Invites[:0]
		for _, i := range a.Invites {
			if time.Now().Before(i.Expires) {
				kept = append(kept, i)
			}
		}
		a.Invites = append(kept, Invite{Hash: hashToken(code), Name: cut(strings.TrimSpace(name), 80), Scopes: scopes, Area: area, Expires: time.Now().AddDate(0, 0, days)})
		return nil
	})
	return code, err
}

// redeemInvite turns a link code into a session. A code works once.
func redeemInvite(code, agent string) (string, bool) {
	hash := hashToken(code)
	var found *Invite
	_ = changeAccess(func(a *accessStore) error {
		for i, inv := range a.Invites {
			if subtle.ConstantTimeCompare([]byte(inv.Hash), []byte(hash)) == 1 && time.Now().Before(inv.Expires) {
				found = &inv
				a.Invites = append(a.Invites[:i], a.Invites[i+1:]...)
				break
			}
		}
		return nil
	})
	if found == nil {
		return "", false
	}
	name := found.Name
	if name == "" {
		name = browserName(agent)
	}
	_, secret, err := newSessionOn(name, "invite", found.Scopes, found.Area)
	return secret, err == nil
}

// browserName makes "Safari on iPhone" out of a User-Agent, roughly.
func browserName(agent string) string {
	pick := func(names ...string) string {
		for i := 0; i+1 < len(names); i += 2 {
			if strings.Contains(agent, names[i]) {
				return names[i+1]
			}
		}
		return ""
	}
	browser := pick("Edg/", "Edge", "Firefox/", "Firefox", "CriOS", "Chrome", "Chrome/", "Chrome", "Safari/", "Safari")
	device := pick("iPhone", "iPhone", "iPad", "iPad", "Android", "Android", "Macintosh", "Mac", "Windows", "Windows", "Linux", "Linux")
	switch {
	case browser != "" && device != "":
		return browser + " on " + device
	case browser+device != "":
		return browser + device
	}
	return "a browser"
}

// ---- how a request was let in ----

type viaKey struct{}

// Ways in. A request from this computer needs none of them unless listen is
// public.
const (
	viaLocal   = "local"
	viaCode    = "code"
	viaSession = "session"
	viaGuest   = "guest"
)

func withVia(r *http.Request, via string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), viaKey{}, via))
}

func viaOf(r *http.Request) string {
	v, _ := r.Context().Value(viaKey{}).(string)
	return v
}

// atTheComputer reports whether a request was made on the machine Daybook
// runs on, by somebody the machine itself vouches for.
func atTheComputer(r *http.Request) bool { return viaOf(r) == viaLocal }

// ---- passkeys ----

// A passkey is checked the way WebAuthn says, with what the standard library
// has. The browser hands over the new key in the form x509 reads
// (getPublicKey), so no CBOR is parsed: without attestation, which nobody
// asks a personal device for, the key is the device's word either way, and
// only somebody already signed in can register one.

type challenge struct {
	kind    string
	expires time.Time
}

var (
	challengeMu sync.Mutex
	challenges  = map[string]challenge{}
)

func newChallenge(kind string) string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	c := base64.RawURLEncoding.EncodeToString(raw)
	challengeMu.Lock()
	defer challengeMu.Unlock()
	for k, v := range challenges {
		if time.Now().After(v.expires) {
			delete(challenges, k)
		}
	}
	challenges[c] = challenge{kind, time.Now().Add(5 * time.Minute)}
	return c
}

func takeChallenge(c, kind string) bool {
	challengeMu.Lock()
	defer challengeMu.Unlock()
	v, ok := challenges[c]
	delete(challenges, c)
	return ok && v.kind == kind && time.Now().Before(v.expires)
}

// rpOf is the name passkeys are bound to, and the origins a browser may
// say it is on: the address the request came to, and public_url.
func rpOf(r *http.Request, cfg Config) (rpID string, origins []string) {
	origins = []string{requestBase(r, cfg)}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	if o := scheme + "://" + r.Host; o != origins[0] {
		origins = append(origins, o)
	}
	u, err := url.Parse(origins[0])
	if err != nil {
		return "", origins
	}
	return u.Hostname(), origins
}

func b64url(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// checkClientData verifies what the browser says it signed for.
func checkClientData(raw []byte, kind, wantType string, origins []string) error {
	var cd struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		Origin    string `json:"origin"`
	}
	if json.Unmarshal(raw, &cd) != nil || cd.Type != wantType {
		return fail("", "the passkey answer is not of the kind asked for.")
	}
	if !takeChallenge(cd.Challenge, kind) {
		return fail("try again", "the passkey request ran out or was used already.")
	}
	if !contains(origins, cd.Origin) {
		return fail("open Daybook at the address set as public_url", "the passkey was used on %s, which is not this Daybook's address.", cd.Origin)
	}
	return nil
}

// checkAuthData verifies the part the device itself wrote: that it is for
// this address and that the user was there. It returns the use count.
func checkAuthData(data []byte, rpID string) (uint32, error) {
	if len(data) < 37 {
		return 0, fail("", "the passkey answer is cut short.")
	}
	want := sha256.Sum256([]byte(rpID))
	if subtle.ConstantTimeCompare(data[:32], want[:]) != 1 {
		return 0, fail("", "the passkey belongs to another address.")
	}
	if data[32]&0x01 == 0 {
		return 0, fail("", "the device did not confirm that you were there.")
	}
	return uint32(data[33])<<24 | uint32(data[34])<<16 | uint32(data[35])<<8 | uint32(data[36]), nil
}

// verifyPasskey checks a signature over what WebAuthn signs: the device's
// data followed by the hash of the browser's.
func verifyPasskey(spki string, authData, clientData, sig []byte) error {
	der, err := base64.StdEncoding.DecodeString(spki)
	if err != nil {
		return err
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return err
	}
	cdHash := sha256.Sum256(clientData)
	digest := sha256.Sum256(append(append([]byte{}, authData...), cdHash[:]...))
	switch k := pub.(type) {
	case *ecdsa.PublicKey:
		if ecdsa.VerifyASN1(k, digest[:], sig) {
			return nil
		}
	case *rsa.PublicKey:
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, digest[:], sig) == nil {
			return nil
		}
	}
	return fail("", "the passkey's signature does not match.")
}

func registerPasskey(r *http.Request, cfg Config, name, id, clientData, authData, key string) (Passkey, error) {
	rpID, origins := rpOf(r, cfg)
	cd, err1 := b64url(clientData)
	ad, err2 := b64url(authData)
	der, err3 := b64url(key)
	if err1 != nil || err2 != nil || err3 != nil || id == "" {
		return Passkey{}, usageErr("", "the passkey answer is not readable.")
	}
	if err := checkClientData(cd, "register", "webauthn.create", origins); err != nil {
		return Passkey{}, err
	}
	count, err := checkAuthData(ad, rpID)
	if err != nil {
		return Passkey{}, err
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return Passkey{}, fail("", "this device's kind of passkey is not supported: %v", err)
	}
	switch pub.(type) {
	case *ecdsa.PublicKey, *rsa.PublicKey:
	default:
		return Passkey{}, fail("", "this device's kind of passkey is not supported.")
	}
	p := Passkey{ID: id, Name: cut(strings.TrimSpace(name), 80), Key: base64.StdEncoding.EncodeToString(der), RPID: rpID, Count: count, Created: time.Now()}
	if p.Name == "" {
		p.Name = browserName(r.UserAgent())
	}
	err = changeAccess(func(a *accessStore) error {
		for _, old := range a.Passkeys {
			if old.ID == p.ID {
				return fail("", "this passkey is registered already.")
			}
		}
		a.Passkeys = append(a.Passkeys, p)
		return nil
	})
	if err == nil {
		audit(byYou, "passkey.add", cut(p.ID, 16), p.Name+" for "+rpID)
	}
	return p, err
}

// signInWithPasskey checks an assertion and returns the session it earns.
func signInWithPasskey(r *http.Request, cfg Config, id, clientData, authData, signature string) (string, error) {
	rpID, origins := rpOf(r, cfg)
	cd, err1 := b64url(clientData)
	ad, err2 := b64url(authData)
	sig, err3 := b64url(signature)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", usageErr("", "the passkey answer is not readable.")
	}
	var key *Passkey
	for _, p := range loadAccess().Passkeys {
		if p.ID == id {
			key = &p
		}
	}
	if key == nil {
		return "", fail("sign in with the access link, then add this device's passkey in Settings", "this passkey is not known here.")
	}
	if err := checkClientData(cd, "login", "webauthn.get", origins); err != nil {
		return "", err
	}
	count, err := checkAuthData(ad, rpID)
	if err != nil {
		return "", err
	}
	if err := verifyPasskey(key.Key, ad, cd, sig); err != nil {
		return "", err
	}
	// A count that went backwards means the key was copied off its device.
	if count != 0 && key.Count != 0 && count <= key.Count {
		return "", fail("remove this passkey in Settings and add it again", "this passkey looks copied: its use count went backwards.")
	}
	_ = changeAccess(func(a *accessStore) error {
		for i := range a.Passkeys {
			if a.Passkeys[i].ID == id {
				a.Passkeys[i].Count, a.Passkeys[i].LastUsed = count, time.Now()
			}
		}
		return nil
	})
	_, secret, err := newSession(browserName(r.UserAgent()), "passkey", nil)
	return secret, err
}

// ---- routes ----

func accessRoutes(mux *hubMux) {
	// Who the page is talking for, so that it can leave out what a limited
	// session may not see.
	mux.shell("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		res := map[string]any{"via": viaOf(r), "limited": false, "listen": cfg.Listen}
		if t, ok := tokenOf(r); ok && viaOf(r) == viaGuest {
			// What the page needs to draw itself for a browser that is not
			// shown the days: no more than that.
			res["limited"], res["scopes"], res["name"] = true, t.Scopes, t.Name
			res["host"], res["version"], res["uiLanguage"], res["appearance"] = cfg.Host, Version, cfg.UILanguage, cfg.Appearance
			res["today"], res["briefs"], res["hub"], res["area"] = time.Now().Format(dateFmt), briefCountsOn(t.Area), hubCounts(), t.Area
		}
		sendJSON(w, 200, res)
	})
	mux.HandleFunc("GET /api/access", func(w http.ResponseWriter, r *http.Request) {
		a := loadAccess()
		cfg := loadConfig()
		rpID, _ := rpOf(r, cfg)
		sessions, keys := []map[string]any{}, []map[string]any{}
		mine, _ := sessionOf(r)
		for _, s := range a.Sessions {
			m := s.public()
			m["current"] = s.ID == mine.ID
			sessions = append(sessions, m)
		}
		for _, p := range a.Passkeys {
			keys = append(keys, map[string]any{"id": p.ID, "name": p.Name, "rp_id": p.RPID, "created_at": p.Created, "last_used_at": p.LastUsed, "here": p.RPID == rpID})
		}
		sendJSON(w, 200, map[string]any{"sessions": sessions, "passkeys": keys, "rp_id": rpID, "listen": cfg.Listen, "via": viaOf(r)})
	})
	mux.HandleFunc("DELETE /api/access/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := removeSession(r.PathValue("id")); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/access/invites", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
			Days int    `json:"days"`
			Area string `json:"area"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		code, err := newInvite(body.Name, limitedScopes, body.Days, body.Area)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "link": requestBase(r, loadConfig()) + "/?invite=" + code, "scopes": limitedScopes})
	})
	mux.HandleFunc("DELETE /api/access/passkeys/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		err := changeAccess(func(a *accessStore) error {
			for i, p := range a.Passkeys {
				if p.ID == id {
					a.Passkeys = append(a.Passkeys[:i], a.Passkeys[i+1:]...)
					audit(byYou, "passkey.rm", cut(p.ID, 16), p.Name)
					return nil
				}
			}
			return fail("", "there is no such passkey.")
		})
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	mux.HandleFunc("POST /api/passkey/register/begin", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		rpID, _ := rpOf(r, cfg)
		var a accessStore
		_ = changeAccess(func(s *accessStore) error {
			if s.UserID == "" {
				s.UserID = randomHex(16)
			}
			a = *s
			return nil
		})
		have := []map[string]string{}
		for _, p := range a.Passkeys {
			have = append(have, map[string]string{"type": "public-key", "id": p.ID})
		}
		user, _ := hex.DecodeString(a.UserID)
		sendJSON(w, 200, map[string]any{
			"challenge": newChallenge("register"),
			"rp":        map[string]string{"id": rpID, "name": "Daybook"},
			"user":      map[string]string{"id": base64.RawURLEncoding.EncodeToString(user), "name": cfg.Host, "displayName": "Daybook (" + cfg.Host + ")"},
			// ES256, then RS256 for devices that only have that.
			"pubKeyCredParams":       []map[string]any{{"type": "public-key", "alg": -7}, {"type": "public-key", "alg": -257}},
			"authenticatorSelection": map[string]string{"residentKey": "required", "userVerification": "preferred"},
			"excludeCredentials":     have, "attestation": "none", "timeout": 120000,
		})
	})
	mux.HandleFunc("POST /api/passkey/register/finish", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name, ID, ClientData, AuthData, Key string
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		p, err := registerPasskey(r, loadConfig(), body.Name, body.ID, body.ClientData, body.AuthData, body.Key)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "name": p.Name})
	})
	// Signing in is for those who are not in yet.
	mux.open("POST /api/passkey/login/begin", func(w http.ResponseWriter, r *http.Request) {
		rpID, _ := rpOf(r, loadConfig())
		sendJSON(w, 200, map[string]any{"challenge": newChallenge("login"), "rpId": rpID, "userVerification": "preferred", "timeout": 120000})
	})
	mux.open("POST /api/passkey/login/finish", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID, ClientData, AuthData, Signature string
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		cfg := loadConfig()
		if cfg.Listen == "local" {
			sendErr(w, fail("", "this Daybook answers only the computer it runs on."))
			return
		}
		secret, err := signInWithPasskey(r, cfg, body.ID, body.ClientData, body.AuthData, body.Signature)
		if err != nil {
			audit("unknown", "passkey.refused", cut(body.ID, 16), err.Error())
			sendErr(w, err)
			return
		}
		setSessionCookie(w, r, secret)
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.shell("POST /api/signout", func(w http.ResponseWriter, r *http.Request) {
		if s, ok := sessionOf(r); ok {
			_ = removeSession(s.ID)
		}
		http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1})
		http.SetCookie(w, &http.Cookie{Name: tokenCookie, Value: "", Path: "/", MaxAge: -1})
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}

// ---- commands ----

// accessLinks are the addresses the page opens at from another device, each
// carrying the code.
func accessLinks(cfg Config) []string {
	var out []string
	if u := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/"); u != "" {
		out = append(out, u+"/?code="+cfg.AccessToken)
	}
	if cfg.Listen == "lan" || len(out) == 0 {
		for _, a := range lanAddresses(cfg.Port) {
			out = append(out, a+"/?code="+cfg.AccessToken)
		}
	}
	return out
}

func accessCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"access"},
			Summary: "Show how other devices get in: the access link, the browsers signed in, the passkeys.",
			Discussion: "The link carries a code; a device that opens it once is let in from then on. On a server, this command is where the link comes from: " +
				"open it on your phone, then add a passkey in Settings so that the next device needs no link.\n\n" +
				"listen decides who may ask at all: local (this computer only), lan (devices on your network, with the link) or public " +
				"(anywhere, and nothing is trusted for coming from this computer; for a server behind HTTPS).",
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("how devices get in is looked up"); err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				a := loadAccess()
				res := map[string]any{"listen": cfg.Listen, "links": []string{}, "sessions": len(a.Sessions), "passkeys": len(a.Passkeys)}
				var b strings.Builder
				fmt.Fprintf(&b, "listen: %s\n", cfg.Listen)
				if cfg.Listen == "local" {
					b.WriteString("Only this computer can open the page. `daybook config set listen lan` (your network) or `public` (a server) lets other devices in.\n")
				} else {
					ensureToken(&cfg)
					links := accessLinks(cfg)
					res["links"] = links
					b.WriteString("Open one of these on the other device, once:\n")
					for _, l := range links {
						b.WriteString("  " + l + "\n")
					}
				}
				for _, s := range a.Sessions {
					kind := "everything"
					if s.limited() {
						kind = "reads " + strings.Join(s.Scopes, " ")
					}
					fmt.Fprintf(&b, "%s  %-24s %s, since %s\n", s.ID, s.Name, kind, s.Created.Local().Format(dateFmt))
				}
				fmt.Fprintf(&b, "%d passkeys.\n", len(a.Passkeys))
				return res, b.String(), nil
			},
		},
		{
			Path:    []string{"access", "renew"},
			Summary: "Make a new access code. Every device let in by the old link has to open the new one.",
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("the access code is renewed"); err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				cfg.AccessToken = newToken()
				if err := saveConfig(cfg); err != nil {
					return nil, "", err
				}
				audit(cliAuthor(), "access.renew", "", "")
				links := accessLinks(cfg)
				return map[string]any{"ok": true, "links": links}, "The old link no longer works. The new one:\n  " + strings.Join(links, "\n  "), nil
			},
		},
		{
			Path:    []string{"access", "invite"},
			Summary: "Make a link for a browser that should only read the briefs and the boards, not the journal.",
			Discussion: "For a computer that is not yours alone, such as one at work. The link works once and makes a session that can read " +
				strings.Join(limitedScopes, ", ") + " and change nothing. Take it back with `daybook access revoke`.",
			Opts: []Opt{
				{Name: "name", Value: "text", Summary: "What to call the session, e.g. work laptop."},
				{Name: "days", Value: "n", Summary: "How long the link can be opened. Default 2."},
				{Name: "area", Value: "work|life", Summary: "Let that browser see only the briefs and boards marked with this side, and nothing else."},
			},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("an invitation is made"); err != nil {
					return nil, "", err
				}
				days := 0
				fmt.Sscan(c.Str("days"), &days)
				code, err := newInvite(c.Str("name"), limitedScopes, days, c.Str("area"))
				if err != nil {
					return nil, "", err
				}
				link := baseURL(loadConfig()) + "/?invite=" + code
				return map[string]any{"ok": true, "link": link, "scopes": limitedScopes}, "Open this once on that browser:\n  " + link, nil
			},
		},
		{
			Path:    []string{"access", "revoke"},
			Summary: "Sign a browser out.",
			Args:    []Arg{{Name: "session", Summary: "Its id (ses_…), as `daybook access` prints it."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a browser is signed out"); err != nil {
					return nil, "", err
				}
				if err := removeSession(c.Arg(0)); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Signed out.", nil
			},
		},
	}
}

// listenAddr is where the server listens: the bind setting when there is
// one, else every address unless only this computer is to be answered.
func listenAddr(cfg Config, port int) string {
	if b := strings.TrimSpace(cfg.Bind); b != "" {
		return net.JoinHostPort(b, fmt.Sprint(port))
	}
	if cfg.Listen == "lan" || cfg.Listen == "public" || port < 1024 {
		// macOS lets anyone listen on a low port only on every address; the
		// guard still refuses other devices unless network access is on.
		return fmt.Sprintf(":%d", port)
	}
	return fmt.Sprintf("127.0.0.1:%d", port)
}
