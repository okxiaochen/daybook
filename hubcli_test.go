package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// collector makes this process the command line of a machine that joined
// the hub under a name, with the reach given (nil: the usual). What it sends
// is answered by the hub's own handler, working in the hub's data folder.
// The returned function runs a command there as `daybook <args>` would.
func (s *hub) collector(name string, scopes []string) func(args ...string) (any, string, error) {
	s.t.Helper()
	hubHome := os.Getenv("DAYBOOK_HOME")
	_, secret, err := addDeviceWith(name, scopes, byYou)
	if err != nil {
		s.t.Fatal(err)
	}
	home := s.t.TempDir()
	s.joined = home
	cfg := loadConfig()
	cfg.Role, cfg.Host, cfg.HubURL, cfg.HubToken = "collector", name, "http://hub.example", secret
	os.Setenv("DAYBOOK_HOME", home)
	if err := saveConfig(cfg); err != nil {
		s.t.Fatal(err)
	}
	os.Setenv("DAYBOOK_HOME", hubHome)
	old := hubDo
	hubDo = func(req *http.Request, _ time.Duration) (*http.Response, error) {
		here := os.Getenv("DAYBOOK_HOME")
		os.Setenv("DAYBOOK_HOME", hubHome)
		defer os.Setenv("DAYBOOK_HOME", here)
		in := httptest.NewRequest(req.Method, req.URL.RequestURI(), req.Body)
		in.Header = req.Header
		in.Host, in.RemoteAddr = "hub.example", "203.0.113.9:1"
		rec := httptest.NewRecorder()
		s.h.ServeHTTP(rec, in)
		return rec.Result(), nil
	}
	s.t.Cleanup(func() { hubDo = old; os.Setenv("DAYBOOK_HOME", hubHome) })
	return func(args ...string) (any, string, error) {
		os.Setenv("DAYBOOK_HOME", home)
		defer os.Setenv("DAYBOOK_HOME", hubHome)
		cmd, rest := findCmd(commands(), args)
		if cmd == nil {
			s.t.Fatalf("no command %v", args)
		}
		ctx, err := parse(cmd, rest)
		if err != nil {
			return nil, "", err
		}
		return cmd.Run(ctx)
	}
}

