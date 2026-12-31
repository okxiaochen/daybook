package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Numbers come to Daybook in two ways. Somebody reports them (an agent, a
// script, `daybook metric report`), or Daybook reads them by itself from a
// place that already shows them: a metric source, which is an address or an
// approved command plus a recipe that says which numbers to take from the
// answer. A recipe is written once, usually by an assistant, and confirmed by
// the user; after that it runs by the clock with no model involved.
//
// Either way a number ends up as a point of a metric (a project, a name, a
// time, a value), and each reading of a source is kept as that day's snapshot.
// The place the numbers came from stays the place to look at the detail.

// Extract names one number in what a source answers.
type Extract struct {
	Label  string `json:"label"`
	Path   string `json:"path,omitempty"`  // into JSON: $.data.dau, $.rows[0].n, $.rows[name=dau].value, $.rows[*].n | sum
	Regex  string `json:"regex,omitempty"` // into text: the first group, or the whole match
	Unit   string `json:"unit,omitempty"`
	Metric string `json:"metric,omitempty"` // the metric's name; the label, written plainly, when empty
}

// Recipe is how a source is read.
type Recipe struct {
	Endpoint string            `json:"endpoint,omitempty"`
	Method   string            `json:"method,omitempty"`
	Headers  map[string]string `json:"headers,omitempty"`
	Body     string            `json:"body,omitempty"`
	Command  string            `json:"command,omitempty"` // the name of a command in metric_cmds on the runner
	Args     []string          `json:"args,omitempty"`
	Extract  []Extract         `json:"extract"`
}

type SourcePrivacy struct {
	Upload string `json:"upload"` // stats_only, or raw to keep what was answered as well
}

type SourceRun struct {
	At     time.Time `json:"at,omitzero"`
	Status string    `json:"status,omitempty"` // ok or error
	Error  string    `json:"error,omitempty"`
}

// MetricSource is a place numbers are read from, or are reported for.
type MetricSource struct {
	ID       string        `json:"id"`
	Name     string        `json:"name"`
	Project  string        `json:"project,omitempty"`
	Kind     string        `json:"kind"`     // url_json, url_text, command, push
	Runner   string        `json:"runner"`   // hub, or the device that reads it from inside its network
	Schedule string        `json:"schedule"` // daily HH:MM, hourly, manual
	Link     string        `json:"source_url,omitempty"`
	Recipe   Recipe        `json:"recipe"`
	Privacy  SourcePrivacy `json:"privacy"`
	Enabled  bool          `json:"enabled"`
	Private  bool          `json:"private,omitempty"` // the hub may read it from an address inside its own network
	By       string        `json:"created_by,omitempty"`
	Created  time.Time     `json:"created_at"`
	Updated  time.Time     `json:"updated_at"`
	Asked    time.Time     `json:"asked_at,omitzero"`
	LastRun  SourceRun     `json:"last_run"`
	LastOK   time.Time     `json:"last_ok_at,omitzero"`
}

// Stat is one number of a snapshot.
type Stat struct {
	Label  string   `json:"label"`
	Value  *float64 `json:"value"`
	Text   string   `json:"text,omitempty"` // what was read, when it is not a number
	Unit   string   `json:"unit,omitempty"`
	Metric string   `json:"metric,omitempty"`
	Delta  string   `json:"delta,omitempty"` // as the reporter put it, e.g. +3.2%
	Error  string   `json:"error,omitempty"`
}

// SnapSeries is a run of dated values that came with a snapshot.
type SnapSeries struct {
	Label  string  `json:"label"`
	Unit   string  `json:"unit,omitempty"`
	Metric string  `json:"metric,omitempty"`
	Points [][]any `json:"points"` // ["2026-12-24", 12345]
}

// Snapshot is one reading of a source. One is kept per source and day.
type Snapshot struct {
	Source   string          `json:"source_id"`
	Title    string          `json:"title,omitempty"`
	Link     string          `json:"source_url,omitempty"`
	Date     string          `json:"date,omitempty"`
	Captured time.Time       `json:"captured_at"`
	Status   string          `json:"status"` // ok or error
	Error    string          `json:"error,omitempty"`
	Summary  string          `json:"summary,omitempty"`
	Stats    []Stat          `json:"stats"`
	Series   []SnapSeries    `json:"series,omitempty"`
	Raw      json.RawMessage `json:"raw,omitempty"`
	By       string          `json:"reported_by,omitempty"`
}

// Point is one value of a metric.
type Point struct {
	T       time.Time `json:"ts"`
	V       float64   `json:"value"`
	Unit    string    `json:"unit,omitempty"`
	Project string    `json:"project,omitempty"`
	Metric  string    `json:"metric"`
	Source  string    `json:"source_id,omitempty"`
	By      string    `json:"by,omitempty"`
}

var sourceKinds = []string{"url_json", "url_text", "command", "push"}

func metricSourcesPath() string { return filepath.Join(homeDir(), "metric-sources.json") }

func loadMetricSources() []MetricSource {
	var s []MetricSource
	readJSONFile(metricSourcesPath(), &s)
	return s
}

func changeMetricSources(change func(all *[]MetricSource) error) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	all := loadMetricSources()
	if err := change(&all); err != nil {
		return err
	}
	if all == nil {
		all = []MetricSource{}
	}
	return writeJSON(metricSourcesPath(), all)
}

func noSource(ref string) error {
	return &CLIError{Msg: fmt.Sprintf("there is no metric source %q.", ref), Hint: "daybook metric source list", Code: exitFailure, HTTP: http.StatusNotFound}
}

// findMetricSource looks a source up by id or by name.
func findMetricSource(ref string) (MetricSource, error) {
	ref = strings.TrimSpace(ref)
	for _, s := range loadMetricSources() {
		if s.ID == ref || strings.EqualFold(s.Name, ref) {
			return s, nil
		}
	}
	return MetricSource{}, noSource(ref)
}

// ---- names ----

// metricKey writes a metric's name the one way it is stored under: lower
// case, with underscores for spaces.
func metricKey(s string) (string, error) {
	s = strings.ToLower(strings.Join(strings.Fields(s), "_"))
	if s == "" || len([]rune(s)) > 80 || strings.ContainsAny(s, `/\:*?"<>|`) || strings.HasPrefix(s, ".") {
		return "", usageErr("e.g. dau, conversion_rate", "a metric needs a short plain name, not %q.", s)
	}
	for _, r := range s {
		if r < 0x20 {
			return "", usageErr("", "a metric's name has no control characters.")
		}
	}
	return s, nil
}

func projectDir(project string) string {
	if strings.TrimSpace(project) == "" {
		return "_"
	}
	return safeName(strings.TrimSpace(project))
}

func pointsPath(project, metric string) string {
	return filepath.Join(homeDir(), "metrics", projectDir(project), safeName(metric)+".jsonl")
}

func snapshotDir(source string) string {
	return filepath.Join(homeDir(), "snapshots", safeName(source))
}

// ---- the schedule ----

type schedule struct {
	kind   string // daily, hourly, manual
	hh, mm int
	timed  bool // daily with a time of day
	loc    *time.Location
}

func parseSchedule(s string) (schedule, error) {
	f := strings.Fields(strings.ToLower(strings.TrimSpace(s)))
	bad := usageErr("daily 08:00, hourly or manual", "%q is not a schedule.", s)
	if len(f) == 0 {
		return schedule{}, bad
	}
	switch f[0] {
	case "manual", "hourly":
		if len(f) > 1 {
			return schedule{}, bad
		}
		return schedule{kind: f[0]}, nil
	case "daily":
		sc := schedule{kind: "daily"}
		if len(f) > 1 {
			hh, mm, err := parseClock(f[1])
			if err != nil {
				return schedule{}, bad
			}
			sc.hh, sc.mm, sc.timed = hh, mm, true
		}
		if len(f) > 2 {
			// The zone keeps its capitals: Europe/Berlin.
			loc, err := time.LoadLocation(strings.Fields(strings.TrimSpace(s))[2])
			if err != nil {
				return schedule{}, usageErr("e.g. daily 08:00 Europe/Berlin", "%q is not a time zone.", strings.Fields(s)[2])
			}
			sc.loc = loc
		}
		if len(f) > 3 {
			return schedule{}, bad
		}
		return sc, nil
	}
	return schedule{}, bad
}

// lastDue is the latest moment at or before now at which the schedule fell
// due; zero for one that never does.
func (sc schedule) lastDue(now time.Time) time.Time {
	switch sc.kind {
	case "hourly":
		return now.Truncate(time.Hour)
	case "daily":
		if sc.loc != nil {
			now = now.In(sc.loc)
		}
		due := time.Date(now.Year(), now.Month(), now.Day(), sc.hh, sc.mm, 0, 0, now.Location())
		if due.After(now) {
			due = due.AddDate(0, 0, -1)
		}
		return due
	}
	return time.Time{}
}

// freshness says how far a source's numbers can be trusted right now:
// proposed (waits for the user), off, waiting (never read yet), ok, stale
// (not read when it should have been) or error (the last reading failed).
func (s MetricSource) freshness(now time.Time) string {
	if !s.Enabled {
		if s.LastOK.IsZero() && s.LastRun.At.IsZero() {
			return "proposed"
		}
		return "off"
	}
	if s.LastRun.Status == "error" {
		return "error"
	}
	sc, err := parseSchedule(s.Schedule)
	if err != nil || sc.kind == "manual" {
		if s.LastOK.IsZero() {
			return "waiting"
		}
		return "ok"
	}
	if s.LastOK.IsZero() {
		if now.Sub(s.Updated) > 26*time.Hour {
			return "stale"
		}
		return "waiting"
	}
	grace, limit := 2*time.Hour, 36*time.Hour
	if sc.kind == "hourly" {
		grace, limit = 30*time.Minute, 3*time.Hour
	}
	if s.Kind == "push" && !sc.timed {
		if now.Sub(s.LastOK) > limit {
			return "stale"
		}
		return "ok"
	}
	// Late is a reading that is still missing some while after it was due.
	if due := sc.lastDue(now.Add(-grace)); !due.IsZero() && s.LastOK.Before(due) {
		return "stale"
	}
	return "ok"
}

// ---- checking a source ----

