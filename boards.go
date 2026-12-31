package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A board is a page of widgets. A widget says what to look up and how to
// show it, and holds no data: every time it is shown the numbers are read
// again, so a chart made once keeps up by itself. Widgets are usually written
// by an assistant from a sentence of the user's; Daybook checks them, draws
// them in the page's own style, and runs nothing they contain. The one kind
// that carries code, html, is shown in a frame that is cut off from the page,
// from the hub and from the network.

// MetricQuery asks for one metric over time.
type MetricQuery struct {
	Name     string `json:"name,omitempty"`
	Project  string `json:"project,omitempty"`
	Metric   string `json:"metric,omitempty"`
	Range    string `json:"range,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Bucket   string `json:"bucket,omitempty"`
	Agg      string `json:"agg,omitempty"`
	Weekdays []int  `json:"weekdays,omitempty"` // 1 Monday … 7 Sunday; empty is every day
}

// WidgetQuery is what a widget looks up: one metric, several, a source's
// latest reading, or shared state.
type WidgetQuery struct {
	MetricQuery
	Series []MetricQuery `json:"series,omitempty"`
	Source string        `json:"source_id,omitempty"`
	State  string        `json:"state,omitempty"` // a namespace, or namespace/key
}

type Widget struct {
	ID       string          `json:"id"`
	Title    string          `json:"title"`
	Query    *WidgetQuery    `json:"data_query,omitempty"`
	Renderer string          `json:"renderer"`
	Spec     json.RawMessage `json:"spec,omitempty"`
	Refresh  string          `json:"refresh,omitempty"`
	By       string          `json:"created_by,omitempty"`
	Version  int             `json:"version"`
	Created  time.Time       `json:"created_at"`
	Updated  time.Time       `json:"updated_at"`
	Deleted  time.Time       `json:"deleted_at,omitzero"`
}

type Layout struct {
	X int `json:"x"`
	Y int `json:"y"`
	W int `json:"w"`
	H int `json:"h"`
}

type Placement struct {
	Widget string `json:"widget_id"`
	Layout Layout `json:"layout"`
}

type Board struct {
	ID      string      `json:"id"`
	Title   string      `json:"title"`
	Project string      `json:"project,omitempty"`
	Area    string      `json:"area,omitempty"` // work, life, or neither said (see sides.go)
	Widgets []Placement `json:"widgets"`
	Created time.Time   `json:"created_at"`
	Updated time.Time   `json:"updated_at"`
}

type boardStore struct {
	Boards  []Board  `json:"boards"`
	Widgets []Widget `json:"widgets"`
	Embeds  []string `json:"embed_origins"` // sites the user allowed a board to frame
}

const (
	homeBoard   = "board_home"
	boardCols   = 4
	widgetLimit = 300
)

var renderers = []string{"stat", "chart", "table", "markdown", "snapshot", "state", "embed", "html"}

const rendererHelp = `stat: one number with its change and a small trend (data_query: a metric). spec: {"label": "DAU", "unit": "", "good": "up"|"down"}.
chart: line, area, bar, scatter, heatmap, calendar or pie, described as an ECharts option in plain JSON. Short form: {"type": "line"} draws the queried metrics. Long form: {"xAxis": {"type": "category"}, "yAxis": {}, "series": [{"type": "bar", "name": "DAU", "data": "$0"}]}, where "$0" is the first queried set and literal data is allowed too. Colours and fonts are the theme's. Anything that would hold code (formatter and its kin) is refused; so is a second value axis.
table: rows. From a metric query: one row per day. Or literal: {"columns": ["Part", "Number"], "rows": [["Cabin filter", "CAF15049P"]]}.
markdown: {"markdown": "text"}.
snapshot: the latest numbers of a metric source (data_query: {"source_id": "src_…"}), each with its change, and a link to where they come from.
state: shared state as a table (data_query: {"state": "<namespace>"} or "<namespace>/<key>").
embed: another site's page in a frame, {"url": "https://…", "height": 400}; shown once the user allowed that site.
html: your own HTML, CSS and script, {"html": "…", "height": 300}, for what no other renderer can show. It runs in a frame that cannot reach Daybook, the network or the page around it; the queried data is in window.DAYBOOK.data, the theme's colours are CSS variables (--bg --panel --line --text --dim --accent --s1…--s7). Use it last.`

func boardsPath() string { return filepath.Join(homeDir(), "boards.json") }

func loadBoards() boardStore {
	var s boardStore
	readJSONFile(boardsPath(), &s)
	return s
}

func changeBoards(change func(s *boardStore) error) error {
	release, err := lockFile("hub.lock")
	if err != nil {
		return err
	}
	defer release()
	s := loadBoards()
	// What was thrown away a month ago is gone for good.
	kept := s.Widgets[:0]
	for _, w := range s.Widgets {
		if w.Deleted.IsZero() || time.Since(w.Deleted) < 30*24*time.Hour {
			kept = append(kept, w)
		}
	}
	s.Widgets = kept
	if err := change(&s); err != nil {
		return err
	}
	if s.Boards == nil {
		s.Boards = []Board{}
	}
	if s.Widgets == nil {
		s.Widgets = []Widget{}
	}
	if s.Embeds == nil {
		s.Embeds = []string{}
	}
	return writeJSON(boardsPath(), s)
}

func (s boardStore) widget(id string) (Widget, bool) {
	for _, w := range s.Widgets {
		if w.ID == id && w.Deleted.IsZero() {
			return w, true
		}
	}
	return Widget{}, false
}

func noWidget(id string) error {
	return &CLIError{Msg: fmt.Sprintf("there is no widget %q.", id), Hint: "daybook widget list", Code: exitFailure, HTTP: http.StatusNotFound}
}

func noBoard(id string) error {
	return &CLIError{Msg: fmt.Sprintf("there is no board %q.", id), Hint: "daybook board list", Code: exitFailure, HTTP: http.StatusNotFound}
}

// board finds a board by id, by title, or by the project it belongs to. The
// home board is there before anything was put on it.
func (s boardStore) board(ref string) (Board, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" || ref == "home" {
		ref = homeBoard
	}
	for _, b := range s.Boards {
		if b.ID == ref || strings.EqualFold(b.Title, ref) {
			return b, true
		}
	}
	if ref == homeBoard {
		return Board{ID: homeBoard, Title: "Home", Widgets: []Placement{}}, true
	}
	return Board{}, false
}

// ---- checking a widget ----

var boardIDRe = regexp.MustCompile(`^board_[a-z0-9][a-z0-9_-]{0,39}$`)

func cleanMetricQuery(q *MetricQuery) error {
	key, err := metricKey(q.Metric)
	if err != nil {
		return err
	}
	q.Metric = key
	if _, err := rangeStart(q.Range, time.Now()); err != nil && q.From == "" {
		return err
	}
	for _, d := range []string{q.From, q.To} {
		if d != "" {
			if _, err := time.Parse(dateFmt, d); err != nil {
				return usageErr("", "from and to are YYYY-MM-DD, not %q.", d)
			}
		}
	}
	if q.Bucket != "" && !contains([]string{"day", "week", "month", "raw"}, q.Bucket) {
		return usageErr("", "bucket is day, week, month or raw, not %q.", q.Bucket)
	}
	if q.Agg != "" && !contains([]string{"last", "sum", "avg", "min", "max"}, q.Agg) {
		return usageErr("", "agg is last, sum, avg, min or max, not %q.", q.Agg)
	}
	for _, d := range q.Weekdays {
		if d < 1 || d > 7 {
			return usageErr("e.g. [1,2,3,4,5] for working days", "weekdays are 1 (Monday) to 7 (Sunday).")
		}
	}
	if len([]rune(q.Name)) > 60 || len([]rune(q.Project)) > 80 {
		return usageErr("", "a query's name or project is too long.")
	}
	return nil
}

