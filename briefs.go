package main

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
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

// A brief is something prepared for the user to act on away from where it
// was written: a shopping list with a page to show the shop assistant, a
// return with its labels and a deadline, the details of a trip. An agent
// writes it (over MCP, the REST API or `daybook brief add`); the user reads
// it on whatever device is at hand, ticks its items and puts it away. It is
// structured, not one Markdown text: sections, a checklist, attachments, a
// deadline and a status each have their own place.
//
// Layout under homeDir():
//
//	briefs/<id>/brief.json            the brief
//	briefs/<id>/log.jsonl             who changed it, and when
//	briefs/<id>/versions/<time>.json  the brief as it was before each rewrite
//	attachments/<id>/meta.json        an attached file's name, type and size
//	attachments/<id>/data             its bytes
//	idempotency.json                  which write each idempotency key made

const (
	briefActive   = "active"
	briefDone     = "done"
	briefArchived = "archived"

	// showToStaff marks a section meant to be held up to another person: the
	// page offers it full screen, in large type.
	showToStaff = "show_to_staff"

	maxAttachment = 25 << 20
)

// BriefSection is one headed part of a brief, in Markdown.
type BriefSection struct {
	Heading     string `json:"heading"`
	BodyMD      string `json:"body_md"`
	DisplayMode string `json:"display_mode,omitempty"`
}

// CheckItem is one thing for the user to do and tick.
type CheckItem struct {
	ID     string    `json:"id"`
	Text   string    `json:"text"`
	Done   bool      `json:"done"`
	DoneAt time.Time `json:"done_at,omitzero"`
	// saidDone is set when the JSON it was read from had a done field, so
	// that a rewritten list does not untick what the user ticked.
	saidDone bool
}

// UnmarshalJSON also takes a bare string, which agents often send for a list.
func (c *CheckItem) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*c = CheckItem{Text: s}
		return nil
	}
	type plain CheckItem
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, (*plain)(c)); err != nil {
		return err
	}
	_ = json.Unmarshal(b, &raw)
	_, c.saidDone = raw["done"]
	return nil
}

// AttachmentRef is an attached file, as a brief lists it.
type AttachmentRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Mime string `json:"mime"`
	Size int64  `json:"size"`
	URL  string `json:"url,omitempty"` // filled in when sent, never stored
}

// UnmarshalJSON also takes a bare id.
func (a *AttachmentRef) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*a = AttachmentRef{ID: s}
		return nil
	}
	type plain AttachmentRef
	return json.Unmarshal(b, (*plain)(a))
}

// LinkedTask points at the task this brief belongs to, in a task manager.
type LinkedTask struct {
	App string `json:"app"`
	Ref string `json:"ref"`
}

// Waiting says a brief is held up by somebody else: who, since which day, and
// after how many days without a word it is time to ask again.
type Waiting struct {
	On         string `json:"on"`
	Since      string `json:"since,omitempty"`          // YYYY-MM-DD
	FollowUp   int    `json:"follow_up_days,omitempty"` // ask again after this many days
	FollowedUp string `json:"followed_up,omitempty"`    // the day it was last asked again
	// Worked out each time the brief is read, never stored.
	Days int  `json:"waited_days,omitempty"`
	Due  bool `json:"follow_up_due,omitempty"`
}

func daysFrom(date string, now time.Time) int {
	t, err := time.ParseInLocation(dateFmt, date, now.Location())
	if err != nil {
		return 0
	}
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	return int(today.Sub(t).Hours()/24 + 0.5)
}

// reckon fills in how long it has been, and whether it is time to ask again:
// that counts from the day it was last asked.
func (w *Waiting) reckon(now time.Time) {
	w.Days = max(daysFrom(w.Since, now), 0)
	w.Due = w.FollowUp > 0 && daysFrom(max(w.Since, w.FollowedUp), now) >= w.FollowUp
}

// cleanWaiting is what a brief waits on after a change. Given nothing, it
// waits on nothing. Given the same name, or none, the wait it had goes on
// with what was said about it; another name starts a new one today.
func cleanWaiting(in Waiting, old *Waiting, now time.Time) (*Waiting, error) {
	example := `"waiting": {"on": "the shop, for the refund", "follow_up_days": 5}`
	on := strings.Join(strings.Fields(in.On), " ")
	if on == "" && in.Since == "" && in.FollowUp == 0 && in.FollowedUp == "" {
		return nil, nil
	}
	w := Waiting{FollowUp: 7}
	if old != nil && (on == "" || on == old.On) {
		w = *old
	}
	if on != "" {
		w.On = on
	}
	if w.On == "" || len([]rune(w.On)) > 120 {
		return nil, usageErr(example, "say who or what the brief waits on, in at most 120 characters.")
	}
	today := now.Format(dateFmt)
	for _, d := range []struct {
		given string
		to    *string
	}{{in.Since, &w.Since}, {in.FollowedUp, &w.FollowedUp}} {
		if d.given == "" {
			continue
		}
		date, err := parseDate(d.given)
		if err != nil {
			return nil, err
		}
		if date > today {
			return nil, usageErr("", "%s has not begun yet.", date)
		}
		*d.to = date
	}
	if w.Since == "" {
		w.Since = today
	}
	// Asked again before the wait began: that was another wait.
	if w.FollowedUp != "" && w.FollowedUp < w.Since {
		if in.FollowedUp != "" {
			return nil, usageErr("", "followed_up (%s) is before since (%s).", w.FollowedUp, w.Since)
		}
		w.FollowedUp = ""
	}
	if in.FollowUp != 0 {
		w.FollowUp = in.FollowUp
	}
	if w.FollowUp < 1 || w.FollowUp > 365 {
		return nil, usageErr(example, "follow_up_days is between 1 and 365.")
	}
	w.reckon(now)
	return &w, nil
}

// stored is the brief without what is worked out each time it is read.
func (b Brief) stored() Brief {
	if b.Waiting != nil {
		w := *b.Waiting
		w.Days, w.Due = 0, false
		b.Waiting = &w
	}
	b.OnHome = b.Pinned
	return b
}

// Brief is one brief as stored and as sent.
type Brief struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Status string `json:"status"`
	// Pinned puts a long-lived brief on the home page. Until 0.1.26 every
	// brief was pinned unless somebody said otherwise, so the mark on those
	// says nothing: what counts is OnHome, which only a version that means
	// it writes. Pinned is read from it and written beside it (stored).
	Pinned      bool            `json:"pinned"`
	OnHome      bool            `json:"on_home,omitempty"`
	DateRange   []string        `json:"date_range,omitempty"`
	Tags        []string        `json:"tags,omitempty"`
	Project     string          `json:"project,omitempty"`
	SourceAgent string          `json:"source_agent,omitempty"`
	Sections    []BriefSection  `json:"sections"`
	Checklist   []CheckItem     `json:"checklist"`
	Attachments []AttachmentRef `json:"attachments"`
	Deadline    time.Time       `json:"deadline,omitzero"`
	LinkedTask  *LinkedTask     `json:"linked_task,omitempty"`
	// Waiting is set while the next move is somebody else's.
	Waiting *Waiting  `json:"waiting,omitempty"`
	Created time.Time `json:"created_at"`
	Updated time.Time `json:"updated_at"`
	// Closed is when it was finished or put away: the day it then belongs to.
	Closed time.Time `json:"closed_at,omitzero"`
	// Deleted is when the user threw it away. It is then in the trash, out
	// of every list, until it is brought back or its time there runs out.
	Deleted time.Time `json:"deleted_at,omitzero"`
	// Standing is for what is kept for the long run and is never "in
	// progress": goals for a year, a bucket list, a reference. It is listed
	// apart, not counted as in progress, and no deadline chases it.
	Standing bool `json:"standing,omitempty"`
	// Kind is the one of the user's kinds it is sorted into, by name
	// (kinds.go). A brief of a kind is standing when the kind is kept, and
	// not otherwise: Standing then follows the kind, whatever was stored.
	Kind string `json:"kind,omitempty"`
	// Area is the side of the user's life it belongs to: work, life, or
	// neither said (see sides.go).
	Area string `json:"area,omitempty"`
	// Cover is the id of one of its pictures, shown large at the top and
	// small in lists: for what is read more than acted on.
	Cover   string `json:"cover,omitempty"`
	Version int    `json:"version"`
	URL     string `json:"url,omitempty"` // filled in when sent, never stored
}

// BriefInput creates a brief or changes one. A field left out is not touched.
type BriefInput struct {
	Title       *string          `json:"title"`
	Sections    *[]BriefSection  `json:"sections"`
	Checklist   *[]CheckItem     `json:"checklist"`
	Attachments *[]AttachmentRef `json:"attachments"`
	Tags        *[]string        `json:"tags"`
	DateRange   *[]string        `json:"date_range"`
	Deadline    *string          `json:"deadline"`
	Project     *string          `json:"project"`
	Pinned      *bool            `json:"pinned"`
	Standing    *bool            `json:"standing"`
	Kind        *string          `json:"kind"`
	Area        *string          `json:"area"`
	Cover       *string          `json:"cover"`
	Status      *string          `json:"status"`
	LinkedTask  *LinkedTask      `json:"linked_task"`
	Waiting     *Waiting         `json:"waiting"`
	SourceAgent *string          `json:"source_agent"`

	// Added to what is there, where the fields above replace it.
	AddSections    []BriefSection  `json:"add_sections"`
	AddChecklist   []CheckItem     `json:"add_checklist"`
	AddAttachments []AttachmentRef `json:"add_attachments"`
	// MarkSteps moves steps of the brief's timelines along: the mark in
	// front of each is rewritten, and no other text (timeline.go).
	MarkSteps []StepMark `json:"mark_steps"`

	// IfVersion refuses the change when the brief has moved on since the
	// caller read it. IdempotencyKey makes a repeated create return the
	// brief the first one made.
	IfVersion      int    `json:"if_version"`
	IdempotencyKey string `json:"idempotency_key"`
}

// BriefSummary is a brief as lists show it.
type BriefSummary struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Status      string    `json:"status"`
	Pinned      bool      `json:"pinned"`
	Tags        []string  `json:"tags,omitempty"`
	DateRange   []string  `json:"date_range,omitempty"`
	SourceAgent string    `json:"source_agent,omitempty"`
	Deadline    time.Time `json:"deadline,omitzero"`
	Created     time.Time `json:"created_at"`
	Updated     time.Time `json:"updated_at"`
	Closed      time.Time `json:"closed_at,omitzero"`
	Deleted     time.Time `json:"deleted_at,omitzero"`
	Done        int       `json:"checklist_done"`
	Total       int       `json:"checklist_total"`
	Files       int       `json:"attachments"`
	// Loose are the files on their own: neither placed in the text nor the
	// cover. Only these are something more to open.
	Loose    int      `json:"loose_attachments"`
	Standing bool     `json:"standing,omitempty"`
	Kind     string   `json:"kind,omitempty"`
	Area     string   `json:"area,omitempty"`
	Cover    string   `json:"cover,omitempty"`
	Project  string   `json:"project,omitempty"`
	Waiting  *Waiting `json:"waiting,omitempty"`
	// What its ledgers still have open: how many lines, and what they come
	// to in each unit.
	OpenLines   int      `json:"open_lines,omitempty"`
	OpenAmounts []string `json:"open_amounts,omitempty"`
	URL         string   `json:"url,omitempty"`
}

func (b Brief) summary() BriefSummary {
	s := BriefSummary{ID: b.ID, Title: b.Title, Status: b.Status, Pinned: b.Pinned, Tags: b.Tags, DateRange: b.DateRange,
		SourceAgent: b.SourceAgent, Deadline: b.Deadline, Created: b.Created, Updated: b.Updated, Closed: b.Closed, Deleted: b.Deleted,
		Total: len(b.Checklist), Files: len(b.Attachments), Standing: b.Standing, Kind: b.Kind, Area: b.Area, Cover: b.Cover, Project: b.Project, Waiting: b.Waiting, URL: b.URL}
	s.OpenLines, s.OpenAmounts = briefOpen(b)
	placed := placedFiles(b.Sections)
	for _, a := range b.Attachments {
		if a.ID != b.Cover && !contains(placed, a.ID) {
			s.Loose++
		}
	}
	for _, c := range b.Checklist {
		if c.Done {
			s.Done++
		}
	}
	return s
}

