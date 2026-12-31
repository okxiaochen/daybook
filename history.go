package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Every daily report, roadmap and period review keeps a change log: when it
// was written or changed, by whom, and the text of each version, so any
// version can be read again or restored.
//
// The log sits next to the document: days/<date>/history/report.jsonl,
// projects/<name>/history/roadmap.jsonl, summaries/history/<period>.jsonl,
// with one Markdown file per version beside it.

// Who changed a document.
const (
	byAI        = "ai"        // the model, while building
	byDaybook   = "daybook"   // Daybook without a model: the raw material
	byYou       = "you"       // the user, on the page
	byAssistant = "assistant" // the page's chat, which is gone: only on changes it made while it existed
	byCLI       = "cli"       // the command line: the user or an agent
	byUnknown   = "unknown"   // a version from before the log existed
)

// Change is one entry of a document's log.
type Change struct {
	Time    time.Time `json:"t"`
	By      string    `json:"by"`
	Action  string    `json:"action"`            // written, rewritten, appended, edited, drafted, restored, cleared, earlier
	Version string    `json:"version,omitempty"` // file name of the text after this change; empty when cleared
	Chars   int       `json:"chars"`
	Detail  string    `json:"detail,omitempty"`
}

// cliAuthor is who a command-line change is credited to.
func cliAuthor() string { return byCLI }

func historyPaths(doc string) (dir, base string) {
	base = strings.TrimSuffix(filepath.Base(doc), filepath.Ext(doc))
	return filepath.Join(filepath.Dir(doc), "history"), base
}

// saveTracked writes a document and logs the change. Writing the same text
// again logs nothing. A document that existed before the log gets an
// "earlier" entry first, so the version being replaced is never lost.
func saveTracked(path, body, by, action, detail string) error {
	old, oldErr := os.ReadFile(path)
	if oldErr == nil && string(old) == body {
		return nil
	}
	dir, base := historyPaths(path)
	if oldErr == nil && len(readHistory(path)) == 0 {
		if err := logVersion(dir, base, string(old), earlierChange(path, old)); err != nil {
			return err
		}
	}
	if err := writeFile(path, []byte(body)); err != nil {
		return err
	}
	return logVersion(dir, base, body, Change{Time: time.Now(), By: by, Action: action, Detail: detail})
}

// removeTracked deletes a document and logs it, keeping the last version.
func removeTracked(path, by string) error {
	old, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	dir, base := historyPaths(path)
	if len(readHistory(path)) == 0 {
		if err := logVersion(dir, base, string(old), earlierChange(path, old)); err != nil {
			return err
		}
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return appendChange(dir, base, Change{Time: time.Now(), By: by, Action: "cleared"})
}

// earlierChange describes the version found when a document is first
// logged. A daily report whose text still matches its build record was
// written by the build; anything else is credited to no one.
func earlierChange(path string, text []byte) Change {
	c := Change{By: byUnknown, Action: "earlier"}
	if st, err := os.Stat(path); err == nil {
		c.Time = st.ModTime()
	}
	if filepath.Base(path) == "report.md" {
		date := filepath.Base(filepath.Dir(path))
		if meta, ok := readBuildMeta(date); ok && meta.ReportHash == hashOf(text) {
			c.Time, c.By, c.Action = meta.BuiltAt, byAI, "written"
			if meta.Summarizer == "none" {
				c.By = byDaybook
			}
			if meta.Edited {
				c.Action = "appended"
			}
		}
	}
	return c
}

func logVersion(dir, base, text string, c Change) error {
	c.Chars = len([]rune(text))
	stamp := c.Time.Format("20060102-150405.000")
	c.Version = fmt.Sprintf("%s-%s.md", base, stamp)
	// Two saves in the same millisecond must not share a file.
	for i := 2; fileExists(filepath.Join(dir, c.Version)); i++ {
		c.Version = fmt.Sprintf("%s-%s-%d.md", base, stamp, i)
	}
	if err := writeFile(filepath.Join(dir, c.Version), []byte(text)); err != nil {
		return err
	}
	return appendChange(dir, base, c)
}

func appendChange(dir, base string, c Change) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, base+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	line, _ := json.Marshal(c)
	_, err = f.Write(append(line, '\n'))
	return err
}

// readHistory returns a document's log, newest first.
func readHistory(path string) []Change {
	dir, base := historyPaths(path)
	f, err := os.Open(filepath.Join(dir, base+".jsonl"))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []Change
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var c Change
		if json.Unmarshal(sc.Bytes(), &c) == nil {
			out = append([]Change{c}, out...)
		}
	}
	return out
}

// versionText reads one logged version. Only names the log lists are read.
func versionText(path, version string) (string, error) {
	for _, c := range readHistory(path) {
		if c.Version != "" && c.Version == version {
			dir, _ := historyPaths(path)
			raw, err := os.ReadFile(filepath.Join(dir, version))
			return string(raw), err
		}
	}
	return "", fail("daybook history <doc>", "there is no version %q.", version)
}

// docPath resolves a document name: a date, project:<name>, review:<period>
// or letter:<year>.
func docPath(cfg Config, doc string) (string, error) {
	switch {
	case strings.HasPrefix(doc, "project:"):
		name := strings.TrimPrefix(doc, "project:")
		if _, ok := projectStats(cfg)[name]; !ok {
			return "", noProject(name)
		}
		return roadmapPath(name), nil
	case strings.HasPrefix(doc, "review:"):
		p, err := parsePeriod(strings.TrimPrefix(doc, "review:"))
		if err != nil {
			return "", err
		}
		return summaryPath(p.Name), nil
	case strings.HasPrefix(doc, "journal:"):
		date, err := parseDate(strings.TrimPrefix(doc, "journal:"))
		if err != nil {
			return "", err
		}
		return journalPath(date), nil
	case strings.HasPrefix(doc, "letter:"):
		p, err := parseYear(strings.TrimPrefix(doc, "letter:"))
		if err != nil {
			return "", err
		}
		return letterPath(p.Name), nil
	}
	date, err := parseDate(doc)
	if err != nil {
		return "", usageErr("a document is a date, project:<name>, review:<period>, letter:<year> or journal:<date>", "%q is not a document.", doc)
	}
	return reportPath(date), nil
}

