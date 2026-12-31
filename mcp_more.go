package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// These tools close the distance between what a command does on the hub and
// what an agent can ask for: for every command that reads or changes what
// Daybook holds, there is a tool that ends in the same function. What is
// left out on purpose is listed in docs/hub.md under "The command line and
// the tools": handing access out, publishing, what runs on a schedule, and
// what cannot be brought back.

// reportEdit is one change to a day's report: exactly one of the four.
type reportEdit struct {
	Text    *string `json:"report_md,omitempty"`
	Append  *string `json:"append_md,omitempty"`
	Find    *string `json:"find,omitempty"`
	Replace *string `json:"replace,omitempty"`
	Title   *string `json:"title,omitempty"`
}

// editReport changes a day's report and keeps what was there in its history.
func editReport(date string, e reportEdit, by string) error {
	modes := 0
	for _, set := range []bool{e.Text != nil, e.Append != nil, e.Find != nil, e.Title != nil} {
		if set {
			modes++
		}
	}
	if modes != 1 || (e.Find != nil) != (e.Replace != nil) {
		return usageErr("", "give exactly one of: the whole report, a text to append, a title, or a text to find together with its replacement.")
	}
	if e.Title != nil {
		return retitle(date, *e.Title, by)
	}
	old, _ := os.ReadFile(reportPath(date))
	body := string(old)
	switch {
	case e.Text != nil:
		if strings.TrimSpace(*e.Text) == "" {
			return fail("", "the new report is empty; nothing was changed.")
		}
		body = *e.Text
	case e.Append != nil:
		if strings.TrimSpace(*e.Append) == "" {
			return fail("", "there is nothing to append.")
		}
		if body == "" {
			d, _ := time.ParseInLocation(dateFmt, date, time.Local)
			body = fmt.Sprintf("# %s %s\n", date, d.Weekday())
		}
		body = strings.TrimRight(body, "\n") + "\n\n" + strings.TrimSpace(*e.Append) + "\n"
	default:
		if n := strings.Count(body, *e.Find); n != 1 || *e.Find == "" {
			return fail("read the report again and copy the exact text, with more of it if it occurs more than once",
				"the text to find matched %d places in the report; it has to match exactly one.", n)
		}
		body = strings.Replace(body, *e.Find, *e.Replace, 1)
	}
	if !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	if err := saveTracked(reportPath(date), body, by, "edited", ""); err != nil {
		return err
	}
	if strings.HasPrefix(by, agentPrefix) {
		audit(by, "report.edit", date, fmt.Sprintf("%d characters", len([]rune(body))))
	}
	return nil
}

// auditAgent logs what somebody other than the user did.
func auditAgent(by, action, target, detail string) {
	if strings.HasPrefix(by, agentPrefix) {
		audit(by, action, target, detail)
	}
}

// dayList is the days that have a report or material, the latest first.
func dayList(limit int) []map[string]any {
	out := []map[string]any{}
	for _, d := range listDays() {
		if len(out) >= limit {
			break
		}
		out = append(out, map[string]any{"date": d, "report": fileExists(reportPath(d)), "title": dayTitle(d)})
	}
	return out
}

// projectView is one project with the newest days of its timeline.
func projectView(cfg Config, name string, days int) (ProjectDetail, error) {
	d, ok := projectDetail(cfg, name)
	if !ok {
		return d, noProject(name)
	}
	if days > 0 && len(d.Timeline) > days {
		d.Timeline = d.Timeline[:days]
	}
	return d, nil
}

// summaryView is the review of a month, quarter or year, when there is one.
type summaryView struct {
	Period  Period `json:"period"`
	Exists  bool   `json:"exists"`
	Text    string `json:"summary_md"`
	Reports int    `json:"reports"` // daily reports it can be written from
	URL     string `json:"url,omitempty"`
}

func readSummary(name string) (summaryView, error) {
	p, err := parsePeriod(name)
	if err != nil {
		return summaryView{}, err
	}
	raw, rerr := os.ReadFile(summaryPath(p.Name))
	return summaryView{Period: p, Exists: rerr == nil, Text: string(raw), Reports: len(p.reportDays())}, nil
}

// writeSummary puts a text in place as the review of a period. What was
// there stays in its history.
func writeSummary(name, text, by string) (Period, error) {
	p, err := parsePeriod(name)
	if err != nil {
		return p, err
	}
	if strings.TrimSpace(text) == "" {
		return p, usageErr("", "the new text is empty; nothing was changed.")
	}
	if err := saveTracked(summaryPath(p.Name), strings.TrimRight(text, "\n")+"\n", by, "edited", ""); err != nil {
		return p, err
	}
	auditAgent(by, "summary.write", p.Name, fmt.Sprintf("%d characters", len([]rune(text))))
	return p, nil
}

