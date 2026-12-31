package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

// A hub does not have to reach its collectors. A collector that was joined
// to a hub sends what it gathered (`daybook push`), and keeps a line open on
// which the hub can ask it for one of a short list of things (a job). The
// line is opened by the collector, so nothing has to be reachable on it.
//
// On the hub a collector is a device: a name, the token it holds, when it
// was last heard from. The older way, the hub pulling over ssh, still works
// beside this.

// Device is a collector as its hub knows it.
type Device struct {
	Name     string                  `json:"name"`
	TokenID  string                  `json:"token_id"`
	Platform string                  `json:"platform,omitempty"`
	Version  string                  `json:"version,omitempty"`
	Zone     string                  `json:"timezone,omitempty"`
	Can      []string                `json:"capabilities,omitempty"`
	Created  time.Time               `json:"created_at"`
	LastSeen time.Time               `json:"last_seen_at,omitzero"`
	LastPush time.Time               `json:"last_push_at,omitzero"`
	Sources  map[string]SourceStatus `json:"sources,omitempty"`
	Collect  *collecting             `json:"collect,omitempty"`
}

// deviceTokens maps the tokens devices hold to the devices' names.
func deviceTokens() map[string]string {
	out := map[string]string{}
	for _, d := range loadDevices() {
		out[d.TokenID] = d.Name
	}
	return out
}

func devicesPath() string { return filepath.Join(homeDir(), "devices.json") }

func loadDevices() []Device {
	var d []Device
	readJSONFile(devicesPath(), &d)
	return d
}

// deviceScopes is what a collector's token may do unless the user says
// otherwise. It sends what the machine gathered and takes the jobs meant for
// it; and the command line of that machine reaches the hub with it, for the
// person or the agent working there, as far as an agent's token for
// everything and for the journal would. A machine that is not the user's
// alone is given less with `daybook device scope`.
var deviceScopes = []string{"device:write", "all", "journal:write"}

// deviceAccess checks what a device is to be allowed. Whatever is asked, it
// sends and takes its jobs; "none" is that and nothing more.
func deviceAccess(scopes []string) ([]string, error) {
	var asked []string
	for _, s := range scopes {
		for _, p := range splitList(s) {
			// For a device an area by its bare name is the whole of it.
			if p != "all" && p != "none" && !strings.Contains(p, ":") {
				p += ":write"
			}
			if p != "none" {
				asked = append(asked, p)
			}
		}
	}
	if len(scopes) == 0 {
		asked = deviceScopes
	}
	for _, s := range asked {
		if strings.HasPrefix(s, "admin") {
			return nil, usageErr("an agent that is to manage the hub gets a token of its own: daybook token add <name> --scope admin:write", "a device is not given the hub's own settings.")
		}
	}
	return cleanScopes(append([]string{"device:write"}, asked...))
}

// setDeviceScopes changes what a collector's command line may do on the hub.
func setDeviceScopes(name string, scopes []string, by string) ([]string, error) {
	scopes, err := deviceAccess(scopes)
	if err != nil {
		return nil, err
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return nil, err
	}
	defer release()
	d, ok := deviceNamed(name)
	if !ok {
		return nil, fail("daybook device list", "there is no device %q.", name)
	}
	all := loadTokens()
	for i := range all {
		if all[i].ID == d.TokenID {
			all[i].Scopes = scopes
			if err := writeJSON(tokensPath(), all); err != nil {
				return nil, err
			}
			audit(by, "device.scope", name, strings.Join(scopes, " "))
			return scopes, nil
		}
	}
	return nil, fail("remove the device and add it again", "the token of %q is gone.", name)
}

func deviceNamed(name string) (Device, bool) {
	for _, d := range loadDevices() {
		if d.Name == name {
			return d, true
		}
	}
	return Device{}, false
}

// accessWords says in a few words what a device's command line may do.
func accessWords(scopes []string) string {
	t := Token{Scopes: scopes}
	var has, lacks []string
	for _, a := range scopeAreas {
		switch {
		case t.can(a[0] + ":write"):
			has = append(has, a[0])
		case t.can(a[0] + ":read"):
			has = append(has, a[0]+" (read)")
		default:
			lacks = append(lacks, a[0])
		}
	}
	journal := "no journal"
	switch {
	case t.can("journal:write"):
		journal = "the journal"
	case t.can("journal:read"):
		journal = "the journal (read)"
	}
	switch {
	case len(has) == 0 && journal == "no journal":
		return "sends only"
	case len(lacks) == 0:
		return "everything, " + journal
	}
	return strings.Join(has, ", ") + ", " + journal
}

// addDevice registers a collector and returns the token it joins with.
func addDevice(name, by string) (Device, string, error) { return addDeviceWith(name, nil, by) }

// addDeviceWith is addDevice with what its command line may do; nil is the
// usual: everything, the journal included.
func addDeviceWith(name string, scopes []string, by string) (Device, string, error) {
	scopes, err := deviceAccess(scopes)
	if err != nil {
		return Device{}, "", err
	}
	name = strings.TrimSpace(name)
	if name == "" || safeName(name) != name || len(name) > 40 {
		return Device{}, "", usageErr("letters, digits, dots and dashes, e.g. devbox", "a device needs a short plain name.")
	}
	if name == loadConfig().Host {
		return Device{}, "", usageErr("", "%q is this hub's own name.", name)
	}
	for _, d := range loadDevices() {
		if d.Name == name {
			return Device{}, "", fail("remove it first with `daybook device rm "+name+"`", "there is already a device called %q.", name)
		}
	}
	tok, secret, err := addToken(name, scopes, 0, by)
	if err != nil {
		return Device{}, "", err
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return Device{}, "", err
	}
	defer release()
	d := Device{Name: name, TokenID: tok.ID, Created: time.Now()}
	if err := writeJSON(devicesPath(), append(loadDevices(), d)); err != nil {
		return d, "", err
	}
	audit(by, "device.add", name, "")
	return d, secret, nil
}

// removeDevice forgets a collector and takes its token back. Its records stay.
func removeDevice(name, by string) error {
	var kept []Device
	var gone *Device
	for _, d := range loadDevices() {
		if d.Name == name && gone == nil {
			gone = &d
			continue
		}
		kept = append(kept, d)
	}
	if gone == nil {
		return fail("daybook device list", "there is no device %q.", name)
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	if kept == nil {
		kept = []Device{}
	}
	err = writeJSON(devicesPath(), kept)
	release()
	if err != nil {
		return err
	}
	audit(by, "device.rm", name, "")
	// Its token goes with it; until the device is off the list, the token
	// is not one that can be taken back by itself.
	_, _ = removeToken(gone.TokenID, by)
	return nil
}

// touchDevice records what a collector said about itself.
func touchDevice(name string, change func(*Device)) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return
	}
	defer release()
	all := loadDevices()
	for i := range all {
		if all[i].Name == name {
			all[i].LastSeen = time.Now()
			change(&all[i])
			_ = writeJSON(devicesPath(), all)
			return
		}
	}
}

// deviceOf is the collector a request's token belongs to.
func deviceOf(r *http.Request) (Device, bool) {
	t, ok := tokenOf(r)
	if !ok {
		return Device{}, false
	}
	for _, d := range loadDevices() {
		if d.TokenID == t.ID {
			return d, true
		}
	}
	return Device{}, false
}

// deviceWith names a device heard from in the last week that can do a thing.
func deviceWith(capability string) string {
	for _, d := range loadDevices() {
		if contains(d.Can, capability) && time.Since(d.LastSeen) < 7*24*time.Hour {
			return d.Name
		}
	}
	return ""
}

// hello is what a collector says about itself each time it calls.
type hello struct {
	Version  string      `json:"version"`
	Platform string      `json:"platform"`
	Zone     string      `json:"timezone,omitempty"`
	Can      []string    `json:"capabilities"`
	Collect  *collecting `json:"collect,omitempty"`
}

// collecting is what a collector says about its own collection settings, so
// that its hub can show them next to what arrives and ask for a change. The
// lists that hold paths and addresses are counted, not sent: an excluded
// path names the very thing that was to stay on the machine.
type collecting struct {
	Disabled   []string `json:"disabled_sources"`
	PushDetail string   `json:"push_detail"`
	ScanRoots  int      `json:"scan_roots"`
	Repos      int      `json:"repos"`
	Exclude    int      `json:"exclude"`
	Authors    int      `json:"authors"`
}

func myCollecting(cfg Config) *collecting {
	c := &collecting{Disabled: append([]string{}, cfg.Disabled...), PushDetail: cfg.PushDetail,
		ScanRoots: len(cfg.ScanRoots), Repos: len(cfg.Repos), Exclude: len(cfg.Exclude), Authors: len(cfg.Authors)}
	sort.Strings(c.Disabled)
	return c
}

func myHello(cfg Config) hello {
	h := hello{Version: Version, Platform: runtime.GOOS + "/" + runtime.GOARCH, Zone: zoneName(), Can: []string{}, Collect: myCollecting(cfg)}
	if cfg.LendModel == "on" && strings.TrimSpace(cfg.SummarizerCmd) != "none" {
		h.Can = append(h.Can, "model")
	}
	return h
}

// zoneName is this machine's time zone as a name another machine can load
// (Europe/Berlin), or empty when the system does not say.
func zoneName() string {
	if tz := os.Getenv("TZ"); tz != "" && !strings.HasPrefix(tz, ":") {
		if _, err := time.LoadLocation(tz); err == nil {
			return tz
		}
	}
	if target, err := os.Readlink("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(target, "zoneinfo/"); ok {
			if _, err := time.LoadLocation(name); err == nil {
				return name
			}
		}
	}
	if raw, err := os.ReadFile("/etc/timezone"); err == nil {
		if name := strings.TrimSpace(string(raw)); name != "" {
			if _, err := time.LoadLocation(name); err == nil {
				return name
			}
		}
	}
	return ""
}

