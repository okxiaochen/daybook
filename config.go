package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Remote is a machine the hub pulls from over ssh.
type Remote struct {
	Name   string `json:"name"`
	Target string `json:"target"` // user@host, or an ssh config alias
	Bin    string `json:"bin"`    // path of daybook on the remote
}

// Config is everything a person or an agent can change. Every field except
// Remotes is reachable through `daybook config`; the `help` tag is what
// `config list` prints.
type Config struct {
	Role        string   `json:"role" help:"hub (collects, writes reports, serves the page) or collector (only gathers, a hub pulls from it)"`
	Host        string   `json:"host" help:"name this machine is shown under in reports"`
	UILanguage  string   `json:"ui_language" help:"language of the web page and the menu bar: zh, en, or auto to follow the system"`
	Language    string   `json:"language" help:"report language, e.g. zh, en; auto follows the language you write in"`
	ReportTimes []string `json:"report_times" help:"HH:MM times at which the daily run happens, e.g. 18:30,22:30 for a first draft and a late update. A later run rewrites a report you did not edit, appends to one you did, and calls no model when nothing is new. A day that is over is brought up to date once more after midnight, whatever the times"`
	ReportTime  string   `json:"report_time,omitempty"` // the single time of 0.1.18 and before; read, never written
	RunOnLogin  string   `json:"run_on_login" help:"on also starts the run when you log in, if a report time passed without a completed run (the Mac was off or logged out); off waits for the next report time"`
	CatchupDays int      `json:"catchup_days" help:"how many past days each run re-checks for missing reports and late material"`
	// How much the files of briefs and notes may take on a hub, in megabytes.
	AttachmentsMaxMB int      `json:"attachments_max_mb" help:"on a hub: how many megabytes the files of briefs and notes may take; 0 for no limit but the disk"`
	Port             int      `json:"port" help:"port of the local web page"`
	PromptChars      int      `json:"prompt_chars" help:"each of your prompts is cut to this many characters before it is stored"`
	MaxInputChars    int      `json:"max_input_chars" help:"upper bound on the text sent to the model for one day"`
	SummarizerCmd    string   `json:"summarizer_cmd" help:"command that writes the daily report: reads the prompt on stdin, prints the answer. Runs every day, so a small fast model is recommended (default: Claude Haiku). none writes a plain outline without a model"`
	ReviewCmd        string   `json:"review_cmd" help:"command that writes month, quarter and year reviews and drafts roadmaps. It weighs many days against each other and runs rarely, so a stronger model is recommended (default: Claude Sonnet). Empty uses summarizer_cmd"`
	ChatCmd          string   `json:"chat_cmd" help:"command behind the page's chat box: a Claude Code compatible command line that may read files and run only daybook. {model} and {effort} are replaced with the choices in the chat box; a command line without them hides those menus. none turns the chat off"`
	ChatModel        string   `json:"chat_model" help:"model the chat box uses, picked in the chat box; put in place of {model} in chat_cmd"`
	ChatEffort       string   `json:"chat_effort" help:"effort level the chat box uses, picked in the chat box; put in place of {effort} in chat_cmd"`
	ChatModels       []string `json:"chat_models" help:"models offered in the chat box. Claude's aliases (haiku, sonnet, opus, fable) always mean the newest model of that kind; a full model name works too"`
	ChatEfforts      []string `json:"chat_efforts" help:"effort levels offered in the chat box"`
	Listen           string   `json:"listen" help:"local answers only this computer; lan also answers other devices on your network that opened the access link from Settings (use it on networks you trust); public is for a server behind HTTPS: anyone may ask, nobody is trusted for coming from this computer, and the way in is the access link (daybook access), a passkey or a token"`
	Bind             string   `json:"bind" help:"address the page listens on; empty picks it from listen (this computer only for local, every address otherwise). Set 127.0.0.1 when a reverse proxy on this machine is the only way in"`
	AccessToken      string   `json:"access_token,omitempty"` // the access code for lan; never listed
	PublicURL        string   `json:"public_url" help:"address this Daybook is reached at from other devices and by agents, e.g. https://daybook.example.com; used in the links it hands out (to a brief, to the MCP endpoint). Empty uses the address each request came to"`
	ChatModelsCmd    string   `json:"chat_models_cmd" help:"optional command that prints the models to offer, one per line, for a wrapper that has its own; when set it replaces chat_models"`
	Appearance       string   `json:"appearance" help:"auto follows the system's light or dark mode; light or dark fixes it. Colours and anything else are changed with a theme: daybook theme"`
	Theme            string   `json:"theme" help:"theme of the web page; list them with daybook theme, switch with daybook theme use <id>"`
	ShellEnv         string   `json:"shell_env" help:"on runs the AI commands with the environment of your login shell, so a token, API key, proxy or PATH set in ~/.zshrc works the same as in a terminal (read at run time, kept in memory, never saved); off uses only the environment Daybook was started with"`
	UpdateCheck      string   `json:"update_check" help:"on looks for a new version a few times a day and shows it on the page and in the menu bar; off never asks. Installing is always a click or a command, never automatic"`
	UpdateChannel    string   `json:"update_channel" help:"stable offers finished versions only; beta also offers test versions, which come earlier and may have bugs, on the same reports and settings"`
	UpdateRepo       string   `json:"update_repo" help:"GitHub repository releases are read from"`
	Repos            []string `json:"repos" help:"extra git repositories to read commits from, besides those found through Claude Code sessions"`
	ScanRoots        []string `json:"scan_roots" help:"folders searched for git repositories, so your own commits made outside Claude Code (in an editor or a terminal) are found too; filled in on first use with the folders in your home that hold repositories; empty turns the search off"`
	Authors          []string `json:"authors" help:"more git author names or emails that are you (a work address, an old name); git's own user.name and user.email, globally and in each repository, and this computer's account name count already"`
	Exclude          []string `json:"exclude" help:"paths left out entirely; a session or repository under any of them is ignored"`
	Disabled         []string `json:"disabled_sources" help:"sources to skip: claude, codex, cursor, git, lark, cadence"`
	ClaudeDir        string   `json:"claude_dir" help:"Claude Code config directory; empty means $CLAUDE_CONFIG_DIR or ~/.claude"`
	CodexHomes       []string `json:"codex_homes" help:"Codex home folders to read sessions from; empty means $CODEX_HOME or ~/.codex"`
	SourceCmds       []string `json:"source_cmds" help:"commands that add material from other tools; each runs on every collection with the period in DAYBOOK_FROM and DAYBOOK_TO and prints one JSON object per line"`
	CadenceBin       string   `json:"cadence_bin" help:"path of the cadence command, which lists the tasks finished in Cadence for the report; empty means look it up"`
	LarkBin          string   `json:"lark_bin" help:"path of lark-cli; empty means look it up"`
	Remotes          []Remote `json:"remotes"`
	// What makes this machine a collector of a hub somewhere else, and what
	// a hub that runs on a server needs to know.
	HubURL           string   `json:"hub_url" help:"on a collector: the address of the hub it sends to; set by daybook join, emptied by daybook leave"`
	HubToken         string   `json:"-"` // the device token; kept in a file of its own that only the user can read
	PushDetail       string   `json:"push_detail" help:"on a collector: how much of what it gathers leaves the machine. full sends prompts, commit subjects and titles; short cuts each prompt to 80 characters and leaves file names out; counts sends only how many and when"`
	LendModel        string   `json:"lend_model" help:"on a collector: on lets its hub have reports, reviews, roadmaps and the journal written by this machine's AI command lines (summarizer_cmd, review_cmd), for a hub on a server where nobody is logged in to one. The hub sends the text to write from and the kind of writing, never a command"`
	ApprovedSources  []string `json:"approved_sources,omitempty"` // metric sources allowed here once, by what exactly was allowed
	SummarizerDevice string   `json:"summarizer_device" help:"on a hub: the device that writes for this hub (reports, reviews, roadmaps, the journal) with its own AI command lines, instead of summarizer_cmd and review_cmd here; it needs lend_model on. Empty writes here"`
	Timezone         string   `json:"timezone" help:"on a hub: the time zone its days are cut in, e.g. Asia/Shanghai; for a server whose own clock is in another zone. Empty uses the machine's, or the first device's that says where it is"`
	MetricCmds       []string `json:"metric_cmds" help:"commands a metric source may run on this machine, each as name=command line, e.g. signups=psql -Atc 'select count(*) from users'. A source names one of them and can pass plain words as arguments; it never supplies a command line"`
	// ProjectNames corrects project names: old name -> new name, or "-" to
	// stop counting a project. Changed with `daybook project rename/hide`.
	ProjectNames map[string]string `json:"project_names,omitempty"`
}

