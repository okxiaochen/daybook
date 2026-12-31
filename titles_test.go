package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTitleOfAReport(t *testing.T) {
	for _, c := range []struct{ name, report, want string }{
		{"carried in the first line", "# 2026-12-30 Wednesday · 结账页灰度上线\n\n## 摘要\n\n今天把结账页推到了 10%。\n", "结账页灰度上线"},
		{"with a dash", "# 2026-12-30 Wednesday — Checkout page out to 10%\n\n## Summary\n\nx\n", "Checkout page out to 10%"},
		{"without a weekday", "# 2026-12-30: 发布 0.1.26\n", "发布 0.1.26"},
		{"from before titles, told by its summary", "# 2026-12-30 Wednesday\n\n## 摘要\n\n今天主要完成了结账页的灰度上线，修复了两个支付回调的问题。下午开了评审会。\n\n## 完成的工作\n\n- a\n",
			"今天主要完成了结账页的灰度上线"},
		{"a short opening clause is carried on", "# 2026-12-30 Wednesday\n\n## Summary\n\nToday, the checkout page went out to 10% of users, and two payment callbacks were fixed.\n",
			"Today, the checkout page went out to 10% of…"},
		{"a version number is not the end of a sentence", "# 2026-12-30 Wednesday\n\n## Summary\n\nReleased v1.0.8 of the hub. Nothing else.\n", "Released v1.0.8 of the hub"},
		{"marks are left out", "# 2026-12-30 Wednesday\n\n## 摘要\n\n**结账页**在 `main` 上[上线](https://x.test)了，没有回滚。\n", "结账页在 main 上上线了"},
		{"an outline says nothing in six words", "# 2026-12-30 Wednesday\n\n## Sessions\n\n- daybook: 3 prompts\n- hub: 1 prompt\n", ""},
		{"no sections at all", "# 2026-12-30 Wednesday\n\nhand-written line\n", ""},
		{"a heading that is not a date is not a title", "# mine\n\nhand-written line\n", ""},
	} {
		if got := reportTitle(c.report); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestTitleFromTheModel(t *testing.T) {
	for _, c := range []struct{ out, title, body string }{
		{"Title: 结账页灰度上线\n\n## 摘要\n\nx\n", "结账页灰度上线", "## 摘要\n\nx\n"},
		{"\n标题：**发布 0.1.26**。\n## 摘要\nx", "发布 0.1.26", "## 摘要\nx"},
		{"title: \"Checkout page out to 10%\"\n\n## Summary\n", "Checkout page out to 10%", "## Summary\n"},
		// A model that gave none: the text is the report, whole.
		{"## Summary\n\ngenerated\n", "", "## Summary\n\ngenerated\n"},
		{"Titles matter.\n\n## Summary\n", "", "Titles matter.\n\n## Summary\n"},
	} {
		if title, body := splitModelTitle(c.out); title != c.title || body != c.body {
			t.Errorf("%q: title %q body %q", c.out, title, body)
		}
	}
	if long := cleanTitle(strings.Repeat("很长的标题", 30)); len([]rune(long)) != titleMax || !strings.HasSuffix(long, "…") {
		t.Errorf("a title is a phrase: %d runes", len([]rune(long)))
	}
	// Putting one in, changing it and taking it out again leaves the rest alone.
	date := "2026-12-30"
	plain := "# 2026-12-30 Wednesday\n\n## 摘要\n\nx\n"
	with := setReportTitle(plain, date, "结账页灰度上线")
	if with != "# 2026-12-30 Wednesday · 结账页灰度上线\n\n## 摘要\n\nx\n" {
		t.Fatalf("with a title: %q", with)
	}
	if again := setReportTitle(with, date, "别的"); givenTitle(again) != "别的" || strings.Count(again, "\n# ")+strings.Count(again[:2], "# ") != 1 {
		t.Fatalf("changed: %q", again)
	}
	if back := setReportTitle(with, date, ""); back != plain {
		t.Fatalf("taken out: %q", back)
	}
	if got := setReportTitle("# mine\n\nhand-written line\n", date, "T"); got != "# 2026-12-30 Wednesday · T\n\n# mine\n\nhand-written line\n" {
		t.Fatalf("a report with a heading of its own keeps it: %q", got)
	}
}

// The model is asked for a title with the report; the user's own title is
// kept when the report is written again, and giving one is not an edit.
func TestADaysTitle(t *testing.T) {
	cfg := sandbox(t)
	date := "2026-12-19"
	from, _, _ := dayWindow(date)
	rec := Bundle{Host: "mac", Date: date, Notes: []Note{{ID: "n1", Time: from.Add(time.Hour), Text: "first"}}}
	if err := writeRecord(rec); err != nil {
		t.Fatal(err)
	}
	if err := retitle(date, "too early", byYou); err == nil {
		t.Fatal("a day without a report took a title")
	}
	seen := t.TempDir() + "/prompt"
	cfg.SummarizerCmd = "cat > " + seen + `; echo "Title: 结账页灰度上线"; echo; echo "## 摘要"; echo; echo "今天把结账页推到了 10%。"`
	build := func(want string) string {
		t.Helper()
		r, err := buildDay(cfg, date, false, false)
		if err != nil || r.Action != want {
			t.Fatalf("build: %q %v, want %q", r.Action, err, want)
		}
		raw, _ := os.ReadFile(reportPath(date))
		return string(raw)
	}
	report := build("written")
	if !strings.HasPrefix(report, "# 2026-12-19 Saturday · 结账页灰度上线\n\n## 摘要\n") || strings.Contains(report, "Title:") {
		t.Fatalf("the report as written: %q", report)
	}
	if prompt, _ := os.ReadFile(seen); !strings.Contains(string(prompt), `The first line is "Title: "`) {
		t.Fatal("the model was not asked for a title")
	}
	if dayTitle(date) != "结账页灰度上线" {
		t.Fatalf("the day's title: %q", dayTitle(date))
	}

	// The user's title. The report still counts as untouched…
	if err := retitle(date, "  上线日。 ", byYou); err != nil {
		t.Fatal(err)
	}
	if got := dayTitle(date); got != "上线日" {
		t.Fatalf("after the user's title: %q", got)
	}
	if info := dayInfo(cfg, date); info["edited"] != false || info["title"] != "上线日" || info["titleGiven"] != true {
		t.Fatalf("giving a title counted as an edit: %v %v %v", info["edited"], info["title"], info["titleGiven"])
	}
	// …so new material rewrites it, and the title stays the user's.
	rec.Notes = append(rec.Notes, Note{ID: "n2", Time: from.Add(2 * time.Hour), Text: "second"})
	_ = writeRecord(rec)
	if report = build("rewritten"); !strings.HasPrefix(report, "# 2026-12-19 Saturday · 上线日\n") {
		t.Fatalf("rewritten over the user's title: %q", report)
	}
	// Handing it back: the next writing is the model's again.
	if err := retitle(date, "", byYou); err != nil {
		t.Fatal(err)
	}
	if got := dayTitle(date); got != "今天把结账页推到了 10%" {
		t.Fatalf("with no title of its own a day is told by its summary: %q", got)
	}
	if report = build("unchanged"); givenTitle(report) != "" {
		t.Fatalf("nothing new, nothing written: %q", report)
	}
	if r, err := buildDay(cfg, date, true, false); err != nil || r.Action != "rewritten" || dayTitle(date) != "结账页灰度上线" {
		t.Fatalf("forced: %v %v %q", r.Action, err, dayTitle(date))
	}
	// History says who gave it which title.
	if changes := readHistory(reportPath(date)); len(changes) < 4 {
		t.Fatalf("history: %d changes", len(changes))
	}

	// A model that gives no title, and a hub without one.
	cfg.SummarizerCmd = `cat > /dev/null; echo "## Summary"; echo; echo "Shipped the importer."`
	if _, err := buildDay(cfg, date, true, false); err != nil || dayTitle(date) != "Shipped the importer" {
		t.Fatalf("no title from the model: %v %q", err, dayTitle(date))
	}
	cfg.SummarizerCmd = "none"
	if _, err := buildDay(cfg, date, true, false); err != nil || dayTitle(date) != "" {
		t.Fatalf("an outline got a title: %v %q", err, dayTitle(date))
	}
}

// The list of days is the user's own: it carries the journal's title too. A
// token reads the report's title with the day, never the journal's.
func TestTitlesInLists(t *testing.T) {
	s := newHub(t)
	date := time.Now().Format(dateFmt)
	if err := writeFile(reportPath(date), []byte(reportHead(date, "结账页灰度上线")+"\n\n## 摘要\n\nx\n")); err != nil {
		t.Fatal(err)
	}
	if rec := s.page("PUT", "/api/journal/"+date, map[string]any{"text_md": "# 海边的一天\n\n早上去了海边。"}); rec.Code != 200 {
		t.Fatalf("an entry: %d %s", rec.Code, rec.Body)
	}
	days := decode(t, s.page("GET", "/api/days", nil))
	if at(days, "days", 0, "title") != "结账页灰度上线" || at(days, "days", 0, "journal_title") != "海边的一天" {
		t.Fatalf("the user's list of days: %v", at(days, "days", 0))
	}
	if days["writer"] != "" || days["journalWriter"] != "" {
		t.Fatalf("a hub without a model says so: %v %v", days["writer"], days["journalWriter"])
	}
	tok := s.token("work", "days:read", "briefs:read")
	day, isErr := s.call(tok, "get_day", map[string]any{"date": date})
	if raw, _ := json.Marshal(day); isErr || day["title"] != "结账页灰度上线" || strings.Contains(string(raw), "海边") {
		t.Fatalf("get_day: %v", day)
	}
	if rec := s.agent(tok, "GET", "/api/days", nil); rec.Code == 200 {
		t.Fatalf("a token read the user's list of days: %d", rec.Code)
	}
	// The page changes the title; the sidebar follows.
	if rec := s.page("PUT", "/api/day/"+date+"/title", map[string]any{"title": "上线日"}); rec.Code != 200 || at(decode(t, rec), "title") != "上线日" {
		t.Fatalf("retitle: %d %s", rec.Code, rec.Body)
	}
	if days = decode(t, s.page("GET", "/api/days", nil)); at(days, "days", 0, "title") != "上线日" {
		t.Fatalf("after the change: %v", at(days, "days", 0))
	}
	if rec := s.agent(tok, "PUT", "/api/day/"+date+"/title", map[string]any{"title": "x"}); rec.Code == 200 {
		t.Fatal("a token changed a day's title")
	}
	if recent, _ := json.Marshal(homeInfo(loadConfig(), time.Now())["recent"]); !strings.Contains(string(recent), `"title":"上线日"`) {
		t.Fatalf("the home page's recent days: %s", recent)
	}
}

// A hub in a container has no AI command line of its own; a device that
// lends one is still asked to write the report.
func TestAHubWithoutAModelAsksTheDeviceThatLendsOne(t *testing.T) {
	cfg := sandbox(t)
	cfg.Role, cfg.SummarizerCmd = "hub", "none"
	if reportWriter(cfg) != "" {
		t.Fatalf("no writer yet: %q", reportWriter(cfg))
	}
	if _, _, err := addDevice("devbox", byYou); err != nil {
		t.Fatal(err)
	}
	cfg.SummarizerDevice = "devbox"
	if reportWriter(cfg) != "devbox" || journalWriter(cfg) != "devbox" {
		t.Fatalf("the writer: %q %q", reportWriter(cfg), journalWriter(cfg))
	}
	date := "2026-12-19"
	from, _, _ := dayWindow(date)
	if err := writeRecord(Bundle{Host: "mac", Date: date, Notes: []Note{{ID: "n1", Time: from.Add(time.Hour), Text: "first"}}}); err != nil {
		t.Fatal(err)
	}
	old := deviceModelWait
	deviceModelWait = 50 * time.Millisecond
	defer func() { deviceModelWait = old }()
	// Nobody answers in this test: what matters is that the device was asked,
	// and that no outline was written in the report's place.
	if _, err := buildDay(cfg, date, false, false); err == nil || !strings.Contains(err.Error(), "devbox") {
		t.Fatalf("the device was not asked: %v", err)
	}
	if fileExists(reportPath(date)) {
		t.Fatal("an outline was written while the writer was away")
	}
	asked := false
	for _, j := range loadJobs() {
		asked = asked || (j.Device == "devbox" && j.Capability == "model.run")
	}
	if !asked {
		t.Fatal("no job was made for the device")
	}
}