// useZone makes the configured time zone the one days are cut in. A hub on a
// server is usually set to UTC, and the day is the user's, not the server's.
func useZone(cfg Config) {
	if cfg.Timezone == "" {
		return
	}
	if loc, err := time.LoadLocation(cfg.Timezone); err == nil {
		time.Local = loc
	}
}

func heard(d Device, h hello) {
	touchDevice(d.Name, func(d *Device) {
		d.Version, d.Platform, d.Zone, d.Can = h.Version, h.Platform, h.Zone, h.Can
		// A collector from before it said so keeps what the hub knew: nothing.
		if h.Collect != nil {
			d.Collect = h.Collect
		}
	})
	// The first collector to say where it is decides where the hub's days
	// are, unless the user already did.
	if h.Zone == "" {
		return
	}
	if cfg := loadConfig(); cfg.Timezone == "" && h.Zone != zoneName() {
		if _, err := time.LoadLocation(h.Zone); err == nil {
			cfg.Timezone = h.Zone
			if saveConfig(cfg) == nil {
				useZone(cfg)
				audit("device:"+d.Name, "config.set", "timezone", h.Zone+" (the first device's; change with `daybook config set timezone`)")
			}
		}
	}
}

// ---- ingest ----

type ingestBody struct {
	Device  hello    `json:"device"`
	Bundles []Bundle `json:"bundles"`
	Todos   []Todo   `json:"todos"`
}

// ingest stores what a collector sent: one record per day, under the
// device's name. Sending the same day again replaces its record, so a
// repeated or late push does no harm.
func ingest(cfg Config, d Device, body ingestBody) (map[string]any, error) {
	stored := 0
	for _, b := range body.Bundles {
		if _, err := time.Parse(dateFmt, b.Date); err != nil {
			return nil, usageErr("", "a bundle needs the date it is for, not %q.", b.Date)
		}
		b.Host = d.Name
		day := keepRecorded(cfg, b)
		if !day.empty() || fileExists(recordPath(b.Date, b.Host)) {
			if err := writeRecord(day); err != nil {
				return nil, err
			}
			stored++
		}
	}
	// To-dos come only from a collector older than 0.1.26. Each is kept as a
	// note; addNote takes the hub's lock itself and files a key only once.
	imported := 0
	if len(body.Todos) > 0 {
		state := loadState()
		var kept []string
		for _, t := range body.Todos {
			key := d.Name + ":" + t.ID
			if _, done := state.ImportedTodos[key]; done || strings.TrimSpace(t.Text) == "" {
				continue
			}
			if err := keepOldTodo(d.Name, t); err == nil {
				kept = append(kept, key)
			}
		}
		if len(kept) > 0 {
			release, err := lockFile("hub.lock")
			if err != nil {
				return nil, err
			}
			state = loadState()
			for _, key := range kept {
				state.ImportedTodos[key] = time.Now()
			}
			_ = writeJSON(statePath(), state)
			release()
			imported = len(kept)
		}
	}
	var sources map[string]SourceStatus
	if n := len(body.Bundles); n > 0 {
		sources = body.Bundles[n-1].Sources
	}
	heard(d, body.Device)
	touchDevice(d.Name, func(d *Device) {
		d.LastPush = time.Now()
		if sources != nil {
			d.Sources = sources
		}
	})
	return map[string]any{"ok": true, "stored": stored, "todos_imported": imported}, nil
}

// ---- jobs ----

// Job is one thing the hub asks a collector to do. What can be asked is the
// fixed list in jobKinds; there is no job that runs a command the hub names.
type Job struct {
	ID         string          `json:"id"`
	Device     string          `json:"device_id"`
	Capability string          `json:"capability"`
	Params     json.RawMessage `json:"params,omitempty"`
	Approval   bool            `json:"requires_local_approval"`
	Status     string          `json:"status"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	By         string          `json:"created_by"`
	Created    time.Time       `json:"created_at"`
	Updated    time.Time       `json:"updated_at"`
	Expires    time.Time       `json:"expires_at"`
	Sig        string          `json:"sig,omitempty"`
}

// Job states. A job waits as pending until its collector is heard from.
const (
	jobPending   = "pending"
	jobAwaiting  = "awaiting_approval"
	jobRunning   = "running"
	jobDone      = "done"
	jobFailed    = "failed"
	jobRefused   = "refused"
	jobExpired   = "expired"
	jobCancelled = "cancelled"
)

type jobKind struct {
	Summary  string
	Approval bool // the person at that machine has to allow it
	Asked    bool // an agent or the page may ask for it; the rest are the hub's own
	Limit    int  // most bytes of params
}

var jobKinds = map[string]jobKind{
	"collect.now":      {Summary: "gather and send now, instead of at the next quarter hour", Asked: true},
	"source.discover":  {Summary: "list the git repositories under a folder in the home directory (their paths, nothing in them); params: {\"path\": \"~/projects\"}", Approval: true, Asked: true},
	"source.enable":    {Summary: "start reading commits from repositories or folders, or switch a built-in source back on; params: {\"repos\": [...], \"scan_roots\": [...], \"source\": \"git\"}", Approval: true, Asked: true},
	"collector.config": {Summary: "change one of that machine's own collection settings (exclude, authors, disabled_sources, push_detail); params: {\"key\": …, \"value\": …, \"op\": \"set|add|rm\"}", Approval: true, Asked: true},
	"collector.update": {Summary: "install the newest Daybook release on that machine. It asks its own release feed and installs only what the release key signed, never an older version; the hub says when, and has no say in what", Asked: true},
	"model.run":        {Summary: "write a text with one of that machine's own AI command lines; params: {\"prompt\": …, \"use\": \"review|letter\"}, where use only picks among the commands set there", Limit: 2 << 20},
	"metric.fetch":     {Summary: "read a metric source's numbers from inside that machine's network", Approval: true},
}

func jobsPath() string { return filepath.Join(homeDir(), "jobs.json") }

func loadJobs() []Job {
	var j []Job
	readJSONFile(jobsPath(), &j)
	return j
}

// changeJobs reads, changes and writes the jobs under the hub lock, expiring
// what ran out and dropping what ended long ago.
func changeJobs(change func(*[]Job) error) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	now := time.Now()
	var jobs []Job
	for _, j := range loadJobs() {
		open := j.Status == jobPending || j.Status == jobAwaiting || j.Status == jobRunning
		if open && now.After(j.Expires) {
			j.Status, j.Updated, j.Error, j.Params = jobExpired, now, "the device did not do it in time", nil
		}
		if !open && now.Sub(j.Updated) > 30*24*time.Hour {
			continue
		}
		jobs = append(jobs, j)
	}
	if err := change(&jobs); err != nil {
		return err
	}
	if jobs == nil {
		jobs = []Job{}
	}
	return writeJSON(jobsPath(), jobs)
}

// jobKey is what a job is signed with: the hash of the device's token, which
// the hub keeps and the device can work out. It tells the device that the
// job came from its hub and was not changed on the way. It does not replace
// the approval on the device, which is what guards against the hub itself.
func jobKey(tokenHash string) []byte { return []byte("daybook-job:" + tokenHash) }

func (j Job) signed(key []byte) string {
	m := hmac.New(sha256.New, key)
	fmt.Fprintf(m, "%s\n%s\n%s\n%s\n%d", j.ID, j.Device, j.Capability, j.Params, j.Expires.Unix())
	return hex.EncodeToString(m.Sum(nil))
}

// createJob asks a device for something. It waits until the device calls.
func createJob(device, capability string, params any, by string, life time.Duration) (Job, error) {
	kind, ok := jobKinds[capability]
	if !ok {
		var names []string
		for k, v := range jobKinds {
			if v.Asked {
				names = append(names, k)
			}
		}
		sort.Strings(names)
		return Job{}, usageErr("one of: "+strings.Join(names, ", "), "a collector cannot be asked for %q.", capability)
	}
	raw, err := json.Marshal(params)
	if err != nil || (len(raw) > 0 && raw[0] != '{' && string(raw) != "null") {
		return Job{}, usageErr("", "a job's params are a JSON object.")
	}
	limit := kind.Limit
	if limit == 0 {
		limit = 64 << 10
	}
	if len(raw) > limit {
		return Job{}, usageErr("", "the job's params are too large.")
	}
	var dev *Device
	for _, d := range loadDevices() {
		if d.Name == device {
			dev = &d
		}
	}
	if dev == nil {
		return Job{}, fail("daybook device list", "there is no device %q.", device)
	}
	var hash string
	for _, t := range loadTokens() {
		if t.ID == dev.TokenID {
			hash = t.Hash
		}
	}
	if life <= 0 {
		life = 7 * 24 * time.Hour
	}
	now := time.Now()
	j := Job{ID: "job_" + newID(), Device: device, Capability: capability, Params: raw, Approval: kind.Approval,
		Status: jobPending, By: by, Created: now, Updated: now, Expires: now.Add(life)}
	j.Sig = j.signed(jobKey(hash))
	if err := changeJobs(func(all *[]Job) error { *all = append(*all, j); return nil }); err != nil {
		return j, err
	}
	if capability != "model.run" {
		audit(by, "job.add", j.ID, device+": "+capability+" "+cut(string(raw), 200))
	}
	return j, nil
}

// reportJob takes a device's word on one of its jobs.
func reportJob(device, id, status string, result json.RawMessage, problem string) (Job, error) {
	switch status {
	case jobAwaiting, jobRunning, jobDone, jobFailed, jobRefused:
	default:
		return Job{}, usageErr("", "a job is reported as awaiting_approval, running, done, failed or refused.")
	}
	var out Job
	err := changeJobs(func(all *[]Job) error {
		for i := range *all {
			j := &(*all)[i]
			if j.ID != id || j.Device != device {
				continue
			}
			if j.Status == jobDone || j.Status == jobFailed || j.Status == jobRefused || j.Status == jobExpired || j.Status == jobCancelled {
				out = *j
				return nil // over already; a late report changes nothing
			}
			j.Status, j.Updated, j.Error = status, time.Now(), cut(problem, 500)
			if len(result) > 0 {
				j.Result = result
			}
			if status == jobDone || status == jobFailed || status == jobRefused {
				// What was asked may hold a whole day's material; it is not kept.
				if len(j.Params) > 4<<10 {
					j.Params = nil
				}
			}
			out = *j
			return nil
		}
		return noJob(id)
	})
	return out, err
}

func noJob(id string) error {
	return &CLIError{Msg: fmt.Sprintf("there is no job %q.", id), Code: exitFailure, HTTP: http.StatusNotFound}
}

// waitForJob blocks until a job is over, or the time is up.
func waitForJob(id string, limit time.Duration) (Job, error) {
	for end := time.Now().Add(limit); ; time.Sleep(jobLookEvery) {
		for _, j := range loadJobs() {
			if j.ID != id {
				continue
			}
			switch j.Status {
			case jobDone:
				return j, nil
			case jobFailed, jobRefused, jobExpired, jobCancelled:
				return j, fail("", "%s on %s: %s %s", j.Capability, j.Device, j.Status, j.Error)
			}
		}
		if time.Now().After(end) {
			return Job{}, fail("it stays queued; the device does it when it is next online", "%s did not answer within %s.", id, limit.Round(time.Second))
		}
	}
}

// modelOnDevice has a device write a text with its own AI command line: for
// a hub on a server where nobody is logged in to one. use is the kind of
// writing (writeReport, writeReview, writeLetter); a device from before there
// were kinds writes everything with the command it has for reports.
func modelOnDevice(cfg Config, prompt, use string) (string, error) {
	params := map[string]string{"prompt": prompt}
	wait := deviceModelWait
	switch use {
	case writeReview:
		params["use"], wait = use, 2*deviceModelWait
	case writeLetter:
		// Up to three models are tried for a letter, each given time to think.
		params["use"], wait = use, 3*deviceModelWait
	}
	j, err := createJob(cfg.SummarizerDevice, "model.run", params, byDaybook, 6*time.Hour)
	if err != nil {
		return "", err
	}
	done, err := waitForJob(j.ID, wait)
	if err != nil {
		_ = changeJobs(func(all *[]Job) error {
			for i := range *all {
				if (*all)[i].ID == j.ID && (*all)[i].Status == jobPending {
					(*all)[i].Status, (*all)[i].Updated, (*all)[i].Params = jobCancelled, time.Now(), nil
				}
			}
			return nil
		})
		hint := "the report is written at the next run after " + cfg.SummarizerDevice + " is online"
		if use != writeReport {
			hint = "try again when " + cfg.SummarizerDevice + " is online"
		}
		return "", fail(hint+"; `daybook device list` shows when it was last heard from",
			"%s, which writes for this hub (summarizer_device), did not answer: %v", cfg.SummarizerDevice, err)
	}
	var res struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(done.Result, &res)
	if strings.TrimSpace(res.Text) == "" {
		return "", fail("", "%s answered with nothing.", cfg.SummarizerDevice)
	}
	return res.Text, nil
}

var deviceModelWait = 12 * time.Minute

// jobLookEvery is how often the hub looks whether a job it waits for is done.
var jobLookEvery = 2 * time.Second

// lentText writes for the hub with this machine's own commands. The hub says
// what kind of writing it is, and that only chooses between the commands set
// here: the one for reports, the one for reviews, and for a letter the
// strongest that answers. A kind this version does not know is written like a
// report.
func lentText(cfg Config, use, prompt string) (string, error) {
	usable := func(c string) string {
		if c = strings.TrimSpace(c); c == "none" {
			return ""
		}
		return c
	}
	daily, strong := usable(cfg.SummarizerCmd), usable(cfg.ReviewCmd)
	if daily == "" {
		daily = strong
	}
	if daily == "" {
		return "", fail("", "this machine has no AI command line set (summarizer_cmd).")
	}
	if strong != "" {
		switch use {
		case writeReview:
			return runModel(cfg, strong, prompt)
		case writeLetter:
			return letterHere(cfg, prompt)
		}
	}
	return runModel(cfg, daily, prompt)
}

// ---- the collector's side ----

// joined reports whether this machine sends to a hub.
func (c Config) joined() bool { return c.Role != "hub" && c.HubURL != "" && c.HubToken != "" }

// hubCall asks the hub this collector is joined to.
func hubCall(cfg Config, method, path string, in, out any, timeout time.Duration) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	return hubSend(cfg, method, path, "application/json", body, out, timeout)
}

// hubDo sends a request to the hub. A test puts a hub in its place.
var hubDo = func(req *http.Request, timeout time.Duration) (*http.Response, error) {
	return (&http.Client{Timeout: timeout}).Do(req)
}

// hubSend is hubCall with the body as it is: a file, for an upload.
func hubSend(cfg Config, method, path, contentType string, body io.Reader, out any, timeout time.Duration) error {
	req, err := http.NewRequest(method, strings.TrimRight(cfg.HubURL, "/")+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.HubToken)
	req.Header.Set("Content-Type", contentType)
	res, err := hubDo(req, timeout)
	if err != nil {
		return fail("check the address with `daybook config get hub_url`, and that the hub is up", "the hub cannot be reached: %v", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
			Hint  string `json:"hint"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = fmt.Sprintf("the hub answered %d.", res.StatusCode)
		}
		switch res.StatusCode {
		case http.StatusUnauthorized:
			e.Hint = "this machine's token was taken back; add the device again on the hub and run `daybook join` with the new token"
		case http.StatusForbidden:
			// The hub speaks of a token; here that token is this machine's.
			e.Error = "the hub does not let this machine do that: " + e.Error
			e.Hint = "what a machine's command line may do is set on the hub: `daybook device scope <name> all,journal`, or Settings → Devices"
		}
		code := exitFailure
		if res.StatusCode == http.StatusBadRequest {
			code = exitUsage
		}
		return &CLIError{Msg: e.Error, Hint: e.Hint, Code: code, HTTP: res.StatusCode}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// viaHub passes a command on to the hub when this machine is a collector