const defaultSummarizer = `claude -p --model haiku --no-session-persistence --tools ""`
const defaultReviewCmd = `claude -p --model sonnet --no-session-persistence --tools ""`

// knownSummarizers are the AI command lines Daybook is known to drive
// correctly without a terminal: each reads the prompt on stdin and prints
// only the answer. A command line goes on this list after it was run for
// real, not before; a wrong guess here would write garbage into reports.
var knownSummarizers = []struct{ Bin, Cmd string }{
	{"claude", defaultSummarizer},
}

// otherAIs are command lines worth pointing out when none of the known ones
// is installed. The user, or their agent, supplies the exact invocation.
var otherAIs = []string{"codex", "gemini", "opencode", "qwen", "aider"}

// detectSummarizer picks the first known AI command line that is installed.
func detectSummarizer() (string, bool) {
	for _, k := range knownSummarizers {
		if _, err := exec.LookPath(k.Bin); err == nil {
			return k.Cmd, true
		}
	}
	return "", false
}

// installedOtherAIs lists the AI command lines found that Daybook does not
// know how to call by itself.
func installedOtherAIs() []string {
	var found []string
	for _, n := range otherAIs {
		if _, err := exec.LookPath(n); err == nil {
			found = append(found, n)
		}
	}
	return found
}

