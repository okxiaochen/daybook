package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// here runs a command on the hub itself, as `daybook <args>` would.
func here(t *testing.T, args ...string) (map[string]any, string, error) {
	t.Helper()
	cmd, rest := findCmd(commands(), args)
	if cmd == nil {
		t.Fatalf("no command %v", args)
	}
	ctx, err := parse(cmd, rest)
	if err != nil {
		return nil, "", err
	}
	res, text, err := cmd.Run(ctx)
	raw, _ := json.Marshal(res)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return m, text, err
}

// Briefs are sorted into kinds of the user's own making. A token picks from
// the list and cannot add to it; a kind that is kept makes its briefs
// long-lived; a kind renamed takes its briefs along, and one removed leaves
// them unsorted.
func TestKindsOfBriefs(t *testing.T) {
	s := newHub(t)
	agent := s.token("muse", "briefs:read", "briefs:write")
	brief := func(title string, more map[string]any) (map[string]any, bool) {
		in := map[string]any{"title": title, "checklist": []string{"x"}}
		for k, v := range more {
			in[k] = v
		}
		return s.call(agent, "create_brief", in)
	}
	text := func(out map[string]any) string { v, _ := out["text"].(string); return v }

	// With no kinds, a brief is filed as before, and naming a kind is refused.
	if out, failed := brief("Too early", map[string]any{"kind": "Records"}); !failed || !strings.Contains(text(out), "no kinds are set up") {
		t.Fatalf("a kind before there are any: %v", out)
	}
	if out, _ := s.call(agent, "list_briefs", nil); len(at(out, "kinds").([]any)) != 0 {
		t.Fatalf("kinds, before any: %v", out["kinds"])
	}

	// The list is the user's: the page saves it, a token does not reach it.
	list := map[string]any{"kinds": []map[string]any{{"name": " Records ", "keep": true}, {"name": "Errands"}, {"name": "Trips", "keep": true}}}
	if rec := s.agent(agent, "PUT", "/api/brief-kinds", list); rec.Code == 200 {
		t.Fatalf("a token changed the kinds: %d %s", rec.Code, rec.Body)
	}
	for _, tool := range mcpTools() {
		if strings.Contains(tool.Name, "kind") {
			t.Errorf("a tool about kinds: %s", tool.Name)
		}
	}
	rec := s.page("PUT", "/api/brief-kinds", list)
	if got := decode(t, rec); rec.Code != 200 || at(got, "kinds", 0, "name") != "Records" || at(got, "kinds", 0, "keep") != true || at(got, "kinds", 1, "keep") != false || at(got, "kinds", 2, "name") != "Trips" {
		t.Fatalf("saving the kinds: %d %s", rec.Code, rec.Body)
	}
	for name, bad := range map[string][]map[string]any{
		"two of one name":          {{"name": "Records"}, {"name": "records"}},
		"no name":                  {{"name": "  "}},
		"a comma":                  {{"name": "Records, old"}},
		"too long":                 {{"name": strings.Repeat("长", 25)}},
		"a kind that is not there": {{"name": "Plans", "was": "Goals"}},
	} {
		if rec := s.page("PUT", "/api/brief-kinds", map[string]any{"kinds": bad}); rec.Code == 200 {
			t.Errorf("%s was saved: %s", name, rec.Body)
		}
	}
	if kinds := loadKinds(); len(kinds) != 3 || kinds[1].Name != "Errands" {
		t.Fatalf("a refused list changed the kinds: %v", kinds)
	}

	// A brief takes a kind by its name, however it is cased, and no other.
	out, failed := brief("Passport and numbers", map[string]any{"kind": "records", "standing": false})
	if failed || at(out, "brief", "kind") != "Records" || at(out, "brief", "standing") != true {
		t.Fatalf("a brief of a kept kind: %v", out)
	}
	record := at(out, "brief", "id").(string)
	if out, failed := brief("Kyoto", map[string]any{"kind": "Travel"}); !failed || !strings.Contains(text(out), `no kind "Travel"`) || !strings.Contains(text(out), "Records, Errands, Trips") {
		t.Fatalf("a kind that is not on the list: %v", out)
	}
	out, _ = brief("Return the jacket", map[string]any{"kind": "Errands"})
	errand := at(out, "brief", "id").(string)
	if at(out, "brief", "standing") != nil {
		t.Fatalf("an errand is in progress: %v", out)
	}
	out, _ = brief("Kyoto", map[string]any{"kind": "Trips"})
	trip := at(out, "brief", "id").(string)
	out, _ = brief("Loose", nil)
	loose := at(out, "brief", "id").(string)
	// Whether a sorted brief is long-lived is its kind's to say.
	if out, failed := s.call(agent, "update_brief", map[string]any{"brief_id": record, "standing": false}); failed || at(out, "brief", "standing") != true {
		t.Fatalf("standing, said of a sorted brief: %v", out)
	}
	if out, failed := s.call(agent, "update_brief", map[string]any{"brief_id": loose, "standing": true}); failed || at(out, "brief", "standing") != true {
		t.Fatalf("standing, said of an unsorted brief: %v", out)
	}

	// Finished, a trip stays on the shelf and an errand steps aside.
	for _, id := range []string{trip, errand} {
		if out, failed := s.call(agent, "archive_brief", map[string]any{"brief_id": id, "outcome": "done"}); failed {
			t.Fatalf("finishing: %v", out)
		}
	}
	got := decode(t, s.page("GET", "/api/briefs?status=shown", nil))
	var titles []string
	for _, b := range got["briefs"].([]any) {
		titles = append(titles, at(b, "title").(string)+"/"+at(b, "status").(string))
	}
	if strings.Join(titles, " ") != "Loose/active Passport and numbers/active Kyoto/done" {
		t.Errorf("what the page lists: %v", titles)
	}
	if at(got, "kinds", 0, "active") != float64(1) || at(got, "kinds", 1, "done") != float64(1) || at(got, "kinds", 1, "active") != float64(0) || at(got, "kinds", 2, "done") != float64(1) ||
		at(got, "unsorted", "active") != float64(1) {
		t.Errorf("counts: %v %v", got["kinds"], got["unsorted"])
	}
	if out, _ := s.call(agent, "list_briefs", map[string]any{"status": "all", "kind": "trips"}); len(at(out, "briefs").([]any)) != 1 || at(out, "briefs", 0, "kind") != "Trips" || at(out, "kinds", 2, "name") != "Trips" {
		t.Errorf("list_briefs by kind: %v", out)
	}
	if got := decode(t, s.page("GET", "/api/briefs?status=all&kind=Errands", nil)); len(got["briefs"].([]any)) != 1 || at(got, "briefs", 0, "id") != errand {
		t.Errorf("the list by kind: %v", got["briefs"])
	}

	// A brief in the trash is told of a new name too.
	s.page("DELETE", "/api/briefs/"+loose, nil)
	s.call(agent, "update_brief", map[string]any{"brief_id": trip, "kind": ""})
	if b, _ := readBrief(trip); b.Kind != "" || !b.Standing {
		t.Fatalf("taken out of its kind, it keeps how it was held: %+v", b.summary())
	}
	s.call(agent, "update_brief", map[string]any{"brief_id": trip, "kind": "Trips"})
	s.page("DELETE", "/api/briefs/"+trip, nil)
	// Renamed, reordered, switched and removed in one save.
	rec = s.page("PUT", "/api/brief-kinds", map[string]any{"kinds": []map[string]any{
		{"name": "Journeys", "keep": true, "was": "trips"}, {"name": "Archive", "keep": false, "was": "Records"}, {"name": "Plans", "keep": true}}})
	if got := decode(t, rec); rec.Code != 200 || at(got, "kinds", 0, "name") != "Journeys" || at(got, "kinds", 1, "active") != float64(1) || at(got, "unsorted", "done") != float64(1) {
		t.Fatalf("the list, changed: %d %s", rec.Code, rec.Body)
	}
	if b, _ := readBrief(record); b.Kind != "Archive" || b.Standing {
		t.Errorf("a renamed kind that is no longer kept: %+v", b.summary())
	}
	if raw, _ := os.ReadFile(briefPath(record)); !strings.Contains(string(raw), `"kind": "Archive"`) {
		t.Errorf("the name on disk: %s", raw)
	}
	if b, _ := readBrief(errand); b.Kind != "" {
		t.Errorf("a brief of a removed kind: %q", b.Kind)
	}
	if rec := s.page("POST", "/api/trash/briefs/"+trip+"/restore", nil); at(decode(t, rec), "brief", "kind") != "Journeys" {
		t.Errorf("brought back from the trash: %s", rec.Body)
	}
	// The same list again, without saying what each was, changes nothing.
	s.page("PUT", "/api/brief-kinds", map[string]any{"kinds": []map[string]any{{"name": "Journeys", "keep": true}, {"name": "Archive"}, {"name": "Plans", "keep": true}}})
	if b, _ := readBrief(record); b.Kind != "Archive" {
		t.Errorf("after the same list again: %q", b.Kind)
	}
	// Two kinds trade names: each brief follows its own.
	s.page("PUT", "/api/brief-kinds", map[string]any{"kinds": []map[string]any{{"name": "Archive", "keep": true, "was": "Journeys"}, {"name": "Journeys", "was": "Archive"}, {"name": "Plans", "keep": true}}})
	if a, _ := readBrief(record); a.Kind != "Journeys" {
		t.Errorf("names traded, the record: %q", a.Kind)
	}
	if b, _ := readBrief(trip); b.Kind != "Archive" {
		t.Errorf("names traded, the trip: %q", b.Kind)
	}
}

