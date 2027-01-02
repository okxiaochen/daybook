package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed web/touch-icon.png
var touchIconPNG []byte

//go:embed web/favicon.png
var faviconPNG []byte

//go:embed web/sw.js
var serviceWorkerJS []byte

// The page is served on localhost only. Two things keep other web pages in
// the same browser from using it: the Host header must name localhost (so a
// rebound DNS name is refused), and every write must carry a custom header,
// which a cross-site form or simple request cannot set.
//
// A request that brings a token is an agent or a script, not the page. It is
// let in wherever it comes from, but only to the routes that name a scope,
// and only when the token holds it.
func guard(port int, mux *hubMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fetched by the system for the home screen, not by the page.
		if r.Method == http.MethodGet && r.URL.Path == touchIconPath {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "max-age=86400")
			_, _ = w.Write(touchIconPNG)
			return
		}
		// The icon of the page that asks for the way in; it tells nothing.
		if r.Method == http.MethodGet && r.URL.Path == "/favicon.ico" {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "max-age=86400")
			_, _ = w.Write(faviconPNG)
			return
		}
		if r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, uploadPrefix) {
			serveUpload(w, r)
			return
		}
		_, pattern := mux.Handler(r)
		// What needs no sign-in: signing in itself, and what an OAuth client
		// has to read before it has anything to show.
		if mux.opened[pattern] {
			mux.ServeHTTP(w, r)
			return
		}
		if secret, ok := bearer(r); ok {
			tok, ok := findToken(secret)
			if !ok {
				refuseToken(w, r, http.StatusUnauthorized, "this token is not known here, or has expired.", "the user makes one in Settings → Agents, or with `daybook token add`")
				return
			}
			scope, open := mux.scopes[pattern]
			if !open {
				refuseToken(w, r, http.StatusForbidden, "a token cannot reach this address.", "tokens reach /mcp and the routes listed in docs/hub.md")
				return
			}
			if !tok.can(scope) {
				refuseToken(w, r, http.StatusForbidden, "this token lacks the scope "+scope+".", "the user can make one that has it")
				return
			}
			if tok.Area != "" {
				if err := sidedGate(pattern, r, tok.Area); err != nil {
					sendErr(w, err)
					return
				}
			}
			if tok.Area != "" {
				w = veiledWriter{w, tok.Area}
			}
			mux.ServeHTTP(w, withToken(r, tok))
			return
		}
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		cfg := loadConfig()
		// This computer, by name localhost: let in, unless listen is public,
		// where a proxy on this machine makes everybody look like that.
		// Anything else (another device, or a page that rebound a DNS name)
		// needs a session, or network access switched on and the access
		// code; the code's cookie is bound to the address it was given for,
		// so a rebound name never has it.
		via := viaLocal
		if cfg.Listen == "public" || !(isLocalHost(host) && fromLoopback(r)) {
			via = ""
			if hasLocalKey(r) {
				// A program on this machine that read the key in the data
				// folder: the menu bar app.
				via = viaLocal
			} else if cfg.Listen != "local" {
				if code := r.URL.Query().Get("invite"); code != "" && r.Method == http.MethodGet {
					if secret, ok := redeemInvite(code, r.UserAgent()); ok {
						setSessionCookie(w, r, secret)
						http.Redirect(w, r, "/inbox", http.StatusFound)
						return
					}
				}
				if s, ok := sessionOf(r); ok {
					via = viaSession
					if s.limited() {
						// A limited session is held to its scopes the way a
						// token is, and may load the page that shows them.
						scope, scoped := mux.scopes[pattern]
						guest := Token{ID: s.ID, Name: s.Name, Scopes: s.Scopes, Area: s.Area}
						switch {
						case mux.shells[pattern]:
						case !scoped || scope == "" || !guest.can(scope):
							sendJSON(w, http.StatusForbidden, map[string]any{"ok": false, "error": "this browser was let in to read the briefs and the boards only."})
							return
						}
						if r.Method != http.MethodGet && r.Header.Get("X-Daybook") != "1" {
							http.Error(w, "missing X-Daybook header", http.StatusForbidden)
							return
						}
						if guest.Area != "" && !mux.shells[pattern] {
							if err := sidedGate(pattern, r, guest.Area); err != nil {
								sendErr(w, err)
								return
							}
						}
						if guest.Area != "" {
							w = veiledWriter{w, guest.Area}
						}
						mux.ServeHTTP(w, withVia(withToken(r, guest), viaGuest))
						return
					}
				} else if lanAllowed(w, r) {
					via = viaCode
				}
			}
		}
		if via == "" {
			if w.Header().Get("Location") != "" {
				return // lanAllowed redirected after taking the code
			}
			if r.URL.Path == "/mcp" {
				refuseToken(w, r, http.StatusUnauthorized, "the MCP endpoint needs a token.", "send `Authorization: Bearer <token>`")
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/") {
				sendJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "this needs the access link, a passkey or a token."})
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(lockedPageFor(cfg)))
			return
		}
		// The MCP endpoint answers for itself: it asks for a token even here.
		if r.Method != http.MethodGet && r.Header.Get("X-Daybook") != "1" && r.URL.Path != "/mcp" {
			http.Error(w, "missing X-Daybook header", http.StatusForbidden)
			return
		}
		mux.ServeHTTP(w, withVia(r, via))
	})
}