// joined to one: what the command changes lives there. handled is false on
// the hub itself, and the command goes on by itself.
func viaHub(method, path string, in any) (res map[string]any, handled bool, err error) {
	cfg := loadConfig()
	if !cfg.joined() {
		return nil, false, nil
	}
	err = hubCall(cfg, method, path, in, &res, 60*time.Second)
	return res, true, err
}

// thin makes a bundle say less before it leaves the machine, for a source
// whose detail should stay on it.
func thin(b Bundle, detail string) Bundle {
	if detail == "" || detail == "full" {
		return b
	}
	limit := 80
	if detail == "counts" {
		limit = 0
	}
	sessions := make([]Session, len(b.Sessions))
	for i, s := range b.Sessions {
		s.Files = nil
		s.Prompts = append([]Prompt{}, s.Prompts...)
		for k := range s.Prompts {
			if limit == 0 {
				s.Prompts[k].Text = ""
			} else {
				s.Prompts[k].Text = cut(s.Prompts[k].Text, limit)
			}
		}
		sessions[i] = s
	}
	b.Sessions = sessions
	if detail == "counts" {
		b.Commits = append([]Commit{}, b.Commits...)
		for i := range b.Commits {
			b.Commits[i].Subject = ""
		}
		b.Runs = append([]Run{}, b.Runs...)
		for i := range b.Runs {
			b.Runs[i].Title = ""
		}
		b.Extras = append([]Extra{}, b.Extras...)
		for i := range b.Extras {
			b.Extras[i].Text = ""
		}
	}
	return b
}

func pushedPath() string { return filepath.Join(homeDir(), "pushed.json") }

// pushOnce gathers the last days and sends the hub every day whose record
// changed since it was last sent. What cannot be sent stays on disk as the
// machine's own record and goes with the next push.
func pushOnce(cfg Config, days int) (out map[string]any, err error) {
	if !cfg.joined() {
		return nil, fail("daybook join <hub address> --token <token>", "this machine is not joined to a hub.")
	}
	release, err := lockFile("push.lock")
	if err != nil {
		return nil, err
	}
	// How it went is kept for whoever looks at this machine: the menu bar.
	defer func() {
		st := loadPushStatus()
		st.Tried, st.Error = time.Now(), ""
		if err != nil {
			st.Error = cut(err.Error(), 240)
		} else {
			st.OK = st.Tried
		}
		_ = writeJSON(pushStatusPath(), st)
	}()
	defer release()
	if days < 1 {
		days = max(cfg.CatchupDays, 1)
	}
	now := time.Now()
	dates := datesBetween(now.AddDate(0, 0, -days).Format(dateFmt), now.Format(dateFmt))
	res := syncDates(cfg, dates)
	pushed := map[string]string{}
	readJSONFile(pushedPath(), &pushed)
	me := myHello(cfg)
	sent := []string{}
	var firstErr error
	// To-dos queued by a version that still had `daybook todo`: the hub keeps
	// them as notes. Older than two months, they went long ago.
	var todos []Todo
	for _, t := range readJSONL[Todo](todosPath()) {
		if t.Time.After(now.AddDate(0, -2, 0)) && pushed["todo:"+t.ID] == "" {
			todos = append(todos, t)
		}
	}
	for i, d := range dates {
		raw, err := os.ReadFile(recordPath(d, cfg.Host))
		last := i == len(dates)-1
		if err != nil && !(last && len(todos) > 0) {
			continue
		}
		mark := hashOf(raw) + ":" + cfg.PushDetail
		if err == nil && pushed[d] == mark && !(last && len(todos) > 0) {
			continue
		}
		body := ingestBody{Device: me}
		if err == nil {
			var b Bundle
			if json.Unmarshal(raw, &b) != nil {
				continue
			}
			b.Todos = nil
			body.Bundles = []Bundle{thin(b, cfg.PushDetail)}
		}
		if last {
			body.Todos = todos
		}
		if err := hubCall(cfg, "POST", "/api/ingest", body, nil, 2*time.Minute); err != nil {
			firstErr = err
			break
		}
		if len(body.Bundles) > 0 {
			pushed[d] = mark
			sent = append(sent, d)
		}
		for _, t := range body.Todos {
			pushed["todo:"+t.ID] = now.Format(dateFmt)
		}
	}
	// Days that scrolled out of the window are not looked at again.
	cutoff := now.AddDate(0, -3, 0).Format(dateFmt)
	for k, v := range pushed {
		if (!strings.HasPrefix(k, "todo:") && k < cutoff) || (strings.HasPrefix(k, "todo:") && v < cutoff) {
			delete(pushed, k)
		}
	}
	_ = writeJSON(pushedPath(), pushed)
	if firstErr != nil {
		return nil, firstErr
	}
	return map[string]any{"ok": true, "sent": sent, "hub": cfg.HubURL, "sources": res.Sources}, nil
}