// The same from the command line: the list is changed on the hub, and a
// machine that joined it sorts briefs and reads the list.
func TestKindCommands(t *testing.T) {
	s := newHub(t)
	must := func(args ...string) (map[string]any, string) {
		t.Helper()
		res, text, err := here(t, args...)
		if err != nil {
			t.Fatalf("daybook %s: %v", strings.Join(args, " "), err)
		}
		return res, text
	}
	must("kind", "add", "Records", "--keep")
	must("kind", "add", "Errands")
	must("kind", "add", "Trips", "--keep")
	if _, _, err := here(t, "kind", "add", "records"); err == nil {
		t.Error("a second kind of the same name was added")
	}
	must("kind", "move", "Trips", "1")
	must("kind", "rename", "Errands", "To do")
	must("kind", "keep", "Records", "--off")
	res, text := must("kind", "list")
	if at(res, "kinds", 0, "name") != "Trips" || at(res, "kinds", 1, "name") != "Records" || at(res, "kinds", 1, "keep") != false || at(res, "kinds", 2, "name") != "To do" || !strings.Contains(text, "1  Trips  (kept)") {
		t.Fatalf("kind list: %v\n%s", res, text)
	}
	res, _ = must("brief", "add", "--title", "Kyoto", "--check", "x", "--kind", "trips")
	id := at(res, "brief", "id").(string)
	if at(res, "brief", "kind") != "Trips" {
		t.Fatalf("brief add --kind: %v", res)
	}
	if _, _, err := here(t, "brief", "add", "--title", "Osaka", "--check", "x", "--kind", "Travel"); err == nil || !strings.Contains(err.Error(), `no kind "Travel"`) {
		t.Errorf("brief add with a kind that is not there: %v", err)
	}
	if _, text := must("brief", "list", "--kind", "Trips"); !strings.Contains(text, "Kyoto") || !strings.Contains(text, "[Trips]") {
		t.Errorf("brief list --kind: %s", text)
	}
	if _, text := must("brief", "list", "--kind", "Records"); strings.Contains(text, "Kyoto") {
		t.Errorf("brief list --kind, another kind: %s", text)
	}
	if _, text := must("brief", "kind", id, "To", "do"); text != "Kyoto is of kind To do." {
		t.Errorf("brief kind: %s", text)
	}
	if _, text := must("brief", "kind", id); text != "Kyoto is of kind To do." {
		t.Errorf("brief kind, asked: %s", text)
	}
	if _, text := must("brief", "show", id); !strings.Contains(text, "kind To do") {
		t.Errorf("brief show: %s", text)
	}

	// From a machine that joined: it sorts and reads, and leaves the list alone.
	joined := s.collector("laptop", nil)
	cli := func(args ...string) (map[string]any, string, error) {
		res, text, err := joined(args...)
		raw, _ := json.Marshal(res)
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m, text, err
	}
	if res, _, err := cli("kind", "list"); err != nil || at(res, "kinds", 2, "name") != "To do" || at(res, "kinds", 2, "active") != float64(1) {
		t.Errorf("kind list, from a collector: %v %v", res, err)
	}
	if _, text, err := cli("brief", "kind", id, "Trips"); err != nil || text != "Kyoto is of kind Trips." {
		t.Errorf("brief kind, from a collector: %q %v", text, err)
	}
	if _, text, err := cli("brief", "kind", id, "--clear"); err != nil || text != "Kyoto is unsorted." {
		t.Errorf("brief kind --clear, from a collector: %q %v", text, err)
	}
	if _, text, err := cli("brief", "list", "--kind", "Trips"); err != nil || strings.Contains(text, "Kyoto") {
		t.Errorf("brief list --kind, from a collector: %q %v", text, err)
	}
	if _, _, err := cli("kind", "add", "Plans"); err == nil || !strings.Contains(err.Error(), "set up on the hub") {
		t.Errorf("kind add, from a collector: %v", err)
	}
	if _, _, err := cli("kind", "rm", "Trips"); err == nil {
		t.Error("kind rm, from a collector, went through")
	}
	must("kind", "rm", "Trips")
	if kinds := loadKinds(); len(kinds) != 2 {
		t.Errorf("after kind rm: %v", kinds)
	}
}

