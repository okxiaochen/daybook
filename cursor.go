package main

import (
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Cursor keeps every chat in one SQLite database, and which folder a chat
// belongs to in another per workspace. Both are internal to Cursor, so what
// does not look as expected is skipped. They are opened read-only, through the
// sqlite3 command, which macOS ships.

func cursorUserDir() string {
	h, _ := os.UserHomeDir()
	if runtime.GOOS == "darwin" {
		return filepath.Join(h, "Library", "Application Support", "Cursor", "User")
	}
	return filepath.Join(h, ".config", "Cursor", "User")
}

func cursorDB() string {
	return filepath.Join(cursorUserDir(), "globalStorage", "state.vscdb")
}

// sqliteRows runs one query on a database it never writes to.
func sqliteRows(db, query string, into any) error {
	out, err := runTool(60*time.Second, nil, "sqlite3", "-readonly", "-json", db, query)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil // no rows
	}
	return json.Unmarshal(out, into)
}

// writtenSince reports whether a database, or its write-ahead log, changed
// after t.
func writtenSince(db string, t time.Time) bool {
	for _, p := range []string{db, db + "-wal"} {
		if st, err := os.Stat(p); err == nil && !st.ModTime().Before(t) {
			return true
		}
	}
	return false
}

// folderOf turns what Cursor stores, a file URI or a path, into a folder. A
// .code-workspace file stands for the folder it is in.
func folderOf(s string) string {
	if u, err := url.Parse(s); err == nil && u.Scheme == "file" {
		s = u.Path
	}
	if !filepath.IsAbs(s) {
		return "" // a remote window
	}
	if strings.HasSuffix(s, ".code-workspace") {
		s = filepath.Dir(s)
	}
	return s
}

// cursorFolders maps chats to the folder of the workspace that lists them.
func cursorFolders() map[string]string {
	out := map[string]string{}
	files, _ := filepath.Glob(filepath.Join(cursorUserDir(), "workspaceStorage", "*", "workspace.json"))
	for _, f := range files {
		var ws struct {
			Folder    string `json:"folder"`
			Workspace string `json:"workspace"`
		}
		raw, err := os.ReadFile(f)
		if err != nil || json.Unmarshal(raw, &ws) != nil {
			continue
		}
		dir := folderOf(ws.Folder + ws.Workspace)
		if dir == "" {
			continue
		}
		var rows []struct {
			ID string `json:"id"`
		}
		_ = sqliteRows(filepath.Join(filepath.Dir(f), "state.vscdb"),
			`select json_extract(c.value,'$.composerId') as id from ItemTable i, json_each(i.value,'$.allComposers') c where i.key='composer.composerData' and json_valid(i.value)`, &rows)
		for _, r := range rows {
			out[r.ID] = dir
		}
	}
	return out
}

func collectCursor(cfg Config, from, to time.Time) ([]Session, SourceStatus) {
	if cfg.disabled("cursor") {
		return nil, SourceStatus{State: "skipped", Detail: "disabled in config"}
	}
	db := cursorDB()
	if !fileExists(db) {
		return nil, SourceStatus{State: "skipped", Detail: "no Cursor chats at " + db}
	}
	if _, err := exec.LookPath("sqlite3"); err != nil {
		return nil, SourceStatus{State: "skipped", Detail: "sqlite3 is not installed; Cursor's chats cannot be read"}
	}
	if !writtenSince(db, from) {
		return nil, SourceStatus{State: "ok"}
	}
	const stamp = "2006-01-02T15:04:05.000Z"
	var rows []struct {
		Chat string `json:"chat"`
		At   string `json:"at"`
		Text string `json:"text"`
		Dir  string `json:"dir"`
	}
	// Type 1 is what the user typed. Chats from before late 2025 carry no
	// times and cannot be put on a day.
	err := sqliteRows(db, `select substr(key,10,instr(substr(key,10),':')-1) as chat, json_extract(value,'$.createdAt') as at,
		substr(json_extract(value,'$.text'),1,8000) as text, json_extract(value,'$.workspaceUris[0]') as dir
		from cursorDiskKV where key>='bubbleId:' and key<'bubbleId;' and json_valid(value) and json_extract(value,'$.type')=1
		and typeof(json_extract(value,'$.createdAt'))='text'
		and json_extract(value,'$.createdAt')>='`+from.UTC().Format(stamp)+`' and json_extract(value,'$.createdAt')<'`+to.UTC().Format(stamp)+`'
		order by at`, &rows)
	if err != nil {
		return nil, SourceStatus{State: "error", Detail: err.Error()}
	}
	if len(rows) == 0 {
		return nil, SourceStatus{State: "ok"}
	}
	// Older versions have no such table, and no chats started by an agent.
	var heads []struct {
		ID  string `json:"id"`
		Sub int    `json:"sub"`
		Dir string `json:"dir"`
	}
	_ = sqliteRows(db, `select composerId as id, coalesce(isSubagent,0) as sub, json_extract(value,'$.workspaceIdentifier.uri.fsPath') as dir from composerHeaders where json_valid(value)`, &heads)
	folders, sub := cursorFolders(), map[string]bool{}
	for _, h := range heads {
		sub[h.ID] = h.Sub != 0
		if folders[h.ID] == "" {
			folders[h.ID] = folderOf(h.Dir)
		}
	}
	chats := map[string]*Session{}
	var order []string
	for _, r := range rows {
		t, err := time.Parse(time.RFC3339Nano, r.At)
		text := cleanPrompt(r.Text, cfg.PromptChars)
		if err != nil || text == "" || sub[r.Chat] {
			continue
		}
		s := chats[r.Chat]
		if s == nil {
			s = &Session{ID: r.Chat, Tool: "cursor", Cwd: folders[r.Chat]}
			chats[r.Chat] = s
			order = append(order, r.Chat)
		}
		if s.Cwd == "" {
			s.Cwd = folderOf(r.Dir)
		}
		s.Prompts = append(s.Prompts, Prompt{Time: t, Text: text})
	}
	var out []Session
	for _, id := range order {
		if s, keep := prepareSession(cfg, *chats[id]); keep {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Prompts[0].Time.Before(out[j].Prompts[0].Time) })
	return out, SourceStatus{State: "ok", Count: len(out)}
}

// liveCursor is collectCursor for the page, which asks often: the database
// can be gigabytes, so an answer is good for a minute.
func liveCursor(cfg Config, from, to time.Time) []Session {
	cursorLive.Lock()
	defer cursorLive.Unlock()
	key := cursorDB() + from.String()
	if cursorLive.key != key || time.Since(cursorLive.at) > time.Minute {
		cursorLive.sessions, _ = collectCursor(cfg, from, to)
		cursorLive.key, cursorLive.at = key, time.Now()
	}
	return append([]Session{}, cursorLive.sessions...)
}

var cursorLive struct {
	sync.Mutex
	key      string
	at       time.Time
	sessions []Session
}
