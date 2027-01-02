package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// A ledger is a block in a brief's text that holds amounts, one to a line,
// so that nobody adds them up by hand:
//
//	```ledger December
//	[x] Internet | $41.51 | paid on the 3rd
//	[ ] Electricity | $10 | asked on the 28th
//	[-] Utilities | $148.81 | before move-in, not charged
//	```
//
// [x] is settled, [ ] is still open, [-] is shown and not counted. A line
// without a mark is counted and says nothing about its state. The page draws
// the table and the totals (ledgerHTML in web/index.html reads the same
// lines). Here the lines are checked when a brief is written, and the totals
// worked out for whoever reads the brief through a tool or the command line.

var (
	fenceOpenRe  = regexp.MustCompile("^\\s*`{3,}\\s*([\\w-]*)\\s*([^`]*)$")
	fenceCloseRe = regexp.MustCompile("^\\s*`{3,}\\s*$")
	ledgerMarkRe = regexp.MustCompile(`^\s*\[([ xX-])\]\s*(.*)$`)
	// A sign, a unit in front or behind, digits with or without thousands
	// separators, up to four decimals: $41.51, -$10, 1,234.50, ¥300, 300元.
	amountRe = regexp.MustCompile(`^([+\-−–]?)\s*([^\d\s+\-−–.,]*)\s*([+\-−–]?)\s*(\d{1,3}(?:,\d{3})+|\d+)(?:\.(\d{1,4}))?\s*([^\d\s]*)$`)
)

const (
	ledgerSettled = "x"
	ledgerOpen    = " "
	ledgerVoid    = "-"
	ledgerHint    = "write each line of a ledger as `label | amount | note`, with [x], [ ] or [-] in front to say settled, open or not counted: `[ ] Electricity | $10 | asked on the 28th`"
)

type ledgerRow struct {
	Mark  string // ledgerSettled, ledgerOpen, ledgerVoid, or "" when the line says nothing
	Label string
	Note  string
	Unit  string // what stood in front of the number, a NUL, what stood behind
	Neg   bool
	Whole string // digits
	Frac  string // digits after the point
}

type ledger struct {
	Title string
	Rows  []ledgerRow
}

// parseLedgers reads the ledgers in a text. A line of one that cannot be
// read is an error that names it.
func parseLedgers(text string) ([]ledger, error) {
	var out []ledger
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		m := fenceOpenRe.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		l := ledger{Title: strings.TrimSpace(m[2])}
		isLedger := strings.EqualFold(m[1], "ledger")
		for i++; i < len(lines) && !fenceCloseRe.MatchString(lines[i]); i++ {
			if !isLedger || strings.TrimSpace(lines[i]) == "" {
				continue
			}
			row, err := parseLedgerRow(lines[i])
			if err != nil {
				return nil, usageErr(ledgerHint, "line %d, %q, %s", i+1, cut(strings.TrimSpace(lines[i]), 80), err.Error())
			}
			l.Rows = append(l.Rows, row)
		}
		if isLedger {
			if len(l.Rows) > 500 {
				return nil, usageErr("", "a ledger holds at most 500 lines.")
			}
			out = append(out, l)
		}
	}
	return out, nil
}

func parseLedgerRow(line string) (ledgerRow, error) {
	var r ledgerRow
	if m := ledgerMarkRe.FindStringSubmatch(line); m != nil {
		r.Mark, line = strings.ToLower(m[1]), m[2]
	}
	cells := strings.Split(line, "|")
	if len(cells) < 2 {
		return r, fmt.Errorf("has no amount")
	}
	r.Label = strings.TrimSpace(cells[0])
	r.Note = strings.TrimSpace(strings.Join(cells[2:], "|"))
	m := amountRe.FindStringSubmatch(strings.TrimSpace(cells[1]))
	if m == nil || (m[1] != "" && m[3] != "") {
		return r, fmt.Errorf("has an amount that cannot be read: %q. Write it like $41.51, -10 or 1,234.50", strings.TrimSpace(cells[1]))
	}
	sign := m[1] + m[3]
	r.Neg = sign != "" && sign != "+"
	r.Unit = m[2] + "\x00" + m[6]
	r.Whole, r.Frac = strings.ReplaceAll(m[4], ",", ""), m[5]
	if len(r.Whole) > 12 {
		return r, fmt.Errorf("has an amount too large to add up")
	}
	return r, nil
}

// LedgerTotal is what one ledger comes to in one unit. Settled and Open are
// given when its lines say which they are.
type LedgerTotal struct {
	Total      string `json:"total"`
	Settled    string `json:"settled,omitempty"`
	Open       string `json:"open,omitempty"`
	NotCounted string `json:"not_counted,omitempty"`
}

// LedgerSum is one ledger of a brief, added up.
type LedgerSum struct {
	Section int           `json:"section"` // 1 is the first
	Heading string        `json:"heading,omitempty"`
	Title   string        `json:"title,omitempty"`
	Rows    int           `json:"rows"`
	Totals  []LedgerTotal `json:"totals"`
}

