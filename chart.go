package main

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// A chart widget is described the way ECharts describes a chart: an option
// object, plain JSON. Daybook reads the part of it that says what is plotted
// (axes, series, their data) and draws it itself, as SVG, in the page's own
// colours and type. Nothing in an option is ever run: there is no script in
// what comes out, a key that would hold code (formatter and its kin) is
// refused, and what an option says about colours and fonts is left out so
// that every chart on a board looks like the others.
//
// Supported: line, area and bar series over categories or dates (grouped or
// stacked, one value axis), horizontal bars, scatter, heatmap, calendar
// heatmap, and pie, which is drawn as ranked bars with each part's share.

type chartSeries struct {
	Name   string
	Type   string // line, area, bar, scatter
	Stack  string
	Values []*float64   // one per category
	XY     [][2]float64 // scatter
}

type refLine struct {
	Name  string
	Value float64
}

type heatCell struct {
	X, Y int
	V    float64
}

type chartModel struct {
	Kind   string // cartesian, hbar, scatter, heatmap, calendar
	Title  string
	Unit   string
	Cats   []string
	Dates  bool
	Series []chartSeries
	XName  string
	YName  string
	YMin   *float64
	YMax   *float64
	Refs   []refLine
	HX, HY []string
	Cells  []heatCell
	VMin   *float64
	VMax   *float64
	Days   map[string]float64
	Share  bool // print each bar's share of the whole
	Notes  []string
}

// dataset is what a widget's data query brought: named, dated values.
type dataset struct {
	Name   string
	Unit   string
	Points []SeriesPoint
}

const (
	maxChartSeries = 7
	maxChartCats   = 400
	maxChartCells  = 6000
)

var (
	codeKeyRe  = regexp.MustCompile(`(?i)formatter|renderitem|callback|handler|^on[A-Z]`)
	codeTextRe = regexp.MustCompile(`^\s*(function\s*[\w$]*\s*\(|\([^)]*\)\s*=>|[A-Za-z_$][\w$]*\s*=>)|(?i)javascript:|<script`)
	isoDateRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	chartTypes = []string{"line", "area", "bar", "scatter", "heatmap", "calendar", "pie"}
)

// scanForCode refuses an option that carries anything meant to be run.
func scanForCode(v any, path string) error {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if codeKeyRe.MatchString(k) {
				return usageErr("leave it out: Daybook formats numbers itself; set \"unit\" for a unit",
					"%s.%s would hold code, and a chart is plain data.", path, k)
			}
			if err := scanForCode(child, path+"."+k); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range x {
			if err := scanForCode(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case string:
		if codeTextRe.MatchString(x) {
			return usageErr("a chart is plain data: names, numbers, dates", "%s looks like code: %s", path, cut(x, 60))
		}
		if len(x) > 2000 {
			return usageErr("", "%s is a text of more than 2000 characters.", path)
		}
	}
	return nil
}

func asMap(v any) map[string]any {
	switch x := v.(type) {
	case map[string]any:
		return x
	case []any:
		if len(x) > 0 {
			m, _ := x[0].(map[string]any)
			return m
		}
	}
	return nil
}

func asText(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return fmtNumber(x)
	case bool:
		return strconv.FormatBool(x)
	}
	return ""
}

func numPtr(v any) *float64 {
	if n, ok := v.(float64); ok && !math.IsNaN(n) && !math.IsInf(n, 0) {
		return &n
	}
	if s, ok := v.(string); ok {
		if n, _, ok := parseNumber(s); ok {
			return &n
		}
	}
	return nil
}