func cleanQuery(q *WidgetQuery) error {
	if q == nil {
		return nil
	}
	n := 0
	if q.Metric != "" {
		n++
		if err := cleanMetricQuery(&q.MetricQuery); err != nil {
			return err
		}
	}
	if len(q.Series) > 0 {
		n++
		if len(q.Series) > maxChartSeries {
			return usageErr("", "a widget queries at most %d metrics.", maxChartSeries)
		}
		for i := range q.Series {
			// What is said once for all of them applies to each.
			s := &q.Series[i]
			if s.Range == "" && s.From == "" {
				s.Range, s.From, s.To = q.Range, q.From, q.To
			}
			if s.Bucket == "" {
				s.Bucket = q.Bucket
			}
			if s.Agg == "" {
				s.Agg = q.Agg
			}
			if s.Project == "" {
				s.Project = q.Project
			}
			if len(s.Weekdays) == 0 {
				s.Weekdays = q.Weekdays
			}
			if err := cleanMetricQuery(s); err != nil {
				return err
			}
		}
	}
	if q.Source != "" {
		n++
		src, err := findMetricSource(q.Source)
		if err != nil {
			return err
		}
		q.Source = src.ID
	}
	if q.State != "" {
		n++
		ns, key, _ := strings.Cut(q.State, "/")
		if !stateNameRe.MatchString(ns) || (key != "" && !stateNameRe.MatchString(key)) {
			return usageErr("e.g. shared-sequence, or shared-sequence/Q", "state is a namespace, or namespace/key, not %q.", q.State)
		}
	}
	if n > 1 {
		return usageErr("", "a data_query asks for one thing: a metric, a list of series, a source_id, or state.")
	}
	return nil
}

// datasets runs a widget's query for what a chart, a table or a number needs.
func (q *WidgetQuery) datasets() ([]dataset, error) {
	if q == nil {
		return nil, nil
	}
	one := func(mq MetricQuery) (dataset, error) {
		res, err := querySeries(SeriesQuery{Project: mq.Project, Metric: mq.Metric, Range: mq.Range, From: mq.From, To: mq.To, Bucket: mq.Bucket, Agg: mq.Agg})
		if err != nil {
			return dataset{}, err
		}
		name := mq.Name
		if name == "" {
			name = mq.Metric
		}
		ds := dataset{Name: name, Unit: res.Unit}
		for _, p := range res.Points {
			if len(mq.Weekdays) > 0 {
				t, err := time.Parse(dateFmt, p.Date)
				if err != nil || !containsInt(mq.Weekdays, (int(t.Weekday())+6)%7+1) {
					continue
				}
			}
			ds.Points = append(ds.Points, p)
		}
		return ds, nil
	}
	var out []dataset
	switch {
	case len(q.Series) > 0:
		for _, mq := range q.Series {
			ds, err := one(mq)
			if err != nil {
				return nil, err
			}
			out = append(out, ds)
		}
	case q.Metric != "":
		ds, err := one(q.MetricQuery)
		if err != nil {
			return nil, err
		}
		out = append(out, ds)
	case q.Source != "":
		// Every number the source reads, each as a set of its own.
		src, err := findMetricSource(q.Source)
		if err != nil {
			return nil, err
		}
		snap, ok := latestSnapshot(src.ID, "")
		if !ok {
			return nil, nil
		}
		for _, st := range snap.Stats {
			if st.Value == nil || len(out) >= maxChartSeries {
				continue
			}
			mq := q.MetricQuery
			mq.Project, mq.Metric, mq.Name = src.Project, st.Metric, st.Label
			ds, err := one(mq)
			if err != nil {
				return nil, err
			}
			out = append(out, ds)
		}
	}
	return out, nil
}

func containsInt(list []int, n int) bool {
	for _, x := range list {
		if x == n {
			return true
		}
	}
	return false
}

// WidgetInput is what a widget is made or changed with. A field left out
// keeps what is there.
type WidgetInput struct {
	Title     *string          `json:"title"`
	Query     *WidgetQuery     `json:"data_query"`
	Renderer  *string          `json:"renderer"`
	Spec      *json.RawMessage `json:"spec"`
	Refresh   *string          `json:"refresh"`
	IfVersion int              `json:"if_version"`
}

// applyInput puts an input onto a widget and checks the result. It returns
// what the author should know: things left out, data that is not there yet.
func applyInput(w *Widget, in WidgetInput) ([]string, error) {
	if in.Title != nil {
		w.Title = strings.TrimSpace(*in.Title)
	}
	if w.Title == "" || len([]rune(w.Title)) > 80 {
		return nil, usageErr("say what it shows, e.g. \"Project A: DAU, last 30 days\"", "a widget needs a title of at most 80 characters.")
	}
	if in.Renderer != nil {
		w.Renderer = strings.TrimSpace(*in.Renderer)
	}
	switch w.Renderer {
	case "echarts":
		w.Renderer = "chart"
	case "html_sandbox":
		w.Renderer = "html"
	}
	if !contains(renderers, w.Renderer) {
		return nil, usageErr(rendererHelp, "%q is not a renderer; pick one of: %s.", w.Renderer, strings.Join(renderers, ", "))
	}
	if in.Query != nil {
		q := *in.Query
		w.Query = &q
	}
	if w.Query != nil && w.Query.Metric == "" && len(w.Query.Series) == 0 && w.Query.Source == "" && w.Query.State == "" {
		w.Query = nil
	}
	if err := cleanQuery(w.Query); err != nil {
		return nil, err
	}
	if in.Spec != nil {
		w.Spec = *in.Spec
	}
	if len(w.Spec) == 0 || string(w.Spec) == "null" {
		w.Spec = json.RawMessage(`{}`)
	}
	if len(w.Spec) > 256<<10 {
		return nil, usageErr("", "a widget's spec is at most 256 KB.")
	}
	var spec map[string]any
	if err := json.Unmarshal(w.Spec, &spec); err != nil {
		return nil, usageErr("", "a widget's spec is a JSON object: %v", err)
	}
	if in.Refresh != nil {
		w.Refresh = strings.TrimSpace(*in.Refresh)
	}
	if w.Refresh != "" && !contains([]string{"on_snapshot", "hourly", "manual"}, w.Refresh) {
		return nil, usageErr("", "refresh is on_snapshot, hourly or manual; a widget reads its data anew whenever it is shown.")
	}
	// html is the one renderer whose spec is code; everything else is data.
	if w.Renderer != "html" {
		if err := scanForCode(spec, "spec"); err != nil {
			return nil, err
		}
	}
	var notes []string
	needs := func(what string, ok bool) error {
		if ok {
			return nil
		}
		return usageErr(rendererHelp, "a %s widget needs %s.", w.Renderer, what)
	}
	switch w.Renderer {
	case "stat":
		_, literal := spec["value"]
		if err := needs("a data_query that names a metric, or a value in its spec", literal || (w.Query != nil && (w.Query.Metric != "" || len(w.Query.Series) > 0))); err != nil {
			return nil, err
		}
		if g := asText(spec["good"]); g != "" && g != "up" && g != "down" {
			return nil, usageErr("", "good is up or down: which direction is the welcome one.")
		}
	case "chart":
		sets, err := w.Query.datasets()
		if err != nil {
			return nil, err
		}
		empty := w.Query != nil
		for _, s := range sets {
			empty = empty && len(s.Points) == 0
		}
		if empty {
			// Nothing to draw yet. Check the chart against stand-in values, so a
			// mistake in it is told now and not on the day the data arrives.
			notes = append(notes, "the queried data is empty so far; the chart fills in when values arrive")
			sets = standIns(w.Query)
		}
		m, err := buildChart(w.Spec, sets, w.Title)
		if err != nil {
			return nil, err
		}
		notes = append(notes, m.Notes...)
	case "table":
		_, literal := spec["rows"]
		if err := needs("a data_query, or columns and rows in its spec", literal || w.Query != nil); err != nil {
			return nil, err
		}
		if literal {
			rows, _ := spec["rows"].([]any)
			if len(rows) > 500 {
				return nil, usageErr("", "a table has at most 500 rows.")
			}
		}
	case "markdown":
		if err := needs("markdown in its spec", asText(spec["markdown"]) != ""); err != nil {
			return nil, err
		}
	case "snapshot":
		if err := needs(`a data_query of {"source_id": "…"}`, w.Query != nil && w.Query.Source != ""); err != nil {
			return nil, err
		}
	case "state":
		if err := needs(`a data_query of {"state": "<namespace>"}`, w.Query != nil && w.Query.State != ""); err != nil {
			return nil, err
		}
	case "embed":
		u, err := url.Parse(asText(spec["url"]))
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
			return nil, usageErr(`e.g. {"url": "https://stats.example.com/public/board/1"}`, "an embed needs an https address in spec.url.")
		}
		if !contains(loadBoards().Embeds, u.Scheme+"://"+u.Host) {
			notes = append(notes, "it shows a link until the user allows "+u.Host+" to be framed (a button on the widget)")
		}
	case "html":
		if err := needs("html in its spec", asText(spec["html"]) != ""); err != nil {
			return nil, err
		}
		notes = append(notes, "html runs in a frame cut off from Daybook and the network: no fetch, no images or scripts from elsewhere, no links out")
	}
	return notes, nil
}