var (
	briefIDRe = regexp.MustCompile(`^brief_[0-9a-f]{12}$`)
	attIDRe   = regexp.MustCompile(`^att_[0-9a-f]{12}$`)
	// A line of its own, ![caption](att_…), places a file in a section's
	// text. The page reads the same line (see placed in web/index.html).
	placedRe = regexp.MustCompile(`(?m)^[ \t]*!\[[^\]\n]*\]\((att_[0-9a-f]+)\)[ \t]*$`)
)

// placedFiles are the ids of the files a brief's sections place in their
// text, in the order they come.
func placedFiles(sections []BriefSection) []string {
	var ids []string
	for _, s := range sections {
		for _, m := range placedRe.FindAllStringSubmatch(s.BodyMD, -1) {
			if !contains(ids, m[1]) {
				ids = append(ids, m[1])
			}
		}
	}
	return ids
}

func (b Brief) file(id string) (AttachmentRef, bool) {
	for _, a := range b.Attachments {
		if a.ID == id {
			return a, true
		}
	}
	return AttachmentRef{}, false
}

func briefsDir() string           { return filepath.Join(homeDir(), "briefs") }
func briefDir(id string) string   { return filepath.Join(briefsDir(), id) }
func briefPath(id string) string  { return filepath.Join(briefDir(id), "brief.json") }
func attachDir(id string) string  { return filepath.Join(homeDir(), "attachments", id) }
func attachData(id string) string { return filepath.Join(attachDir(id), "data") }

func readJSONFile(path string, v any) bool {
	raw, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(raw, v) == nil
}

func noBrief(id string) error {
	// An agent that filed it should hear that the user threw it away, and not
	// file it again.
	if briefIDRe.MatchString(id) && fileExists(filepath.Join(trashedDir(id), "brief.json")) {
		return &CLIError{Msg: fmt.Sprintf("the user deleted brief %q.", id), Hint: "do not file it again unless they ask; they can bring it back on the page, under Briefs, for " + fmt.Sprint(trashDays) + " days",
			Code: exitFailure, HTTP: http.StatusGone}
	}
	return &CLIError{Msg: fmt.Sprintf("there is no brief %q.", id), Hint: "list them: `daybook brief list --status all`, or the list_briefs tool", Code: exitFailure, HTTP: http.StatusNotFound}
}

func readBrief(id string) (Brief, error) { return readBriefIn(id, loadKinds()) }

// readBriefIn reads a brief against the kinds as they are now: a list reads
// them once for all its briefs.
func readBriefIn(id string, kinds []BriefKind) (Brief, error) {
	var b Brief
	if !briefIDRe.MatchString(id) || !readJSONFile(briefPath(id), &b) {
		return b, noBrief(id)
	}
	b.Pinned, b.OnHome = b.OnHome, false
	// A kind that is no longer on the list is no kind.
	if k, ok := findKind(kinds, b.Kind); ok {
		b.Kind, b.Standing = k.Name, k.Keep
	} else {
		b.Kind = ""
	}
	if b.Sections == nil {
		b.Sections = []BriefSection{}
	}
	if b.Checklist == nil {
		b.Checklist = []CheckItem{}
	}
	if b.Attachments == nil {
		b.Attachments = []AttachmentRef{}
	}
	if b.Waiting != nil {
		b.Waiting.reckon(time.Now())
	}
	return b, nil
}

// listBriefs returns the briefs of one status, or all of them: the ones in
// progress first (those kept on the home page, then the nearest deadline),
// then the rest by when they were put away, newest first.
func listBriefs(status string) []Brief {
	entries, _ := os.ReadDir(briefsDir())
	out := []Brief{}
	kinds := loadKinds()
	for _, e := range entries {
		b, err := readBriefIn(e.Name(), kinds)
		if err != nil || (status != "" && status != "all" && b.Status != status) {
			continue
		}
		out = append(out, b)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Status == briefActive) != (b.Status == briefActive) {
			return a.Status == briefActive
		}
		if a.Status != briefActive {
			return a.Closed.After(b.Closed)
		}
		if a.Standing != b.Standing {
			return !a.Standing
		}
		if a.Pinned != b.Pinned {
			return a.Pinned
		}
		if a.Deadline.IsZero() != b.Deadline.IsZero() {
			return !a.Deadline.IsZero()
		}
		if !a.Deadline.Equal(b.Deadline) {
			return a.Deadline.Before(b.Deadline)
		}
		return a.Updated.After(b.Updated)
	})
	return out
}

// briefCounts says how many briefs there are, and how many are in progress.
func briefCounts() map[string]int {
	return briefCountsOn("")
}

// briefCountsOn counts for a caller held to one side. What is kept for the
// long run is not in progress.
func briefCountsOn(area string) map[string]int {
	n := map[string]int{"active": 0, "total": 0, "standing": 0}
	for _, b := range listBriefs("all") {
		if area != "" && b.Area != area {
			continue
		}
		n["total"]++
		switch {
		case b.Status == briefActive && b.Standing:
			n["standing"]++
		case b.Status == briefActive:
			n["active"]++
		}
	}
	return n
}

// parseWhen reads a deadline: RFC 3339, a local date and time, or a date,
// which means the end of that day.
func parseWhen(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, nil
		}
	}
	if t, err := time.ParseInLocation(dateFmt, s, time.Local); err == nil {
		return t.Add(24*time.Hour - time.Second), nil
	}
	return time.Time{}, usageErr("use 2027-01-03, or 2027-01-03T18:00:00-08:00", "%q is not a date or a time.", s)
}

func cleanSections(in []BriefSection) ([]BriefSection, error) {
	out := []BriefSection{}
	for _, s := range in {
		s.Heading, s.BodyMD = strings.TrimSpace(s.Heading), strings.TrimRight(s.BodyMD, " \n\t")
		if s.Heading == "" && strings.TrimSpace(s.BodyMD) == "" {
			continue
		}
		if s.DisplayMode != "" && s.DisplayMode != showToStaff {
			return nil, usageErr("leave display_mode out, or set it to "+showToStaff, "there is no display_mode %q.", s.DisplayMode)
		}
		if len([]rune(s.Heading)) > 200 || len(s.BodyMD) > 200_000 {
			return nil, usageErr("", "a section's heading is at most 200 characters and its body 200,000 bytes.")
		}
		// A ledger that cannot be added up is refused here, where the writer
		// can be told which line it is.
		if _, err := parseLedgers(s.BodyMD); err != nil {
			if ce, ok := err.(*CLIError); ok && s.Heading != "" {
				ce.Msg = "in the section " + strconv.Quote(cut(s.Heading, 60)) + ": " + ce.Msg
			}
			return nil, err
		}
		out = append(out, s)
	}
	if len(out) > 60 {
		return nil, usageErr("", "a brief holds at most 60 sections.")
	}
	return out, nil
}

// cleanChecklist gives every item an id and keeps the ticks of items that
// were there before, unless the new list says otherwise.
func cleanChecklist(in, old []CheckItem) ([]CheckItem, error) {
	was := map[string]CheckItem{}
	used := map[string]bool{}
	for _, c := range old {
		was[c.ID] = c
	}
	out := []CheckItem{}
	for _, c := range in {
		c.ID, c.Text = strings.TrimSpace(c.ID), strings.Join(strings.Fields(c.Text), " ")
		if c.Text == "" {
			continue
		}
		if len([]rune(c.Text)) > 500 || len(c.ID) > 40 {
			return nil, usageErr("put the detail in a section", "a checklist item is one line of at most 500 characters.")
		}
		if used[c.ID] {
			return nil, usageErr("", "two checklist items have the id %q.", c.ID)
		}
		if c.ID != "" {
			used[c.ID] = true
		}
		out = append(out, c)
	}
	if len(out) > 200 {
		return nil, usageErr("", "a checklist holds at most 200 items.")
	}
	n := 1
	for i := range out {
		c := &out[i]
		if c.ID == "" {
			for used[fmt.Sprintf("c%d", n)] || was[fmt.Sprintf("c%d", n)].ID != "" {
				n++
			}
			c.ID = fmt.Sprintf("c%d", n)
			used[c.ID] = true
		}
		if prev, ok := was[c.ID]; ok && !c.saidDone {
			c.Done = prev.Done
		}
		if prev := was[c.ID]; c.Done && prev.Done {
			c.DoneAt = prev.DoneAt
		} else if c.Done && c.DoneAt.IsZero() {
			c.DoneAt = time.Now()
		} else if !c.Done {
			c.DoneAt = time.Time{}
		}
	}
	return out, nil
}

// resolveAttachments turns the ids a caller named into what is stored about
// each file. An id nobody uploaded is an error.
func resolveAttachments(in []AttachmentRef) ([]AttachmentRef, error) {
	out := []AttachmentRef{}
	seen := map[string]bool{}
	for _, a := range in {
		if seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		m, ok := attachmentMeta(a.ID)
		if !ok {
			return nil, usageErr("upload the file first; the upload returns its id", "there is no attachment %q.", a.ID)
		}
		// A brief can be handed to an agent or shared by a link; the journal
		// is neither, and its files do not leave it this way.
		if m.Use == useJournal {
			return nil, usageErr("upload it again for the brief", "%q belongs to the journal and cannot go into a brief.", a.ID)
		}
		out = append(out, m.ref())
	}
	return out, nil
}

func cleanTags(in []string) ([]string, error) {
	var out []string
	for _, t := range in {
		// One spelling per tag, so that "Returns" and "#returns" are the same.
		// "#travel#" is how some sites write a topic; the marks are not part of it.
		t = strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(t), "#＃")))
		if t == "" || contains(out, t) {
			continue
		}
		if len([]rune(t)) > 40 {
			return nil, usageErr("", "a tag is at most 40 characters.")
		}
		out = append(out, t)
	}
	if len(out) > 20 {
		return nil, usageErr("", "at most 20 tags.")
	}
	return out, nil
}

func cleanDateRange(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	if len(in) == 1 {
		in = []string{in[0], in[0]}
	}
	if len(in) != 2 {
		return nil, usageErr(`"date_range": ["2026-12-24", "2026-12-29"]`, "date_range is a first and a last day.")
	}
	for _, d := range in {
		if _, err := time.Parse(dateFmt, d); err != nil {
			return nil, usageErr(`"date_range": ["2026-12-24", "2026-12-29"]`, "%q is not a date (YYYY-MM-DD).", d)
		}
	}
	if in[0] > in[1] {
		return nil, usageErr("", "date_range ends (%s) before it starts (%s).", in[1], in[0])
	}
	return []string{in[0], in[1]}, nil
}