// The command line of a machine that joined a hub does there what the same
// commands do on the hub itself: the journal, the boards, the days.
func TestACollectorsCommandLineWorksOnTheHub(t *testing.T) {
	s := newHub(t)
	cli := s.collector("laptop", nil)
	must := func(args ...string) (map[string]any, string) {
		t.Helper()
		res, text, err := cli(args...)
		if err != nil {
			t.Fatalf("daybook %s: %v", strings.Join(args, " "), err)
		}
		raw, _ := json.Marshal(res)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m, text
	}
	today := time.Now().Format(dateFmt)

	// The journal: a line and a photo dropped in, read back, written, restyled.
	photo := filepath.Join(t.TempDir(), "bridge.png")
	if err := os.WriteFile(photo, tinyPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	if res, _ := must("journal", "add", "Hot pot, then the bridge", "--attach", photo); res["pending"] != float64(1) {
		t.Fatalf("journal add: %v", res)
	}
	day := readJournalDay(today, "")
	if len(day.Material) != 1 || len(day.Material[0].Files) != 1 || day.Material[0].Text != "Hot pot, then the bridge" {
		t.Fatalf("what reached the hub: %+v", day.Material)
	}
	if _, text := must("journal", "show"); !strings.Contains(text, "Hot pot, then the bridge") || !strings.Contains(text, "bridge.png") {
		t.Fatalf("journal show: %s", text)
	}
	if _, text := must("journal", "write", "# The bridge", "", "We had hot pot."); !strings.Contains(text, "version 1") {
		t.Fatalf("journal write: %s", text)
	}
	// Written again from there, it replaces the version that is there.
	if _, text := must("journal", "write", "# The bridge", "", "We had hot pot, and walked."); !strings.Contains(text, "version 2") {
		t.Fatalf("journal write again: %s", text)
	}
	if e := readJournalDay(today, "").Entry; !strings.Contains(e.Text, "and walked") || e.UpdatedBy != agentPrefix+"laptop" {
		t.Fatalf("the entry on the hub: %+v", e)
	}
	if _, text := must("journal", "list"); !strings.Contains(text, today) {
		t.Fatalf("journal list: %s", text)
	}
	if _, text := must("journal", "style", "First person, short."); !strings.Contains(text, "First person, short.") || loadJournalStyle().Instructions != "First person, short." {
		t.Fatalf("journal style: %s", text)
	}
	added, _ := must("journal", "sample", "add", "An entry of mine from before.", "--title", "old")
	id, _ := at(added, "sample", "id").(string)
	if id == "" || len(loadJournalStyle().Samples) != 1 {
		t.Fatalf("journal sample add: %v", added)
	}
	if must("journal", "sample", "rm", id); len(loadJournalStyle().Samples) != 0 {
		t.Fatal("journal sample rm left the example")
	}
	// No model on this hub: the draft fails with the hub's own words.
	if _, _, err := cli("journal", "draft"); err == nil {
		t.Fatal("a draft without a model did not fail")
	}

	// Boards and widgets.
	made, text := must("widget", "add", `{"title": "Sequences", "renderer": "state", "data_query": {"state": "shared-sequence"}}`, "--board", "board_home", "--w", "2")
	wid, _ := at(made, "widget", "id").(string)
	if wid == "" || !strings.Contains(text, "It is on board_home") {
		t.Fatalf("widget add: %v %s", made, text)
	}
	if w, ok := loadBoards().widget(wid); !ok || w.Title != "Sequences" || w.By != agentPrefix+"laptop" {
		t.Fatalf("the widget on the hub: %+v", w)
	}
	if _, err := setState("shared-sequence", "Q", StateInput{Value: json.RawMessage(`"free"`)}, stateWho{by: byYou}); err != nil {
		t.Fatal(err)
	}
	if _, text := must("board", "show"); !strings.Contains(text, wid) || !strings.Contains(text, "shared-sequence/Q") {
		t.Fatalf("board show: %s", text)
	}
	if _, text := must("board", "list"); !strings.Contains(text, "board_home") {
		t.Fatalf("board list: %s", text)
	}
	if _, text := must("widget", "list"); !strings.Contains(text, wid) || !strings.Contains(text, "board_home") {
		t.Fatalf("widget list: %s", text)
	}
	if _, text := must("widget", "show", wid); !strings.Contains(text, "shared-sequence/Q") {
		t.Fatalf("widget show: %s", text)
	}
	if _, text := must("widget", "preview", `{"title": "x", "renderer": "markdown", "spec": {"markdown": "**hello**"}}`); !strings.Contains(text, "It checks out") {
		t.Fatalf("widget preview: %s", text)
	}
	if _, _, err := cli("widget", "preview", `{"title": "x", "renderer": "nothing"}`); err == nil {
		t.Fatal("a widget that cannot be drawn checked out")
	}
	must("widget", "set", wid, `{"title": "Shared sequences"}`)
	must("widget", "rm", wid)
	if _, ok := loadBoards().widget(wid); ok {
		t.Fatal("widget rm left it")
	}
	must("widget", "restore", wid)
	if w, ok := loadBoards().widget(wid); !ok || w.Title != "Shared sequences" {
		t.Fatalf("widget restore: %+v", w)
	}
	must("board", "put", "board_side", `{"title": "Side", "add": [{"widget_id": "`+wid+`"}]}`)
	must("board", "rm", "board_side")
	if _, ok := loadBoards().board("board_side"); ok {
		t.Fatal("board rm left it")
	}

	// A note taken on the machine is on the hub at once, in that machine's
	// record of the day, and not a second time as a note of the hub's own.
	if res, text := must("note", "Design review, dropped the v1 API"); res["sent"] != true || !strings.Contains(text, "sent to the hub") {
		t.Fatalf("note: %v %s", res, text)
	}
	noted := 0
	for _, r := range readRecords(today, "mac") {
		for _, n := range r.Notes {
			if r.Host == "laptop" && strings.Contains(n.Text, "dropped the v1 API") {
				noted++
			}
		}
	}
	if noted != 1 {
		t.Fatalf("the note on the hub: found %d times in %+v", noted, readRecords(today, "mac"))
	}

	// The days: a report is read, listed, found and changed from there.
	if err := writeFile(reportPath("2026-12-24"), []byte("# 2026-12-24 Thursday\n\n## Summary\nShipped the checkout page.\n\n## Work\n### shop\n- Built the checkout form.\n")); err != nil {
		t.Fatal(err)
	}
	if _, text := must("show", "2026-12-24"); !strings.Contains(text, "Shipped the checkout page.") {
		t.Fatalf("show: %s", text)
	}
	if _, text := must("days"); !strings.Contains(text, "2026-12-24") {
		t.Fatalf("days: %s", text)
	}
	if _, text := must("search", "checkout"); !strings.Contains(text, "2026-12-24") {
		t.Fatalf("search: %s", text)
	}
	must("edit", "2026-12-24", "--find", "Shipped", "--replace", "Released")
	must("edit", "2026-12-24", "--title", "Checkout out")
	if raw, _ := os.ReadFile(reportPath("2026-12-24")); !strings.Contains(string(raw), "Released the checkout page.") || !strings.Contains(string(raw), "Checkout out") {
		t.Fatalf("the report on the hub: %s", raw)
	}
	if h := readHistory(reportPath("2026-12-24")); len(h) == 0 || h[0].By != agentPrefix+"laptop" {
		t.Fatalf("who changed the report: %+v", h)
	}

	// What is made from the days: projects and their roadmaps, the reviews of
	// a period, and every document's earlier versions.
	if err := writeRecord(Bundle{Host: "devbox", Date: "2026-12-24", Commits: []Commit{{Project: "shop", Hash: "h1", Subject: "Checkout page", Time: time.Date(2026, 12, 24, 10, 0, 0, 0, time.Local)}}}); err != nil {
		t.Fatal(err)
	}
	if _, text := must("project", "list"); !strings.Contains(text, "shop") {
		t.Fatalf("project list: %s", text)
	}
	if _, text := must("project", "show", "shop"); !strings.Contains(text, "2026-12-24") {
		t.Fatalf("project show: %s", text)
	}
	roadmap := filepath.Join(t.TempDir(), "roadmap.md")
	_ = os.WriteFile(roadmap, []byte("## Next\n- Roll checkout out to everybody\n"), 0o644)
	must("project", "roadmap", "shop", "--file", roadmap)
	if raw, _ := os.ReadFile(roadmapPath("shop")); !strings.Contains(string(raw), "Roll checkout out") {
		t.Fatalf("the roadmap on the hub: %q", raw)
	}
	if h := readHistory(roadmapPath("shop")); len(h) == 0 || h[0].By != agentPrefix+"laptop" {
		t.Fatalf("who wrote the roadmap: %+v", h)
	}
	if _, text := must("project", "roadmap", "shop"); !strings.Contains(text, "Roll checkout out") {
		t.Fatalf("project roadmap: %s", text)
	}
	// No model on this hub yet: the draft fails with the hub's own words.
	if _, _, err := cli("project", "roadmap", "shop", "--draft"); err == nil || !strings.Contains(err.Error(), "need a model") {
		t.Fatalf("a draft asked from a collector, with no model on the hub: %v", err)
	}
	if _, _, err := cli("project", "show", "nothing"); err == nil {
		t.Fatal("a project that is not there was shown")
	}
	if _, text := must("summary", "list"); !strings.Contains(text, "2026-12") {
		t.Fatalf("summary list: %s", text)
	}
	review := filepath.Join(t.TempDir(), "review.md")
	_ = os.WriteFile(review, []byte("# December\n\nThe checkout page went out.\n"), 0o644)
	must("summary", "edit", "2026-12", "--file", review)
	if _, text := must("summary", "show", "2026-12"); !strings.Contains(text, "The checkout page went out.") {
		t.Fatalf("summary show: %s", text)
	}
	if h := readHistory(summaryPath("2026-12")); len(h) == 0 || h[0].By != agentPrefix+"laptop" {
		t.Fatalf("who wrote the review: %+v", h)
	}
	if _, _, err := cli("summary", "show", "2025-01"); err == nil {
		t.Fatal("a review that was never written was shown")
	}
	changes, text := must("history", "2026-12-24")
	list, _ := changes["changes"].([]any)
	if len(list) < 2 || !strings.Contains(text, agentPrefix+"laptop") {
		t.Fatalf("history: %s", text)
	}
	oldest, _ := at(list[len(list)-1], "version").(string)
	if _, text := must("history", "2026-12-24", "--show", oldest); !strings.Contains(text, "Shipped the checkout page.") {
		t.Fatalf("history --show %s: %s", oldest, text)
	}
	must("history", "2026-12-24", "--restore", oldest)
	if raw, _ := os.ReadFile(reportPath("2026-12-24")); !strings.Contains(string(raw), "Shipped the checkout page.") {
		t.Fatalf("after the restore: %s", raw)
	}
	if _, text := must("history", "project:shop"); !strings.Contains(text, "edited") {
		t.Fatalf("history of the roadmap: %s", text)
	}
	// The journal's history goes with the journal, which this machine has.
	if res, _ := must("history", "journal:"+today); len(res["changes"].([]any)) != 2 {
		t.Fatalf("history of the journal entry: %v", res)
	}

	// What the hub's own model writes is asked for from there too: the
	// review of a period, a roadmap draft, the letter about a year.
	if _, _, err := cli("summary", "build", "2026-12", "--force"); err == nil || !strings.Contains(err.Error(), "need a model") {
		t.Fatalf("a review asked for with no model on the hub: %v", err)
	}
	hubCfg := loadConfig()
	hubCfg.ReviewCmd = `cat > /dev/null; printf '## Overview\nA quiet month.\n'`
	if err := saveConfig(hubCfg); err != nil {
		t.Fatal(err)
	}
	if _, text := must("summary", "build", "2026-12", "--force"); !strings.Contains(text, "A quiet month.") {
		t.Fatalf("summary build: %s", text)
	}
	if raw, _ := os.ReadFile(summaryPath("2026-12")); !strings.Contains(string(raw), "A quiet month.") {
		t.Fatalf("the review on the hub: %s", raw)
	}
	if res, text := must("project", "roadmap", "shop", "--draft"); !strings.Contains(text, "A quiet month.") || res["saved"] != false {
		t.Fatalf("roadmap draft: %v %s", res, text)
	}
	if raw, _ := os.ReadFile(roadmapPath("shop")); !strings.Contains(string(raw), "Roll checkout out") {
		t.Fatalf("a draft that was not saved replaced the roadmap: %s", raw)
	}
	must("project", "roadmap", "shop", "--draft", "--save")
	if raw, _ := os.ReadFile(roadmapPath("shop")); !strings.Contains(string(raw), "A quiet month.") {
		t.Fatalf("the saved draft: %s", raw)
	}
	if _, _, err := cli("summary", "letter", "2026"); err == nil || !strings.Contains(err.Error(), "no letter") {
		t.Fatalf("a letter that was never written: %v", err)
	}
	if err := writeFile(letterPath("2026"), []byte("Dear me,\n\nIt was the year of the checkout page.\n")); err != nil {
		t.Fatal(err)
	}
	if _, text := must("summary", "letter", "2026"); !strings.Contains(text, "the year of the checkout page") {
		t.Fatalf("summary letter: %s", text)
	}
	// The time per project is the whole of the work, as the hub has it.
	if res, text := must("stats", "--from", "2026-12-24", "--to", "2026-12-24"); !strings.Contains(text, "2026-12-24 → 2026-12-24") || len(res["days"].([]any)) != 1 {
		t.Fatalf("stats: %v %s", res, text)
	}
	// A project is renamed and put out of the count from there.
	must("project", "rename", "shop", "store")
	if loadConfig().ProjectNames["shop"] != "store" {
		t.Fatalf("project rename: %v", loadConfig().ProjectNames)
	}
	if _, text := must("project", "list"); !strings.Contains(text, "store") {
		t.Fatalf("project list after the rename: %s", text)
	}
	must("project", "hide", "store")
	if _, text := must("project", "list"); strings.Contains(text, "store") {
		t.Fatalf("a hidden project is still listed: %s", text)
	}
	must("project", "hide", "store", "--undo")

	// Any tool, by name.
	if res, _ := must("tool", "call", "claim_state", `{"name": "shared-sequence/Q", "by": "project-x"}`); res["claimed"] != true {
		t.Fatalf("tool call: %v", res)
	}
	if res, text := must("tool", "list"); !strings.Contains(text, "create_brief") || !strings.Contains(text, "write_journal") || strings.Contains(text, "update_config") || len(res["tools"].([]any)) < 30 {
		t.Fatalf("tool list on a collector: %s", text)
	}
	if _, _, err := cli("tool", "call", "update_config", `{"key": "report_hour", "value": "8"}`); err == nil {
		t.Fatal("a device changed the hub's settings")
	}

	// What a device did is in the log under its name.
	log, _ := os.ReadFile(auditPath())
	for _, want := range []string{"journal.material", "journal.write", "journal.style", "widget.restore", "board.remove", "report.edit"} {
		if !strings.Contains(string(log), want) || !strings.Contains(string(log), agentPrefix+"laptop") {
			t.Errorf("the log lacks %s by the device", want)
		}
	}
}

// A machine joined without the journal is refused it, in words that say
// where that is decided, and still does the rest.
func TestACollectorIsHeldToItsScopes(t *testing.T) {
	s := newHub(t)
	cli := s.collector("devbox", []string{"briefs,state,metrics"})
	for _, args := range [][]string{{"journal", "add", "x"}, {"journal", "show"}, {"journal", "style"}, {"board", "list"}, {"widget", "list"}, {"show", "today"}, {"days"},
		{"project", "list"}, {"summary", "list"}, {"history", "today"}} {
		_, _, err := cli(args...)
		ce, _ := err.(*CLIError)
		if ce == nil || !strings.Contains(ce.Msg, "does not let this machine") || !strings.Contains(ce.Hint, "daybook device scope") {
			t.Errorf("daybook %s on a narrowed device: %v", strings.Join(args, " "), err)
		}
	}
	if len(journalDates()) != 0 {
		t.Fatal("something reached the journal")
	}
	if _, _, err := cli("state", "claim", "shared-sequence/Q", "--by", "project-x"); err != nil {
		t.Fatalf("state claim on a narrowed device: %v", err)
	}
	// With everything but the journal, the history of a report is read and
	// the history of a journal entry is not.
	if _, err := setDeviceScopes("devbox", []string{"all"}, byYou); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cli("history", "today"); err != nil {
		t.Fatalf("history of a report: %v", err)
	}
	if _, _, err := cli("history", "journal:today"); err == nil || !strings.Contains(err.Error(), "does not reach") {
		t.Fatalf("history of the journal without its scope: %v", err)
	}
	// Widened on the hub, it works at once: the token is the same.
	if _, err := setDeviceScopes("devbox", []string{"all,journal"}, byYou); err != nil {
		t.Fatal(err)
	}
	if _, _, err := cli("journal", "add", "now it may"); err != nil {
		t.Fatalf("after widening: %v", err)
	}
}

// On the hub itself the tools are called in this process, as the user.
func TestToolsFromTheHubsOwnCommandLine(t *testing.T) {
	newHub(t)
	run := func(args ...string) (any, string, error) {
		cmd, rest := findCmd(commands(), args)
		ctx, err := parse(cmd, rest)
		if err != nil {
			return nil, "", err
		}
		return cmd.Run(ctx)
	}
	if _, text, err := run("tool", "list"); err != nil || !strings.Contains(text, "update_config") || !strings.Contains(text, "write_journal") {
		t.Fatalf("tool list: %v %s", err, text)
	}
	if _, text, err := run("tool", "show", "create_brief"); err != nil || !strings.Contains(text, `"title"`) {
		t.Fatalf("tool show: %v %s", err, text)
	}
	res, _, err := run("tool", "call", "create_brief", `{"title": "From the command line", "checklist": ["one"]}`)
	if err != nil {
		t.Fatal(err)
	}
	var made map[string]any
	_ = json.Unmarshal(res.(json.RawMessage), &made)
	if made["created"] != true || len(listBriefs("all")) != 1 {
		t.Fatalf("tool call: %v", made)
	}
	if _, _, err := run("tool", "call", "create_brief", `{"title": "x", "nonsense": 1}`); err == nil {
		t.Fatal("an argument the tool does not have was let through")
	}
	if _, _, err := run("tool", "call", "no_such_tool"); err == nil {
		t.Fatal("a tool that does not exist was called")
	}
}

// The command line and the tools cover the same ground. Every command that
// reads or changes what Daybook holds names the tool that does the same, or
// says why there is none; and every tool is reachable from the command line
// through `daybook tool call`. A new command or tool that is not placed
// here fails this test.
func TestTheCommandLineAndTheToolsCoverTheSame(t *testing.T) {
	// Commands about the machine they run on, not about what Daybook holds.
	local := map[string]bool{}
	for _, name := range strings.Fields(`init doctor build collect run serve export uninstall schema issue backup restore join leave push
		remote.add remote.list remote.check remote.rm config.list config.get config.reset config.set config.add config.rm
		update.check update.install theme theme.use theme.add theme.show theme.rm instructions
		propose.list propose.setting propose.run source.list source.add source.test source.rm
		secret.set secret.list secret.rm job.list job.allow job.deny
		tool.list tool.show tool.call`) {
		local[name] = true
	}
	// Nothing is left that is done on the hub alone for want of a tool.
	notYet := map[string]string{}
	// What only the user does, at the hub: it hands access out, publishes,
	// starts something that runs by itself, or cannot be brought back.
	yours := map[string]string{
		"token.list": "access", "token.add": "access", "token.rm": "access", "audit": "access",
		"access": "access", "access.renew": "access", "access.invite": "access", "access.revoke": "access",
		"device.add": "access", "device.rm": "access", "device.scope": "access",
		"share.add": "publishing", "share.list": "publishing", "share.label": "publishing", "share.rm": "publishing",
		"brief.rm": "cannot be brought back by anyone else", "brief.restore": "the trash is the user's",
		"kind.add": "the list of kinds is the user's", "kind.rename": "the list of kinds is the user's", "kind.keep": "the list of kinds is the user's",
		"kind.move": "the list of kinds is the user's", "kind.rm": "the list of kinds is the user's",
		"state.rm":             "cannot be brought back",
		"metric.source.enable": "runs by itself", "metric.source.disable": "runs by itself", "metric.source.run": "runs by itself", "metric.source.rm": "cannot be brought back",
	}
	// Each command about what Daybook holds, and the tool that does the same.
	same := map[string]string{
		"note": "add_note", "show": "get_day", "days": "list_days", "edit": "update_report", "search": "search_entries",
		"brief.list": "list_briefs", "brief.show": "get_brief", "brief.add": "create_brief", "brief.check": "complete_checklist_item",
		"brief.status": "archive_brief", "brief.attach": "upload_attachment", "brief.tag": "update_brief", "brief.kind": "update_brief", "kind.list": "list_briefs",
		// The archive holds the files get_brief names, each with its address.
		"brief.wait": "update_brief", "brief.zip": "get_brief", "brief.step": "update_brief",
		"journal.add": "add_journal_material", "journal.list": "list_journal", "journal.show": "get_journal_day", "journal.write": "write_journal",
		"journal.style": "update_journal_style", "journal.sample.add": "update_journal_style", "journal.sample.rm": "update_journal_style",
		// Over MCP the one who asks is the one who writes: an agent writes the
		// entry itself with write_journal instead of asking the hub's model.
		"journal.draft": "write_journal",
		"journal.tag":   "set_journal_tags", "tag.list": "list_tags", "tag.show": "get_tag",
		"state.list": "list_states", "state.get": "get_state", "state.set": "set_state", "state.claim": "claim_state",
		"state.release": "release_state", "state.transfer": "transfer_state", "state.history": "state_history",
		"metric.list": "list_metrics", "metric.report": "report_metric", "metric.series": "query_series", "metric.snapshot": "report_snapshot",
		"metric.source.list": "list_sources", "metric.source.show": "describe_source", "metric.source.add": "propose_source", "metric.source.set": "propose_source",
		"board.list": "list_boards", "board.show": "get_board", "board.put": "update_board", "board.rm": "delete_board",
		"widget.list": "list_boards", "widget.show": "get_board", "widget.preview": "preview_widget", "widget.add": "create_widget",
		"widget.set": "update_widget", "widget.rm": "delete_widget", "widget.restore": "restore_widget",
		"device.list": "list_devices", "job.add": "create_collector_job", "job.show": "get_job",
		"project.list": "list_projects", "project.show": "get_project", "project.roadmap": "write_roadmap",
		"summary.list": "list_summaries", "summary.show": "get_summary", "summary.edit": "write_summary", "history": "get_document_history",
		"summary.build": "generate_summary", "summary.letter": "generate_letter", "project.rename": "rename_project", "project.hide": "hide_project", "stats": "get_effort",
	}
	tools := map[string]bool{}
	for _, tl := range mcpTools() {
		tools[tl.Name] = true
	}
	for _, c := range commands() {
		name := strings.Join(c.Path, ".")
		switch {
		case local[name], yours[name] != "", notYet[name] != "":
		case same[name] == "":
			t.Errorf("`daybook %s` is neither placed with a tool nor said to be the machine's or the user's own", strings.Join(c.Path, " "))
		case !tools[same[name]]:
			t.Errorf("`daybook %s` is placed with %s, which is not a tool", strings.Join(c.Path, " "), same[name])
		}
	}
	for name, tool := range same {
		if cmd, _ := findCmd(commands(), strings.Split(name, ".")); cmd == nil {
			t.Errorf("%s (with %s) is not a command", name, tool)
		}
	}
}

var tinyPNG = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89,
	0, 0, 0, 0x0d, 'I', 'D', 'A', 'T', 0x78, 0x9c, 0x63, 0xf8, 0xcf, 0xc0, 0xf0, 0x1f, 0, 5, 0, 1, 0xff, 0x89, 0x99, 0x3d, 0x1d, 0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82}