// standIns are made-up values in the shape a query will bring, used only to
// check a chart before its data exists.
func standIns(q *WidgetQuery) []dataset {
	names := []string{}
	switch {
	case q == nil:
	case len(q.Series) > 0:
		for _, s := range q.Series {
			n := s.Name
			if n == "" {
				n = s.Metric
			}
			names = append(names, n)
		}
	default:
		n := q.Name
		if n == "" {
			n = q.Metric
		}
		names = append(names, n)
	}
	var out []dataset
	now := time.Now()
	for _, n := range names {
		ds := dataset{Name: n}
		for d := 2; d >= 0; d-- {
			ds.Points = append(ds.Points, SeriesPoint{Date: now.AddDate(0, 0, -d).Format(dateFmt), Value: float64(3 - d)})
		}
		out = append(out, ds)
	}
	return out
}

// saveWidget makes a widget (id empty) or changes one.
func saveWidget(id string, in WidgetInput, by string) (Widget, []string, error) {
	var out Widget
	var notes []string
	err := changeBoards(func(s *boardStore) error {
		at := -1
		w := Widget{ID: "w_" + newID(), By: by, Created: time.Now()}
		if id != "" {
			for i, x := range s.Widgets {
				if x.ID == id && x.Deleted.IsZero() {
					w, at = x, i
				}
			}
			if at < 0 {
				return noWidget(id)
			}
			if in.IfVersion != 0 && in.IfVersion != w.Version {
				return &CLIError{Msg: fmt.Sprintf("the widget changed since version %d was read; it is at version %d.", in.IfVersion, w.Version), Hint: "read it again", Code: exitFailure, HTTP: http.StatusConflict}
			}
		} else if len(s.Widgets) >= widgetLimit {
			return fail("remove some first", "there are %d widgets already.", widgetLimit)
		}
		var err error
		if notes, err = applyInput(&w, in); err != nil {
			return err
		}
		w.Version++
		w.Updated = time.Now()
		if at < 0 {
			s.Widgets = append(s.Widgets, w)
		} else {
			s.Widgets[at] = w
		}
		out = w
		return nil
	})
	if err == nil && !trusted(by) {
		word := "widget.change"
		if id == "" {
			word = "widget.add"
		}
		audit(by, word, out.ID, out.Title+" ("+out.Renderer+")")
	}
	return out, notes, err
}

// deleteWidget takes a widget off every board and puts it away. It can be
// brought back for a month.
func deleteWidget(id, by string) error {
	err := changeBoards(func(s *boardStore) error {
		for i := range s.Widgets {
			if s.Widgets[i].ID == id && s.Widgets[i].Deleted.IsZero() {
				s.Widgets[i].Deleted = time.Now()
				for b := range s.Boards {
					kept := s.Boards[b].Widgets[:0]
					for _, p := range s.Boards[b].Widgets {
						if p.Widget != id {
							kept = append(kept, p)
						}
					}
					s.Boards[b].Widgets = kept
				}
				return nil
			}
		}
		return noWidget(id)
	})
	if err == nil && !trusted(by) {
		audit(by, "widget.remove", id, "")
	}
	return err
}

func restoreWidget(id string) error {
	return changeBoards(func(s *boardStore) error {
		for i := range s.Widgets {
			if s.Widgets[i].ID == id && !s.Widgets[i].Deleted.IsZero() {
				s.Widgets[i].Deleted = time.Time{}
				return nil
			}
		}
		return fail("", "no removed widget %q is kept.", id)
	})
}

func defaultLayout(renderer string) Layout {
	switch renderer {
	case "stat":
		return Layout{W: 1, H: 1}
	case "embed":
		return Layout{W: 4, H: 3}
	}
	return Layout{W: 2, H: 2}
}

func cleanLayout(l Layout, renderer string) Layout {
	d := defaultLayout(renderer)
	if l.W <= 0 {
		l.W = d.W
	}
	if l.H <= 0 {
		l.H = d.H
	}
	l.W, l.H = min(l.W, boardCols), min(l.H, 4)
	l.X, l.Y = max(min(l.X, boardCols-1), 0), max(min(l.Y, 999), 0)
	return l
}

// BoardInput is what a board is made or changed with.
type BoardInput struct {
	Title   *string      `json:"title"`
	Project *string      `json:"project"`
	Area    *string      `json:"area"`
	Widgets *[]Placement `json:"widgets"` // the whole arrangement, in order
	Add     []Placement  `json:"add"`     // or: widgets to put on it, after what is there
	Remove  []string     `json:"remove"`  // or: widgets to take off it
}

// saveBoard makes a board or changes one. Its id is given by the caller, so
// that asking twice makes one board.
func saveBoard(id string, in BoardInput, by string) (Board, error) {
	id = strings.TrimSpace(id)
	if id == "" || id == "home" {
		id = homeBoard
	}
	if !strings.HasPrefix(id, "board_") {
		id = "board_" + strings.ToLower(strings.Join(strings.Fields(id), "-"))
	}
	if !boardIDRe.MatchString(id) {
		return Board{}, usageErr("e.g. board_home, board_project-a", "a board's id is board_ and a short plain name, not %q.", id)
	}
	var out Board
	err := changeBoards(func(s *boardStore) error {
		at := -1
		b := Board{ID: id, Title: strings.TrimPrefix(id, "board_"), Created: time.Now(), Widgets: []Placement{}}
		if id == homeBoard {
			b.Title = "Home"
		}
		for i, x := range s.Boards {
			if x.ID == id {
				b, at = x, i
			}
		}
		if at < 0 && len(s.Boards) >= 50 {
			return fail("", "there are 50 boards already.")
		}
		if in.Title != nil {
			b.Title = strings.TrimSpace(*in.Title)
		}
		if b.Title == "" || len([]rune(b.Title)) > 60 {
			return usageErr("", "a board needs a title of at most 60 characters.")
		}
		if in.Project != nil {
			b.Project = strings.TrimSpace(*in.Project)
		}
		if in.Area != nil {
			area, err := cleanArea(*in.Area)
			if err != nil {
				return err
			}
			b.Area = area
		}
		place := func(list []Placement, p Placement) ([]Placement, error) {
			w, ok := s.widget(p.Widget)
			if !ok {
				return nil, noWidget(p.Widget)
			}
			p.Layout = cleanLayout(p.Layout, w.Renderer)
			for i := range list {
				if list[i].Widget == p.Widget {
					list[i] = p
					return list, nil
				}
			}
			return append(list, p), nil
		}
		var err error
		if in.Widgets != nil {
			b.Widgets = []Placement{}
			for _, p := range *in.Widgets {
				if b.Widgets, err = place(b.Widgets, p); err != nil {
					return err
				}
			}
		}
		for _, p := range in.Add {
			if b.Widgets, err = place(b.Widgets, p); err != nil {
				return err
			}
		}
		if len(in.Remove) > 0 {
			kept := b.Widgets[:0]
			for _, p := range b.Widgets {
				if !contains(in.Remove, p.Widget) {
					kept = append(kept, p)
				}
			}
			b.Widgets = kept
		}
		if len(b.Widgets) > 60 {
			return usageErr("", "a board holds at most 60 widgets.")
		}
		b.Updated = time.Now()
		if at < 0 {
			s.Boards = append(s.Boards, b)
		} else {
			s.Boards[at] = b
		}
		out = b
		return nil
	})
	if err == nil && !trusted(by) {
		audit(by, "board.change", out.ID, fmt.Sprintf("%s: %d widgets", out.Title, len(out.Widgets)))
	}
	return out, err
}

