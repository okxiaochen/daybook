package main

import (
	"bytes"
	"crypto/subtle"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// A share is a link that shows one thing to whoever holds it, without a
// sign-in: a brief, a day's journal entry, or a day's work report. It only
// reads, it shows that one thing and its files and nothing else of the hub,
// it shows it as it is now, and it stops when its time runs out or the user
// takes it back. Only the user makes one, on the page or at the hub's own
// command line: publishing is not a thing an agent decides. Only the hash of
// the link's secret is kept.

const (
	shareBrief   = "brief"
	shareJournal = "journal"
	shareReport  = "report"
	maxShares    = 200
	maxShareDays = 365
)

type Share struct {
	ID    string `json:"id"`
	Hash  string `json:"hash,omitempty"`
	Kind  string `json:"kind"`
	Ref   string `json:"ref"`   // a brief's id, or a date
	Title string `json:"title"` // as it was when shared, for the list
	// Label is the user's own note about the link: who it went to, where it
	// was posted. It is theirs alone; whoever opens the link never sees it.
	Label      string    `json:"label,omitempty"`
	Created    time.Time `json:"created_at"`
	Expires    time.Time `json:"expires_at,omitzero"` // zero: until taken back
	Views      int       `json:"views"`
	LastViewed time.Time `json:"last_viewed_at,omitzero"`
}

var shareSecretRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func sharesPath() string { return filepath.Join(homeDir(), "shares.json") }

func loadShares() []Share {
	var list []Share
	readJSONFile(sharesPath(), &list)
	return list
}

func (s Share) live(now time.Time) bool { return s.Expires.IsZero() || now.Before(s.Expires) }

// changeShares rewrites the list under the hub's lock. A share that ran out
// more than a month ago is dropped from it.
func changeShares(change func(*[]Share) error) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	list := loadShares()
	kept := list[:0]
	for _, s := range list {
		if s.Expires.IsZero() || time.Since(s.Expires) < 30*24*time.Hour {
			kept = append(kept, s)
		}
	}
	list = kept
	if err := change(&list); err != nil {
		return err
	}
	return writeJSON(sharesPath(), list)
}

// shareTitle says what a share shows, or that there is nothing to share.
func shareTitle(kind, ref string) (string, error) {
	switch kind {
	case shareBrief:
		b, err := readBrief(ref)
		if err != nil {
			return "", err
		}
		return b.Title, nil
	case shareJournal:
		if !isoDateRe.MatchString(ref) {
			return "", usageErr("", "a journal entry is named by its date, not %q.", ref)
		}
		d := readJournalDay(ref, "")
		if !d.Entry.Exists {
			return "", fail("write the day up first", "there is no journal entry for %s to share.", ref)
		}
		if d.Entry.Title != "" {
			return d.Entry.Title, nil
		}
		return ref, nil
	case shareReport:
		if !isoDateRe.MatchString(ref) || !fileExists(reportPath(ref)) {
			return "", fail("", "there is no report for %q to share.", ref)
		}
		return ref, nil
	}
	return "", usageErr("", "what is shared is a brief, a journal entry or a report, not %q.", kind)
}

// cleanLabel makes one short line of a link's label.
func cleanLabel(s string) string { return cut(strings.Join(strings.Fields(s), " "), 60) }

