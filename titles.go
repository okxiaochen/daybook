package main

import (
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

// A day has a title: a few words that say what it was about, shown wherever
// days are listed. A report carries its own in its first line, after the
// date ("# 2026-12-30 Wednesday · Checkout page at 10%"): the model that
// writes the report is asked for it, and the user can change it. A report
// from before titles has none in that line and is told by the start of its
// summary instead. A journal entry's title is its own heading.
//
// Which of the two a list shows is the reader's matter. The report's title is
// part of the work log; the journal's is given only to who may read the
// journal.

var (
	reportHeadRe = regexp.MustCompile(`^#\s+(\d{4}-\d{2}-\d{2})(?:\s+(?:Mon|Tues|Wednes|Thurs|Fri|Satur|Sun)day)?\s*(?:[·—–:|-]+\s*)?(.*)$`)
	modelTitleRe = regexp.MustCompile(`^(?i:title|标题)\s*[:：]\s*(.+)$`)
	mdLinkRe     = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	notProseRe   = regexp.MustCompile(`^(?:[-*+]\s|#|>|\||\d+[.)]\s)`)
)

const titleMax = 60 // runes; a title is a phrase

// cleanTitle makes one plain line of what a model or a person gave as a title.
func cleanTitle(s string) string {
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = strings.NewReplacer("**", "", "__", "", "`", "", "\r", " ", "\n", " ", "\t", " ").Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " #*\"'“”‘’「」『』《》")
	s = strings.TrimRight(s, "。．.；;，,：: ")
	if r := []rune(s); len(r) > titleMax {
		s = strings.TrimSpace(string(r[:titleMax-1])) + "…"
	}
	return s
}

// givenTitle is the title a report carries in its first line, if any.
func givenTitle(report string) string {
	first, _, _ := strings.Cut(strings.TrimLeft(report, "\n"), "\n")
	if m := reportHeadRe.FindStringSubmatch(strings.TrimSpace(first)); m != nil {
		return cleanTitle(m[2])
	}
	return ""
}

// reportTitle is the title of a day's report: the one it carries, or else the
// start of its summary.
func reportTitle(report string) string {
	if t := givenTitle(report); t != "" {
		return t
	}
	return summaryTitle(summaryOf(report))
}

// summaryTitle makes a title of a summary's first clause. Only prose counts:
// a report written without a model opens with lists, which say nothing in
// six words.
func summaryTitle(summary string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(summary), "\n")
	line = strings.TrimSpace(line)
	if line == "" || notProseRe.MatchString(line) {
		return ""
	}
	line = cleanTitle(line)
	r := []rune(line)
	wide := false
	for _, c := range r {
		if unicode.Is(unicode.Han, c) || unicode.In(c, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			wide = true
			break
		}
	}
	short, long := 14, 44 // in runes: a clause shorter than short is carried on to the next
	if wide {
		short, long = 6, 26
	}
	end := len(r)
	for i, c := range r {
		stop := strings.ContainsRune("。！？；，、", c) ||
			(strings.ContainsRune(".!?;,", c) && (i+1 == len(r) || r[i+1] == ' '))
		if stop && i >= short {
			end = i
			break
		}
	}
	out := strings.TrimSpace(string(r[:end]))
	if o := []rune(out); len(o) > long {
		out = strings.TrimSpace(string(o[:long-1])) + "…"
	}
	return out
}

// reportHead is the first line of a report: its date, and its title when it
// has one.
func reportHead(date, title string) string {
	d, _ := time.ParseInLocation(dateFmt, date, time.Local)
	head := "# " + date + " " + d.Weekday().String()
	if title = cleanTitle(title); title != "" {
		head += " · " + title
	}
	return head
}

// splitModelTitle takes the title off what a model wrote: its first line,
// "Title: …". A model that gave none leaves the text as it is.
func splitModelTitle(out string) (title, body string) {
	text := strings.TrimLeft(out, "\n\r \t")
	first, rest, _ := strings.Cut(text, "\n")
	if m := modelTitleRe.FindStringSubmatch(strings.TrimSpace(first)); m != nil {
		return cleanTitle(m[1]), strings.TrimLeft(rest, "\n\r")
	}
	return "", out
}

// setReportTitle puts a title into a report's first line, or takes it out.
func setReportTitle(report, date, title string) string {
	first, rest, found := strings.Cut(report, "\n")
	head := reportHead(date, title)
	if reportHeadRe.MatchString(strings.TrimSpace(first)) {
		if !found {
			return head + "\n"
		}
		return head + "\n" + rest
	}
	return head + "\n\n" + strings.TrimLeft(report, "\n")
}

// Titles are asked for with every list of days, and a report changes rarely:
// each is read again only when its file changed.
var titleCache sync.Map // path -> cachedTitle

type cachedTitle struct {
	mod   time.Time
	size  int64
	title string
}

func titleOfFile(path string, from func(string) string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if c, ok := titleCache.Load(path); ok {
		if c := c.(cachedTitle); c.mod.Equal(st.ModTime()) && c.size == st.Size() {
			return c.title
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	t := from(string(raw))
	titleCache.Store(path, cachedTitle{st.ModTime(), st.Size(), t})
	return t
}

// dayTitle is the title of a day's report; "" when there is no report or it
// says nothing about itself.
func dayTitle(date string) string { return titleOfFile(reportPath(date), reportTitle) }

// journalDayTitle is the title of a day's journal entry. Only for a caller
// who may read the journal.
func journalDayTitle(date string) string { return titleOfFile(journalPath(date), journalTitle) }

// retitle gives a day's report a title of the user's, or with "" gives the
// title back to whoever writes the report. A title the user gave is kept when
// the report is written again; changing it does not count as editing the
// report, so the report goes on being rewritten as new material comes in.
func retitle(date, title, by string) error {
	release, err := lockFile("locks/build-" + date + ".lock")
	if err != nil {
		return err
	}
	defer release()
	raw, err := os.ReadFile(reportPath(date))
	if err != nil {
		return fail("write the report first: daybook build "+date, "there is no report for %s to give a title.", date)
	}
	title = cleanTitle(title)
	meta, hasMeta := readBuildMeta(date)
	untouched := hasMeta && !meta.Edited && meta.ReportHash == hashOf(raw)
	body := setReportTitle(string(raw), date, title)
	if body != string(raw) {
		detail := title
		if title == "" {
			detail = "title removed"
		}
		if err := saveTracked(reportPath(date), body, by, "retitled", detail); err != nil {
			return err
		}
	}
	if !hasMeta {
		return nil
	}
	meta.KeptTitle = title
	if untouched {
		meta.ReportHash = hashOf([]byte(body))
	}
	return writeJSON(buildPath(date), meta)
}
