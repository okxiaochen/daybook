package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// Briefs that mention each other. A brief's text names another one by id:
//
//	[[brief_0a1b2c3d4e5f]]            shown with the title it has now
//	[[brief_0a1b2c3d4e5f|the parts]]  shown with these words
//	[the parts](https://<this hub>/brief/brief_0a1b2c3d4e5f)
//
// The text is the only place a link is kept. Which briefs mention one is
// worked out each time it is read: some hundreds of briefs take a moment,
// and nothing can then disagree with the text. What is in code does not
// count, and neither does a section held up to somebody else. The page reads
// the same links (inline in web/index.html); a change here has to be made
// there as well.
//
// The second half is who may know. Somebody held to work or life must not
// learn of a brief of the other side, and a text they may read can name one.
// So every id they cannot open is replaced on its way out, whatever part of
// the answer it stands in, and put back when they send the text in again.

const (
	briefIDPat = `brief_[0-9a-f]{12}`
	veiledPat  = `other-[0-9a-f]{12}`
	// veiledAnyone stands for every brief on a shared page.
	veiledAnyone = "other-000000000000"
)

var (
	anyBriefIDRe = regexp.MustCompile(briefIDPat)
	veiledRe     = regexp.MustCompile(veiledPat)
	// The words are all up to the first ]], so a single ] may be among them.
	wikiLinkRe   = regexp.MustCompile(`\[\[(` + briefIDPat + `|` + veiledPat + `)(?:\|([^\n]*?))?\]\]`)
	pageLinkRe   = regexp.MustCompile(`\[[^\]]+\]\((?:https?://([^)\s/]+))?/brief/(` + briefIDPat + `)/?(?:[?#][^)\s]*)?\)`)
	codeSpanRe   = regexp.MustCompile("`[^`]+`")
	quoteMarkRe  = regexp.MustCompile(`^\s*>\s?`)
	hiddenLineRe = regexp.MustCompile("^\\s*(#{1,6}\\s*)?[*_`]*<!--.*-->[*_`]*\\s*$")
)

// splitCells splits a line of a ledger or a timeline at its bars, but not at
// the one inside [[brief_…|words]].
func splitCells(line string) []string {
	cells := strings.Split(wikiLinkRe.ReplaceAllStringFunc(line, func(m string) string {
		return strings.ReplaceAll(m, "|", "\x02")
	}), "|")
	for i := range cells {
		cells[i] = strings.ReplaceAll(cells[i], "\x02", "|")
	}
	return cells
}

// linkedIDs lists the briefs that b mentions, each once, in the order they
// come. host is where this hub is reached: a link to another site's /brief/…
// is not one of ours.
func linkedIDs(b Brief, host string) []string {
	var ids []string
	line := func(s string) {
		s = codeSpanRe.ReplaceAllString(s, " ")
		type found struct {
			at int
			id string
		}
		var here []found
		for _, m := range wikiLinkRe.FindAllStringSubmatchIndex(s, -1) {
			here = append(here, found{m[0], s[m[2]:m[3]]})
		}
		for _, m := range pageLinkRe.FindAllStringSubmatchIndex(s, -1) {
			if m[2] < 0 || strings.EqualFold(s[m[2]:m[3]], host) {
				here = append(here, found{m[0], s[m[4]:m[5]]})
			}
		}
		sort.SliceStable(here, func(i, j int) bool { return here[i].at < here[j].at })
		for _, f := range here {
			if f.id != b.ID && briefIDRe.MatchString(f.id) && !contains(ids, f.id) {
				ids = append(ids, f.id)
			}
		}
	}
	var text func(lines []string)
	text = func(lines []string) {
		for i := 0; i < len(lines); i++ {
			l := strings.TrimRight(lines[i], " \t\r")
			if m := fenceOpenRe.FindStringSubmatch(l); m != nil {
				kind := strings.ToLower(m[1])
				drawn := kind == "ledger" || kind == "timeline"
				if drawn {
					line(m[2])
				}
				for i++; i < len(lines) && !fenceCloseRe.MatchString(lines[i]); i++ {
					if drawn {
						line(lines[i])
					}
				}
				continue
			}
			if hiddenLineRe.MatchString(l) {
				continue
			}
			if quoteMarkRe.MatchString(l) {
				var quoted []string
				for ; i < len(lines) && quoteMarkRe.MatchString(lines[i]); i++ {
					quoted = append(quoted, quoteMarkRe.ReplaceAllString(lines[i], ""))
				}
				i--
				text(quoted)
				continue
			}
			line(l)
		}
	}
	for _, s := range b.Sections {
		if s.DisplayMode != showToStaff {
			text(strings.Split(s.BodyMD, "\n"))
		}
	}
	for _, c := range b.Checklist {
		line(c.Text)
	}
	return ids
}

func hostOf(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return u.Host
}

// BriefLink is a brief as another one's links show it.
type BriefLink struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
	URL    string `json:"url"`
}

