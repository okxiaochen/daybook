package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keptVersions counts the earlier versions kept of a brief.
func keptVersions(id string) int {
	list, _ := os.ReadDir(filepath.Join(briefDir(id), "versions"))
	return len(list)
}

const planText = "Before it.\n\n```timeline The plan\n[x] Send the return | 12/03 | label in the files\n- [>] Wait for the refund | since 12/05\nCheck the card statement\n |  | \n\n  * Keep the receipt | a year\n```\n\nAfter it.\n\n```\n[ ] not a step | in plain code\n```"

// The steps are read the way the page reads them: in order, over every
// timeline of the brief, a line with nothing on it left out.
func TestTimelineSteps(t *testing.T) {
	steps := timelineSteps([]BriefSection{{BodyMD: planText}, {BodyMD: "no timeline here"}, {BodyMD: "```TIMELINE\r\n[X] Second section | now\r\n```"}})
	var got []string
	for _, s := range steps {
		got = append(got, s.State+" "+s.What+" @"+s.When)
	}
	want := "done Send the return @12/03, now Wait for the refund @since 12/05, next Check the card statement @, next Keep the receipt @a year, done Second section @now"
	if strings.Join(got, ", ") != want {
		t.Fatalf("steps:\n got %s\nwant %s", strings.Join(got, ", "), want)
	}
}

func TestMarkingAStepRewritesItsMarkAndNothingElse(t *testing.T) {
	secs := []BriefSection{{Heading: "Plan", BodyMD: planText}, {BodyMD: "```timeline\r\nLater | 2028\r\n```"}}
	out, said, err := markSteps(secs, []StepMark{{Step: "Check the card statement", State: "done"}, {Step: "refund", State: "next"}, {Step: "1", State: "done"}, {Step: "5", State: "NOW"}, {Step: "4", State: "now", Title: "Keep the receipt"}})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer("- [>] Wait", "- [ ] Wait", "\nCheck the card", "\n[x] Check the card", "  * Keep the receipt", "  * [>] Keep the receipt").Replace(planText)
	if out[0].BodyMD != want {
		t.Errorf("the first section:\n got %q\nwant %q", out[0].BodyMD, want)
	}
	if out[1].BodyMD != "```timeline\r\n[>] Later | 2028\r\n```" {
		t.Errorf("a line keeps its ending: %q", out[1].BodyMD)
	}
	if secs[0].BodyMD != planText || out[0].Heading != "Plan" {
		t.Errorf("what was handed in is left as it was")
	}
	// A step that already stands there is not a change.
	if strings.Join(said, " / ") != "Check the card statement: done / Wait for the refund: next / Later: now / Keep the receipt: now" {
		t.Errorf("what changed: %v", said)
	}
	for _, c := range []struct {
		mark StepMark
		want string
	}{
		{StepMark{Step: "9", State: "done"}, "no step 9"},
		{StepMark{Step: "the", State: "done"}, "more than one step"},
		{StepMark{Step: "Pay the bill", State: "done"}, `no step "Pay the bill"`},
		{StepMark{Step: "", State: "done"}, "say which step"},
		{StepMark{Step: "1", State: "finished"}, "done, now or next"},
		{StepMark{Step: "not a step", State: "done"}, "no step"},
		{StepMark{Step: "2", State: "done", Title: "Send the return"}, "the brief has changed"},
	} {
		if _, _, err := markSteps(secs, []StepMark{c.mark}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: want %q, got %v", c.mark, c.want, err)
		}
	}
	if _, _, err := markSteps([]BriefSection{{BodyMD: "no timeline"}}, []StepMark{{Step: "1", State: "done"}}); err == nil || !strings.Contains(err.Error(), "has no timeline") {
		t.Errorf("a brief without a timeline: %v", err)
	}
}