// apply puts the given fields into the brief and says what changed.
func (b *Brief) apply(in BriefInput) (changed []string, err error) {
	if in.Title != nil {
		t := strings.Join(strings.Fields(*in.Title), " ")
		if t == "" || len([]rune(t)) > 200 {
			return nil, usageErr("", "a brief needs a title of at most 200 characters.")
		}
		if t != b.Title {
			b.Title, changed = t, append(changed, "title")
		}
	}
	if in.Sections != nil || len(in.AddSections) > 0 {
		list := b.Sections
		if in.Sections != nil {
			list = *in.Sections
		}
		if b.Sections, err = cleanSections(append(append([]BriefSection{}, list...), in.AddSections...)); err != nil {
			return nil, err
		}
		changed = append(changed, "sections")
	}
	if len(in.MarkSteps) > 0 {
		marked, said, err := markSteps(b.Sections, in.MarkSteps)
		if err != nil {
			return nil, err
		}
		if len(said) > 0 {
			b.Sections, changed = marked, append(changed, stepsChanged+strings.Join(said, "; "))
		}
	}
	if in.Checklist != nil || len(in.AddChecklist) > 0 {
		list := b.Checklist
		if in.Checklist != nil {
			list = *in.Checklist
		} else {
			// Items that stay are as they are, ticks included.
			for i := range list {
				list[i].saidDone = true
			}
		}
		if b.Checklist, err = cleanChecklist(append(append([]CheckItem{}, list...), in.AddChecklist...), b.Checklist); err != nil {
			return nil, err
		}
		changed = append(changed, "checklist")
	}
	if in.Attachments != nil || len(in.AddAttachments) > 0 {
		list := b.Attachments
		if in.Attachments != nil {
			list = *in.Attachments
		}
		if b.Attachments, err = resolveAttachments(append(append([]AttachmentRef{}, list...), in.AddAttachments...)); err != nil {
			return nil, err
		}
		changed = append(changed, "attachments")
	}
	if in.Tags != nil {
		if b.Tags, err = cleanTags(*in.Tags); err != nil {
			return nil, err
		}
		changed = append(changed, "tags")
	}
	if in.DateRange != nil {
		if b.DateRange, err = cleanDateRange(*in.DateRange); err != nil {
			return nil, err
		}
		changed = append(changed, "date_range")
	}
	if in.Deadline != nil {
		b.Deadline = time.Time{}
		if strings.TrimSpace(*in.Deadline) != "" {
			if b.Deadline, err = parseWhen(*in.Deadline); err != nil {
				return nil, err
			}
		}
		changed = append(changed, "deadline")
	}
	if in.Project != nil {
		b.Project, changed = strings.TrimSpace(*in.Project), append(changed, "project")
	}
	if in.SourceAgent != nil {
		b.SourceAgent = cut(strings.TrimSpace(*in.SourceAgent), 60)
	}
	if in.LinkedTask != nil {
		b.LinkedTask = in.LinkedTask
		if in.LinkedTask.App == "" && in.LinkedTask.Ref == "" {
			b.LinkedTask = nil
		}
		changed = append(changed, "linked_task")
	}
	if in.Waiting != nil {
		if b.Waiting, err = cleanWaiting(*in.Waiting, b.Waiting, time.Now()); err != nil {
			return nil, err
		}
		changed = append(changed, "waiting")
	}
	if in.Pinned != nil && *in.Pinned != b.Pinned {
		b.Pinned, changed = *in.Pinned, append(changed, "pinned")
	}
	if in.Kind != nil {
		kind, err := cleanKind(*in.Kind)
		if err != nil {
			return nil, err
		}
		if kind != b.Kind {
			b.Kind, changed = kind, append(changed, "kind")
			if k, ok := findKind(loadKinds(), kind); ok {
				b.Standing = k.Keep
			}
		}
	}
	// Whether a sorted brief is kept is its kind's to say.
	if in.Standing != nil && *in.Standing != b.Standing && b.Kind == "" {
		b.Standing, changed = *in.Standing, append(changed, "standing")
	}
	if in.Area != nil {
		area, err := cleanArea(*in.Area)
		if err != nil {
			return nil, err
		}
		if area != b.Area {
			b.Area, changed = area, append(changed, "area")
		}
	}
	if in.Status != nil && *in.Status != b.Status {
		if err := b.setStatus(*in.Status); err != nil {
			return nil, err
		}
		changed = append(changed, "status")
	}
	// A file placed in the text is one of the brief's files, listed or not:
	// whoever writes "![…](att_…)" need not also say it under attachments.
	// One that does not exist is refused here, where the writer can be told.
	var placed []AttachmentRef
	for _, id := range placedFiles(b.Sections) {
		if _, ok := b.file(id); !ok {
			placed = append(placed, AttachmentRef{ID: id})
		}
	}
	if len(placed) > 0 {
		more, err := resolveAttachments(placed)
		if err != nil {
			return nil, usageErr("upload the file first (upload_attachment, or `daybook brief attach`), and place it with the id that returns",
				"a section places a file that cannot be used: %s", err.Error())
		}
		b.Attachments = append(b.Attachments, more...)
		if !contains(changed, "attachments") {
			changed = append(changed, "attachments")
		}
	}
	if in.Cover != nil {
		id := strings.TrimSpace(*in.Cover)
		if id != "" {
			if _, ok := b.file(id); !ok {
				more, err := resolveAttachments([]AttachmentRef{{ID: id}})
				if err != nil {
					return nil, err
				}
				b.Attachments = append(b.Attachments, more...)
			}
			if a, _ := b.file(id); !strings.HasPrefix(a.Mime, "image/") {
				return nil, usageErr("name a picture among its files, or leave cover out", "the cover has to be a picture, and %s is %s.", a.Name, a.Mime)
			}
		}
		if id != b.Cover {
			b.Cover, changed = id, append(changed, "cover")
		}
	}
	// A cover goes with its file.
	if _, ok := b.file(b.Cover); b.Cover != "" && !ok {
		b.Cover = ""
	}
	return changed, nil
}

func (b *Brief) setStatus(status string) error {
	switch status {
	case briefActive:
		b.Closed = time.Time{}
	case briefDone, briefArchived:
		if b.Closed.IsZero() {
			b.Closed = time.Now()
		}
		b.Waiting = nil // put away, it waits on nobody
	default:
		return usageErr("", "a brief is active, done or archived, not %q.", status)
	}
	b.Status = status
	return nil
}

// saveBrief writes a brief and logs the change. The hub lock must be held.
// Given the brief as it was, that is kept as a version first.
func saveBrief(b Brief, old *Brief, by, action, detail string) (Brief, error) {
	c := Change{Time: time.Now(), By: by, Action: action, Detail: detail}
	if old != nil {
		raw, _ := json.MarshalIndent(old.stored(), "", "  ")
		c.Version = c.Time.Format("20060102-150405.000") + ".json"
		for i := 2; fileExists(filepath.Join(briefDir(b.ID), "versions", c.Version)); i++ {
			c.Version = fmt.Sprintf("%s-%d.json", c.Time.Format("20060102-150405.000"), i)
		}
		if err := writeFile(filepath.Join(briefDir(b.ID), "versions", c.Version), append(raw, '\n')); err != nil {
			return b, err
		}
	}
	b.Version++
	b.Updated = c.Time
	b.URL = ""
	for i := range b.Attachments {
		b.Attachments[i].URL = ""
	}
	if err := writeJSON(briefPath(b.ID), b.stored()); err != nil {
		return b, err
	}
	if err := appendJSONL(filepath.Join(briefDir(b.ID), "log.jsonl"), c); err != nil {
		return b, err
	}
	// The page's own changes are in the brief's log; what a token did is also
	// in the one place that lists every agent.
	if strings.HasPrefix(by, agentPrefix) {
		audit(by, "brief."+action, b.ID, strings.TrimSuffix(cut(b.Title, 80)+": "+detail, ": "))
	}
	return b, nil
}

// createBrief files a new brief. A key seen before returns the brief that
// call made, and false.
func createBrief(in BriefInput, by string) (Brief, bool, error) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return Brief{}, false, err
	}
	defer release()
	if id, ok := idemLookup("brief", by, in.IdempotencyKey); ok {
		b, err := readBrief(id)
		if err == nil {
			return b, false, nil
		}
		// The same request again, for a brief the user has thrown away since.
		if fileExists(filepath.Join(trashedDir(id), "brief.json")) {
			return Brief{}, false, err
		}
	}
	if in.Title == nil {
		return Brief{}, false, usageErr("", "a brief needs a title.")
	}
	now := time.Now()
	b := Brief{ID: "brief_" + newID(), Status: briefActive, Created: now,
		Sections: []BriefSection{}, Checklist: []CheckItem{}, Attachments: []AttachmentRef{}}
	// The holder of a token is the author unless it names another.
	if strings.HasPrefix(by, agentPrefix) {
		b.SourceAgent = strings.TrimPrefix(by, agentPrefix)
	}
	if _, err := b.apply(in); err != nil {
		return Brief{}, false, err
	}
	if len(b.Sections) == 0 && len(b.Checklist) == 0 && len(b.Attachments) == 0 {
		return Brief{}, false, usageErr("give it sections, a checklist or attachments", "the brief is empty.")
	}
	b, err = saveBrief(b, nil, by, "created", "")
	if err != nil {
		return Brief{}, false, err
	}
	idemRemember("brief", by, in.IdempotencyKey, b.ID)
	return b, true, nil
}

// updateBrief changes a brief. The text it had is kept as a version.
func updateBrief(id string, in BriefInput, by string) (Brief, error) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return Brief{}, err
	}
	defer release()
	b, err := readBrief(id)
	if err != nil {
		return b, err
	}
	if in.IfVersion != 0 && in.IfVersion != b.Version {
		return b, &CLIError{Msg: fmt.Sprintf("the brief changed since version %d was read; it is at version %d.", in.IfVersion, b.Version),
			Hint: "read it again and apply the change to what it says now", Code: exitFailure, HTTP: http.StatusConflict}
	}
	old := b
	old.Sections, old.Checklist, old.Attachments = append([]BriefSection{}, b.Sections...), append([]CheckItem{}, b.Checklist...), append([]AttachmentRef{}, b.Attachments...)
	changed, err := b.apply(in)
	if err != nil {
		return b, err
	}
	if len(changed) == 0 {
		return b, nil
	}
	action := "updated"
	if len(changed) == 1 && changed[0] == "status" {
		action = map[string]string{briefActive: "reopened", briefDone: "done", briefArchived: "archived"}[b.Status]
	}
	// Where it is filed is not its text: only a change to the text is worth
	// a version. A step moved along is a tick, like one on the checklist.
	var keep *Brief
	for _, c := range changed {
		if c != "status" && c != "pinned" && !strings.HasPrefix(c, stepsChanged) {
			keep = &old
		}
	}
	return saveBrief(b, keep, by, action, strings.Join(changed, ", "))
}

// stepsChanged opens the word on a change that marked steps of a timeline.
const stepsChanged = "steps: "

// checkItem ticks or unticks one item, named by its id, its place in the
// list (1 is the first) or its exact text.
func checkItem(id, item string, done bool, by string) (Brief, error) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return Brief{}, err
	}
	defer release()
	b, err := readBrief(id)
	if err != nil {
		return b, err
	}
	at := -1
	for i, c := range b.Checklist {
		if c.ID == item {
			at = i
		}
	}
	if n, nerr := strconv.Atoi(item); at < 0 && nerr == nil && n >= 1 && n <= len(b.Checklist) {
		at = n - 1
	}
	for i, c := range b.Checklist {
		if at < 0 && c.Text == strings.TrimSpace(item) {
			at = i
		}
	}
	if at < 0 {
		var ids []string
		for _, c := range b.Checklist {
			ids = append(ids, c.ID)
		}
		return b, fail("its items are: "+strings.Join(ids, ", "), "the brief has no checklist item %q.", item)
	}
	c := &b.Checklist[at]
	if c.Done == done {
		return b, nil
	}
	c.Done, c.DoneAt = done, time.Time{}
	action := "unchecked"
	if done {
		c.DoneAt, action = time.Now(), "checked"
	}
	return saveBrief(b, nil, by, action, c.ID+" "+cut(c.Text, 80))
}

// briefsOn lists the briefs that belong to a day: those finished or put away
// on it, and those whose dates cover it.
func briefsOn(date string) []BriefSummary {
	out := []BriefSummary{}
	for _, b := range listBriefs("all") {
		closed := !b.Closed.IsZero() && b.Closed.In(time.Local).Format(dateFmt) == date
		covers := len(b.DateRange) == 2 && b.DateRange[0] <= date && date <= b.DateRange[1]
		if closed || covers {
			out = append(out, b.summary())
		}
	}
	return out
}

// BriefHit is a brief a search found.
type BriefHit struct {
	ID     string   `json:"id"`
	Title  string   `json:"title"`
	Status string   `json:"status"`
	Lines  []string `json:"lines"`
	Count  int      `json:"count"`
	URL    string   `json:"url,omitempty"`
}

// searchBriefs finds the briefs that contain every word of the query,
// whatever their status, with the lines that matched.
func searchBriefs(query string, limit int) []BriefHit { return searchBriefsOn("", query, limit) }