// pushStatus is what a collector remembers of reaching its hub: when it last
// tried, when that last worked, and what went wrong if it did not.
type pushStatus struct {
	Tried time.Time `json:"tried_at,omitzero"`
	OK    time.Time `json:"ok_at,omitzero"`
	Error string    `json:"error,omitempty"`
}

func pushStatusPath() string { return filepath.Join(homeDir(), "push-status.json") }

func loadPushStatus() pushStatus {
	var st pushStatus
	readJSONFile(pushStatusPath(), &st)
	return st
}

// collectorGlance is a collector at a glance, for the menu bar: where it
// sends, how the last try went, whether anything keeps it sending, and what
// the hub asked for that waits for a yes or no here. The reports themselves
// are on the hub and are read there.
func collectorGlance(cfg Config) map[string]any {
	st := loadPushStatus()
	waiting := []map[string]any{}
	for _, j := range loadLocalJobs() {
		if j.Status == jobAwaiting && j.Decision == "" && time.Now().Before(j.Expires) {
			waiting = append(waiting, map[string]any{"id": j.ID, "what": describeJob(j.Job), "expires_at": j.Expires})
		}
	}
	host := cfg.HubURL
	if u, err := url.Parse(cfg.HubURL); err == nil && u.Host != "" {
		host = u.Host
	}
	g := map[string]any{"hub": cfg.HubURL, "hub_host": host, "sending": pusherInstalled() && pusherLoaded(), "error": st.Error, "waiting": waiting}
	if !st.OK.IsZero() {
		g["ok_at"] = st.OK
	}
	if !st.Tried.IsZero() {
		g["tried_at"] = st.Tried
	}
	return g
}

// hubToday is what a machine that joined a hub was last told by it: the
// other machines' activity today and what the last report left open. The
// menu bar asks every time it is opened and once a minute besides; the hub
// is asked at most that often.
var hubToday struct {
	sync.Mutex
	asked, got time.Time
	hub, day   string
	activity   []ProjectActivity
	carryover  map[string]any
}

func forgetHubGlance() {
	hubToday.Lock()
	hubToday.asked, hubToday.got, hubToday.activity, hubToday.carryover = time.Time{}, time.Time{}, nil, nil
	hubToday.Unlock()
}

// joinedGlance is today on a machine that joined a hub: what this machine
// did, gathered now, then what the hub has from the other machines, and
// what the last report left open. With the hub out of reach for more than a
// quarter of an hour it is this machine alone.
func joinedGlance(cfg Config, today string) ([]ProjectActivity, map[string]any) {
	hubToday.Lock()
	if hubToday.hub != cfg.HubURL || hubToday.day != today {
		hubToday.hub, hubToday.day, hubToday.asked, hubToday.got = cfg.HubURL, today, time.Time{}, time.Time{}
		hubToday.activity, hubToday.carryover = nil, nil
	}
	ask := time.Since(hubToday.asked) > time.Minute
	if ask {
		hubToday.asked = time.Now()
	}
	hubToday.Unlock()
	if ask {
		var g struct {
			Activity  []ProjectActivity `json:"activity"`
			Carryover map[string]any    `json:"carryover"`
			Host      string            `json:"host"`
			You       string            `json:"you"`
		}
		if err := hubCall(cfg, "GET", "/api/glance", nil, &g, 6*time.Second); err == nil {
			others := []ProjectActivity{}
			for _, a := range g.Activity {
				if a.Host == "" {
					a.Host = g.Host // the hub's own work, on a hub that is somebody's computer
				}
				if a.Host != g.You && a.Host != cfg.Host {
					others = append(others, a)
				}
			}
			hubToday.Lock()
			hubToday.got, hubToday.activity, hubToday.carryover = time.Now(), others, g.Carryover
			hubToday.Unlock()
		}
	}
	activity := todayActivity(cfg)
	carry := map[string]any{"date": "", "items": []CarryItem{}, "summary": ""}
	hubToday.Lock()
	if time.Since(hubToday.got) < 15*time.Minute {
		activity = append(activity, hubToday.activity...)
		if hubToday.carryover != nil {
			carry = hubToday.carryover
		}
	}
	hubToday.Unlock()
	sort.SliceStable(activity, func(i, j int) bool {
		return activity[i].Prompts+activity[i].Commits > activity[j].Prompts+activity[j].Commits
	})
	return activity, carry
}

// localJob is a job as the collector keeps it while it waits for the person
// at the machine.
type localJob struct {
	Job
	Decision string `json:"decision,omitempty"` // "", allow, deny
	Asked    bool   `json:"asked,omitempty"`    // a dialog was shown
}

func localJobsPath() string { return filepath.Join(homeDir(), "device-jobs.json") }

func loadLocalJobs() []localJob {
	var j []localJob
	readJSONFile(localJobsPath(), &j)
	return j
}

func changeLocalJobs(change func(*[]localJob)) {
	release, err := lockFile("device-jobs.lock")
	if err != nil {
		return
	}
	defer release()
	var jobs []localJob
	for _, j := range loadLocalJobs() {
		if time.Now().Before(j.Expires) {
			jobs = append(jobs, j)
		}
	}
	change(&jobs)
	if jobs == nil {
		jobs = []localJob{}
	}
	_ = writeJSON(localJobsPath(), jobs)
}

// describeJob says in a sentence what a job would do, for the person asked
// to allow it. It is made here from the job's parts, never taken from the hub.
func describeJob(j Job) string {
	var p map[string]any
	_ = json.Unmarshal(j.Params, &p)
	show := func(k string) string {
		raw, _ := json.Marshal(p[k])
		return cut(strings.Trim(string(raw), `"`), 300)
	}
	switch j.Capability {
	case "collector.update":
		return "install the newest Daybook release, from this machine's own release feed"
	case "source.discover":
		return "list the git repositories under " + show("path") + " (their paths only)"
	case "source.enable":
		var parts []string
		if p["repos"] != nil {
			parts = append(parts, "read commits from "+show("repos"))
		}
		if p["scan_roots"] != nil {
			parts = append(parts, "look for repositories under "+show("scan_roots"))
		}
		if p["source"] != nil {
			parts = append(parts, "switch the "+show("source")+" source on")
		}
		return strings.Join(parts, "; ")
	case "collector.config":
		op := show("op")
		if op == "null" || op == "" {
			op = "set"
		}
		return op + " " + show("key") + " " + show("value") + " in this machine's Daybook settings"
	case "metric.fetch":
		var f struct {
			Name   string `json:"name"`
			Kind   string `json:"kind"`
			Recipe Recipe `json:"recipe"`
		}
		_ = json.Unmarshal(j.Params, &f)
		what := "fetch " + cut(f.Recipe.Endpoint, 300)
		if f.Kind == "command" {
			what = "run the approved command " + strings.TrimSpace(f.Recipe.Command+" "+strings.Join(f.Recipe.Args, " "))
		}
		if names := f.Recipe.secretNames(); len(names) > 0 {
			what += ", with this machine's secrets " + strings.Join(names, ", ")
		}
		var labels []string
		for _, e := range f.Recipe.Extract {
			labels = append(labels, e.Label)
		}
		return what + " on this machine every time the source " + cut(f.Name, 80) + " is due, and send the hub these numbers: " + cut(strings.Join(labels, ", "), 200)
	}
	return jobKinds[j.Capability].Summary
}

// approvedKey remembers a metric source that was allowed once, by what
// exactly was allowed: a changed recipe asks again.
func approvedKey(j Job) string {
	var p struct {
		ID     string          `json:"id"`
		Recipe json.RawMessage `json:"recipe"`
	}
	_ = json.Unmarshal(j.Params, &p)
	return p.ID + ":" + hashOf(p.Recipe)
}

// takeJob is what a collector does with a job it was handed: check that it
// is its hub's and still good, then run it, or keep it for the person at the
// machine to allow.
func takeJob(cfg Config, j Job) {
	report := func(status string, result any, problem string) {
		var raw json.RawMessage
		if result != nil {
			raw, _ = json.Marshal(result)
		}
		_ = hubCall(cfg, "POST", "/api/device/jobs/"+j.ID, map[string]any{"status": status, "result": raw, "error": problem}, nil, time.Minute)
	}
	kind, known := jobKinds[j.Capability]
	switch {
	case !known:
		report(jobRefused, nil, "this version of Daybook does not do "+j.Capability)
		return
	case !hmac.Equal([]byte(j.Sig), []byte(j.signed(jobKey(hashToken(cfg.HubToken))))):
		report(jobRefused, nil, "the job's signature does not match")
		return
	case time.Now().After(j.Expires):
		report(jobRefused, nil, "the job ran out before it arrived")
		return
	}
	needs := kind.Approval
	if j.Capability == "metric.fetch" && contains(cfg.ApprovedSources, approvedKey(j)) {
		needs = false
	}
	if !needs {
		runJob(cfg, j, report)
		return
	}
	known = false
	changeLocalJobs(func(all *[]localJob) {
		for _, old := range *all {
			known = known || old.ID == j.ID
		}
		if !known {
			*all = append(*all, localJob{Job: j})
		}
	})
	report(jobAwaiting, nil, "")
}

