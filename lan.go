package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// By default the page answers on localhost only. With listen set to lan it
// also answers other devices on the network, but only those that opened the
// link with the access code once: that sets a cookie for this address. The
// page can run commands on this computer (through approved proposals) and
// read its files (through the assistant), so it is never open without it.

const tokenCookie = "daybook_access"

func newToken() string {
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ensureToken gives the config an access code if it has none.
func ensureToken(cfg *Config) {
	if cfg.AccessToken == "" {
		cfg.AccessToken = newToken()
		_ = saveConfig(*cfg)
	}
}

// isLocalHost is true for names that can only mean this computer. Every
// *.localhost name resolves to loopback and no outside DNS can claim one,
// so daybook.localhost is as safe as localhost.
func isLocalHost(host string) bool {
	host = strings.ToLower(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		host == "127.0.0.1" || host == "[::1]" || host == "::1"
}

// localName is the page's name on this Mac.
const localName = "daybook.localhost"

// hostURL leaves out the port when it is the web's default.
func hostURL(host string, port int) string {
	if port == 80 {
		return "http://" + host
	}
	return fmt.Sprintf("http://%s:%d", host, port)
}

// pageURL is where this Mac opens the page.
func pageURL(port int) string { return hostURL(localName, port) }

// tailscaleName is this Mac's MagicDNS name (short form, e.g. "my-mac"),
// when Tailscale is installed and MagicDNS is on; other devices on the
// tailnet reach the page by it.
func tailscaleName() string {
	bin, err := exec.LookPath("tailscale")
	if err != nil {
		bin = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
		if !fileExists(bin) {
			return ""
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "status", "--json").Output()
	if err != nil {
		return ""
	}
	var st struct {
		Self struct {
			DNSName string `json:"DNSName"`
		} `json:"Self"`
		CurrentTailnet struct {
			MagicDNSEnabled bool `json:"MagicDNSEnabled"`
		} `json:"CurrentTailnet"`
	}
	if json.Unmarshal(out, &st) != nil || !st.CurrentTailnet.MagicDNSEnabled {
		return ""
	}
	name, _, _ := strings.Cut(strings.TrimSuffix(st.Self.DNSName, "."), ".")
	return name
}

// forwardHeaders are what a reverse proxy or a tunnel adds to a request it
// passes on.
var forwardHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Forwarded", "Cf-Connecting-Ip", "Fly-Client-Ip", "Tailscale-User-Login"}

// fromLoopback reports whether a request was made on this computer. One that
// a proxy or a tunnel on this computer passed on was not: it only arrives
// from here.
// localKeyPath holds a secret that only programs on this machine can read.
// The menu bar app sends it, so that it is let in where `listen public`
// lets nobody in for coming from this machine. It is worth what reading the
// data folder is worth, which a program here can do anyway. It stays on the
// machine: no backup has it, and it is taken only from a connection that
// came from here and carries no sign of having been passed on.
func localKeyPath() string { return filepath.Join(homeDir(), "local.key") }

// localKey reads the key, making it the first time.
func localKey() string {
	if raw, err := os.ReadFile(localKeyPath()); err == nil {
		if k := strings.TrimSpace(string(raw)); len(k) >= 32 {
			return k
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return ""
	}
	k := hex.EncodeToString(buf)
	if err := os.MkdirAll(homeDir(), 0o700); err != nil {
		return ""
	}
	if err := os.WriteFile(localKeyPath(), []byte(k+"\n"), 0o600); err != nil {
		return ""
	}
	return k
}

// hasLocalKey says whether a request is from a program on this machine that
// read the key.
func hasLocalKey(r *http.Request) bool {
	got := r.Header.Get("X-Daybook-Local")
	if got == "" || !fromLoopback(r) {
		return false
	}
	want := localKey()
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func fromLoopback(r *http.Request) bool {
	for _, h := range forwardHeaders {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// setAccessCookie remembers the code on the device for 400 days, the most
// browsers keep a cookie. Lax, not Strict: a Strict cookie is held back
// when the page is opened from another app or site (a bookmark on the home
// screen, a link in a message), which showed the lock page as if the code
// had run out. Writes still need the X-Daybook header, which no other site
// can send.
func setAccessCookie(w http.ResponseWriter, r *http.Request, token string) {
	// Over https the cookie never travels in the clear again.
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{Name: tokenCookie, Value: token, Path: "/", HttpOnly: true, Secure: secure,
		SameSite: http.SameSiteLaxMode, MaxAge: 400 * 24 * 3600})
}

// lanAllowed reports whether a request from another device may in, and sets
// the cookie when it brought the code in the address.
func lanAllowed(w http.ResponseWriter, r *http.Request) bool {
	cfg := loadConfig()
	if cfg.Listen == "local" || cfg.AccessToken == "" {
		return false
	}
	ok := func(v string) bool {
		return v != "" && subtle.ConstantTimeCompare([]byte(v), []byte(cfg.AccessToken)) == 1
	}
	if r.Method == http.MethodGet && ok(r.URL.Query().Get("code")) {
		setAccessCookie(w, r, cfg.AccessToken)
		// Drop the code from the address bar and history.
		q := r.URL.Query()
		q.Del("code")
		u := *r.URL
		u.RawQuery = q.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
		return false
	}
	if c, err := r.Cookie(tokenCookie); err == nil && ok(c.Value) {
		// Each page load starts the 400 days again, so a device in use
		// never has to bring the code back.
		if r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/") {
			setAccessCookie(w, r, cfg.AccessToken)
		}
		return true
	}
	return false
}

// lanAddresses lists the addresses other devices can use for this computer.
func lanAddresses(port int) []string {
	var out []string
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.IsLinkLocalUnicast() {
				continue
			}
			out = append(out, hostURL(ipn.IP.String(), port))
		}
	}
	sort.Strings(out)
	var front []string
	if ts := tailscaleName(); ts != "" {
		front = append(front, hostURL(ts, port))
	}
	out = append(front, out...)
	if h, err := os.Hostname(); err == nil && h != "" {
		h = strings.TrimSuffix(h, ".local")
		out = append(out, hostURL(h+".local", port))
	}
	return out
}

// restartServer makes launchd start the server again, so a new listen
// setting takes effect. It only exits when launchd will bring it back.
func restartServer() bool {
	// launchd on a Mac, systemd on a server.
	if os.Getenv("XPC_SERVICE_NAME") != labelServe && os.Getenv("INVOCATION_ID") == "" {
		return false
	}
	go func() {
		time.Sleep(700 * time.Millisecond)
		os.Exit(0)
	}()
	return true
}

func lanRoutes(mux *http.ServeMux, port int) {
	mux.HandleFunc("GET /manifest.webmanifest", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, webManifest(loadConfig(), r))
	})
	mux.HandleFunc("GET /api/lan", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		res := map[string]any{"listen": cfg.Listen, "port": port, "addresses": []string{}}
		// The code is shown only on this computer, never to another device.
		if cfg.Listen == "lan" && atTheComputer(r) {
			ensureToken(&cfg)
			links := []string{}
			for _, a := range lanAddresses(port) {
				links = append(links, a+"/?code="+cfg.AccessToken)
			}
			res["addresses"], res["code"] = links, cfg.AccessToken
		}
		sendJSON(w, 200, res)
	})

	mux.HandleFunc("PUT /api/lan", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Listen string `json:"listen"`
			Renew  bool   `json:"renew"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		// Only from this computer: another device must not widen or keep its own access.
		if !atTheComputer(r) {
			sendErr(w, fail("", "network access is changed on the computer Daybook runs on."))
			return
		}
		cfg := loadConfig()
		if body.Renew {
			cfg.AccessToken = newToken()
		}
		changed := false
		if body.Listen != "" && body.Listen != cfg.Listen {
			if err := configSet(&cfg, "listen", body.Listen, "set"); err != nil {
				sendErr(w, err)
				return
			}
			changed = true
		}
		if cfg.Listen == "lan" && cfg.AccessToken == "" {
			cfg.AccessToken = newToken()
		}
		if err := saveConfig(cfg); err != nil {
			sendErr(w, err)
			return
		}
		restarting := changed && restartServer()
		sendJSON(w, 200, map[string]any{"ok": true, "restarting": restarting, "needsRestart": changed && !restarting})
	})
}

// webManifest lets a phone or tablet keep the page on its home screen. Opened
// from there it runs apart from the browser and does not have its cookies, so
// the address it starts with brings the code. Only a device that is already
// let in can read this, and a renewed code shuts the icon out like the rest.
func webManifest(cfg Config, r *http.Request) map[string]any {
	start := "/"
	// A limited session is not handed the code that lets everything in.
	if via := viaOf(r); (via == viaCode || via == viaSession) && cfg.AccessToken != "" {
		start = "/?code=" + cfg.AccessToken
	}
	return map[string]any{
		"id": "/", "name": "Daybook", "short_name": "Daybook", "start_url": start, "scope": "/", "display": "standalone",
		"icons": []map[string]string{{"src": touchIconPath, "sizes": "180x180", "type": "image/png"}},
	}
}

const touchIconPath = "/apple-touch-icon.png"

// lockedPage takes the link too: an icon on the home screen has no address
// bar to open it in.
const lockedPage = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Daybook</title><style>
:root{color-scheme:light dark}
body{font:16px/1.6 -apple-system,system-ui,sans-serif;max-width:460px;margin:80px auto;padding:0 20px}
form{display:flex;gap:8px;margin:24px 0}input{flex:1;min-width:0;font:inherit;padding:8px 10px}button{font:inherit;padding:8px 14px}
.zh{opacity:.7}#bad{color:#c0392b}</style>
<h2>Daybook</h2><p>This page needs the access link. On the computer Daybook runs on, open Settings → Network access and copy the link shown there, then open it on this device or paste it here.</p>
<p class="zh">需要访问链接。请在运行 Daybook 的电脑上打开 设置 → 局域网访问，复制那里的链接，在这台设备上打开，或粘贴到这里。</p>
<form action="/" method="get"><input name="code" aria-label="Access link" placeholder="http://…/?code=…" autocomplete="off" autocapitalize="off" spellcheck="false" required><button>Open · 打开</button></form>
<p id="bad" hidden>That link was not accepted; the code may have been renewed. 这个链接无效，访问码可能已经重置。</p>
<!--passkey-->
<script>
const form = document.querySelector('form'), asked = new URLSearchParams(location.search);
document.getElementById('bad').hidden = !asked.has('code');
asked.delete('code');
// An app waiting to be approved: signing in comes back to its request.
if (location.pathname === '/oauth/authorize') {
  form.action = location.pathname;
  for (const [k, v] of asked) form.append(Object.assign(document.createElement('input'), { type: 'hidden', name: k, value: v }));
}
form.onsubmit = e => {
  const box = e.target.elements.code, m = box.value.match(/code=([^&#\s]+)/);
  box.value = m ? m[1] : box.value.trim();
};
</script>`

// passkeyButton is added to the locked page once a passkey exists.
const passkeyButton = `<p><button id="pk" type="button" style="width:100%;padding:10px 14px">Sign in with a passkey · 用通行密钥登录</button></p><p id="pkerr" style="color:#c0392b" hidden></p>
<script>
(() => {
  const btn = document.getElementById('pk'), err = document.getElementById('pkerr');
  if (!window.PublicKeyCredential) { btn.hidden = true; return; }
  const dec = s => Uint8Array.from(atob(s.replace(/-/g, '+').replace(/_/g, '/')), c => c.charCodeAt(0));
  const enc = b => btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  const post = (path, body) => fetch(path, { method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Daybook': '1' }, body: JSON.stringify(body || {}) }).then(async r => { const d = await r.json(); if (!r.ok) throw new Error(d.error || r.status); return d; });
  btn.onclick = async () => {
    err.hidden = true;
    try {
      const o = await post('/api/passkey/login/begin');
      const c = await navigator.credentials.get({ publicKey: { challenge: dec(o.challenge), rpId: o.rpId, userVerification: o.userVerification, timeout: o.timeout } });
      await post('/api/passkey/login/finish', { id: c.id, clientData: enc(c.response.clientDataJSON), authData: enc(c.response.authenticatorData), signature: enc(c.response.signature) });
      const q = new URLSearchParams(location.search); q.delete('code'); location.replace(location.pathname + (location.pathname === '/oauth/authorize' && q.toString() ? '?' + q : ''));
    } catch (e) { if (e.name !== 'NotAllowedError') { err.textContent = e.message; err.hidden = false; } }
  };
})();
</script>`

// lockedPageFor is the page shown to a browser that is not let in.
func lockedPageFor(cfg Config) string {
	if cfg.Listen == "local" || len(loadAccess().Passkeys) == 0 {
		return lockedPage
	}
	return strings.Replace(lockedPage, "<!--passkey-->", passkeyButton, 1)
}