// searchBriefsOn searches for a caller held to one side: its briefs, in the
// words it is shown, so that no search finds what a link there leads to.
func searchBriefsOn(area, query string, limit int) []BriefHit {
	words := strings.Fields(strings.ToLower(query))
	hits := []BriefHit{}
	if len(words) == 0 {
		return hits
	}
	for _, b := range listBriefs("all") {
		if area != "" && b.Area != area {
			continue
		}
		lines := []string{b.Title, strings.Join(b.Tags, " ")}
		for _, s := range b.Sections {
			lines = append(lines, s.Heading)
			lines = append(lines, strings.Split(s.BodyMD, "\n")...)
		}
		for _, c := range b.Checklist {
			lines = append(lines, c.Text)
		}
		for _, a := range b.Attachments {
			lines = append(lines, a.Name)
		}
		if area != "" {
			for i := range lines {
				lines[i] = string(veil([]byte(lines[i]), area))
			}
		}
		lower := strings.ToLower(strings.Join(lines, "\n"))
		all := true
		for _, w := range words {
			all = all && strings.Contains(lower, w)
		}
		if !all {
			continue
		}
		h := BriefHit{ID: b.ID, Title: b.Title, Status: b.Status, Lines: []string{}}
		for i, line := range lines {
			l := strings.ToLower(line)
			for _, w := range words {
				if strings.Contains(l, w) {
					h.Count++
					if i > 0 && len(h.Lines) < 3 {
						h.Lines = append(h.Lines, cut(strings.TrimSpace(strings.TrimLeft(line, "#-* ")), 200))
					}
					break
				}
			}
		}
		hits = append(hits, h)
		if len(hits) >= limit {
			break
		}
	}
	return hits
}

// ---- idempotency ----

type idemEntry struct {
	ID   string    `json:"id"`
	Time time.Time `json:"t"`
}

func idemPath() string { return filepath.Join(homeDir(), "idempotency.json") }

// idemLookup returns what an earlier write with this key made. A key is its
// writer's own: two agents that happen to pick the same one do not get each
// other's work. The hub lock must be held.
func idemLookup(kind, by, key string) (string, bool) {
	if key == "" {
		return "", false
	}
	all := map[string]idemEntry{}
	readJSONFile(idemPath(), &all)
	e, ok := all[kind+":"+by+":"+key]
	return e.ID, ok
}

// idemRemember keeps a key for three months, long past any retry.
func idemRemember(kind, by, key, id string) {
	if key == "" {
		return
	}
	all := map[string]idemEntry{}
	readJSONFile(idemPath(), &all)
	cutoff := time.Now().AddDate(0, -3, 0)
	for k, e := range all {
		if e.Time.Before(cutoff) {
			delete(all, k)
		}
	}
	all[kind+":"+by+":"+key] = idemEntry{ID: id, Time: time.Now()}
	_ = writeJSON(idemPath(), all)
}

// ---- attachments ----

// AttachmentMeta is what is kept about an attached file.
type AttachmentMeta struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Mime    string    `json:"mime"`
	Size    int64     `json:"size"`
	SHA256  string    `json:"sha256"`
	Created time.Time `json:"created_at"`
	By      string    `json:"by"`
	// Use says whose a file is when it is no brief's: "note" for a day's
	// note, read with the days; "journal" for the private journal, read only
	// with the journal.
	Use string `json:"use,omitempty"`
	// Orphaned is when the hub first saw that no brief and no note shows the
	// file any more. It is removed orphanDays after that.
	Orphaned time.Time `json:"orphaned_at,omitzero"`
}

// markJournal files an attachment with a day's notes, unless a brief shows it.
func markJournal(id string) { markUse(id, "note") }

// markUse files an attachment with the notes or the journal, unless it is
// filed already or a brief shows it.
func markUse(id, use string) {
	m, ok := attachmentMeta(id)
	if !ok || m.Use != "" {
		return
	}
	for _, b := range listBriefs("") {
		for _, a := range b.Attachments {
			if a.ID == id {
				return
			}
		}
	}
	m.Use = use
	_ = writeJSON(filepath.Join(attachDir(id), "meta.json"), m)
}

func (m AttachmentMeta) ref() AttachmentRef {
	return AttachmentRef{ID: m.ID, Name: m.Name, Mime: m.Mime, Size: m.Size}
}

func attachmentMeta(id string) (AttachmentMeta, bool) {
	var m AttachmentMeta
	ok := attIDRe.MatchString(id) && readJSONFile(filepath.Join(attachDir(id), "meta.json"), &m)
	return m, ok
}

// cleanFileName keeps a file's own name, without any folder.
func cleanFileName(name string) string {
	name = strings.TrimSpace(filepath.Base(strings.ReplaceAll(name, "\\", "/")))
	if name == "" || name == "." || name == "/" {
		name = "file"
	}
	if r := []rune(name); len(r) > 120 {
		name = string(r[len(r)-120:])
	}
	return safeName(name)
}

// saveAttachment stores a file of at most maxAttachment bytes. The type is
// the one given, or else told from the name, or else from the bytes.
func saveAttachment(name, mimeType string, r io.Reader, by string) (AttachmentMeta, error) {
	return saveAttachmentUpTo(name, mimeType, r, by, maxAttachment)
}

