package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ---- the journal ----
//
// A day's journal is the user's own account of the day, kept apart from the
// work report: other readers, another voice, and a scope of its own that
// "all" does not include. During the day they drop in material (a line, some
// photos, a clip). Later a model writes the entry from it, in the way they
// asked for: theirs over MCP, which can look at the pictures, or the hub's
// own, which goes by the words. The entry is then theirs to edit.
//
// One way only: whoever writes the journal may read the day's work report;
// the report never reads the journal.

const (
	maxJournalClip   = 100 << 20 // a short video or a voice memo
	maxMaterialText  = 4000
	maxMaterialFiles = 20
	maxEntryChars    = 60000
	maxStyleChars    = 4000
	maxSamples       = 8
	maxSampleChars   = 8000
	maxInlinePhoto   = 5 << 20 // what is handed to a model as a picture
	markedSamples    = 3       // entries marked as examples that are passed on
	useJournal       = "journal"
)

func journalRoot() string                { return filepath.Join(homeDir(), "journal") }
func journalDir(date string) string      { return filepath.Join(journalRoot(), date) }
func journalPath(date string) string     { return filepath.Join(journalDir(date), "entry.md") }
func journalMetaPath(date string) string { return filepath.Join(journalDir(date), "meta.json") }
func materialPath(date string) string    { return filepath.Join(journalDir(date), "material.jsonl") }
func journalStylePath() string           { return filepath.Join(journalRoot(), "style.json") }

// Material is one thing dropped into a day: a line, files, or both.
type Material struct {
	ID    string          `json:"id"`
	Time  time.Time       `json:"t"`
	Text  string          `json:"text,omitempty"`
	Files []AttachmentRef `json:"files,omitempty"`
	Place *Place          `json:"place,omitempty"` // where it was written, when they said so
	By    string          `json:"by"`
}

// MaterialView is a piece of material as it is shown: Pending until an entry
// was written from it.
type MaterialView struct {
	Material
	Pending bool `json:"pending"`
}

// journalMeta is what is kept beside an entry's text.
type journalMeta struct {
	Used   []string `json:"used,omitempty"`   // the material the text was written from
	Sample bool     `json:"sample,omitempty"` // the user holds it up as an example of their voice
	Tags   []string `json:"tags,omitempty"`   // the entry's topics
}

type JournalEntry struct {
	Exists    bool      `json:"exists"`
	Title     string    `json:"title,omitempty"`
	Text      string    `json:"text_md"`
	Version   int       `json:"version"`
	Updated   time.Time `json:"updated_at,omitzero"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	Sample    bool      `json:"sample,omitempty"`
	Tags      []string  `json:"tags,omitempty"`
}

type JournalDay struct {
	Date     string         `json:"date"`
	Entry    JournalEntry   `json:"entry"`
	Material []MaterialView `json:"material"`
	Pending  int            `json:"pending"`
	// Places are where the day was; Weather is the weather there. WeatherDue
	// says that some of it is still to be read.
	Places     []Place      `json:"places,omitempty"`
	Weather    []DayWeather `json:"weather,omitempty"`
	WeatherDue bool         `json:"weather_due,omitempty"`
	URL        string       `json:"url,omitempty"`
}

// JournalSummary is a day in a list.
type JournalSummary struct {
	Date     string          `json:"date"`
	HasEntry bool            `json:"has_entry"`
	Title    string          `json:"title,omitempty"`
	Excerpt  string          `json:"excerpt,omitempty"`
	Version  int             `json:"version"`
	Updated  time.Time       `json:"updated_at,omitzero"`
	Material int             `json:"material"`
	Pending  int             `json:"pending"`
	Files    []AttachmentRef `json:"files,omitempty"`
	Sample   bool            `json:"sample,omitempty"`
	Tags     []string        `json:"tags,omitempty"`
	URL      string          `json:"url,omitempty"`
}

// StyleSample is an entry the user wrote before, given as an example.
type StyleSample struct {
	ID    string    `json:"id"`
	Title string    `json:"title,omitempty"`
	Text  string    `json:"text"`
	Added time.Time `json:"added_at"`
}

// JournalStyle is how the user wants their journal written.
type JournalStyle struct {
	Instructions string        `json:"instructions"`
	Samples      []StyleSample `json:"samples"`
	// SkipReport keeps the day's work report from whoever writes the journal.
	SkipReport bool `json:"skip_report,omitempty"`
	// SkipWeather keeps the hub from asking Open-Meteo for anything.
	SkipWeather bool `json:"skip_weather,omitempty"`
}

var (
	journalDateRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	figureRe      = regexp.MustCompile(`^!\[([^\]]*)\]\((att_[0-9a-f]+)\)\s*$`)
	attInTextRe   = regexp.MustCompile(`att_[0-9a-f]+`)
)

// journalDate is parseDate for the journal: a day that has begun.
func journalDate(s string) (string, error) {
	date, err := parseDate(s)
	if err != nil {
		return "", err
	}
	if date > time.Now().Format(dateFmt) {
		return "", usageErr("", "%s has not begun yet; the journal is about days that have.", date)
	}
	return date, nil
}

func journalFileURL(base, id string) string { return base + "/api/journal/files/" + id }

func linkedFiles(files []AttachmentRef, base string) []AttachmentRef {
	out := make([]AttachmentRef, len(files))
	for i, f := range files {
		f.URL = journalFileURL(base, f.ID)
		out[i] = f
	}
	return out
}

func readMaterial(date string) []Material { return readJSONL[Material](materialPath(date)) }

// journalTitle is the entry's own heading, when it opens with one.
func journalTitle(text string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if t, ok := strings.CutPrefix(first, "# "); ok {
		return strings.TrimSpace(t)
	}
	return ""
}

var (
	mdRuleRe  = regexp.MustCompile(`^(?:-{3,}|\*{3,}|_{3,})$`)
	mdLeadRe  = regexp.MustCompile(`^(?:>\s*)*(?:(?:[-*+]|\d+\.)\s+)?(?:\[[ xX]\]\s+)?`)
	jLinkRe   = regexp.MustCompile(`\[([^\]]+)\]\([^)\s]+\)`)
	mdMarksRe = strings.NewReplacer("**", "", "~~", "", "==", "", "`", "")
)

// journalExcerpt is the start of the entry's prose, for a list: its words,
// without the marks that set them as a list, a quote, bold or a link.
func journalExcerpt(text string, n int) string {
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "|") || figureRe.MatchString(line) || mdRuleRe.MatchString(line) {
			continue
		}
		line = mdMarksRe.Replace(jLinkRe.ReplaceAllString(mdLeadRe.ReplaceAllString(line, ""), "$1"))
		if line = strings.TrimSpace(line); line != "" {
			keep = append(keep, line)
		}
	}
	return cut(strings.Join(keep, " "), n)
}

func readJournalDay(date, base string) JournalDay {
	d := JournalDay{Date: date, Material: []MaterialView{}}
	var meta journalMeta
	readJSONFile(journalMetaPath(date), &meta)
	hist := readHistory(journalPath(date))
	d.Entry.Version = len(hist)
	if len(hist) > 0 {
		d.Entry.Updated, d.Entry.UpdatedBy = hist[0].Time, hist[0].By
	}
	if raw, err := os.ReadFile(journalPath(date)); err == nil && strings.TrimSpace(string(raw)) != "" {
		d.Entry.Exists, d.Entry.Text, d.Entry.Sample, d.Entry.Tags = true, strings.TrimSpace(string(raw)), meta.Sample, meta.Tags
		d.Entry.Title = journalTitle(d.Entry.Text)
	}
	used := map[string]bool{}
	if d.Entry.Exists {
		for _, id := range meta.Used {
			used[id] = true
		}
	}
	material := readMaterial(date)
	d.Places, d.Weather, d.WeatherDue = dayAround(date, material)
	for _, m := range material {
		v := MaterialView{Material: m, Pending: !used[m.ID]}
		v.Files = linkedFiles(m.Files, base)
		if v.Pending {
			d.Pending++
		}
		d.Material = append(d.Material, v)
	}
	if base != "" {
		d.URL = base + "/journal/" + date
	}
	return d
}