var (
	envNameRe  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	envRefRe   = regexp.MustCompile(`\{env:([^}]*)\}`)
	headerRe   = regexp.MustCompile(`^[A-Za-z0-9!#$%&'*+.^_|~-]{1,64}$`)
	cmdNameRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,40}$`)
	cmdArgRe   = regexp.MustCompile(`^[A-Za-z0-9._:/@=,+][A-Za-z0-9._:/@=,+-]{0,119}$`)
	secretyRe  = regexp.MustCompile(`(?i)auth|cookie|token|secret|key|password|session`)
	forbiddenH = []string{"host", "content-length", "transfer-encoding", "connection", "upgrade"}
)

// headerRef reads the short form of a header taken from the environment:
// "env:NAME" is "{env:NAME}".
func headerRef(v string) string {
	if name, ok := strings.CutPrefix(v, "env:"); ok && envNameRe.MatchString(name) {
		return "{env:" + name + "}"
	}
	return v
}

// envRefs lists the secrets a text names.
func envRefs(s string) []string {
	var out []string
	for _, m := range envRefRe.FindAllStringSubmatch(s, -1) {
		if !contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

// secretNames lists the secrets a recipe takes from its runner.
func (rc Recipe) secretNames() []string {
	out := envRefs(rc.Endpoint)
	add := func(s string) {
		for _, n := range envRefs(s) {
			if !contains(out, n) {
				out = append(out, n)
			}
		}
	}
	add(rc.Body)
	keys := make([]string, 0, len(rc.Headers))
	for k := range rc.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		add(headerRef(rc.Headers[k]))
	}
	return out
}

func checkEnvRefs(what, s string) error {
	for _, n := range envRefs(s) {
		if !envNameRe.MatchString(n) {
			return usageErr("e.g. {env:DAYBOOK_GRAFANA_TOKEN}", "%s names a secret %q; a secret's name is capitals, digits and underscores.", what, n)
		}
	}
	return nil
}

// SourceInput is what a source is created or changed with. A field left out
// keeps what is there.
type SourceInput struct {
	Name     *string        `json:"name"`
	Project  *string        `json:"project"`
	Kind     *string        `json:"kind"`
	Runner   *string        `json:"runner"`
	Schedule *string        `json:"schedule"`
	Link     *string        `json:"source_url"`
	Recipe   *Recipe        `json:"recipe"`
	Privacy  *SourcePrivacy `json:"privacy"`
}

func cleanRecipe(kind string, rc Recipe) (Recipe, error) {
	// The numbers are tidied in place below, so work on a copy of the list:
	// the caller's source may be on its way out as an answer at this moment.
	rc.Extract = append([]Extract(nil), rc.Extract...)
	rc.Args = append([]string(nil), rc.Args...)
	rc.Endpoint, rc.Command = strings.TrimSpace(rc.Endpoint), strings.TrimSpace(rc.Command)
	rc.Method = strings.ToUpper(strings.TrimSpace(rc.Method))
	switch kind {
	case "url_json", "url_text":
		if rc.Command != "" || len(rc.Args) > 0 {
			return rc, usageErr("", "a %s source has an endpoint, not a command.", kind)
		}
		if len(rc.Endpoint) > 2000 {
			return rc, usageErr("", "the endpoint is too long.")
		}
		if err := checkEnvRefs("the endpoint", rc.Endpoint); err != nil {
			return rc, err
		}
		u, err := url.Parse(envRefRe.ReplaceAllString(rc.Endpoint, "x"))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
			return rc, usageErr("e.g. https://stats.example.com/api/summary", "the endpoint is an http or https address, not %q.", rc.Endpoint)
		}
		if u.User != nil {
			return rc, usageErr("put it in a header as {env:NAME}, and the value in `daybook secret set NAME` on the runner", "the endpoint carries a user name or password; a secret does not go into a recipe.")
		}
		if rc.Method == "" {
			rc.Method = "GET"
		}
		if rc.Method != "GET" && rc.Method != "POST" {
			return rc, usageErr("", "a source is read with GET or POST, not %s.", rc.Method)
		}
		if len(rc.Body) > 8<<10 {
			return rc, usageErr("", "the request body is at most 8 KB.")
		}
		if rc.Body != "" && rc.Method != "POST" {
			return rc, usageErr("", "a body goes with method POST.")
		}
		if err := checkEnvRefs("the body", rc.Body); err != nil {
			return rc, err
		}
		if len(rc.Headers) > 20 {
			return rc, usageErr("", "at most 20 headers.")
		}
		given := rc.Headers
		rc.Headers = nil
		if len(given) > 0 {
			rc.Headers = make(map[string]string, len(given))
		}
		for k, v := range given {
			if !headerRe.MatchString(k) || contains(forbiddenH, strings.ToLower(k)) {
				return rc, usageErr("", "%q cannot be set as a header.", k)
			}
			v = headerRef(strings.TrimSpace(v))
			if len(v) > 1000 || strings.ContainsAny(v, "\r\n") {
				return rc, usageErr("", "the value of header %s is not usable.", k)
			}
			if err := checkEnvRefs("header "+k, v); err != nil {
				return rc, err
			}
			if secretyRe.MatchString(k) && len(envRefs(v)) == 0 {
				return rc, usageErr(`e.g. "Authorization": "Bearer {env:DAYBOOK_STATS_TOKEN}", with the value set by `+"`daybook secret set DAYBOOK_STATS_TOKEN`"+` on the runner`,
					"header %s looks like a credential: name it as {env:NAME}, so the secret itself stays on the machine that reads the source and is never stored in the recipe.", k)
			}
			rc.Headers[k] = v
		}
	case "command":
		if rc.Endpoint != "" || len(rc.Headers) > 0 || rc.Body != "" {
			return rc, usageErr("", "a command source has a command, not an endpoint.")
		}
		if !cmdNameRe.MatchString(rc.Command) {
			return rc, usageErr("the name of a command the user put in metric_cmds on the runner, e.g. signups", "recipe.command is a name, not a command line: %q.", rc.Command)
		}
		if len(rc.Args) > 10 {
			return rc, usageErr("", "at most 10 arguments.")
		}
		for _, a := range rc.Args {
			if !cmdArgRe.MatchString(a) {
				return rc, usageErr("", "argument %q is not plain enough: letters, digits and . _ : / @ = , + -, not starting with a dash.", a)
			}
		}
		rc.Method = ""
	case "push":
		rc = Recipe{Extract: rc.Extract}
	}
	if kind != "push" && len(rc.Extract) == 0 {
		return rc, usageErr(`e.g. "extract": [{"label": "DAU", "path": "$.data.dau"}]`, "the recipe names no number to read.")
	}
	if len(rc.Extract) > 30 {
		return rc, usageErr("", "at most 30 numbers per source.")
	}
	seen := map[string]bool{}
	for i := range rc.Extract {
		e := &rc.Extract[i]
		e.Label, e.Path, e.Unit = strings.TrimSpace(e.Label), strings.TrimSpace(e.Path), strings.TrimSpace(e.Unit)
		if e.Label == "" || len([]rune(e.Label)) > 60 || seen[strings.ToLower(e.Label)] {
			return rc, usageErr("", "each number needs a label of its own, at most 60 characters.")
		}
		seen[strings.ToLower(e.Label)] = true
		if len([]rune(e.Unit)) > 12 {
			return rc, usageErr("", "a unit is at most 12 characters.")
		}
		key := e.Metric
		if key == "" {
			key = e.Label
		}
		key, err := metricKey(key)
		if err != nil {
			return rc, err
		}
		e.Metric = key
		if kind == "push" {
			e.Path, e.Regex = "", ""
			continue
		}
		switch {
		case (e.Path == "") == (e.Regex == ""):
			return rc, usageErr("", "%s needs a path (into JSON) or a regex (into text), one of the two.", e.Label)
		case e.Path != "" && kind == "url_text":
			return rc, usageErr("use kind url_json for an address that answers JSON", "%s has a path, and a url_text source is read with a regex.", e.Label)
		case e.Regex != "" && kind == "url_json":
			return rc, usageErr("use kind url_text for a page", "%s has a regex, and a url_json source is read with a path.", e.Label)
		case len(e.Path) > 300 || len(e.Regex) > 300:
			return rc, usageErr("", "%s: the path or regex is too long.", e.Label)
		}
		if e.Path != "" {
			if _, err := jsonPath(map[string]any{}, e.Path, true); err != nil {
				return rc, err
			}
		}
		if e.Regex != "" {
			if _, err := regexp.Compile(e.Regex); err != nil {
				return rc, usageErr("", "%s: the regex does not compile: %v", e.Label, err)
			}
		}
	}
	if rc.Extract == nil {
		rc.Extract = []Extract{}
	}
	return rc, nil
}

// runKey changes when what a source runs changes: that is what the user
// confirmed, and a different one has to be confirmed again.
func (s MetricSource) runKey() string {
	raw, _ := json.Marshal([]any{s.Kind, s.Runner, s.Recipe, s.Privacy})
	return hashOf(raw)
}

// trusted reports whether a change by this author takes effect at once. Only
// the user's own does; an agent's, a device's and the assistant's wait.
func trusted(by string) bool { return by == byYou || by == byCLI }

// saveMetricSource creates a source (id empty) or changes one. A source that
// reads or runs something is switched on by the user, never by the one who
// proposed it; a change to what it reads switches it off again.
func saveMetricSource(id string, in SourceInput, by string) (MetricSource, error) {
	var out MetricSource
	err := changeMetricSources(func(all *[]MetricSource) error {
		var s MetricSource
		at := -1
		if id != "" {
			for i, x := range *all {
				if x.ID == id {
					s, at = x, i
				}
			}
			if at < 0 {
				return noSource(id)
			}
		} else {
			if len(*all) >= 200 {
				return fail("", "there are 200 metric sources already.")
			}
			s = MetricSource{ID: "src_" + newID(), Kind: "push", Runner: "hub", By: by, Created: time.Now(), Privacy: SourcePrivacy{Upload: "stats_only"}}
		}
		before := s.runKey()
		if in.Name != nil {
			s.Name = strings.TrimSpace(*in.Name)
		}
		if s.Name == "" || len([]rune(s.Name)) > 80 || strings.HasPrefix(s.Name, "src_") {
			return usageErr("", "a source needs a name of at most 80 characters.")
		}
		for i, x := range *all {
			if i != at && strings.EqualFold(x.Name, s.Name) {
				return fail("change that one (id "+x.ID+"), or pick another name", "there is already a source called %q.", x.Name)
			}
		}
		if in.Project != nil {
			s.Project = strings.TrimSpace(*in.Project)
			if len([]rune(s.Project)) > 80 {
				return usageErr("", "a project's name is at most 80 characters.")
			}
		}
		if in.Kind != nil {
			s.Kind = strings.TrimSpace(*in.Kind)
			if s.Kind == "api" {
				s.Kind = "url_json"
			}
		}
		if !contains(sourceKinds, s.Kind) {
			return usageErr("url_json (an address that answers JSON), url_text (a page, read with a regex), command (a command approved on the runner), push (numbers are reported, nothing is fetched)",
				"%q is not a kind of source.", s.Kind)
		}
		if in.Runner != nil {
			s.Runner = strings.TrimSpace(*in.Runner)
		}
		if s.Runner == "" || s.Kind == "push" {
			s.Runner = "hub"
		}
		if s.Runner != "hub" {
			known := false
			for _, d := range loadDevices() {
				known = known || d.Name == s.Runner
			}
			if !known {
				return fail("hub, or one of `daybook device list`", "there is no device %q to run it.", s.Runner)
			}
		}
		if in.Schedule != nil {
			s.Schedule = strings.TrimSpace(*in.Schedule)
		}
		if s.Schedule == "" {
			s.Schedule = "daily 08:00"
			if s.Kind == "push" {
				s.Schedule = "manual"
			}
		}
		if _, err := parseSchedule(s.Schedule); err != nil {
			return err
		}
		if in.Link != nil {
			s.Link = strings.TrimSpace(*in.Link)
		}
		if s.Link != "" {
			if u, err := url.Parse(s.Link); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(s.Link) > 2000 {
				return usageErr("", "source_url is the http or https address a person opens to see the detail, not %q.", s.Link)
			}
		}
		if in.Recipe != nil {
			s.Recipe = *in.Recipe
		}
		rc, err := cleanRecipe(s.Kind, s.Recipe)
		if err != nil {
			return err
		}
		s.Recipe = rc
		if in.Privacy != nil {
			s.Privacy = *in.Privacy
		}
		switch s.Privacy.Upload {
		case "", "summary", "stats_only":
			s.Privacy.Upload = "stats_only"
		case "raw":
		default:
			return usageErr("", "privacy.upload is stats_only or raw, not %q.", s.Privacy.Upload)
		}
		s.Updated = time.Now()
		switch {
		case s.Kind == "push":
			s.Enabled = true // nothing is fetched or run for it
		case at < 0:
			s.Enabled = trusted(by)
		case s.runKey() != before && !trusted(by):
			s.Enabled, s.Private = false, false
		}
		if s.runKey() != before {
			s.LastRun = SourceRun{}
		}
		if at < 0 {
			*all = append(*all, s)
		} else {
			(*all)[at] = s
		}
		out = s
		return nil
	})
	if err == nil && !trusted(by) {
		word := "source.change"
		if id == "" {
			word = "source.propose"
		}
		audit(by, word, out.ID, out.Name+" ("+out.Kind+", "+out.Runner+")")
	}
	return out, err
}

// enableMetricSource is the user's switch. private also lets the hub read
// the source from an address inside its own network.
func enableMetricSource(ref string, on, private bool) (MetricSource, error) {
	src, err := findMetricSource(ref)
	if err != nil {
		return src, err
	}
	err = changeMetricSources(func(all *[]MetricSource) error {
		for i := range *all {
			if (*all)[i].ID == src.ID {
				s := &(*all)[i]
				s.Enabled, s.Updated = on, time.Now()
				if on {
					s.Private = private
					s.LastRun = SourceRun{}
				}
				src = *s
			}
		}
		return nil
	})
	return src, err
}

func removeMetricSource(ref string) error {
	src, err := findMetricSource(ref)
	if err != nil {
		return err
	}
	return changeMetricSources(func(all *[]MetricSource) error {
		kept := (*all)[:0]
		for _, s := range *all {
			if s.ID != src.ID {
				kept = append(kept, s)
			}
		}
		*all = kept
		return nil
	})
}

// ---- secrets ----

// A recipe names a secret, it never holds one. The value is looked up on the
// machine that reads the source: in secrets.env in its Daybook folder, or in
// the environment Daybook runs in when the name starts with DAYBOOK_.

func secretsPath() string { return filepath.Join(homeDir(), "secrets.env") }

func loadSecrets() map[string]string {
	out := map[string]string{}
	raw, _ := os.ReadFile(secretsPath())
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") && envNameRe.MatchString(strings.TrimSpace(k)) {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

// writePrivate replaces a file only its owner may read.
func writePrivate(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	_ = os.Chmod(tmp, 0o600)
	return os.Rename(tmp, path)
}

func saveSecrets(m map[string]string) error {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("# Values a metric source's recipe names as {env:NAME}. They stay on this machine.\n")
	for _, k := range keys {
		b.WriteString(k + "=" + m[k] + "\n")
	}
	return writePrivate(secretsPath(), []byte(b.String()))
}

func secretValue(name string) (string, bool) {
	if v, ok := loadSecrets()[name]; ok {
		return v, true
	}
	if strings.HasPrefix(name, "DAYBOOK_") {
		return os.LookupEnv(name)
	}
	return "", false
}

// fillSecrets puts the values in. It fails when one is not set here.
func fillSecrets(s string) (string, error) {
	var missing []string
	out := envRefRe.ReplaceAllStringFunc(s, func(m string) string {
		name := envRefRe.FindStringSubmatch(m)[1]
		v, ok := secretValue(name)
		if !ok {
			missing = append(missing, name)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fail("on the machine that reads the source: daybook secret set "+missing[0], "the secret %s is not set on this machine.", strings.Join(missing, ", "))
	}
	return out, nil
}

// ---- reaching out ----

func mustCIDRs(list ...string) []*net.IPNet {
	var out []*net.IPNet
	for _, s := range list {
		_, n, err := net.ParseCIDR(s)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

var (
	// Never read from, whoever asks: where a cloud machine's own credentials
	// are handed out.
	metadataNets = mustCIDRs("169.254.0.0/16", "fe80::/10", "100.100.100.200/32", "fd00:ec2::/32")
	// Not the public internet, besides what net.IP itself knows as loopback,
	// private and link-local.
	insideNets = mustCIDRs("0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "64:ff9b::/96", "64:ff9b:1::/48", "2001:db8::/32", "2002::/16", "fec0::/10")
)

func inNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// publicIP reports whether an address is out on the internet, not on this
// machine or inside a network it sits in.
func publicIP(ip net.IP) bool {
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsInterfaceLocalMulticast() || inNets(ip, insideNets) || inNets(ip, metadataNets))
}

// checkAddr decides whether a connection may be opened to an address.
func checkAddr(ip net.IP, inside bool) error {
	if ip == nil {
		return fail("", "the address could not be read.")
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if inNets(ip, metadataNets) {
		return fail("", "%s is a link-local address, where a machine's own credentials are served; Daybook never reads from there.", ip)
	}
	if !inside && !publicIP(ip) {
		return fail("have a device inside that network read it (\"runner\": its name), or, for the hub's own network, let the user allow it when enabling the source",
			"%s is inside a private network, and the hub reads only from the public internet.", ip)
	}
	return nil
}

// guardDial checks every connection where it is opened, after the name was
// resolved, so that a name that resolves to an inside address, or a
// redirect to one, gets no further than a literal one.
func guardDial(inside bool) func(network, address string, _ syscall.RawConn) error {
	return func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if i := strings.IndexByte(host, '%'); i >= 0 {
			host = host[:i]
		}
		return checkAddr(net.ParseIP(host), inside)
	}
}

// checkHost is the same check made before a request goes to a proxy, which
// would otherwise do the resolving out of sight.
func checkHost(ctx context.Context, host string, inside bool) error {
	if ip := net.ParseIP(host); ip != nil {
		return checkAddr(ip, inside)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return fail("", "%s cannot be resolved: %v", host, err)
	}
	for _, a := range addrs {
		if err := checkAddr(a.IP, inside); err != nil {
			return err
		}
	}
	return nil
}

const (
	fetchLimit   = 2 << 20
	fetchTimeout = 20 * time.Second
)

// fetchRecipe asks a source's address and returns what it answered. inside
// allows an address within the network of the machine that asks: a device
// reading for its hub, or a hub the user allowed to.
func fetchRecipe(rc Recipe, inside bool) ([]byte, error) {
	endpoint, err := fillSecrets(rc.Endpoint)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()
	var body io.Reader
	if rc.Body != "" {
		text, err := fillSecrets(rc.Body)
		if err != nil {
			return nil, err
		}
		body = strings.NewReader(text)
	}
	method := rc.Method
	if method == "" {
		method = "GET"
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, fail("", "the endpoint is not usable: %v", err)
	}
	req.Header.Set("User-Agent", "Daybook/"+Version)
	req.Header.Set("Accept", "application/json, text/html;q=0.9, */*;q=0.8")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range rc.Headers {
		val, err := fillSecrets(headerRef(v))
		if err != nil {
			return nil, err
		}
		req.Header.Set(k, val)
	}
	secret := len(rc.secretNames()) > 0
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: guardDial(inside)}
	tr := &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: fetchTimeout, DisableKeepAlives: true}
	viaProxy := false
	if p, _ := http.ProxyFromEnvironment(req); p != nil {
		// The proxy opens the connection, so the address is checked here first.
		if err := checkHost(ctx, req.URL.Hostname(), inside); err != nil {
			return nil, err
		}
		viaProxy = true
		tr.Proxy = http.ProxyFromEnvironment
		tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second}).DialContext
	}
	client := &http.Client{Transport: tr, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return fmt.Errorf("too many redirects")
		}
		if secret && !strings.EqualFold(next.URL.Host, via[0].URL.Host) {
			return fmt.Errorf("it redirects to %s, and a request that carries a secret does not follow to another host", next.URL.Host)
		}
		if next.URL.Scheme != "http" && next.URL.Scheme != "https" {
			return fmt.Errorf("it redirects to a %s address", next.URL.Scheme)
		}
		if viaProxy {
			return checkHost(next.Context(), next.URL.Hostname(), inside)
		}
		return nil
	}}
	res, err := client.Do(req)
	if err != nil {
		var ce *CLIError
		for e := err; e != nil; {
			if c, ok := e.(*CLIError); ok {
				ce = c
				break
			}
			u, ok := e.(interface{ Unwrap() error })
			if !ok {
				break
			}
			e = u.Unwrap()
		}
		if ce != nil {
			return nil, ce
		}
		// The address may hold a secret; the error is told without it.
		return nil, fail("", "%s cannot be reached: %s", req.URL.Hostname(), cut(strings.ReplaceAll(err.Error(), endpoint, rc.Endpoint), 200))
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, fetchLimit+1))
	if len(raw) > fetchLimit {
		return nil, fail("point the recipe at an address that answers less", "the answer is larger than 2 MB.")
	}
	if res.StatusCode/100 != 2 {
		hint := ""
		if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
			hint = "it wants a credential: a header with {env:NAME}, and the value set with `daybook secret set NAME` on the machine that reads it"
		}
		return nil, fail(hint, "%s answered %d.", req.URL.Hostname(), res.StatusCode)
	}
	return raw, nil
}

// metricCmd looks up an approved command by name: metric_cmds holds
// name=command line.
func metricCmd(cfg Config, name string) (string, bool) {
	for _, line := range cfg.MetricCmds {
		if k, v, ok := strings.Cut(line, "="); ok && strings.TrimSpace(k) == name && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}

func runMetricCmd(cfg Config, rc Recipe) ([]byte, error) {
	line, ok := metricCmd(cfg, rc.Command)
	if !ok {
		return nil, fail("on the machine that runs it: daybook config add metric_cmds '"+rc.Command+"=<command line>'",
			"%q is not among this machine's approved commands (metric_cmds).", rc.Command)
	}
	// The arguments arrive as "$@": words of their own, never read as shell.
	if !strings.Contains(line, "$@") && !strings.Contains(line, "$1") {
		line += ` "$@"`
	}
	args := append([]string{"-c", line, "daybook-metric"}, rc.Args...)
	out, err := runToolIn(time.Minute, nil, homeDirOS(), modelEnv(cfg), "sh", args...)
	if err != nil {
		return nil, fail("", "the command %s failed: %v", rc.Command, err)
	}
	if len(out) > fetchLimit {
		return nil, fail("", "the command %s printed more than 2 MB.", rc.Command)
	}
	return out, nil
}

// ---- reading the numbers out ----

// parseNumber reads a number the way dashboards write them: 12,345 · 4.8% ·
// $1.2k · 3.4M · 1.2万.
func parseNumber(s string) (float64, string, bool) {
	s = strings.TrimSpace(s)
	s = strings.TrimLeft(s, "$¥€£+ ")
	unit := ""
	mult := 1.0
	for _, suf := range []struct {
		s string
		m float64
		u string
	}{{"%", 1, "%"}, {"万", 1e4, ""}, {"亿", 1e8, ""}, {"k", 1e3, ""}, {"K", 1e3, ""}, {"M", 1e6, ""}, {"B", 1e9, ""}} {
		if rest, ok := strings.CutSuffix(s, suf.s); ok {
			s, mult, unit = strings.TrimSpace(rest), suf.m, suf.u
			break
		}
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, ",", ""), " ", "")
	if s == "" {
		return 0, "", false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, "", false
	}
	return v * mult, unit, true
}

// jsonPath follows a path into decoded JSON. checkOnly reads the path for
// mistakes without looking anything up.
//
//	$.data.dau              a key in a key
//	$.rows[0].n  $.rows[-1] an element, counted from the end when negative
//	$["odd key"]            a key that is not a plain word
//	$.rows[name=dau].value  the first element whose field has that value
//	$.rows[*].n | sum       every element, then one of count sum avg min max first last
func jsonPath(root any, path string, checkOnly bool) (any, error) {
	whole := path
	bad := func(why string) error {
		return usageErr("e.g. $.data.dau · $.rows[0].n · $.rows[name=dau].value · $.rows[*].n | sum", "the path %q %s.", whole, why)
	}
	path, agg, hasAgg := strings.Cut(path, "|")
	agg = strings.TrimSpace(agg)
	if hasAgg && !contains([]string{"count", "sum", "avg", "min", "max", "first", "last"}, agg) {
		return nil, bad("ends in something other than count, sum, avg, min, max, first or last")
	}
	p := strings.TrimSpace(path)
	p = strings.TrimPrefix(p, "$")
	if p != "" && p[0] != '.' && p[0] != '[' {
		p = "." + p
	}
	cur := []any{root}
	many := false
	where := "$"
	keysOf := func() string {
		for _, v := range cur {
			if m, ok := v.(map[string]any); ok {
				keys := make([]string, 0, len(m))
				for k := range m {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				if len(keys) > 25 {
					keys = append(keys[:25], "…")
				}
				return "; the keys at " + where + " are: " + strings.Join(keys, ", ")
			}
			if a, ok := v.([]any); ok {
				return fmt.Sprintf("; %s is a list of %d", where, len(a))
			}
			return fmt.Sprintf("; %s is %s", where, cut(fmt.Sprint(v), 60))
		}
		return ""
	}
	step := func(name string, pick func(v any) (any, bool)) error {
		if checkOnly {
			return nil
		}
		var next []any
		for _, v := range cur {
			if x, ok := pick(v); ok {
				next = append(next, x)
			}
		}
		if len(next) == 0 {
			return fail("", "nothing at %s%s%s", where, name, keysOf())
		}
		cur, where = next, where+name
		return nil
	}
	for p != "" {
		switch p[0] {
		case '.':
			p = p[1:]
			end := strings.IndexAny(p, ".[")
			if end < 0 {
				end = len(p)
			}
			name := p[:end]
			p = p[end:]
			if name == "" {
				return nil, bad("has an empty step")
			}
			if err := step("."+name, func(v any) (any, bool) {
				m, ok := v.(map[string]any)
				x, has := m[name]
				return x, ok && has
			}); err != nil {
				return nil, err
			}
		case '[':
			end := strings.IndexByte(p, ']')
			if end < 0 {
				return nil, bad("has a [ that is not closed")
			}
			inner := strings.TrimSpace(p[1:end])
			p = p[end+1:]
			unquote := func(s string) string {
				if len(s) >= 2 && (s[0] == '"' || s[0] == '\'') && s[len(s)-1] == s[0] {
					return s[1 : len(s)-1]
				}
				return s
			}
			switch {
			case inner == "":
				return nil, bad("has an empty []")
			case inner == "*":
				many = true
				if checkOnly {
					continue
				}
				var next []any
				for _, v := range cur {
					switch x := v.(type) {
					case []any:
						next = append(next, x...)
					case map[string]any:
						keys := make([]string, 0, len(x))
						for k := range x {
							keys = append(keys, k)
						}
						sort.Strings(keys)
						for _, k := range keys {
							next = append(next, x[k])
						}
					}
				}
				cur, where = next, where+"[*]"
			case inner[0] == '"' || inner[0] == '\'':
				name := unquote(inner)
				if err := step("["+inner+"]", func(v any) (any, bool) {
					m, ok := v.(map[string]any)
					x, has := m[name]
					return x, ok && has
				}); err != nil {
					return nil, err
				}
			case strings.Contains(inner, "="):
				k, want, _ := strings.Cut(inner, "=")
				k, want = strings.TrimSpace(k), unquote(strings.TrimSpace(want))
				if err := step("["+inner+"]", func(v any) (any, bool) {
					list, _ := v.([]any)
					for _, el := range list {
						if m, ok := el.(map[string]any); ok && fmt.Sprint(m[k]) == want {
							return el, true
						}
					}
					return nil, false
				}); err != nil {
					return nil, err
				}
			default:
				n, err := strconv.Atoi(inner)
				if err != nil {
					return nil, bad("has [" + inner + "], which is neither a number, a \"key\", key=value nor *")
				}
				if err := step("["+inner+"]", func(v any) (any, bool) {
					list, _ := v.([]any)
					i := n
					if i < 0 {
						i += len(list)
					}
					if i < 0 || i >= len(list) {
						return nil, false
					}
					return list[i], true
				}); err != nil {
					return nil, err
				}
			}
		default:
			return nil, bad("cannot be read at " + cut(p, 20))
		}
	}
	if checkOnly {
		return nil, nil
	}
	var value any = cur
	if !many {
		value = cur[0]
	}
	if !hasAgg {
		if many {
			return nil, fail("end the path with | sum, | count, | avg, | min, | max, | first or | last", "%s gives %d values, and a number is one.", whole, len(cur))
		}
		return value, nil
	}
	list, ok := value.([]any)
	if !ok {
		return nil, fail("", "%s is not a list, so there is nothing to %s.", where, agg)
	}
	if agg == "count" {
		return float64(len(list)), nil
	}
	if len(list) == 0 {
		return nil, fail("", "%s is an empty list.", where)
	}
	if agg == "first" {
		return list[0], nil
	}
	if agg == "last" {
		return list[len(list)-1], nil
	}
	var nums []float64
	for _, v := range list {
		if n, ok := asNumber(v); ok {
			nums = append(nums, n)
		}
	}
	if len(nums) == 0 {
		return nil, fail("", "%s holds no numbers.", where)
	}
	out := nums[0]
	for _, n := range nums[1:] {
		switch agg {
		case "sum", "avg":
			out += n
		case "min":
			out = math.Min(out, n)
		case "max":
			out = math.Max(out, n)
		}
	}
	if agg == "avg" {
		out /= float64(len(nums))
	}
	return out, nil
}

func asNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, _, ok := parseNumber(x)
		return f, ok
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// extractStats reads a recipe's numbers out of an answer.
func extractStats(body []byte, extract []Extract) (stats []Stat, read int) {
	var doc any
	var docErr error
	parsed := false
	for _, e := range extract {
		st := Stat{Label: e.Label, Unit: e.Unit, Metric: e.Metric}
		var got any
		var err error
		if e.Regex != "" {
			re, cerr := regexp.Compile(e.Regex)
			if cerr != nil {
				err = cerr
			} else if m := re.FindSubmatch(body); m == nil {
				err = fmt.Errorf("the regex matched nothing")
			} else if len(m) > 1 {
				got = string(m[1])
			} else {
				got = string(m[0])
			}
		} else {
			if !parsed {
				parsed = true
				docErr = json.Unmarshal(body, &doc)
			}
			if docErr != nil {
				err = fmt.Errorf("the answer is not JSON (it starts: %s)", cut(strings.TrimSpace(string(body)), 80))
			} else {
				got, err = jsonPath(doc, e.Path, false)
			}
		}
		switch {
		case err != nil:
			st.Error = cut(err.Error(), 300)
		case got == nil:
			st.Error = "the value there is null"
		default:
			if n, ok := asNumber(got); ok {
				st.Value = &n
				if s, isText := got.(string); isText {
					if _, unit, _ := parseNumber(s); unit != "" && st.Unit == "" {
						st.Unit = unit
					}
				}
				read++
			} else if s, isText := got.(string); isText {
				st.Text = cut(strings.TrimSpace(s), 200)
				read++
			} else {
				raw, _ := json.Marshal(got)
				st.Error = "not a number: " + cut(string(raw), 120)
			}
		}
		stats = append(stats, st)
	}
	return stats, read
}

// runRecipe reads a source once, here. On the hub that is the public
// internet unless the user allowed more; on a device (local) it is that
// device's network, which is the point of asking a device.
func runRecipe(cfg Config, src MetricSource, local bool) Snapshot {
	snap := Snapshot{Source: src.ID, Title: src.Name, Link: src.Link, Captured: time.Now(), Status: "error", Stats: []Stat{}}
	rc, err := cleanRecipe(src.Kind, src.Recipe)
	if err != nil {
		snap.Error = err.Error()
		return snap
	}
	var body []byte
	switch src.Kind {
	case "url_json", "url_text":
		body, err = fetchRecipe(rc, local || src.Private)
	case "command":
		body, err = runMetricCmd(cfg, rc)
	default:
		err = fail("", "a %s source is not read; its numbers are reported.", src.Kind)
	}
	if err != nil {
		snap.Error = err.Error()
		if ce, ok := err.(*CLIError); ok && ce.Hint != "" {
			snap.Error += " (" + ce.Hint + ")"
		}
		return snap
	}
	stats, read := extractStats(body, rc.Extract)
	snap.Stats = stats
	if read == 0 {
		snap.Error = "none of the numbers could be read"
		if len(stats) > 0 {
			snap.Error += ": " + stats[0].Label + ": " + stats[0].Error
		}
		return snap
	}
	snap.Status = "ok"
	if src.Privacy.Upload == "raw" {
		if json.Valid(body) && len(body) <= 256<<10 {
			snap.Raw = body
		} else if text := string(body); len(text) <= 64<<10 {
			snap.Raw, _ = json.Marshal(text)
		}
	}
	return snap
}

// ---- keeping what was read ----

func appendPoints(points []Point) error {
	for _, p := range points {
		if err := appendJSONL(pointsPath(p.Project, p.Metric), p); err != nil {
			return err
		}
	}
	return nil
}

// reportPoints files values somebody reported.
func reportPoints(points []Point, by string) (int, error) {
	if len(points) == 0 || len(points) > 5000 {
		return 0, usageErr("", "report between 1 and 5000 points at a time.")
	}
	now := time.Now()
	for i := range points {
		p := &points[i]
		key, err := metricKey(p.Metric)
		if err != nil {
			return 0, err
		}
		p.Metric, p.Project, p.By = key, strings.TrimSpace(p.Project), by
		if math.IsNaN(p.V) || math.IsInf(p.V, 0) {
			return 0, usageErr("", "%s: the value is not a number.", p.Metric)
		}
		if p.T.IsZero() {
			p.T = now
		}
		if p.T.After(now.Add(48 * time.Hour)) {
			return 0, usageErr("", "%s: %s is in the future.", p.Metric, p.T.Format(time.RFC3339))
		}
		if len([]rune(p.Unit)) > 12 || len([]rune(p.Project)) > 80 {
			return 0, usageErr("", "%s: the unit or project is too long.", p.Metric)
		}
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return 0, err
	}
	defer release()
	if err := appendPoints(points); err != nil {
		return 0, err
	}
	if !trusted(by) {
		audit(by, "metric.report", points[0].Metric, fmt.Sprintf("%d points", len(points)))
	}
	return len(points), nil
}

// storeSnapshot keeps a reading of a source: the snapshot for its day, a
// point for every number in it, and on the source when it last worked. A
// failed reading replaces nothing; it only marks the source.
func storeSnapshot(snap Snapshot, by string) error {
	src, err := findMetricSource(snap.Source)
	if err != nil {
		return err
	}
	if snap.Captured.IsZero() || snap.Captured.After(time.Now().Add(time.Hour)) {
		snap.Captured = time.Now()
	}
	snap.Source, snap.By = src.ID, by
	if snap.Title == "" {
		snap.Title = src.Name
	}
	if snap.Link == "" {
		snap.Link = src.Link
	}
	snap.Date = snap.Captured.In(time.Local).Format(dateFmt)
	mark := func(run SourceRun, ok bool) error {
		return changeMetricSources(func(all *[]MetricSource) error {
			for i := range *all {
				if (*all)[i].ID == src.ID {
					(*all)[i].LastRun = run
					if ok {
						(*all)[i].LastOK = run.At
					}
				}
			}
			return nil
		})
	}
	if snap.Status != "ok" {
		if snap.Error == "" {
			snap.Error = "the reading failed"
		}
		return mark(SourceRun{At: snap.Captured, Status: "error", Error: cut(snap.Error, 500)}, false)
	}
	if len(snap.Stats) > 60 || len(snap.Series) > 30 || len(snap.Raw) > 512<<10 || len([]rune(snap.Summary)) > 1000 {
		return usageErr("", "a snapshot holds at most 60 numbers, 30 series, 512 KB of raw data and a 1000 character summary.")
	}
	if src.Privacy.Upload != "raw" {
		snap.Raw = nil
	}
	var points []Point
	for i := range snap.Stats {
		st := &snap.Stats[i]
		st.Label = strings.TrimSpace(st.Label)
		if st.Label == "" {
			return usageErr("", "every number in a snapshot needs a label.")
		}
		key := st.Metric
		if key == "" {
			key = st.Label
		}
		if key, err = metricKey(key); err != nil {
			return err
		}
		st.Metric = key
		if st.Value != nil && !math.IsNaN(*st.Value) && !math.IsInf(*st.Value, 0) {
			points = append(points, Point{T: snap.Captured, V: *st.Value, Unit: st.Unit, Project: src.Project, Metric: key, Source: src.ID, By: by})
		}
	}
	for _, se := range snap.Series {
		key := se.Metric
		if key == "" {
			key = se.Label
		}
		if key, err = metricKey(key); err != nil {
			return err
		}
		for _, pt := range se.Points {
			if len(pt) != 2 {
				return usageErr(`e.g. ["2026-12-24", 12345]`, "a series point is a date and a value.")
			}
			day, _ := pt[0].(string)
			t, terr := time.ParseInLocation(dateFmt, day, time.Local)
			if terr != nil {
				if t, terr = time.Parse(time.RFC3339, day); terr != nil {
					return usageErr(`e.g. ["2026-12-24", 12345]`, "%q is not a date.", pt[0])
				}
			}
			v, ok := asNumber(pt[1])
			if !ok {
				return usageErr("", "%v is not a number.", pt[1])
			}
			points = append(points, Point{T: t, V: v, Unit: se.Unit, Project: src.Project, Metric: key, Source: src.ID, By: by})
		}
	}
	if snap.Stats == nil {
		snap.Stats = []Stat{}
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	err = writeJSON(filepath.Join(snapshotDir(src.ID), snap.Date+".json"), snap)
	if err == nil {
		err = appendPoints(points)
	}
	release()
	if err != nil {
		return err
	}
	return mark(SourceRun{At: snap.Captured, Status: "ok"}, true)
}

// snapshotDates lists the days a source has a snapshot for, oldest first.
func snapshotDates(source string) []string {
	var out []string
	files, _ := os.ReadDir(snapshotDir(source))
	for _, f := range files {
		if d, ok := strings.CutSuffix(f.Name(), ".json"); ok {
			if _, err := time.Parse(dateFmt, d); err == nil {
				out = append(out, d)
			}
		}
	}
	sort.Strings(out)
	return out
}

func readSnapshot(source, date string) (Snapshot, bool) {
	var s Snapshot
	ok := readJSONFile(filepath.Join(snapshotDir(source), date+".json"), &s)
	return s, ok
}

// latestSnapshot is the newest reading on or before a day ("" for today).
func latestSnapshot(source, onOrBefore string) (Snapshot, bool) {
	dates := snapshotDates(source)
	for i := len(dates) - 1; i >= 0; i-- {
		if onOrBefore == "" || dates[i] <= onOrBefore {
			return readSnapshot(source, dates[i])
		}
	}
	return Snapshot{}, false
}

// ---- series ----

// SeriesQuery asks for a metric's values over time.
type SeriesQuery struct {
	Project string `json:"project,omitempty"`
	Metric  string `json:"metric"`
	Range   string `json:"range,omitempty"` // 30d, 12w, 6m, 1y, all
	From    string `json:"from,omitempty"`  // YYYY-MM-DD, instead of range
	To      string `json:"to,omitempty"`
	Bucket  string `json:"bucket,omitempty"` // day, week, month, raw
	Agg     string `json:"agg,omitempty"`    // last, sum, avg, min, max
}

type SeriesPoint struct {
	Date  string    `json:"date"`
	T     time.Time `json:"ts,omitzero"`
	Value float64   `json:"value"`
}

type SeriesResult struct {
	Project string        `json:"project,omitempty"`
	Metric  string        `json:"metric"`
	Unit    string        `json:"unit,omitempty"`
	Bucket  string        `json:"bucket"`
	Agg     string        `json:"agg"`
	From    string        `json:"from"`
	To      string        `json:"to"`
	Points  []SeriesPoint `json:"points"`
	Summary SeriesSummary `json:"summary"`
}

type SeriesSummary struct {
	Count    int      `json:"count"`
	Latest   *float64 `json:"latest"`
	Previous *float64 `json:"previous"`
	Change   *float64 `json:"change"`
	Percent  *float64 `json:"change_percent"`
	Min      *float64 `json:"min"`
	Max      *float64 `json:"max"`
}

var rangeRe = regexp.MustCompile(`^(\d{1,4})([dwmy])$`)

func rangeStart(spec string, end time.Time) (time.Time, error) {
	spec = strings.ToLower(strings.TrimSpace(spec))
	if spec == "" {
		spec = "30d"
	}
	if spec == "all" {
		return time.Time{}, nil
	}
	m := rangeRe.FindStringSubmatch(spec)
	if m == nil {
		return time.Time{}, usageErr("e.g. 7d, 12w, 6m, 1y, all", "%q is not a range.", spec)
	}
	n, _ := strconv.Atoi(m[1])
	if n == 0 {
		return time.Time{}, usageErr("", "a range of nothing.")
	}
	day := time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, end.Location())
	switch m[2] {
	case "d":
		return day.AddDate(0, 0, -(n - 1)), nil
	case "w":
		return day.AddDate(0, 0, -(7*n - 1)), nil
	case "m":
		return day.AddDate(0, -n, 1), nil
	}
	return day.AddDate(-n, 0, 1), nil
}

func readPoints(project, metric string) []Point {
	return readJSONL[Point](pointsPath(project, metric))
}

// querySeries reads a metric over a period, one value per bucket.
func querySeries(q SeriesQuery) (SeriesResult, error) {
	key, err := metricKey(q.Metric)
	if err != nil {
		return SeriesResult{}, err
	}
	res := SeriesResult{Project: strings.TrimSpace(q.Project), Metric: key, Bucket: q.Bucket, Agg: q.Agg, Points: []SeriesPoint{}}
	if res.Bucket == "" {
		res.Bucket = "day"
	}
	if res.Agg == "" {
		res.Agg = "last"
	}
	if !contains([]string{"day", "week", "month", "raw"}, res.Bucket) {
		return res, usageErr("", "bucket is day, week, month or raw, not %q.", res.Bucket)
	}
	if !contains([]string{"last", "sum", "avg", "min", "max"}, res.Agg) {
		return res, usageErr("", "agg is last, sum, avg, min or max, not %q.", res.Agg)
	}
	now := time.Now()
	end := now
	if q.To != "" {
		t, err := time.ParseInLocation(dateFmt, q.To, time.Local)
		if err != nil {
			return res, usageErr("", "to is YYYY-MM-DD, not %q.", q.To)
		}
		end = t.Add(24*time.Hour - time.Second)
	}
	var start time.Time
	if q.From != "" {
		if start, err = time.ParseInLocation(dateFmt, q.From, time.Local); err != nil {
			return res, usageErr("", "from is YYYY-MM-DD, not %q.", q.From)
		}
	} else if start, err = rangeStart(q.Range, end); err != nil {
		return res, err
	}
	points := readPoints(res.Project, key)
	sort.SliceStable(points, func(i, j int) bool { return points[i].T.Before(points[j].T) })
	type bucket struct {
		label  string
		t      time.Time
		values []float64
	}
	var buckets []*bucket
	byLabel := map[string]*bucket{}
	for _, p := range points {
		if p.T.Before(start) || p.T.After(end) {
			continue
		}
		if p.Unit != "" {
			res.Unit = p.Unit
		}
		t := p.T.In(time.Local)
		label := t.Format(dateFmt)
		switch res.Bucket {
		case "week":
			wd := (int(t.Weekday()) + 6) % 7 // Monday starts it
			label = t.AddDate(0, 0, -wd).Format(dateFmt)
		case "month":
			label = t.Format("2006-01") + "-01"
		case "raw":
			label = t.Format(time.RFC3339Nano)
		}
		b := byLabel[label]
		if b == nil {
			b = &bucket{label: label}
			byLabel[label] = b
			buckets = append(buckets, b)
		}
		b.t = p.T
		b.values = append(b.values, p.V)
	}
	for _, b := range buckets {
		v := b.values[len(b.values)-1]
		switch res.Agg {
		case "sum", "avg":
			v = 0
			for _, x := range b.values {
				v += x
			}
			if res.Agg == "avg" {
				v /= float64(len(b.values))
			}
		case "min":
			for _, x := range b.values {
				v = math.Min(v, x)
			}
		case "max":
			for _, x := range b.values {
				v = math.Max(v, x)
			}
		}
		pt := SeriesPoint{Date: b.label, Value: v}
		if res.Bucket == "raw" {
			pt.Date, pt.T = b.t.In(time.Local).Format(dateFmt), b.t
		}
		res.Points = append(res.Points, pt)
	}
	if !start.IsZero() {
		res.From = start.Format(dateFmt)
	} else if len(res.Points) > 0 {
		res.From = res.Points[0].Date
	}
	res.To = end.Format(dateFmt)
	res.Summary = summarize1(res.Points)
	return res, nil
}

func summarize1(points []SeriesPoint) SeriesSummary {
	s := SeriesSummary{Count: len(points)}
	if len(points) == 0 {
		return s
	}
	lo, hi := points[0].Value, points[0].Value
	for _, p := range points {
		lo, hi = math.Min(lo, p.Value), math.Max(hi, p.Value)
	}
	last := points[len(points)-1].Value
	s.Latest, s.Min, s.Max = &last, &lo, &hi
	if len(points) > 1 {
		prev := points[len(points)-2].Value
		change := tidy(last - prev)
		s.Previous, s.Change = &prev, &change
		if prev != 0 {
			pct := math.Round(change/math.Abs(prev)*1000) / 10
			s.Percent = &pct
		}
	}
	return s
}

// MetricInfo is one metric as lists show it.
type MetricInfo struct {
	Project string    `json:"project,omitempty"`
	Metric  string    `json:"metric"`
	Unit    string    `json:"unit,omitempty"`
	Source  string    `json:"source_id,omitempty"`
	Points  int       `json:"points"`
	First   time.Time `json:"first_ts"`
	Last    time.Time `json:"last_ts"`
	Latest  float64   `json:"latest"`
}

// listMetrics names every metric there are points for.
func listMetrics(project string) []MetricInfo {
	out := []MetricInfo{}
	root := filepath.Join(homeDir(), "metrics")
	dirs, _ := os.ReadDir(root)
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(root, d.Name()))
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".jsonl") {
				continue
			}
			points := readJSONL[Point](filepath.Join(root, d.Name(), f.Name()))
			if len(points) == 0 {
				continue
			}
			sort.SliceStable(points, func(i, j int) bool { return points[i].T.Before(points[j].T) })
			last := points[len(points)-1]
			if project != "" && !strings.EqualFold(last.Project, project) {
				continue
			}
			info := MetricInfo{Project: last.Project, Metric: last.Metric, Source: last.Source, Points: len(points), First: points[0].T, Last: last.T, Latest: last.V}
			for _, p := range points {
				if p.Unit != "" {
					info.Unit = p.Unit
				}
			}
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Project != out[j].Project {
			return out[i].Project < out[j].Project
		}
		return out[i].Metric < out[j].Metric
	})
	return out
}

// backfillMetric reads a number that was not asked for at the time out of
// the answers a source kept (privacy.upload raw), one point per kept day.
func backfillMetric(ref string, e Extract, by string) (int, error) {
	src, err := findMetricSource(ref)
	if err != nil {
		return 0, err
	}
	e.Label = strings.TrimSpace(e.Label)
	if e.Metric == "" {
		e.Metric = e.Label
	}
	if e.Metric, err = metricKey(e.Metric); err != nil {
		return 0, err
	}
	if (e.Path == "") == (e.Regex == "") {
		return 0, usageErr("", "name a path or a regex, one of the two.")
	}
	if e.Path != "" {
		if _, err := jsonPath(nil, e.Path, true); err != nil {
			return 0, err
		}
	} else if _, err := regexp.Compile(e.Regex); err != nil {
		return 0, usageErr("", "the regex does not compile: %v", err)
	}
	have := map[string]bool{}
	for _, p := range readPoints(src.Project, e.Metric) {
		have[p.T.In(time.Local).Format(dateFmt)] = true
	}
	var points []Point
	kept := 0
	for _, d := range snapshotDates(src.ID) {
		snap, ok := readSnapshot(src.ID, d)
		if !ok || len(snap.Raw) == 0 {
			continue
		}
		kept++
		body := []byte(snap.Raw)
		var text string
		if json.Unmarshal(body, &text) == nil {
			body = []byte(text) // a page kept as text
		}
		stats, read := extractStats(body, []Extract{e})
		if read == 0 || stats[0].Value == nil || have[d] {
			continue
		}
		points = append(points, Point{T: snap.Captured, V: *stats[0].Value, Unit: e.Unit, Project: src.Project, Metric: e.Metric, Source: src.ID, By: by})
	}
	if kept == 0 {
		return 0, fail("set \"privacy\": {\"upload\": \"raw\"} on the source, and its answers are kept from then on",
			"%s kept none of its answers, so there is nothing to read back.", src.Name)
	}
	if len(points) == 0 {
		return 0, nil
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return 0, err
	}
	defer release()
	if !trusted(by) {
		audit(by, "metric.backfill", src.ID, fmt.Sprintf("%s: %d points", e.Metric, len(points)))
	}
	return len(points), appendPoints(points)
}

// ---- what the page and an agent are shown ----

// CardStat is a snapshot's number beside the one before it.
type CardStat struct {
	Stat
	Previous *float64  `json:"previous,omitempty"`
	Change   *float64  `json:"change,omitempty"`
	Percent  *float64  `json:"change_percent,omitempty"`
	Trend    []float64 `json:"trend,omitempty"`
}

// SourceCard is a source with its latest reading.
type SourceCard struct {
	MetricSource
	Freshness string     `json:"freshness"`
	Secrets   []string   `json:"secrets,omitempty"`
	Snapshot  *Snapshot  `json:"snapshot,omitempty"`
	Stats     []CardStat `json:"stats"`
	Days      int        `json:"days"`
	Inside    bool       `json:"inside,omitempty"` // the address is inside a private network
}

// endpointInside reports whether a recipe's address is, as written, inside a
// private network: what the user is told before allowing the hub to read it.
func endpointInside(rc Recipe) bool {
	u, err := url.Parse(envRefRe.ReplaceAllString(rc.Endpoint, "x"))
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if ip := net.ParseIP(host); ip != nil {
		return !publicIP(ip)
	}
	return host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".lan") || !strings.Contains(host, ".")
}

func sourceCard(s MetricSource, now time.Time) SourceCard {
	c := SourceCard{MetricSource: s, Freshness: s.freshness(now), Secrets: s.Recipe.secretNames(), Stats: []CardStat{}, Inside: endpointInside(s.Recipe)}
	dates := snapshotDates(s.ID)
	c.Days = len(dates)
	if len(dates) == 0 {
		return c
	}
	snap, ok := readSnapshot(s.ID, dates[len(dates)-1])
	if !ok {
		return c
	}
	snap.Raw = nil
	c.Snapshot = &snap
	var prev Snapshot
	if len(dates) > 1 {
		prev, _ = readSnapshot(s.ID, dates[len(dates)-2])
	}
	for _, st := range snap.Stats {
		cs := CardStat{Stat: st}
		if st.Value != nil {
			for _, p := range prev.Stats {
				if p.Label == st.Label && p.Value != nil {
					v, change := *p.Value, tidy(*st.Value-*p.Value)
					cs.Previous, cs.Change = &v, &change
					if v != 0 {
						pct := math.Round(change/math.Abs(v)*1000) / 10
						cs.Percent = &pct
					}
				}
			}
			if res, err := querySeries(SeriesQuery{Project: s.Project, Metric: st.Metric, Range: "30d"}); err == nil && len(res.Points) > 1 {
				for _, p := range res.Points {
					cs.Trend = append(cs.Trend, p.Value)
				}
			}
		}
		c.Stats = append(c.Stats, cs)
	}
	return c
}

func sourceCards(project string) []SourceCard {
	now := time.Now()
	out := []SourceCard{}
	for _, s := range loadMetricSources() {
		if project == "" || strings.EqualFold(s.Project, project) {
			out = append(out, sourceCard(s, now))
		}
	}
	return out
}

// ---- running by the clock ----

var (
	sourceBusy   = map[string]bool{}
	sourceBusyMu sync.Mutex
)

// fetchParams is what a device is sent to read a source: the recipe and
// nothing else of the source.
func fetchParams(s MetricSource) map[string]any {
	return map[string]any{"id": s.ID, "name": s.Name, "kind": s.Kind, "recipe": s.Recipe, "privacy": s.Privacy}
}

func jobSourceID(j Job) string {
	var p struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(j.Params, &p)
	return p.ID
}

// runMetricSource reads a source now. On the hub it waits for the answer; a
// source read by a device becomes a job for it, and asked is true.
func runMetricSource(cfg Config, src MetricSource, by string) (snap Snapshot, asked bool, err error) {
	if src.Kind == "push" {
		return snap, false, fail("report them: daybook metric snapshot, or the report_snapshot tool", "%s is not read by Daybook; its numbers are reported.", src.Name)
	}
	if !src.Enabled {
		return snap, false, fail("the user enables it on the page (Boards → Sources), or with `daybook metric source enable "+src.ID+"`", "%s waits for the user to enable it.", src.Name)
	}
	_ = changeMetricSources(func(all *[]MetricSource) error {
		for i := range *all {
			if (*all)[i].ID == src.ID {
				(*all)[i].Asked = time.Now()
			}
		}
		return nil
	})
	if src.Runner != "hub" {
		for _, j := range loadJobs() {
			if j.Capability == "metric.fetch" && jobSourceID(j) == src.ID && (j.Status == jobPending || j.Status == jobAwaiting || j.Status == jobRunning) {
				return snap, true, nil // it is asked already
			}
		}
		life := 20 * time.Hour
		if sc, _ := parseSchedule(src.Schedule); sc.kind == "hourly" {
			life = 50 * time.Minute
		}
		_, err := createJob(src.Runner, "metric.fetch", fetchParams(src), by, life)
		return snap, true, err
	}
	sourceBusyMu.Lock()
	if sourceBusy[src.ID] {
		sourceBusyMu.Unlock()
		return snap, false, fail("", "%s is being read right now.", src.Name)
	}
	sourceBusy[src.ID] = true
	sourceBusyMu.Unlock()
	defer func() {
		sourceBusyMu.Lock()
		delete(sourceBusy, src.ID)
		sourceBusyMu.Unlock()
	}()
	snap = runRecipe(cfg, src, false)
	if err := storeSnapshot(snap, byDaybook); err != nil {
		return snap, false, err
	}
	return snap, false, nil
}

// runDueSources starts every reading that fell due, and marks the sources
// whose device never answered.
func runDueSources(cfg Config, now time.Time) {
	jobs := loadJobs()
	for _, src := range loadMetricSources() {
		if !src.Enabled || src.Kind == "push" {
			continue
		}
		if src.Runner != "hub" {
			// The newest job for this source says how the asking went.
			for i := len(jobs) - 1; i >= 0; i-- {
				j := jobs[i]
				if j.Capability != "metric.fetch" || jobSourceID(j) != src.ID {
					continue
				}
				over := j.Status == jobExpired || j.Status == jobFailed || j.Status == jobRefused || j.Status == jobCancelled
				if over && src.LastRun.At.Before(j.Updated) {
					why := j.Error
					if why == "" {
						why = j.Status
					}
					_ = storeSnapshot(Snapshot{Source: src.ID, Status: "error", Captured: j.Updated, Error: src.Runner + ": " + why}, "device:"+src.Runner)
				}
				break
			}
		}
		sc, err := parseSchedule(src.Schedule)
		if err != nil || sc.kind == "manual" {
			continue
		}
		due := sc.lastDue(now)
		last := src.Asked
		if src.LastRun.At.After(last) {
			last = src.LastRun.At
		}
		// Due and not tried since; or it failed, and an hour went by.
		retry := src.LastRun.Status == "error" && now.Sub(last) > time.Hour && src.Runner == "hub"
		if !last.Before(due) && !retry {
			continue
		}
		go func(src MetricSource) { _, _, _ = runMetricSource(cfg, src, byDaybook) }(src)
	}
}

// previewLimit keeps an agent from using the hub to fetch at will.
var (
	previewMu    sync.Mutex
	previewTimes []time.Time
)

func previewAllowed() bool {
	previewMu.Lock()
	defer previewMu.Unlock()
	now := time.Now()
	kept := previewTimes[:0]
	for _, t := range previewTimes {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	previewTimes = kept
	if len(previewTimes) >= 40 {
		return false
	}
	previewTimes = append(previewTimes, now)
	return true
}

// previewSource tries a recipe that is not confirmed yet, as far as that is
// harmless: a public address, read by the hub, with no secret in it. It
// stores nothing.
func previewSource(cfg Config, src MetricSource) map[string]any {
	no := func(why string) map[string]any { return map[string]any{"tried": false, "why_not": why} }
	switch {
	case src.Kind == "push":
		return no("nothing is fetched for a push source")
	case src.Kind == "command":
		return no("a command runs only after the user enabled the source")
	case src.Runner != "hub":
		return no("it is read by " + src.Runner + ", after the user enabled it and allowed it there")
	case len(src.Recipe.secretNames()) > 0:
		return no("it carries a secret, which is sent only after the user enabled the source")
	case !previewAllowed():
		return no("too many trial readings in the last hour")
	}
	src.Private = false
	snap := runRecipe(cfg, src, false)
	out := map[string]any{"tried": true, "status": snap.Status, "stats": snap.Stats}
	if snap.Error != "" {
		out["error"] = snap.Error
	}
	return out
}

// ---- routes ----

func metricRoutes(mux *hubMux) {
	mux.scoped("GET /api/metrics", "metrics:read", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"metrics": listMetrics(r.URL.Query().Get("project"))})
	})
	mux.scoped("GET /api/metrics/series", "metrics:read", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		res, err := querySeries(SeriesQuery{Project: q.Get("project"), Metric: q.Get("metric"), Range: q.Get("range"), From: q.Get("from"), To: q.Get("to"), Bucket: q.Get("bucket"), Agg: q.Get("agg")})
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})
	mux.scoped("POST /api/metrics/points", "metrics:write", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Point
			Points []Point `json:"points"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		points := body.Points
		if len(points) == 0 {
			points = []Point{body.Point}
		}
		n, err := reportPoints(points, whoOf(r).by)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "stored": n})
	})
	mux.scoped("GET /api/sources", "metrics:read", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, map[string]any{"sources": sourceCards(r.URL.Query().Get("project"))})
	})
	mux.scoped("GET /api/sources/{id}", "metrics:read", func(w http.ResponseWriter, r *http.Request) {
		src, err := findMetricSource(r.PathValue("id"))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"source": sourceCard(src, time.Now()), "dates": snapshotDates(src.ID)})
	})
	mux.scoped("GET /api/sources/{id}/snapshots", "metrics:read", func(w http.ResponseWriter, r *http.Request) {
		src, err := findMetricSource(r.PathValue("id"))
		if err != nil {
			sendErr(w, err)
			return
		}
		limit := 30
		fmt.Sscan(r.URL.Query().Get("limit"), &limit)
		sendJSON(w, 200, map[string]any{"snapshots": querySnapshots(src.ID, r.URL.Query().Get("from"), r.URL.Query().Get("to"), limit, r.URL.Query().Get("raw") == "1")})
	})
	save := func(w http.ResponseWriter, r *http.Request, id string) {
		var in SourceInput
		if err := readBody(r, &in); err != nil {
			sendErr(w, err)
			return
		}
		src, err := saveMetricSource(id, in, whoOf(r).by)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "source": sourceCard(src, time.Now())})
	}
	mux.scoped("POST /api/sources", "metrics:write", func(w http.ResponseWriter, r *http.Request) { save(w, r, "") })
	mux.scoped("PUT /api/sources/{id}", "metrics:write", func(w http.ResponseWriter, r *http.Request) {
		src, err := findMetricSource(r.PathValue("id"))
		if err != nil {
			sendErr(w, err)
			return
		}
		save(w, r, src.ID)
	})
	mux.scoped("POST /api/sources/{id}/snapshots", "metrics:write", func(w http.ResponseWriter, r *http.Request) {
		var snap Snapshot
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&snap); err != nil {
			sendErr(w, usageErr("", "the request body is not valid JSON, or is larger than 2 MB."))
			return
		}
		res, err := reportSnapshot(r.PathValue("id"), snap, whoOf(r).by)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})
	// The switch, the trial and the removal are the user's: no token reaches these.
	mux.HandleFunc("POST /api/sources/{id}/enable", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Enabled *bool `json:"enabled"`
			Private bool  `json:"private"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		on := body.Enabled == nil || *body.Enabled
		src, err := enableMetricSource(r.PathValue("id"), on, body.Private)
		if err != nil {
			sendErr(w, err)
			return
		}
		if on && src.Kind != "push" {
			go func() { _, _, _ = runMetricSource(loadConfig(), src, byYou) }()
		}
		sendJSON(w, 200, map[string]any{"ok": true, "source": sourceCard(src, time.Now())})
	})
	mux.HandleFunc("POST /api/sources/{id}/run", func(w http.ResponseWriter, r *http.Request) {
		src, err := findMetricSource(r.PathValue("id"))
		if err != nil {
			sendErr(w, err)
			return
		}
		snap, asked, err := runMetricSource(loadConfig(), src, byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		src, _ = findMetricSource(src.ID)
		sendJSON(w, 200, map[string]any{"ok": snap.Status == "ok" || asked, "asked": asked, "error": snap.Error, "source": sourceCard(src, time.Now())})
	})
	mux.HandleFunc("DELETE /api/sources/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := removeMetricSource(r.PathValue("id")); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}

// querySnapshots lists a source's readings, newest first.
func querySnapshots(source, from, to string, limit int, raw bool) []Snapshot {
	out := []Snapshot{}
	dates := snapshotDates(source)
	if limit <= 0 || limit > 400 {
		limit = 30
	}
	for i := len(dates) - 1; i >= 0 && len(out) < limit; i-- {
		if (from != "" && dates[i] < from) || (to != "" && dates[i] > to) {
			continue
		}
		if s, ok := readSnapshot(source, dates[i]); ok {
			if !raw {
				s.Raw = nil
			}
			out = append(out, s)
		}
	}
	return out
}

// reportSnapshot files a reading somebody made themselves. A source that
// does not exist yet is made on the spot: nothing is fetched for it, so
// there is nothing to confirm.
func reportSnapshot(ref string, snap Snapshot, by string) (map[string]any, error) {
	ref = strings.TrimSpace(ref)
	src, err := findMetricSource(ref)
	created := false
	if err != nil {
		if ref == "" || strings.HasPrefix(ref, "src_") {
			return nil, err
		}
		in := SourceInput{Name: &ref, Kind: ptrTo("push")}
		if snap.Link != "" {
			in.Link = &snap.Link
		}
		if src, err = saveMetricSource("", in, by); err != nil {
			return nil, err
		}
		created = true
	}
	if src.Kind != "push" && !trusted(by) && !strings.HasPrefix(by, "device:") {
		return nil, fail("report under another name; a source of kind push takes reported numbers", "%s is read by Daybook itself; its numbers are not reported from outside.", src.Name)
	}
	snap.Source, snap.Status, snap.Error = src.ID, "ok", ""
	if len(snap.Stats) == 0 && len(snap.Series) == 0 {
		return nil, usageErr(`e.g. "stats": [{"label": "DAU", "value": 12345}]`, "a snapshot needs at least one number.")
	}
	if err := storeSnapshot(snap, by); err != nil {
		return nil, err
	}
	if !trusted(by) {
		audit(by, "snapshot.report", src.ID, fmt.Sprintf("%s: %d numbers", src.Name, len(snap.Stats)))
	}
	src, _ = findMetricSource(src.ID)
	return map[string]any{"ok": true, "source_id": src.ID, "created_source": created, "date": time.Now().Format(dateFmt), "source": sourceCard(src, time.Now())}, nil
}

// ---- commands ----

func sourceLine(c SourceCard) string {
	var nums []string
	for _, st := range c.Stats {
		switch {
		case st.Value != nil:
			nums = append(nums, st.Label+" "+fmtNumber(*st.Value)+st.Unit)
		case st.Text != "":
			nums = append(nums, st.Label+" "+st.Text)
		}
	}
	when := "never read"
	if !c.LastOK.IsZero() {
		when = "read " + c.LastOK.Local().Format("2006-01-02 15:04")
	}
	line := fmt.Sprintf("%s  %-8s %-9s %-22s %s  %s", c.ID, c.Freshness, c.Kind, c.Name, when, strings.Join(nums, " · "))
	if c.LastRun.Status == "error" {
		line += "\n    failed: " + c.LastRun.Error
	}
	return line
}

func fmtNumber(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatFloat(v, 'f', 0, 64)
	}
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

const sourceHelp = `A source is JSON:

{"name": "Project A dashboard",
 "project": "project-a",
 "kind": "url_json",
 "runner": "hub",
 "schedule": "daily 08:00",
 "source_url": "https://stats.example.com/dash/a",
 "recipe": {
   "endpoint": "https://stats.example.com/api/summary?site=a",
   "headers": {"Authorization": "Bearer {env:DAYBOOK_STATS_TOKEN}"},
   "extract": [
     {"label": "DAU", "path": "$.data.dau"},
     {"label": "Conversion", "path": "$.data.cvr", "unit": "%"}]},
 "privacy": {"upload": "stats_only"}}

kind: url_json (an address that answers JSON, read with paths), url_text (a page, read with regexes), command (the name of a command in metric_cmds on the runner; its output is read with paths or regexes), push (nothing is read; numbers are reported with ` + "`daybook metric snapshot`" + `).
runner: hub, or the name of a device that reads it from inside its own network. A device asks the person there once before it starts.
schedule: daily HH:MM, hourly, or manual.
source_url: where a person opens the detail; the card links there.
path: $.data.dau · $.rows[0].n · $.rows[-1].n · $["odd key"] · $.rows[name=dau].value · $.rows[*].n | sum (also count avg min max first last).
A credential is never written into a recipe: name it as {env:NAME} and set the value on the machine that reads the source, with ` + "`daybook secret set NAME`" + `.
privacy.upload: stats_only keeps the numbers; raw also keeps what was answered, so that another number can be read out of old days later.`

func metricCommands() []*Cmd {
	hubOnly := func(what string) error {
		if err := userOnly(what); err != nil {
			return err
		}
		if loadConfig().joined() {
			return fail("run it on the hub, or use its page", "this is done on the hub.")
		}
		return nil
	}
	return []*Cmd{
		{
			Path:       []string{"metric", "list"},
			Summary:    "List the metrics there are numbers for.",
			Discussion: "A metric is a project, a name and its values over time. They come from `daybook metric report`, from snapshots, and from the sources Daybook reads by itself.",
			Opts:       []Opt{{Name: "project", Value: "name", Summary: "Only this project's."}},
			Run: func(c *Ctx) (any, string, error) {
				var res struct {
					Metrics []MetricInfo `json:"metrics"`
				}
				if cfg := loadConfig(); cfg.joined() {
					if err := hubCall(cfg, "GET", "/api/metrics?project="+url.QueryEscape(c.Str("project")), nil, &res, 30*time.Second); err != nil {
						return nil, "", err
					}
				} else {
					res.Metrics = listMetrics(c.Str("project"))
				}
				var b strings.Builder
				for _, m := range res.Metrics {
					fmt.Fprintf(&b, "%-16s %-28s %12s%s  %d points, last %s\n", m.Project, m.Metric, fmtNumber(m.Latest), m.Unit, m.Points, m.Last.Local().Format("2006-01-02 15:04"))
				}
				if len(res.Metrics) == 0 {
					b.WriteString("No metrics yet. `daybook metric report <name> <value>` files one.\n")
				}
				return map[string]any{"metrics": res.Metrics}, b.String(), nil
			},
		},
		{
			Path:    []string{"metric", "report"},
			Summary: "File one value of a metric, now or at a given time.",
			Args:    []Arg{{Name: "metric", Summary: "The metric's name, e.g. dau."}, {Name: "value", Summary: "The number."}},
			Opts: []Opt{
				{Name: "project", Value: "name", Summary: "The project it belongs to."},
				{Name: "unit", Value: "unit", Summary: "Its unit, e.g. % or ms."},
				{Name: "at", Value: "time", Summary: "When it was measured: RFC 3339 or YYYY-MM-DD. Default now."},
			},
			Examples: []string{"daybook metric report build_seconds 412 --project web --unit s"},
			Run: func(c *Ctx) (any, string, error) {
				v, _, ok := parseNumber(c.Arg(1))
				if !ok {
					return nil, "", usageErr("", "%q is not a number.", c.Arg(1))
				}
				p := Point{Metric: c.Arg(0), V: v, Project: c.Str("project"), Unit: c.Str("unit")}
				if at := c.Str("at"); at != "" {
					t, err := time.Parse(time.RFC3339, at)
					if err != nil {
						if t, err = time.ParseInLocation(dateFmt, at, time.Local); err != nil {
							return nil, "", usageErr("", "--at is RFC 3339 or YYYY-MM-DD, not %q.", at)
						}
					}
					p.T = t
				}
				if res, handled, err := viaHub("POST", "/api/metrics/points", p); handled {
					return res, "Reported to the hub.", err
				}
				if _, err := reportPoints([]Point{p}, cliAuthor()); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "stored": 1}, "Reported.", nil
			},
		},
		{
			Path:    []string{"metric", "series"},
			Summary: "Print a metric's values over a period.",
			Args:    []Arg{{Name: "metric", Summary: "The metric's name."}},
			Opts: []Opt{
				{Name: "project", Value: "name", Summary: "The project it belongs to."},
				{Name: "range", Value: "range", Summary: "7d, 12w, 6m, 1y or all. Default 30d."},
				{Name: "bucket", Value: "day|week|month|raw", Summary: "One value per day (default), week or month, or every point."},
				{Name: "agg", Value: "last|sum|avg|min|max", Summary: "Which value stands for a bucket. Default last."},
			},
			Run: func(c *Ctx) (any, string, error) {
				q := SeriesQuery{Project: c.Str("project"), Metric: c.Arg(0), Range: c.Str("range"), Bucket: c.Str("bucket"), Agg: c.Str("agg")}
				var res SeriesResult
				if cfg := loadConfig(); cfg.joined() {
					v := url.Values{"project": {q.Project}, "metric": {q.Metric}, "range": {q.Range}, "bucket": {q.Bucket}, "agg": {q.Agg}}
					if err := hubCall(cfg, "GET", "/api/metrics/series?"+v.Encode(), nil, &res, 30*time.Second); err != nil {
						return nil, "", err
					}
				} else {
					var err error
					if res, err = querySeries(q); err != nil {
						return nil, "", err
					}
				}
				var b strings.Builder
				for _, p := range res.Points {
					fmt.Fprintf(&b, "%s  %s%s\n", p.Date, fmtNumber(p.Value), res.Unit)
				}
				if len(res.Points) == 0 {
					b.WriteString("No values in that period.\n")
				}
				return res, b.String(), nil
			},
		},
		{
			Path:    []string{"metric", "snapshot"},
			Summary: "File today's numbers of a source you read yourself.",
			Discussion: "For numbers a script or an agent collected: they become the source's card for today and a point of each metric. " +
				"A source with that name is made if there is none.",
			Args: []Arg{{Name: "source", Summary: "The source's name or id."}, {Name: "stats", Summary: `The numbers: JSON like [{"label": "DAU", "value": 12345}, {"label": "Conversion", "value": 4.8, "unit": "%"}], or label=value pairs separated by commas.`}},
			Opts: []Opt{
				{Name: "summary", Value: "text", Summary: "A sentence on what the numbers say."},
				{Name: "url", Value: "address", Summary: "Where the detail is."},
			},
			Examples: []string{`daybook metric snapshot "Project A" "DAU=12345, Conversion=4.8%"`},
			Run: func(c *Ctx) (any, string, error) {
				snap := Snapshot{Summary: c.Str("summary"), Link: c.Str("url")}
				raw := strings.TrimSpace(c.Arg(1))
				if strings.HasPrefix(raw, "[") {
					if err := json.Unmarshal([]byte(raw), &snap.Stats); err != nil {
						return nil, "", usageErr("", "the stats are not a JSON list: %v", err)
					}
				} else {
					for _, pair := range strings.Split(raw, ",") {
						label, val, ok := strings.Cut(pair, "=")
						if !ok {
							return nil, "", usageErr(`e.g. "DAU=12345, Conversion=4.8%"`, "%q is not label=value.", strings.TrimSpace(pair))
						}
						st := Stat{Label: strings.TrimSpace(label)}
						if v, unit, ok := parseNumber(val); ok {
							st.Value, st.Unit = &v, unit
						} else {
							st.Text = strings.TrimSpace(val)
						}
						snap.Stats = append(snap.Stats, st)
					}
				}
				if res, handled, err := viaHub("POST", "/api/sources/"+url.PathEscape(c.Arg(0))+"/snapshots", snap); handled {
					return res, "Filed on the hub.", err
				}
				res, err := reportSnapshot(c.Arg(0), snap, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return res, "Filed.", nil
			},
		},
		{
			Path:    []string{"metric", "source", "list"},
			Summary: "List the metric sources, how fresh each is, and its latest numbers.",
			Run: func(c *Ctx) (any, string, error) {
				var res struct {
					Sources []SourceCard `json:"sources"`
				}
				if cfg := loadConfig(); cfg.joined() {
					if err := hubCall(cfg, "GET", "/api/sources", nil, &res, 30*time.Second); err != nil {
						return nil, "", err
					}
				} else {
					res.Sources = sourceCards("")
				}
				var b strings.Builder
				for _, s := range res.Sources {
					b.WriteString(sourceLine(s) + "\n")
				}
				if len(res.Sources) == 0 {
					b.WriteString("No metric sources. See `daybook metric source add --help`.\n")
				}
				return map[string]any{"sources": res.Sources}, b.String(), nil
			},
		},
		{
			Path:    []string{"metric", "source", "show"},
			Summary: "Print one metric source: its recipe, its state and its latest reading.",
			Args:    []Arg{{Name: "source", Summary: "The source's id or name."}},
			Run: func(c *Ctx) (any, string, error) {
				var res struct {
					Source SourceCard `json:"source"`
				}
				if cfg := loadConfig(); cfg.joined() {
					if err := hubCall(cfg, "GET", "/api/sources/"+url.PathEscape(c.Arg(0)), nil, &res, 30*time.Second); err != nil {
						return nil, "", err
					}
				} else {
					src, err := findMetricSource(c.Arg(0))
					if err != nil {
						return nil, "", err
					}
					res.Source = sourceCard(src, time.Now())
				}
				raw, _ := json.MarshalIndent(res.Source.MetricSource, "", "  ")
				return map[string]any{"source": res.Source}, sourceLine(res.Source) + "\n\n" + string(raw), nil
			},
		},
		{
			Path:    []string{"metric", "source", "add"},
			Summary: "Describe a place Daybook reads numbers from by itself.",
			Discussion: sourceHelp + "\n\nAdded by you in a terminal it starts at once. Added by an assistant, or from a collector, it waits until you enable it: " +
				"on the page under Boards → Sources, or with `daybook metric source enable`. Try a recipe first with --try.",
			Args: []Arg{{Name: "json", Summary: "The source, as JSON; - reads it from standard input."}},
			Opts: []Opt{{Name: "try", Summary: "Read it once and print what would be kept, without saving anything."}},
			Run: func(c *Ctx) (any, string, error) {
				return cmdSourceSave(c, "", c.Arg(0))
			},
		},
		{
			Path:       []string{"metric", "source", "set"},
			Summary:    "Change a metric source. Only the fields named in the JSON change.",
			Discussion: sourceHelp + "\n\nA change to what is read, made by an assistant, switches the source off until you enable it again.",
			Args:       []Arg{{Name: "source", Summary: "The source's id or name."}, {Name: "json", Summary: "The fields to change, as JSON; - reads standard input."}},
			Opts:       []Opt{{Name: "try", Summary: "Read it once with the change and print the result, without saving anything."}},
			Run: func(c *Ctx) (any, string, error) {
				return cmdSourceSave(c, c.Arg(0), c.Arg(1))
			},
		},
		{
			Path:    []string{"metric", "source", "enable"},
			Summary: "On the hub: switch a metric source on, after reading what it does.",
			Discussion: "This is the confirmation a proposed source waits for; it is yours to give, not an assistant's. " +
				"`daybook metric source show <source>` prints exactly what will be read and which secrets are sent along.",
			Args: []Arg{{Name: "source", Summary: "The source's id or name."}},
			Opts: []Opt{{Name: "private", Summary: "Also let the hub read it from an address inside its own network."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := hubOnly("a metric source is enabled"); err != nil {
					return nil, "", err
				}
				src, err := enableMetricSource(c.Arg(0), true, c.Has("private"))
				if err != nil {
					return nil, "", err
				}
				text := "Enabled " + src.Name + ". "
				if src.Kind == "push" {
					return map[string]any{"ok": true, "source": src}, text, nil
				}
				snap, asked, err := runMetricSource(loadConfig(), src, cliAuthor())
				switch {
				case err != nil:
					text += "The first reading failed: " + err.Error()
				case asked:
					text += src.Runner + " is asked to read it; the person there allows it once."
				case snap.Status != "ok":
					text += "The first reading failed: " + snap.Error
				default:
					text += "First reading: " + sourceLine(sourceCard(src, time.Now()))
				}
				return map[string]any{"ok": true, "source": src, "snapshot": snap}, text, nil
			},
		},
		{
			Path:    []string{"metric", "source", "disable"},
			Summary: "On the hub: switch a metric source off. What it read is kept.",
			Args:    []Arg{{Name: "source", Summary: "The source's id or name."}},
			Run: func(c *Ctx) (any, string, error) {
				if loadConfig().joined() {
					return nil, "", fail("run it on the hub, or use its page", "this is done on the hub.")
				}
				src, err := enableMetricSource(c.Arg(0), false, false)
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "source": src}, "Disabled " + src.Name + ".", nil
			},
		},
		{
			Path:    []string{"metric", "source", "run"},
			Summary: "On the hub: read a metric source now.",
			Args:    []Arg{{Name: "source", Summary: "The source's id or name."}},
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				if cfg.joined() {
					return nil, "", fail("run it on the hub, or use its page", "this is done on the hub.")
				}
				src, err := findMetricSource(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				snap, asked, err := runMetricSource(cfg, src, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				if asked {
					return map[string]any{"ok": true, "asked": true}, src.Runner + " is asked to read it.", nil
				}
				if snap.Status != "ok" {
					return nil, "", fail("", "%s could not be read: %s", src.Name, snap.Error)
				}
				src, _ = findMetricSource(src.ID)
				return map[string]any{"ok": true, "snapshot": snap}, sourceLine(sourceCard(src, time.Now())), nil
			},
		},
		{
			Path:    []string{"metric", "source", "rm"},
			Summary: "On the hub: remove a metric source. Its snapshots and numbers are kept.",
			Args:    []Arg{{Name: "source", Summary: "The source's id or name."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := hubOnly("a metric source is removed"); err != nil {
					return nil, "", err
				}
				if err := removeMetricSource(c.Arg(0)); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Removed. What it read is kept.", nil
			},
		},
		{
			Path:    []string{"secret", "set"},
			Summary: "Keep a credential on this machine for a metric source's recipe to name.",
			Discussion: "A recipe says {env:NAME}; the value is kept here, in secrets.env in the Daybook folder, readable by you alone. " +
				"It is sent only to the address of a source you enabled, and never to the hub when this machine is a collector. The value is read from standard input, so it does not end up in the shell's history.",
			Args:     []Arg{{Name: "name", Summary: "Capitals, digits and underscores, e.g. DAYBOOK_STATS_TOKEN."}},
			Examples: []string{"pbpaste | daybook secret set DAYBOOK_STATS_TOKEN"},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a secret is set"); err != nil {
					return nil, "", err
				}
				name := c.Arg(0)
				if !envNameRe.MatchString(name) {
					return nil, "", usageErr("e.g. DAYBOOK_STATS_TOKEN", "a secret's name is capitals, digits and underscores.")
				}
				raw, err := io.ReadAll(io.LimitReader(os.Stdin, 16<<10))
				value := strings.TrimSpace(string(raw))
				if err != nil || value == "" || strings.ContainsAny(value, "\r\n") {
					return nil, "", usageErr("echo the value into it: pbpaste | daybook secret set "+name, "the value is read from standard input, one line.")
				}
				m := loadSecrets()
				m[name] = value
				if err := saveSecrets(m); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "name": name}, "Kept " + name + " on this machine.", nil
			},
		},
		{
			Path:    []string{"secret", "list"},
			Summary: "List the names of the credentials kept on this machine. Never their values.",
			Run: func(c *Ctx) (any, string, error) {
				names := []string{}
				for k := range loadSecrets() {
					names = append(names, k)
				}
				sort.Strings(names)
				text := strings.Join(names, "\n")
				if len(names) == 0 {
					text = "None."
				}
				return map[string]any{"names": names}, text, nil
			},
		},
		{
			Path:    []string{"secret", "rm"},
			Summary: "Forget a credential kept on this machine.",
			Args:    []Arg{{Name: "name", Summary: "The secret's name."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a secret is removed"); err != nil {
					return nil, "", err
				}
				m := loadSecrets()
				if _, ok := m[c.Arg(0)]; !ok {
					return nil, "", fail("daybook secret list", "there is no secret %q here.", c.Arg(0))
				}
				delete(m, c.Arg(0))
				return map[string]any{"ok": true}, "Forgotten.", saveSecrets(m)
			},
		},
	}
}

func cmdSourceSave(c *Ctx, ref, text string) (any, string, error) {
	if text == "-" {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
		if err != nil {
			return nil, "", err
		}
		text = string(raw)
	}
	var in SourceInput
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, "", usageErr("daybook metric source add --help shows one", "the source is not usable JSON: %v", err)
	}
	cfg := loadConfig()
	if cfg.joined() {
		if c.Has("try") {
			return nil, "", fail("", "--try reads from the hub; run it there.")
		}
		method, path := "POST", "/api/sources"
		if ref != "" {
			method, path = "PUT", "/api/sources/"+url.PathEscape(ref)
		}
		var res struct {
			Source SourceCard `json:"source"`
		}
		if err := hubCall(cfg, method, path, in, &res, 30*time.Second); err != nil {
			return nil, "", err
		}
		return map[string]any{"ok": true, "source": res.Source}, "Proposed to the hub as " + res.Source.ID + ". It starts once it is enabled there.", nil
	}
	id := ""
	if ref != "" {
		old, err := findMetricSource(ref)
		if err != nil {
			return nil, "", err
		}
		id = old.ID
	}
	by := cliAuthor()
	if c.Has("try") {
		// Tried on a copy: nothing is saved. An assistant's trial is held to
		// what is harmless before the user said yes.
		trial, err := trialSource(id, in)
		if err != nil {
			return nil, "", err
		}
		if !trusted(by) {
			res := previewSource(cfg, trial)
			raw, _ := json.MarshalIndent(res, "", "  ")
			return res, string(raw), nil
		}
		if trial.Runner != "hub" {
			return nil, "", fail("", "--try reads from this machine; %s is read by %s.", trial.Name, trial.Runner)
		}
		snap := runRecipe(cfg, trial, true)
		raw, _ := json.MarshalIndent(snap, "", "  ")
		return snap, string(raw), nil
	}
	src, err := saveMetricSource(id, in, by)
	if err != nil {
		return nil, "", err
	}
	text = "Saved " + src.ID + " (" + src.Name + ")."
	if !src.Enabled {
		text += " It waits for the user to enable it: on the page under Boards → Sources, or `daybook metric source enable " + src.ID + "`."
	}
	return map[string]any{"ok": true, "source": src}, text, nil
}

// trialSource is what a source would be with a change, saved nowhere.
func trialSource(id string, in SourceInput) (MetricSource, error) {
	s := MetricSource{ID: "src_trial", Kind: "url_json", Runner: "hub", Privacy: SourcePrivacy{Upload: "stats_only"}, Name: "trial"}
	if id != "" {
		old, err := findMetricSource(id)
		if err != nil {
			return s, err
		}
		s = old
	}
	if in.Name != nil {
		s.Name = *in.Name
	}
	if in.Kind != nil {
		s.Kind = *in.Kind
	}
	if in.Runner != nil && *in.Runner != "" {
		s.Runner = *in.Runner
	}
	if in.Recipe != nil {
		s.Recipe = *in.Recipe
	}
	if in.Privacy != nil {
		s.Privacy = *in.Privacy
	}
	if !contains(sourceKinds, s.Kind) {
		return s, usageErr("url_json, url_text, command or push", "%q is not a kind of source.", s.Kind)
	}
	rc, err := cleanRecipe(s.Kind, s.Recipe)
	s.Recipe = rc
	return s, err
}

// tidy takes the binary dust off a difference: 4.8 - 5.1 is -0.3, not
// -0.2999999999999998, to whoever reads it.
func tidy(v float64) float64 {
	if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) || v == math.Trunc(v) {
		return v
	}
	scale := math.Pow(10, 14-math.Ceil(math.Log10(math.Abs(v))))
	if math.IsInf(scale, 0) || scale == 0 {
		return v
	}
	return math.Round(v*scale) / scale
}