// hubMux is the routes, and for each one a token may call, the scope it
// needs. A route registered without a scope is the page's own.
type hubMux struct {
	*http.ServeMux
	scopes map[string]string
	shells map[string]bool // what a limited session may load besides its scopes: the page itself
	opened map[string]bool // what needs no sign-in at all
}

// shell registers a route every signed-in browser may call, a limited one
// included.
func (m *hubMux) shell(pattern string, h http.HandlerFunc) {
	m.shells[pattern] = true
	m.HandleFunc(pattern, h)
}

// open registers a route that needs no sign-in. Its handler is on its own.
func (m *hubMux) open(pattern string, h http.HandlerFunc) {
	m.opened[pattern] = true
	m.HandleFunc(pattern, h)
}

// scoped registers a route that tokens may call. An empty scope lets any
// token in; the handler then decides by itself.
func (m *hubMux) scoped(pattern, scope string, h http.HandlerFunc) {
	m.scopes[pattern] = scope
	m.HandleFunc(pattern, h)
}

func sendJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func sendErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	body := map[string]any{"ok": false, "error": err.Error()}
	if ce, ok := err.(*CLIError); ok {
		body["hint"] = ce.Hint
		if ce.Code == exitUsage {
			status = http.StatusBadRequest
		}
		if ce.HTTP != 0 {
			status = ce.HTTP
		}
	}
	sendJSON(w, status, body)
}

func readBody(r *http.Request, v any) error {
	r.Body = http.MaxBytesReader(nil, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return usageErr("", "the request body is not valid JSON.")
	}
	return nil
}

func pathDate(r *http.Request) (string, error) {
	d := r.PathValue("date")
	if _, err := time.Parse(dateFmt, d); err != nil {
		return "", usageErr("", "%q is not a date.", d)
	}
	return d, nil
}

