package main

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Kinds sort briefs by what they are: records, plans, trips, errands, or
// whatever a user's own briefs turn out to be. The list is the user's.
// Nothing in Daybook names a kind, and no token can add, rename or remove
// one: an agent picks from the list or leaves the brief unsorted. That is
// the difference from tags, which anybody may make up, and which for that
// reason cannot hold a list together.
//
// A brief has at most one kind, kept on it by name. Renaming a kind rewrites
// the briefs that carry it; removing one leaves them unsorted.

// BriefKind is one kind of brief.
type BriefKind struct {
	Name string `json:"name"`
	// Keep is for a kind whose briefs are not done one day: records, goals,
	// trips to look back on. Its briefs are long-lived (Brief.Standing
	// follows it) and the finished ones stay in the list. Without it a
	// brief of the kind is in progress until it is finished, and then steps
	// out of the way.
	Keep bool `json:"keep"`
}

// KindInfo is a kind as lists send it, with how many briefs it holds. The
// archived ones are not counted.
type KindInfo struct {
	BriefKind
	Active int `json:"active"`
	Done   int `json:"done"`
}

// KindChange is one line of the list as the user saved it. Was is the name
// the kind had, when it is one that exists.
type KindChange struct {
	Name string `json:"name"`
	Keep bool   `json:"keep"`
	Was  string `json:"was,omitempty"`
}

const (
	maxKinds    = 24
	maxKindName = 24
)

func kindsPath() string { return filepath.Join(homeDir(), "brief-kinds.json") }

func loadKinds() []BriefKind {
	var f struct {
		Kinds []BriefKind `json:"kinds"`
	}
	readJSONFile(kindsPath(), &f)
	return f.Kinds
}

func kindKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func findKind(kinds []BriefKind, name string) (BriefKind, bool) {
	key := kindKey(name)
	if key == "" {
		return BriefKind{}, false
	}
	for _, k := range kinds {
		if kindKey(k.Name) == key {
			return k, true
		}
	}
	return BriefKind{}, false
}

func kindNames(kinds []BriefKind) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = k.Name
	}
	return strings.Join(names, ", ")
}

// cleanKind is the kind a brief is given, spelled as the list spells it. One
// that is not on the list is refused with the list, so that whoever asked
// picks again: a list anybody could add to would end as tags did.
func cleanKind(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", nil
	}
	kinds := loadKinds()
	if k, ok := findKind(kinds, name); ok {
		return k.Name, nil
	}
	if len(kinds) == 0 {
		return "", usageErr("leave kind out. Kinds are the user's to set up: on the page of all briefs, or with `daybook kind add` on the hub",
			"no kinds are set up, so a brief cannot be of kind %q.", name)
	}
	return "", usageErr("use one of these, or leave kind out and tell the user that none fits: a new kind is theirs to add",
		"there is no kind %q. The kinds are: %s.", name, kindNames(kinds))
}

func cleanKindName(s string) (string, error) {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "", usageErr("", "a kind needs a name.")
	}
	if utf8.RuneCountInString(s) > maxKindName {
		return "", usageErr("", "a kind's name is at most %d characters: %q is longer.", maxKindName, s)
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == ',' || r == '，' {
			return "", usageErr("", "a kind's name cannot hold a comma or a line break: %q.", s)
		}
	}
	return s, nil
}

// saveKinds replaces the list with the one given, in its order. A line with
// Was is a kind that exists, renamed or not; a line without is new, unless
// it has the name of a kind no other line claims. A kind no line claims is
// removed, and its briefs are left unsorted.
func saveKinds(list []KindChange) ([]BriefKind, error) {
	release, err := lockFile("hub.lock")
	if err != nil {
		return nil, err
	}
	defer release()
	if len(list) > maxKinds {
		return nil, usageErr("", "%d kinds at most: this list has %d.", maxKinds, len(list))
	}
	old := loadKinds()
	kinds := make([]BriefKind, len(list))
	named := map[string]bool{}
	for i, c := range list {
		name, err := cleanKindName(c.Name)
		if err != nil {
			return nil, err
		}
		if named[kindKey(name)] {
			return nil, usageErr("", "two kinds are named %q.", name)
		}
		named[kindKey(name)] = true
		kinds[i] = BriefKind{Name: name, Keep: c.Keep}
	}
	// Which new line each existing kind lives on in.
	into := map[string]string{}
	for i, c := range list {
		if strings.TrimSpace(c.Was) == "" {
			continue
		}
		o, ok := findKind(old, c.Was)
		if !ok {
			return nil, usageErr("", "there is no kind %q to change.", c.Was)
		}
		if _, twice := into[kindKey(o.Name)]; twice {
			return nil, usageErr("", "the kind %q is in the list twice.", o.Name)
		}
		into[kindKey(o.Name)] = kinds[i].Name
	}
	for i, c := range list {
		if strings.TrimSpace(c.Was) != "" {
			continue
		}
		if o, ok := findKind(old, kinds[i].Name); ok {
			if _, claimed := into[kindKey(o.Name)]; !claimed {
				into[kindKey(o.Name)] = kinds[i].Name
			}
		}
	}
	// What the briefs have to be told: a new name, or none.
	moves := map[string]string{}
	for _, o := range old {
		to, lives := into[kindKey(o.Name)]
		if !lives || to != o.Name {
			moves[kindKey(o.Name)] = to
		}
	}
	if err := writeJSON(kindsPath(), map[string]any{"kinds": kinds}); err != nil {
		return nil, err
	}
	if len(moves) > 0 {
		for _, dir := range []string{briefsDir(), trashDir()} {
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				path := filepath.Join(dir, e.Name(), "brief.json")
				var b Brief
				if !readJSONFile(path, &b) || b.Kind == "" {
					continue
				}
				to, moved := moves[kindKey(b.Kind)]
				if !moved {
					continue
				}
				b.Kind = to
				if err := writeJSON(path, b); err != nil {
					return nil, err
				}
			}
		}
	}
	return kinds, nil
}

