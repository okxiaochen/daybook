package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Updates come from GitHub releases. A release carries the app as a zip, the
// command-line tool as a tarball, and a detached Ed25519 signature for each.
// The public key is pinned here, so an archive the release key did not sign
// is refused even if the download itself was replaced.
//
// There are two channels. Betas are published as GitHub prereleases, which
// "latest release" leaves out, so only a machine set to the beta channel ever
// hears of them. That machine is offered stable releases too, and so moves on
// to the final version when it comes out.

// trustedKeys are base64 raw Ed25519 public keys. More than one allows a key
// to be rotated: ship a build trusting both, then drop the old one. The
// private key is at ~/.config/daybook/release-key on the maintainer's machine
// (scripts/sign-release.swift); losing it means existing installs can no
// longer be updated.
var trustedKeys = []string{
	"KDpRtr5+VQvXvxTGd/hAKskjhhNPQfBSup3DAW0HHV4=",
}

const defaultUpdateRepo = "okxiaochen/daybook"

// Release is the newest published version.
type Release struct {
	Version string `json:"version"`
	Notes   string `json:"notes,omitempty"`
	URL     string `json:"url,omitempty"`
	assets  map[string]string
}

// UpdateInfo is what a check found. It is kept in state.json so the page and
// the menu bar can show it without asking GitHub each time.
type UpdateInfo struct {
	Current   string    `json:"current"`
	Latest    string    `json:"latest,omitempty"`
	Available bool      `json:"available"`
	Channel   string    `json:"channel,omitempty"` // the channel that was asked; empty is stable
	Notes     string    `json:"notes,omitempty"`
	URL       string    `json:"url,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
	Error     string    `json:"error,omitempty"`
}

const (
	stableChannel = "stable"
	betaChannel   = "beta"
)

// updateChannel is the channel in use; anything unknown counts as stable.
func updateChannel(cfg Config) string {
	if cfg.UpdateChannel == betaChannel {
		return betaChannel
	}
	return stableChannel
}

// finalRank is the rank of a release proper, above every beta of its number.
const finalRank = 1 << 30

// versionParts turns "v0.12.3-beta.2" into [0 12 3] and a rank among the
// builds of that number: a development build is 0, a beta its own number, the
// release itself finalRank.
func versionParts(v string) ([]int, int) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	core, pre, _ := strings.Cut(v, "-")
	var out []int
	for _, p := range strings.Split(core, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, 0
		}
		out = append(out, n)
	}
	rank := finalRank
	if pre != "" {
		rank = 0
		_, _ = fmt.Sscanf(pre, "beta.%d", &rank)
	}
	return out, rank
}

// projectURL is the project's home page, where releases and the source are.
func projectURL(cfg Config) string {
	repo := strings.TrimSpace(cfg.UpdateRepo)
	if repo == "" {
		repo = defaultUpdateRepo
	}
	return "https://github.com/" + repo
}

// newerThan reports whether candidate should replace current. Within one
// number, development builds come first, then the betas, then the release.
func newerThan(candidate, current string) bool {
	a, aRank := versionParts(candidate)
	b, bRank := versionParts(current)
	if a == nil || b == nil {
		return false
	}
	for i := 0; i < max(len(a), len(b)); i++ {
		x, y := 0, 0
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x > y
		}
	}
	return aRank > bRank
}

func feedURL(cfg Config) string {
	if v := os.Getenv("DAYBOOK_UPDATE_FEED"); v != "" {
		return v
	}
	repo := cfg.UpdateRepo
	if repo == "" {
		repo = defaultUpdateRepo
	}
	if updateChannel(cfg) == betaChannel {
		return "https://api.github.com/repos/" + repo + "/releases?per_page=30"
	}
	return "https://api.github.com/repos/" + repo + "/releases/latest"
}

var httpClient = &http.Client{Timeout: 5 * time.Minute}

func httpGet(url string, limit int64) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "daybook-updater")
	req.Header.Set("Accept", "application/octet-stream, application/vnd.github+json")
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s answered %s", url, resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// latestRelease reads the newest release of the channel in use. The feed is
// one release, or a list of them in no order to rely on.
func latestRelease(cfg Config) (Release, error) {
	raw, err := httpGet(feedURL(cfg), 4<<20)
	if err != nil {
		return Release{}, err
	}
	type release struct {
		Tag        string `json:"tag_name"`
		Body       string `json:"body"`
		URL        string `json:"html_url"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	var all []release
	if err := json.Unmarshal(raw, &all); err != nil {
		all = make([]release, 1)
		if err := json.Unmarshal(raw, &all[0]); err != nil {
			all = nil
		}
	}
	var doc release
	for _, r := range all {
		if r.Draft || (r.Prerelease && updateChannel(cfg) != betaChannel) {
			continue
		}
		if parts, _ := versionParts(r.Tag); parts != nil && (doc.Tag == "" || newerThan(r.Tag, doc.Tag)) {
			doc = r
		}
	}
	if doc.Tag == "" {
		return Release{}, fmt.Errorf("the release feed is not what was expected")
	}
	r := Release{Version: strings.TrimPrefix(doc.Tag, "v"), Notes: strings.TrimSpace(doc.Body), URL: doc.URL, assets: map[string]string{}}
	for _, a := range doc.Assets {
		r.assets[a.Name] = a.URL
	}
	return r, nil
}

