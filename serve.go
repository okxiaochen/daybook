package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

//go:embed web/touch-icon.png
var touchIconPNG []byte

//go:embed web/favicon.png
var faviconPNG []byte

// The page is served on localhost only. Two things keep other web pages in
// the same browser from using it: the Host header must name localhost (so a
// rebound DNS name is refused), and every write must carry a custom header,
// which a cross-site form or simple request cannot set.
func guard(port int, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Fetched by the system for the home screen, not by the page.
		if r.Method == http.MethodGet && r.URL.Path == touchIconPath {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "max-age=86400")
			_, _ = w.Write(touchIconPNG)
			return
		}
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		// This computer, by name localhost: always. Anything else (another
		// device, or a page that rebound a DNS name) needs network access
		// switched on and the access code; the code's cookie is bound to the
		// address it was given for, so a rebound name never has it.
		if !(isLocalHost(host) && fromLoopback(r)) && !lanAllowed(w, r) {
			if w.Header().Get("Location") != "" {
				return // lanAllowed redirected after taking the code
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(lockedPage))
			return
		}
		if r.Method != http.MethodGet && r.Header.Get("X-Daybook") != "1" {
			http.Error(w, "missing X-Daybook header", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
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
	mux := http.NewServeMux()
	// One build at a time: two would call the model twice for the same day.
	var building sync.Mutex

	themeRoutes(mux)
	issueRoutes(mux)
	effortRoutes(mux)
	homeRoutes(mux)
	historyRoutes(mux)
	proposalRoutes(mux)
	uploadRoutes(mux)
	lanRoutes(mux, port)
	page := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		// Nothing on the page, a theme included, may reach the internet: a
		// stylesheet could otherwise send what is on the page elsewhere.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-ancestors 'none'")
		_, _ = w.Write(indexHTML)
	}
	// Every page address serves the same page, which then opens what the
	// address names; see route() in index.html.
	for _, p := range []string{"GET /{$}", "GET /day/{date}", "GET /project/{name...}", "GET /review/{period}", "GET /status", "GET /settings", "GET /search", "GET /analysis"} {
		mux.HandleFunc(p, page)
	}

	mux.HandleFunc("GET /api/days", func(w http.ResponseWriter, r *http.Request) {
		type day struct {
			Date   string `json:"date"`
			Report bool   `json:"report"`
		}
		today := time.Now().Format(dateFmt)
		days := []day{}
		seenToday := false
		for _, d := range listDays() {
			if d == today {
				seenToday = true
			}
			days = append(days, day{d, fileExists(reportPath(d))})
		}
		if !seenToday {
			days = append([]day{{today, false}}, days...)
		}
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"today": today, "days": days, "host": cfg.Host, "version": Version, "uiLanguage": cfg.UILanguage, "appearance": cfg.Appearance, "binary": selfForUpdate(), "project": projectURL(cfg)})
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

	mux.HandleFunc("POST /api/day/{date}/notes", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		var body struct {
			Text string `json:"text"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		if err == nil && strings.TrimSpace(body.Text) == "" {
			err = usageErr("", "the note is empty.")
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		n := Note{ID: newID(), Time: time.Now(), Text: strings.TrimSpace(body.Text)}
		if date != n.Time.Format(dateFmt) {
			n.Date = date
		}
		if err := appendJSONL(notesPath(), n); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "id": n.ID})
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
	// previous report left open.
	mux.HandleFunc("GET /api/glance", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		today := time.Now().Format(dateFmt)
		sendJSON(w, 200, map[string]any{
			"today":     today,
			"activity":  todayActivity(cfg),
			"carryover": carryover(today),
			"notes":     dayNotes(cfg, today),
		})
	})

	mux.HandleFunc("POST /api/carryover/{date}/{id}", func(w http.ResponseWriter, r *http.Request) {
		date, err := pathDate(r)
		var body struct {
			Action string `json:"action"`
		}
		if err == nil {
			err = readBody(r, &body)
		}
		var res map[string]any
		if err == nil {
			res, err = resolveCarry(loadConfig(), date, r.PathValue("id"), body.Action)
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

	mux.HandleFunc("POST /api/todo", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Text string `json:"text"`
		}
		err := readBody(r, &body)
		if err == nil && strings.TrimSpace(body.Text) == "" {
			err = usageErr("", "the to-do is empty.")
		}
		var res map[string]any
		if err == nil {
			res, err = addTodo(loadConfig(), strings.TrimSpace(body.Text))
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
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
	chatRoutes(mux)

	mux.HandleFunc("GET /api/status", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"checks": doctor(cfg, false), "home": homeDir()})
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

	return guard(port, mux)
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
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	if cfg.Listen == "lan" || port < 1024 {
		// macOS lets anyone listen on a low port only on every address; the
		// guard still refuses other devices unless network access is on.
		addr = fmt.Sprintf(":%d", port)
	}
	if cfg.Listen == "lan" {
		ensureToken(&cfg)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", fail("pick another with `daybook config set port <n>`, or it may already be running: `daybook doctor`",
			"cannot listen on port %d: %v", port, err)
	}
	fmt.Fprintf(os.Stderr, "daybook is serving %s\n", pageURL(port))
	if cfg.Listen == "lan" {
		fmt.Fprintf(os.Stderr, "and on the network: %s (with the access code; see Settings)\n", strings.Join(lanAddresses(port), ", "))
	}
	return nil, "", http.Serve(ln, newServer(port))
}