// saveAttachmentUpTo is saveAttachment with a limit of the caller's: the
// journal takes a clip that a brief would not.
func saveAttachmentUpTo(name, mimeType string, r io.Reader, by string, maxAttachment int64) (AttachmentMeta, error) {
	m := AttachmentMeta{ID: "att_" + newID(), Name: cleanFileName(name), Created: time.Now(), By: by}
	if err := roomForFiles(loadConfig(), maxAttachment); err != nil {
		return m, err
	}
	if err := os.MkdirAll(attachDir(m.ID), 0o755); err != nil {
		return m, err
	}
	f, err := os.OpenFile(attachData(m.ID), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return m, err
	}
	sum := sha256.New()
	head := &headWriter{}
	n, err := io.Copy(io.MultiWriter(f, sum, head), io.LimitReader(r, maxAttachment+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxAttachment {
		err = &CLIError{Msg: fmt.Sprintf("the file is larger than %d MB.", maxAttachment>>20), Code: exitFailure, HTTP: http.StatusRequestEntityTooLarge}
	}
	if err == nil && n == 0 {
		err = usageErr("", "the file is empty.")
	}
	if err == nil {
		// Now that its size is known: does it still fit?
		err = roomForFiles(loadConfig(), 0)
	}
	if err != nil {
		_ = os.RemoveAll(attachDir(m.ID))
		return m, err
	}
	m.Size, m.SHA256 = n, hex.EncodeToString(sum.Sum(nil))
	mimeType, _, _ = mime.ParseMediaType(mimeType)
	if mimeType == "" || mimeType == "application/octet-stream" || mimeType == "application/x-www-form-urlencoded" {
		mimeType, _, _ = mime.ParseMediaType(mime.TypeByExtension(strings.ToLower(filepath.Ext(m.Name))))
	}
	if mimeType == "" {
		mimeType, _, _ = mime.ParseMediaType(http.DetectContentType(head.buf))
	}
	m.Mime = mimeType
	if err := writeJSON(filepath.Join(attachDir(m.ID), "meta.json"), m); err != nil {
		_ = os.RemoveAll(attachDir(m.ID))
		return m, err
	}
	if strings.HasPrefix(by, agentPrefix) {
		audit(by, "attachment.upload", m.ID, fmt.Sprintf("%s (%d bytes)", m.Name, m.Size))
	}
	return m, nil
}

// headWriter keeps the first bytes written to it, to tell a file's type.
type headWriter struct{ buf []byte }

func (h *headWriter) Write(p []byte) (int, error) {
	if room := 512 - len(h.buf); room > 0 {
		h.buf = append(h.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// attachTo saves a file and adds it to a brief, when one is named.
func attachTo(briefID, name, mimeType string, r io.Reader, by string) (AttachmentMeta, error) {
	if briefID != "" {
		if _, err := readBrief(briefID); err != nil {
			return AttachmentMeta{}, err
		}
	}
	m, err := saveAttachment(name, mimeType, r, by)
	if err != nil || briefID == "" {
		return m, err
	}
	_, err = updateBrief(briefID, BriefInput{AddAttachments: []AttachmentRef{{ID: m.ID}}}, by)
	return m, err
}

// opensInBrowser is true for the types shown in the browser instead of being
// downloaded: pictures that cannot carry a script, and PDF.
func opensInBrowser(mimeType string) bool {
	switch mimeType {
	case "image/png", "image/jpeg", "image/gif", "image/webp", "application/pdf":
		return true
	// Played by the page, never run by it.
	case "video/mp4", "video/quicktime", "video/webm", "audio/mpeg", "audio/mp4", "audio/x-m4a", "audio/aac", "audio/wav", "audio/x-wav", "audio/webm", "audio/ogg":
		return true
	}
	return false
}

// An upload ticket lets a file be sent by something that has no token: an
// agent asks for one over MCP and passes the address to whatever holds the
// bytes. It works once, for a quarter of an hour.
type uploadTicket struct {
	Name, Mime, Brief, By string
	Use                   string // useJournal: the file is the journal's, and may be a clip
	Expires               time.Time
}

var (
	ticketMu sync.Mutex
	tickets  = map[string]uploadTicket{}
)

func newUploadTicket(t uploadTicket) (string, time.Time) {
	raw := make([]byte, 20)
	_, _ = rand.Read(raw)
	id := hex.EncodeToString(raw)
	t.Expires = time.Now().Add(15 * time.Minute)
	ticketMu.Lock()
	defer ticketMu.Unlock()
	for k, old := range tickets {
		if time.Now().After(old.Expires) {
			delete(tickets, k)
		}
	}
	tickets[id] = t
	return id, t.Expires
}

func takeUploadTicket(id string) (uploadTicket, bool) {
	ticketMu.Lock()
	defer ticketMu.Unlock()
	t, ok := tickets[id]
	delete(tickets, id)
	return t, ok && time.Now().Before(t.Expires)
}

const uploadPrefix = "/api/upload/"

// serveUpload takes the file an upload ticket was made for. The ticket is
// the permission, so this is answered before the page's own checks.
func serveUpload(w http.ResponseWriter, r *http.Request) {
	t, ok := takeUploadTicket(strings.TrimPrefix(r.URL.Path, uploadPrefix))
	if !ok {
		sendJSON(w, http.StatusNotFound, map[string]any{"ok": false, "error": "this upload address was used already or has run out.", "hint": "ask for a new one"})
		return
	}
	mimeType := t.Mime
	if mimeType == "" {
		mimeType = r.Header.Get("Content-Type")
	}
	var m AttachmentMeta
	var err error
	if t.Use == useJournal {
		m, err = saveJournalFile(t.Name, mimeType, w, r, t.By)
	} else {
		m, err = attachTo(t.Brief, t.Name, mimeType, r.Body, t.By)
	}
	if err != nil {
		sendErr(w, err)
		return
	}
	sendJSON(w, 200, map[string]any{"ok": true, "attachment": m.ref()})
}

// ---- addresses ----

// linked fills in where a brief and its files are opened.
func (b Brief) linked(base string) Brief {
	b.URL = base + "/brief/" + b.ID
	b.Attachments = append([]AttachmentRef{}, b.Attachments...)
	for i := range b.Attachments {
		b.Attachments[i].URL = base + "/api/attachments/" + b.Attachments[i].ID
	}
	return b
}

// ---- routes ----

func briefRoutes(mux *hubMux) {
	mux.scoped("GET /api/briefs", "briefs:read", func(w http.ResponseWriter, r *http.Request) {
		status := r.URL.Query().Get("status")
		if status == "" {
			status = briefActive
		}
		base := requestBase(r, loadConfig())
		list := []BriefSummary{}
		side := sideOf(r)
		// One project's briefs, for its page: the counts stay those of all.
		project, kind := r.URL.Query().Get("project"), r.URL.Query().Get("kind")
		counts := map[string]int{briefActive: 0, briefDone: 0, briefArchived: 0, "deleted": len(listTrash())}
		if side != "" {
			counts["deleted"] = 0
		}
		for _, b := range listBriefs("all") {
			if side != "" && b.Area != side {
				continue
			}
			// What is kept for the long run is listed with the ones in
			// progress and counted apart.
			if b.Status == briefActive && b.Standing {
				counts["standing"]++
			} else {
				counts[b.Status]++
			}
			// "shown" is what the page of all briefs lists: the ones in
			// progress, and the finished ones of a kind that is kept.
			in := status == "all" || b.Status == status || status == "shown" && (b.Status == briefActive || b.Status == briefDone && b.Kind != "" && b.Standing)
			if in && (project == "" || b.Project == project) && (kind == "" || kindKey(kind) == kindKey(b.Kind)) {
				list = append(list, b.linked(base).summary())
			}
		}
		kinds, loose := kindInfos(side)
		sendJSON(w, 200, map[string]any{"briefs": list, "counts": counts, "kinds": kinds, "unsorted": loose})
	})

	mux.scoped("POST /api/briefs", "briefs:write", func(w http.ResponseWriter, r *http.Request) {
		var in BriefInput
		if err := readBody(r, &in); err != nil {
			sendErr(w, err)
			return
		}
		if k := r.Header.Get("Idempotency-Key"); k != "" && in.IdempotencyKey == "" {
			in.IdempotencyKey = k
		}
		// Filed by a caller held to one side, it is of that side.
		if side := sideOf(r); side != "" {
			in.Area = &side
		}
		b, created, err := createBrief(in, actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, briefAnswer(r, b, map[string]any{"ok": true, "created": created}))
	})

	mux.scoped("GET /api/briefs/{id}", "briefs:read", func(w http.ResponseWriter, r *http.Request) {
		b, err := readBrief(r.PathValue("id"))
		if err != nil {
			sendErr(w, err)
			return
		}
		log := readJSONL[Change](filepath.Join(briefDir(b.ID), "log.jsonl"))
		for i, j := 0, len(log)-1; i < j; i, j = i+1, j-1 {
			log[i], log[j] = log[j], log[i]
		}
		if log == nil {
			log = []Change{}
		}
		// The kinds come along: the page offers them beside the brief.
		kinds, loose := kindInfos(sideOf(r))
		res := briefAnswer(r, b, map[string]any{"log": log, "kinds": kinds, "unsorted": loose})
		if sums := briefLedgers(b); len(sums) > 0 {
			res["ledgers"] = sums
		}
		sendJSON(w, 200, res)
	})

	// Every file of a brief in one archive.
	mux.scoped("GET /api/briefs/{id}/files.zip", "briefs:read", func(w http.ResponseWriter, r *http.Request) {
		b, err := readBrief(r.PathValue("id"))
		if err != nil {
			sendErr(w, err)
			return
		}
		serveZip(w, b.Title, b.Attachments)
	})

	mux.scoped("PATCH /api/briefs/{id}", "briefs:write", func(w http.ResponseWriter, r *http.Request) {
		var in BriefInput
		if err := readBody(r, &in); err != nil {
			sendErr(w, err)
			return
		}
		if sideOf(r) != "" {
			in.Area = nil // the mark is not theirs to change
		}
		b, err := updateBrief(r.PathValue("id"), in, actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, briefAnswer(r, b, map[string]any{"ok": true}))
	})

	mux.scoped("POST /api/briefs/{id}/check", "briefs:write", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Item string `json:"item"`
			Done *bool  `json:"done"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		b, err := checkItem(r.PathValue("id"), body.Item, body.Done == nil || *body.Done, actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, briefAnswer(r, b, map[string]any{"ok": true}))
	})

	// Throwing a brief away and bringing it back are the page's alone: no
	// token reaches these, whatever its scopes.
	mux.HandleFunc("DELETE /api/briefs/{id}", func(w http.ResponseWriter, r *http.Request) {
		b, err := deleteBrief(r.PathValue("id"), byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "brief": b.summary(), "trash_days": trashDays})
	})
	mux.HandleFunc("GET /api/trash/briefs", func(w http.ResponseWriter, r *http.Request) {
		list := []BriefSummary{}
		for _, b := range listTrash() {
			list = append(list, b.summary())
		}
		sendJSON(w, 200, map[string]any{"briefs": list, "trash_days": trashDays})
	})
	mux.HandleFunc("POST /api/trash/briefs/{id}/restore", func(w http.ResponseWriter, r *http.Request) {
		b, err := restoreBrief(r.PathValue("id"), byYou)
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, briefAnswer(r, b, map[string]any{"ok": true}))
	})
	mux.HandleFunc("DELETE /api/trash/briefs/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := purgeBrief(r.PathValue("id"), byYou); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /api/storage", func(w http.ResponseWriter, r *http.Request) {
		sendJSON(w, 200, storageState(loadConfig()))
	})

	upload := func(w http.ResponseWriter, r *http.Request) {
		m, err := attachTo(r.PathValue("id"), r.URL.Query().Get("name"), r.Header.Get("Content-Type"), http.MaxBytesReader(w, r.Body, maxAttachment+1), actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		ref := m.ref()
		ref.URL = requestBase(r, loadConfig()) + "/api/attachments/" + m.ID
		sendJSON(w, 200, map[string]any{"ok": true, "attachment": ref})
	}
	// The body is the file itself; its name is in the address.
	mux.scoped("POST /api/attachments", "briefs:write", upload)
	mux.scoped("POST /api/briefs/{id}/attachments", "briefs:write", upload)

	// A photo for a note: the same store, filed with the journal.
	mux.scoped("POST /api/notes/files", "days:write", func(w http.ResponseWriter, r *http.Request) {
		m, err := saveAttachment(r.URL.Query().Get("name"), r.Header.Get("Content-Type"), http.MaxBytesReader(w, r.Body, maxAttachment+1), actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		markJournal(m.ID)
		ref := m.ref()
		ref.URL = requestBase(r, loadConfig()) + "/api/attachments/" + m.ID
		sendJSON(w, 200, map[string]any{"ok": true, "attachment": ref})
	})

	// Any token may ask, and so may a browser let in to read; what each gets
	// is decided below, by what the file belongs to.
	mux.shells["GET /api/attachments/{id}"] = true
	mux.scoped("GET /api/attachments/{id}", "", func(w http.ResponseWriter, r *http.Request) {
		m, ok := attachmentMeta(r.PathValue("id"))
		// A token, or a browser let in to read the briefs, gets what its
		// scopes cover: a brief's files with briefs, a note's with days.
		if tok, limited := tokenOf(r); ok && limited {
			need := "briefs:read"
			switch m.Use {
			case "note":
				need = "days:read"
			case useJournal:
				need = "journal:read"
			}
			ok = tok.can(need)
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		serveAttachment(w, r, m)
	})
}

// serveAttachment sends a stored file, whole or the range asked for.
func serveAttachment(w http.ResponseWriter, r *http.Request, m AttachmentMeta) {
	{
		f, err := os.Open(attachData(m.ID))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		// Anything that could run as a page on this address is downloaded, not
		// opened: an attachment comes from outside.
		disposition := "attachment"
		if opensInBrowser(m.Mime) && r.URL.Query().Get("download") == "" {
			disposition = "inline"
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": m.Name}))
		w.Header().Set("Content-Type", m.Mime)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if w.Header().Get("Cache-Control") == "" {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		}
		http.ServeContent(w, r, "", m.Created, f)
	}
}

// zipName is the name an archive of a brief's files is saved under.
func zipName(title string) string {
	name := strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\:*?"<>|`, r) {
			return ' '
		}
		return r
	}, title)
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > 80 {
		name = strings.TrimSpace(string(r[:80]))
	}
	if name == "" {
		name = "files"
	}
	return name + ".zip"
}

// writeZip puts files into one archive under their own names; a second file
// of the same name gets a number. They are stored, not compressed: what gets
// attached (PDFs, pictures, clips) is compressed already.
func writeZip(w io.Writer, files []AttachmentRef) error {
	z := zip.NewWriter(w)
	used := map[string]bool{}
	for _, a := range files {
		m, ok := attachmentMeta(a.ID)
		if !ok {
			continue
		}
		f, err := os.Open(attachData(m.ID))
		if err != nil {
			continue
		}
		name := cleanFileName(m.Name)
		ext := filepath.Ext(name)
		for i := 2; used[strings.ToLower(name)]; i++ {
			name = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(cleanFileName(m.Name), ext), i, ext)
		}
		used[strings.ToLower(name)] = true
		part, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: m.Created})
		if err == nil {
			_, err = io.Copy(part, f)
		}
		f.Close()
		if err != nil {
			return err
		}
	}
	return z.Close()
}

func serveZip(w http.ResponseWriter, title string, files []AttachmentRef) {
	if len(files) == 0 {
		sendErr(w, &CLIError{Msg: "there are no files to download.", Code: exitFailure, HTTP: http.StatusNotFound})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": zipName(title)}))
	w.Header().Set("Cache-Control", "private, no-store")
	_ = writeZip(w, files)
}

// ---- throwing away, and room for files ----
//
// Agents cannot delete. The user can: a brief goes to the trash, whole, with
// its versions and its log, and can be brought back for trashDays. A file
// that no brief and no note shows any more is kept for orphanDays, so that an
// upload made a moment before its brief is not swept from under it.

const (
	trashDays   = 30
	orphanDays  = 7
	minFreeDisk = 100 << 20 // what an upload must leave free on the disk
)

func trashDir() string            { return filepath.Join(homeDir(), "trash", "briefs") }
func trashedDir(id string) string { return filepath.Join(trashDir(), id) }

func readTrashed(id string) (Brief, bool) {
	var b Brief
	ok := briefIDRe.MatchString(id) && readJSONFile(filepath.Join(trashedDir(id), "brief.json"), &b)
	return b, ok
}

// listTrash returns the deleted briefs, the latest first.
func listTrash() []Brief {
	entries, _ := os.ReadDir(trashDir())
	out := []Brief{}
	for _, e := range entries {
		if b, ok := readTrashed(e.Name()); ok {
			out = append(out, b)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Deleted.After(out[j].Deleted) })
	return out
}

// deleteBrief moves a brief to the trash.
func deleteBrief(id, by string) (Brief, error) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return Brief{}, err
	}
	defer release()
	b, err := readBrief(id)
	if err != nil {
		return b, err
	}
	b.Deleted = time.Now()
	if err := writeJSON(briefPath(id), b.stored()); err != nil {
		return b, err
	}
	_ = appendJSONL(filepath.Join(briefDir(id), "log.jsonl"), Change{Time: b.Deleted, By: by, Action: "deleted"})
	if err := os.MkdirAll(trashDir(), 0o755); err != nil {
		return b, err
	}
	_ = os.RemoveAll(trashedDir(id))
	if err := os.Rename(briefDir(id), trashedDir(id)); err != nil {
		return b, err
	}
	audit(by, "brief.delete", id, cut(b.Title, 80))
	return b, nil
}

// restoreBrief brings a deleted brief back as it was.
func restoreBrief(id, by string) (Brief, error) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return Brief{}, err
	}
	defer release()
	b, ok := readTrashed(id)
	if !ok {
		return b, fail("`daybook brief list --status deleted` lists what can be brought back", "no brief %q is in the trash.", id)
	}
	b.Deleted = time.Time{}
	if err := writeJSON(filepath.Join(trashedDir(id), "brief.json"), b); err != nil {
		return b, err
	}
	_ = appendJSONL(filepath.Join(trashedDir(id), "log.jsonl"), Change{Time: time.Now(), By: by, Action: "restored"})
	if err := os.MkdirAll(briefsDir(), 0o755); err != nil {
		return b, err
	}
	if err := os.Rename(trashedDir(id), briefDir(id)); err != nil {
		return b, err
	}
	audit(by, "brief.restore", id, cut(b.Title, 80))
	return readBrief(id)
}

// purgeBrief removes a deleted brief for good, with the files only it showed.
func purgeBrief(id, by string) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	return purgeLocked(id, by)
}

func purgeLocked(id, by string) error {
	b, ok := readTrashed(id)
	if !ok {
		return fail("a brief is deleted first, and removed for good from the trash", "no brief %q is in the trash.", id)
	}
	if err := os.RemoveAll(trashedDir(id)); err != nil {
		return err
	}
	shown := shownFiles()
	for _, a := range b.Attachments {
		if !shown[a.ID] && attIDRe.MatchString(a.ID) {
			_ = os.RemoveAll(attachDir(a.ID))
		}
	}
	audit(by, "brief.purge", id, cut(b.Title, 80))
	return nil
}