// changeKinds reads the list, lets f change it, and saves it: for the
// commands, which change one kind at a time.
func changeKinds(f func([]KindChange) ([]KindChange, error)) ([]BriefKind, error) {
	var list []KindChange
	for _, k := range loadKinds() {
		list = append(list, KindChange{Name: k.Name, Keep: k.Keep, Was: k.Name})
	}
	list, err := f(list)
	if err != nil {
		return nil, err
	}
	return saveKinds(list)
}

// kindInfos counts the briefs of each kind, for a caller held to one side
// when side is given. loose is the count of the ones with no kind.
func kindInfos(side string) (infos []KindInfo, loose KindInfo) {
	kinds := loadKinds()
	infos = make([]KindInfo, len(kinds))
	at := map[string]int{}
	for i, k := range kinds {
		infos[i].BriefKind, at[k.Name] = k, i
	}
	for _, b := range listBriefs("all") {
		if side != "" && b.Area != side || b.Status == briefArchived {
			continue
		}
		k := &loose
		if i, ok := at[b.Kind]; ok && b.Kind != "" {
			k = &infos[i]
		}
		if b.Status == briefActive {
			k.Active++
		} else {
			k.Done++
		}
	}
	return infos, loose
}

func kindLines(infos []KindInfo, loose KindInfo) string {
	var s strings.Builder
	for i, k := range infos {
		way := "finished ones step aside"
		if k.Keep {
			way = "kept"
		}
		fmt.Fprintf(&s, "%d  %s  (%s)  %d in progress, %d finished\n", i+1, k.Name, way, k.Active, k.Done)
	}
	if len(infos) == 0 {
		s.WriteString("No kinds yet. `daybook kind add <name>` makes one; `--keep` for a kind whose briefs are never done, such as records.\n")
	}
	if loose.Active+loose.Done > 0 {
		fmt.Fprintf(&s, "unsorted: %d in progress, %d finished\n", loose.Active, loose.Done)
	}
	return s.String()
}

func kindRoutes(mux *hubMux) {
	// The list is the user's to change: no token reaches this, whatever its
	// scopes. Reading it is part of listing briefs (GET /api/briefs).
	mux.HandleFunc("PUT /api/brief-kinds", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Kinds []KindChange `json:"kinds"`
		}
		if err := readBody(r, &body); err != nil {
			sendErr(w, err)
			return
		}
		if _, err := saveKinds(body.Kinds); err != nil {
			sendErr(w, err)
			return
		}
		infos, loose := kindInfos("")
		sendJSON(w, 200, map[string]any{"ok": true, "kinds": infos, "unsorted": loose})
	})
}

// kindsOnHub is the list as the hub this machine joined has it, or the list
// here on a hub.
func kindsOnHub() ([]KindInfo, KindInfo, error) {
	cfg := loadConfig()
	if !cfg.joined() {
		infos, loose := kindInfos("")
		return infos, loose, nil
	}
	var out struct {
		Kinds    []KindInfo `json:"kinds"`
		Unsorted KindInfo   `json:"unsorted"`
	}
	err := hubCall(cfg, "GET", "/api/briefs", nil, &out, time.Minute)
	return out.Kinds, out.Unsorted, err
}

// kindIsTheHubs refuses, on a machine that joined a hub, what only the user
// does there.
func kindIsTheHubs() error {
	if cfg := loadConfig(); cfg.joined() {
		return fail("open the hub's page of briefs, and Kinds there: "+strings.TrimRight(cfg.HubURL, "/")+"/inbox", "the kinds are set up on the hub, by the user.")
	}
	return nil
}