// journalDates lists the days that have anything, the latest first.
func journalDates() []string {
	entries, _ := os.ReadDir(journalRoot())
	var out []string
	for _, e := range entries {
		if e.IsDir() && journalDateRe.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out
}

func listJournal(from, to string, limit int, base string) []JournalSummary {
	out := []JournalSummary{}
	for _, date := range journalDates() {
		if (from != "" && date < from) || (to != "" && date > to) {
			continue
		}
		d := readJournalDay(date, base)
		if !d.Entry.Exists && len(d.Material) == 0 {
			continue
		}
		s := JournalSummary{Date: date, HasEntry: d.Entry.Exists, Title: d.Entry.Title, Excerpt: journalExcerpt(d.Entry.Text, 240),
			Version: d.Entry.Version, Updated: d.Entry.Updated, Material: len(d.Material), Pending: d.Pending, Sample: d.Entry.Sample, Tags: d.Entry.Tags, URL: d.URL}
		var jotted []string
		for _, m := range d.Material {
			if m.Text != "" {
				jotted = append(jotted, strings.Join(strings.Fields(m.Text), " "))
			}
			for _, f := range m.Files {
				if len(s.Files) < 6 && (strings.HasPrefix(f.Mime, "image/") || strings.HasPrefix(f.Mime, "video/")) {
					s.Files = append(s.Files, f)
				}
			}
		}
		// A day that was not written up yet is told by what was jotted down.
		if !d.Entry.Exists {
			s.Excerpt = cut(strings.Join(jotted, " · "), 240)
		}
		out = append(out, s)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// journalFileIDs are the files the journal shows: those of every piece of
// material, and any an entry names.
func journalFileIDs() map[string]bool {
	ids := map[string]bool{}
	for _, date := range journalDates() {
		for _, m := range readMaterial(date) {
			for _, f := range m.Files {
				ids[f.ID] = true
			}
		}
		if raw, err := os.ReadFile(journalPath(date)); err == nil {
			for _, id := range attInTextRe.FindAllString(string(raw), -1) {
				ids[id] = true
			}
		}
	}
	return ids
}

func isAgent(by string) bool { return strings.HasPrefix(by, agentPrefix) }

func jsonLine(v any) (string, error) {
	raw, err := json.Marshal(v)
	return string(raw) + "\n", err
}

// addMaterial drops a line, files, or both into a day.
func addMaterial(date, text string, files []string, place *Place, key, by string) (Material, bool, error) {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if text == "" && len(files) == 0 {
		return Material{}, false, usageErr("", "there is nothing to add: give a line, a photo or a clip.")
	}
	if len([]rune(text)) > maxMaterialText {
		return Material{}, false, usageErr("the finished entry is written with write_journal, or on the page", "a piece of material is a few lines: at most %d characters.", maxMaterialText)
	}
	if len(files) > maxMaterialFiles {
		return Material{}, false, usageErr("", "a piece of material takes at most %d files.", maxMaterialFiles)
	}
	place, err := cleanPlace(place)
	if err != nil {
		return Material{}, false, err
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return Material{}, false, err
	}
	defer release()
	var refs []AttachmentRef
	for _, id := range files {
		m, err := journalFile(strings.TrimSpace(id), by)
		if err != nil {
			return Material{}, false, err
		}
		refs = append(refs, m.ref())
	}
	if id, ok := idemLookup("journal", by, key); ok {
		for _, m := range readMaterial(date) {
			if m.ID == id {
				return m, false, nil
			}
		}
		return Material{ID: id}, false, nil
	}
	if place != nil {
		p := usePlace(*place, by)
		place = &p
	}
	m := Material{ID: "mat_" + newID(), Time: time.Now(), Text: text, Files: refs, Place: place, By: by}
	if err := os.MkdirAll(journalDir(date), 0o755); err != nil {
		return m, false, err
	}
	if err := appendJSONL(materialPath(date), m); err != nil {
		return m, false, err
	}
	for _, f := range refs {
		if meta, ok := attachmentMeta(f.ID); ok && meta.Use != useJournal {
			meta.Use = useJournal
			_ = writeJSON(filepath.Join(attachDir(f.ID), "meta.json"), meta)
		}
	}
	idemRemember("journal", by, key, m.ID)
	if isAgent(by) {
		// What was written stays out of the log: it is the journal's.
		audit(by, "journal.material", date, fmt.Sprintf("%d characters, %d file(s)", len([]rune(text)), len(refs)))
	}
	return m, true, nil
}

// journalFile says whether a file may be put in the journal by this writer.
// The journal's own files may; so may one that nothing shows yet, when the
// writer uploaded it, and a photo the user took for a note and did not use.
// A file a brief or a note shows is theirs: naming it here must not move it
// behind the journal's scope, nor hand it to a token that reads only the journal.
func journalFile(id, by string) (AttachmentMeta, error) {
	m, ok := attachmentMeta(id)
	if !ok {
		return m, fail("upload it first: upload_attachment with journal: true, or POST /api/journal/files", "there is no file %q.", id)
	}
	if m.Use == useJournal {
		return m, nil
	}
	theirs := fail("upload the file again for the journal: upload_attachment with journal: true, or POST /api/journal/files", "%s is not a file of the journal.", id)
	if m.Use != "" && !(m.Use == "note" && trusted(by)) || !trusted(by) && m.By != by {
		return m, theirs
	}
	for _, list := range [][]Brief{listBriefs("all"), listTrash()} {
		for _, b := range list {
			for _, a := range b.Attachments {
				if a.ID == id {
					return m, theirs
				}
			}
		}
	}
	for _, n := range readJSONL[Note](notesPath()) {
		for _, f := range n.Files {
			if f.ID == id {
				return m, theirs
			}
		}
	}
	return m, nil
}

// removeMaterial takes a piece out of a day. Its files go with the sweep.
func removeMaterial(date, id string) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	var keep []Material
	found := false
	for _, m := range readMaterial(date) {
		if m.ID == id {
			found = true
			continue
		}
		keep = append(keep, m)
	}
	if !found {
		return &CLIError{Msg: fmt.Sprintf("there is no material %q on %s.", id, date), Code: exitFailure, HTTP: http.StatusNotFound}
	}
	return saveMaterial(date, keep)
}

func saveMaterial(date string, keep []Material) error {
	if len(keep) == 0 {
		return os.Remove(materialPath(date))
	}
	var b strings.Builder
	for _, m := range keep {
		line, _ := jsonLine(m)
		b.WriteString(line)
	}
	return writeFile(materialPath(date), []byte(b.String()))
}

// journalWrite is an entry's new text and who wrote it.
type journalWrite struct {
	Text      string
	IfVersion *int
	// Used names the material the text was written from. nil stands for all
	// there is now; an empty list leaves what is marked as it is.
	Used []string
	// Unused names material the text no longer draws on: it waits again.
	Unused []string
	// Tags are the entry's topics; nil leaves them as they are.
	Tags   *[]string
	By     string
	Action string
}

func stale(date string, at, asked int) error {
	return &CLIError{Msg: fmt.Sprintf("the entry for %s is at version %d, not %d: it changed since it was read.", date, at, asked),
		Hint: "read it again and keep what is there", Code: exitFailure, HTTP: http.StatusConflict}
}

// writeJournal puts an entry's text in place. The text before it is kept in
// the entry's history. Whoever is not the user has to have read the entry
// that is there: it may hold the user's own words.
func writeJournal(date string, in journalWrite) (JournalDay, error) {
	text := strings.TrimSpace(strings.ReplaceAll(in.Text, "\r\n", "\n"))
	if text == "" {
		return JournalDay{}, usageErr("", "the entry is empty; nothing was saved.")
	}
	if len([]rune(text)) > maxEntryChars {
		return JournalDay{}, usageErr("", "an entry holds at most %d characters.", maxEntryChars)
	}
	release, err := lockFile("hub.lock")
	if err != nil {
		return JournalDay{}, err
	}
	defer release()
	var tags []string
	if in.Tags != nil {
		if tags, err = cleanTags(*in.Tags); err != nil {
			return JournalDay{}, err
		}
	}
	cur := readJournalDay(date, "")
	if in.IfVersion != nil && *in.IfVersion != cur.Entry.Version {
		return JournalDay{}, stale(date, cur.Entry.Version, *in.IfVersion)
	}
	if in.IfVersion == nil && cur.Entry.Exists && !trusted(in.By) {
		return JournalDay{}, &CLIError{Msg: fmt.Sprintf("there is already an entry for %s, and it may hold the user's own words.", date),
			Hint: "read it with get_journal_day, keep what the user wrote, and pass its version as if_version", Code: exitFailure, HTTP: http.StatusConflict}
	}
	action := in.Action
	if action == "" {
		switch {
		case !cur.Entry.Exists:
			action = "written"
		case trusted(in.By):
			action = "edited"
		default:
			action = "rewritten"
		}
	}
	if err := os.MkdirAll(journalDir(date), 0o755); err != nil {
		return JournalDay{}, err
	}
	if err := saveTracked(journalPath(date), text+"\n", in.By, action, ""); err != nil {
		return JournalDay{}, err
	}
	var meta journalMeta
	readJSONFile(journalMetaPath(date), &meta)
	there := map[string]bool{}
	for _, m := range cur.Material {
		there[m.ID] = true
	}
	used := map[string]bool{}
	if cur.Entry.Exists {
		for _, id := range meta.Used {
			used[id] = there[id]
		}
	}
	if in.Used == nil {
		for id := range there {
			used[id] = true
		}
	}
	for _, id := range in.Used {
		used[id] = there[id]
	}
	for _, id := range in.Unused {
		delete(used, id)
	}
	if in.Tags != nil {
		meta.Tags = tags
	}
	meta.Used = nil
	for _, m := range cur.Material {
		if used[m.ID] {
			meta.Used = append(meta.Used, m.ID)
		}
	}
	if err := writeJSON(journalMetaPath(date), meta); err != nil {
		return JournalDay{}, err
	}
	if isAgent(in.By) {
		audit(in.By, "journal.write", date, fmt.Sprintf("%s, %d characters", action, len([]rune(text))))
	}
	return readJournalDay(date, ""), nil
}

// removeJournalEntry takes the entry's text away; its history keeps it, and
// the material becomes material again.
func removeJournalEntry(date, by string) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	if !fileExists(journalPath(date)) {
		return &CLIError{Msg: "there is no entry for " + date + ".", Code: exitFailure, HTTP: http.StatusNotFound}
	}
	if err := removeTracked(journalPath(date), by); err != nil {
		return err
	}
	return writeJSON(journalMetaPath(date), journalMeta{})
}

func markJournalSample(date string, on bool) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	if !fileExists(journalPath(date)) {
		return &CLIError{Msg: "there is no entry for " + date + ".", Code: exitFailure, HTTP: http.StatusNotFound}
	}
	var meta journalMeta
	readJSONFile(journalMetaPath(date), &meta)
	meta.Sample = on
	return writeJSON(journalMetaPath(date), meta)
}