// shownFiles are the files something still shows: a brief, a deleted brief
// that can come back, or a note.
func shownFiles() map[string]bool {
	shown := map[string]bool{}
	for _, list := range [][]Brief{listBriefs("all"), listTrash()} {
		for _, b := range list {
			for _, a := range b.Attachments {
				shown[a.ID] = true
			}
		}
	}
	for _, n := range readJSONL[Note](notesPath()) {
		for _, f := range n.Files {
			shown[f.ID] = true
		}
	}
	for id := range journalFileIDs() {
		shown[id] = true
	}
	return shown
}

// filesKept counts the stored files and their bytes.
func filesKept() (n int, bytes int64) {
	entries, _ := os.ReadDir(filepath.Join(homeDir(), "attachments"))
	for _, e := range entries {
		if st, err := os.Stat(attachData(e.Name())); err == nil {
			n++
			bytes += st.Size()
		}
	}
	return n, bytes
}

// diskFree is how many bytes can still be written where the data is kept.
func diskFree() (uint64, bool) {
	var st syscall.Statfs_t
	if syscall.Statfs(homeDir(), &st) != nil {
		return 0, false
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true
}

// roomForFiles refuses an upload of up to incoming more bytes when the files
// have reached attachments_max_mb, or when it would leave the disk too full
// for the hub to go on writing its reports and its log.
func roomForFiles(cfg Config, incoming int64) error {
	full := func(msg string) error {
		return &CLIError{Msg: msg, Hint: "only the user can make room: delete briefs that are no longer needed on the page (their files go with them), or raise attachments_max_mb",
			Code: exitFailure, HTTP: http.StatusInsufficientStorage}
	}
	if limit := int64(cfg.AttachmentsMaxMB) << 20; limit > 0 {
		if _, used := filesKept(); used >= limit || (incoming == 0 && used > limit) {
			return full(fmt.Sprintf("the hub's room for files is used up: %d MB of %d MB.", used>>20, cfg.AttachmentsMaxMB))
		}
	}
	if free, ok := diskFree(); ok && incoming > 0 && free < uint64(minFreeDisk+incoming) {
		return full(fmt.Sprintf("the hub's disk is nearly full: %d MB are free.", free>>20))
	}
	return nil
}

// sweepStorage removes for good what has been in the trash for trashDays and
// the files nothing has shown for orphanDays.
func sweepStorage(now time.Time) (briefs, files int) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return 0, 0
	}
	defer release()
	for _, b := range listTrash() {
		if !b.Deleted.IsZero() && now.Sub(b.Deleted) > trashDays*24*time.Hour && purgeLocked(b.ID, "daybook") == nil {
			briefs++
		}
	}
	shown := shownFiles()
	entries, _ := os.ReadDir(filepath.Join(homeDir(), "attachments"))
	for _, e := range entries {
		m, ok := attachmentMeta(e.Name())
		if !ok {
			continue
		}
		switch {
		case shown[m.ID]:
			if !m.Orphaned.IsZero() {
				m.Orphaned = time.Time{}
				_ = writeJSON(filepath.Join(attachDir(m.ID), "meta.json"), m)
			}
		case m.Orphaned.IsZero():
			m.Orphaned = now
			_ = writeJSON(filepath.Join(attachDir(m.ID), "meta.json"), m)
		case now.Sub(m.Orphaned) > orphanDays*24*time.Hour:
			if os.RemoveAll(attachDir(m.ID)) == nil {
				files++
			}
		}
	}
	if briefs+files > 0 {
		audit("daybook", "storage.sweep", "", fmt.Sprintf("%d deleted brief(s) and %d unused file(s) removed for good", briefs, files))
	}
	return briefs, files
}

// storageState is how much room the files take, for the page and doctor.
func storageState(cfg Config) map[string]any {
	n, used := filesKept()
	st := map[string]any{"files": n, "bytes": used, "max_bytes": int64(cfg.AttachmentsMaxMB) << 20, "trash": len(listTrash()), "trash_days": trashDays}
	if free, ok := diskFree(); ok {
		st["disk_free_bytes"] = free
	}
	return st
}

// ---- commands ----

// briefLines prints briefs one to a line.
func briefLines(list []BriefSummary) string {
	var b strings.Builder
	for _, s := range list {
		extra := ""
		if s.Total > 0 {
			extra += fmt.Sprintf("  %d/%d", s.Done, s.Total)
		}
		if !s.Deadline.IsZero() {
			extra += "  due " + s.Deadline.Local().Format(dateFmt)
		}
		if s.Kind != "" {
			extra += "  [" + s.Kind + "]"
		} else if s.Standing {
			extra += "  kept"
		}
		if s.OpenLines > 0 {
			extra += "  open " + strings.Join(s.OpenAmounts, " ")
		}
		if s.Waiting != nil {
			extra += "  " + briefWaitText(*s.Waiting)
		}
		if s.Area != "" {
			extra += "  " + s.Area
		}
		fmt.Fprintf(&b, "%s  %-8s %s%s\n", s.ID, s.Status, s.Title, extra)
	}
	if len(list) == 0 {
		b.WriteString("No briefs here. `daybook brief add --help` says how one is filed.\n")
	}
	return b.String()
}

// waitingText says what a brief waits on, in a line.
func briefWaitText(w Waiting) string {
	s := fmt.Sprintf("waiting on %s since %s (day %d)", w.On, w.Since, w.Days+1)
	if w.FollowedUp != "" {
		s += ", asked again " + w.FollowedUp
	}
	if w.Due {
		s += ", time to ask again"
	}
	return s
}

// hubUpload sends a file from this machine to the hub it joined.
func hubUpload(cfg Config, route, path string) (AttachmentRef, error) {
	var res struct {
		Attachment AttachmentRef `json:"attachment"`
	}
	f, err := os.Open(expandPath(path))
	if err != nil {
		return res.Attachment, fail("", "cannot read %s: %v", path, err)
	}
	defer f.Close()
	err = hubSend(cfg, "POST", route+"?name="+url.QueryEscape(filepath.Base(path)), "application/octet-stream", f, &res, 5*time.Minute)
	return res.Attachment, err
}

// briefOnHub passes a brief command on when this machine is a collector: the
// briefs are kept on the hub it joined, and one filed here would be seen by
// nobody. handled is false on a hub, where the command goes on by itself.
func briefOnHub(cmd string, c *Ctx) (res any, text string, handled bool, err error) {
	cfg := loadConfig()
	if !cfg.joined() {
		return nil, "", false, nil
	}
	var out struct {
		Brief      Brief          `json:"brief"`
		Briefs     []BriefSummary `json:"briefs"`
		Attachment AttachmentRef  `json:"attachment"`
	}
	call := func(method, path string, in any) error { return hubCall(cfg, method, path, in, &out, time.Minute) }
	one := "/api/briefs/" + url.PathEscape(c.Arg(0))
	switch cmd {
	case "list":
		status := c.Str("status")
		if status == "deleted" {
			return nil, "", true, fail("open the hub's page: "+cfg.HubURL, "the trash is looked at on the hub, by the user.")
		}
		if err := call("GET", "/api/briefs?status="+url.QueryEscape(status)+"&project="+url.QueryEscape(c.Str("project"))+"&kind="+url.QueryEscape(c.Str("kind")), nil); err != nil {
			return nil, "", true, err
		}
		if out.Briefs == nil {
			out.Briefs = []BriefSummary{}
		}
		return map[string]any{"briefs": out.Briefs}, briefLines(out.Briefs), true, nil
	case "show":
		if err := call("GET", one, nil); err != nil {
			return nil, "", true, err
		}
		res, text := briefShown(out.Brief)
		return res, text, true, nil
	case "check":
		if err := call("POST", one+"/check", map[string]any{"item": c.Arg(1), "done": !c.Has("undo")}); err != nil {
			return nil, "", true, err
		}
		s := out.Brief.summary()
		return map[string]any{"ok": true, "brief": out.Brief}, fmt.Sprintf("%d of %d done.", s.Done, s.Total), true, nil
	case "status":
		if err := call("PATCH", one, map[string]any{"status": c.Arg(1)}); err != nil {
			return nil, "", true, err
		}
		return map[string]any{"ok": true, "brief": out.Brief}, out.Brief.Title + " is now " + out.Brief.Status + ".", true, nil
	case "tag":
		if len(c.Args) == 1 && !c.Has("clear") {
			if err := call("GET", one, nil); err != nil {
				return nil, "", true, err
			}
		} else if err := call("PATCH", one, map[string]any{"tags": briefTagArgs(c)}); err != nil {
			return nil, "", true, err
		}
		res, text := briefTagsSaid(out.Brief, len(c.Args) > 1 || c.Has("clear"))
		return res, text, true, nil
	case "kind":
		if len(c.Args) == 1 && !c.Has("clear") {
			if err := call("GET", one, nil); err != nil {
				return nil, "", true, err
			}
		} else if err := call("PATCH", one, map[string]any{"kind": strings.Join(c.Args[1:], " ")}); err != nil {
			return nil, "", true, err
		}
		return map[string]any{"ok": true, "brief": out.Brief}, kindSaid(out.Brief), true, nil
	case "step":
		if err := call("PATCH", one, map[string]any{"mark_steps": []StepMark{{Step: c.Arg(1), State: c.Arg(2)}}}); err != nil {
			return nil, "", true, err
		}
		return map[string]any{"ok": true, "brief": out.Brief}, stepsSaid(out.Brief), true, nil
	case "wait":
		if err := call("PATCH", one, map[string]any{"waiting": waitArgs(c)}); err != nil {
			return nil, "", true, err
		}
		return map[string]any{"ok": true, "brief": out.Brief}, waitSaid(out.Brief), true, nil
	case "zip":
		if err := call("GET", one, nil); err != nil {
			return nil, "", true, err
		}
		path := zipPath(c, out.Brief)
		n, err := hubDownload(cfg, one+"/files.zip", path)
		if err != nil {
			return nil, "", true, err
		}
		return map[string]any{"ok": true, "path": path, "bytes": n, "files": len(out.Brief.Attachments)}, fmt.Sprintf("Saved %d file(s) to %s.", len(out.Brief.Attachments), path), true, nil
	case "attach":
		ref, err := hubUpload(cfg, one+"/attachments", c.Arg(1))
		if err != nil {
			return nil, "", true, err
		}
		return map[string]any{"ok": true, "attachment": ref}, "Attached " + ref.Name + ".", true, nil
	}
	return nil, "", true, fail("open the hub's page: "+cfg.HubURL, "a brief is thrown away and brought back on the hub, by the user.")
}

// waitArgs is what `brief wait` was asked for, as the waiting of a change.
func waitArgs(c *Ctx) Waiting {
	if c.Has("clear") {
		return Waiting{}
	}
	w := Waiting{On: strings.Join(c.Args[1:], " "), Since: c.Str("since")}
	fmt.Sscan(c.Str("days"), &w.FollowUp)
	if c.Has("asked") {
		w.FollowedUp = time.Now().Format(dateFmt)
	}
	return w
}

func waitSaid(b Brief) string {
	if b.Waiting == nil {
		return b.Title + " waits on nobody."
	}
	return b.Title + ": " + briefWaitText(*b.Waiting) + fmt.Sprintf("; asks again after %d days.", b.Waiting.FollowUp)
}

// zipPath is where `brief zip` saves: --out, or the brief's title here.
func zipPath(c *Ctx, b Brief) string {
	if out := c.Str("out"); out != "" {
		return expandPath(out)
	}
	return zipName(b.Title)
}