func removeBoard(id string) error {
	return changeBoards(func(s *boardStore) error {
		for i, b := range s.Boards {
			if b.ID == id {
				s.Boards = append(s.Boards[:i], s.Boards[i+1:]...)
				return nil
			}
		}
		return noBoard(id)
	})
}

// ---- showing a widget ----

// viewOpts is how the asker wants a widget shown.
type viewOpts struct {
	Width, Height int
	Lang          string
	Standalone    bool // the chart carries its own styles, for use outside the page
}

// widgetView is a widget with its data, ready to be shown. What goes wrong is
// part of the view, so that one widget in trouble does not take a board down.
func widgetView(w Widget, o viewOpts) map[string]any {
	view := map[string]any{"id": w.ID, "title": w.Title, "renderer": w.Renderer, "version": w.Version}
	fail := func(err error) map[string]any {
		view["error"] = err.Error()
		if ce, ok := err.(*CLIError); ok && ce.Hint != "" && len(ce.Hint) < 300 {
			view["hint"] = ce.Hint
		}
		return view
	}
	var spec map[string]any
	_ = json.Unmarshal(w.Spec, &spec)
	sets, err := w.Query.datasets()
	if err != nil {
		return fail(err)
	}
	switch w.Renderer {
	case "stat":
		if v := numPtr(spec["value"]); v != nil {
			view["value"] = *v
		} else if len(sets) > 0 && len(sets[0].Points) > 0 {
			pts := sets[0].Points
			sum := summarize1(pts)
			view["value"], view["previous"], view["change"], view["change_percent"] = sum.Latest, sum.Previous, sum.Change, sum.Percent
			view["as_of"] = pts[len(pts)-1].Date
			trend := []float64{}
			for _, p := range pts[max(0, len(pts)-30):] {
				trend = append(trend, p.Value)
			}
			view["trend"] = trend
		} else {
			view["empty"] = true
		}
		view["unit"] = asText(spec["unit"])
		if view["unit"] == "" && len(sets) > 0 {
			view["unit"] = sets[0].Unit
		}
		view["label"], view["good"] = asText(spec["label"]), asText(spec["good"])
	case "chart":
		empty := w.Query != nil
		for _, s := range sets {
			empty = empty && len(s.Points) == 0
		}
		if empty {
			view["empty"] = true
			return view
		}
		m, err := buildChart(w.Spec, sets, w.Title)
		if err != nil {
			return fail(err)
		}
		width, height := o.Width, o.Height
		if width <= 0 {
			width = 640
		}
		if height <= 0 {
			height = 240
		}
		view["svg"] = m.svg(width, height, o.Lang, o.Standalone)
		cols, rows := m.table()
		view["table"] = map[string]any{"columns": cols, "rows": rows}
		view["kind"] = m.Kind
		if len(m.Notes) > 0 {
			view["notes"] = m.Notes
		}
	case "table":
		if _, literal := spec["rows"]; literal {
			view["table"] = map[string]any{"columns": spec["columns"], "rows": spec["rows"]}
			break
		}
		if w.Query != nil && w.Query.State != "" {
			view["states"] = statesFor(w.Query.State)
			break
		}
		limit := 14
		if n := numPtr(spec["limit"]); n != nil && *n >= 1 && *n <= 200 {
			limit = int(*n)
		}
		cols := []string{"date"}
		byDate := map[string][]string{}
		var dates []string
		for i, s := range sets {
			cols = append(cols, s.Name)
			for _, p := range s.Points {
				if byDate[p.Date] == nil {
					byDate[p.Date] = make([]string, len(sets))
					dates = append(dates, p.Date)
				}
				byDate[p.Date][i] = fmtFull(p.Value, s.Unit)
			}
		}
		sort.Sort(sort.Reverse(sort.StringSlice(dates)))
		rows := [][]string{}
		for _, d := range dates[:min(limit, len(dates))] {
			rows = append(rows, append([]string{d}, byDate[d]...))
		}
		view["table"] = map[string]any{"columns": cols, "rows": rows}
		view["empty"] = len(rows) == 0
	case "markdown":
		view["markdown"] = asText(spec["markdown"])
	case "snapshot":
		src, err := findMetricSource(w.Query.Source)
		if err != nil {
			return fail(err)
		}
		view["source"] = sourceCard(src, time.Now())
	case "state":
		view["states"] = statesFor(w.Query.State)
		view["state"] = w.Query.State
	case "embed":
		u, _ := url.Parse(asText(spec["url"]))
		origin := u.Scheme + "://" + u.Host
		view["url"], view["origin"], view["allowed"] = u.String(), origin, contains(loadBoards().Embeds, origin)
		view["height"] = frameHeight(spec)
	case "html":
		view["frame"] = fmt.Sprintf("/widget-frame/%s?v=%d", w.ID, w.Version)
		view["height"] = frameHeight(spec)
	}
	return view
}

func frameHeight(spec map[string]any) int {
	if n := numPtr(spec["height"]); n != nil {
		return int(min(max(*n, 80), 1200))
	}
	return 300
}

func statesFor(ref string) []StateEntry {
	ns, key, _ := strings.Cut(ref, "/")
	if key != "" {
		if e, err := getState(ns, key); err == nil {
			return []StateEntry{e}
		}
		return []StateEntry{}
	}
	return listStates(ns)
}

// boardView is a board with every widget ready to show. colWidth is how wide
// one of the board's columns is drawn, and cols how many it has at that
// width, so that each chart is drawn at the size it is shown.
func boardView(b Board, colWidth, cols int, lang string) map[string]any {
	s := loadBoards()
	if cols <= 0 || cols > boardCols {
		cols = boardCols
	}
	if colWidth <= 0 {
		colWidth = 180
	}
	const gap, pad = 12, 28
	out := []map[string]any{}
	for _, p := range b.Widgets {
		w, ok := s.widget(p.Widget)
		if !ok {
			continue
		}
		span := min(p.Layout.W, cols)
		width := colWidth*span + gap*(span-1) - pad
		height := 150*p.Layout.H + gap*(p.Layout.H-1) - 60
		out = append(out, map[string]any{"widget_id": w.ID, "layout": p.Layout, "view": widgetView(w, viewOpts{Width: width, Height: height, Lang: lang})})
	}
	return map[string]any{"id": b.ID, "title": b.Title, "project": b.Project, "widgets": out, "updated_at": b.Updated}
}

func boardList() []map[string]any { return boardListOn("") }

// boardListOn lists the boards, for a caller held to one side only its own.
func boardListOn(area string) []map[string]any {
	s := loadBoards()
	out := []map[string]any{}
	home := false
	for _, b := range s.Boards {
		home = home || b.ID == homeBoard
		if area != "" && b.Area != area {
			continue
		}
		out = append(out, map[string]any{"id": b.ID, "title": b.Title, "project": b.Project, "area": b.Area, "widgets": len(b.Widgets), "updated_at": b.Updated})
	}
	if !home && area == "" {
		out = append([]map[string]any{{"id": homeBoard, "title": "Home", "widgets": 0}}, out...)
	}
	return out
}