// ---- how it is to be written ----

func loadJournalStyle() JournalStyle {
	var s JournalStyle
	readJSONFile(journalStylePath(), &s)
	if s.Samples == nil {
		s.Samples = []StyleSample{}
	}
	return s
}

func saveJournalStyle(s JournalStyle) (JournalStyle, error) {
	s.Instructions = strings.TrimSpace(strings.ReplaceAll(s.Instructions, "\r\n", "\n"))
	if len([]rune(s.Instructions)) > maxStyleChars {
		return s, usageErr("", "the instructions hold at most %d characters.", maxStyleChars)
	}
	if len(s.Samples) > maxSamples {
		return s, usageErr("take one out first", "at most %d earlier entries are kept as examples.", maxSamples)
	}
	clean := []StyleSample{}
	for _, x := range s.Samples {
		x.Text = strings.TrimSpace(strings.ReplaceAll(x.Text, "\r\n", "\n"))
		x.Title = cut(strings.TrimSpace(x.Title), 120)
		if x.Text == "" {
			continue
		}
		if len([]rune(x.Text)) > maxSampleChars {
			return s, usageErr("a few typical paragraphs are enough", "an example holds at most %d characters.", maxSampleChars)
		}
		if x.ID == "" {
			x.ID, x.Added = "smp_"+newID(), time.Now()
		}
		clean = append(clean, x)
	}
	s.Samples = clean
	release, err := lockFile("hub.lock")
	if err != nil {
		return s, err
	}
	defer release()
	if err := os.MkdirAll(journalRoot(), 0o755); err != nil {
		return s, err
	}
	return s, writeJSON(journalStylePath(), s)
}

// markedEntries are the latest entries the user marked as examples.
func markedEntries(except string) []StyleSample {
	var out []StyleSample
	for _, date := range journalDates() {
		if date == except || len(out) >= markedSamples {
			continue
		}
		var meta journalMeta
		if !readJSONFile(journalMetaPath(date), &meta) || !meta.Sample {
			continue
		}
		if raw, err := os.ReadFile(journalPath(date)); err == nil && strings.TrimSpace(string(raw)) != "" {
			out = append(out, StyleSample{ID: date, Title: date, Text: cut(strings.TrimSpace(string(raw)), maxSampleChars)})
		}
	}
	return out
}

// writerStyle is the style as it is handed to whoever writes an entry.
func writerStyle(date string) map[string]any {
	s := loadJournalStyle()
	examples := []map[string]string{}
	for _, x := range append(append([]StyleSample{}, s.Samples...), markedEntries(date)...) {
		examples = append(examples, map[string]string{"title": x.Title, "text": x.Text})
	}
	return map[string]any{"instructions": s.Instructions, "examples": examples,
		"how": "Write in the user's voice. Follow instructions where they say something; match the examples in tone, length and form, and take none of their content."}
}

// ---- written by the hub's own model ----

const defaultJournalStyle = "A few plain paragraphs in the first person, specific and unhurried. No headings inside the entry, no bullet lists, no summary or moral at the end."

// journalWriter says who would write an entry here: a device's name, "here",
// or nothing when no model is set up.
func journalWriter(cfg Config) string {
	if cfg.Role == "hub" && cfg.SummarizerDevice != "" {
		return cfg.SummarizerDevice
	}
	cmd := strings.TrimSpace(cfg.ReviewCmd)
	if cmd == "" {
		cmd = strings.TrimSpace(cfg.SummarizerCmd)
	}
	if cmd == "" || cmd == "none" {
		return ""
	}
	return "here"
}

// journalModel is a var so that a test can stand in for the model.
var journalModel = func(cfg Config, prompt string) (string, error) {
	return review(cfg, prompt)
}

func journalPrompt(date string, day JournalDay, style JournalStyle, examples []StyleSample, report string, rewrite bool) string {
	var b strings.Builder
	t, _ := time.ParseInLocation(dateFmt, date, time.Local)
	b.WriteString("You are writing one day's entry of a person's private journal, for them, from what they jotted down during that day. It is theirs: first person, their voice, in the language their notes are in.\n\n")
	fmt.Fprintf(&b, "Date: %s (%s)\n\n", date, t.Weekday())
	around := aroundLines(day)
	if len(around) > 0 {
		b.WriteString("Where they were that day, with the weather there where it is known. It is background:\n")
		for _, line := range around {
			b.WriteString("- " + line + "\n")
		}
		b.WriteString("\n")
	}
	piece := func(m MaterialView) {
		fmt.Fprintf(&b, "- %s", m.Time.Local().Format("15:04"))
		if m.Place != nil {
			fmt.Fprintf(&b, " (at %s)", m.Place.Name)
		}
		if m.Text != "" {
			b.WriteString(" " + strings.ReplaceAll(m.Text, "\n", "\n  "))
		}
		b.WriteString("\n")
		for _, f := range m.Files {
			kind := "file"
			switch {
			case strings.HasPrefix(f.Mime, "image/"):
				kind = "photo"
			case strings.HasPrefix(f.Mime, "video/"):
				kind = "video"
			case strings.HasPrefix(f.Mime, "audio/"):
				kind = "recording"
			}
			fmt.Fprintf(&b, "  %s %s (%s)\n", kind, f.ID, f.Name)
		}
	}
	merging := day.Entry.Exists && !rewrite
	if merging {
		b.WriteString("The entry as it stands. They may have edited it, so keep what is there, in their wording, and work the new notes in where they belong:\n\n" + day.Entry.Text + "\n\n")
		b.WriteString("New since then, each with the time it was added:\n")
		for _, m := range day.Material {
			if m.Pending {
				piece(m)
			}
		}
		b.WriteString("\nWhat the entry was written from before, for reference:\n")
		for _, m := range day.Material {
			if !m.Pending {
				piece(m)
			}
		}
	} else {
		b.WriteString("What they noted, in order, each with the time it was added:\n")
		for _, m := range day.Material {
			piece(m)
		}
	}
	b.WriteString("\nYou cannot see the photos, videos and recordings: they are listed by id and file name. Say nothing about what one shows beyond what the person wrote next to it.\n")
	if report = strings.TrimSpace(report); report != "" {
		b.WriteString("\nTheir work that day, from their work report. It is context: if work mattered to the day, give it a sentence or two in their words; do not list it.\n\n" + cut(report, 6000) + "\n")
	}
	how := style.Instructions
	if how == "" {
		how = defaultJournalStyle
	}
	b.WriteString("\nHow they want it written:\n" + how + "\n")
	if len(examples) > 0 {
		b.WriteString("\nEntries they wrote before, as examples of their voice. Match the tone, the length and the form; take none of their content:\n")
		for _, x := range examples {
			b.WriteString("\n---\n" + x.Text + "\n")
		}
		b.WriteString("---\n")
	}
	b.WriteString(`
Rules:
- Only what the notes support. No invented events, feelings, people or places.
- Markdown. A first line "# " with a short title is optional; then the entry. No preamble and no explanation of what you did.
- To place a photo or a video in the entry, put it alone on a line where it belongs, as ![a short caption](its id), for example ![the harbour at dusk](att_0123abcd). Each at most once. Any you leave out is shown after the entry.
`)
	if len(around) > 0 {
		b.WriteString("- Name the place or the weather only where it belongs to what they noted. Leaving both out is fine: the page shows them above the entry. Read no mood or event into them.\n")
	}
	return b.String()
}