// hubDownload saves what a route of the hub sends to a file here.
func hubDownload(cfg Config, route, path string) (int64, error) {
	req, err := http.NewRequest("GET", strings.TrimRight(cfg.HubURL, "/")+route, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.HubToken)
	res, err := hubDo(req, 10*time.Minute)
	if err != nil {
		return 0, fail("check the address with `daybook config get hub_url`, and that the hub is up", "the hub cannot be reached: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = res.Status
		}
		return 0, fail("", "the hub said: %s", e.Error)
	}
	f, err := os.Create(path)
	if err != nil {
		return 0, fail("", "cannot write %s: %v", path, err)
	}
	n, err := io.Copy(f, res.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// briefTagArgs is what `brief tag` was given after the id: none with --clear.
func briefTagArgs(c *Ctx) []string {
	if c.Has("clear") || len(c.Args) < 2 {
		return []string{}
	}
	return c.Args[1:]
}

// briefTagsSaid is the answer of `brief tag`, after a change or a look.
func briefTagsSaid(b Brief, changed bool) (any, string) {
	tags := b.Tags
	if tags == nil {
		tags = []string{}
	}
	res := map[string]any{"id": b.ID, "tags": tags}
	if changed {
		res["ok"] = true
	}
	switch {
	case len(tags) == 0 && changed:
		return res, b.Title + " has no topics now."
	case len(tags) == 0:
		return res, b.Title + " has no topics."
	case changed:
		return res, b.Title + " is now #" + strings.Join(tags, " #") + "."
	}
	return res, "#" + strings.Join(tags, " #")
}

func briefText(b Brief) string {
	var s strings.Builder
	fmt.Fprintf(&s, "%s  [%s]  %s\n", b.Title, b.Status, b.ID)
	var meta []string
	if !b.Deadline.IsZero() {
		meta = append(meta, "deadline "+b.Deadline.Local().Format("2006-01-02 15:04"))
	}
	if len(b.DateRange) == 2 {
		meta = append(meta, b.DateRange[0]+" to "+b.DateRange[1])
	}
	if b.Kind != "" {
		meta = append(meta, "kind "+b.Kind)
	}
	if len(b.Tags) > 0 {
		meta = append(meta, "#"+strings.Join(b.Tags, " #"))
	}
	if b.SourceAgent != "" {
		meta = append(meta, "from "+b.SourceAgent)
	}
	if b.Waiting != nil {
		meta = append(meta, briefWaitText(*b.Waiting))
	}
	if len(meta) > 0 {
		s.WriteString(strings.Join(meta, " · ") + "\n")
	}
	if len(b.Checklist) > 0 {
		s.WriteString("\n")
		for _, c := range b.Checklist {
			mark := " "
			if c.Done {
				mark = "x"
			}
			fmt.Fprintf(&s, "- [%s] %s  (%s)\n", mark, c.Text, c.ID)
		}
	}
	for _, a := range b.Attachments {
		fmt.Fprintf(&s, "\nattached: %s  (%s, %d bytes, %s)", a.Name, a.Mime, a.Size, a.ID)
	}
	if len(b.Attachments) > 0 {
		s.WriteString("\n")
	}
	for _, sec := range b.Sections {
		if sec.Heading != "" {
			fmt.Fprintf(&s, "\n## %s\n", sec.Heading)
		}
		fmt.Fprintf(&s, "\n%s\n", sec.BodyMD)
	}
	return s.String()
}

func kindSaid(b Brief) string {
	if b.Kind == "" {
		return b.Title + " is unsorted."
	}
	return b.Title + " is of kind " + b.Kind + "."
}

// briefShown is a brief as `daybook brief show` gives it: the brief, what its ledgers add up to, and the text of both.
// The sums are worked out here from the text, so a joined computer and the hub print the same.
func briefShown(b Brief) (map[string]any, string) {
	res := map[string]any{"brief": b}
	text := briefText(b)
	if sums := briefLedgers(b); len(sums) > 0 {
		res["ledgers"] = sums
		text += "\n" + ledgerLines(sums)
	}
	return res, text + "\n" + b.URL
}

const briefJSONHelp = `The JSON is the same object the MCP tool create_brief and POST /api/briefs take:

{
  "title": "Return the jacket to REI",
  "sections": [
    {"heading": "Steps", "body_md": "1. Print the label.\n2. Pack it in the original box.\n3. Drop it at any UPS store."},
    {"heading": "Show at the counter", "body_md": "Return, order 1234-5678. Label attached.", "display_mode": "show_to_staff"}
  ],
  "checklist": ["Print the label", "Pack the box", "Drop it off"],
  "deadline": "2027-01-03",
  "date_range": ["2026-12-24", "2027-01-03"],
  "tags": ["returns"],
  "attachments": ["att_…"]
}

Only title is required, with at least one of sections, checklist and attachments. A section with display_mode show_to_staff is offered full screen in large type, to hold up to another person. deadline is a date (the end of that day) or an RFC 3339 time.

A section's body is free Markdown: sub-headings (## and ###), lists, tables, quotes, links. Its heading may be left out, so a piece that reads straight through can be one section. A line of its own, ![caption](att_…), places a picture, a video or a recording there (` + "`daybook brief attach`" + ` prints the id); several such lines in a row are laid out side by side. "cover": "att_…" shows one picture large at the top.

What the page does with the text: anything in ` + "`backticks`" + ` is copied at a tap (order numbers, addresses, phone numbers). A block that opens with a line ` + "```qr" + ` and closes with a line ` + "```" + ` is drawn as a QR code of the text between them (up to about 600 bytes). A block that opens with ` + "```ledger" + ` holds amounts, one line each as "label | amount | note", with [x] in front of a settled line, [ ] in front of an open one and [-] in front of one not counted: the page adds them up and ` + "`daybook brief show`" + ` prints the totals, so do not write totals yourself. A block that opens with ` + "```timeline" + ` holds steps in the order they come, one line each as "what | when | note", with [x] in front of a step that is done and [>] in front of the one under way: the page draws them along a rail. [[brief_…]] in the text, or [[brief_…|words]], links to another brief: it is shown with that brief's title, or with the words, and that brief lists this one.

"waiting": {"on": "the shop, for the refund", "follow_up_days": 5} says the next move is somebody else's; ` + "`daybook brief wait`" + ` does the same from the command line.

"kind": "Trips" sorts it into one of the user's kinds (` + "`daybook kind list`" + `); a name that is not on that list is refused, so leave it out when none fits.`

func briefCommands() []*Cmd {
	idArg := Arg{Name: "id", Summary: "The brief's id (brief_…), as `brief list` prints it."}
	return []*Cmd{
		{
			Path:    []string{"brief", "list"},
			Summary: "List the briefs: things prepared for the user to act on, each with sections, a checklist and attachments.",
			Opts: []Opt{{Name: "status", Value: "active|done|archived|all|deleted", Summary: "Which ones. Default active: those still in the inbox. deleted: the trash, which `brief restore` brings back from."},
				{Name: "project", Value: "name", Summary: "Only the briefs that belong to this project."},
				{Name: "kind", Value: "name", Summary: "Only the briefs of this kind (`daybook kind list`)."}},
			Run: func(c *Ctx) (any, string, error) {
				status := c.Str("status")
				if status == "" {
					status = briefActive
				}
				if status != "all" && status != briefActive && status != briefDone && status != briefArchived && status != "deleted" {
					return nil, "", usageErr("", "--status is active, done, archived, all or deleted, not %q.", status)
				}
				if res, text, handled, err := briefOnHub("list", c); handled {
					return res, text, err
				}
				base := baseURL(loadConfig())
				list := []BriefSummary{}
				briefs := listBriefs(status)
				if status == "deleted" {
					briefs = listTrash()
				}
				for _, x := range briefs {
					if p := c.Str("project"); p != "" && x.Project != p {
						continue
					}
					if k := c.Str("kind"); k != "" && kindKey(k) != kindKey(x.Kind) {
						continue
					}
					list = append(list, x.linked(base).summary())
				}
				return map[string]any{"briefs": list}, briefLines(list), nil
			},
		},
		{
			Path:    []string{"brief", "show"},
			Summary: "Print one brief.",
			Args:    []Arg{idArg},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("show", c); handled {
					return res, text, err
				}
				b, err := readBrief(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				res, text := briefShown(b.linked(baseURL(loadConfig())))
				return res, text, nil
			},
		},
		{
			Path:    []string{"brief", "add"},
			Summary: "File a brief for the user: a list, steps, a page to show someone, files, with a deadline.",
			Discussion: "For something the user will act on away from the keyboard, on a phone, in a shop, at a counter. Not for a one-line " +
				"reminder (that belongs in a task manager) or for what happened today (`daybook note`).\n\nGive --file with the whole brief as JSON, or the pieces as options. " +
				briefJSONHelp,
			Opts: []Opt{
				{Name: "file", Value: "path", Summary: "The brief as JSON. `-` reads stdin. Options given beside it win."},
				{Name: "title", Value: "text", Summary: "The title."},
				{Name: "section", Value: "heading::markdown", Summary: "A section: its heading, two colons, its body. Repeat for more.", Repeat: true},
				{Name: "show", Value: "heading::markdown", Summary: "A section to hold up to another person, shown full screen in large type.", Repeat: true},
				{Name: "check", Value: "text", Summary: "A checklist item. Repeat for more.", Repeat: true},
				{Name: "attach", Value: "path", Summary: "A file to attach. Repeat for more.", Repeat: true},
				{Name: "deadline", Value: "when", Summary: "A date, or an RFC 3339 time."},
				{Name: "from", Value: "date", Summary: "First day it is about, for a trip or anything that spans days."},
				{Name: "to", Value: "date", Summary: "Last day it is about."},
				{Name: "tag", Value: "tag", Summary: "A tag. Repeat for more.", Repeat: true},
				{Name: "kind", Value: "name", Summary: "The kind it is sorted into, one of the user's (`daybook kind list`). One that is not on the list is refused."},
				{Name: "standing", Summary: "Kept for the long run and never \"in progress\": goals for the year, a bucket list. For a brief without a kind; with one, the kind says."},
				{Name: "pin", Summary: "Keep it on the home page though it is long-lived. A brief in progress is there anyway."},
				{Name: "area", Value: "work|life", Summary: "The side of your life it belongs to. The page filters by it, and a token or guest link can be held to one side."},
				{Name: "key", Value: "text", Summary: "An idempotency key: running the command again with it returns the same brief instead of a second one."},
			},
			Examples: []string{
				`daybook brief add --title "Return the jacket" --section "Steps::1. Print the label\n2. Drop it at UPS" --check "Print the label" --check "Drop it off" --attach ~/Downloads/label.pdf --deadline 2027-01-03`,
				`daybook brief add --file brief.json --json`,
			},
			Run: cmdBriefAdd,
		},
		{
			Path:    []string{"brief", "check"},
			Summary: "Tick an item of a brief's checklist.",
			Args:    []Arg{idArg, {Name: "item", Summary: "The item's id (c1, c2…), its place in the list (1 is the first), or its exact text."}},
			Opts:    []Opt{{Name: "undo", Summary: "Untick it."}},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("check", c); handled {
					return res, text, err
				}
				b, err := checkItem(c.Arg(0), c.Arg(1), !c.Has("undo"), cliAuthor())
				if err != nil {
					return nil, "", err
				}
				s := b.summary()
				return map[string]any{"ok": true, "brief": b.linked(baseURL(loadConfig()))}, fmt.Sprintf("%d of %d done.", s.Done, s.Total), nil
			},
		},
		{
			Path:    []string{"brief", "status"},
			Summary: "Finish a brief, put it away, or bring it back to the inbox.",
			Discussion: "done: the user did what it was for. archived: put away without that. Either takes it out of the inbox and files it under that day. " +
				"active brings it back.",
			Args: []Arg{idArg, {Name: "status", Summary: "done, archived or active."}},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("status", c); handled {
					return res, text, err
				}
				status := c.Arg(1)
				b, err := updateBrief(c.Arg(0), BriefInput{Status: &status}, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "brief": b.linked(baseURL(loadConfig()))}, b.Title + " is now " + b.Status + ".", nil
			},
		},
		{
			Path:    []string{"brief", "wait"},
			Summary: "Say that a brief is held up by somebody else, that you asked again, or that it no longer is.",
			Discussion: "A brief that waits says on whom and for how long, in every list. After --days without a word it is time to ask again: it then comes first on the home page, pinned or not. " +
				"--asked notes that you did, and the days count from today again; how long the wait has been in all is kept. Finishing or archiving the brief ends the wait.",
			Args: []Arg{idArg, {Name: "who", Summary: "Who or what it waits on, in a few words. Left out, the wait it has goes on.", Optional: true, Rest: true}},
			Opts: []Opt{
				{Name: "since", Value: "date", Summary: "The day the wait began. Default today."},
				{Name: "days", Value: "n", Summary: "Ask again after this many days without a word. Default 7."},
				{Name: "asked", Summary: "You asked again today."},
				{Name: "clear", Summary: "It waits on nobody any more."},
			},
			Examples: []string{`daybook brief wait brief_1a2b3c "the shop, for the refund" --days 5`, "daybook brief wait brief_1a2b3c --asked", "daybook brief wait brief_1a2b3c --clear"},
			Run: func(c *Ctx) (any, string, error) {
				if !c.Has("clear") && len(c.Args) < 2 && !c.Has("asked") && c.Str("since") == "" && c.Str("days") == "" {
					return nil, "", usageErr(`daybook brief wait <id> "the shop, for the refund"`, "say who it waits on, or --asked, or --clear.")
				}
				if res, text, handled, err := briefOnHub("wait", c); handled {
					return res, text, err
				}
				w := waitArgs(c)
				b, err := updateBrief(c.Arg(0), BriefInput{Waiting: &w}, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "brief": b.linked(baseURL(loadConfig()))}, waitSaid(b), nil
			},
		},
		{
			Path:     []string{"brief", "zip"},
			Summary:  "Save every file of a brief as one archive.",
			Args:     []Arg{idArg},
			Opts:     []Opt{{Name: "out", Value: "path", Summary: "Where to save it. Default: the brief's title with .zip, in the current folder."}},
			Examples: []string{"daybook brief zip brief_1a2b3c --out ~/Desktop/receipts.zip"},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("zip", c); handled {
					return res, text, err
				}
				b, err := readBrief(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				if len(b.Attachments) == 0 {
					return nil, "", fail("", "the brief has no files.")
				}
				path := zipPath(c, b)
				f, err := os.Create(path)
				if err != nil {
					return nil, "", fail("", "cannot write %s: %v", path, err)
				}
				err = writeZip(f, b.Attachments)
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "path": path, "files": len(b.Attachments)}, fmt.Sprintf("Saved %d file(s) to %s.", len(b.Attachments), path), nil
			},
		},
		{
			Path:    []string{"brief", "step"},
			Summary: "Move a step of a brief's timeline along: done, now, or next.",
			Discussion: "A timeline is a block of the brief's text that opens with ```timeline, one line per step. This rewrites the mark in front of one step and nothing else: " +
				"done ([x]) for a step that is finished, now ([>]) for the one under way, next ([ ]) for one still to come. " +
				"The step is named by its title, by a part of the title that no other step has, or by its number over the whole brief (1 is the first). On the page, a click on the step's dot does the same.",
			Args:     []Arg{idArg, {Name: "step", Summary: "The step's title, a part of it, or its number."}, {Name: "state", Summary: "done, now or next."}},
			Examples: []string{`daybook brief step brief_1a2b3c "Send the return" done`, "daybook brief step brief_1a2b3c 2 now"},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("step", c); handled {
					return res, text, err
				}
				b, err := updateBrief(c.Arg(0), BriefInput{MarkSteps: []StepMark{{Step: c.Arg(1), State: c.Arg(2)}}}, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "brief": b}, stepsSaid(b), nil
			},
		},
		{
			Path:    []string{"brief", "kind"},
			Summary: "Show, or set, the kind a brief is sorted into.",
			Discussion: "A brief has one kind or none, and the kinds are the user's list (`daybook kind list`): a name that is not on it is refused. " +
				"With a name, the brief is put into that kind; with none, its kind is printed.",
			Args:     []Arg{idArg, {Name: "name", Summary: "One of the user's kinds.", Optional: true, Rest: true}},
			Opts:     []Opt{{Name: "clear", Summary: "Leave the brief unsorted."}},
			Examples: []string{"daybook brief kind brief_1a2b3c Trips", "daybook brief kind brief_1a2b3c --clear"},
			Run: func(c *Ctx) (any, string, error) {
				if len(c.Args) > 1 && c.Has("clear") {
					return nil, "", usageErr("", "give a kind, or --clear, not both.")
				}
				if res, text, handled, err := briefOnHub("kind", c); handled {
					return res, text, err
				}
				if len(c.Args) == 1 && !c.Has("clear") {
					b, err := readBrief(c.Arg(0))
					if err != nil {
						return nil, "", err
					}
					return map[string]any{"ok": true, "brief": b}, kindSaid(b), nil
				}
				kind := strings.Join(c.Args[1:], " ")
				b, err := updateBrief(c.Arg(0), BriefInput{Kind: &kind}, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "brief": b}, kindSaid(b), nil
			},
		},
		{
			Path:    []string{"brief", "tag"},
			Summary: "Show, or set, the topics of a brief.",
			Discussion: "With tags, they replace the ones the brief has; with none, the ones it has are printed. A brief's tags and the journal's topics are the same: " +
				"`daybook tag list` shows every one in use, `daybook tag show <tag>` what carries one.",
			Args:     []Arg{idArg, {Name: "tag", Summary: "A topic, with or without the #.", Optional: true, Rest: true}},
			Opts:     []Opt{{Name: "clear", Summary: "Take every topic off the brief."}},
			Examples: []string{"daybook brief tag brief_1a2b3c travel japan", "daybook brief tag brief_1a2b3c --clear"},
			Run: func(c *Ctx) (any, string, error) {
				if len(c.Args) > 1 && c.Has("clear") {
					return nil, "", usageErr("", "give tags, or --clear, not both.")
				}
				if res, text, handled, err := briefOnHub("tag", c); handled {
					return res, text, err
				}
				if len(c.Args) == 1 && !c.Has("clear") {
					b, err := readBrief(c.Arg(0))
					if err != nil {
						return nil, "", err
					}
					res, text := briefTagsSaid(b, false)
					return res, text, nil
				}
				tags := briefTagArgs(c)
				b, err := updateBrief(c.Arg(0), BriefInput{Tags: &tags}, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				res, text := briefTagsSaid(b, true)
				return res, text, nil
			},
		},
		{
			Path:    []string{"brief", "rm"},
			Summary: "Throw a brief away. It can be brought back for 30 days.",
			Discussion: "The brief leaves every list and goes to the trash, whole: its sections, its checklist, its earlier versions. " +
				"`daybook brief restore` brings it back. After 30 days it is removed for good, with the files only it showed. " +
				"--forever removes one that is already in the trash right away; that cannot be undone.",
			Args: []Arg{idArg},
			Opts: []Opt{{Name: "forever", Summary: "Remove it for good now. Only for a brief already in the trash, and only for the user."}},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("rm", c); handled {
					return res, text, err
				}
				if c.Has("forever") {
					if err := purgeBrief(c.Arg(0), cliAuthor()); err != nil {
						return nil, "", err
					}
					return map[string]any{"ok": true, "removed": c.Arg(0)}, "Removed for good.", nil
				}
				b, err := deleteBrief(c.Arg(0), cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "brief": b.summary(), "trash_days": trashDays},
					fmt.Sprintf("%s is in the trash. Bring it back within %d days: daybook brief restore %s", b.Title, trashDays, b.ID), nil
			},
		},
		{
			Path:    []string{"brief", "restore"},
			Summary: "Bring a deleted brief back as it was.",
			Args:    []Arg{idArg},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("restore", c); handled {
					return res, text, err
				}
				b, err := restoreBrief(c.Arg(0), cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "brief": b.linked(baseURL(loadConfig()))}, b.Title + " is back, " + b.Status + ".", nil
			},
		},
		{
			Path:    []string{"brief", "attach"},
			Summary: "Attach a file to a brief.",
			Args:    []Arg{idArg, {Name: "path", Summary: "The file, at most 25 MB."}},
			Run: func(c *Ctx) (any, string, error) {
				if res, text, handled, err := briefOnHub("attach", c); handled {
					return res, text, err
				}
				f, err := os.Open(expandPath(c.Arg(1)))
				if err != nil {
					return nil, "", fail("", "cannot read %s: %v", c.Arg(1), err)
				}
				defer f.Close()
				m, err := attachTo(c.Arg(0), c.Arg(1), "", f, cliAuthor())
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "attachment": m.ref()}, "Attached " + m.Name + ".", nil
			},
		},
	}
}