// defaultExclude leaves out the folders where the Claude desktop app keeps
// general chats. They are conversations, not project work, and are often
// personal; a work journal should not pick them up unasked.
func defaultExclude() []string {
	h, err := os.UserHomeDir()
	if err != nil || runtime.GOOS != "darwin" {
		return nil
	}
	return []string{filepath.Join(h, "Library", "Application Support", "Claude", "scratch-workspaces")}
}

func defaultConfig() Config {
	role := "hub"
	if runtime.GOOS != "darwin" {
		role = "collector"
	}
	host, _ := os.Hostname()
	host = strings.TrimSuffix(host, ".local")
	return Config{
		Role:             role,
		Host:             host,
		UILanguage:       "auto",
		Language:         "auto",
		ReportTimes:      []string{"18:30"},
		RunOnLogin:       "off",
		CatchupDays:      7,
		AttachmentsMaxMB: 1024,
		Port:             7788,
		PromptChars:      300,
		MaxInputChars:    60000,
		SummarizerCmd:    defaultSummarizer,
		ReviewCmd:        defaultReviewCmd,
		ChatCmd:          defaultChatCmd,
		Listen:           "local",
		ChatModel:        "haiku",
		ChatEffort:       "medium",
		ChatModels:       []string{"haiku", "sonnet", "opus", "fable"},
		ChatEfforts:      []string{"low", "medium", "high", "xhigh", "max"},
		Exclude:          defaultExclude(),
		UpdateCheck:      "on",
		UpdateChannel:    stableChannel,
		ShellEnv:         "on",
		Appearance:       "auto",
		Theme:            defaultTheme,
		UpdateRepo:       defaultUpdateRepo,
		PushDetail:       "full",
		LendModel:        "off",
	}
}

// homeDir is where Daybook keeps everything. DAYBOOK_HOME moves it, which is
// also how tests avoid a real installation.
func homeDir() string {
	if v := os.Getenv("DAYBOOK_HOME"); v != "" {
		return v
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".daybook")
}

func configPath() string { return filepath.Join(homeDir(), "config.json") }

// hubTokenPath holds a collector's device token. It is not in config.json,
// which other accounts on a shared machine may be able to read.
func hubTokenPath() string { return filepath.Join(homeDir(), "hub-token") }