// buildChart reads an option and the data a query brought into what is drawn.
func buildChart(spec json.RawMessage, sets []dataset, title string) (*chartModel, error) {
	var opt map[string]any
	if len(spec) == 0 {
		spec = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(spec, &opt); err != nil {
		return nil, usageErr(`e.g. {"type": "line"} or {"xAxis": {"type": "category"}, "yAxis": {}, "series": [{"type": "bar"}]}`, "a chart's spec is a JSON object: %v", err)
	}
	if err := scanForCode(opt, "spec"); err != nil {
		return nil, err
	}
	m := &chartModel{Title: title, Unit: asText(opt["unit"])}
	for _, k := range []string{"radar", "polar", "geo", "parallel", "singleAxis", "angleAxis", "radiusAxis", "graphic", "timeline", "dataset"} {
		if _, has := opt[k]; has {
			return nil, usageErr("supported: "+strings.Join(chartTypes, ", "), "%s is not something Daybook draws.", k)
		}
	}
	for _, k := range []string{"color", "backgroundColor", "textStyle", "grid", "tooltip", "legend", "animation", "dataZoom", "toolbox", "aria"} {
		if _, has := opt[k]; has && (k == "color" || k == "backgroundColor" || k == "textStyle") {
			m.Notes = append(m.Notes, k+" is left out: a chart takes the colours and type of the user's theme")
		}
	}
	for _, axis := range []string{"xAxis", "yAxis"} {
		if list, ok := opt[axis].([]any); ok && len(list) > 1 {
			return nil, usageErr("one value axis per chart: make two widgets, or index both series to a common base",
				"%s has %d axes; two scales on one plot invent a relation that is not in the data.", axis, len(list))
		}
	}
	xa, ya := asMap(opt["xAxis"]), asMap(opt["yAxis"])
	m.XName, m.YName = asText(xa["name"]), asText(ya["name"])
	m.YMin, m.YMax = numPtr(ya["min"]), numPtr(ya["max"])
	if t := asMap(opt["title"]); t != nil && m.Title == "" {
		m.Title = asText(t["text"])
	}

	// The series, or the short form: a type, and one series per queried set.
	var series []map[string]any
	if list, ok := opt["series"].([]any); ok {
		for _, s := range list {
			sm, ok := s.(map[string]any)
			if !ok {
				return nil, usageErr("", "each of spec.series is an object.")
			}
			series = append(series, sm)
		}
	} else if sm, ok := opt["series"].(map[string]any); ok {
		series = append(series, sm)
	}
	short := asText(opt["type"])
	if len(series) == 0 {
		if short == "" {
			short = "line"
		}
		if !contains(chartTypes, short) {
			return nil, usageErr("one of: "+strings.Join(chartTypes, ", "), "%q is not a type of chart.", short)
		}
		if len(sets) == 0 {
			return nil, usageErr(`give "series" with data, or a data_query that names a metric`, "there is nothing to draw.")
		}
		n := len(sets)
		if short == "heatmap" || short == "calendar" || short == "pie" {
			n = 1
		}
		for i := 0; i < n; i++ {
			s := map[string]any{"type": short, "name": sets[i].Name}
			if short == "area" {
				s["type"], s["areaStyle"] = "line", map[string]any{}
			}
			if short == "calendar" {
				s["type"], s["coordinateSystem"] = "heatmap", "calendar"
			}
			if st, ok := opt["stack"]; ok && st != false && short != "scatter" {
				s["stack"] = "all"
			}
			series = append(series, s)
		}
	}
	if len(series) > 40 {
		return nil, usageErr("", "a chart has at most %d series.", maxChartSeries)
	}

	// What kind of chart this is.
	kinds := map[string]int{}
	for i, s := range series {
		t := asText(s["type"])
		if t == "" {
			t = "line"
		}
		if n, ok := s["yAxisIndex"].(float64); ok && n > 0 {
			return nil, usageErr("one value axis per chart: make two widgets, or index both series to a common base",
				"series %d is on a second axis; two scales on one plot invent a relation that is not in the data.", i)
		}
		switch t {
		case "line", "bar", "scatter", "heatmap", "pie":
		case "area":
			s["type"], s["areaStyle"] = "line", map[string]any{}
			t = "line"
		default:
			return nil, usageErr("supported: line, bar, scatter, heatmap, pie (and \"type\": \"area\" or \"calendar\" in the short form)", "Daybook does not draw a %s series.", t)
		}
		kinds[t]++
	}
	_, hasCalendar := opt["calendar"]
	switch {
	case kinds["heatmap"] > 0:
		if len(series) > 1 {
			return nil, usageErr("", "a heatmap has one series.")
		}
		m.Kind = "heatmap"
		if hasCalendar || asText(series[0]["coordinateSystem"]) == "calendar" {
			m.Kind = "calendar"
		}
	case kinds["pie"] > 0:
		if len(series) > 1 {
			return nil, usageErr("", "a pie has one series.")
		}
		m.Kind, m.Share = "hbar", true
		m.Notes = append(m.Notes, "a pie is drawn as ranked bars with each part's share: bars on one baseline compare more exactly than slices")
	case kinds["scatter"] == len(series) && asText(xa["type"]) != "category" && asText(xa["type"]) != "time":
		m.Kind = "scatter"
	case asText(ya["type"]) == "category":
		m.Kind = "hbar"
	default:
		m.Kind = "cartesian"
	}

	// A series' data: what the option holds, or the set a query brought.
	dataOf := func(i int, s map[string]any) ([]any, *dataset, error) {
		pick := func(ref string) (*dataset, error) {
			ref = strings.TrimPrefix(ref, "$")
			if n, err := strconv.Atoi(ref); err == nil {
				if n < 0 || n >= len(sets) {
					return nil, usageErr("", "series %d asks for set $%d, and the data query brought %d.", i, n, len(sets))
				}
				return &sets[n], nil
			}
			for k := range sets {
				if strings.EqualFold(sets[k].Name, ref) {
					return &sets[k], nil
				}
			}
			return nil, usageErr("", "series %d asks for $%s, and the data query brought no set of that name.", i, ref)
		}
		switch d := s["data"].(type) {
		case []any:
			return d, nil, nil
		case string:
			ds, err := pick(d)
			return nil, ds, err
		case nil:
			if i < len(sets) {
				return nil, &sets[i], nil
			}
			return nil, nil, usageErr(`give it "data", or a data_query with a set for it`, "series %d has no data.", i)
		}
		return nil, nil, usageErr("", "series %d: data is a list, or \"$0\" for the first queried set.", i)
	}
	nameOf := func(i int, s map[string]any, ds *dataset) string {
		if n := asText(s["name"]); n != "" {
			return cut(n, 60)
		}
		if ds != nil && ds.Name != "" {
			return ds.Name
		}
		return fmt.Sprintf("series %d", i+1)
	}
	useUnit := func(ds *dataset) {
		if ds != nil && m.Unit == "" {
			m.Unit = ds.Unit
		}
	}

	switch m.Kind {
	case "calendar":
		raw, ds, err := dataOf(0, series[0])
		if err != nil {
			return nil, err
		}
		useUnit(ds)
		m.Days = map[string]float64{}
		if ds != nil {
			for _, p := range ds.Points {
				m.Days[p.Date] = p.Value
			}
		}
		for _, item := range raw {
			pair, _ := item.([]any)
			if len(pair) < 2 || !isoDateRe.MatchString(asText(pair[0])) {
				return nil, usageErr(`e.g. ["2026-12-24", 12345]`, "a calendar heatmap's data is [date, value] pairs.")
			}
			if v := numPtr(pair[1]); v != nil {
				m.Days[asText(pair[0])] = *v
			}
		}
		if len(m.Days) > 800 {
			return nil, usageErr("", "a calendar heatmap shows at most 800 days.")
		}
	case "heatmap":
		raw, ds, err := dataOf(0, series[0])
		if err != nil {
			return nil, err
		}
		if ds != nil {
			return nil, usageErr(`use "type": "calendar" for one metric over days; a grid needs data of [x, y, value]`, "a heatmap grid cannot be made from one metric's dated values.")
		}
		labels := func(a map[string]any) []string {
			var out []string
			list, _ := a["data"].([]any)
			for _, x := range list {
				out = append(out, cut(asText(x), 40))
			}
			return out
		}
		m.HX, m.HY = labels(xa), labels(ya)
		index := func(list *[]string, v any) int {
			if n, ok := v.(float64); ok && n == math.Trunc(n) && n >= 0 && int(n) < len(*list) {
				return int(n)
			}
			s := cut(asText(v), 40)
			for i, x := range *list {
				if x == s {
					return i
				}
			}
			*list = append(*list, s)
			return len(*list) - 1
		}
		for _, item := range raw {
			cell, _ := item.([]any)
			if len(cell) < 3 {
				return nil, usageErr(`e.g. ["Mon", "09:00", 12]`, "a heatmap's data is [x, y, value] triples.")
			}
			v := numPtr(cell[2])
			if v == nil {
				continue
			}
			m.Cells = append(m.Cells, heatCell{X: index(&m.HX, cell[0]), Y: index(&m.HY, cell[1]), V: *v})
		}
		if len(m.Cells) == 0 || len(m.HX)*len(m.HY) > maxChartCells {
			return nil, usageErr("", "a heatmap has between 1 and %d cells.", maxChartCells)
		}
		vm := asMap(opt["visualMap"])
		m.VMin, m.VMax = numPtr(vm["min"]), numPtr(vm["max"])
	case "scatter":
		if len(series) > 3 {
			return nil, usageErr("fold the rest into one, or make a widget per group", "a scatter plot tells at most 3 groups apart by colour.")
		}
		for i, s := range series {
			raw, ds, err := dataOf(i, s)
			if err != nil {
				return nil, err
			}
			if ds != nil {
				return nil, usageErr("", "a scatter plot needs [x, y] pairs; a metric's dated values make a line.")
			}
			cs := chartSeries{Name: nameOf(i, s, nil), Type: "scatter"}
			for _, item := range raw {
				pair, _ := item.([]any)
				if om, ok := item.(map[string]any); ok {
					pair, _ = om["value"].([]any)
				}
				if len(pair) < 2 {
					return nil, usageErr("e.g. [3.2, 41]", "a scatter series' data is [x, y] pairs.")
				}
				x, y := numPtr(pair[0]), numPtr(pair[1])
				if x != nil && y != nil {
					cs.XY = append(cs.XY, [2]float64{*x, *y})
				}
			}
			if len(cs.XY) > 2000 {
				return nil, usageErr("", "a scatter series has at most 2000 points.")
			}
			m.Series = append(m.Series, cs)
		}
	default: // cartesian and hbar: values over categories
		axis := xa
		if m.Kind == "hbar" && !m.Share {
			axis = ya
		}
		given := false
		if list, ok := axis["data"].([]any); ok {
			given = true
			for _, x := range list {
				m.Cats = append(m.Cats, cut(asText(x), 60))
			}
		}
		pos := map[string]int{}
		for i, c := range m.Cats {
			pos[c] = i
		}
		type cell struct {
			cat string
			v   *float64
		}
		var all [][]cell
		for i, s := range series {
			raw, ds, err := dataOf(i, s)
			if err != nil {
				return nil, err
			}
			useUnit(ds)
			var cells []cell
			if ds != nil {
				for _, p := range ds.Points {
					v := p.Value
					cells = append(cells, cell{p.Date, &v})
				}
			}
			for k, item := range raw {
				switch x := item.(type) {
				case []any:
					if len(x) < 2 {
						return nil, usageErr("", "series %d: a data pair is [x, value].", i)
					}
					cells = append(cells, cell{cut(asText(x[0]), 60), numPtr(x[1])})
				case map[string]any:
					name := asText(x["name"])
					if pair, ok := x["value"].([]any); ok && len(pair) >= 2 {
						cells = append(cells, cell{cut(asText(pair[0]), 60), numPtr(pair[1])})
					} else {
						if name == "" && k < len(m.Cats) {
							name = m.Cats[k]
						}
						cells = append(cells, cell{cut(name, 60), numPtr(x["value"])})
					}
				default:
					c := strconv.Itoa(k + 1)
					if given && k < len(m.Cats) {
						c = m.Cats[k]
					}
					cells = append(cells, cell{c, numPtr(item)})
				}
			}
			for _, c := range cells {
				if _, ok := pos[c.cat]; !ok && !given {
					pos[c.cat] = len(m.Cats)
					m.Cats = append(m.Cats, c.cat)
				}
			}
			all = append(all, cells)
			t := asText(s["type"])
			if t == "" || t == "pie" || t == "scatter" {
				t = map[string]string{"": "line", "pie": "bar", "scatter": "line"}[t]
			}
			if _, area := s["areaStyle"]; area && t == "line" {
				t = "area"
			}
			m.Series = append(m.Series, chartSeries{Name: nameOf(i, s, ds), Type: t, Stack: asText(s["stack"])})
			if ml := asMap(s["markLine"]); ml != nil {
				list, _ := ml["data"].([]any)
				for _, item := range list {
					im, _ := item.(map[string]any)
					if v := numPtr(im["yAxis"]); v != nil && len(m.Refs) < 4 {
						m.Refs = append(m.Refs, refLine{Name: cut(asText(im["name"]), 40), Value: *v})
					}
				}
			}
		}
		// Dates go in order, whatever order they came in.
		m.Dates = len(m.Cats) > 0
		for _, c := range m.Cats {
			m.Dates = m.Dates && isoDateRe.MatchString(c)
		}
		if m.Dates && !given {
			sort.Strings(m.Cats)
			for i, c := range m.Cats {
				pos[c] = i
			}
		}
		for i, cells := range all {
			vals := make([]*float64, len(m.Cats))
			for _, c := range cells {
				if at, ok := pos[c.cat]; ok && c.v != nil {
					vals[at] = c.v
				}
			}
			m.Series[i].Values = vals
		}
		if len(m.Cats) == 0 {
			return nil, usageErr("", "there is nothing to draw: the data is empty.")
		}
		if len(m.Cats) > maxChartCats {
			return nil, usageErr("ask for a shorter range, or bucket by week or month", "%d points along the axis are more than fit; the most is %d.", len(m.Cats), maxChartCats)
		}
		if m.Kind == "hbar" {
			if len(m.Series) > 1 {
				return nil, usageErr("use vertical bars (a category xAxis) to compare several series", "horizontal bars show one series.")
			}
			m.Series[0].Type = "bar"
			if m.Share {
				// Largest first: a ranking, which is what the eye wants from parts of a whole.
				order := make([]int, len(m.Cats))
				for i := range order {
					order[i] = i
				}
				v := m.Series[0].Values
				sort.SliceStable(order, func(a, b int) bool {
					va, vb := 0.0, 0.0
					if v[order[a]] != nil {
						va = *v[order[a]]
					}
					if v[order[b]] != nil {
						vb = *v[order[b]]
					}
					return va > vb
				})
				cats, vals := make([]string, len(order)), make([]*float64, len(order))
				for i, o := range order {
					cats[i], vals[i] = m.Cats[o], v[o]
				}
				m.Cats, m.Series[0].Values = cats, vals
			}
			if len(m.Cats) > 60 {
				return nil, usageErr("", "at most 60 bars.")
			}
		}
	}
	if len(m.Series) > maxChartSeries {
		return nil, usageErr("fold the smallest into \"Other\", or make a widget per group",
			"%d series are more than can be told apart by colour; the most is %d.", len(m.Series), maxChartSeries)
	}
	return m, nil
}

// ---- drawing ----

func svgEsc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&#39;").Replace(s)
}