func cmdBriefAdd(c *Ctx) (any, string, error) {
	var in BriefInput
	if path := c.Str("file"); path != "" {
		var raw []byte
		var err error
		if path == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(expandPath(path))
		}
		if err != nil {
			return nil, "", fail("", "cannot read %s: %v", path, err)
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, "", usageErr("`daybook brief add --help` shows the format", "%s is not a brief in JSON: %v", path, err)
		}
	}
	if c.Has("title") {
		t := c.Str("title")
		in.Title = &t
	}
	// \n typed on a command line means a line break, as in `daybook edit`.
	text := func(s string) string { return strings.ReplaceAll(s, `\n`, "\n") }
	section := func(list []string, mode string) error {
		for _, s := range list {
			heading, body, ok := strings.Cut(s, "::")
			if !ok {
				return usageErr(`--section "Steps::1. Print the label"`, "a section is its heading, two colons, and its body.")
			}
			in.AddSections = append(in.AddSections, BriefSection{Heading: heading, BodyMD: text(body), DisplayMode: mode})
		}
		return nil
	}
	if err := section(c.List("section"), ""); err != nil {
		return nil, "", err
	}
	if err := section(c.List("show"), showToStaff); err != nil {
		return nil, "", err
	}
	for _, t := range c.List("check") {
		in.AddChecklist = append(in.AddChecklist, CheckItem{Text: t})
	}
	if c.Has("deadline") {
		d := c.Str("deadline")
		in.Deadline = &d
	}
	if c.Has("from") || c.Has("to") {
		from, to := c.Str("from"), c.Str("to")
		if from == "" {
			from = to
		}
		if to == "" {
			to = from
		}
		in.DateRange = &[]string{from, to}
	}
	if tags := c.List("tag"); len(tags) > 0 {
		in.Tags = &tags
	}
	if c.Has("standing") {
		yes := true
		in.Standing = &yes
	}
	if c.Has("kind") {
		kind := c.Str("kind")
		in.Kind = &kind
	}
	if c.Has("pin") {
		yes := true
		in.Pinned = &yes
	}
	if c.Has("area") {
		area := c.Str("area")
		in.Area = &area
	}
	if c.Has("key") {
		in.IdempotencyKey = c.Str("key")
	}
	if in.Title == nil {
		return nil, "", usageErr(`daybook brief add --title "..." --check "..."`, "a brief needs a title.")
	}
	// On a collector the brief is filed on the hub, where the user reads it.
	// The key makes a repeated command return the first one's brief there;
	// its files are sent again, and the hub drops the ones nothing shows.
	if cfg := loadConfig(); cfg.joined() {
		for _, path := range c.List("attach") {
			ref, err := hubUpload(cfg, "/api/attachments", path)
			if err != nil {
				return nil, "", err
			}
			in.AddAttachments = append(in.AddAttachments, ref)
		}
		var out struct {
			Created bool  `json:"created"`
			Brief   Brief `json:"brief"`
		}
		if err := hubCall(cfg, "POST", "/api/briefs", in, &out, time.Minute); err != nil {
			return nil, "", err
		}
		said := "Filed: "
		if !out.Created {
			said = "Already filed: "
		}
		return map[string]any{"ok": true, "created": out.Created, "brief": out.Brief}, said + out.Brief.Title + "\n" + out.Brief.URL, nil
	}
	by := cliAuthor()
	// A repeated command must not upload the files a second time.
	if in.IdempotencyKey != "" {
		if release, err := lockFile("hub.lock"); err == nil {
			id, seen := idemLookup("brief", by, in.IdempotencyKey)
			release()
			if b, err := readBrief(id); seen && err == nil {
				b = b.linked(baseURL(loadConfig()))
				return map[string]any{"ok": true, "created": false, "brief": b}, "Already filed: " + b.URL, nil
			}
		}
	}
	for _, path := range c.List("attach") {
		f, err := os.Open(expandPath(path))
		if err != nil {
			return nil, "", fail("", "cannot read %s: %v", path, err)
		}
		m, err := saveAttachment(path, "", f, by)
		f.Close()
		if err != nil {
			return nil, "", err
		}
		in.AddAttachments = append(in.AddAttachments, m.ref())
	}
	b, created, err := createBrief(in, by)
	if err != nil {
		return nil, "", err
	}
	b = b.linked(baseURL(loadConfig()))
	return map[string]any{"ok": true, "created": created, "brief": b}, "Filed: " + b.Title + "\n" + b.URL, nil
}