// decideJob records the answer of the person at the machine.
func decideJob(id, decision string) (localJob, error) {
	var found *localJob
	changeLocalJobs(func(all *[]localJob) {
		for i := range *all {
			if (*all)[i].ID == id && (*all)[i].Decision == "" {
				(*all)[i].Decision = decision
				found = &(*all)[i]
			}
		}
	})
	if found == nil {
		return localJob{}, fail("daybook job list", "no job %q is waiting for an answer here.", id)
	}
	return *found, nil
}

// settleJobs runs what was allowed and refuses what was denied, and on a Mac
// asks about what nobody answered yet.
func settleJobs(cfg Config) {
	for _, j := range loadLocalJobs() {
		switch j.Decision {
		case "allow", "deny":
			changeLocalJobs(func(all *[]localJob) {
				for i, x := range *all {
					if x.ID == j.ID {
						*all = append((*all)[:i], (*all)[i+1:]...)
						return
					}
				}
			})
			report := func(status string, result any, problem string) {
				var raw json.RawMessage
				if result != nil {
					raw, _ = json.Marshal(result)
				}
				_ = hubCall(cfg, "POST", "/api/device/jobs/"+j.ID, map[string]any{"status": status, "result": raw, "error": problem}, nil, time.Minute)
			}
			if j.Decision == "deny" {
				report(jobRefused, nil, "declined on the machine")
				continue
			}
			if j.Capability == "metric.fetch" {
				c := loadConfig()
				if key := approvedKey(j.Job); !contains(c.ApprovedSources, key) {
					c.ApprovedSources = append(c.ApprovedSources, key)
					_ = saveConfig(c)
					cfg = c
				}
			}
			runJob(cfg, j.Job, report)
		case "":
			if !j.Asked && askOnScreen != nil {
				changeLocalJobs(func(all *[]localJob) {
					for i := range *all {
						if (*all)[i].ID == j.ID {
							(*all)[i].Asked = true
						}
					}
				})
				go askOnScreen(j.Job)
			}
		}
	}
}

// askOnScreen shows the question where the person is. On a Mac that is a
// dialog; elsewhere there is only `daybook job list`.
var askOnScreen = func() func(Job) {
	if runtime.GOOS != "darwin" || os.Getenv("DAYBOOK_NO_DIALOG") != "" {
		return nil
	}
	return func(j Job) {
		text := "Your Daybook hub asks this Mac to:\n\n" + describeJob(j) + "\n\nAsked by " + j.By + "."
		// The text travels as an argument, so nothing in it is read as script.
		out, err := exec.Command("osascript", "-e", "on run argv", "-e",
			`display dialog (item 1 of argv) with title "Daybook" buttons {"Don't allow", "Allow"} default button "Don't allow" giving up after 600`,
			"-e", "end run", "--", text).Output()
		switch {
		case err != nil && strings.Contains(err.Error(), "exit status"):
			_, _ = decideJob(j.ID, "deny") // the dialog was closed
		case strings.Contains(string(out), "gave up:true"):
			// Nobody was there. It stays in `daybook job list`.
		case strings.Contains(string(out), "button returned:Allow"):
			_, _ = decideJob(j.ID, "allow")
		case err == nil:
			_, _ = decideJob(j.ID, "deny")
		}
	}
}()

// andThen is a job's result with something left to do once the hub has
// heard it: an update restarts the very process that reports.
type andThen struct {
	result any
	then   func()
}

// runJob does one job and reports how it went.
func runJob(cfg Config, j Job, report func(status string, result any, problem string)) {
	report(jobRunning, nil, "")
	result, err := doJob(cfg, j)
	if err != nil {
		report(jobFailed, nil, err.Error())
		return
	}
	if a, ok := result.(andThen); ok {
		report(jobDone, a.result, "")
		a.then()
		return
	}
	report(jobDone, result, "")
}

func doJob(cfg Config, j Job) (any, error) {
	home, _ := os.UserHomeDir()
	inHome := func(p string) (string, error) {
		p = filepath.Clean(expandPath(p))
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		root := home
		if real, err := filepath.EvalSymlinks(home); err == nil {
			root = real
		}
		if p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
			return "", fail("", "%s is outside the home folder.", p)
		}
		if st, err := os.Stat(p); err != nil || !st.IsDir() {
			return "", fail("", "%s is not a folder here.", p)
		}
		return p, nil
	}
	switch j.Capability {
	case "collect.now":
		// With the settings as they are now, not as they were when the job
		// was handed over.
		return pushOnce(loadConfig(), 0)
	case "collector.update":
		// This machine's own updater, with its own release feed and the key
		// that is in this copy. Nothing the hub sent decides what is installed.
		now := loadConfig()
		if now.UpdateCheck == "off" {
			// The remedy is in the message: the one who reads it is at the hub.
			return nil, fail("", "update_check is off on %s, so it does not reach out for releases. Turn it on there (daybook config set update_check on), or update that machine by hand.", now.Host)
		}
		res, restart, err := installUpdate(now)
		if err != nil {
			return nil, err
		}
		return andThen{res, restart}, nil
	case "source.discover":
		var p struct {
			Path string `json:"path"`
		}
		_ = json.Unmarshal(j.Params, &p)
		dir, err := inHome(p.Path)
		if err != nil {
			return nil, err
		}
		repos := findRepos(dir, cfg.Exclude)
		if len(repos) > 500 {
			repos = repos[:500]
		}
		return map[string]any{"path": dir, "repos": repos}, nil
	case "source.enable":
		var p struct {
			Repos  []string `json:"repos"`
			Roots  []string `json:"scan_roots"`
			Source string   `json:"source"`
		}
		_ = json.Unmarshal(j.Params, &p)
		c := loadConfig()
		added := []string{}
		for _, list := range []struct {
			in  []string
			out *[]string
		}{{p.Repos, &c.Repos}, {p.Roots, &c.ScanRoots}} {
			for _, x := range list.in {
				dir, err := inHome(x)
				if err != nil {
					return nil, err
				}
				if !contains(*list.out, dir) {
					*list.out = append(*list.out, dir)
					added = append(added, dir)
				}
			}
		}
		if p.Source != "" {
			if err := configSet(&c, "disabled_sources", p.Source, "rm"); err != nil {
				return nil, err
			}
		}
		if err := saveConfig(c); err != nil {
			return nil, err
		}
		sent, _ := pushOnce(c, 0)
		return map[string]any{"added": added, "source": p.Source, "sent": sent["sent"]}, nil
	case "collector.config":
		var p struct {
			Key, Value, Op string
		}
		_ = json.Unmarshal(j.Params, &p)
		if p.Op == "" {
			p.Op = "set"
		}
		if !contains([]string{"exclude", "authors", "disabled_sources", "push_detail"}, p.Key) || !contains([]string{"set", "add", "rm"}, p.Op) {
			return nil, fail("", "a hub may change exclude, authors, disabled_sources and push_detail on a collector, nothing else.")
		}
		c := loadConfig()
		if err := configSet(&c, p.Key, p.Value, p.Op); err != nil {
			return nil, err
		}
		return map[string]any{"key": p.Key, "op": p.Op, "value": p.Value}, saveConfig(c)
	case "model.run":
		var p struct {
			Prompt string `json:"prompt"`
			Use    string `json:"use"`
		}
		_ = json.Unmarshal(j.Params, &p)
		if cfg.LendModel != "on" {
			return nil, fail("on that machine: daybook config set lend_model on", "this machine does not write for the hub.")
		}
		text, err := lentText(cfg, p.Use, p.Prompt)
		if err != nil {
			return nil, err
		}
		return map[string]string{"text": text}, nil
	case "metric.fetch":
		var src MetricSource
		if err := json.Unmarshal(j.Params, &src); err != nil {
			return nil, err
		}
		snap := runRecipe(cfg, src, true)
		return snap, nil
	}
	return nil, fail("", "this version of Daybook does not do %s.", j.Capability)
}

// watch is the collector's standing work: send every quarter of an hour, and
// in between keep asking the hub whether it wants something.
func watch(every time.Duration) error {
	var lastPush time.Time
	wait := time.Second
	for {
		cfg := loadConfig()
		if !cfg.joined() {
			return fail("daybook join <hub address> --token <token>", "this machine is not joined to a hub.")
		}
		// By the clock on the wall, not the one that stops while the machine
		// sleeps: a laptop opened in the morning sends right away, and what
		// it did last night is on the hub before the hub closes that day.
		if since := time.Since(lastPush); since >= every || since < 0 {
			lastPush = time.Now().Round(0)
			if _, err := pushOnce(cfg, 0); err != nil {
				fmt.Fprintln(os.Stderr, time.Now().Format(time.RFC3339), "push:", err)
			}
		}
		var res struct {
			Jobs []Job `json:"jobs"`
		}
		err := hubCall(cfg, "POST", "/api/device/poll", map[string]any{"device": myHello(cfg), "wait": 25}, &res, 40*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, time.Now().Format(time.RFC3339), "poll:", err)
			time.Sleep(wait)
			wait = min(wait*2, time.Minute)
			continue
		}
		wait = time.Second
		// Waiting for the hub can last half a minute, and a setting may have
		// changed meanwhile: a job allowed from the command line, say. A
		// job run with the settings from before would gather without them,
		// and send the hub a day that lost what the newer ones had found.
		cfg = loadConfig()
		if !cfg.joined() {
			continue
		}
		for _, j := range res.Jobs {
			takeJob(cfg, j)
		}
		settleJobs(cfg)
	}
}