func loadConfig() Config {
	cfg := defaultConfig()
	times := cfg.ReportTimes
	cfg.ReportTimes = nil
	if b, err := os.ReadFile(configPath()); err == nil {
		_ = json.Unmarshal(b, &cfg)
	}
	// A config from before report_times has the one time in report_time.
	if len(cfg.ReportTimes) == 0 && cfg.ReportTime != "" {
		cfg.ReportTimes = []string{cfg.ReportTime}
	}
	cfg.ReportTime = ""
	if clean, err := cleanTimes(cfg.ReportTimes); err == nil {
		cfg.ReportTimes = clean
	} else {
		cfg.ReportTimes = times
	}
	for _, old := range oldChatCmds {
		if cfg.ChatCmd == old {
			cfg.ChatCmd = defaultChatCmd
		}
	}
	// The model list before fable existed; nobody chose it, so it grows.
	if strings.Join(cfg.ChatModels, " ") == "haiku sonnet opus" {
		cfg.ChatModels = defaultConfig().ChatModels
	}
	if raw, err := os.ReadFile(hubTokenPath()); err == nil {
		cfg.HubToken = strings.TrimSpace(string(raw))
	}
	return cfg
}

func saveConfig(cfg Config) error {
	if cfg.HubToken != "" {
		if err := writePrivate(hubTokenPath(), []byte(cfg.HubToken+"\n")); err != nil {
			return err
		}
	} else {
		_ = os.Remove(hubTokenPath())
	}
	return writeJSON(configPath(), cfg)
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(b, '\n'))
}

// writeFile replaces path atomically, so a reader never sees half a file.
func writeFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (c Config) disabled(source string) bool {
	for _, d := range c.Disabled {
		if d == source {
			return true
		}
	}
	return false
}

// ConfigKey describes one setting for `config list`.
type ConfigKey struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
	// Default is the recommended value: what a fresh installation uses.
	Default any    `json:"default"`
	Changed bool   `json:"changed"`
	Type    string `json:"type"`
	Help    string `json:"help"`
	// Group is what the setting is about, and For the one kind of machine
	// it does anything on, when that is not both.
	Group string `json:"group"`
	For   string `json:"for,omitempty"`
}

// settingPlaces says what each setting is about (collect, send, write, chat,
// serve, machine) and, as the second word, the one kind of machine it does
// anything on. Every setting is one machine's own: the page shows a machine
// what applies to it, a group under each heading, and `daybook config list`
// prints them all.
var settingPlaces = map[string][2]string{
	"repos": {"collect"}, "scan_roots": {"collect"}, "authors": {"collect"}, "exclude": {"collect"}, "disabled_sources": {"collect"},
	"claude_dir": {"collect"}, "codex_homes": {"collect"}, "source_cmds": {"collect"}, "cadence_bin": {"collect"}, "lark_bin": {"collect"},
	"prompt_chars": {"collect"}, "catchup_days": {"collect"}, "metric_cmds": {"collect"},

	"hub_url": {"send", "collector"}, "push_detail": {"send", "collector"}, "lend_model": {"send", "collector"},

	"language": {"write", "hub"}, "report_times": {"write", "hub"}, "run_on_login": {"write", "hub"}, "max_input_chars": {"write", "hub"},
	"summarizer_cmd": {"write"}, "review_cmd": {"write", "hub"}, "summarizer_device": {"write", "hub"}, "timezone": {"write", "hub"}, "shell_env": {"write"},

	"chat_cmd": {"chat"}, "chat_model": {"chat"}, "chat_effort": {"chat"}, "chat_models": {"chat"}, "chat_efforts": {"chat"}, "chat_models_cmd": {"chat"},

	"port": {"serve"}, "listen": {"serve"}, "bind": {"serve"}, "public_url": {"serve", "hub"}, "attachments_max_mb": {"serve", "hub"},
	"ui_language": {"serve"}, "appearance": {"serve"}, "theme": {"serve"},

	"role": {"machine"}, "host": {"machine"}, "update_check": {"machine"}, "update_channel": {"machine"}, "update_repo": {"machine"},
}