// textWidth guesses how wide a text is drawn at a size: there is nothing to
// measure with on a server, and a guess that errs wide only costs a little air.
func textWidth(s string, size float64) float64 {
	w := 0.0
	for _, r := range s {
		switch {
		case r > 0x2E7F:
			w += 1.0
		case unicode.IsUpper(r) || r == 'm' || r == 'w' || r == '%' || r == '@':
			w += 0.72
		case r == 'i' || r == 'l' || r == '.' || r == ',' || r == ':' || r == ' ' || r == '1' || r == '/' || r == '\'':
			w += 0.34
		default:
			w += 0.58
		}
	}
	return w * size
}

// fitText cuts a text to a width, with an ellipsis.
func fitText(s string, size, width float64) string {
	if textWidth(s, size) <= width {
		return s
	}
	r := []rune(s)
	for len(r) > 1 && textWidth(string(r)+"…", size) > width {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

func commas(v float64, decimals int) string {
	s := strconv.FormatFloat(math.Abs(v), 'f', decimals, 64)
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	out := b.String()
	if frac = strings.TrimRight(frac, "0"); frac != "" {
		out += "." + frac
	}
	if v < 0 {
		out = "−" + out
	}
	return out
}

// fmtFull writes a value in full, for a tooltip or a table.
func fmtFull(v float64, unit string) string {
	d := 2
	if math.Abs(v) >= 1000 {
		d = 0
	}
	if v != math.Trunc(v) && math.Abs(v) < 10 {
		d = 3
	}
	return commas(v, d) + unitSuffix(unit)
}

func unitSuffix(unit string) string {
	if unit == "" {
		return ""
	}
	if unit == "%" || unit == "°" || len([]rune(unit)) == 1 && !unicode.IsLetter([]rune(unit)[0]) {
		return unit
	}
	return " " + unit
}

// fmtCompact writes a value short: 1,284 · 12.9K · 4.2M.
func fmtCompact(v float64) string {
	a := math.Abs(v)
	switch {
	case a >= 1e9:
		return commas(v/1e9, 1) + "B"
	case a >= 1e6:
		return commas(v/1e6, 1) + "M"
	case a >= 1e4:
		return commas(v/1e3, 1) + "K"
	case a >= 100 || v == math.Trunc(v):
		return commas(v, 0)
	case a >= 1:
		return commas(v, 1)
	}
	return commas(v, 2)
}

// niceTicks picks round values that span a range.
func niceTicks(lo, hi float64, want int) []float64 {
	if hi <= lo {
		hi = lo + 1
	}
	raw := (hi - lo) / float64(max(want, 1))
	mag := math.Pow(10, math.Floor(math.Log10(raw)))
	step := mag * 10
	for _, m := range []float64{1, 2, 2.5, 5, 10} {
		if raw <= m*mag {
			step = m * mag
			break
		}
	}
	// The first and the last tick enclose everything: what is drawn between
	// them never leaves the plot.
	first, last := math.Floor(lo/step+1e-9), math.Ceil(hi/step-1e-9)
	var out []float64
	for i := first; i <= last; i++ {
		out = append(out, i*step)
	}
	return out
}

func tickLabels(ticks []float64) []string {
	compact := false
	whole := true
	for _, t := range ticks {
		compact = compact || math.Abs(t) >= 10000
		whole = whole && t == math.Trunc(t)
	}
	out := make([]string, len(ticks))
	for i, t := range ticks {
		switch {
		case compact:
			out[i] = fmtCompact(t)
		case whole:
			out[i] = commas(t, 0)
		default:
			out[i] = commas(t, 2)
		}
	}
	return out
}

var monthsEN = []string{"Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"}

// dateLabels writes dates short for an axis: 12/24, or the month when every
// one is the first of a month.
func dateLabels(cats []string, lang string) []string {
	monthly := len(cats) > 1
	for _, c := range cats {
		monthly = monthly && strings.HasSuffix(c, "-01")
	}
	out := make([]string, len(cats))
	for i, c := range cats {
		mo, _ := strconv.Atoi(c[5:7])
		day, _ := strconv.Atoi(c[8:10])
		switch {
		case monthly && lang == "zh":
			out[i] = fmt.Sprintf("%d月", mo)
		case monthly:
			out[i] = monthsEN[(mo+11)%12]
		default:
			out[i] = fmt.Sprintf("%d/%d", mo, day)
		}
	}
	return out
}

func slotColour(i int) string { return fmt.Sprintf("var(--s%d)", i%maxChartSeries+1) }

// tipHTML is the tooltip of one position: its name, then every series there,
// the value leading. It is HTML for the page's tooltip, with every text in
// it escaped; the caller escapes it once more as an attribute.
func tipHTML(head string, rows [][3]string) string {
	var b strings.Builder
	b.WriteString("<b>" + svgEsc(head) + "</b>")
	for _, r := range rows {
		sw := ""
		if r[0] != "" {
			sw = `<i class="sw" style="background:` + r[0] + `"></i>`
		}
		b.WriteString(`<div class="tt">` + sw + svgEsc(r[1]) + `<span>` + svgEsc(r[2]) + `</span></div>`)
	}
	return b.String()
}

// chartCSS styles a chart that stands alone, outside the page: the page's
// light colours, written out.
const chartCSS = `<style>
svg{--bg:#fbfaf8;--line:#e3dfd8;--text:#24221f;--dim:#7a756c;--s1:#257de0;--s2:#f47230;--s3:#00b894;--s4:#f2a600;--s5:#ee7fac;--s6:#008a17;--s7:#6a4ce2;
--q1:#cce3fd;--q2:#9dc8f7;--q3:#6aabf1;--q4:#338ced;--q5:#2370cd;--q6:#1757ac;--q7:#0e3d7e;background:var(--bg);font-family:system-ui,-apple-system,"Segoe UI",sans-serif}
.c-grid{stroke:var(--line);stroke-width:1}.c-base{stroke:var(--dim);stroke-width:1;opacity:.55}.c-ax{fill:var(--dim);font-size:11px;font-variant-numeric:tabular-nums}
.c-lab{fill:var(--text);font-size:11px}.c-ln{fill:none;stroke-width:2;stroke-linejoin:round;stroke-linecap:round}.c-area{opacity:.1;stroke:none}
.c-dot{stroke:var(--bg);stroke-width:2}.c-ref{stroke:var(--dim);stroke-width:1.5;stroke-dasharray:6 4}.c-xh,.c-hd{visibility:hidden}.c-empty{fill:var(--line);opacity:.5}
</style>`

type svgOut struct {
	strings.Builder
}

func (o *svgOut) f(format string, a ...any) { fmt.Fprintf(&o.Builder, format, a...) }

func open(o *svgOut, w, h float64, title string, standalone bool) {
	o.f(`<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f" role="img" aria-label="%s">`, w, h, w, h, svgEsc(title))
	if standalone {
		o.WriteString(chartCSS)
	}
}

// legend draws one key per series and returns the height it took.
func (m *chartModel) legend(o *svgOut, w, y float64) float64 {
	if len(m.Series) < 2 {
		return 0
	}
	x, row := 0.0, 0.0
	for i, s := range m.Series {
		name := fitText(s.Name, 11, w-24)
		need := 18 + textWidth(name, 11) + 16
		if x > 0 && x+need > w {
			x, row = 0, row+18
		}
		if s.Type == "line" {
			o.f(`<rect x="%.1f" y="%.1f" width="12" height="2" rx="1" style="fill:%s"/>`, x, y+row+5, slotColour(i))
		} else {
			o.f(`<rect x="%.1f" y="%.1f" width="10" height="10" rx="2" style="fill:%s"/>`, x+1, y+row+1, slotColour(i))
		}
		o.f(`<text class="c-ax" x="%.1f" y="%.1f">%s</text>`, x+18, y+row+10, svgEsc(name))
		x += need
	}
	return row + 24
}

// svg draws the chart at a width. The height is a wish for the kinds whose
// height is free; a grid of cells or a list of bars takes what it needs.
func (m *chartModel) svg(width, height int, lang string, standalone bool) string {
	w, h := float64(min(max(width, 240), 2400)), float64(min(max(height, 140), 1200))
	switch m.Kind {
	case "hbar":
		return m.drawRows(w, lang, standalone)
	case "scatter":
		return m.drawScatter(w, h, standalone)
	case "heatmap":
		return m.drawGrid(w, standalone)
	case "calendar":
		return m.drawCalendar(w, lang, standalone)
	}
	return m.drawCartesian(w, h, lang, standalone)
}

func (m *chartModel) drawCartesian(w, h float64, lang string, standalone bool) string {
	o := &svgOut{}
	open(o, w, h, m.Title, standalone)
	n := len(m.Cats)

	// The value range: bars and areas grow from zero; a line may leave it.
	lo, hi := math.Inf(1), math.Inf(-1)
	fromZero := false
	stacks := map[string][]int{}
	var bars []int // bar series that stand alone, in order
	for i, s := range m.Series {
		if s.Type != "line" {
			fromZero = true
		}
		if s.Type == "bar" {
			if s.Stack != "" {
				if len(stacks[s.Stack]) == 0 {
					bars = append(bars, i)
				}
				stacks[s.Stack] = append(stacks[s.Stack], i)
			} else {
				bars = append(bars, i)
			}
		}
		for _, v := range s.Values {
			if v != nil {
				lo, hi = math.Min(lo, *v), math.Max(hi, *v)
			}
		}
	}
	for _, members := range stacks {
		for c := 0; c < n; c++ {
			up, down := 0.0, 0.0
			for _, i := range members {
				if v := m.Series[i].Values[c]; v != nil {
					if *v >= 0 {
						up += *v
					} else {
						down += *v
					}
				}
			}
			lo, hi = math.Min(lo, down), math.Max(hi, up)
		}
	}
	for _, r := range m.Refs {
		lo, hi = math.Min(lo, r.Value), math.Max(hi, r.Value)
	}
	if math.IsInf(lo, 0) {
		lo, hi = 0, 1
	}
	if fromZero || lo >= 0 && (hi-lo) > hi*0.35 || lo == hi {
		lo = math.Min(lo, 0)
	}
	if hi < 0 && fromZero {
		hi = 0
	}
	if m.YMin != nil && (!fromZero || *m.YMin <= 0) {
		lo = *m.YMin
	}
	if m.YMax != nil && *m.YMax > lo {
		hi = *m.YMax
	}
	ticks := niceTicks(lo, hi, int(math.Max(2, math.Min(5, (h-60)/44))))
	lo, hi = ticks[0], ticks[len(ticks)-1]
	labels := tickLabels(ticks)

	// Room: tick labels left, end labels right, the legend on top.
	left := 0.0
	for _, l := range labels {
		left = math.Max(left, textWidth(l, 11))
	}
	left += 10
	top := 8.0
	if head := strings.TrimSpace(m.YName + " " + strings.TrimSpace(m.Unit)); head != "" {
		o.f(`<text class="c-ax" x="0" y="11">%s</text>`, svgEsc(fitText(head, 11, w)))
		top += 14
	}
	top += m.legend(o, w, top-4)
	bottom := 24.0
	if m.XName != "" {
		bottom += 14
	}
	// End labels for lines: the last value of each, when few enough to read.
	type endLabel struct {
		y    float64
		text string
	}
	var ends []endLabel
	right := 12.0
	nLines := 0
	for _, s := range m.Series {
		if s.Type != "bar" {
			nLines++
		}
	}
	if nLines > 0 && nLines <= 4 {
		for _, s := range m.Series {
			if s.Type == "bar" {
				continue
			}
			if v := s.Values[n-1]; v != nil {
				right = math.Max(right, textWidth(fmtCompact(*v), 11)+14)
			}
		}
	}
	pw, ph := w-left-right, h-top-bottom
	if pw < 40 || ph < 40 {
		pw, ph = math.Max(pw, 40), math.Max(ph, 40)
	}
	Y := func(v float64) float64 { return top + ph*(1-(v-lo)/(hi-lo)) }
	band := pw / float64(n)
	X := func(i int) float64 { return left + band*(float64(i)+0.5) }
	zero := Y(math.Max(lo, math.Min(hi, 0)))

	for i, t := range ticks {
		o.f(`<line class="c-grid" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/><text class="c-ax" x="%.1f" y="%.1f" text-anchor="end">%s</text>`,
			left, w-right, Y(t), Y(t), left-6, Y(t)+4, labels[i])
	}
	o.f(`<line class="c-base" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, left, w-right, zero, zero)

	// Category labels, as many as fit side by side.
	xl := m.Cats
	if m.Dates {
		xl = dateLabels(m.Cats, lang)
	}
	widest := 0.0
	for _, l := range xl {
		widest = math.Max(widest, textWidth(l, 11))
	}
	widest = math.Min(widest, 90)
	every := int(math.Ceil((widest + 10) / band))
	for i, l := range xl {
		// Count back from the end, so the newest is always named.
		if (n-1-i)%max(every, 1) == 0 {
			o.f(`<text class="c-ax" x="%.1f" y="%.1f" text-anchor="middle">%s</text>`, X(i), h-bottom+16, svgEsc(fitText(l, 11, math.Max(band*float64(every)-6, 40))))
		}
	}
	if m.XName != "" {
		o.f(`<text class="c-ax" x="%.1f" y="%.1f" text-anchor="middle">%s</text>`, left+pw/2, h-4, svgEsc(fitText(m.XName, 11, pw)))
	}

	// Bars: at most 24 wide, a gap of 2 between neighbours and between the
	// segments of a stack, the data end rounded, the baseline end square.
	groups := len(bars)
	thick := 0.0
	if groups > 0 {
		thick = math.Min(24, (band*0.8-float64(groups-1)*2)/float64(groups))
		thick = math.Max(thick, 1)
	}
	barX := func(c, g int) float64 {
		total := float64(groups)*thick + float64(groups-1)*2
		return X(c) - total/2 + float64(g)*(thick+2)
	}
	// One group per category: its bars, the hairline and dots shown on hover,
	// and over them the area the pointer has to be in.
	labelAll := groups > 0 && n*groups <= 12
	for c := 0; c < n; c++ {
		o.WriteString(`<g class="c-col">`)
		var rows [][3]string
		for g, first := range bars {
			members := []int{first}
			if st := m.Series[first].Stack; st != "" {
				members = stacks[st]
			}
			up, down := zero, zero
			total, any := 0.0, false
			for k, i := range members {
				v := m.Series[i].Values[c]
				if v == nil || *v == 0 {
					continue
				}
				any = true
				total += *v
				size := math.Abs(Y(*v) - Y(0))
				y := up - size
				if *v < 0 {
					y = down
				}
				// The gap between segments is taken from the segment, never drawn.
				gap := 0.0
				if (*v >= 0 && up != zero) || (*v < 0 && down != zero) {
					gap = 2
				}
				last := k == len(members)-1 || !laterValue(m, members[k+1:], c, *v >= 0)
				drawH := math.Max(size-gap, 1)
				if *v >= 0 {
					o.WriteString(barPath(barX(c, g), y, thick, drawH, 4, "up", last, slotColour(i)))
					up -= size
				} else {
					o.WriteString(barPath(barX(c, g), y+gap, thick, drawH, 4, "down", last, slotColour(i)))
					down += size
				}
			}
			if any && labelAll && len(members) == 1 {
				ly := up - 5
				if total < 0 {
					ly = down + 13
				}
				o.f(`<text class="c-lab" x="%.1f" y="%.1f" text-anchor="middle">%s</text>`, barX(c, g)+thick/2, ly, fmtCompact(total))
			}
		}
		for i, s := range m.Series {
			if v := s.Values[c]; v != nil {
				rows = append(rows, [3]string{slotColour(i), s.Name, fmtFull(*v, m.Unit)})
			}
		}
		if len(rows) > 0 {
			if nLines > 0 {
				o.f(`<line class="c-xh c-base" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/>`, X(c), X(c), top, top+ph)
				for i, s := range m.Series {
					if v := s.Values[c]; v != nil && s.Type != "bar" {
						o.f(`<circle class="c-hd c-dot" cx="%.1f" cy="%.1f" r="4" style="fill:%s"/>`, X(c), Y(*v), slotColour(i))
					}
				}
			}
			head := m.Cats[c]
			if len(m.Series) == 1 {
				rows[0][1] = m.Series[0].Name
			}
			o.f(`<rect class="c-hit" x="%.1f" y="%.1f" width="%.1f" height="%.1f" fill="transparent" data-tip="%s"/>`,
				left+band*float64(c), top, band, ph, svgEsc(tipHTML(head, rows)))
		}
		o.WriteString(`</g>`)
	}

	// Lines and areas go over the bars; the pointer passes through them.
	o.WriteString(`<g pointer-events="none">`)
	for i, s := range m.Series {
		if s.Type == "bar" {
			continue
		}
		var run []string
		flush := func() {
			if len(run) == 0 {
				return
			}
			if s.Type == "area" && len(run) > 1 {
				first, last := strings.Split(run[0], ",")[0], strings.Split(run[len(run)-1], ",")[0]
				o.f(`<polygon class="c-area" points="%s %s,%.1f %s,%.1f" style="fill:%s"/>`, strings.Join(run, " "), last, zero, first, zero, slotColour(i))
			}
			if len(run) == 1 {
				xy := strings.Split(run[0], ",")
				o.f(`<circle class="c-dot" cx="%s" cy="%s" r="4" style="fill:%s"/>`, xy[0], xy[1], slotColour(i))
			} else {
				o.f(`<polyline class="c-ln" points="%s" style="stroke:%s"/>`, strings.Join(run, " "), slotColour(i))
			}
			run = nil
		}
		lastAt := -1
		for c, v := range s.Values {
			if v == nil {
				flush()
				continue
			}
			run = append(run, fmt.Sprintf("%.1f,%.1f", X(c), Y(*v)))
			lastAt = c
		}
		flush()
		if lastAt >= 0 {
			v := *s.Values[lastAt]
			o.f(`<circle class="c-dot" cx="%.1f" cy="%.1f" r="4" style="fill:%s"/>`, X(lastAt), Y(v), slotColour(i))
			if nLines <= 4 && lastAt == n-1 {
				ends = append(ends, endLabel{Y(v), fmtCompact(v)})
			}
		}
	}
	// End labels that would sit on each other are left to the tooltip.
	sort.Slice(ends, func(a, b int) bool { return ends[a].y < ends[b].y })
	prev := -100.0
	for _, e := range ends {
		if e.y-prev < 13 {
			continue
		}
		o.f(`<text class="c-lab" x="%.1f" y="%.1f">%s</text>`, X(n-1)+8, e.y+4, e.text)
		prev = e.y
	}
	for _, r := range m.Refs {
		if r.Value < lo || r.Value > hi {
			continue
		}
		label := strings.TrimSpace(r.Name + " " + fmtCompact(r.Value))
		o.f(`<line class="c-ref" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/><text class="c-ax" x="%.1f" y="%.1f" text-anchor="end">%s</text>`,
			left, w-right, Y(r.Value), Y(r.Value), w-right, Y(r.Value)-5, svgEsc(label))
	}
	o.WriteString(`</g></svg>`)
	return o.String()
}

// laterValue reports whether a later member of a stack has a value on the
// same side at a category: then this segment is not the stack's end.
func laterValue(m *chartModel, rest []int, c int, positive bool) bool {
	for _, i := range rest {
		if v := m.Series[i].Values[c]; v != nil && *v != 0 && (*v > 0) == positive {
			return true
		}
	}
	return false
}

// barPath draws a bar whose data end is rounded when it is the end of its
// stack, and whose other end is square.
func barPath(x, y, w, h, r float64, dir string, rounded bool, colour string) string {
	r = math.Min(r, math.Min(w/2, h))
	if !rounded || r < 0.5 {
		return fmt.Sprintf(`<rect class="c-bar" x="%.1f" y="%.1f" width="%.1f" height="%.1f" style="fill:%s"/>`, x, y, w, h, colour)
	}
	var d string
	switch dir {
	case "up":
		d = fmt.Sprintf("M%.1f,%.1fV%.1fQ%.1f,%.1f %.1f,%.1fH%.1fQ%.1f,%.1f %.1f,%.1fV%.1fZ", x, y+h, y+r, x, y, x+r, y, x+w-r, x+w, y, x+w, y+r, y+h)
	case "down":
		d = fmt.Sprintf("M%.1f,%.1fV%.1fQ%.1f,%.1f %.1f,%.1fH%.1fQ%.1f,%.1f %.1f,%.1fV%.1fZ", x, y, y+h-r, x, y+h, x+r, y+h, x+w-r, x+w, y+h, x+w, y+h-r, y)
	default: // right
		d = fmt.Sprintf("M%.1f,%.1fH%.1fQ%.1f,%.1f %.1f,%.1fV%.1fQ%.1f,%.1f %.1f,%.1fH%.1fZ", x, y, x+w-r, x+w, y, x+w, y+r, y+h-r, x+w, y+h, x+w-r, y+h, x)
	}
	return fmt.Sprintf(`<path class="c-bar" d="%s" style="fill:%s"/>`, d, colour)
}

// drawRows is horizontal bars: a name, a bar and a figure per row.
func (m *chartModel) drawRows(w float64, lang string, standalone bool) string {
	o := &svgOut{}
	vals := m.Series[0].Values
	total, hi := 0.0, 0.0
	for _, v := range vals {
		if v != nil {
			total += math.Abs(*v)
			hi = math.Max(hi, math.Abs(*v))
		}
	}
	if hi == 0 {
		hi = 1
	}
	const rowH, thick = 30.0, 16.0
	h := float64(len(m.Cats))*rowH + 6
	open(o, w, h, m.Title, standalone)
	nameW := 0.0
	figure := func(v float64) string {
		s := fmtCompact(v) + unitSuffix(m.Unit)
		if m.Share && total > 0 {
			s += fmt.Sprintf(" · %.0f%%", 100*math.Abs(v)/total)
		}
		return s
	}
	figW := 0.0
	for i, c := range m.Cats {
		nameW = math.Max(nameW, textWidth(c, 12))
		if vals[i] != nil {
			figW = math.Max(figW, textWidth(figure(*vals[i]), 11))
		}
	}
	nameW = math.Min(nameW, w*0.36)
	left, right := nameW+10, figW+10
	pw := math.Max(w-left-right, 30)
	for i, c := range m.Cats {
		y := float64(i)*rowH + 3
		o.WriteString(`<g class="c-col">`)
		o.f(`<text class="c-lab" x="0" y="%.1f" style="font-size:12px">%s</text>`, y+rowH/2+4, svgEsc(fitText(c, 12, nameW)))
		if v := vals[i]; v != nil {
			bw := math.Max(pw*math.Abs(*v)/hi, 1)
			o.WriteString(barPath(left, y+(rowH-thick)/2, bw, thick, 4, "right", true, slotColour(0)))
			o.f(`<text class="c-lab" x="%.1f" y="%.1f">%s</text>`, left+bw+6, y+rowH/2+4, svgEsc(figure(*v)))
			rows := [][3]string{{slotColour(0), m.Series[0].Name, fmtFull(*v, m.Unit)}}
			if m.Share && total > 0 {
				word := "share"
				if lang == "zh" {
					word = "占比"
				}
				rows = append(rows, [3]string{"", word, fmt.Sprintf("%.1f%%", 100*math.Abs(*v)/total)})
			}
			o.f(`<rect class="c-hit" x="0" y="%.1f" width="%.1f" height="%.1f" fill="transparent" data-tip="%s"/>`, y, w, rowH, svgEsc(tipHTML(c, rows)))
		}
		o.WriteString(`</g>`)
	}
	o.WriteString(`</svg>`)
	return o.String()
}

func (m *chartModel) drawScatter(w, h float64, standalone bool) string {
	o := &svgOut{}
	open(o, w, h, m.Title, standalone)
	xlo, xhi, ylo, yhi := math.Inf(1), math.Inf(-1), math.Inf(1), math.Inf(-1)
	for _, s := range m.Series {
		for _, p := range s.XY {
			xlo, xhi, ylo, yhi = math.Min(xlo, p[0]), math.Max(xhi, p[0]), math.Min(ylo, p[1]), math.Max(yhi, p[1])
		}
	}
	if math.IsInf(xlo, 0) {
		xlo, xhi, ylo, yhi = 0, 1, 0, 1
	}
	yt, xt := niceTicks(ylo, yhi, 4), niceTicks(xlo, xhi, int(math.Max(2, w/110)))
	ylo, yhi, xlo, xhi = yt[0], yt[len(yt)-1], xt[0], xt[len(xt)-1]
	yl, xl := tickLabels(yt), tickLabels(xt)
	left := 0.0
	for _, l := range yl {
		left = math.Max(left, textWidth(l, 11))
	}
	left += 10
	top := 8.0
	if m.YName != "" {
		o.f(`<text class="c-ax" x="0" y="11">%s</text>`, svgEsc(fitText(m.YName, 11, w)))
		top += 14
	}
	top += m.legend(o, w, top-4)
	bottom, right := 24.0, 14.0
	if m.XName != "" {
		bottom += 14
	}
	pw, ph := math.Max(w-left-right, 40), math.Max(h-top-bottom, 40)
	X := func(v float64) float64 { return left + pw*(v-xlo)/(xhi-xlo) }
	Y := func(v float64) float64 { return top + ph*(1-(v-ylo)/(yhi-ylo)) }
	for i, t := range yt {
		o.f(`<line class="c-grid" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/><text class="c-ax" x="%.1f" y="%.1f" text-anchor="end">%s</text>`, left, left+pw, Y(t), Y(t), left-6, Y(t)+4, yl[i])
	}
	for i, t := range xt {
		o.f(`<line class="c-grid" x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f"/><text class="c-ax" x="%.1f" y="%.1f" text-anchor="middle">%s</text>`, X(t), X(t), top, top+ph, X(t), top+ph+16, xl[i])
	}
	if m.XName != "" {
		o.f(`<text class="c-ax" x="%.1f" y="%.1f" text-anchor="middle">%s</text>`, left+pw/2, h-4, svgEsc(fitText(m.XName, 11, pw)))
	}
	xn, yn := m.XName, m.YName
	if xn == "" {
		xn = "x"
	}
	if yn == "" {
		yn = "y"
	}
	for i, s := range m.Series {
		for _, p := range s.XY {
			o.f(`<circle class="c-dot" cx="%.1f" cy="%.1f" r="4" style="fill:%s"/>`, X(p[0]), Y(p[1]), slotColour(i))
		}
	}
	// The area that answers the pointer is larger than the dot.
	for i, s := range m.Series {
		for _, p := range s.XY {
			tip := tipHTML(s.Name, [][3]string{{slotColour(i), xn, fmtFull(p[0], "")}, {"", yn, fmtFull(p[1], m.Unit)}})
			o.f(`<circle class="c-hit" cx="%.1f" cy="%.1f" r="12" fill="transparent" data-tip="%s"/>`, X(p[0]), Y(p[1]), svgEsc(tip))
		}
	}
	o.WriteString(`</svg>`)
	return o.String()
}

// scaleStep puts a value on the seven steps of the one-hue ramp.
func scaleStep(v, lo, hi float64) int {
	if hi <= lo {
		return 4
	}
	return int(math.Min(6, math.Max(0, math.Floor(7*(v-lo)/(hi-lo))))) + 1
}

// scaleLegend draws the ramp with the values at its ends.
func scaleLegend(o *svgOut, x, y, lo, hi float64, unit string) {
	a, b := fmtCompact(lo)+unitSuffix(unit), fmtCompact(hi)+unitSuffix(unit)
	o.f(`<text class="c-ax" x="%.1f" y="%.1f">%s</text>`, x, y+10, svgEsc(a))
	x += textWidth(a, 11) + 6
	for i := 1; i <= 7; i++ {
		o.f(`<rect x="%.1f" y="%.1f" width="12" height="12" rx="2" style="fill:var(--q%d)"/>`, x, y, i)
		x += 14
	}
	o.f(`<text class="c-ax" x="%.1f" y="%.1f">%s</text>`, x+4, y+10, svgEsc(b))
}

func (m *chartModel) drawGrid(w float64, standalone bool) string {
	o := &svgOut{}
	lo, hi := math.Inf(1), math.Inf(-1)
	for _, c := range m.Cells {
		lo, hi = math.Min(lo, c.V), math.Max(hi, c.V)
	}
	if m.VMin != nil {
		lo = *m.VMin
	}
	if m.VMax != nil {
		hi = *m.VMax
	}
	left := 0.0
	for _, l := range m.HY {
		left = math.Max(left, textWidth(l, 11))
	}
	left = math.Min(left, w*0.3) + 8
	nx, ny := len(m.HX), len(m.HY)
	cw := math.Max(6, math.Min(44, (w-left)/float64(nx)))
	ch := math.Max(14, math.Min(26, cw))
	top := 4.0
	h := top + float64(ny)*ch + 22 + 26
	open(o, w, h, m.Title, standalone)
	have := map[[2]int]bool{}
	for _, c := range m.Cells {
		have[[2]int{c.X, c.Y}] = true
	}
	for y := 0; y < ny; y++ {
		o.f(`<text class="c-ax" x="%.1f" y="%.1f" text-anchor="end">%s</text>`, left-8, top+float64(y)*ch+ch/2+4, svgEsc(fitText(m.HY[y], 11, left-8)))
		for x := 0; x < nx; x++ {
			if !have[[2]int{x, y}] {
				o.f(`<rect class="c-empty" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="2"/>`, left+float64(x)*cw+1, top+float64(y)*ch+1, cw-2, ch-2)
			}
		}
	}
	for _, c := range m.Cells {
		tip := tipHTML(m.HX[c.X]+" · "+m.HY[c.Y], [][3]string{{"", m.Series0Name(), fmtFull(c.V, m.Unit)}})
		o.f(`<rect class="c-cell" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="2" style="fill:var(--q%d)" data-tip="%s"/>`,
			left+float64(c.X)*cw+1, top+float64(c.Y)*ch+1, cw-2, ch-2, scaleStep(c.V, lo, hi), svgEsc(tip))
	}
	every := int(math.Ceil(48 / cw))
	for x := 0; x < nx; x++ {
		if x%max(every, 1) == 0 {
			o.f(`<text class="c-ax" x="%.1f" y="%.1f" text-anchor="middle">%s</text>`, left+float64(x)*cw+cw/2, top+float64(ny)*ch+14, svgEsc(fitText(m.HX[x], 11, cw*float64(every)-4)))
		}
	}
	scaleLegend(o, left, top+float64(ny)*ch+26, lo, hi, m.Unit)
	o.WriteString(`</svg>`)
	return o.String()
}

// Series0Name names what a one-series chart shows, for its tooltips.
func (m *chartModel) Series0Name() string {
	if len(m.Series) > 0 {
		return m.Series[0].Name
	}
	if m.Title != "" {
		return m.Title
	}
	return "value"
}

// drawCalendar is one cell per day: weeks across, Monday to Sunday down.
func (m *chartModel) drawCalendar(w float64, lang string, standalone bool) string {
	o := &svgOut{}
	var days []string
	lo, hi := math.Inf(1), math.Inf(-1)
	for d, v := range m.Days {
		days = append(days, d)
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	sort.Strings(days)
	if len(days) == 0 {
		open(o, w, 40, m.Title, standalone)
		o.WriteString(`</svg>`)
		return o.String()
	}
	if m.VMin != nil {
		lo = *m.VMin
	}
	if m.VMax != nil {
		hi = *m.VMax
	}
	first, _ := time.Parse(dateFmt, days[0])
	last, _ := time.Parse(dateFmt, days[len(days)-1])
	start := first.AddDate(0, 0, -((int(first.Weekday()) + 6) % 7)) // back to Monday
	weeks := int(last.Sub(start).Hours()/24)/7 + 1
	// A few weeks read best as a calendar: a row a week, a column a weekday,
	// filling the width. A long stretch runs the other way, a column a week.
	if weeks <= 8 {
		names := []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}
		if lang == "zh" {
			names = []string{"一", "二", "三", "四", "五", "六", "日"}
		}
		left, top := 40.0, 20.0
		cw, ch := math.Max(18, math.Min(64, (w-left)/7)), 26.0
		open(o, w, top+float64(weeks)*ch+12+22, m.Title, standalone)
		for i, n := range names {
			o.f(`<text class="c-ax" x="%.1f" y="12" text-anchor="middle">%s</text>`, left+float64(i)*cw+cw/2, n)
		}
		for wk := 0; wk < weeks; wk++ {
			monday := start.AddDate(0, 0, wk*7)
			o.f(`<text class="c-ax" x="0" y="%.1f">%d/%d</text>`, top+float64(wk)*ch+ch/2+4, int(monday.Month()), monday.Day())
			for d := 0; d < 7; d++ {
				day := monday.AddDate(0, 0, d)
				if day.Before(first) || day.After(last) {
					continue
				}
				x, y := left+float64(d)*cw, top+float64(wk)*ch
				key := day.Format(dateFmt)
				v, ok := m.Days[key]
				if !ok {
					o.f(`<rect class="c-empty" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="3"/>`, x+1, y+1, cw-2, ch-2)
					continue
				}
				tip := tipHTML(key, [][3]string{{"", m.Series0Name(), fmtFull(v, m.Unit)}})
				o.f(`<rect class="c-cell" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="3" style="fill:var(--q%d)" data-tip="%s"/>`, x+1, y+1, cw-2, ch-2, scaleStep(v, lo, hi), svgEsc(tip))
			}
		}
		scaleLegend(o, left, top+float64(weeks)*ch+10, lo, hi, m.Unit)
		o.WriteString(`</svg>`)
		return o.String()
	}
	left, top := 26.0, 18.0
	cell := math.Max(9, math.Min(22, (w-left)/float64(weeks)))
	h := top + 7*cell + 12 + 22
	open(o, w, h, m.Title, standalone)
	names := []string{"Mon", "", "Wed", "", "Fri", "", ""}
	if lang == "zh" {
		names = []string{"一", "", "三", "", "五", "", ""}
	}
	for i, n := range names {
		if n != "" {
			o.f(`<text class="c-ax" x="0" y="%.1f">%s</text>`, top+float64(i)*cell+cell/2+4, n)
		}
	}
	lastMonth := time.Month(0)
	lastLabelX := -100.0
	for wk := 0; wk < weeks; wk++ {
		for d := 0; d < 7; d++ {
			day := start.AddDate(0, 0, wk*7+d)
			if day.Before(first) || day.After(last) {
				continue
			}
			x, y := left+float64(wk)*cell, top+float64(d)*cell
			if day.Month() != lastMonth {
				lastMonth = day.Month()
				label := monthsEN[day.Month()-1]
				if lang == "zh" {
					label = fmt.Sprintf("%d月", int(day.Month()))
				}
				if x-lastLabelX > 30 {
					o.f(`<text class="c-ax" x="%.1f" y="11">%s</text>`, x, label)
					lastLabelX = x
				}
			}
			key := day.Format(dateFmt)
			v, ok := m.Days[key]
			if !ok {
				o.f(`<rect class="c-empty" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="2"/>`, x+1, y+1, cell-2, cell-2)
				continue
			}
			tip := tipHTML(key, [][3]string{{"", m.Series0Name(), fmtFull(v, m.Unit)}})
			o.f(`<rect class="c-cell" x="%.1f" y="%.1f" width="%.1f" height="%.1f" rx="2" style="fill:var(--q%d)" data-tip="%s"/>`, x+1, y+1, cell-2, cell-2, scaleStep(v, lo, hi), svgEsc(tip))
		}
	}
	scaleLegend(o, left, top+7*cell+10, lo, hi, m.Unit)
	o.WriteString(`</svg>`)
	return o.String()
}

// table is the chart's numbers as rows: the way to read every value without
// a pointer, and what an agent checks its chart against.
func (m *chartModel) table() (cols []string, rows [][]string) {
	cell := func(v *float64) string {
		if v == nil {
			return ""
		}
		return fmtFull(*v, m.Unit)
	}
	switch m.Kind {
	case "calendar":
		cols = []string{"date", m.Series0Name()}
		var days []string
		for d := range m.Days {
			days = append(days, d)
		}
		sort.Strings(days)
		for _, d := range days {
			v := m.Days[d]
			rows = append(rows, []string{d, cell(&v)})
		}
	case "heatmap":
		cols = append([]string{""}, m.HX...)
		grid := make([][]string, len(m.HY))
		for y := range grid {
			grid[y] = make([]string, len(m.HX)+1)
			grid[y][0] = m.HY[y]
		}
		for _, c := range m.Cells {
			v := c.V
			grid[c.Y][c.X+1] = cell(&v)
		}
		rows = grid
	case "scatter":
		xn, yn := m.XName, m.YName
		if xn == "" {
			xn = "x"
		}
		if yn == "" {
			yn = "y"
		}
		cols = []string{"series", xn, yn}
		for _, s := range m.Series {
			for _, p := range s.XY {
				rows = append(rows, []string{s.Name, fmtFull(p[0], ""), fmtFull(p[1], m.Unit)})
			}
		}
	default:
		cols = []string{m.XName}
		for _, s := range m.Series {
			cols = append(cols, s.Name)
		}
		for c, name := range m.Cats {
			row := []string{name}
			for _, s := range m.Series {
				row = append(row, cell(s.Values[c]))
			}
			rows = append(rows, row)
		}
	}
	return cols, rows
}