// ---- routes ----

func deviceRoutes(mux *hubMux) {
	mux.scoped("POST /api/device/hello", "device:write", func(w http.ResponseWriter, r *http.Request) {
		d, ok := deviceOf(r)
		if !ok {
			sendErr(w, fail("", "this token is not a device's."))
			return
		}
		var h hello
		_ = readBody(r, &h)
		heard(d, h)
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"ok": true, "name": d.Name, "hub": cfg.Host, "version": Version, "timezone": cfg.Timezone})
	})
	mux.scoped("POST /api/ingest", "device:write", func(w http.ResponseWriter, r *http.Request) {
		d, ok := deviceOf(r)
		if !ok {
			sendErr(w, fail("", "this token is not a device's."))
			return
		}
		var body ingestBody
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<20)).Decode(&body); err != nil {
			sendErr(w, usageErr("", "the request body is not valid JSON, or is larger than 64 MB."))
			return
		}
		res, err := ingest(loadConfig(), d, body)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})
	// The collector asks, and the answer waits up to half a minute for a job
	// to turn up: nothing has to be reachable on the collector.
	mux.scoped("POST /api/device/poll", "device:write", func(w http.ResponseWriter, r *http.Request) {
		d, ok := deviceOf(r)
		if !ok {
			sendErr(w, fail("", "this token is not a device's."))
			return
		}
		var body struct {
			Device hello `json:"device"`
			Wait   int   `json:"wait"`
		}
		_ = readBody(r, &body)
		heard(d, body.Device)
		end := time.Now().Add(time.Duration(min(max(body.Wait, 0), 30)) * time.Second)
		for {
			jobs := []Job{}
			for _, j := range loadJobs() {
				if j.Device == d.Name && j.Status == jobPending && time.Now().Before(j.Expires) {
					jobs = append(jobs, j)
				}
			}
			if len(jobs) > 0 || !time.Now().Before(end) {
				sendJSON(w, 200, map[string]any{"jobs": jobs})
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(time.Second):
			}
		}
	})
	mux.scoped("POST /api/device/jobs/{id}", "device:write", func(w http.ResponseWriter, r *http.Request) {
		d, ok := deviceOf(r)
		if !ok {
			sendErr(w, fail("", "this token is not a device's."))
			return
		}
		var body struct {
			Status string          `json:"status"`
			Result json.RawMessage `json:"result"`
			Error  string          `json:"error"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&body); err != nil {
			sendErr(w, usageErr("", "the request body is not valid JSON."))
			return
		}
		j, err := reportJob(d.Name, r.PathValue("id"), body.Status, body.Result, body.Error)
		if err != nil {
			sendErr(w, err)
			return
		}
		touchDevice(d.Name, func(*Device) {})
		if j.Status == jobDone {
			jobFinished(j)
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})

	// The page's.
	mux.HandleFunc("GET /api/devices", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"devices": devicesInfo(), "jobs": recentJobs(30), "hub": requestBase(r, cfg), "kinds": askedKinds(),
			"summarizer_device": cfg.SummarizerDevice, "timezone": cfg.Timezone, "role": cfg.Role, "hub_url": cfg.HubURL})
	})
	mux.HandleFunc("POST /api/devices", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name   string   `json:"name"`
			Scopes []string `json:"scopes"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		d, secret, err := addDeviceWith(body.Name, body.Scopes, byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "name": d.Name, "token": secret, "command": joinCommand(requestBase(r, loadConfig()), secret)})
	})
	mux.HandleFunc("PUT /api/devices/{name}", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Scopes []string `json:"scopes"`
		}
		err := readBody(r, &body)
		if err == nil && body.Scopes == nil {
			err = usageErr(`{"scopes": ["all", "journal"]}`, "say what the device's command line may do.")
		}
		var scopes []string
		if err == nil {
			scopes, err = setDeviceScopes(r.PathValue("name"), body.Scopes, byYou)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "scopes": scopes, "access": accessWords(scopes)})
	})
	mux.HandleFunc("DELETE /api/devices/{name}", func(w http.ResponseWriter, r *http.Request) {
		if err := removeDevice(r.PathValue("name"), byYou); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /api/jobs", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Device     string         `json:"device"`
			Capability string         `json:"capability"`
			Params     map[string]any `json:"params"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		j, err := askDevice(body.Device, body.Capability, body.Params, byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "job": j.public()})
	})
	mux.HandleFunc("DELETE /api/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := cancelJob(r.PathValue("id"), byYou); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}

// jobFinished lets the hub act on what a job brought back.
func jobFinished(j Job) {
	if j.Capability == "metric.fetch" {
		var snap Snapshot
		if json.Unmarshal(j.Result, &snap) == nil && snap.Source != "" {
			_ = storeSnapshot(snap, "device:"+j.Device)
		}
	}
}

func joinCommand(base, secret string) string {
	return "daybook join " + base + " --token " + secret
}

// public is a job as lists show it: without the signature, and without
// params that are a whole prompt.
func (j Job) public() map[string]any {
	m := map[string]any{"id": j.ID, "device_id": j.Device, "capability": j.Capability, "requires_local_approval": j.Approval,
		"status": j.Status, "created_by": j.By, "created_at": j.Created, "updated_at": j.Updated, "expires_at": j.Expires}
	if len(j.Params) > 0 && len(j.Params) <= 4<<10 {
		m["params"] = j.Params
	}
	if len(j.Result) > 0 && j.Capability != "model.run" {
		m["result"] = j.Result
	}
	if j.Error != "" {
		m["error"] = j.Error
	}
	switch j.Status {
	case jobPending:
		m["waiting_for"] = j.Device + " to come online"
	case jobAwaiting:
		m["waiting_for"] = "someone at " + j.Device + " to allow it (a dialog on a Mac, or `daybook job allow " + j.ID + "` there)"
	}
	return m
}

func recentJobs(limit int) []map[string]any {
	jobs := loadJobs()
	out := []map[string]any{}
	for i := len(jobs) - 1; i >= 0 && len(out) < limit; i-- {
		if jobs[i].Capability == "model.run" && jobs[i].Status == jobDone {
			continue // the hub's own housekeeping
		}
		out = append(out, jobs[i].public())
	}
	return out
}

func devicesInfo() []map[string]any {
	out := []map[string]any{}
	scopes := map[string][]string{}
	for _, t := range loadTokens() {
		scopes[t.ID] = t.Scopes
	}
	for _, d := range loadDevices() {
		m := map[string]any{"name": d.Name, "platform": d.Platform, "version": d.Version, "capabilities": d.Can, "created_at": d.Created, "timezone": d.Zone,
			"scopes": scopes[d.TokenID], "access": accessWords(scopes[d.TokenID])}
		if !d.LastSeen.IsZero() {
			m["last_seen_at"] = d.LastSeen
			m["online"] = time.Since(d.LastSeen) < 2*time.Minute
		}
		if !d.LastPush.IsZero() {
			m["last_push_at"] = d.LastPush
		}
		if d.Sources != nil {
			m["sources"] = d.Sources
		}
		if d.Collect != nil {
			m["collect"] = d.Collect
		}
		out = append(out, m)
	}
	return out
}

func askedKinds() []map[string]any {
	out := []map[string]any{}
	for name, k := range jobKinds {
		if k.Asked {
			out = append(out, map[string]any{"capability": name, "what": k.Summary, "requires_local_approval": k.Approval})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["capability"].(string) < out[j]["capability"].(string) })
	return out
}

// askDevice is createJob for a person or an agent: only what they may ask.
func askDevice(device, capability string, params map[string]any, by string) (Job, error) {
	if k, ok := jobKinds[capability]; ok && !k.Asked {
		return Job{}, usageErr("", "%s is the hub's own to ask.", capability)
	}
	if params == nil {
		params = map[string]any{}
	}
	return createJob(device, capability, params, by, 0)
}

func cancelJob(id, by string) error {
	return changeJobs(func(all *[]Job) error {
		for i := range *all {
			j := &(*all)[i]
			if j.ID == id {
				if j.Status != jobPending && j.Status != jobAwaiting {
					return fail("", "the job is %s; only one that is still waiting can be withdrawn.", j.Status)
				}
				j.Status, j.Updated = jobCancelled, time.Now()
				audit(by, "job.cancel", id, j.Device+": "+j.Capability)
				return nil
			}
		}
		return noJob(id)
	})
}

// ---- commands ----

func deviceCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"device", "list"},
			Summary: "On a hub: list the collectors that send to it, and when each was last heard from.",
			Run: func(c *Ctx) (any, string, error) {
				list := devicesInfo()
				var b strings.Builder
				for i, d := range loadDevices() {
					seen, push := "never heard from", ""
					if !d.LastSeen.IsZero() {
						seen = "seen " + d.LastSeen.Local().Format("2006-01-02 15:04")
					}
					if !d.LastPush.IsZero() {
						push = ", sent " + d.LastPush.Local().Format("2006-01-02 15:04")
					}
					fmt.Fprintf(&b, "%-16s %-14s %s%s\n%-16s its command line may use: %v\n", d.Name, d.Platform, seen, push, "", list[i]["access"])
				}
				if len(list) == 0 {
					b.WriteString("No devices. `daybook device add <name>` prints the command to run on the other machine.\n")
				}
				return map[string]any{"devices": list}, b.String(), nil
			},
		},
		{
			Path:    []string{"device", "add"},
			Summary: "On a hub: register a collector and print the command that joins it.",
			Discussion: "The command carries a token made for that machine alone. With it the machine sends what it gathered and takes the jobs meant for it, " +
				"and its command line does on this hub what the same commands do here: briefs, the journal, boards, state, numbers, the days. " +
				"That is right for a computer of your own. For one that others can get into, give less with --scope: " +
				"`--scope briefs,state,metrics` leaves the journal out, `--scope none` lets it send and nothing more. " +
				"`daybook device scope` changes it later; removing the device takes everything back.",
			Args:     []Arg{{Name: "name", Summary: "What the machine is called in reports, e.g. devbox."}},
			Opts:     []Opt{{Name: "scope", Value: "scopes", Summary: "What its command line may do here: scopes as for `daybook token add` (not admin), or none. Default: all,journal."}},
			Examples: []string{"daybook device add laptop", "daybook device add devbox --scope briefs,state,metrics"},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a device is added"); err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				if err := requireHub(cfg); err != nil {
					return nil, "", err
				}
				var scopes []string
				if c.Has("scope") {
					scopes = []string{c.Str("scope")}
				}
				d, secret, err := addDeviceWith(c.Arg(0), scopes, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				tok, _ := findToken(secret)
				cmd := joinCommand(baseURL(cfg), secret)
				return map[string]any{"ok": true, "name": d.Name, "token": secret, "command": cmd, "scopes": tok.Scopes, "access": accessWords(tok.Scopes)},
					"Run this on " + d.Name + " (it is shown once):\n\n  " + cmd + "\n\nIf that machine reaches this hub under another address, use that address instead.\n" +
						"Its command line may use: " + accessWords(tok.Scopes) + ". Change that with `daybook device scope " + d.Name + " <scopes>`.", nil
			},
		},
		{
			Path:    []string{"device", "scope"},
			Summary: "On a hub: set what a collector's command line may do here.",
			Discussion: "A collector reaches the hub with its own token, like an agent, and this is that token's reach: " +
				"scopes as for `daybook token add` (all, briefs, days, state, metrics, boards, journal; each also as :read), or none for a machine that only sends. " +
				"The hub's own settings (admin) are never a device's. It takes effect at once.",
			Args:     []Arg{{Name: "name", Summary: "The device's name."}, {Name: "scopes", Summary: "E.g. all,journal (the default), all (no journal), briefs,state,metrics, none."}},
			Examples: []string{"daybook device scope devbox briefs,state,metrics", "daybook device scope laptop all,journal"},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("what a device may do is set"); err != nil {
					return nil, "", err
				}
				if err := requireHub(loadConfig()); err != nil {
					return nil, "", err
				}
				scopes, err := setDeviceScopes(c.Arg(0), []string{c.Arg(1)}, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "scopes": scopes, "access": accessWords(scopes)}, c.Arg(0) + "'s command line may now use: " + accessWords(scopes) + ".", nil
			},
		},
		{
			Path:    []string{"device", "rm"},
			Summary: "On a hub: forget a collector and take its token back. What it sent is kept.",
			Args:    []Arg{{Name: "name", Summary: "The device's name."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a device is removed"); err != nil {
					return nil, "", err
				}
				if err := removeDevice(c.Arg(0), cliAuthor()); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Removed. Its records are kept.", nil
			},
		},
		{
			Path:    []string{"join"},
			Summary: "Make this machine a collector of a hub: it sends what it gathers there, and reports are written there.",
			Discussion: "Get the command from the hub: `daybook device add <name>` there, or Settings → Devices on its page.\n\n" +
				"From then on this machine sends every quarter of an hour and when the hub asks, with `daybook push --watch` kept running by launchd or systemd. " +
				"A machine that wrote its own reports until now keeps them; move them to the hub with `daybook backup` here and `daybook restore` there, before or after.",
			Args: []Arg{{Name: "hub", Summary: "The hub's address, e.g. https://daybook.example.com."}},
			Opts: []Opt{
				{Name: "token", Value: "token", Summary: "The device token the hub printed."},
				{Name: "lend-model", Summary: "Let the hub have its reports written by this machine's AI command line (sets lend_model on)."},
				{Name: "no-schedule", Summary: "Do not register the background sender; run `daybook push` yourself."},
			},
			Examples: []string{"daybook join https://daybook.example.com --token dbk_…"},
			Run:      cmdJoin,
		},
		{
			Path:    []string{"leave"},
			Summary: "Stop sending to the hub. This machine keeps what it gathered.",
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a machine leaves its hub"); err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				cfg.HubURL, cfg.HubToken = "", ""
				if err := saveConfig(cfg); err != nil {
					return nil, "", err
				}
				removeService(unitPush, labelPush)
				return map[string]any{"ok": true}, "Left. `daybook init --role hub` makes this machine write its own reports again.", nil
			},
		},
		{
			Path:       []string{"push"},
			Summary:    "On a collector: gather the last days and send the hub what changed.",
			Discussion: "Calls no model. A day is sent again only when its record changed. With the hub out of reach nothing is lost: the records stay here and go with the next push.",
			Opts: []Opt{
				{Name: "days", Value: "n", Summary: "How many days back. Default: catchup_days."},
				{Name: "watch", Summary: "Keep running: send every quarter of an hour, and do what the hub asks in between."},
			},
			Run: func(c *Ctx) (any, string, error) {
				if c.Has("watch") {
					return nil, "", watch(15 * time.Minute)
				}
				days := 0
				fmt.Sscan(c.Str("days"), &days)
				res, err := pushOnce(loadConfig(), days)
				if err != nil {
					return nil, "", err
				}
				sent := res["sent"].([]string)
				if len(sent) == 0 {
					return res, "Nothing new to send.", nil
				}
				return res, fmt.Sprintf("Sent %d days to %s: %s", len(sent), res["hub"], strings.Join(sent, " ")), nil
			},
		},
		{
			Path:    []string{"job", "list"},
			Summary: "List jobs: on a collector, what the hub asked and waits for you to allow; on a hub, what was asked of the collectors.",
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				var b strings.Builder
				if cfg.Role != "hub" {
					out := []map[string]any{}
					for _, j := range loadLocalJobs() {
						if j.Decision != "" {
							continue
						}
						out = append(out, map[string]any{"id": j.ID, "capability": j.Capability, "what": describeJob(j.Job), "created_by": j.By, "expires_at": j.Expires})
						fmt.Fprintf(&b, "%s  asked by %s: %s\n", j.ID, j.By, describeJob(j.Job))
					}
					if len(out) == 0 {
						b.WriteString("Nothing is waiting for an answer.\n")
					} else {
						b.WriteString("`daybook job allow <id>` or `daybook job deny <id>`.\n")
					}
					return map[string]any{"waiting": out}, b.String(), nil
				}
				jobs := recentJobs(50)
				for _, j := range jobs {
					fmt.Fprintf(&b, "%s  %-10s %-18s %-17s %v %v\n", j["id"], j["device_id"], j["capability"], j["status"], orEmpty(j["waiting_for"]), orEmpty(j["error"]))
				}
				if len(jobs) == 0 {
					b.WriteString("No jobs.\n")
				}
				return map[string]any{"jobs": jobs}, b.String(), nil
			},
		},
		{
			Path:       []string{"job", "add"},
			Summary:    "On a hub: ask a collector to do one of the things it can be asked.",
			Discussion: "What can be asked:\n" + jobHelp() + "\n\nThe job waits until the device is online. One marked (asks there) runs only after someone at that machine allows it.",
			Args:       []Arg{{Name: "device", Summary: "The device's name."}, {Name: "capability", Summary: "What to ask."}},
			Opts:       []Opt{{Name: "params", Value: "json", Summary: "The job's params, a JSON object."}, {Name: "wait", Summary: "Wait up to two minutes for the answer."}},
			Examples:   []string{`daybook job add my-mac source.discover --params '{"path": "~/projects"}' --wait`},
			Run: func(c *Ctx) (any, string, error) {
				cfg := loadConfig()
				if err := requireHub(cfg); err != nil {
					return nil, "", err
				}
				params := map[string]any{}
				if p := c.Str("params"); p != "" {
					if err := json.Unmarshal([]byte(p), &params); err != nil {
						return nil, "", usageErr("", "--params is not a JSON object: %v", err)
					}
				}
				j, err := askDevice(c.Arg(0), c.Arg(1), params, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				if c.Has("wait") {
					if done, err := waitForJob(j.ID, 2*time.Minute); err == nil {
						return map[string]any{"ok": true, "job": done.public()}, "Done: " + string(done.Result), nil
					}
					for _, x := range loadJobs() {
						if x.ID == j.ID {
							j = x
						}
					}
				}
				p := j.public()
				return map[string]any{"ok": true, "job": p}, fmt.Sprintf("%s is %s%s.", j.ID, j.Status, waitingText(p)), nil
			},
		},
		{
			Path:    []string{"job", "show"},
			Summary: "On a hub: print one job with its result.",
			Args:    []Arg{{Name: "id", Summary: "The job's id."}},
			Run: func(c *Ctx) (any, string, error) {
				for _, j := range loadJobs() {
					if j.ID == c.Arg(0) {
						p := j.public()
						raw, _ := json.MarshalIndent(p, "", "  ")
						return map[string]any{"job": p}, string(raw), nil
					}
				}
				return nil, "", noJob(c.Arg(0))
			},
		},
		{
			Path:    []string{"job", "allow"},
			Summary: "On a collector: let a job the hub asked for run.",
			Args:    []Arg{{Name: "id", Summary: "The job's id, as `daybook job list` prints it."}},
			Run:     func(c *Ctx) (any, string, error) { return cmdDecide(c, "allow") },
		},
		{
			Path:    []string{"job", "deny"},
			Summary: "On a collector: refuse a job the hub asked for.",
			Args:    []Arg{{Name: "id", Summary: "The job's id, as `daybook job list` prints it."}},
			Run:     func(c *Ctx) (any, string, error) { return cmdDecide(c, "deny") },
		},
	}
}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

func waitingText(p map[string]any) string {
	if w, ok := p["waiting_for"].(string); ok {
		return ", waiting for " + w
	}
	return ""
}

func jobHelp() string {
	var b strings.Builder
	for _, k := range askedKinds() {
		mark := ""
		if k["requires_local_approval"] == true {
			mark = " (asks there)"
		}
		fmt.Fprintf(&b, "  %-17s %s%s\n", k["capability"], k["what"], mark)
	}
	return strings.TrimRight(b.String(), "\n")
}

func cmdDecide(c *Ctx, decision string) (any, string, error) {
	// The answer is the person's. An assistant on this machine may read what
	// is asked, not answer it.
	if err := userOnly("a job is allowed or refused"); err != nil {
		return nil, "", err
	}
	j, err := decideJob(c.Arg(0), decision)
	if err != nil {
		return nil, "", err
	}
	cfg := loadConfig()
	if cfg.joined() {
		settleJobs(cfg)
	}
	word := map[string]string{"allow": "Allowed", "deny": "Refused"}[decision]
	return map[string]any{"ok": true, "id": j.ID, "decision": decision}, word + ": " + describeJob(j.Job), nil
}

func cmdJoin(c *Ctx) (any, string, error) {
	if err := userOnly("a machine joins a hub"); err != nil {
		return nil, "", err
	}
	hub := strings.TrimRight(strings.TrimSpace(c.Arg(0)), "/")
	if !strings.HasPrefix(hub, "http://") && !strings.HasPrefix(hub, "https://") {
		return nil, "", usageErr("daybook join https://daybook.example.com --token dbk_…", "the hub's address starts with http:// or https://.")
	}
	token := strings.TrimSpace(c.Str("token"))
	cfg := loadConfig()
	if token == "" && cfg.HubToken != "" && cfg.HubURL == hub {
		// Joined already: this registers what keeps it sending once more.
		token = cfg.HubToken
	}
	if token == "" {
		return nil, "", usageErr("on the hub: daybook device add <name>", "joining needs the device token the hub printed (--token).")
	}
	wasHub := cfg.Role == "hub" && len(listDays()) > 0
	cfg.Role, cfg.HubURL, cfg.HubToken = "collector", hub, token
	if c.Has("lend-model") {
		cfg.LendModel = "on"
	}
	var res struct {
		Name string `json:"name"`
		Hub  string `json:"hub"`
	}
	if err := hubCall(cfg, "POST", "/api/device/hello", myHello(cfg), &res, 20*time.Second); err != nil {
		return nil, "", err
	}
	cfg.Host = res.Name
	ensureScanRoots(&cfg)
	if err := saveConfig(cfg); err != nil {
		return nil, "", err
	}
	out := map[string]any{"ok": true, "name": res.Name, "hub": hub}
	text := fmt.Sprintf("Joined %s as %q.\n", hub, res.Name)
	if !c.Has("no-schedule") {
		if err := installPusher(); err != nil {
			out["warning"] = err.Error()
			text += "warning: " + err.Error() + "\n"
			if ce, ok := err.(*CLIError); ok && ce.Hint != "" {
				text += "hint: " + ce.Hint + "\n"
			}
		} else {
			text += "It sends every quarter of an hour from now on.\n"
		}
	}
	if sent, err := pushOnce(cfg, 0); err == nil {
		out["sent"] = sent["sent"]
		text += fmt.Sprintf("Sent the last %d days.\n", max(cfg.CatchupDays, 1))
	} else {
		out["warning"] = err.Error()
		text += "warning: the first push failed: " + err.Error() + "\n"
	}
	if wasHub {
		text += "This machine wrote its own reports until now. To take them along: `daybook backup` here, `daybook restore <file>` on the hub.\n"
	}
	return out, text, nil
}

// ---- keeping things running ----

const (
	labelPush = "com.daybook.push"
	unitServe = "daybook.service"
	unitPush  = "daybook-push.service"
)

// systemdDir is where a user's units go. Like launchDir it can be moved for
// tests, and then systemctl is not called.
func systemdDir() (string, bool) {
	if v := os.Getenv("DAYBOOK_LAUNCH_DIR"); v != "" {
		return v, false
	}
	h, _ := os.UserHomeDir()
	if v := os.Getenv("DAYBOOK_HOME"); v != "" && filepath.Clean(v) != filepath.Join(h, ".daybook") {
		return filepath.Join(v, "systemd"), false
	}
	return filepath.Join(h, ".config", "systemd", "user"), true
}

// installService keeps a daybook command running under systemd, as the user.
func installService(unit, what string, args []string) error {
	dir, real := systemdDir()
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(a) + `"`
	}
	env := ""
	if v := os.Getenv("DAYBOOK_HOME"); v != "" {
		env = "Environment=\"DAYBOOK_HOME=" + v + "\"\n"
	}
	body := fmt.Sprintf(`[Unit]
Description=%s
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=%s
Environment="PATH=%s"
%sRestart=always
RestartSec=5

[Install]
WantedBy=default.target
`, what, strings.Join(quoted, " "), os.Getenv("PATH"), env)
	if err := writeFile(filepath.Join(dir, unit), []byte(body)); err != nil {
		return err
	}
	if !real {
		return nil
	}
	by := "run it yourself, under whatever keeps things running here: " + strings.Join(args, " ")
	if _, err := exec.LookPath("systemctl"); err != nil {
		return fail(by, "there is no systemd here to keep it running.")
	}
	_, _ = runTool(20*time.Second, nil, "systemctl", "--user", "daemon-reload")
	if out, err := runTool(30*time.Second, nil, "systemctl", "--user", "enable", "--now", unit); err != nil {
		return fail(by, "systemd did not start %s: %v %s", unit, err, cut(string(out), 200))
	}
	_, _ = runTool(30*time.Second, nil, "systemctl", "--user", "restart", unit)
	// Without this a user's services stop when the user logs out.
	if u := os.Getenv("USER"); u != "" {
		_, _ = runTool(20*time.Second, nil, "loginctl", "enable-linger", u)
	}
	return nil
}