func configKeys(cfg Config) []ConfigKey {
	var out []ConfigKey
	v := reflect.ValueOf(cfg)
	dv := reflect.ValueOf(defaultConfig())
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		help := f.Tag.Get("help")
		if help == "" {
			continue
		}
		kind := "string"
		switch f.Type.Kind() {
		case reflect.Int:
			kind = "int"
		case reflect.Slice:
			kind = "list"
		}
		val := v.Field(i).Interface()
		if kind == "list" && v.Field(i).Len() == 0 {
			val = []string{}
		}
		def := dv.Field(i).Interface()
		if kind == "list" && dv.Field(i).Len() == 0 {
			def = []string{}
		}
		key := f.Tag.Get("json")
		// The role and the machine's name are chosen per machine, not recommended.
		changed := key != "role" && key != "host" && fmt.Sprint(val) != fmt.Sprint(def)
		place := settingPlaces[key]
		out = append(out, ConfigKey{Key: key, Value: val, Default: def, Changed: changed, Type: kind, Help: help, Group: place[0], For: place[1]})
	}
	return out
}

func configField(cfg *Config, key string) (reflect.Value, error) {
	if key == "report_time" { // its name while there was only one
		key = "report_times"
	}
	v := reflect.ValueOf(cfg).Elem()
	t := v.Type()
	var names []string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Tag.Get("help") == "" {
			continue
		}
		names = append(names, f.Tag.Get("json"))
		if f.Tag.Get("json") == key {
			return v.Field(i), nil
		}
	}
	sort.Strings(names)
	return reflect.Value{}, usageErr("one of: "+strings.Join(names, ", "), "there is no setting called %q.", key)
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// configSet changes one key. op is "set", "add" or "rm"; the last two only
// apply to list settings.
func configSet(cfg *Config, key, value, op string) error {
	if _, err := configField(cfg, key); err != nil {
		return err
	}
	// These settings decide what Daybook runs. The chat assistant reads
	// report text, which can carry someone else's words, so it proposes the
	// change and the user applies it with a click.
	if protectedSetting(key) && os.Getenv("DAYBOOK_CHAT") == "1" {
		return fail("daybook propose setting "+key+" <value> --why \"...\"", "%s is changed only with the user's click: propose it instead.", key)
	}
	return setConfigValue(cfg, key, value, op)
}

// setConfigValue is configSet without the chat check: for the user's own
// click on a proposal.
func setConfigValue(cfg *Config, key, value, op string) error {
	f, err := configField(cfg, key)
	if err != nil {
		return err
	}
	if op != "set" && f.Kind() != reflect.Slice {
		return usageErr(fmt.Sprintf("daybook config set %s <value>", key), "%s is not a list.", key)
	}
	switch f.Kind() {
	case reflect.String:
		if err := validateSetting(key, value); err != nil {
			return err
		}
		f.SetString(value)
	case reflect.Int:
		n, err := strconv.Atoi(value)
		if err != nil || n < 0 {
			return usageErr("", "%s needs a non-negative whole number, not %q.", key, value)
		}
		f.SetInt(int64(n))
	case reflect.Slice:
		cur, _ := f.Interface().([]string)
		vals := splitList(value)
		if key == "report_time" || key == "report_times" {
			// 8:00 and 08:00 are one time, also when removing it.
			if vals, err = cleanTimes(vals); err != nil {
				return err
			}
		}
		if key == "repos" || key == "exclude" || key == "scan_roots" || key == "codex_homes" {
			for i, p := range vals {
				vals[i] = expandPath(p)
			}
			for i, p := range cur {
				cur[i] = expandPath(p)
			}
		}
		switch op {
		case "set":
			cur = vals
		case "add":
			for _, p := range vals {
				if !contains(cur, p) {
					cur = append(cur, p)
				}
			}
		case "rm":
			var kept []string
			for _, p := range cur {
				if !contains(vals, p) {
					kept = append(kept, p)
				}
			}
			cur = kept
		}
		if key == "report_time" || key == "report_times" {
			if cur, err = cleanTimes(cur); err != nil {
				return err
			}
		}
		// Empty, not missing: an empty scan_roots means the search is off,
		// while a missing one is filled in.
		if cur == nil {
			cur = []string{}
		}
		f.Set(reflect.ValueOf(cur))
	}
	return nil
}

// protectedSetting names the settings that decide what code Daybook runs or
// installs. The chat assistant may not change them.
func protectedSetting(key string) bool {
	switch key {
	case "summarizer_cmd", "review_cmd", "chat_cmd", "chat_models_cmd", "source_cmds", "update_repo", "update_channel",
		"listen", "public_url", "bind", "hub_url", "lend_model", "metric_cmds", "summarizer_device", "push_detail":
		return true
	}
	return false
}