// hubCounts says how much there is to show beside the days, so that the page
// offers the boards only once there is something on them.
func hubCounts() map[string]int {
	s := loadBoards()
	placed := 0
	for _, b := range s.Boards {
		placed += len(b.Widgets)
	}
	home := 0
	if b, ok := s.board(homeBoard); ok {
		home = len(b.Widgets)
	}
	return map[string]int{"widgets": placed, "home": home, "sources": len(loadMetricSources()), "states": len(listStates("")), "devices": len(loadDevices())}
}

// ---- the frame an html widget runs in ----

// drafts are html widgets being tried before they are saved.
var (
	draftMu sync.Mutex
	drafts  = map[string]draft{}
)

type draft struct {
	w    Widget
	made time.Time
}

func keepDraft(w Widget) string {
	draftMu.Lock()
	defer draftMu.Unlock()
	for id, d := range drafts {
		if time.Since(d.made) > 15*time.Minute {
			delete(drafts, id)
		}
	}
	raw := make([]byte, 9)
	_, _ = rand.Read(raw)
	id := "draft_" + hex.EncodeToString(raw)
	if len(drafts) < 200 {
		drafts[id] = draft{w, time.Now()}
	}
	return id
}

// frameCSP is what cuts an html widget off: it loads nothing from anywhere,
// reaches no address, submits no form, and runs as a document with no origin
// of its own, so that it has no cookie and no access to the page around it.
const frameCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; connect-src 'none'; form-action 'none'; base-uri 'none'; frame-ancestors 'self'"

func frameDocument(w Widget, dark bool) string {
	var spec map[string]any
	_ = json.Unmarshal(w.Spec, &spec)
	sets, _ := w.Query.datasets()
	data := map[string]any{"title": w.Title, "series": []any{}}
	series := []any{}
	for _, s := range sets {
		series = append(series, map[string]any{"name": s.Name, "unit": s.Unit, "points": s.Points})
	}
	data["series"] = series
	if w.Query != nil && w.Query.State != "" {
		data["states"] = statesFor(w.Query.State)
	}
	if w.Query != nil && w.Query.Source != "" {
		if src, err := findMetricSource(w.Query.Source); err == nil {
			card := sourceCard(src, time.Now())
			data["snapshot"] = map[string]any{"name": src.Name, "freshness": card.Freshness, "stats": card.Stats, "source_url": src.Link}
		}
	}
	raw, _ := json.Marshal(map[string]any{"data": data, "dark": dark})
	// Inside a script element only "</" and "<!--" can end or confuse it.
	payload := strings.NewReplacer("<", `\u003c`, ">", `\u003e`, "&", `\u0026`, "\u2028", `\u2028`, "\u2029", `\u2029`).Replace(string(raw))
	vars := "--bg:#fbfaf8;--panel:#f3f1ed;--line:#e3dfd8;--text:#24221f;--dim:#7a756c;--accent:#2f6f5e;--accent-soft:#e2efea;--warn:#b4541f;" +
		"--s1:#257de0;--s2:#f47230;--s3:#00b894;--s4:#f2a600;--s5:#ee7fac;--s6:#008a17;--s7:#6a4ce2"
	scheme := "light"
	if dark {
		scheme = "dark"
		vars = "--bg:#1b1a18;--panel:#232220;--line:#35332f;--text:#e9e5de;--dim:#98928a;--accent:#7fc4ae;--accent-soft:#24362f;--warn:#e8a070;" +
			"--s1:#338ced;--s2:#e76624;--s3:#00a888;--s4:#d28e05;--s5:#e24d8b;--s6:#0aac23;--s7:#9887ef"
	}
	return `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">` +
		`<style>:root{color-scheme:` + scheme + `;` + vars + `}html,body{margin:0;background:transparent;color:var(--text);font:14px/1.5 system-ui,-apple-system,"Segoe UI",sans-serif}</style>` +
		`<script>window.DAYBOOK=` + payload + `</script></head><body>` + asText(spec["html"]) + `</body></html>`
}

// ---- routes ----

func boardRoutes(mux *hubMux) {
	mux.scoped("GET /api/boards", "boards:read", func(w http.ResponseWriter, r *http.Request) {
		s := loadBoards()
		sendJSON(w, 200, map[string]any{"boards": boardListOn(sideOf(r)), "embed_origins": s.Embeds})
	})
	mux.scoped("GET /api/boards/{id}", "boards:read", func(w http.ResponseWriter, r *http.Request) {
		b, ok := loadBoards().board(r.PathValue("id"))
		if !ok {
			// The home board is there before anything is put on it.
			if r.PathValue("id") != homeBoard {
				sendErr(w, noBoard(r.PathValue("id")))
				return
			}
			b = Board{ID: homeBoard, Title: "Home"}
		}
		q := r.URL.Query()
		cw, _ := strconv.Atoi(q.Get("cw"))
		cols, _ := strconv.Atoi(q.Get("cols"))
		sendJSON(w, 200, boardView(b, cw, cols, q.Get("lang")))
	})
	mux.scoped("PUT /api/boards/{id}", "boards:write", func(w http.ResponseWriter, r *http.Request) {
		var in BoardInput
		if err := readBody(r, &in); err != nil {
			sendErr(w, err)
			return
		}
		b, err := saveBoard(r.PathValue("id"), in, actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "board": b})
	})
	// Removing a board loses its arrangement and nothing else: the widgets
	// stay. Whoever may arrange a board may take one away.
	mux.scoped("DELETE /api/boards/{id}", "boards:write", func(w http.ResponseWriter, r *http.Request) {
		if err := removeBoard(r.PathValue("id")); err != nil {
			sendErr(w, err)
			return
		}
		auditToken(r, "board.remove", r.PathValue("id"), "")
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.scoped("GET /api/widgets", "boards:read", func(w http.ResponseWriter, r *http.Request) {
		list := []Widget{}
		for _, x := range loadBoards().Widgets {
			if x.Deleted.IsZero() {
				list = append(list, x)
			}
		}
		sendJSON(w, 200, map[string]any{"widgets": list, "on": widgetBoards()})
	})
	save := func(w http.ResponseWriter, r *http.Request, id string) {
		var body struct {
			WidgetInput
			Board  string  `json:"board_id"`
			Layout *Layout `json:"layout"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		wd, notes, err := saveWidget(id, body.WidgetInput, actorOf(r))
		if err != nil {
			sendErr(w, err)
			return
		}
		res := map[string]any{"ok": true, "widget": wd, "notes": notes}
		if body.Board != "" {
			p := Placement{Widget: wd.ID}
			if body.Layout != nil {
				p.Layout = *body.Layout
			}
			b, err := saveBoard(body.Board, BoardInput{Add: []Placement{p}}, actorOf(r))
			if err != nil {
				sendErr(w, err)
				return
			}
			res["board"] = b
		}
		sendJSON(w, 200, res)
	}
	mux.scoped("POST /api/widgets", "boards:write", func(w http.ResponseWriter, r *http.Request) { save(w, r, "") })
	mux.scoped("PUT /api/widgets/{id}", "boards:write", func(w http.ResponseWriter, r *http.Request) { save(w, r, r.PathValue("id")) })
	mux.scoped("DELETE /api/widgets/{id}", "boards:write", func(w http.ResponseWriter, r *http.Request) {
		if err := deleteWidget(r.PathValue("id"), actorOf(r)); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.scoped("POST /api/widgets/{id}/restore", "boards:write", func(w http.ResponseWriter, r *http.Request) {
		if err := restoreWidget(r.PathValue("id")); err != nil {
			sendErr(w, err)
			return
		}
		auditToken(r, "widget.restore", r.PathValue("id"), "")
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.scoped("POST /api/widgets/preview", "boards:write", func(w http.ResponseWriter, r *http.Request) {
		var in WidgetInput
		if err := readBody(r, &in); err != nil {
			sendErr(w, err)
			return
		}
		q := r.URL.Query()
		width, _ := strconv.Atoi(q.Get("w"))
		res, err := previewWidget("", in, viewOpts{Width: width, Lang: q.Get("lang"), Standalone: q.Get("standalone") == "1"})
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, res)
	})
	mux.scoped("GET /api/widgets/{id}/view", "boards:read", func(w http.ResponseWriter, r *http.Request) {
		wd, ok := loadBoards().widget(r.PathValue("id"))
		if !ok {
			sendErr(w, noWidget(r.PathValue("id")))
			return
		}
		q := r.URL.Query()
		width, _ := strconv.Atoi(q.Get("w"))
		height, _ := strconv.Atoi(q.Get("h"))
		sendJSON(w, 200, widgetView(wd, viewOpts{Width: width, Height: height, Lang: q.Get("lang"), Standalone: q.Get("standalone") == "1"}))
	})
	// The frame of an html widget. It is only ever loaded as a frame of the
	// page: opened by itself, nothing would hold it to this site.
	mux.scoped("GET /widget-frame/{id}", "boards:read", func(w http.ResponseWriter, r *http.Request) {
		if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "iframe" && dest != "frame" {
			http.Error(w, "this opens inside its board, not by itself", http.StatusForbidden)
			return
		}
		id := r.PathValue("id")
		wd, ok := loadBoards().widget(id)
		if !ok {
			draftMu.Lock()
			d, isDraft := drafts[id]
			draftMu.Unlock()
			if !isDraft {
				http.NotFound(w, r)
				return
			}
			wd = d.w
		}
		if wd.Renderer != "html" {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", frameCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(frameDocument(wd, r.URL.Query().Get("dark") == "1")))
	})
	// Which sites a board may frame is the user's to say.
	mux.HandleFunc("POST /api/embeds", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Origin string `json:"origin"`
			Remove bool   `json:"remove"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		u, err := url.Parse(body.Origin)
		if err != nil || u.Scheme != "https" || u.Host == "" || strings.ContainsAny(u.Host, " ;,'\"*") {
			sendErr(w, usageErr("", "an embed's site is an https address."))
			return
		}
		origin := "https://" + u.Host
		err = changeBoards(func(s *boardStore) error {
			kept := s.Embeds[:0]
			for _, o := range s.Embeds {
				if o != origin {
					kept = append(kept, o)
				}
			}
			s.Embeds = kept
			if !body.Remove {
				if len(s.Embeds) >= 20 {
					return fail("", "20 sites are allowed already.")
				}
				s.Embeds = append(s.Embeds, origin)
			}
			return nil
		})
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true, "embed_origins": loadBoards().Embeds})
	})
}