func removeService(unit, label string) {
	if runtime.GOOS == "darwin" {
		dir, real := launchDir()
		if real {
			_, _ = runTool(20*time.Second, nil, "launchctl", "bootout", "gui/"+fmt.Sprint(os.Getuid())+"/"+label)
		}
		_ = os.Remove(filepath.Join(dir, label+".plist"))
		return
	}
	dir, real := systemdDir()
	if real {
		_, _ = runTool(20*time.Second, nil, "systemctl", "--user", "disable", "--now", unit)
	}
	_ = os.Remove(filepath.Join(dir, unit))
}

// installPusher keeps `daybook push --watch` running on a collector. On a
// Mac the daily run is taken out as well: the reports are the hub's now.
func installPusher() error {
	args := []string{selfPath(), "push", "--watch"}
	if runtime.GOOS != "darwin" {
		return installService(unitPush, "Daybook collector", args)
	}
	dir, real := launchDir()
	_ = os.MkdirAll(filepath.Join(homeDir(), "logs"), 0o755)
	path := filepath.Join(dir, labelPush+".plist")
	// AbandonProcessGroup lets what an update starts outlive the sender it is
	// about to replace, as with the page's server.
	keep := "  <key>RunAtLoad</key><true/>\n  <key>KeepAlive</key><true/>\n  <key>AbandonProcessGroup</key><true/>\n"
	if err := writeFile(path, []byte(plist(labelPush, args, keep))); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(dir, labelRun+".plist"))
	if !real {
		return nil
	}
	_, _ = runTool(20*time.Second, nil, "launchctl", "bootout", "gui/"+fmt.Sprint(os.Getuid())+"/"+labelRun)
	if err := launchdLoad(labelPush, path); err != nil {
		return fail("run `daybook push --watch` yourself to see why", "launchd refused %s: %v", labelPush, err)
	}
	return nil
}