func historyCommand() *Cmd {
	return &Cmd{
		Path:    []string{"history"},
		Summary: "Show who changed a daily report, roadmap or review, and when; print or restore an old version.",
		Discussion: "Each change is logged with its time and author: ai (the model, while building), daybook (built without a model), " +
			"you (on the page), cli (the command line: the user or an agent), unknown (from before the log); " +
			"assistant marks a change made by the chat box the page had before 0.1.26. " +
			"Every version's text is kept, so --show prints one and --restore makes it current again (logged as a new change).",
		Args: []Arg{{Name: "doc", Summary: "A date (YYYY-MM-DD, today, yesterday), project:<name> for a roadmap, review:<period>, or letter:<year>."}},
		Opts: []Opt{
			{Name: "show", Value: "version", Summary: "Print that version's text."},
			{Name: "restore", Value: "version", Summary: "Make that version current again."},
		},
		Examples: []string{"daybook history 2026-12-16", "daybook history project:daybook", "daybook history today --restore report-20261219-183100.000.md"},
		Run: func(c *Ctx) (any, string, error) {
			cfg := loadConfig()
			if cfg.joined() {
				return historyOnHub(c)
			}
			path, err := docPath(cfg, c.Arg(0))
			if err != nil {
				return nil, "", err
			}
			if v := c.Str("show"); v != "" {
				text, err := versionText(path, v)
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"version": v, "text": text}, text, nil
			}
			if v := c.Str("restore"); v != "" {
				text, err := versionText(path, v)
				if err != nil {
					return nil, "", err
				}
				if err := saveTracked(path, text, cliAuthor(), "restored", v); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "restored": v}, "Restored " + v, nil
			}
			changes := readHistory(path)
			return map[string]any{"doc": c.Arg(0), "changes": changes}, changesText(changes), nil
		},
	}
}

// changesText is the list of changes, one to a line.
func changesText(changes []Change) string {
	var b strings.Builder
	for _, ch := range changes {
		fmt.Fprintf(&b, "%s  %-9s %-10s %6d chars  %s\n", ch.Time.Local().Format("2006-01-02 15:04"), ch.By, ch.Action, ch.Chars, ch.Version)
	}
	if len(changes) == 0 {
		b.WriteString("No changes logged yet. The log starts with the next change.\n")
	}
	return b.String()
}

// historyOnHub is `daybook history` on a collector: the documents and their
// versions are on the hub. Restoring is reading the version and writing it
// back with the tool for that kind of document.
func historyOnHub(c *Ctx) (any, string, error) {
	doc := c.Arg(0)
	version := c.Str("show")
	if version == "" {
		version = c.Str("restore")
	}
	var res struct {
		Changes []Change `json:"changes"`
		Text    string   `json:"text"`
	}
	if _, err := onHub("get_document_history", map[string]any{"doc": doc, "version": version}, &res); err != nil {
		return nil, "", err
	}
	switch {
	case c.Str("show") != "":
		return map[string]any{"version": version, "text": res.Text}, res.Text, nil
	case c.Str("restore") == "":
		if res.Changes == nil {
			res.Changes = []Change{}
		}
		return map[string]any{"doc": doc, "changes": res.Changes}, changesText(res.Changes), nil
	}
	tool, args := "update_report", map[string]any{"date": doc, "report_md": res.Text}
	switch {
	case strings.HasPrefix(doc, "project:"):
		tool, args = "write_roadmap", map[string]any{"name": strings.TrimPrefix(doc, "project:"), "roadmap_md": res.Text}
	case strings.HasPrefix(doc, "review:"):
		tool, args = "write_summary", map[string]any{"period": strings.TrimPrefix(doc, "review:"), "summary_md": res.Text}
	case strings.HasPrefix(doc, "journal:"), strings.HasPrefix(doc, "letter:"):
		return nil, "", notAllowedHere("an entry of the journal or a letter is restored on the hub or on its page.")
	}
	if _, err := onHub(tool, args, nil); err != nil {
		return nil, "", err
	}
	return map[string]any{"ok": true, "restored": version}, "Restored " + version, nil
}

func historyRoutes(mux *http.ServeMux) {
	resolve := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		path, err := docPath(loadConfig(), r.URL.Query().Get("doc"))
		if err != nil {
			sendErr(w, err)
			return "", false
		}
		return path, true
	}
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		path, ok := resolve(w, r)
		if !ok {
			return
		}
		changes := readHistory(path)
		if changes == nil {
			changes = []Change{}
		}
		sendJSON(w, 200, map[string]any{"changes": changes})
	})
	mux.HandleFunc("GET /api/history/version", func(w http.ResponseWriter, r *http.Request) {
		path, ok := resolve(w, r)
		if !ok {
			return
		}
		text, err := versionText(path, r.URL.Query().Get("v"))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"text": text})
	})
	mux.HandleFunc("POST /api/history/restore", func(w http.ResponseWriter, r *http.Request) {
		path, ok := resolve(w, r)
		if !ok {
			return
		}
		v := r.URL.Query().Get("v")
		text, err := versionText(path, v)
		if err == nil {
			err = saveTracked(path, text, byYou, "restored", v)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}
