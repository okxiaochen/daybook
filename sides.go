package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// Work and life. A brief and a board can be marked as belonging to one side
// of the user's life. The mark does two things: the page filters by it, and
// a token or a guest link can be held to one side. Whoever is held to a side
// sees the briefs and boards marked with it and nothing else of the hub:
// what has no mark is not theirs to see, and neither are the parts that
// carry no mark at all (the days, state, the numbers and their sources).
// The journal is always life and the work reports are always work; neither
// is reached by a caller held to a side.
const (
	areaWork = "work"
	areaLife = "life"
)

func cleanArea(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "":
		return "", nil
	case areaWork, "工作":
		return areaWork, nil
	case areaLife, "生活", "personal":
		return areaLife, nil
	}
	return "", usageErr("", "an area is work or life, not %q.", s)
}

// sidedRoutes are the routes a caller held to one side reaches at all. Each
// of them filters by the side, here or in its handler.
var sidedRoutes = map[string]bool{
	"GET /api/me": true, "POST /api/signout": true, "POST /mcp": true,
	"GET /api/briefs": true, "POST /api/briefs": true, "GET /api/briefs/{id}": true, "PATCH /api/briefs/{id}": true, "GET /api/briefs/{id}/files.zip": true,
	"POST /api/briefs/{id}/check": true, "POST /api/briefs/{id}/attachments": true,
	"POST /api/attachments": true, "GET /api/attachments/{id}": true,
	"GET /api/boards": true, "GET /api/boards/{id}": true, "GET /api/widgets/{id}/view": true,
	"GET /widget-frame/{id}": true,
	// The topics of the briefs of that side; the journal's are left out.
	"GET /api/tags": true, "GET /api/tags/{tag}": true,
}

// sidedTools are the tools such a token is shown and may call.
var sidedTools = map[string]bool{
	"create_brief": true, "update_brief": true, "complete_checklist_item": true, "archive_brief": true,
	"list_briefs": true, "get_brief": true, "get_brief_photo": true, "upload_attachment": true, "search_entries": true,
	"list_boards": true, "get_board": true,
	"list_tags": true, "get_tag": true,
}

func otherSide(area string) error {
	return &CLIError{Msg: fmt.Sprintf("this access is limited to what is marked %s: briefs and boards of that side, and nothing else.", area),
		Hint: "the user can make a token or a link without that limit", Code: exitFailure, HTTP: http.StatusForbidden}
}

// briefOnSide says a brief is not there when it is of the other side, or of
// none: to such a caller it does not exist.
func briefOnSide(id, area string) error {
	if area == "" {
		return nil
	}
	b, err := readBrief(id)
	if err != nil {
		return err
	}
	if b.Area != area {
		return &CLIError{Msg: fmt.Sprintf("there is no brief %q.", id), Hint: "list them with list_briefs", Code: exitFailure, HTTP: http.StatusNotFound}
	}
	return nil
}

func boardOnSide(id, area string) error {
	if area == "" {
		return nil
	}
	if b, ok := loadBoards().board(id); ok && b.Area == area {
		return nil
	}
	return &CLIError{Msg: fmt.Sprintf("there is no board %q.", id), Hint: "list them with list_boards", Code: exitFailure, HTTP: http.StatusNotFound}
}

// widgetOnSide reports whether a widget sits on a board of that side.
func widgetOnSide(id, area string) bool {
	for _, b := range loadBoards().Boards {
		if b.Area != area {
			continue
		}
		for _, p := range b.Widgets {
			if p.Widget == id {
				return true
			}
		}
	}
	return false
}

// fileOnSide reports whether a file is shown by a brief of that side.
func fileOnSide(id, area string) bool {
	for _, b := range listBriefs("all") {
		if b.Area != area {
			continue
		}
		for _, a := range b.Attachments {
			if a.ID == id {
				return true
			}
		}
	}
	return false
}

// sidedGate is asked before a request of a caller held to one side reaches
// its handler. Everything not listed is refused; what names one brief, board,
// widget or file is checked to be of that side.
func sidedGate(pattern string, r *http.Request, area string) error {
	if !sidedRoutes[pattern] {
		return otherSide(area)
	}
	part := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // api, briefs, <id>, …
	if pattern == "GET /widget-frame/{id}" {
		if len(part) != 2 || !widgetOnSide(part[1], area) {
			return otherSide(area)
		}
		return nil
	}
	if len(part) < 3 {
		return nil
	}
	switch part[1] {
	case "briefs":
		if err := briefOnSide(part[2], area); err != nil {
			return err
		}
		// What it read had the ids of the other side replaced (brieflinks.go).
		if pattern == "PATCH /api/briefs/{id}" || pattern == "POST /api/briefs/{id}/check" {
			return unveilBody(r, part[2])
		}
	case "boards":
		return boardOnSide(part[2], area)
	case "widgets":
		if !widgetOnSide(part[2], area) {
			return otherSide(area)
		}
	case "attachments":
		if !fileOnSide(part[2], area) {
			return &CLIError{Msg: "there is no such file.", Code: exitFailure, HTTP: http.StatusNotFound}
		}
	}
	return nil
}

// sideOf is the side the request's caller is held to, if any.
func sideOf(r *http.Request) string {
	t, _ := tokenOf(r)
	return t.Area
}

// sidedCall is the same gate for a tool call: the tool has to be listed, and
// a brief or board it names has to be of the token's side. A brief it files
// is of that side; the mark is not its to change.
func sidedCall(tool string, raw json.RawMessage, area string) (json.RawMessage, error) {
	if !sidedTools[tool] {
		return raw, otherSide(area)
	}
	args := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &args) != nil {
		return raw, nil // the tool says what is wrong with it
	}
	if id, ok := args["brief_id"].(string); ok && id != "" {
		if err := briefOnSide(id, area); err != nil {
			return raw, err
		}
		// What it read had the ids of the other side replaced (brieflinks.go).
		args = map[string]any{}
		if err := json.Unmarshal(unveil(raw, id), &args); err != nil {
			return raw, err
		}
	}
	id, _ := args["board_id"].(string)
	if id != "" || tool == "get_board" {
		if err := boardOnSide(id, area); err != nil {
			return raw, err
		}
	}
	switch tool {
	case "create_brief":
		args["area"] = area
	case "update_brief":
		delete(args, "area")
	}
	return json.Marshal(args)
}