// addLinks puts into an answer about b which briefs it mentions and which
// mention it, the ones in progress first and then the latest changed. A
// caller held to a side is told of that side only, and nothing says that
// there are others.
func addLinks(res map[string]any, b Brief, area, base string) map[string]any {
	host := hostOf(base)
	link := func(x Brief) BriefLink {
		return BriefLink{ID: x.ID, Title: x.Title, Kind: x.Kind, Status: x.Status, URL: base + "/brief/" + x.ID}
	}
	seen := map[string]Brief{}
	var from []Brief
	for _, x := range listBriefs("all") {
		if x.ID == b.ID || area != "" && x.Area != area {
			continue
		}
		seen[x.ID] = x
		if contains(linkedIDs(x, host), b.ID) {
			from = append(from, x)
		}
	}
	sort.SliceStable(from, func(i, j int) bool {
		if x, y := from[i].Status == briefActive, from[j].Status == briefActive; x != y {
			return x
		}
		return from[i].Updated.After(from[j].Updated)
	})
	var to, back []BriefLink
	for _, id := range linkedIDs(b, host) {
		if x, ok := seen[id]; ok {
			to = append(to, link(x))
		}
	}
	for _, x := range from {
		back = append(back, link(x))
	}
	if len(to) > 0 {
		res["links_to"] = to
	}
	if len(back) > 0 {
		res["linked_from"] = back
	}
	return res
}

// briefAnswer is what a route of the page's answers about one brief.
func briefAnswer(r *http.Request, b Brief, res map[string]any) map[string]any {
	base := requestBase(r, loadConfig())
	res["brief"] = b.linked(base)
	return addLinks(res, b, sideOf(r), base)
}

// warnLinks tells a writer which of its links lead nowhere. A brief of the
// other side and one that never was are the same to a caller held to a side.
func warnLinks(res map[string]any, b Brief, area, base string) map[string]any {
	var gone []string
	for _, id := range linkedIDs(b, hostOf(base)) {
		if !briefSeen(id, area) {
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		res["warning"] = fmt.Sprintf("saved, but the text links to briefs that are not there: %s. Check the ids with list_briefs.", strings.Join(gone, ", "))
	}
	return res
}

func briefSeen(id, area string) bool {
	b, err := readBrief(id)
	return err == nil && (area == "" || b.Area == area)
}

// ---- what a caller held to a side may not know ----

var veilMu sync.Mutex

func veilKeyPath() string { return filepath.Join(homeDir(), "veil.key") }

// veilKey is the hub's own secret: with it an id always gets the same
// stand-in, and nobody can work the id out from that. It is kept, so that a
// text read before a restart can be sent back after it.
func veilKey() ([]byte, error) {
	veilMu.Lock()
	defer veilMu.Unlock()
	if raw, err := os.ReadFile(veilKeyPath()); err == nil && len(raw) >= 32 {
		return raw, nil
	}
	raw := []byte(randomHex(32))
	if err := writeFile(veilKeyPath(), raw); err != nil {
		return nil, err
	}
	return raw, os.Chmod(veilKeyPath(), 0o600)
}

func veilID(key []byte, id string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(id))
	return "other-" + hex.EncodeToString(m.Sum(nil))[:12]
}

// veil replaces every id of a brief that the side does not have.
func veil(text []byte, area string) []byte {
	if area == "" || !anyBriefIDRe.Match(text) {
		return text
	}
	key, err := veilKey()
	known := map[string]string{}
	return anyBriefIDRe.ReplaceAllFunc(text, func(m []byte) []byte {
		id := string(m)
		if _, ok := known[id]; !ok {
			switch {
			case briefSeen(id, area):
				known[id] = id
			case err != nil:
				known[id] = veiledAnyone
			default:
				known[id] = veilID(key, id)
			}
		}
		return []byte(known[id])
	})
}

// unveil puts back the ids that the stored brief has, in what a caller held
// to a side sends to change it. Without this, an agent that rewrites a text
// it read would cut its links to the other side.
func unveil(text []byte, briefID string) []byte {
	if !briefIDRe.MatchString(briefID) || !veiledRe.Match(text) {
		return text
	}
	stored, err := os.ReadFile(briefPath(briefID))
	if err != nil {
		return text
	}
	key, err := veilKey()
	if err != nil {
		return text
	}
	back := map[string]string{}
	for _, id := range anyBriefIDRe.FindAllString(string(stored), -1) {
		back[veilID(key, id)] = id
	}
	return veiledRe.ReplaceAllFunc(text, func(m []byte) []byte {
		if id, ok := back[string(m)]; ok {
			return []byte(id)
		}
		return m
	})
}

func unveilBody(r *http.Request, briefID string) error {
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 4<<20))
	if err != nil {
		return usageErr("", "the request body cannot be read: %v", err)
	}
	r.Body = io.NopCloser(bytes.NewReader(unveil(raw, briefID)))
	return nil
}

// veiledWriter is what the answers to a caller held to a side go through.
// Everything passes here, so that an id in a log, an error or a search hit
// is covered like one in the text. Files go out as they are. sendJSON and
// the MCP endpoint write an answer in one piece.
type veiledWriter struct {
	http.ResponseWriter
	area string
}

func (w veiledWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w veiledWriter) Write(p []byte) (int, error) {
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		return w.ResponseWriter.Write(p)
	}
	if _, err := w.ResponseWriter.Write(veil(p, w.area)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// shareVeiled is a brief's text for somebody with only a link to it: it
// names no other brief.
func shareVeiled(b Brief) Brief {
	hide := func(s string) string { return anyBriefIDRe.ReplaceAllString(s, veiledAnyone) }
	b.Sections, b.Checklist = append([]BriefSection{}, b.Sections...), append([]CheckItem{}, b.Checklist...)
	for i := range b.Sections {
		b.Sections[i].Heading, b.Sections[i].BodyMD = hide(b.Sections[i].Heading), hide(b.Sections[i].BodyMD)
	}
	for i := range b.Checklist {
		b.Checklist[i].Text = hide(b.Checklist[i].Text)
	}
	return b
}