// previewWidget checks a widget and shows what it would look like, saving
// nothing. With an id it is that widget with the change applied.
func previewWidget(id string, in WidgetInput, o viewOpts) (map[string]any, error) {
	w := Widget{ID: "w_preview", Version: 1}
	if id != "" {
		old, ok := loadBoards().widget(id)
		if !ok {
			return nil, noWidget(id)
		}
		w = old
	}
	notes, err := applyInput(&w, in)
	if err != nil {
		return nil, err
	}
	if w.Renderer == "html" {
		w.ID = keepDraft(w)
	}
	view := widgetView(w, o)
	if e, bad := view["error"]; bad {
		return nil, usageErr(asText(view["hint"]), "%v", e)
	}
	return map[string]any{"ok": true, "view": view, "notes": notes, "widget": map[string]any{"title": w.Title, "renderer": w.Renderer, "data_query": w.Query, "spec": w.Spec}}, nil
}

// pageCSP is the page's content policy: nothing from anywhere but this
// Daybook, and in frames only the sites the user allowed.
func pageCSP() string {
	frames := "'self'"
	for _, o := range loadBoards().Embeds {
		frames += " " + o
	}
	return "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self'; frame-src " + frames + "; frame-ancestors 'none'"
}

// ---- commands ----

func readJSONArg(text string, v any) error {
	if text == "-" {
		raw, err := os.ReadFile("/dev/stdin")
		if err != nil {
			return err
		}
		text = string(raw)
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return usageErr("", "that is not usable JSON: %v", err)
	}
	return nil
}

const widgetHelp = `A widget is JSON:

{"title": "Project A: DAU, last 30 days",
 "data_query": {"project": "project-a", "metric": "dau", "range": "30d"},
 "renderer": "chart",
 "spec": {"type": "calendar"}}

data_query, one of:
  {"metric": "dau", "project": "project-a", "range": "30d", "bucket": "day", "agg": "last", "weekdays": [1,2,3,4,5]}
  {"series": [{"metric": "dau", "name": "DAU"}, {"metric": "signups"}], "range": "12w", "bucket": "week", "agg": "sum"}
  {"source_id": "src_…"}       a metric source: its latest reading, or for a chart every number it reads
  {"state": "shared-sequence"}  shared state: a namespace, or namespace/key
range is 7d, 12w, 6m, 1y or all. ` + "`daybook metric list`" + ` shows the metrics there are.

renderer and its spec:
` + rendererHelp + `

The widget holds no data. It is read anew each time it is shown, so it keeps up by itself.`

// widgetBoards says which boards each widget is on.
func widgetBoards() map[string][]string {
	on := map[string][]string{}
	for _, b := range loadBoards().Boards {
		for _, p := range b.Widgets {
			on[p.Widget] = append(on[p.Widget], b.ID)
		}
	}
	return on
}

// boardsAt is the boards as a command reaches them: this hub's own, or, on
// a collector, those of the hub it sends to, through the routes a token may
// use. The same command does the same thing from either.
type boardsAt struct{ cfg Config }

func openBoards() boardsAt { return boardsAt{loadConfig()} }

func (s boardsAt) remote() bool { return s.cfg.joined() }

func (s boardsAt) ask(method, path string, in, out any) error {
	return hubCall(s.cfg, method, path, in, out, 2*time.Minute)
}

func (s boardsAt) list() ([]map[string]any, error) {
	if !s.remote() {
		return boardList(), nil
	}
	var out struct {
		Boards []map[string]any `json:"boards"`
	}
	err := s.ask("GET", "/api/boards", nil, &out)
	if out.Boards == nil {
		out.Boards = []map[string]any{}
	}
	return out.Boards, err
}

// view is a board as it is shown, in the shape it has as JSON, with what
// each widget shows put back into the types a terminal line is made from.
func (s boardsAt) view(board string) (map[string]any, error) {
	var view map[string]any
	if s.remote() {
		if board == "" {
			board = homeBoard
		}
		if err := s.ask("GET", "/api/boards/"+url.PathEscape(board)+"?lang=en", nil, &view); err != nil {
			return nil, err
		}
	} else {
		b, ok := loadBoards().board(board)
		if !ok {
			return nil, noBoard(board)
		}
		raw, err := json.Marshal(boardView(b, 0, 0, "en"))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &view); err != nil {
			return nil, err
		}
	}
	for _, w := range asList(view["widgets"]) {
		if m, ok := w.(map[string]any); ok {
			retypeView(m["view"])
		}
	}
	return view, nil
}

func (s boardsAt) put(id string, in BoardInput) (Board, error) {
	if !s.remote() {
		return saveBoard(id, in, cliAuthor())
	}
	var out struct {
		Board Board `json:"board"`
	}
	err := s.ask("PUT", "/api/boards/"+url.PathEscape(id), in, &out)
	return out.Board, err
}

func (s boardsAt) remove(id string) error {
	if !s.remote() {
		return removeBoard(id)
	}
	return s.ask("DELETE", "/api/boards/"+url.PathEscape(id), nil, nil)
}