// checkUpdate asks the feed and records the answer.
func checkUpdate(cfg Config) UpdateInfo {
	info := UpdateInfo{Current: Version, Channel: updateChannel(cfg), CheckedAt: time.Now()}
	rel, err := latestRelease(cfg)
	if err != nil {
		info.Error = err.Error()
	} else {
		info.Latest, info.Notes, info.URL = rel.Version, rel.Notes, rel.URL
		info.Available = newerThan(rel.Version, Version)
	}
	state := loadState()
	state.Update = info
	_ = writeJSON(statePath(), state)
	return info
}

// lastCheck is the recorded check, or nothing when it was made for the other
// channel: a beta must not be offered after going back to stable.
func lastCheck(cfg Config) UpdateInfo {
	info := loadState().Update
	if info.Channel == "" {
		info.Channel = stableChannel
	}
	if info.Channel != updateChannel(cfg) {
		return UpdateInfo{Channel: updateChannel(cfg)}
	}
	return info
}

// cachedUpdate returns the last check, refreshing it when it is older than
// six hours and automatic checks are on.
func cachedUpdate(cfg Config) UpdateInfo {
	info := lastCheck(cfg)
	if cfg.UpdateCheck != "off" && time.Since(info.CheckedAt) > 6*time.Hour {
		info = checkUpdate(cfg)
	}
	info.Current = Version
	info.Available = info.Latest != "" && newerThan(info.Latest, Version)
	return info
}

func verifySignature(payload, sigFile []byte) bool {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigFile)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	for _, k := range trustedKeys {
		pub, err := base64.StdEncoding.DecodeString(k)
		if err == nil && len(pub) == ed25519.PublicKeySize && ed25519.Verify(ed25519.PublicKey(pub), payload, sig) {
			return true
		}
	}
	return false
}

// install describes how this copy of Daybook was installed.
type install struct {
	Kind   string // app, or cli
	Target string // the bundle, or the binary
}

// selfForUpdate is the running binary; tests point it elsewhere.
var selfForUpdate = func() string {
	exe := selfPath()
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe
}

func currentInstall() install {
	exe := selfForUpdate()
	// <bundle>.app/Contents/Resources/daybook
	if dir := filepath.Dir(exe); filepath.Base(dir) == "Resources" && filepath.Base(filepath.Dir(dir)) == "Contents" {
		if bundle := filepath.Dir(filepath.Dir(dir)); strings.HasSuffix(bundle, ".app") {
			return install{Kind: "app", Target: bundle}
		}
	}
	return install{Kind: "cli", Target: exe}
}