// Over HTTP, over MCP and from the command line it is one change: the mark,
// no version kept for it, the rest of the brief untouched.
func TestAStepIsMovedAlongLikeATick(t *testing.T) {
	s := newHub(t)
	tok := s.token("muse", "briefs:write")
	out, failed := s.call(tok, "create_brief", map[string]any{"title": "Return the kettle", "sections": []map[string]any{{"heading": "How it goes", "body_md": planText}},
		"checklist": []map[string]any{{"text": "Pack it"}}})
	id, _ := at(out, "brief", "id").(string)
	if failed || id == "" {
		t.Fatalf("create_brief: %v", out)
	}
	version := at(out, "brief", "version")

	out, failed = s.call(tok, "update_brief", map[string]any{"brief_id": id, "mark_steps": []map[string]any{{"step": "Wait for the refund", "state": "done"}, {"step": "3", "state": "now"}}})
	body, _ := at(out, "brief", "sections", 0, "body_md").(string)
	if failed || !strings.Contains(body, "- [x] Wait for the refund | since 12/05") || !strings.Contains(body, "\n[>] Check the card statement\n") || !strings.Contains(body, "[ ] not a step | in plain code") {
		t.Fatalf("update_brief mark_steps: %v", out)
	}
	if at(out, "brief", "version") == version || at(out, "brief", "checklist", 0, "text") != "Pack it" {
		t.Errorf("the brief moved on and kept the rest: %v", out)
	}
	if n := keptVersions(id); n != 0 {
		t.Errorf("a step moved along keeps no version, like a tick: %d kept", n)
	}
	// The same again changes nothing, and a wrong name is told with the list.
	again, _ := s.call(tok, "update_brief", map[string]any{"brief_id": id, "mark_steps": []map[string]any{{"step": "3", "state": "now"}}})
	if at(again, "brief", "version") != at(out, "brief", "version") {
		t.Errorf("marking a step what it is changes nothing: %v", at(again, "brief", "version"))
	}
	if out, failed := s.call(tok, "update_brief", map[string]any{"brief_id": id, "mark_steps": []map[string]any{{"step": "Pay", "state": "done"}}}); !failed ||
		!strings.Contains(out["text"].(string), "the steps are:") || !strings.Contains(out["text"].(string), "3. Check the card statement (now)") {
		t.Errorf("a step that is not there: %v", out)
	}
	// With the text rewritten in the same call, the marks go onto the new text; that is a version.
	out, failed = s.call(tok, "update_brief", map[string]any{"brief_id": id, "sections": []map[string]any{{"body_md": "```timeline\nFirst\nSecond\n```"}}, "mark_steps": []map[string]any{{"step": "First", "state": "done"}}})
	if body, _ := at(out, "brief", "sections", 0, "body_md").(string); failed || body != "```timeline\n[x] First\nSecond\n```" || keptVersions(id) != 1 {
		t.Errorf("text and marks in one change: %v (%d versions)", out, keptVersions(id))
	}

	// The page's way: the number, with the title it saw there.
	rec := s.page("PATCH", "/api/briefs/"+id, map[string]any{"mark_steps": []map[string]any{{"step": "2", "title": "Second", "state": "now"}}})
	if got := decode(t, rec); rec.Code != 200 || at(got, "brief", "sections", 0, "body_md") != "```timeline\n[x] First\n[>] Second\n```" {
		t.Errorf("the page marks a step: %d %v", rec.Code, got)
	}
	if rec := s.page("PATCH", "/api/briefs/"+id, map[string]any{"mark_steps": []map[string]any{{"step": "2", "title": "Another", "state": "done"}}}); rec.Code != 409 {
		t.Errorf("a step that is no longer the one the page showed: %d %s", rec.Code, rec.Body)
	}
	// A reader cannot.
	reader := s.token("reader", "briefs:read")
	if rec := s.agent(reader, "PATCH", "/api/briefs/"+id, map[string]any{"mark_steps": []map[string]any{{"step": "2", "state": "done"}}}, "Content-Type", "application/json"); rec.Code != 403 {
		t.Errorf("a token that only reads marks nothing: %d", rec.Code)
	}
	// create_brief does not take it: there is nothing to move along yet.
	if out, failed := s.call(tok, "create_brief", map[string]any{"title": "x", "sections": []map[string]any{{"body_md": "y"}}, "mark_steps": []map[string]any{}}); !failed || !strings.Contains(out["text"].(string), `no argument "mark_steps"`) {
		t.Errorf("create_brief with mark_steps: %v", out)
	}

	// The command line.
	if _, out, err := here(t, "brief", "step", id, "Second", "done"); err != nil || !strings.Contains(out, " 2. [x] Second") || !strings.Contains(out, " 1. [x] First") {
		t.Errorf("daybook brief step: %v %q", err, out)
	}
	if _, _, err := here(t, "brief", "step", id, "Second", "maybe"); err == nil || !strings.Contains(err.Error(), "done, now or next") {
		t.Errorf("daybook brief step with a state that is none: %v", err)
	}
}
