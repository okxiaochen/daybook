package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// A timeline is a block in a brief's text: steps in the order they come,
// one to a line, "what | when | note", with a mark in front that says where
// the step stands.
//
//	```timeline
//	[x] Send the return | 12/03 | label in the files
//	[>] Wait for the refund | since 12/05
//	[ ] Check the card statement
//	```
//
// The page draws it (web/index.html, timelineHTML). What is here moves a
// step along: the mark in front of one line is rewritten and nothing else,
// so that a tap on the page, a command or an agent can say "this one is
// done" without resending the text. The lines are read the way the page
// reads them; a change here has to be made there as well.

const (
	stepDone = "done" // [x]
	stepNow  = "now"  // [>] under way
	stepNext = "next" // [ ] or no mark: still to come
)

// StepMark names one step of a brief's timelines and the state to give it.
type StepMark struct {
	// Step is the step's title, or its number over the whole brief: 1 is
	// the first step of the first timeline.
	Step  string `json:"step"`
	State string `json:"state"`
	// Title, with a number, is the title the caller saw at that number. The
	// page sends it, so that a brief which changed under it is not marked
	// at the wrong step.
	Title string `json:"title,omitempty"`
}

type timelineStep struct {
	Section, Line int
	What, When    string
	State         string
}

// stepLineRe takes a step's line apart: what stands before the mark (the
// indent, a list bullet), the mark if there is one, and the rest.
var stepLineRe = regexp.MustCompile(`^(\s*(?:[-*]\s+)?)(?:\[([ xX>])\]\s*)?(.*)$`)

// timelineSteps lists the steps of every timeline in the sections, in the
// order the page shows them.
func timelineSteps(sections []BriefSection) []timelineStep {
	var out []timelineStep
	for si, s := range sections {
		lines := strings.Split(s.BodyMD, "\n")
		for i := 0; i < len(lines); i++ {
			m := fenceOpenRe.FindStringSubmatch(strings.TrimRight(lines[i], " \t\r"))
			if m == nil {
				continue
			}
			isTimeline := strings.EqualFold(m[1], "timeline")
			for i++; i < len(lines) && !fenceCloseRe.MatchString(lines[i]); i++ {
				if !isTimeline || strings.TrimSpace(lines[i]) == "" {
					continue
				}
				p := stepLineRe.FindStringSubmatch(strings.TrimRight(lines[i], "\r"))
				cells := strings.Split(p[3], "|")
				step := timelineStep{Section: si, Line: i, What: strings.TrimSpace(cells[0]), State: stepNext}
				if len(cells) > 1 {
					step.When = strings.TrimSpace(cells[1])
				}
				if step.What == "" && step.When == "" && strings.TrimSpace(strings.Join(cells[min(2, len(cells)):], "|")) == "" {
					continue // nothing on the line: the page draws no step for it
				}
				switch p[2] {
				case "x", "X":
					step.State = stepDone
				case ">":
					step.State = stepNow
				}
				out = append(out, step)
			}
		}
	}
	return out
}

// findStep says which step a name means: a number, a title, or a part of a
// title that only one step has.
func findStep(steps []timelineStep, name string) (int, error) {
	listed := func() string {
		var lines []string
		for i, s := range steps {
			lines = append(lines, fmt.Sprintf("%d. %s (%s)", i+1, cut(s.What, 60), s.State))
		}
		return "the steps are:\n" + strings.Join(lines, "\n")
	}
	name = strings.TrimSpace(name)
	if len(steps) == 0 {
		return 0, fail("a timeline is a block that opens with ```timeline, one line per step as \"what | when | note\"", "the brief has no timeline.")
	}
	if name == "" {
		return 0, usageErr(listed(), "say which step: its title, or its number.")
	}
	if n, err := strconv.Atoi(name); err == nil {
		if n < 1 || n > len(steps) {
			return 0, fail(listed(), "the brief has no step %d.", n)
		}
		return n - 1, nil
	}
	var exact, part []int
	low := strings.ToLower(name)
	for i, s := range steps {
		if s.What == name {
			exact = append(exact, i)
		}
		if strings.Contains(strings.ToLower(s.What), low) {
			part = append(part, i)
		}
	}
	switch {
	case len(exact) == 1:
		return exact[0], nil
	case len(exact) == 0 && len(part) == 1:
		return part[0], nil
	case len(exact) > 1 || len(part) > 1:
		return 0, fail(listed(), "more than one step is called %q: name it by its number.", cut(name, 60))
	}
	return 0, fail(listed(), "the brief has no step %q.", cut(name, 60))
}

// markSteps gives steps their states and returns the sections with those
// lines rewritten, and a word on each step that changed. The sections
// handed in are left as they were.
func markSteps(sections []BriefSection, marks []StepMark) ([]BriefSection, []string, error) {
	if len(marks) > 100 {
		return nil, nil, usageErr("", "at most 100 steps are marked at once.")
	}
	out := append([]BriefSection{}, sections...)
	steps := timelineSteps(out)
	var said []string
	for _, m := range marks {
		state := strings.ToLower(strings.TrimSpace(m.State))
		mark, ok := map[string]string{stepDone: "[x] ", stepNow: "[>] ", stepNext: "[ ] "}[state]
		if !ok {
			return nil, nil, usageErr("done: it is finished. now: it is under way. next: it is still to come.", "a step is marked done, now or next, not %q.", cut(m.State, 40))
		}
		at, err := findStep(steps, m.Step)
		if err != nil {
			return nil, nil, err
		}
		step := &steps[at]
		if m.Title != "" && strings.TrimSpace(m.Title) != step.What {
			return nil, nil, &CLIError{Msg: fmt.Sprintf("step %s is %q now, not %q: the brief has changed.", strings.TrimSpace(m.Step), cut(step.What, 60), cut(m.Title, 60)),
				Hint: "read the brief again", Code: exitFailure, HTTP: 409}
		}
		if step.State == state {
			continue
		}
		lines := strings.Split(out[step.Section].BodyMD, "\n")
		end := ""
		if strings.HasSuffix(lines[step.Line], "\r") {
			end = "\r"
		}
		p := stepLineRe.FindStringSubmatch(strings.TrimSuffix(lines[step.Line], "\r"))
		lines[step.Line] = p[1] + mark + p[3] + end
		out[step.Section].BodyMD = strings.Join(lines, "\n")
		step.State = state
		said = append(said, fmt.Sprintf("%s: %s", cut(step.What, 60), state))
	}
	return out, said, nil
}

// stepsSaid is the brief's timelines in a few lines, for a terminal.
func stepsSaid(b Brief) string {
	var lines []string
	for i, s := range timelineSteps(b.Sections) {
		mark := map[string]string{stepDone: "[x]", stepNow: "[>]", stepNext: "[ ]"}[s.State]
		line := fmt.Sprintf("%2d. %s %s", i+1, mark, s.What)
		if s.When != "" {
			line += "  (" + s.When + ")"
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}