// cleanDraft takes the wrapping off what a model answered and drops a figure
// that names a file the day does not have.
func cleanDraft(text string, day JournalDay) string {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		if _, rest, ok := strings.Cut(text, "\n"); ok {
			text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "```"))
		}
	}
	has := map[string]bool{}
	for _, m := range day.Material {
		for _, f := range m.Files {
			has[f.ID] = true
		}
	}
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if m := figureRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil && !has[m[2]] {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// draftJournal has the hub's model write a day's entry from its material: a
// first one, the new material worked into the one there is, or (rewrite) a
// new one from everything.
func draftJournal(cfg Config, date string, rewrite bool) (JournalDay, error) {
	day := readJournalDay(date, "")
	if len(day.Material) == 0 {
		return day, fail("add a line, a photo or a clip to the day first", "there is nothing on %s to write from.", date)
	}
	if day.Entry.Exists && day.Pending == 0 && !rewrite {
		return day, fail("to have it written anew from everything, ask for a rewrite", "the entry for %s already holds all there is.", date)
	}
	if journalWriter(cfg) == "" {
		return day, fail("connect an AI of your own over MCP with the journal scope, or set review_cmd, or let a device lend its model (summarizer_device)",
			"no model is set up here to write the journal.")
	}
	if day.WeatherDue && refreshWeather(date) == nil {
		now := readJournalDay(date, "")
		day.Places, day.Weather = now.Places, now.Weather
	}
	style := loadJournalStyle()
	report := ""
	if !style.SkipReport {
		raw, _ := os.ReadFile(reportPath(date))
		report = string(raw)
	}
	examples := append(append([]StyleSample{}, style.Samples...), markedEntries(date)...)
	text, err := journalModel(cfg, journalPrompt(date, day, style, examples, report, rewrite))
	if err != nil {
		return day, err
	}
	if text = cleanDraft(text, day); text == "" {
		return day, fail("try again", "the model wrote nothing.")
	}
	action := "written"
	if day.Entry.Exists {
		action = "rewritten"
		if !rewrite {
			action = "appended"
		}
	}
	version := day.Entry.Version
	return writeJournal(date, journalWrite{Text: text, IfVersion: &version, By: byAI, Action: action})
}

// ---- search ----

type JournalHit struct {
	Date  string   `json:"date"`
	Title string   `json:"title,omitempty"`
	Lines []string `json:"lines"`
	URL   string   `json:"url,omitempty"`
}

func searchJournal(query string, limit int, base string) []JournalHit {
	words := strings.Fields(strings.ToLower(query))
	hits := []JournalHit{}
	if len(words) == 0 {
		return hits
	}
	for _, date := range journalDates() {
		d := readJournalDay(date, base)
		// A line that places a photo is searched and shown by its caption.
		var lines []string
		for _, line := range strings.Split(d.Entry.Text, "\n") {
			if m := figureRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				line = m[1]
			}
			lines = append(lines, strings.TrimLeft(line, "# "))
		}
		for _, m := range d.Material {
			lines = append(lines, strings.Split(m.Text, "\n")...)
		}
		lower := strings.ToLower(strings.Join(lines, "\n"))
		all := true
		for _, w := range words {
			all = all && strings.Contains(lower, w)
		}
		if !all {
			continue
		}
		h := JournalHit{Date: date, Title: d.Entry.Title, Lines: []string{}, URL: d.URL}
		for _, line := range lines {
			l := strings.ToLower(line)
			for _, w := range words {
				if strings.Contains(l, w) && len(h.Lines) < 3 && strings.TrimSpace(line) != "" && strings.TrimSpace(line) != d.Entry.Title {
					h.Lines = append(h.Lines, cut(strings.TrimSpace(line), 200))
					break
				}
			}
		}
		hits = append(hits, h)
		if limit > 0 && len(hits) >= limit {
			break
		}
	}
	return hits
}

// ---- files ----

// isClip reports whether a file is one the journal lets be larger: a video
// or a recording.
func isClip(mimeType, name string) bool {
	if strings.HasPrefix(mimeType, "video/") || strings.HasPrefix(mimeType, "audio/") {
		return true
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".mov", ".m4v", ".webm", ".m4a", ".mp3", ".wav", ".aac":
		return true
	}
	return false
}

// saveJournalFile stores a file for the journal: a clip of up to
// maxJournalClip, anything else as large as any attachment.
func saveJournalFile(name, mimeType string, w http.ResponseWriter, r *http.Request, by string) (AttachmentMeta, error) {
	limit := int64(maxAttachment)
	if isClip(mimeType, name) {
		limit = maxJournalClip
	}
	m, err := saveAttachmentUpTo(name, mimeType, http.MaxBytesReader(w, r.Body, limit+1), by, limit)
	if err != nil {
		return m, err
	}
	if m.Size > maxAttachment && !isClip(m.Mime, "") {
		_ = os.RemoveAll(attachDir(m.ID))
		return m, &CLIError{Msg: "the file is larger than 25 MB and is not a video or a recording.", Code: exitFailure, HTTP: http.StatusRequestEntityTooLarge}
	}
	markUse(m.ID, useJournal)
	m.Use = useJournal
	return m, nil
}

// ---- routes ----