func (l ledger) totals() []LedgerTotal {
	// Each unit is written with as many decimals as its longest amount has.
	places := map[string]int{}
	for _, r := range l.Rows {
		places[r.Unit] = max(places[r.Unit], len(r.Frac))
	}
	type sum struct{ total, settled, open, void int64 }
	var units []string
	sums := map[string]*sum{}
	marked, voided := false, map[string]bool{}
	for _, r := range l.Rows {
		s := sums[r.Unit]
		if s == nil {
			s = &sum{}
			sums[r.Unit], units = s, append(units, r.Unit)
		}
		v, _ := strconv.ParseInt(r.Whole+r.Frac+strings.Repeat("0", places[r.Unit]-len(r.Frac)), 10, 64)
		if r.Neg {
			v = -v
		}
		switch r.Mark {
		case ledgerVoid:
			s.void += v
			voided[r.Unit] = true
			continue
		case ledgerSettled:
			s.settled += v
			marked = true
		case ledgerOpen:
			s.open += v
			marked = true
		}
		s.total += v
	}
	out := []LedgerTotal{}
	for _, u := range units {
		s := sums[u]
		t := LedgerTotal{Total: formatAmount(s.total, places[u], u)}
		if marked {
			t.Settled, t.Open = formatAmount(s.settled, places[u], u), formatAmount(s.open, places[u], u)
		}
		if voided[u] {
			t.NotCounted = formatAmount(s.void, places[u], u)
		}
		out = append(out, t)
	}
	return out
}

// formatAmount writes an amount held as a whole number of its smallest part:
// 5151 with two places and "$" in front is $51.51.
func formatAmount(v int64, places int, unit string) string {
	sign := ""
	if v < 0 {
		sign, v = "-", -v
	}
	digits := strconv.FormatInt(v, 10)
	for len(digits) <= places {
		digits = "0" + digits
	}
	whole, frac := digits[:len(digits)-places], digits[len(digits)-places:]
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if frac != "" {
		whole += "." + frac
	}
	before, after, _ := strings.Cut(unit, "\x00")
	letter := func(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }
	if before != "" && letter(before[len(before)-1]) {
		before += " "
	}
	if after != "" && letter(after[0]) {
		after = " " + after
	}
	return sign + before + whole + after
}

// briefLedgers adds up every ledger in a brief's sections.
func briefLedgers(b Brief) []LedgerSum {
	var out []LedgerSum
	for i, s := range b.Sections {
		ledgers, _ := parseLedgers(s.BodyMD)
		for _, l := range ledgers {
			out = append(out, LedgerSum{Section: i + 1, Heading: s.Heading, Title: l.Title, Rows: len(l.Rows), Totals: l.totals()})
		}
	}
	return out
}

// ledgerLines says what each ledger adds up to, one line a ledger, for the command line.
func ledgerLines(sums []LedgerSum) string {
	var s strings.Builder
	for _, l := range sums {
		name := l.Title
		if name == "" {
			name = l.Heading
		}
		if name == "" {
			name = fmt.Sprintf("section %d", l.Section)
		}
		var parts []string
		for _, t := range l.Totals {
			p := t.Total
			var more []string
			if t.Settled != "" {
				more = append(more, "settled "+t.Settled)
			}
			if t.Open != "" {
				more = append(more, "open "+t.Open)
			}
			if t.NotCounted != "" {
				more = append(more, "not counted "+t.NotCounted)
			}
			if len(more) > 0 {
				p += " (" + strings.Join(more, ", ") + ")"
			}
			parts = append(parts, p)
		}
		fmt.Fprintf(&s, "total, %s: %s\n", name, strings.Join(parts, "; "))
	}
	return s.String()
}

// briefOpen is what a brief's ledgers still have open: how many lines, and
// what those come to in each unit. Lists show it, and the home page brings
// up a brief that has any.
func briefOpen(b Brief) (lines int, amounts []string) {
	var all ledger
	var units []string
	seen, open := map[string]bool{}, map[string]bool{}
	for _, s := range b.Sections {
		if !strings.Contains(s.BodyMD, "ledger") {
			continue
		}
		ledgers, _ := parseLedgers(s.BodyMD)
		for _, l := range ledgers {
			for _, r := range l.Rows {
				all.Rows = append(all.Rows, r)
				if !seen[r.Unit] {
					seen[r.Unit], units = true, append(units, r.Unit)
				}
				if r.Mark == ledgerOpen {
					lines++
					open[r.Unit] = true
				}
			}
		}
	}
	if lines == 0 {
		return 0, nil
	}
	// The totals come in the order their units first appear.
	for i, t := range all.totals() {
		if open[units[i]] {
			amounts = append(amounts, t.Open)
		}
	}
	return lines, amounts
}