func assetName(in install, version string) string {
	if in.Kind == "app" {
		return "Daybook-" + version + "-macOS.zip"
	}
	if runtime.GOOS != "darwin" {
		// A machine installed by itself: a hub on a server, or a collector
		// that joined one.
		return "daybook-" + version + "-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	}
	return "daybook-" + version + "-macos-" + runtime.GOARCH + ".tar.gz"
}

// swapDir puts fresh where old is, keeping old at backup, and restores old
// if the new one cannot be put in place.
func swapDir(old, fresh, backup string) error {
	if err := os.MkdirAll(filepath.Dir(backup), 0o755); err != nil {
		return err
	}
	_ = os.RemoveAll(backup)
	move := func(src, dst string) error {
		if err := os.Rename(src, dst); err == nil {
			return nil
		}
		// A different volume: copy, then drop the source.
		if out, err := exec.Command("cp", "-Rp", src, dst).CombinedOutput(); err != nil {
			return fmt.Errorf("copy %s: %v: %s", src, err, out)
		}
		return os.RemoveAll(src)
	}
	if err := move(old, backup); err != nil {
		return fmt.Errorf("could not move the current version aside: %w", err)
	}
	if err := move(fresh, old); err != nil {
		_ = os.RemoveAll(old)
		_ = move(backup, old)
		return fmt.Errorf("could not put the new version in place; the old one was restored: %w", err)
	}
	return nil
}

// postInstall re-registers the schedule with the new binary and brings the
// menu bar app back. Tests replace it.
var postInstall = func(in install, bin string) {
	_, _ = runTool(2*time.Minute, nil, bin, "init", "--json")
	if in.Kind == "app" {
		reopenApp(in.Target)
	}
}

// lsregister is the tool that tells Launch Services about an application.
const lsregister = "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister"

// reopenApp brings the menu bar app back as the version just put in place.
// The new bundle sits at the old one's path, and macOS goes by what it
// remembers of that path: left alone, Spotlight and other lists of apps can
// show the blank placeholder icon for it. So the bundle is given a new
// modification time and registered again before it is opened.
func reopenApp(target string) {
	now := time.Now()
	_ = os.Chtimes(target, now, now)
	_, _ = runTool(20*time.Second, nil, lsregister, "-f", target)
	_, _ = runTool(10*time.Second, nil, "pkill", "-f", filepath.Join(target, "Contents", "MacOS", "Daybook"))
	time.Sleep(500 * time.Millisecond)
	_, _ = runTool(20*time.Second, nil, "open", target)
}

// applyUpdate downloads, verifies and installs the newest release, and starts
// again what was running the old one.
func applyUpdate(cfg Config) (map[string]any, error) {
	res, done, err := installNewest(cfg)
	if err != nil {
		return nil, err
	}
	if done != nil {
		postInstall(done.in, done.bin)
	}
	return res, nil
}

// installed is what an update put in place: what kind of install it was, and
// the new binary.
type installed struct {
	in  install
	bin string
}

// installUpdate is applyUpdate for the collector's sender, asked by its hub.
// It hands back restart rather than calling it: the sender is among what gets
// restarted, and it has to tell the hub how the update went first.
func installUpdate(cfg Config) (map[string]any, func(), error) {
	res, done, err := installNewest(cfg)
	if err != nil || done == nil {
		return res, func() {}, err
	}
	return res, func() { restartApart(done.in, done.bin) }, nil
}

// restartApart is postInstall for a caller that the restart stops. Setting up
// again runs in a session of its own, so that it outlives the sender it
// replaces (the sender's launchd entry abandons its process group for the same
// reason; under systemd it is systemd that carries the restart through).
// A sender nothing keeps running, started by hand or as a container's command,
// becomes the new version in place.
var restartApart = func(in install, bin string) {
	if in.Kind == "app" {
		reopenApp(in.Target)
	}
	if !pusherInstalled() {
		_, _ = runTool(2*time.Minute, nil, bin, "init", "--json")
		_ = syscall.Exec(bin, append([]string{bin}, os.Args[1:]...), os.Environ())
		return
	}
	cmd := exec.Command(bin, "init", "--json")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	_ = os.MkdirAll(filepath.Join(homeDir(), "logs"), 0o755)
	if logf, err := os.OpenFile(filepath.Join(homeDir(), "logs", "update.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
		cmd.Stdout, cmd.Stderr = logf, logf
	}
	_ = cmd.Start()
}

func installNewest(cfg Config) (map[string]any, *installed, error) {
	rel, err := latestRelease(cfg)
	if err != nil {
		return nil, nil, fail("check the network, or download it from the releases page", "could not reach the release feed: %v", err)
	}
	if !newerThan(rel.Version, Version) {
		return map[string]any{"ok": true, "updated": false, "version": Version, "detail": "already up to date"}, nil, nil
	}
	in := currentInstall()
	name := assetName(in, rel.Version)
	url, sigURL := rel.assets[name], rel.assets[name+".sig"]
	if url == "" || sigURL == "" {
		return nil, nil, fail("download it by hand from "+rel.URL, "release %s has no %s with a signature for this kind of install.", rel.Version, name)
	}
	archive, err := httpGet(url, 300<<20)
	if err != nil {
		return nil, nil, fail("", "download failed: %v", err)
	}
	sig, err := httpGet(sigURL, 4096)
	if err != nil {
		return nil, nil, fail("", "could not download the signature: %v", err)
	}
	if !verifySignature(archive, sig) {
		return nil, nil, fail("do not install it; report this", "the download for %s is not signed by the Daybook release key. Nothing was changed.", rel.Version)
	}

	work := filepath.Join(homeDir(), "update")
	_ = os.RemoveAll(work)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, nil, err
	}
	file := filepath.Join(work, name)
	if err := os.WriteFile(file, archive, 0o644); err != nil {
		return nil, nil, err
	}
	var fresh, newBin string
	if in.Kind == "app" {
		if out, err := exec.Command("ditto", "-x", "-k", file, work).CombinedOutput(); err != nil {
			return nil, nil, fail("", "could not unpack the update: %v: %s", err, out)
		}
		fresh = filepath.Join(work, "Daybook.app")
		newBin = filepath.Join(fresh, "Contents", "Resources", "daybook")
	} else {
		if out, err := exec.Command("tar", "-xzf", file, "-C", work).CombinedOutput(); err != nil {
			return nil, nil, fail("", "could not unpack the update: %v: %s", err, out)
		}
		fresh = filepath.Join(work, strings.TrimSuffix(strings.Replace(name, "-"+rel.Version, "", 1), ".tar.gz"))
		newBin = filepath.Join(fresh, "daybook")
	}
	// The archive must contain what the release said it does.
	got, err := exec.Command(newBin, "--version").Output()
	if err != nil || strings.TrimSpace(string(got)) != rel.Version {
		return nil, nil, fail("", "the update does not contain version %s (it says %q). Nothing was changed.", rel.Version, strings.TrimSpace(string(got)))
	}

	backup := filepath.Join(homeDir(), "backup", filepath.Base(in.Target)+"-"+Version)
	finalBin := in.Target
	if in.Kind == "app" {
		if err := swapDir(in.Target, fresh, backup); err != nil {
			return nil, nil, fail("", "%v", err)
		}
		finalBin = filepath.Join(in.Target, "Contents", "Resources", "daybook")
		refreshAppIcon(in.Target)
	} else {
		// The Linux collectors travel with the tool; put them where
		// `remote add` looks before replacing the binary itself.
		lib := filepath.Join(filepath.Dir(in.Target), "..", "libexec", "daybook")
		if matches, _ := filepath.Glob(filepath.Join(fresh, "daybook-linux-*")); len(matches) > 0 {
			_ = os.MkdirAll(lib, 0o755)
			for _, m := range matches {
				if raw, err := os.ReadFile(m); err == nil {
					_ = writeFile(filepath.Join(lib, filepath.Base(m)), raw)
					_ = os.Chmod(filepath.Join(lib, filepath.Base(m)), 0o755)
				}
			}
		}
		if err := swapDir(in.Target, newBin, backup); err != nil {
			return nil, nil, fail("", "%v", err)
		}
	}
	_ = os.RemoveAll(work)
	pruneBackups(filepath.Dir(backup), filepath.Base(in.Target))

	state := loadState()
	state.Update = UpdateInfo{Current: rel.Version, Latest: rel.Version, Channel: updateChannel(cfg), CheckedAt: time.Now()}
	_ = writeJSON(statePath(), state)
	return map[string]any{"ok": true, "updated": true, "from": Version, "version": rel.Version, "kept": backup}, &installed{in, finalBin}, nil
}

// keptBackups is how many replaced versions stay on disk; an app is 30 MB.
const keptBackups = 2

// pruneBackups removes all but the newest replaced versions of target. Only
// names this updater writes, <target>-<version>, are touched.
func pruneBackups(dir, target string) {
	entries, _ := os.ReadDir(dir)
	var versions []string
	for _, e := range entries {
		if v, ok := strings.CutPrefix(e.Name(), target+"-"); ok {
			if parts, _ := versionParts(v); len(parts) == 3 {
				versions = append(versions, v)
			}
		}
	}
	sort.Slice(versions, func(i, j int) bool { return newerThan(versions[i], versions[j]) })
	for _, v := range versions[min(keptBackups, len(versions)):] {
		_ = os.RemoveAll(filepath.Join(dir, target+"-"+v))
	}
}

// startUpdate runs the update in a process of its own. The server cannot do
// it itself: installing re-registers the server with launchd, which stops it.
func startUpdate() error {
	cmd := exec.Command(selfPath(), "update", "install", "--json")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	logf, err := os.OpenFile(filepath.Join(homeDir(), "logs", "update.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		cmd.Stdout, cmd.Stderr = logf, logf
	}
	return cmd.Start()
}

// refreshAppIcon makes Finder and Spotlight read the replaced app again;
// otherwise they keep showing the old bundle's icon from their cache.
func refreshAppIcon(app string) {
	now := time.Now()
	_ = os.Chtimes(app, now, now)
	_, _ = runTool(20*time.Second, nil, "/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister", "-f", app)
}