// configReset puts one setting back to its recommended value.
func configReset(cfg *Config, key string) error {
	f, err := configField(cfg, key)
	if err != nil {
		return err
	}
	if protectedSetting(key) && os.Getenv("DAYBOOK_CHAT") == "1" {
		return fail("daybook propose setting "+key+" <value> --why \"...\"", "%s is changed only with the user's click: propose it instead.", key)
	}
	def := defaultConfig()
	d, _ := configField(&def, key)
	f.Set(d)
	return nil
}

func validateSetting(key, value string) error {
	switch key {
	case "role":
		if value != "hub" && value != "collector" {
			return usageErr("", "role is hub or collector, not %q.", value)
		}
	case "push_detail":
		if value != "full" && value != "short" && value != "counts" {
			return usageErr("", "push_detail is full, short or counts, not %q.", value)
		}
	case "timezone":
		if _, err := time.LoadLocation(value); err != nil {
			return usageErr("daybook config set timezone Asia/Shanghai", "%q is not a time zone.", value)
		}
	case "hub_url":
		if u, err := url.Parse(value); value != "" && (err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "") {
			return usageErr("it is set by `daybook join <hub address> --token <token>`", "hub_url is an http or https address, not %q.", value)
		}
	case "summarizer_device":
		known := value == ""
		for _, d := range loadDevices() {
			known = known || d.Name == value
		}
		if !known {
			return fail("daybook device list", "there is no device %q.", value)
		}
	case "update_check", "shell_env", "run_on_login", "lend_model":
		if value != "on" && value != "off" {
			return usageErr("", "%s is on or off, not %q.", key, value)
		}
	case "update_channel":
		if value != stableChannel && value != betaChannel {
			return usageErr("", "update_channel is stable or beta, not %q.", value)
		}
	case "theme":
		if _, ok := findTheme(value); !ok {
			return fail("see `daybook theme`", "there is no theme %q.", value)
		}
	case "appearance":
		if value != "auto" && value != "light" && value != "dark" {
			return usageErr("", "appearance is auto, light or dark, not %q.", value)
		}
	case "ui_language":
		if value != "auto" && value != "zh" && value != "en" {
			return usageErr("", "ui_language is auto, zh or en, not %q.", value)
		}
	case "listen":
		if value != "local" && value != "lan" && value != "public" {
			return usageErr("", "listen is local, lan or public, not %q.", value)
		}
	case "bind":
		if value != "" && net.ParseIP(value) == nil {
			return usageErr("daybook config set bind 127.0.0.1", "bind is an IP address, not %q.", value)
		}
	case "public_url":
		if u, err := url.Parse(value); value != "" && (err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "") {
			return usageErr("daybook config set public_url https://daybook.example.com", "public_url is an http or https address, not %q.", value)
		}
	case "chat_model", "chat_effort":
		if !choiceRe.MatchString(value) {
			return usageErr("", "%s may hold letters, digits and . _ - : / @ [ ] only, not %q.", key, value)
		}
	}
	return nil
}

func parseClock(s string) (int, int, error) {
	h, m, ok := strings.Cut(s, ":")
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	if !ok || err1 != nil || err2 != nil || hh < 0 || hh > 23 || mm < 0 || mm > 59 {
		return 0, 0, fmt.Errorf("bad clock %q", s)
	}
	return hh, mm, nil
}

// cleanTimes writes times as HH:MM, in order and without repeats. There has
// to be at least one.
func cleanTimes(times []string) ([]string, error) {
	var out []string
	for _, t := range times {
		hh, mm, err := parseClock(t)
		if err != nil {
			return nil, usageErr("", "report_times are HH:MM, separated by commas, not %q.", t)
		}
		if s := fmt.Sprintf("%02d:%02d", hh, mm); !contains(out, s) {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, usageErr("daybook config set report_times 18:30", "report_times needs at least one HH:MM time.")
	}
	sort.Strings(out)
	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func expandPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		p = filepath.Join(h, strings.TrimPrefix(p, "~"))
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}