// widgets lists the widgets that are not put away, and the boards each is on.
func (s boardsAt) widgets() ([]Widget, map[string][]string, error) {
	if s.remote() {
		var out struct {
			Widgets []Widget            `json:"widgets"`
			On      map[string][]string `json:"on"`
		}
		err := s.ask("GET", "/api/widgets", nil, &out)
		return out.Widgets, out.On, err
	}
	var list []Widget
	for _, w := range loadBoards().Widgets {
		if w.Deleted.IsZero() {
			list = append(list, w)
		}
	}
	return list, widgetBoards(), nil
}

// widget is one widget and what it shows now.
func (s boardsAt) widget(id string) (Widget, map[string]any, error) {
	var w Widget
	var view map[string]any
	if s.remote() {
		list, _, err := s.widgets()
		if err != nil {
			return w, nil, err
		}
		found := false
		for _, x := range list {
			if x.ID == id {
				w, found = x, true
			}
		}
		if !found {
			return w, nil, noWidget(id)
		}
		if err := s.ask("GET", "/api/widgets/"+url.PathEscape(id)+"/view?lang=en", nil, &view); err != nil {
			return w, nil, err
		}
	} else {
		var ok bool
		if w, ok = loadBoards().widget(id); !ok {
			return w, nil, noWidget(id)
		}
		raw, err := json.Marshal(widgetView(w, viewOpts{Lang: "en"}))
		if err != nil {
			return w, nil, err
		}
		if err := json.Unmarshal(raw, &view); err != nil {
			return w, nil, err
		}
	}
	retypeView(view)
	return w, view, nil
}

// preview checks a widget and says what it would show; nothing is saved.
func (s boardsAt) preview(in WidgetInput) (map[string]any, []string, error) {
	var res struct {
		View  map[string]any `json:"view"`
		Notes []string       `json:"notes"`
	}
	if s.remote() {
		if err := s.ask("POST", "/api/widgets/preview?w=640&lang=en&standalone=1", in, &res); err != nil {
			return nil, nil, err
		}
	} else {
		out, err := previewWidget("", in, viewOpts{Width: 640, Lang: "en", Standalone: true})
		if err != nil {
			return nil, nil, err
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, nil, err
		}
	}
	retypeView(res.View)
	return res.View, res.Notes, nil
}

// save makes a widget (id empty) or changes one, and can place it on a board.
func (s boardsAt) save(id string, in WidgetInput, board string, layout Layout) (Widget, []string, *Board, error) {
	if s.remote() {
		raw, err := json.Marshal(in)
		if err != nil {
			return Widget{}, nil, nil, err
		}
		body := map[string]any{}
		_ = json.Unmarshal(raw, &body)
		if board != "" {
			body["board_id"], body["layout"] = board, layout
		}
		var out struct {
			Widget Widget   `json:"widget"`
			Notes  []string `json:"notes"`
			Board  *Board   `json:"board"`
		}
		method, path := "POST", "/api/widgets"
		if id != "" {
			method, path = "PUT", "/api/widgets/"+url.PathEscape(id)
		}
		err = s.ask(method, path, body, &out)
		return out.Widget, out.Notes, out.Board, err
	}
	w, notes, err := saveWidget(id, in, cliAuthor())
	if err != nil || board == "" {
		return w, notes, nil, err
	}
	b, err := saveBoard(board, BoardInput{Add: []Placement{{Widget: w.ID, Layout: layout}}}, cliAuthor())
	return w, notes, &b, err
}

func (s boardsAt) putAway(id string) error {
	if !s.remote() {
		return deleteWidget(id, cliAuthor())
	}
	return s.ask("DELETE", "/api/widgets/"+url.PathEscape(id), nil, nil)
}

func (s boardsAt) bringBack(id string) error {
	if !s.remote() {
		return restoreWidget(id)
	}
	return s.ask("POST", "/api/widgets/"+url.PathEscape(id)+"/restore", nil, nil)
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// retypeView puts the parts of a widget's view that viewLine reads back into
// their own types, after the view went through JSON.
func retypeView(v any) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	again := func(key string, into any) bool {
		raw, err := json.Marshal(m[key])
		return m[key] != nil && err == nil && json.Unmarshal(raw, into) == nil
	}
	var table struct {
		Columns []string   `json:"columns"`
		Rows    [][]string `json:"rows"`
	}
	if again("table", &table) {
		t, _ := m["table"].(map[string]any)
		if t == nil {
			t = map[string]any{}
		}
		t["columns"], t["rows"] = table.Columns, table.Rows
		m["table"] = t
	}
	var states []StateEntry
	if again("states", &states) {
		m["states"] = states
	}
	var card SourceCard
	if again("source", &card) {
		m["source"] = card
	}
}