func journalRoutes(mux *hubMux) {
	placeRoutes(mux)
	day := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		date, err := journalDate(r.PathValue("date"))
		if err != nil {
			sendErr(w, err)
			return "", false
		}
		return date, true
	}
	base := func(r *http.Request) string { return requestBase(r, loadConfig()) }

	mux.scoped("GET /api/journal", "journal:read", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		limit := 60
		fmt.Sscan(q.Get("limit"), &limit)
		sendJSON(w, 200, map[string]any{"days": listJournal(q.Get("from"), q.Get("to"), min(max(limit, 1), 400), base(r)), "today": time.Now().Format(dateFmt)})
	})
	mux.scoped("GET /api/journal/{date}", "journal:read", func(w http.ResponseWriter, r *http.Request) {
		date, ok := day(w, r)
		if !ok {
			return
		}
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"day": readJournalDay(date, base(r)), "writer": journalWriter(cfg), "has_report": fileExists(reportPath(date))})
	})
	mux.scoped("POST /api/journal/{date}/material", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		date, ok := day(w, r)
		if !ok {
			return
		}
		var body struct {
			Text  string   `json:"text"`
			Files []string `json:"attachment_ids"`
			Place *Place   `json:"place"`
			Key   string   `json:"idempotency_key"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		if body.Key == "" {
			body.Key = r.Header.Get("Idempotency-Key")
		}
		m, added, err := addMaterial(date, body.Text, body.Files, body.Place, body.Key, actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		m.Files = linkedFiles(m.Files, base(r))
		sendJSON(w, 200, map[string]any{"ok": true, "added": added, "material": m, "day": readJournalDay(date, base(r))})
	})
	mux.scoped("PUT /api/journal/{date}", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		date, ok := day(w, r)
		if !ok {
			return
		}
		var body struct {
			Text      string    `json:"text_md"`
			IfVersion *int      `json:"if_version"`
			Used      *[]string `json:"used_material_ids"`
			Unused    []string  `json:"unused_material_ids"`
			Tags      *[]string `json:"tags"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		in := journalWrite{Text: body.Text, IfVersion: body.IfVersion, Unused: body.Unused, Tags: body.Tags, By: actorOf(r)}
		if body.Used != nil {
			in.Used = append([]string{}, *body.Used...)
		}
		if _, err := writeJournal(date, in); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "day": readJournalDay(date, base(r))})
	})
	mux.scoped("POST /api/journal/files", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		m, err := saveJournalFile(r.URL.Query().Get("name"), r.Header.Get("Content-Type"), w, r, actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		ref := m.ref()
		ref.URL = journalFileURL(base(r), m.ID)
		sendJSON(w, 200, map[string]any{"ok": true, "attachment": ref})
	})
	// The journal's files have an address of their own: the page keeps no
	// copy of them for offline use, and a video is asked for in ranges.
	mux.scoped("GET /api/journal/files/{id}", "journal:read", func(w http.ResponseWriter, r *http.Request) {
		m, ok := attachmentMeta(r.PathValue("id"))
		if !ok || m.Use != useJournal {
			http.NotFound(w, r)
			return
		}
		serveAttachment(w, r, m)
	})

	// Taking something out of the journal is done only by the user, on the page.
	mux.HandleFunc("DELETE /api/journal/{date}/material/{id}", func(w http.ResponseWriter, r *http.Request) {
		date, ok := day(w, r)
		if !ok {
			return
		}
		if err := removeMaterial(date, r.PathValue("id")); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "day": readJournalDay(date, base(r))})
	})
	mux.HandleFunc("DELETE /api/journal/{date}", func(w http.ResponseWriter, r *http.Request) {
		date, ok := day(w, r)
		if !ok {
			return
		}
		if err := removeJournalEntry(date, byYou); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "day": readJournalDay(date, base(r))})
	})
	mux.scoped("PUT /api/journal/{date}/sample", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		date, ok := day(w, r)
		if !ok {
			return
		}
		var body struct {
			On bool `json:"on"`
		}
		err := readBody(r, &body)
		if err == nil {
			err = markJournalSample(date, body.On)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		auditToken(r, "journal.sample", date, fmt.Sprintf("example: %v", body.On))
		sendJSON(w, 200, map[string]any{"ok": true, "day": readJournalDay(date, base(r))})
	})
	// The hub's own model writes the entry. It takes as long as the model does.
	mux.scoped("POST /api/journal/{date}/draft", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		date, ok := day(w, r)
		if !ok {
			return
		}
		var body struct {
			Rewrite bool `json:"rewrite"`
		}
		err := readBody(r, &body)
		if err == nil {
			_, err = draftJournal(loadConfig(), date, body.Rewrite)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		auditToken(r, "journal.draft", date, "asked the hub's model to write the entry")
		sendJSON(w, 200, map[string]any{"ok": true, "day": readJournalDay(date, base(r))})
	})
	mux.scoped("GET /api/journal-style", "journal:read", func(w http.ResponseWriter, r *http.Request) {
		s := loadJournalStyle()
		marked := []map[string]string{}
		for _, x := range markedEntries("") {
			marked = append(marked, map[string]string{"date": x.ID, "excerpt": journalExcerpt(x.Text, 80)})
		}
		sendJSON(w, 200, map[string]any{"instructions": s.Instructions, "samples": s.Samples, "use_report": !s.SkipReport, "use_weather": !s.SkipWeather, "marked": marked,
			"default": defaultJournalStyle, "writer": journalWriter(loadConfig()),
			"limits": map[string]int{"instructions": maxStyleChars, "samples": maxSamples, "sample": maxSampleChars}})
	})
	mux.scoped("PUT /api/journal-style", "journal:write", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Instructions *string        `json:"instructions"`
			Samples      *[]StyleSample `json:"samples"`
			UseReport    *bool          `json:"use_report"`
			UseWeather   *bool          `json:"use_weather"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		s, err := patchJournalStyle(stylePatch{Instructions: body.Instructions, Samples: body.Samples, UseReport: body.UseReport, UseWeather: body.UseWeather})
		if err != nil {
			sendErr(w, err)
			return
		}
		auditToken(r, "journal.style", "", fmt.Sprintf("%d characters of instructions, %d example(s)", len([]rune(s.Instructions)), len(s.Samples)))
		sendJSON(w, 200, map[string]any{"ok": true, "instructions": s.Instructions, "samples": s.Samples, "use_report": !s.SkipReport, "use_weather": !s.SkipWeather})
	})
}

// ---- tools ----

const journalInstructions = `

The journal (tools named *journal*, for a token that was given the journal scope) is the user's private diary, apart from the work reports. During a day they drop in material: a line, photos, a clip. When they ask you to write a day up ("整理成今天的日记", "write up yesterday"), call get_journal_day for that day, look at its photos with get_journal_photo (you cannot watch a video: go by what they wrote next to it), and save the entry with write_journal. Write it the way the answer's "style" says: their instructions, and their earlier entries as examples of their voice. First person, their language, only what the material supports. Place a photo or a video in the text as ![a short caption](att_…) alone on a line. If an entry is already there, they may have edited it: keep their words, work the new material in, and pass the version you read as if_version. When they tell you something to remember about a day, or hand you a picture for it, add_journal_material files it for later. An entry, like a brief, can carry a few topics (tags: travel, family, reading): give them to write_journal, or to set_journal_tags for an entry that is already written; read list_tags first and reuse the user's own topics, one to three per entry, and none when nothing fits. Nothing from the journal goes into a brief, a note or a work report unless they ask.`

func journalTools() []mcpTool {
	dateArg := schemaString("Any day that has begun, however long ago, as YYYY-MM-DD; the words today and yesterday are understood too. Default today.")
	return []mcpTool{
		{
			Name:  "add_journal_material",
			Title: "Drop something into a day of the journal",
			Description: "File a line, photos or a clip under a day of the user's private journal, to be written up later. " +
				"Use it when the user tells you something about their day that they want kept (\"今天带孩子去了海边\"), or hands you a picture for it. It is not the entry: that is write_journal, when they ask for the day to be written up. " +
				"Files are uploaded first with upload_attachment, then named here. With place, it also says where they were; a place alone, with no text and no files, is given to the day itself. Only a place they told you, never a guess.",
			Scopes: []string{"journal:write"},
			Schema: schemaObject(props{
				"text":           schemaString("What they said, in their words. A few lines at most."),
				"attachment_ids": schemaList(schemaString("An id from upload_attachment."), "Photos, a video or a recording that belong to it. May be given without text."),
				"place": map[string]any{"type": "object", "description": "Where they were, as they call it. A place used before is known by its name. With a position the day also gets the weather there; for a town, give the town's.",
					"properties": props{"name": schemaString("e.g. 上海, home, the cabin."), "lat": map[string]any{"type": "number"}, "lon": map[string]any{"type": "number"}}, "required": []string{"name"}},
				"date":            dateArg,
				"idempotency_key": schemaString("Any string unique to this request, so that a retry does not add it twice."),
			}),
			Idempotent: true,
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Text  string   `json:"text"`
					Files []string `json:"attachment_ids"`
					Place *Place   `json:"place"`
					Date  string   `json:"date"`
					Key   string   `json:"idempotency_key"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := journalDate(in.Date)
				if err != nil {
					return nil, err
				}
				if in.Place != nil && strings.TrimSpace(in.Text) == "" && len(in.Files) == 0 {
					if err := addDayPlace(date, in.Place, c.by); err != nil {
						return nil, err
					}
					d := readJournalDay(date, c.base)
					return map[string]any{"added": true, "date": date, "places": d.Places, "url": d.URL}, nil
				}
				m, added, err := addMaterial(date, in.Text, in.Files, in.Place, in.Key, c.by)
				if err != nil {
					return nil, err
				}
				d := readJournalDay(date, c.base)
				return map[string]any{"added": added, "material_id": m.ID, "date": date, "pending": d.Pending, "url": d.URL}, nil
			},
		},
		{
			Name:        "list_journal",
			Title:       "List the days of the journal",
			Description: "The days of the user's journal that hold an entry or material, the latest first, each with how many pieces are not written up yet (pending). Use it to find which days to write up, or what they wrote about a period.",
			Scopes:      []string{"journal:read"},
			ReadOnly:    true,
			Schema: schemaObject(props{
				"from":  schemaString("First day, YYYY-MM-DD."),
				"to":    schemaString("Last day, YYYY-MM-DD."),
				"limit": map[string]any{"type": "integer", "description": "How many days at most. Default 30."},
			}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					From, To string
					Limit    int
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Limit <= 0 {
					in.Limit = 30
				}
				return map[string]any{"days": listJournal(in.From, in.To, min(in.Limit, 200), c.base), "today": time.Now().Format(dateFmt)}, nil
			},
		},
		{
			Name:  "get_journal_day",
			Title: "Read a day of the journal",
			Description: "A day of the user's journal: the entry as it stands (with its version), every piece of material with its files, which pieces are not in the entry yet (pending), and how the user wants it written (style: their instructions and earlier entries as examples). " +
				"With days:read as well, and unless the user switched it off, the day's work report comes along as context. With briefs:read, briefs lists the briefs whose dates cover the day " +
				"(the plan of a trip, for one): read one with get_brief when it helps to say what the day was. places and weather, when the day has them, are background: name them only where they belong to what happened, and read no mood into them. Read this before write_journal.",
			Scopes:   []string{"journal:read"},
			ReadOnly: true,
			Schema:   schemaObject(props{"date": dateArg}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Date string `json:"date"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := journalDate(in.Date)
				if err != nil {
					return nil, err
				}
				day := readJournalDay(date, c.base)
				if day.WeatherDue && refreshWeather(date) == nil {
					day = readJournalDay(date, c.base)
				}
				res := map[string]any{"day": day, "style": writerStyle(date)}
				switch raw, rerr := os.ReadFile(reportPath(date)); {
				case loadJournalStyle().SkipReport:
					res["work_report"] = map[string]any{"included": false, "why": "the user keeps the work report out of the journal"}
				case !c.tok.can("days:read"):
					res["work_report"] = map[string]any{"included": false, "why": "this token does not read the days (days:read)"}
				case rerr != nil:
					res["work_report"] = map[string]any{"included": false, "why": "there is no report for that day"}
				default:
					res["work_report"] = map[string]any{"included": true, "text_md": cut(string(raw), 8000),
						"use": "context only: a sentence or two if work mattered to the day; never a list of it"}
				}
				// What was planned for the day: the briefs whose dates cover
				// it, a trip's plan for one. Only for a token that reads briefs.
				if c.tok.can("briefs:read") {
					if on := briefsOn(date); len(on) > 0 {
						res["briefs"] = on
					}
				}
				return res, nil
			},
		},
		{
			Name:  "get_journal_photo",
			Title: "Look at a photo of the journal",
			Description: "Hands you one photo of the journal's material as a picture, so that you can write about what it shows. Give the id of a file from get_journal_day. " +
				"Only pictures: a video or a recording cannot be shown to you.",
			Scopes:   []string{"journal:read"},
			ReadOnly: true,
			Schema:   schemaObject(props{"attachment_id": schemaString("The file's id, att_….")}, "attachment_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID string `json:"attachment_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				m, ok := attachmentMeta(strings.TrimSpace(in.ID))
				if !ok || m.Use != useJournal {
					return nil, fail("the ids are in get_journal_day", "the journal has no file %q.", in.ID)
				}
				if !strings.HasPrefix(m.Mime, "image/") {
					return nil, fail("go by what the user wrote next to it", "%s is %s, not a picture, and cannot be shown to you.", m.Name, m.Mime)
				}
				if m.Size > maxInlinePhoto {
					return nil, fail("go by what the user wrote next to it", "%s is %d MB, too large to hand over as a picture.", m.Name, m.Size>>20)
				}
				raw, err := os.ReadFile(attachData(m.ID))
				if err != nil {
					return nil, err
				}
				ref := m.ref()
				ref.URL = journalFileURL(c.base, m.ID)
				return withContent{result: map[string]any{"attachment": ref, "taken_or_added": m.Created},
					content: []map[string]any{{"type": "image", "data": base64.StdEncoding.EncodeToString(raw), "mimeType": m.Mime}}}, nil
			},
		},
		{
			Name:  "write_journal",
			Title: "Write a day's journal entry",
			Description: "Save the entry for a day of the user's journal, written from its material in the way get_journal_day's style says. Markdown: an optional first line \"# title\", then the entry; a photo or video on a line of its own as ![caption](att_…). " +
				"When the day already has an entry, pass the version you read as if_version, and keep what the user wrote: the earlier text stays in the entry's history either way. " +
				"Only when the user asked for the day to be written up.",
			Scopes: []string{"journal:write"},
			Schema: schemaObject(props{
				"date":              dateArg,
				"text_md":           schemaString("The whole entry, as Markdown."),
				"if_version":        map[string]any{"type": "integer", "description": "The entry's version as you read it. Needed when the day already has an entry."},
				"used_material_ids": schemaList(schemaString("A material id, mat_…."), "The pieces the entry now covers. Leave out when it covers all of them."),
				"tags":              schemaList(schemaString("A topic, e.g. travel, family, reading. Without the #."), "The entry's topics, replacing the ones it has. Leave out to keep them. Reuse the user's own topics (list_tags) before making a new one."),
			}, "text_md"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Date      string    `json:"date"`
					Text      string    `json:"text_md"`
					IfVersion *int      `json:"if_version"`
					Used      *[]string `json:"used_material_ids"`
					Tags      *[]string `json:"tags"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := journalDate(in.Date)
				if err != nil {
					return nil, err
				}
				w := journalWrite{Text: in.Text, IfVersion: in.IfVersion, Tags: in.Tags, By: c.by}
				if in.Used != nil && len(*in.Used) > 0 {
					w.Used = *in.Used
				}
				if _, err := writeJournal(date, w); err != nil {
					return nil, err
				}
				d := readJournalDay(date, c.base)
				return map[string]any{"saved": true, "date": date, "version": d.Entry.Version, "pending": d.Pending, "tags": d.Entry.Tags, "url": d.URL}, nil
			},
		},
	}
}

// stylePatch is a change to how the journal is written: only what is set
// changes.
type stylePatch struct {
	Instructions *string        `json:"instructions,omitempty"`
	Samples      *[]StyleSample `json:"samples,omitempty"`
	UseReport    *bool          `json:"use_report,omitempty"`
	UseWeather   *bool          `json:"use_weather,omitempty"`
}

// styleView is the style as a route answers it and a command prints it.
type styleView struct {
	Instructions string        `json:"instructions"`
	Samples      []StyleSample `json:"samples"`
	UseReport    bool          `json:"use_report"`
	UseWeather   bool          `json:"use_weather"`
}

func (s JournalStyle) view() styleView {
	return styleView{Instructions: s.Instructions, Samples: s.Samples, UseReport: !s.SkipReport, UseWeather: !s.SkipWeather}
}

func patchJournalStyle(p stylePatch) (JournalStyle, error) {
	s := loadJournalStyle()
	if p.Instructions != nil {
		s.Instructions = *p.Instructions
	}
	if p.Samples != nil {
		// A sample that is kept is named by its id; its text is the one on file.
		old := map[string]StyleSample{}
		for _, x := range s.Samples {
			old[x.ID] = x
		}
		s.Samples = nil
		for _, x := range *p.Samples {
			if kept, ok := old[x.ID]; ok && x.ID != "" {
				s.Samples = append(s.Samples, kept)
			} else {
				x.ID = ""
				s.Samples = append(s.Samples, x)
			}
		}
	}
	if p.UseReport != nil {
		s.SkipReport = !*p.UseReport
	}
	if p.UseWeather != nil {
		s.SkipWeather = !*p.UseWeather
	}
	return saveJournalStyle(s)
}

// ---- commands ----

// journalStore is the journal as a command reaches it: the files of this
// hub, or, on a collector, the routes of the hub it sends to. The same
// command does the same thing from either, as far as the machine's token goes.
type journalStore struct{ cfg Config }

func openJournal() journalStore { return journalStore{loadConfig()} }

func (j journalStore) remote() bool { return j.cfg.joined() }

func (j journalStore) list(from, to string) ([]JournalSummary, error) {
	if !j.remote() {
		return listJournal(from, to, 400, baseURL(j.cfg)), nil
	}
	var out struct {
		Days []JournalSummary `json:"days"`
	}
	q := url.Values{"from": {from}, "to": {to}, "limit": {"400"}}
	err := hubCall(j.cfg, "GET", "/api/journal?"+q.Encode(), nil, &out, time.Minute)
	if out.Days == nil {
		out.Days = []JournalSummary{}
	}
	return out.Days, err
}

func (j journalStore) day(date string) (JournalDay, error) {
	if !j.remote() {
		return readJournalDay(date, baseURL(j.cfg)), nil
	}
	var out struct {
		Day JournalDay `json:"day"`
	}
	err := hubCall(j.cfg, "GET", "/api/journal/"+date, nil, &out, time.Minute)
	return out.Day, err
}

// add drops a line and files into a day. The files are this machine's.
func (j journalStore) add(date, text string, paths []string, place *Place) (Material, JournalDay, error) {
	var ids []string
	for _, path := range paths {
		if j.remote() {
			ref, err := hubUpload(j.cfg, "/api/journal/files", path)
			if err != nil {
				return Material{}, JournalDay{}, err
			}
			ids = append(ids, ref.ID)
			continue
		}
		f, err := os.Open(expandPath(path))
		if err != nil {
			return Material{}, JournalDay{}, err
		}
		limit := int64(maxAttachment)
		if isClip("", path) {
			limit = maxJournalClip
		}
		m, err := saveAttachmentUpTo(filepath.Base(path), "", f, cliAuthor(), limit)
		f.Close()
		if err != nil {
			return Material{}, JournalDay{}, err
		}
		ids = append(ids, m.ID)
	}
	if j.remote() {
		var out struct {
			Material Material   `json:"material"`
			Day      JournalDay `json:"day"`
		}
		err := hubCall(j.cfg, "POST", "/api/journal/"+date+"/material", map[string]any{"text": text, "attachment_ids": ids, "place": place}, &out, time.Minute)
		return out.Material, out.Day, err
	}
	m, _, err := addMaterial(date, text, ids, place, "", cliAuthor())
	if err != nil {
		return Material{}, JournalDay{}, err
	}
	return m, readJournalDay(date, baseURL(j.cfg)), nil
}

// place gives the day a place without any material.
func (j journalStore) place(date string, p *Place) (JournalDay, error) {
	if !j.remote() {
		if err := addDayPlace(date, p, cliAuthor()); err != nil {
			return JournalDay{}, err
		}
		return readJournalDay(date, baseURL(j.cfg)), nil
	}
	var out struct {
		Day JournalDay `json:"day"`
	}
	err := hubCall(j.cfg, "POST", "/api/journal/"+date+"/places", p, &out, time.Minute)
	return out.Day, err
}

// withWeather reads the weather a day is still missing. Without it, the day
// is shown as it is.
func (j journalStore) withWeather(d JournalDay) JournalDay {
	if !d.WeatherDue {
		return d
	}
	if !j.remote() {
		_ = refreshWeather(d.Date)
		return readJournalDay(d.Date, baseURL(j.cfg))
	}
	var out struct {
		Day JournalDay `json:"day"`
	}
	if hubCall(j.cfg, "POST", "/api/journal/"+d.Date+"/weather", map[string]any{}, &out, time.Minute) != nil {
		return d
	}
	return out.Day
}

// write saves a day's entry as given. From a collector it says which
// version it replaces, as everyone who is not at the hub has to.
func (j journalStore) write(date, text string, tags *[]string) (JournalDay, error) {
	if !j.remote() {
		return writeJournal(date, journalWrite{Text: text, Tags: tags, By: cliAuthor()})
	}
	cur, err := j.day(date)
	if err != nil {
		return JournalDay{}, err
	}
	var out struct {
		Day JournalDay `json:"day"`
	}
	body := map[string]any{"text_md": text, "if_version": cur.Entry.Version}
	if tags != nil {
		body["tags"] = *tags
	}
	err = hubCall(j.cfg, "PUT", "/api/journal/"+date, body, &out, time.Minute)
	return out.Day, err
}

// setTags changes the topics of a day's entry.
func (j journalStore) setTags(date string, tags []string) (JournalDay, error) {
	if !j.remote() {
		return setJournalTags(date, tags, cliAuthor())
	}
	var out struct {
		Day JournalDay `json:"day"`
	}
	if tags == nil {
		tags = []string{}
	}
	err := hubCall(j.cfg, "PUT", "/api/journal/"+date+"/tags", map[string]any{"tags": tags}, &out, time.Minute)
	return out.Day, err
}

// draft has the hub's model write the entry. It takes as long as the model.
func (j journalStore) draft(date string, rewrite bool) (JournalDay, error) {
	if !j.remote() {
		return draftJournal(j.cfg, date, rewrite)
	}
	var out struct {
		Day JournalDay `json:"day"`
	}
	err := hubCall(j.cfg, "POST", "/api/journal/"+date+"/draft", map[string]any{"rewrite": rewrite}, &out, 20*time.Minute)
	return out.Day, err
}

func (j journalStore) style() (styleView, error) {
	if !j.remote() {
		return loadJournalStyle().view(), nil
	}
	var out styleView
	err := hubCall(j.cfg, "GET", "/api/journal-style", nil, &out, time.Minute)
	return out, err
}

func (j journalStore) setStyle(p stylePatch) (styleView, error) {
	if !j.remote() {
		s, err := patchJournalStyle(p)
		return s.view(), err
	}
	var out styleView
	err := hubCall(j.cfg, "PUT", "/api/journal-style", p, &out, time.Minute)
	return out, err
}

func journalCommands() []*Cmd {
	dateOpt := Opt{Name: "date", Value: "date", Summary: "The day, any that has begun: YYYY-MM-DD, or the word today or yesterday. Default today."}
	readText := func(c *Ctx, i int) (string, error) {
		if path := c.Str("file"); path != "" {
			raw, err := os.ReadFile(expandPath(path))
			return string(raw), err
		}
		if c.Arg(i) == "-" {
			raw, err := os.ReadFile("/dev/stdin")
			return string(raw), err
		}
		return strings.Join(c.Args[min(i, len(c.Args)):], " "), nil
	}
	const anywhere = " On a collector it is done on the hub, when the hub lets this machine use the journal."
	return []*Cmd{
		{
			Path:       []string{"journal", "add"},
			Summary:    "Drop a line or files into a day of the journal, to be written up later.",
			Discussion: "The journal is the user's own diary, apart from the work reports. What is dropped in waits until the entry is written: by an agent, by `daybook journal draft`, or by hand." + anywhere,
			Args:       []Arg{{Name: "text", Summary: "What happened, in a line or a few.", Optional: true, Rest: true}},
			Opts: []Opt{dateOpt, {Name: "attach", Value: "path", Summary: "A photo, a video or a recording that belongs to it. Repeat for several.", Repeat: true},
				{Name: "place", Value: "name", Summary: "Where you were. With no text and no file, it is given to the day itself. A place whose position is known brings the day's weather along."},
				{Name: "at", Value: "lat,lon", Summary: "The position of --place, e.g. 31.22,121.46. Needed once per place; kept to about a kilometre."}},
			Examples: []string{`daybook journal add "Hot pot with Lin, then the sunset from the bridge"`, `daybook journal add --attach ~/Pictures/bridge.jpg --date yesterday`, `daybook journal add "First snow" --place Sapporo --at 43.06,141.35`},
			Run: func(c *Ctx) (any, string, error) {
				date, err := journalDate(c.Str("date"))
				if err != nil {
					return nil, "", err
				}
				place, err := placeArg(c.Str("place"), c.Str("at"))
				if err != nil {
					return nil, "", err
				}
				if place != nil && len(c.Args) == 0 && len(c.List("attach")) == 0 {
					d, err := openJournal().place(date, place)
					if err != nil {
						return nil, "", err
					}
					return map[string]any{"ok": true, "date": date, "places": d.Places}, date + " is now at " + place.Name + ".", nil
				}
				m, d, err := openJournal().add(date, strings.Join(c.Args, " "), c.List("attach"), place)
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "material": m, "date": date, "pending": d.Pending},
					fmt.Sprintf("Added to %s. %d piece(s) wait to be written up: daybook journal draft --date %s", date, d.Pending, date), nil
			},
		},
		{
			Path:    []string{"journal", "list"},
			Summary: "List the days of the journal, the latest first.",
			Opts:    []Opt{{Name: "from", Value: "date", Summary: "First day."}, {Name: "to", Value: "date", Summary: "Last day."}},
			Run: func(c *Ctx) (any, string, error) {
				days, err := openJournal().list(c.Str("from"), c.Str("to"))
				if err != nil {
					return nil, "", err
				}
				if len(days) == 0 {
					return map[string]any{"days": days}, "The journal is empty. `daybook journal add \"…\"` drops a first line into today.", nil
				}
				var b strings.Builder
				for _, d := range days {
					what := "material only"
					if d.HasEntry {
						what = cut(d.Title+" "+d.Excerpt, 70)
					}
					fmt.Fprintf(&b, "%s  %s", d.Date, strings.TrimSpace(what))
					if d.Pending > 0 {
						fmt.Fprintf(&b, "  (%d not written up)", d.Pending)
					}
					b.WriteString("\n")
				}
				return map[string]any{"days": days}, strings.TrimRight(b.String(), "\n"), nil
			},
		},
		{
			Path:    []string{"journal", "show"},
			Summary: "Print a day of the journal: its entry and its material.",
			Args:    []Arg{{Name: "date", Summary: "The day. Default today.", Optional: true}},
			Run: func(c *Ctx) (any, string, error) {
				date, err := journalDate(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				j := openJournal()
				d, err := j.day(date)
				if err != nil {
					return nil, "", err
				}
				d = j.withWeather(d)
				var b strings.Builder
				if around := aroundLines(d); len(around) > 0 {
					b.WriteString(strings.Join(around, "\n") + "\n\n")
				}
				if d.Entry.Exists {
					b.WriteString(d.Entry.Text + "\n")
					if len(d.Entry.Tags) > 0 {
						b.WriteString("\n#" + strings.Join(d.Entry.Tags, " #") + "\n")
					}
				} else {
					b.WriteString("No entry for " + date + " yet.\n")
				}
				if len(d.Material) > 0 {
					b.WriteString("\nMaterial:\n")
				}
				for _, m := range d.Material {
					mark := " "
					if m.Pending {
						mark = "+"
					}
					fmt.Fprintf(&b, "%s %s  %s  %s", mark, m.ID, m.Time.Local().Format("15:04"), strings.ReplaceAll(m.Text, "\n", " "))
					if m.Place != nil {
						b.WriteString("  @ " + m.Place.Name)
					}
					for _, f := range m.Files {
						b.WriteString("  [" + f.Name + "]")
					}
					b.WriteString("\n")
				}
				if d.Pending > 0 {
					b.WriteString("+ not in the entry yet\n")
				}
				return map[string]any{"day": d}, strings.TrimRight(b.String(), "\n"), nil
			},
		},
		{
			Path:       []string{"journal", "write"},
			Summary:    "Save a day's entry as given: the text, a file, or - for standard input.",
			Discussion: "The entry is Markdown. A photo of the day is placed with a line of its own: ![caption](att_…). What was there before is kept in the entry's history.",
			Args:       []Arg{{Name: "text", Summary: "The entry, or - to read it from standard input.", Optional: true, Rest: true}},
			Opts: []Opt{dateOpt, {Name: "file", Value: "path", Summary: "Read the entry from this file."},
				{Name: "tag", Value: "tag", Summary: "A topic of the entry. Repeat for more. Given at all, they replace the ones it has.", Repeat: true}},
			Examples: []string{"daybook journal write --file entry.md --date 2026-12-29 --tag travel", "pbpaste | daybook journal write -"},
			Run: func(c *Ctx) (any, string, error) {
				date, err := journalDate(c.Str("date"))
				if err != nil {
					return nil, "", err
				}
				text, err := readText(c, 0)
				if err != nil {
					return nil, "", err
				}
				var tags *[]string
				if c.Has("tag") {
					list := c.List("tag")
					tags = &list
				}
				d, err := openJournal().write(date, text, tags)
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "day": d}, fmt.Sprintf("Saved the entry for %s (version %d).", date, d.Entry.Version), nil
			},
		},
		{
			Path:       []string{"journal", "tag"},
			Summary:    "Show, or set, the topics of a day's entry.",
			Discussion: "With tags, they replace the ones the entry has; with none, the ones it has are printed. `daybook tag list` shows every topic in use, `daybook tag show <tag>` what carries one." + anywhere,
			Args:       []Arg{{Name: "tag", Summary: "A topic, with or without the #.", Optional: true, Rest: true}},
			Opts:       []Opt{dateOpt, {Name: "clear", Summary: "Take every topic off the entry."}},
			Examples:   []string{"daybook journal tag travel family", "daybook journal tag --date 2026-12-29 --clear"},
			Run: func(c *Ctx) (any, string, error) {
				date, err := journalDate(c.Str("date"))
				if err != nil {
					return nil, "", err
				}
				j := openJournal()
				if len(c.Args) == 0 && !c.Has("clear") {
					d, err := j.day(date)
					if err != nil {
						return nil, "", err
					}
					if len(d.Entry.Tags) == 0 {
						return map[string]any{"date": date, "tags": []string{}}, "The entry for " + date + " has no topics.", nil
					}
					return map[string]any{"date": date, "tags": d.Entry.Tags}, "#" + strings.Join(d.Entry.Tags, " #"), nil
				}
				if len(c.Args) > 0 && c.Has("clear") {
					return nil, "", usageErr("", "give tags, or --clear, not both.")
				}
				d, err := j.setTags(date, c.Args)
				if err != nil {
					return nil, "", err
				}
				if len(d.Entry.Tags) == 0 {
					return map[string]any{"ok": true, "date": date, "tags": []string{}}, "The entry for " + date + " has no topics now.", nil
				}
				return map[string]any{"ok": true, "date": date, "tags": d.Entry.Tags}, "The entry for " + date + " is now #" + strings.Join(d.Entry.Tags, " #") + ".", nil
			},
		},
		{
			Path:       []string{"journal", "draft"},
			Summary:    "Have the hub's model write a day's entry from its material.",
			Discussion: "Needs a model on the hub or lent to it by a machine; the user's style and examples are followed." + anywhere,
			Opts:       []Opt{dateOpt, {Name: "rewrite", Summary: "Write it anew from all the material instead of adding to the entry there is."}},
			Examples:   []string{"daybook journal draft", "daybook journal draft --date yesterday --rewrite"},
			Run: func(c *Ctx) (any, string, error) {
				date, err := journalDate(c.Str("date"))
				if err != nil {
					return nil, "", err
				}
				d, err := openJournal().draft(date, c.Has("rewrite"))
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "day": d}, d.Entry.Text, nil
			},
		},
		{
			Path:       []string{"journal", "style"},
			Summary:    "Show, or set, how the journal is to be written.",
			Discussion: "A few plain sentences: the person, the tense, the length, what to leave out. Examples of earlier entries are added with `daybook journal sample add`.",
			Args:       []Arg{{Name: "text", Summary: "The instructions, or - for standard input.", Optional: true, Rest: true}},
			Opts: []Opt{{Name: "file", Value: "path", Summary: "Read the instructions from this file."}, {Name: "report", Value: "on|off", Summary: "Whether whoever writes the journal may read the day's work report as context."},
				{Name: "weather", Value: "on|off", Summary: "Whether the hub asks Open-Meteo for the weather at a day's places (it is told a position about 10 km coarse, and the day)."}},
			Examples: []string{"daybook journal style", `daybook journal style "First person, past tense, two short paragraphs. No lists."`, "daybook journal style --report off"},
			Run: func(c *Ctx) (any, string, error) {
				text, err := readText(c, 0)
				if err != nil {
					return nil, "", err
				}
				var p stylePatch
				changed := false
				if strings.TrimSpace(text) != "" {
					p.Instructions, changed = &text, true
				}
				switch c.Str("report") {
				case "":
				case "on", "off":
					on := c.Str("report") == "on"
					p.UseReport, changed = &on, true
				default:
					return nil, "", usageErr("", "--report is on or off.")
				}
				switch c.Str("weather") {
				case "":
				case "on", "off":
					on := c.Str("weather") == "on"
					p.UseWeather, changed = &on, true
				default:
					return nil, "", usageErr("", "--weather is on or off.")
				}
				j := openJournal()
				var s styleView
				if changed {
					s, err = j.setStyle(p)
				} else {
					s, err = j.style()
				}
				if err != nil {
					return nil, "", err
				}
				how := s.Instructions
				if how == "" {
					how = "(none set; the default: " + defaultJournalStyle + ")"
				}
				var b strings.Builder
				b.WriteString(how + "\n\nThe work report is ")
				if s.UseReport {
					b.WriteString("given to whoever writes the journal, as context.\n")
				} else {
					b.WriteString("kept out of the journal.\n")
				}
				if s.UseWeather {
					b.WriteString("The weather at a day's places is read from Open-Meteo.\n")
				} else {
					b.WriteString("The weather is not read.\n")
				}
				for _, x := range s.Samples {
					fmt.Fprintf(&b, "example %s  %s  %d characters\n", x.ID, x.Title, len([]rune(x.Text)))
				}
				return s, strings.TrimRight(b.String(), "\n"), nil
			},
		},
		{
			Path:       []string{"journal", "sample", "add"},
			Summary:    "Give an entry you wrote before as an example of your voice.",
			Discussion: "Whoever writes the journal matches the examples in tone, length and form, and takes none of their content.",
			Args:       []Arg{{Name: "text", Summary: "The earlier entry, or - for standard input.", Optional: true, Rest: true}},
			Opts:       []Opt{{Name: "file", Value: "path", Summary: "Read it from this file."}, {Name: "title", Value: "text", Summary: "A name for it, e.g. its date."}},
			Examples:   []string{"daybook journal sample add --file 2024-03-02.md --title \"March 2024\""},
			Run: func(c *Ctx) (any, string, error) {
				text, err := readText(c, 0)
				if err != nil {
					return nil, "", err
				}
				if strings.TrimSpace(text) == "" {
					return nil, "", usageErr("daybook journal sample add --file old-entry.md", "the example is empty.")
				}
				j := openJournal()
				s, err := j.style()
				if err != nil {
					return nil, "", err
				}
				samples := append(append([]StyleSample{}, s.Samples...), StyleSample{Title: c.Str("title"), Text: text})
				if s, err = j.setStyle(stylePatch{Samples: &samples}); err != nil {
					return nil, "", err
				}
				added := s.Samples[len(s.Samples)-1]
				return map[string]any{"ok": true, "sample": added}, "Added as " + added.ID + ".", nil
			},
		},
		{
			Path:    []string{"journal", "sample", "rm"},
			Summary: "Take an example out.",
			Args:    []Arg{{Name: "id", Summary: "Its id (smp_…), as `daybook journal style` lists it."}},
			Run: func(c *Ctx) (any, string, error) {
				j := openJournal()
				s, err := j.style()
				if err != nil {
					return nil, "", err
				}
				keep := []StyleSample{}
				for _, x := range s.Samples {
					if x.ID != c.Arg(0) {
						keep = append(keep, x)
					}
				}
				if len(keep) == len(s.Samples) {
					return nil, "", fail("daybook journal style", "there is no example %q.", c.Arg(0))
				}
				if _, err := j.setStyle(stylePatch{Samples: &keep}); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Removed.", nil
			},
		},
	}
}