// labelShare changes the user's note about a link, or with "" removes it.
func labelShare(id, label, by string) (Share, error) {
	if !trusted(by) {
		return Share{}, fail("", "a share link is the user's to label.")
	}
	var out Share
	found := false
	err := changeShares(func(list *[]Share) error {
		for i := range *list {
			if (*list)[i].ID == id {
				(*list)[i].Label = cleanLabel(label)
				out, found = (*list)[i], true
			}
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	if !found {
		return out, fail("daybook share list", "there is no share %q.", id)
	}
	audit(by, "share.label", id, out.Label)
	return out, nil
}

// addShare makes a link. days 0 means until it is taken back.
func addShare(kind, ref, label string, days int, by string) (Share, string, error) {
	if !trusted(by) {
		return Share{}, "", fail("tell the user to press Share on the page", "a share link is made only by the user.")
	}
	if days < 0 || days > maxShareDays {
		return Share{}, "", usageErr("", "a link lasts from 1 to %d days, or 0 for until it is taken back.", maxShareDays)
	}
	title, err := shareTitle(kind, ref)
	if err != nil {
		return Share{}, "", err
	}
	secret := randomHex(16)
	s := Share{ID: "shr_" + newID(), Hash: hashToken(secret), Kind: kind, Ref: ref, Title: title, Label: cleanLabel(label), Created: time.Now()}
	if days > 0 {
		s.Expires = s.Created.AddDate(0, 0, days)
	}
	err = changeShares(func(list *[]Share) error {
		live := 0
		for _, x := range *list {
			if x.live(time.Now()) {
				live++
			}
		}
		if live >= maxShares {
			return fail("take back the ones no longer needed", "there are %d share links already.", maxShares)
		}
		*list = append(*list, s)
		return nil
	})
	if err != nil {
		return Share{}, "", err
	}
	until := "until taken back"
	if days > 0 {
		until = fmt.Sprintf("for %d day(s)", days)
	}
	if s.Label != "" {
		until += ", " + s.Label
	}
	audit(by, "share.add", s.ID, kind+" "+ref+", "+until)
	return s, secret, nil
}

func removeShare(id, by string) error {
	found := false
	err := changeShares(func(list *[]Share) error {
		kept := (*list)[:0]
		for _, s := range *list {
			if s.ID == id {
				found = true
				continue
			}
			kept = append(kept, s)
		}
		*list = kept
		return nil
	})
	if err != nil {
		return err
	}
	if !found {
		return fail("daybook share list", "there is no share %q.", id)
	}
	audit(by, "share.rm", id, "")
	return nil
}

// findShare looks a link's secret up. One that ran out is not found.
func findShare(secret string) (Share, bool) {
	if !shareSecretRe.MatchString(secret) {
		return Share{}, false
	}
	hash := hashToken(secret)
	for _, s := range loadShares() {
		if subtle.ConstantTimeCompare([]byte(s.Hash), []byte(hash)) == 1 {
			return s, s.live(time.Now())
		}
	}
	return Share{}, false
}

// sharedFiles are the files a share may hand out: the ones its page shows.
func sharedFiles(s Share) map[string]AttachmentRef {
	files := map[string]AttachmentRef{}
	switch s.Kind {
	case shareBrief:
		if b, err := readBrief(s.Ref); err == nil {
			for _, a := range b.Attachments {
				files[a.ID] = a
			}
		}
	case shareJournal:
		// What the entry was written from, not what is still waiting.
		for _, m := range readJournalDay(s.Ref, "").Material {
			if !m.Pending {
				for _, f := range m.Files {
					files[f.ID] = f
				}
			}
		}
	}
	return files
}

// sharedContent is what the link's page is drawn from: that one thing, and
// nothing that says where it sits in the hub.
func sharedContent(s Share) (map[string]any, error) {
	gone := &CLIError{Msg: "what this link showed is no longer there.", Code: exitFailure, HTTP: http.StatusGone}
	res := map[string]any{"kind": s.Kind, "expires_at": nil}
	if !s.Expires.IsZero() {
		res["expires_at"] = s.Expires
	}
	switch s.Kind {
	case shareBrief:
		b, err := readBrief(s.Ref)
		if err != nil {
			return nil, gone
		}
		b = shareVeiled(b)
		brief := map[string]any{"title": b.Title, "sections": b.Sections, "checklist": b.Checklist, "attachments": b.Attachments, "tags": b.Tags, "updated_at": b.Updated}
		if !b.Deadline.IsZero() {
			brief["deadline"] = b.Deadline
		}
		if len(b.DateRange) == 2 {
			brief["date_range"] = b.DateRange
		}
		if b.Cover != "" {
			brief["cover"] = b.Cover
		}
		res["title"], res["brief"] = b.Title, brief
	case shareJournal:
		d := readJournalDay(s.Ref, "")
		if !d.Entry.Exists {
			return nil, gone
		}
		// The files only: what was jotted down stays with the user.
		material := []map[string]any{}
		for _, m := range d.Material {
			if !m.Pending && len(m.Files) > 0 {
				material = append(material, map[string]any{"files": m.Files, "pending": false})
			}
		}
		res["title"], res["date"] = d.Entry.Title, s.Ref
		res["day"] = map[string]any{"date": s.Ref, "entry": map[string]any{"exists": true, "title": d.Entry.Title, "text_md": d.Entry.Text}, "material": material}
	case shareReport:
		raw, err := os.ReadFile(reportPath(s.Ref))
		if err != nil {
			return nil, gone
		}
		res["title"], res["date"], res["text_md"] = s.Ref, s.Ref, string(raw)
		res["day_title"] = reportTitle(string(raw))
	}
	return res, nil
}

func (s Share) public(base string) map[string]any {
	m := map[string]any{"id": s.ID, "kind": s.Kind, "ref": s.Ref, "title": s.Title, "created_at": s.Created, "views": s.Views, "live": s.live(time.Now())}
	if !s.Expires.IsZero() {
		m["expires_at"] = s.Expires
	}
	if !s.LastViewed.IsZero() {
		m["last_viewed_at"] = s.LastViewed
	}
	if s.Label != "" {
		m["label"] = s.Label
	}
	return m
}

func noteView(id string) {
	_ = changeShares(func(list *[]Share) error {
		for i := range *list {
			if (*list)[i].ID == id {
				(*list)[i].Views++
				(*list)[i].LastViewed = time.Now()
			}
		}
		return nil
	})
}

const shareGone = `<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="robots" content="noindex"><title>Daybook</title>
<style>:root{color-scheme:light dark}body{font:16px/1.6 -apple-system,system-ui,sans-serif;max-width:420px;margin:96px auto;padding:0 24px;text-align:center}p{opacity:.7}</style>
<h2>这个链接已经失效</h2><p>它过期了，或者被分享的人收回了。</p><h2>This link no longer works</h2><p>It ran out, or the person who shared it took it back.</p>`

// shareHead is the title a shared page carries in its source. Whatever draws
// a preview of a link (Messages, a chat app) reads that and runs no script.
// It says the title and the day, and nothing of the text: a preview stands
// in a conversation whether or not anybody opens the link.
func shareHead(s Share) string {
	res, err := sharedContent(s)
	if err != nil {
		return "<title>Daybook</title>"
	}
	title, _ := res["day_title"].(string)
	if title == "" {
		title, _ = res["title"].(string)
	}
	day, _ := res["date"].(string)
	if title == "" {
		title = day
	}
	if title = cut(strings.TrimSpace(title), 120); title == "" {
		title = "Daybook"
	}
	head := "<title>" + html.EscapeString(title) + "</title>"
	tag := func(name, value string) {
		head += `<meta property="` + name + `" content="` + html.EscapeString(value) + `">`
	}
	tag("og:title", title)
	tag("og:type", "article")
	tag("og:site_name", "Daybook")
	if day != "" && day != title {
		tag("og:description", day)
	}
	return head
}

func shareRoutes(mux *hubMux) {
	// What anybody with the link reaches. Nothing here reads a cookie or a
	// token, so being signed in changes nothing about what a link shows.
	headers := func(w http.ResponseWriter) {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
	}
	mux.open("GET /s/{secret}", func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		secret := r.PathValue("secret")
		s, ok := findShare(secret)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, shareGone)
			return
		}
		// The page, with its stylesheet and icon asked for under the link:
		// the usual addresses need a sign-in.
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-src 'self'; frame-ancestors 'none'")
		page := bytes.Replace(indexHTML, []byte(`<link rel="stylesheet" href="/theme.css">`), []byte(`<link rel="stylesheet" href="/s/`+secret+`/theme.css"><meta name="robots" content="noindex">`), 1)
		page = bytes.Replace(page, []byte(`<link rel="manifest" href="/manifest.webmanifest" crossorigin="use-credentials">`), nil, 1)
		page = bytes.Replace(page, []byte(`<link rel="icon" type="image/png" href="/favicon.png?v=2">`), []byte(`<link rel="icon" type="image/png" href="/s/`+secret+`/favicon.png">`), 1)
		page = bytes.Replace(page, []byte(`<link rel="apple-touch-icon" href="/apple-touch-icon.png">`), nil, 1)
		page = bytes.Replace(page, []byte("<title>Daybook</title>"), []byte(shareHead(s)), 1)
		_, _ = w.Write(page)
	})
	mux.open("GET /s/{secret}/theme.css", func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		if _, ok := findShare(r.PathValue("secret")); !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		_, _ = io.WriteString(w, activeTheme(loadConfig()).sheet())
	})
	mux.open("GET /s/{secret}/theme/scene", func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		if _, ok := findShare(r.PathValue("secret")); !ok {
			http.NotFound(w, r)
			return
		}
		serveScene(w, r)
	})
	mux.open("GET /s/{secret}/favicon.png", func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		if _, ok := findShare(r.PathValue("secret")); !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(faviconPNG)
	})
	mux.open("GET /s/{secret}/data", func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		s, ok := findShare(r.PathValue("secret"))
		if !ok {
			sendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "this link no longer works."})
			return
		}
		res, err := sharedContent(s)
		if err != nil {
			sendErr(w, err)
			return
		}
		noteView(s.ID)
		cfg := loadConfig()
		res["ui_language"], res["appearance"] = cfg.UILanguage, cfg.Appearance
		sendJSON(w, 200, res)
	})
	mux.open("GET /s/{secret}/files/{id}", func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		s, ok := findShare(r.PathValue("secret"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		id := r.PathValue("id")
		if _, shown := sharedFiles(s)[id]; !shown {
			http.NotFound(w, r)
			return
		}
		m, ok := attachmentMeta(id)
		if !ok {
			http.NotFound(w, r)
			return
		}
		// Asked for again each time, so that a link taken back shows no more.
		w.Header().Set("Cache-Control", "private, no-cache")
		serveAttachment(w, r, m)
	})

	// Every file of a shared brief in one archive.
	mux.open("GET /s/{secret}/files.zip", func(w http.ResponseWriter, r *http.Request) {
		headers(w)
		s, ok := findShare(r.PathValue("secret"))
		if !ok || s.Kind != shareBrief {
			http.NotFound(w, r)
			return
		}
		b, err := readBrief(s.Ref)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		serveZip(w, b.Title, b.Attachments)
	})

	// The user's own: making, listing and taking back. No token and no guest
	// reaches these.
	mux.HandleFunc("GET /api/shares", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		list := []map[string]any{}
		for _, s := range loadShares() {
			if (q.Get("kind") == "" || (s.Kind == q.Get("kind") && s.Ref == q.Get("ref"))) && (s.live(time.Now()) || q.Get("kind") == "") {
				list = append(list, s.public(""))
			}
		}
		for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
			list[i], list[j] = list[j], list[i]
		}
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"shares": list, "reachable": cfg.Listen == "public" || strings.TrimSpace(cfg.PublicURL) != ""})
	})
	mux.HandleFunc("POST /api/shares", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Kind  string `json:"kind"`
			Ref   string `json:"ref"`
			Days  int    `json:"days"`
			Label string `json:"label"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		s, secret, err := addShare(body.Kind, body.Ref, body.Label, body.Days, byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "share": s.public(""), "link": requestBase(r, loadConfig()) + "/s/" + secret})
	})
	mux.HandleFunc("PATCH /api/shares/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Label string `json:"label"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		s, err := labelShare(r.PathValue("id"), body.Label, byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "share": s.public("")})
	})
	mux.HandleFunc("DELETE /api/shares/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := removeShare(r.PathValue("id"), byYou); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}

func shareCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"share", "add"},
			Summary: "Make a link that shows one brief, journal entry or report to whoever has it",
			Discussion: "The link needs no sign-in and only reads. It shows that one thing as it is now, with its files, and nothing else of this Daybook. " +
				"It is printed once: only its hash is kept. It works for others only if this Daybook can be reached from where they are.",
			Args: []Arg{{Name: "what", Summary: "A brief's id, or journal:<date>, or report:<date>."}},
			Opts: []Opt{{Name: "days", Value: "n", Summary: "How long it works. Default 7; 0 is until it is taken back."},
				{Name: "label", Value: "text", Summary: "A note of your own about this link: who it is for, where it is posted. Only you see it."}},
			Examples: []string{`daybook share add brief_0a1b2c3d4e5f --days 30 --label "family chat"`, "daybook share add journal:2026-12-28", "daybook share add report:2026-12-29 --days 1"},
			Run: func(c *Ctx) (any, string, error) {
				kind, ref := shareBrief, c.Arg(0)
				if k, rest, ok := strings.Cut(ref, ":"); ok {
					kind, ref = k, rest
				}
				days := 7
				if c.Has("days") {
					if _, err := fmt.Sscan(c.Str("days"), &days); err != nil {
						return nil, "", usageErr("", "--days needs a number, not %q.", c.Str("days"))
					}
				}
				s, secret, err := addShare(kind, ref, c.Str("label"), days, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				link := baseURL(loadConfig()) + "/s/" + secret
				res := s.public("")
				res["link"] = link
				return res, "Anyone with this link can read " + s.Title + ":\n  " + link + "\nTake it back with: daybook share rm " + s.ID, nil
			},
		},
		{
			Path:    []string{"share", "list"},
			Summary: "The links that were made, and whether each still works",
			Run: func(c *Ctx) (any, string, error) {
				var b strings.Builder
				list := []map[string]any{}
				for _, s := range loadShares() {
					list = append(list, s.public(""))
					state := "until taken back"
					if !s.Expires.IsZero() {
						state = "until " + s.Expires.Local().Format("2006-01-02 15:04")
					}
					if !s.live(time.Now()) {
						state = "ran out"
					}
					label := ""
					if s.Label != "" {
						label = "  [" + s.Label + "]"
					}
					fmt.Fprintf(&b, "%s  %-8s %-24s %s, opened %d time(s)%s\n", s.ID, s.Kind, cut(s.Title, 24), state, s.Views, label)
				}
				if len(list) == 0 {
					b.WriteString("Nothing is shared.\n")
				}
				return map[string]any{"shares": list}, strings.TrimRight(b.String(), "\n"), nil
			},
		},
		{
			Path:     []string{"share", "label"},
			Summary:  "Note what a link is for: who has it, where it is posted",
			Args:     []Arg{{Name: "id", Summary: "The share's id, from `daybook share list`."}, {Name: "label", Summary: "The note. \"\" removes it.", Optional: true}},
			Examples: []string{`daybook share label shr_0a1b2c3d4e5f "sent to Mom"`},
			Run: func(c *Ctx) (any, string, error) {
				s, err := labelShare(c.Arg(0), c.Arg(1), cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "share": s.public("")}, s.ID + "  " + s.Label, nil
			},
		},
		{
			Path:    []string{"share", "rm"},
			Summary: "Take a link back: it stops working at once",
			Args:    []Arg{{Name: "id", Summary: "The share's id, from `daybook share list`."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := removeShare(c.Arg(0), cliAuthor()); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Taken back.", nil
			},
		},
	}
}