// docHistory is who changed a document and when, or the text of one of its
// versions. An entry of the journal is the journal's; the rest are the days'.
func docHistory(cfg Config, doc, version string, journal, days bool) (map[string]any, error) {
	doc = strings.TrimSpace(doc)
	private := strings.HasPrefix(doc, "journal:")
	if (private && !journal) || (!private && !days) {
		return nil, &CLIError{Msg: "this token does not reach the history of " + doc + ".", Code: exitFailure, HTTP: 403}
	}
	path, err := docPath(cfg, doc)
	if err != nil {
		return nil, err
	}
	if version != "" {
		text, err := versionText(path, version)
		if err != nil {
			return nil, err
		}
		return map[string]any{"doc": doc, "version": version, "text": text}, nil
	}
	changes := readHistory(path)
	if changes == nil {
		changes = []Change{}
	}
	return map[string]any{"doc": doc, "changes": changes}, nil
}

// effortBetween is the time per project of every day in a period, with the
// period defaulting to this quarter so far.
func effortBetween(cfg Config, from, to string) (string, string, []EffortDay, error) {
	now := time.Now()
	if from == "" {
		q := (int(now.Month()) - 1) / 3
		from = time.Date(now.Year(), time.Month(q*3+1), 1, 0, 0, 0, 0, time.Local).Format(dateFmt)
	}
	if to == "" {
		to = now.Format(dateFmt)
	}
	for _, d := range []string{from, to} {
		if _, err := time.Parse(dateFmt, d); err != nil {
			return from, to, nil, usageErr("", "dates are YYYY-MM-DD, not %q.", d)
		}
	}
	days := effortHistory(cfg, from, to)
	if days == nil {
		days = []EffortDay{}
	}
	return from, to, days, nil
}

// letterView is the letter about a year, when there is one.
type letterView struct {
	Period  string   `json:"period"`
	Exists  bool     `json:"exists"`
	Text    string   `json:"letter"`
	Moments []Moment `json:"moments,omitempty"`
	URL     string   `json:"url,omitempty"`
}

func readLetter(cfg Config, year string) (letterView, error) {
	p, err := parseYear(year)
	if err != nil {
		return letterView{}, err
	}
	raw, rerr := os.ReadFile(letterPath(p.Name))
	v := letterView{Period: p.Name, Exists: rerr == nil, Text: string(raw)}
	if v.Exists {
		v.Moments = yearMoments(cfg, p)
	}
	return v, nil
}