func boardCommands() []*Cmd {
	const anywhere = " On a collector it is done on the hub this machine sends to."
	return []*Cmd{
		{
			Path:       []string{"board", "list"},
			Summary:    "List the boards. board_home is the one shown at the top of the home page.",
			Discussion: "A board arranges widgets; a widget shows state or numbers kept elsewhere and holds no data itself." + anywhere,
			Run: func(c *Ctx) (any, string, error) {
				list, err := openBoards().list()
				if err != nil {
					return nil, "", err
				}
				var b strings.Builder
				for _, x := range list {
					fmt.Fprintf(&b, "%-24s %-24s %v widgets %v\n", x["id"], x["title"], x["widgets"], orEmpty(x["project"]))
				}
				return map[string]any{"boards": list}, b.String(), nil
			},
		},
		{
			Path:    []string{"board", "show"},
			Summary: "Print a board: its widgets in order, each with what it shows right now.",
			Args:    []Arg{{Name: "board", Summary: "The board's id or title. Default board_home.", Optional: true}},
			Run: func(c *Ctx) (any, string, error) {
				view, err := openBoards().view(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				var out strings.Builder
				fmt.Fprintf(&out, "%v (%v)\n", view["title"], view["id"])
				widgets := asList(view["widgets"])
				for _, x := range widgets {
					w, _ := x.(map[string]any)
					v, _ := w["view"].(map[string]any)
					l, _ := w["layout"].(map[string]any)
					fmt.Fprintf(&out, "  %v  %-8v %vx%v  %v%s\n", v["id"], v["renderer"], l["w"], l["h"], v["title"], viewLine(v))
					// The drawings are for the page; a terminal gets the numbers.
					delete(v, "svg")
				}
				if len(widgets) == 0 {
					out.WriteString("  nothing on it yet\n")
				}
				return view, out.String(), nil
			},
		},
		{
			Path:    []string{"board", "put"},
			Summary: "Make a board, or change its title and what is on it.",
			Discussion: `The JSON may hold "title", "project", and one of: "widgets" (the whole arrangement, in order), "add" (widgets to put on it) or "remove" (widget ids to take off it). ` +
				`A placement is {"widget_id": "w_…", "layout": {"w": 2, "h": 2}}: w is 1 to 4 columns wide, h 1 to 4 rows high; a phone shows one column. ` +
				"A board with a project is shown on that project's page; board_home is shown at the top of the home page.",
			Args:     []Arg{{Name: "board", Summary: "The board's id, e.g. board_home or board_project-a."}, {Name: "json", Summary: "What to change; - reads standard input."}},
			Examples: []string{`daybook board put board_home '{"add": [{"widget_id": "w_3f9a1c2b4d5e"}]}'`},
			Run: func(c *Ctx) (any, string, error) {
				var in BoardInput
				if err := readJSONArg(c.Arg(1), &in); err != nil {
					return nil, "", err
				}
				b, err := openBoards().put(c.Arg(0), in)
				if err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "board": b}, fmt.Sprintf("%s has %d widgets.", b.ID, len(b.Widgets)), nil
			},
		},
		{
			Path:    []string{"board", "rm"},
			Summary: "Remove a board. Its widgets are kept.",
			Args:    []Arg{{Name: "board", Summary: "The board's id."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a board is removed"); err != nil {
					return nil, "", err
				}
				if err := openBoards().remove(c.Arg(0)); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Removed.", nil
			},
		},
		{
			Path:    []string{"widget", "list"},
			Summary: "List the widgets there are, on a board or not.",
			Run: func(c *Ctx) (any, string, error) {
				list, on, err := openBoards().widgets()
				if err != nil {
					return nil, "", err
				}
				if list == nil {
					list = []Widget{}
				}
				var b strings.Builder
				for _, w := range list {
					fmt.Fprintf(&b, "%s  %-8s %-40s %s\n", w.ID, w.Renderer, w.Title, strings.Join(on[w.ID], " "))
				}
				if len(list) == 0 {
					b.WriteString("No widgets. See `daybook widget add --help`.\n")
				}
				return map[string]any{"widgets": list}, b.String(), nil
			},
		},
		{
			Path:    []string{"widget", "show"},
			Summary: "Print one widget: what it is made of, and what it shows right now.",
			Args:    []Arg{{Name: "widget", Summary: "The widget's id."}},
			Run: func(c *Ctx) (any, string, error) {
				w, view, err := openBoards().widget(c.Arg(0))
				if err != nil {
					return nil, "", err
				}
				delete(view, "svg")
				raw, _ := json.MarshalIndent(w, "", "  ")
				return map[string]any{"widget": w, "view": view}, string(raw) + "\n\nnow:" + viewLine(view), nil
			},
		},
		{
			Path:       []string{"widget", "preview"},
			Summary:    "Check a widget and print what it would show, without saving it.",
			Discussion: widgetHelp + "\n\nWhat is wrong with it is said plainly, so correct it and try again. For a chart the numbers behind it are printed as a table: check them against what was asked for.",
			Args:       []Arg{{Name: "json", Summary: "The widget; - reads standard input."}},
			Opts:       []Opt{{Name: "svg", Value: "file", Summary: "Also write a chart's drawing to this file."}},
			Run: func(c *Ctx) (any, string, error) {
				var in WidgetInput
				if err := readJSONArg(c.Arg(0), &in); err != nil {
					return nil, "", err
				}
				view, notes, err := openBoards().preview(in)
				if err != nil {
					return nil, "", err
				}
				text := "It checks out:" + viewLine(view)
				if svg, ok := view["svg"].(string); ok && c.Str("svg") != "" {
					if err := os.WriteFile(c.Str("svg"), []byte(svg), 0o644); err != nil {
						return nil, "", err
					}
					text += "\nDrawing written to " + c.Str("svg")
				}
				delete(view, "svg")
				if notes == nil {
					notes = []string{}
				}
				for _, n := range notes {
					text += "\nnote: " + n
				}
				return map[string]any{"view": view, "notes": notes}, text, nil
			},
		},
		{
			Path:       []string{"widget", "add"},
			Summary:    "Make a widget, and put it on a board.",
			Discussion: widgetHelp + "\n\nTry it first with `daybook widget preview`.",
			Args:       []Arg{{Name: "json", Summary: "The widget; - reads standard input."}},
			Opts: []Opt{
				{Name: "board", Value: "id", Summary: "Put it on this board, e.g. board_home. Without it the widget is kept but shown nowhere."},
				{Name: "w", Value: "1-4", Summary: "How many columns wide."},
				{Name: "h", Value: "1-4", Summary: "How many rows high."},
			},
			Examples: []string{`daybook widget add '{"title": "DAU, last 30 days", "data_query": {"metric": "dau", "range": "30d"}, "renderer": "chart", "spec": {"type": "calendar"}}' --board board_home`},
			Run: func(c *Ctx) (any, string, error) {
				var in WidgetInput
				if err := readJSONArg(c.Arg(0), &in); err != nil {
					return nil, "", err
				}
				var layout Layout
				fmt.Sscan(c.Str("w"), &layout.W)
				fmt.Sscan(c.Str("h"), &layout.H)
				w, notes, b, err := openBoards().save("", in, c.Str("board"), layout)
				if err != nil {
					return nil, "", err
				}
				res := map[string]any{"ok": true, "widget": w, "notes": notes}
				text := "Made " + w.ID + "."
				if b != nil {
					res["board"] = *b
					text += " It is on " + b.ID + "."
				} else {
					text += " It is on no board yet: `daybook board put <board> '{\"add\": [{\"widget_id\": \"" + w.ID + "\"}]}'`."
				}
				for _, n := range notes {
					text += "\nnote: " + n
				}
				return res, text, nil
			},
		},
		{
			Path:       []string{"widget", "set"},
			Summary:    "Change a widget. Only the fields named in the JSON change.",
			Discussion: widgetHelp,
			Args:       []Arg{{Name: "widget", Summary: "The widget's id."}, {Name: "json", Summary: "The fields to change; - reads standard input."}},
			Examples:   []string{`daybook widget set w_3f9a1c2b4d5e '{"spec": {"type": "line"}, "data_query": {"metric": "dau", "range": "30d", "weekdays": [1,2,3,4,5]}}'`},
			Run: func(c *Ctx) (any, string, error) {
				var in WidgetInput
				if err := readJSONArg(c.Arg(1), &in); err != nil {
					return nil, "", err
				}
				w, notes, _, err := openBoards().save(c.Arg(0), in, "", Layout{})
				if err != nil {
					return nil, "", err
				}
				text := "Changed " + w.ID + "."
				for _, n := range notes {
					text += "\nnote: " + n
				}
				return map[string]any{"ok": true, "widget": w, "notes": notes}, text, nil
			},
		},
		{
			Path:    []string{"widget", "rm"},
			Summary: "Take a widget off every board and put it away. `daybook widget restore` brings it back within a month.",
			Args:    []Arg{{Name: "widget", Summary: "The widget's id."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := openBoards().putAway(c.Arg(0)); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Put away. `daybook widget restore " + c.Arg(0) + "` brings it back.", nil
			},
		},
		{
			Path:    []string{"widget", "restore"},
			Summary: "Bring back a widget that was removed in the last month.",
			Args:    []Arg{{Name: "widget", Summary: "The widget's id."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := openBoards().bringBack(c.Arg(0)); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Back. It is on no board: `daybook board put`.", nil
			},
		},
	}
}

// viewLine says in a line what a widget shows right now.
func viewLine(v map[string]any) string {
	if e, ok := v["error"]; ok {
		return fmt.Sprintf("  (broken: %v)", e)
	}
	if v["empty"] == true {
		return "  (no data yet)"
	}
	switch v["renderer"] {
	case "stat":
		if p, ok := v["value"].(*float64); ok && p != nil {
			return "  " + fmtFull(*p, asText(v["unit"]))
		}
		if f, ok := v["value"].(float64); ok {
			return "  " + fmtFull(f, asText(v["unit"]))
		}
	case "chart", "table":
		if t, ok := v["table"].(map[string]any); ok {
			var b strings.Builder
			cols, _ := t["columns"].([]string)
			rows, _ := t["rows"].([][]string)
			fmt.Fprintf(&b, "  %d rows\n    %s", len(rows), strings.Join(cols, " | "))
			for i, r := range rows {
				if i >= 6 && i < len(rows)-3 {
					if i == 6 {
						b.WriteString("\n    …")
					}
					continue
				}
				b.WriteString("\n    " + strings.Join(r, " | "))
			}
			return b.String()
		}
	case "state":
		if list, ok := v["states"].([]StateEntry); ok {
			var b strings.Builder
			for _, e := range list {
				b.WriteString("\n    " + stateLine(e))
			}
			return b.String()
		}
	case "snapshot":
		if c, ok := v["source"].(SourceCard); ok {
			return "\n    " + sourceLine(c)
		}
	}
	return ""
}