func newServer(port int) http.Handler {
	localKey() // made here, so that it is there for the menu bar app to read
	hub := &hubMux{ServeMux: http.NewServeMux(), scopes: map[string]string{}, shells: map[string]bool{}, opened: map[string]bool{}}
	mux := hub.ServeMux
	// One build at a time: two would call the model twice for the same day.
	var building sync.Mutex

	themeRoutes(mux)
	issueRoutes(mux)
	effortRoutes(mux)
	homeRoutes(mux)
	historyRoutes(mux)
	lanRoutes(mux, port)
	tokenRoutes(mux)
	backupRoutes(mux)
	accessRoutes(hub)
	oauthRoutes(hub)
	briefRoutes(hub)
	kindRoutes(hub)
	journalRoutes(hub)
	tagRoutes(hub)
	shareRoutes(hub)
	deviceRoutes(hub)
	stateRoutes(hub)
	metricRoutes(hub)
	boardRoutes(hub)
	mcpRoutes(hub)
	// For whatever keeps the server up (a container platform, a proxy) to ask
	// whether it is answering. It says nothing else, to anybody.
	hub.open("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(serviceWorkerJS)
	})
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		// Nothing on the page, a theme included, may reach the internet: a
		// stylesheet could otherwise send what is on the page elsewhere.
		w.Header().Set("Content-Security-Policy", pageCSP())
		_, _ = w.Write(indexHTML)
	}
	// Every page address serves the same page, which then opens what the
	// address names; see route() in index.html.
	for _, p := range []string{"GET /{$}", "GET /day/{date}", "GET /journal", "GET /journal/{date}", "GET /project/{name...}", "GET /review/{period}", "GET /status", "GET /settings", "GET /search", "GET /analysis", "GET /inbox", "GET /brief/{id}", "GET /boards", "GET /boards/{part}", "GET /board/{id}", "GET /tags", "GET /tag/{tag}"} {
		hub.shell(p, page)
	}
	for _, p := range []string{"GET /theme.css", "GET /theme/scene", "GET /favicon.png", "GET /sw.js", "GET /manifest.webmanifest"} {
		hub.shells[p] = true
	}

	mux.HandleFunc("GET /api/days", func(w http.ResponseWriter, r *http.Request) {
		// This list is the user's own: it carries the title of each day's
		// journal entry next to the report's. No token and no guest reaches it.
		type day struct {
			Date         string `json:"date"`
			Report       bool   `json:"report"`
			Title        string `json:"title,omitempty"`
			JournalTitle string `json:"journal_title,omitempty"`
			// Work says that the day has work collected or a report; Journal
			// that it has an entry or material for one. Tags are that
			// entry's topics.
			Work    bool     `json:"work,omitempty"`
			Journal bool     `json:"journal,omitempty"`
			Tags    []string `json:"tags,omitempty"`
		}
		today := time.Now().Format(dateFmt)
		// A day is listed for its work, for its journal, or for both: one
		// with a journal and no work at all is a day like any other.
		written := map[string]bool{}
		for _, d := range journalDates() {
			if st, err := os.Stat(materialPath(d)); fileExists(journalPath(d)) || (err == nil && st.Size() > 0) {
				written[d] = true
			}
		}
		worked := map[string]bool{}
		for _, d := range listDays() {
			worked[d] = true
		}
		listed := map[string]bool{}
		days := []day{}
		add := func(d string) {
			if !listed[d] {
				listed[d] = true
				days = append(days, day{d, fileExists(reportPath(d)), dayTitle(d), journalDayTitle(d), worked[d], written[d], journalTags(d)})
			}
		}
		add(today)
		for d := range worked {
			add(d)
		}
		for d := range written {
			add(d)
		}
		sort.Slice(days, func(i, j int) bool { return days[i].Date > days[j].Date })
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"today": today, "days": days, "host": cfg.Host, "version": Version, "uiLanguage": cfg.UILanguage, "appearance": cfg.Appearance, "binary": selfForUpdate(), "project": projectURL(cfg), "briefs": briefCounts(), "hub": hubCounts(), "role": cfg.Role, "hubURL": cfg.HubURL,
			"writer": reportWriter(cfg), "journalWriter": journalWriter(cfg)})
	})

	mux.HandleFunc("GET /api/day/{date}", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		if err != nil {
			sendErr(w, err)
			return
		}
		cfg := loadConfig()
		info := dayInfo(cfg, date)
		info["effort"] = dayEffort(cfg, date)
		if records := readRecords(date, cfg.Host); len(itemIDs(records)) > 0 {
			info["materialText"] = renderMaterial(date, records, cfg.Host, 0, 0)
		}
		sendJSON(w, 200, info)
	})

	mux.HandleFunc("PUT /api/day/{date}/report", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		var body struct {
			Report string `json:"report"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err == nil && strings.TrimSpace(body.Report) == "" {
			err = usageErr("", "the report is empty; nothing was saved.")
		}
		if err == nil {
			err = saveTracked(reportPath(date), strings.TrimRight(body.Report, "\n")+"\n", byYou, "edited", "")
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, dayInfo(loadConfig(), date))
	})

	// The day's title. It is not an edit of the report: the report goes on
	// being rewritten as material comes in, and the title is kept.
	mux.HandleFunc("PUT /api/day/{date}/title", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		var body struct {
			Title string `json:"title"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err == nil {
			err = retitle(date, body.Title, byYou)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, dayInfo(loadConfig(), date))
	})

	mux.HandleFunc("POST /api/day/{date}/notes", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		var body struct {
			Text  string   `json:"text"`
			Files []string `json:"files"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		var id string
		if err == nil {
			id, _, err = addNote(date, body.Text, body.Files, "", byYou)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "id": id})
	})

	mux.HandleFunc("DELETE /api/day/{date}/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		if err == nil {
			err = removeNote(loadConfig(), date, r.PathValue("id"))
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	// What the menu bar shows: today's activity by project, and what the
	// previous report left open. A machine that joined a hub shows the same:
	// it asks its hub, with its own token, and adds what it did since it
	// last sent.
	hub.scoped("GET /api/glance", "days:read", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		today := time.Now().Format(dateFmt)
		g := map[string]any{"today": today, "notes": dayNotes(cfg, today)}
		if cfg.joined() {
			g["collector"] = collectorGlance(cfg)
			g["activity"], g["carryover"] = joinedGlance(cfg, today)
		} else {
			g["activity"], g["carryover"], g["host"] = todayActivity(cfg), carryover(today), cfg.Host
			// A device is told its name here, to leave its own lines out:
			// what it gathers now is newer than what it sent.
			if d, ok := deviceOf(r); ok {
				g["you"] = d.Name
			}
		}
		sendJSON(w, 200, g)
	})

	hub.scoped("POST /api/carryover/{date}/{id}", "days:write", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		var body struct {
			Action string `json:"action"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		var res map[string]any
		if cfg := loadConfig(); err == nil && cfg.joined() {
			// The report and what was dismissed from it are on the hub.
			err = hubCall(cfg, "POST", "/api/carryover/"+date+"/"+url.PathEscape(r.PathValue("id")), body, &res, 20*time.Second)
			forgetHubGlance()
		} else if err == nil {
			res, err = resolveCarry(cfg, date, r.PathValue("id"), body.Action)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})

	mux.HandleFunc("POST /api/day/{date}/build", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		var body struct {
			Force bool `json:"force"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		building.Lock()
		defer building.Unlock()
		cfg := loadConfig()
		syncDates(cfg, []string{date})
		res, err := buildDay(cfg, date, body.Force, false)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "result": res})
	})

	mux.HandleFunc("GET /api/projects", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"projects": listProjects(loadConfig())})
	})

	mux.HandleFunc("GET /api/project/{name}", func(w http.ResponseWriter, r *http.Request) {
		d, ok := projectDetail(loadConfig(), r.PathValue("name"))
		if !ok {
			sendErr(w, noProject(r.PathValue("name")))
			return
		}
		sendJSON(w, 200, d)
	})

	mux.HandleFunc("POST /api/project/{name}/rename", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			To string `json:"to"`
		}
		err := readBody(r, &body)
		if err == nil {
			err = renameProject(loadConfig(), r.PathValue("name"), body.To)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "to": strings.TrimSpace(body.To)})
	})

	// Shows a project folder in Finder. Only a folder the project's own
	// records name on this machine, so the page cannot open anything else.
	mux.HandleFunc("POST /api/project/{name}/reveal", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Path string `json:"path"`
		}
		_ = readBody(r, &body)
		cfg := loadConfig()
		d, ok := projectDetail(cfg, r.PathValue("name"))
		if !ok {
			sendErr(w, noProject(r.PathValue("name")))
			return
		}
		for _, p := range d.Paths {
			if p.Local && p.Path == body.Path {
				if _, err := runTool(10*time.Second, nil, "open", "-R", p.Path); err != nil {
					sendErr(w, err)
					return
				}
				sendJSON(w, 200, map[string]any{"ok": true})
				return
			}
		}
		sendErr(w, fail("", "that folder is not one of this project's folders on this machine."))
	})

	mux.HandleFunc("POST /api/project/{name}/hide", func(w http.ResponseWriter, r *http.Request) {
		if err := hideProject(loadConfig(), r.PathValue("name"), false); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	mux.HandleFunc("PUT /api/project/{name}/roadmap", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Roadmap string `json:"roadmap"`
			Drafted bool   `json:"drafted"` // the AI's draft, saved by the user
		}
		err := readBody(r, &body)
		if err == nil {
			by, action := byYou, "edited"
			if body.Drafted {
				by, action = byAI, "drafted"
			}
			err = saveRoadmap(loadConfig(), r.PathValue("name"), body.Roadmap, by, action)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	// Returns a draft for the user to review; nothing is saved here.
	mux.HandleFunc("POST /api/project/{name}/roadmap/draft", func(w http.ResponseWriter, r *http.Request) {
		building.Lock()
		defer building.Unlock()
		draft, err := draftRoadmap(loadConfig(), r.PathValue("name"))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "roadmap": draft})
	})

	mux.HandleFunc("GET /api/summaries", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"periods": listPeriods()})
	})

	mux.HandleFunc("GET /api/summary/{period}", func(w http.ResponseWriter, r *http.Request) {
		p, err := parsePeriod(r.PathValue("period"))
		if err != nil {
			sendErr(w, err)
			return
		}
		raw, rerr := os.ReadFile(summaryPath(p.Name))
		sendJSON(w, 200, map[string]any{"period": p, "exists": rerr == nil, "summary": string(raw), "reports": len(p.reportDays())})
	})

	mux.HandleFunc("PUT /api/summary/{period}", func(w http.ResponseWriter, r *http.Request) {
		p, err := parsePeriod(r.PathValue("period"))
		var body struct {
			Summary string `json:"summary"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err == nil && strings.TrimSpace(body.Summary) == "" {
			err = usageErr("", "the summary is empty; nothing was saved.")
		}
		if err == nil {
			err = saveTracked(summaryPath(p.Name), strings.TrimRight(body.Summary, "\n")+"\n", byYou, "edited", "")
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	mux.HandleFunc("POST /api/summary/{period}/build", func(w http.ResponseWriter, r *http.Request) {
		p, err := parsePeriod(r.PathValue("period"))
		var body struct {
			Force bool `json:"force"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		var res map[string]any
		if err == nil {
			building.Lock()
			res, err = buildSummary(loadConfig(), p, body.Force)
			building.Unlock()
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})

	mux.HandleFunc("GET /api/update", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, cachedUpdate(loadConfig()))
	})

	mux.HandleFunc("POST /api/update/check", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, checkUpdate(loadConfig()))
	})

	// Starts the update and answers at once: the update restarts this server.
	mux.HandleFunc("POST /api/update/install", func(w http.ResponseWriter, r *http.Request) {
		if err := startUpdate(); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "started": true})
	})

	letterRoutes(mux, &building)

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"checks": doctor(cfg, false), "home": homeDir(), "host": cfg.Host, "role": cfg.Role})
	})
	// Asks the model one word, from this process: on a server it is the
	// only place that has what the AI command line signs in with.
	mux.HandleFunc("POST /api/status/model", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"check": modelCheck(loadConfig())})
	})

	mux.HandleFunc("GET /api/instructions", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := os.ReadFile(instructionsPath())
		sendJSON(w, 200, map[string]any{"instructions": string(raw)})
	})

	mux.HandleFunc("PUT /api/instructions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Instructions string `json:"instructions"`
		}
		err := readBody(r, &body)
		if err == nil {
			// Saving an empty box means going back to the built-in rules.
			if text := strings.TrimSpace(body.Instructions); text == "" {
				if rmErr := os.Remove(instructionsPath()); rmErr != nil && !os.IsNotExist(rmErr) {
					err = rmErr
				}
			} else {
				err = writeFile(instructionsPath(), []byte(text+"\n"))
			}
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"settings": configKeys(loadConfig())})
	})

	mux.HandleFunc("PUT /api/config", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Key   string `json:"key"`
			Value string `json:"value"`
			Op    string `json:"op"` // set (default), add or rm, for list settings
		}
		err := readBody(r, &body)
		cfg := loadConfig()
		if body.Op == "" {
			body.Op = "set"
		}
		if err == nil && body.Op != "set" && body.Op != "add" && body.Op != "rm" {
			err = usageErr("", "op must be set, add or rm")
		}
		if err == nil {
			err = configSet(&cfg, body.Key, body.Value, body.Op)
		}
		if err == nil {
			err = saveConfig(cfg)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		// The port is not re-registered from here: doing so would restart the
		// server in the middle of answering. The time is safe to update.
		if _, err := refreshSchedule(cfg, body.Key); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "settings": configKeys(cfg)})
	})

	return guard(port, hub)
}

func cmdServe(c *Ctx) (any, string, error) {
	migrateTheme()
	cfg := loadConfig()
	port := cfg.Port
	if v := c.Str("port"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, "", usageErr("", "--port needs a number, not %q.", v)
		}
		port = n
	}
	addr := listenAddr(cfg, port)
	if cfg.Listen != "local" {
		ensureToken(&cfg)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", fail("pick another with `daybook config set port <n>`, or it may already be running: `daybook doctor`",
			"cannot listen on port %d: %v", port, err)
	}
	fmt.Fprintf(os.Stderr, "daybook is serving %s\n", pageURL(port))
	switch cfg.Listen {
	case "lan":
		fmt.Fprintf(os.Stderr, "and on the network: %s (with the access code; see Settings)\n", strings.Join(lanAddresses(port), ", "))
	case "public":
		fmt.Fprintf(os.Stderr, "for everyone who has the access link: `daybook access` prints it\n")
	}
	go tend()
	srv := &http.Server{Handler: newServer(port)}
	// Told to stop (docker stop, systemd, launchd, Ctrl-C), it finishes what
	// it is answering, for a few seconds at most. Files are replaced whole, so
	// being cut off loses nothing either; this is for the ones waiting.
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	stopped := make(chan struct{})
	go func() {
		<-stop
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if srv.Shutdown(ctx) != nil {
			_ = srv.Close()
		}
		close(stopped)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return nil, "", err
	}
	<-stopped
	return nil, "", nil
}