// runNow says which run the page's server should start now, as the arguments
// of the command, or nil for none. Two things call for one: a report time
// that passed with no completed run, where nothing else starts the run
// (launchd does on a Mac), and a day that ended without its report having
// been brought up to date since. Neither is started while the device that
// writes for this hub is away: it is started when that device is back.
func runNow(cfg Config, st State, now time.Time, scheduled bool) []string {
	if !writerAround(cfg, now) {
		return nil
	}
	if due := lastDue(cfg.ReportTimes, now); !scheduled && !due.IsZero() && st.CaughtUp.Before(due) {
		return []string{"run", "--json"}
	}
	if closeDue(st, now) {
		return []string{"run", "--json", "--close"}
	}
	return nil
}

// tend is what a running hub does by the clock, besides answering: the daily
// run where no launchd starts it, the metric sources that are due, and the
// jobs that ran out.
func tend() {
	var lastTry, lastSweep time.Time
	for ; ; time.Sleep(30 * time.Second) {
		cfg := loadConfig()
		if cfg.Role != "hub" {
			continue
		}
		useZone(cfg)
		now := time.Now()
		if args := runNow(cfg, loadState(), now, runtime.GOOS == "darwin" && scheduleInstalled()); args != nil && now.Sub(lastTry) > 30*time.Minute {
			lastTry = now.Round(0) // the wall clock: a sleeping machine's half hour passes too
			go func() {
				_ = os.MkdirAll(filepath.Join(homeDir(), "logs"), 0o755)
				out, err := exec.Command(selfPath(), args...).CombinedOutput()
				if err != nil {
					out = append(out, []byte("\n"+err.Error()+"\n")...)
				}
				_ = os.WriteFile(filepath.Join(homeDir(), "logs", "run.log"), out, 0o644)
			}()
		}
		runDueSources(cfg, now)
		_ = changeJobs(func(*[]Job) error { return nil })
		// What has been in the trash long enough, and files nothing shows.
		if now.Sub(lastSweep) > time.Hour {
			lastSweep = now
			sweepStorage(now)
		}
	}
}