func kindCommands() []*Cmd {
	nameArg := Arg{Name: "name", Summary: "The kind's name, as `kind list` prints it."}
	said := func(kinds []BriefKind) (any, string, error) {
		infos, loose := kindInfos("")
		return map[string]any{"ok": true, "kinds": infos, "unsorted": loose}, kindLines(infos, loose), nil
	}
	one := func(list []KindChange, name string) (int, error) {
		for i, k := range list {
			if kindKey(k.Name) == kindKey(name) {
				return i, nil
			}
		}
		return 0, usageErr("`daybook kind list` prints them", "there is no kind %q.", name)
	}
	return []*Cmd{
		{
			Path:    []string{"kind", "list"},
			Summary: "List the kinds briefs are sorted into, in the user's order, with how many briefs each holds.",
			Discussion: "A brief has one kind or none. The list is the user's: a brief is put into one of these (`daybook brief kind <id> <name>`, `--kind` of `brief add`), " +
				"never into one that is not here. A kind marked kept holds what is never done (records, goals, trips to look back on): its briefs are long-lived and the finished ones stay listed. " +
				"In any other kind a brief is in progress until it is finished, and then steps aside. On a collector it is asked of the hub.",
			Run: func(c *Ctx) (any, string, error) {
				infos, loose, err := kindsOnHub()
				if err != nil {
					return nil, "", err
				}
				if infos == nil {
					infos = []KindInfo{}
				}
				return map[string]any{"kinds": infos, "unsorted": loose}, kindLines(infos, loose), nil
			},
		},
		{
			Path:     []string{"kind", "add"},
			Summary:  "Add a kind of brief. Yours to do, on the hub.",
			Args:     []Arg{{Name: "name", Summary: "What to call it: Records, Trips, Errands."}},
			Opts:     []Opt{{Name: "keep", Summary: "Its briefs are never done: long-lived, and the finished ones stay listed."}},
			Examples: []string{"daybook kind add Records --keep", "daybook kind add Errands"},
			Run: func(c *Ctx) (any, string, error) {
				if err := kindIsTheHubs(); err != nil {
					return nil, "", err
				}
				kinds, err := changeKinds(func(list []KindChange) ([]KindChange, error) {
					if _, err := one(list, c.Arg(0)); err == nil {
						return nil, usageErr("", "there is a kind %q already.", c.Arg(0))
					}
					return append(list, KindChange{Name: c.Arg(0), Keep: c.Has("keep")}), nil
				})
				if err != nil {
					return nil, "", err
				}
				return said(kinds)
			},
		},
		{
			Path:    []string{"kind", "rename"},
			Summary: "Give a kind another name. Its briefs follow.",
			Args:    []Arg{nameArg, {Name: "new", Summary: "The new name."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := kindIsTheHubs(); err != nil {
					return nil, "", err
				}
				kinds, err := changeKinds(func(list []KindChange) ([]KindChange, error) {
					i, err := one(list, c.Arg(0))
					if err != nil {
						return nil, err
					}
					list[i].Name = c.Arg(1)
					return list, nil
				})
				if err != nil {
					return nil, "", err
				}
				return said(kinds)
			},
		},
		{
			Path:    []string{"kind", "keep"},
			Summary: "Say whether a kind's briefs are kept for the long run.",
			Discussion: "Kept: the briefs are long-lived, come to the home page only when something in them is due, and the finished ones stay listed. " +
				"Not kept (--off): a brief is in progress, and on the home page, until it is finished, and then steps aside.",
			Args: []Arg{nameArg},
			Opts: []Opt{{Name: "off", Summary: "Not kept: its briefs are finished one day."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := kindIsTheHubs(); err != nil {
					return nil, "", err
				}
				kinds, err := changeKinds(func(list []KindChange) ([]KindChange, error) {
					i, err := one(list, c.Arg(0))
					if err != nil {
						return nil, err
					}
					list[i].Keep = !c.Has("off")
					return list, nil
				})
				if err != nil {
					return nil, "", err
				}
				return said(kinds)
			},
		},
		{
			Path:     []string{"kind", "move"},
			Summary:  "Put a kind at another place in the list: 1 is the first.",
			Args:     []Arg{nameArg, {Name: "place", Summary: "Where it goes, counted from 1."}},
			Examples: []string{"daybook kind move Trips 1"},
			Run: func(c *Ctx) (any, string, error) {
				if err := kindIsTheHubs(); err != nil {
					return nil, "", err
				}
				kinds, err := changeKinds(func(list []KindChange) ([]KindChange, error) {
					i, err := one(list, c.Arg(0))
					if err != nil {
						return nil, err
					}
					to, err := strconv.Atoi(c.Arg(1))
					if err != nil || to < 1 || to > len(list) {
						return nil, usageErr("", "the place is a number from 1 to %d, not %q.", len(list), c.Arg(1))
					}
					k := list[i]
					list = append(list[:i], list[i+1:]...)
					list = append(list[:to-1], append([]KindChange{k}, list[to-1:]...)...)
					return list, nil
				})
				if err != nil {
					return nil, "", err
				}
				return said(kinds)
			},
		},
		{
			Path:    []string{"kind", "rm"},
			Summary: "Remove a kind. Its briefs stay, unsorted.",
			Args:    []Arg{nameArg},
			Run: func(c *Ctx) (any, string, error) {
				if err := kindIsTheHubs(); err != nil {
					return nil, "", err
				}
				kinds, err := changeKinds(func(list []KindChange) ([]KindChange, error) {
					i, err := one(list, c.Arg(0))
					if err != nil {
						return nil, err
					}
					return append(list[:i], list[i+1:]...), nil
				})
				if err != nil {
					return nil, "", err
				}
				return said(kinds)
			},
		},
	}
}