// The home page lists what wants something of the user: what is in
// progress, and of the long-lived briefs the ones that wait, have money
// open, or were pinned.
func TestTheHomePageListsWhatWantsSomething(t *testing.T) {
	s := newHub(t)
	agent := s.token("muse", "briefs:read", "briefs:write")
	s.page("PUT", "/api/brief-kinds", map[string]any{"kinds": []map[string]any{{"name": "Records", "keep": true}, {"name": "Errands"}}})
	file := func(in map[string]any) string {
		t.Helper()
		out, failed := s.call(agent, "create_brief", in)
		if failed {
			t.Fatalf("create_brief: %v", out)
		}
		return at(out, "brief", "id").(string)
	}
	home := func() string {
		var titles []string
		for _, b := range decode(t, s.page("GET", "/api/home", nil))["briefs"].([]any) {
			titles = append(titles, at(b, "title").(string))
		}
		return strings.Join(titles, ", ")
	}
	quiet := file(map[string]any{"title": "Passport", "kind": "Records", "checklist": []string{"x"}})
	file(map[string]any{"title": "Return", "kind": "Errands", "checklist": []string{"x"}})
	if h := home(); h != "Return" {
		t.Fatalf("a record asks for nothing: %s", h)
	}
	// Money still open brings a record up, and says how much.
	owed := file(map[string]any{"title": "Monthly costs", "kind": "Records", "sections": []map[string]any{{"body_md": "```ledger\n[x] Internet | $41.51\n[ ] Power | $10\n[ ] Water | $5.5\n```"}}})
	got := decode(t, s.page("GET", "/api/home", nil))
	if at(got, "briefs", 0, "title") != "Monthly costs" || at(got, "briefs", 0, "open_lines") != float64(2) || at(got, "briefs", 0, "open_amounts", 0) != "$15.50" {
		t.Fatalf("a record with money open: %v", got["briefs"])
	}
	// So does waiting, last while there is nothing to do and first when it is time to ask.
	s.call(agent, "update_brief", map[string]any{"brief_id": quiet, "waiting": map[string]any{"on": "the consulate"}})
	if h := home(); h != "Monthly costs, Return, Passport" {
		t.Errorf("waiting, not yet due: %s", h)
	}
	s.call(agent, "update_brief", map[string]any{"brief_id": quiet, "waiting": map[string]any{"since": "2026-01-01"}})
	file(map[string]any{"title": "Due tomorrow", "kind": "Errands", "checklist": []string{"x"}, "deadline": time.Now().Add(24 * time.Hour).Format(time.RFC3339)})
	if h := home(); h != "Passport, Due tomorrow, Monthly costs, Return" {
		t.Errorf("time to ask again: %s", h)
	}
	// Settled, the record steps back.
	s.call(agent, "update_brief", map[string]any{"brief_id": owed, "sections": []map[string]any{{"body_md": "```ledger\n[x] Internet | $41.51\n[x] Power | $10\n```"}}})
	s.call(agent, "update_brief", map[string]any{"brief_id": quiet, "waiting": map[string]any{}})
	if h := home(); h != "Due tomorrow, Return" {
		t.Errorf("nothing open any more: %s", h)
	}
	// Pinned, it is there because the user said so.
	if out, failed := s.call(agent, "update_brief", map[string]any{"brief_id": quiet, "pinned": true}); failed || at(out, "brief", "pinned") != true {
		t.Fatalf("pinning: %v", out)
	}
	if h := home(); h != "Due tomorrow, Return, Passport" {
		t.Errorf("pinned: %s", h)
	}
	if raw, _ := os.ReadFile(briefPath(quiet)); !strings.Contains(string(raw), `"on_home": true`) || !strings.Contains(string(raw), `"pinned": true`) {
		t.Errorf("a pin on disk: %s", raw)
	}
	if out, _ := s.call(agent, "get_brief", map[string]any{"brief_id": quiet}); at(out, "brief", "on_home") != nil {
		t.Errorf("what a pin is stored as was sent: %v", out["brief"])
	}
	// A brief filed before pins meant anything carries one that says nothing.
	raw, _ := os.ReadFile(briefPath(owed))
	if strings.Contains(string(raw), "on_home") || !strings.Contains(string(raw), `"pinned": false`) {
		t.Fatalf("an unpinned brief on disk: %s", raw)
	}
	if err := os.WriteFile(briefPath(owed), []byte(strings.Replace(string(raw), `"pinned": false`, `"pinned": true`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if b, _ := readBrief(owed); b.Pinned {
		t.Error("a pin from before 0.1.26 was read as one")
	}
	if h := home(); h != "Due tomorrow, Return, Passport" {
		t.Errorf("with an old pin on disk: %s", h)
	}
	// A new brief is not pinned, and needs no pin to be on the home page.
	if out, _ := s.call(agent, "create_brief", map[string]any{"title": "Plain", "checklist": []string{"x"}}); at(out, "brief", "pinned") != false {
		t.Errorf("a new brief: %v", out["brief"])
	}
	if h := home(); !strings.Contains(h, "Plain") {
		t.Errorf("a new brief, unsorted, in progress: %s", h)
	}
}