func moreTools() []mcpTool {
	return []mcpTool{
		{
			Name: "generate_summary", Title: "Have Daybook write the review of a period",
			Description: "Have Daybook's own model write the review of a month, quarter or year from its daily reports. One model call, which can take minutes, on the model the user set up; use it when the user asks for the review to be written and does not want you to write it. " +
				"To write it yourself, read the days and save your text with write_summary. An existing review is kept unless force is true (it stays in the history either way).",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"period": schemaString("2026, 2026-Q4, 2026-12, or a relative name such as last-quarter."),
				"force":  boolSchema("true: write it again when there is one."),
			}, "period"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Period string `json:"period"`
					Force  bool   `json:"force"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				p, err := parsePeriod(in.Period)
				if err != nil {
					return nil, err
				}
				res, err := buildSummary(loadConfig(), p, in.Force)
				if err != nil {
					return nil, err
				}
				auditAgent(c.by, "summary.generate", p.Name, "")
				return map[string]any{"written": true, "period": p.Name, "summary_md": res["summary"], "reports": res["reports"], "url": c.base + "/review/" + url.PathEscape(p.Name)}, nil
			},
		},
		{
			Name: "draft_roadmap", Title: "Have Daybook draft a project's roadmap",
			Description: "Have Daybook's own model draft an updated roadmap for a project from its history and the roadmap as it stands. One model call. The draft is returned and nothing is saved, unless save is true. " +
				"To write the roadmap yourself, use get_project and write_roadmap.",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"name": schemaString("The project's name, as list_projects gives it."),
				"save": boolSchema("true: put the draft in place as the roadmap. What was there stays in its history."),
			}, "name"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Name string `json:"name"`
					Save bool   `json:"save"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				cfg := loadConfig()
				draft, err := draftRoadmap(cfg, in.Name)
				if err != nil {
					return nil, err
				}
				if in.Save {
					if err := saveRoadmap(cfg, in.Name, draft, byAI, "drafted"); err != nil {
						return nil, err
					}
				}
				auditAgent(c.by, "roadmap.draft", in.Name, map[bool]string{true: "saved", false: "not saved"}[in.Save])
				return map[string]any{"roadmap_md": strings.TrimSpace(draft), "saved": in.Save, "project": in.Name, "url": c.base + "/project/" + url.PathEscape(in.Name)}, nil
			},
		},
		{
			Name: "get_letter", Title: "Read the letter about a year",
			Description: "Read the letter about a year of the user's work: a personal one, written freely from everything on record, besides the review, which is for looking things up. exists: false means none was written. With it come the moments it was written around.",
			Scopes:      []string{"days:read"}, ReadOnly: true,
			Schema: schemaObject(props{"year": schemaString("2026, this-year or last-year.")}, "year"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Year string `json:"year"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				v, err := readLetter(loadConfig(), in.Year)
				if err != nil {
					return nil, err
				}
				v.URL = c.base + "/review/" + url.PathEscape(v.Period)
				return v, nil
			},
		},
		{
			Name: "generate_letter", Title: "Have Daybook write the letter about a year",
			Description: "Have Daybook's own model write the letter about a year, from the year's records and reviews. One model call, which can take minutes. note is what the user wants in it that no record has, in their words; it is kept for the next time. " +
				"A letter that is there is kept unless force is true (it stays in the history either way). Only when the user asks for it.",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"year":  schemaString("2026, this-year or last-year."),
				"note":  schemaString("What the user wants in it that no record has. Leave out to keep the note there is."),
				"force": boolSchema("true: write it again when there is one."),
			}, "year"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Year  string  `json:"year"`
					Note  *string `json:"note"`
					Force bool    `json:"force"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				p, err := parseYear(in.Year)
				if err != nil {
					return nil, err
				}
				if in.Note != nil {
					if err := saveLetterNote(p.Name, *in.Note); err != nil {
						return nil, err
					}
				}
				res, err := buildLetter(loadConfig(), p, in.Force)
				if err != nil {
					return nil, err
				}
				auditAgent(c.by, "letter.generate", p.Name, "")
				return map[string]any{"written": true, "period": p.Name, "letter": res["letter"], "url": c.base + "/review/" + url.PathEscape(p.Name)}, nil
			},
		},
		{
			Name: "rename_project", Title: "Rename a project, or merge it into another",
			Description: "Give a project another name, or merge it into an existing project by giving that project's name, when the user says two names are the same work or a name is wrong. " +
				"The new name is used from now on in the project list, the timelines and the time figures; reports already written keep their headings. Renaming back undoes it.",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"name":     schemaString("The project's name now, as list_projects gives it."),
				"new_name": schemaString("The new name, or the name of the project to merge into."),
			}, "name", "new_name"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Name string `json:"name"`
					New  string `json:"new_name"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if err := renameProject(loadConfig(), in.Name, in.New); err != nil {
					return nil, err
				}
				auditAgent(c.by, "project.rename", in.Name, in.New)
				return map[string]any{"renamed": true, "from": in.Name, "to": strings.TrimSpace(in.New)}, nil
			},
		},
		{
			Name: "hide_project", Title: "Stop counting a project, or count it again",
			Description: "Stop counting a project that is not work (tests, scratch repositories), when the user says so: it leaves the project list, the time figures and the reports built from now. Its records are kept, and undo: true counts it again.",
			Scopes:      []string{"days:write"},
			Schema: schemaObject(props{
				"name": schemaString("The project's name."),
				"undo": boolSchema("true: count the project again."),
			}, "name"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Name string `json:"name"`
					Undo bool   `json:"undo"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if err := hideProject(loadConfig(), in.Name, in.Undo); err != nil {
					return nil, err
				}
				auditAgent(c.by, "project.hide", in.Name, map[bool]string{true: "counted again", false: "hidden"}[in.Undo])
				return map[string]any{"project": in.Name, "hidden": !in.Undo}, nil
			},
		},
		{
			Name: "get_effort", Title: "Time per project over a period",
			Description: "Read how the user's time went, day by day and project by project, over a period: minutes estimated from when prompts and commits happened (a gap over half an hour counts as ten minutes), " +
				"with the prompts and commits counted, and the minutes in meetings and from notes that state a duration. Use it for questions like where the week went.",
			Scopes: []string{"days:read"}, ReadOnly: true,
			Schema: schemaObject(props{
				"from": schemaString("First day, YYYY-MM-DD. Default: the start of this quarter."),
				"to":   schemaString("Last day. Default: today."),
			}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					From string `json:"from"`
					To   string `json:"to"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				from, to, days, err := effortBetween(loadConfig(), in.From, in.To)
				if err != nil {
					return nil, err
				}
				return map[string]any{"from": from, "to": to, "unit": "minutes", "days": days}, nil
			},
		},
		{
			Name: "list_projects", Title: "List the projects",
			Description: "List the projects the user worked on, the most recently active first: how many days, from when to when, how many prompts and commits, and whether one has a roadmap. Read one with get_project.",
			Scopes:      []string{"days:read"}, ReadOnly: true,
			Schema: schemaObject(props{}),
			Run: func(c *mcpCall) (any, error) {
				type row struct {
					ProjectSummary
					URL string `json:"url"`
				}
				rows := []row{}
				for _, p := range listProjects(loadConfig()) {
					rows = append(rows, row{p, c.base + "/project/" + url.PathEscape(p.Name)})
				}
				return map[string]any{"projects": rows}, nil
			},
		},
		{
			Name: "get_project", Title: "Read one project",
			Description: "Read one project of the user's work log: its roadmap (Markdown, the user's own document), where it lives on each machine, and what each day's report says about it, the newest day first. " +
				"Use it to answer what happened in a project over time, or before writing its roadmap.",
			Scopes: []string{"days:read"}, ReadOnly: true,
			Schema: schemaObject(props{
				"name": schemaString("The project's name, as list_projects gives it."),
				"days": intSchema("Only the newest this many days of the timeline. Default 30."),
			}, "name"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Name string `json:"name"`
					Days int    `json:"days"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Days < 1 {
					in.Days = 30
				}
				d, err := projectView(loadConfig(), in.Name, in.Days)
				if err != nil {
					return nil, err
				}
				return struct {
					ProjectDetail
					URL string `json:"url"`
				}{d, c.base + "/project/" + url.PathEscape(d.Name)}, nil
			},
		},
		{
			Name: "write_roadmap", Title: "Write a project's roadmap",
			Description: "Put a roadmap in place for a project, when the user asks you to write or update it: where the project stands and what comes next, in Markdown. " +
				"Read the project first with get_project, and keep what the user wrote that still holds. What was there is kept in the roadmap's history. clear: true removes it.",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"name":       schemaString("The project's name, as list_projects gives it."),
				"roadmap_md": schemaString("The whole roadmap, replacing what is there."),
				"clear":      boolSchema("true: remove the roadmap."),
			}, "name"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Name  string `json:"name"`
					Text  string `json:"roadmap_md"`
					Clear bool   `json:"clear"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Clear == (strings.TrimSpace(in.Text) != "") {
					return nil, usageErr("", "give the roadmap as roadmap_md, or clear: true to remove it.")
				}
				action := "edited"
				if in.Clear {
					in.Text, action = "", "cleared"
				}
				if err := saveRoadmap(loadConfig(), in.Name, in.Text, c.by, action); err != nil {
					return nil, err
				}
				auditAgent(c.by, "roadmap.write", in.Name, action)
				return map[string]any{"saved": true, "project": in.Name, "url": c.base + "/project/" + url.PathEscape(in.Name)}, nil
			},
		},
		{
			Name: "list_summaries", Title: "List the reviews of months, quarters and years",
			Description: "List the months, quarters and years of the user's work log, the newest first: how many daily reports each has, and whether its review (a summary of the period, which the page calls a review) was written. Read one with get_summary.",
			Scopes:      []string{"days:read"}, ReadOnly: true,
			Schema: schemaObject(props{}),
			Run: func(c *mcpCall) (any, error) {
				type row struct {
					PeriodInfo
					URL string `json:"url"`
				}
				rows := []row{}
				for _, p := range listPeriods() {
					rows = append(rows, row{p, c.base + "/review/" + url.PathEscape(p.Name)})
				}
				return map[string]any{"periods": rows}, nil
			},
		},
		{
			Name: "get_summary", Title: "Read the review of a period",
			Description: "Read the review of a month, quarter or year of the user's work log (Markdown). exists: false means none was written yet; the days themselves are read with list_days and get_day.",
			Scopes:      []string{"days:read"}, ReadOnly: true,
			Schema: schemaObject(props{"period": schemaString("2026, 2026-Q4, 2026-12, or this-quarter, last-quarter, this-year, last-year, this-month, last-month.")}, "period"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Period string `json:"period"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				v, err := readSummary(in.Period)
				if err != nil {
					return nil, err
				}
				v.URL = c.base + "/review/" + url.PathEscape(v.Period.Name)
				return v, nil
			},
		},
		{
			Name: "write_summary", Title: "Write the review of a period",
			Description: "Put a review of a month, quarter or year in place, when the user asks you to write or correct one: what the period was about, in Markdown, written from its daily reports (list_days, get_day) and projects. " +
				"What was there is kept in its history.",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"period":     schemaString("2026, 2026-Q4, 2026-12, or a relative name such as last-quarter."),
				"summary_md": schemaString("The whole review, replacing what is there."),
			}, "period", "summary_md"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Period string `json:"period"`
					Text   string `json:"summary_md"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				p, err := writeSummary(in.Period, in.Text, c.by)
				if err != nil {
					return nil, err
				}
				return map[string]any{"saved": true, "period": p.Name, "url": c.base + "/review/" + url.PathEscape(p.Name)}, nil
			},
		},
		{
			Name: "get_document_history", Title: "Who changed a document, and its earlier versions",
			Description: "List who changed a daily report, a roadmap or a review and when, or read the text of one earlier version. Every version is kept, so a change can be undone: read the version, then write it back with update_report, write_roadmap or write_summary. " +
				"Authors: ai (the model, while building), daybook (built without a model), you (the user, on the page), cli (a command line), agent:<name> (a token); assistant marks a change by the chat box the page had before 0.1.26.",
			Scopes: []string{"days:read", "journal:read"}, ReadOnly: true,
			Schema: schemaObject(props{
				"doc":     schemaString("A date (YYYY-MM-DD, today, yesterday) for that day's report, project:<name> for a roadmap, review:<period>, letter:<year>; with the journal's scope also journal:<date>."),
				"version": schemaString("A version from the list, to read its text."),
			}, "doc"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Doc     string `json:"doc"`
					Version string `json:"version"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				return docHistory(loadConfig(), in.Doc, in.Version, c.tok.can("journal:read"), c.tok.can("days:read"))
			},
		},
		{
			Name: "list_days", Title: "List the days",
			Description: "List the days of the user's work log that have a report or collected material, the latest first, each with its title. Read one with get_day.",
			Scopes:      []string{"days:read"}, ReadOnly: true,
			Schema: schemaObject(props{"limit": intSchema("At most this many days. Default 30.")}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Limit int `json:"limit"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if in.Limit < 1 || in.Limit > 400 {
					in.Limit = 30
				}
				days := dayList(in.Limit)
				for _, d := range days {
					d["url"] = c.base + "/day/" + d["date"].(string)
				}
				return map[string]any{"days": days}, nil
			},
		},
		{
			Name: "update_report", Title: "Change a day's report",
			Description: "Change the report of one day of the user's work log: correct a line (find and replace, the text to find has to occur exactly once), " +
				"add a paragraph (append_md), give the day a title, or put a whole new report in place (report_md). Give exactly one of these. " +
				"Read the report first with get_day. The text is Markdown. What was there is kept in the report's history, and the user can restore it. " +
				"To record something that happened, prefer add_note: a note is taken into the report when it is next written.",
			Scopes: []string{"days:write"},
			Schema: schemaObject(props{
				"date":      schemaString("Any day, as YYYY-MM-DD; the words today and yesterday are understood too. Default today."),
				"find":      schemaString("A text that occurs exactly once in the report."),
				"replace":   schemaString("What to put in its place. Needed with find."),
				"append_md": schemaString("Markdown to add at the end."),
				"title":     schemaString("A title for the day, a short phrase. Empty hands it back to be derived."),
				"report_md": schemaString("The whole report, replacing what is there."),
			}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					reportEdit
					Date string `json:"date"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				date, err := parseDate(in.Date)
				if err != nil {
					return nil, err
				}
				if err := editReport(date, in.reportEdit, c.by); err != nil {
					return nil, err
				}
				return map[string]any{"saved": true, "date": date, "title": dayTitle(date), "url": c.base + "/day/" + date}, nil
			},
		},
		{
			Name: "transfer_state", Title: "Hand a claim to another holder",
			Description: "Hand what one holder has claimed over to another, in one step, so that nobody can take it in between. Name the holder whose claim it is (by) and who gets it (to).",
			Scopes:      []string{"state:write"},
			Schema: schemaObject(props{
				"name": stateNameSchema,
				"by":   schemaString("The holder whose claim it is, exactly as it was claimed."),
				"to":   schemaString("Who holds it from now on."),
				"note": schemaString("A line to leave with it."),
			}, "name", "by", "to"),
			Also: []string{"namespace", "key"},
			Run: func(c *mcpCall) (any, error) {
				ns, key, err := stateArg(c)
				if err != nil {
					return nil, err
				}
				var in StateInput
				if err := c.into(&in); err != nil {
					return nil, err
				}
				in.Force = false
				e, err := transferState(ns, key, in, stateWho{by: c.by})
				if err != nil {
					return nil, err
				}
				return map[string]any{"transferred": true, "state": e}, nil
			},
		},
		{
			Name: "restore_widget", Title: "Bring a widget back",
			Description: "Bring back a widget that was removed in the last month. It comes back on no board: place it with update_board.",
			Scopes:      []string{"boards:write"}, Idempotent: true,
			Schema: schemaObject(props{"widget_id": schemaString("The widget's id.")}, "widget_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID string `json:"widget_id"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				if err := restoreWidget(in.ID); err != nil {
					return nil, err
				}
				auditAgent(c.by, "widget.restore", in.ID, "")
				return map[string]any{"restored": true, "widget_id": in.ID}, nil
			},
		},
		{
			Name: "delete_board", Title: "Remove a board",
			Description: "Remove a board. Its widgets are kept and can be put on another board; the arrangement is gone. With dry_run it only says what is on the board.",
			Scopes:      []string{"boards:write"}, Destructive: true,
			Schema: schemaObject(props{"board_id": schemaString("The board's id."), "dry_run": boolSchema("true: change nothing, say what would happen.")}, "board_id"),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					ID     string `json:"board_id"`
					DryRun bool   `json:"dry_run"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				b, ok := loadBoards().board(in.ID)
				if !ok || strings.TrimSpace(in.ID) == "" {
					return nil, noBoard(in.ID)
				}
				widgets := []string{}
				for _, p := range b.Widgets {
					widgets = append(widgets, p.Widget)
				}
				if in.DryRun {
					return map[string]any{"dry_run": true, "would_remove": b.Title, "widgets_kept": widgets}, nil
				}
				if err := removeBoard(b.ID); err != nil {
					return nil, err
				}
				auditAgent(c.by, "board.remove", b.ID, "")
				return map[string]any{"removed": true, "widgets_kept": widgets}, nil
			},
		},
		{
			Name: "update_journal_style", Title: "Set how the journal is written",
			Description: "Change how the user's journal is to be written, when they tell you how they want it: the instructions (a few plain sentences: person, tense, length, what to leave out), " +
				"whether the day's work report may be read as context, and examples of entries they wrote before. Only what you send changes. " +
				"The style in force is part of get_journal_day. Do not change it on your own judgment.",
			Scopes: []string{"journal:write"},
			Schema: schemaObject(props{
				"instructions":      schemaString("How to write it, replacing the instructions there are."),
				"use_report":        boolSchema("Whether whoever writes the journal may read the day's work report."),
				"add_samples":       schemaList(objSchema(`{"title": "March 2024", "text": "an entry the user wrote before"}`), "Earlier entries of the user's, as examples of their voice."),
				"remove_sample_ids": schemaList(schemaString("A sample's id (smp_…)."), "Examples to take out."),
			}),
			Run: func(c *mcpCall) (any, error) {
				var in struct {
					Instructions *string       `json:"instructions"`
					UseReport    *bool         `json:"use_report"`
					Add          []StyleSample `json:"add_samples"`
					Remove       []string      `json:"remove_sample_ids"`
				}
				if err := c.into(&in); err != nil {
					return nil, err
				}
				p := stylePatch{Instructions: in.Instructions, UseReport: in.UseReport}
				if len(in.Add)+len(in.Remove) > 0 {
					samples := []StyleSample{}
					for _, x := range loadJournalStyle().Samples {
						if !contains(in.Remove, x.ID) {
							samples = append(samples, x)
						}
					}
					for _, x := range in.Add {
						samples = append(samples, StyleSample{Title: x.Title, Text: x.Text})
					}
					p.Samples = &samples
				}
				s, err := patchJournalStyle(p)
				if err != nil {
					return nil, err
				}
				auditAgent(c.by, "journal.style", "", fmt.Sprintf("%d characters of instructions, %d example(s)", len([]rune(s.Instructions)), len(s.Samples)))
				return s.view(), nil
			},
		},
	}
}
