package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Themes restyle the web page. A theme is CSS loaded after the built-in
// styles; most only set the colour variables. A few come built in, and the
// user's own — usually made by an agent — live in ~/.daybook/themes/<id>.css.
// The setting `theme` names the one in use; light or dark is `appearance`.
//
// A theme may bring a scene: HTML of its own, drawn behind the page, in
// <id>.scene.html beside the stylesheet. A stylesheet can only restyle what
// the page has; a scene has elements of its own to draw and move. It is shown
// in a frame that runs no script, loads nothing and cannot reach the page.

type Theme struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	NameZh  string `json:"nameZh,omitempty"`
	Builtin bool   `json:"builtin"`
	CSS     string `json:"-"`
	Scene   bool   `json:"scene,omitempty"`
	// Colours for the swatch in the theme list, in each mode.
	Light Swatch `json:"light"`
	Dark  Swatch `json:"dark"`
}

type Swatch struct {
	Bg     string `json:"bg"`
	Accent string `json:"accent"`
}

const defaultTheme = "forest"

type palette struct{ bg, panel, line, text, dim, accent, soft string }

func paletteCSS(light, dark palette) string {
	block := func(sel string, p palette) string {
		return fmt.Sprintf("%s { --bg: %s; --panel: %s; --line: %s; --text: %s; --dim: %s; --accent: %s; --accent-soft: %s; }\n",
			sel, p.bg, p.panel, p.line, p.text, p.dim, p.accent, p.soft)
	}
	return block(":root", light) + block(":root[data-dark]", dark)
}

var builtinThemes = func() []Theme {
	mk := func(id, name, zh string, light, dark palette) Theme {
		return Theme{ID: id, Name: name, NameZh: zh, Builtin: true, CSS: paletteCSS(light, dark)}
	}
	return []Theme{
		// The built-in look: no CSS, the page's own variables.
		{ID: "forest", Name: "Forest", NameZh: "森林", Builtin: true},
		mk("teal", "Teal", "青",
			palette{"#f8fbfb", "#eef4f4", "#d9e5e5", "#1f2626", "#6b7a7a", "#0f766e", "#d5efec"},
			palette{"#151b1b", "#1c2423", "#2c3837", "#e3ecea", "#8fa19f", "#5ccfc0", "#1d3533"}),
		mk("ocean", "Ocean", "海蓝",
			palette{"#f8fafc", "#eff3f8", "#dbe3ee", "#1e2530", "#6a7586", "#2563eb", "#dde8fd"},
			palette{"#141922", "#1b212c", "#2b3442", "#e2e8f0", "#8b97a8", "#7aa7ff", "#1e2a44"}),
		mk("violet", "Violet", "紫",
			palette{"#faf9fc", "#f2f0f8", "#e2ddee", "#25212e", "#756e84", "#6d4bc4", "#ebe4fa"},
			palette{"#18161d", "#201d27", "#332e3d", "#e8e4f0", "#9a92a8", "#b39cf5", "#2c2541"}),
		mk("ember", "Ember", "暖橙",
			palette{"#fffaf3", "#fbf0e3", "#ecdcc8", "#33261c", "#82705f", "#b4532a", "#f7e3d3"},
			palette{"#1d1712", "#261e17", "#3d3027", "#f1e6da", "#b09d8b", "#e8925f", "#3d2a1f"}),
		mk("rose", "Rose", "玫瑰",
			palette{"#fdf9fa", "#f8eff1", "#ecdadf", "#2e2226", "#826c73", "#be3462", "#f9e0e8"},
			palette{"#1c1517", "#251c1f", "#3a2c31", "#f0e4e8", "#a8939a", "#f08aab", "#3c2129"}),
		mk("graphite", "Graphite", "石墨",
			palette{"#fafafa", "#f2f2f2", "#e0e0e0", "#1f1f1f", "#737373", "#404040", "#e6e6e6"},
			palette{"#161616", "#1e1e1e", "#303030", "#e6e6e6", "#8f8f8f", "#d4d4d4", "#2e2e2e"}),
	}
}()

// The page's own colours, which a theme falls back to for what it leaves out.
var baseLight = Swatch{Bg: "#fbfaf8", Accent: "#2f6f5e"}
var baseDark = Swatch{Bg: "#1b1a18", Accent: "#7fc4ae"}

const themeVariables = `The page is built on these CSS variables, set on :root for light mode and on
:root[data-dark] for dark mode (the page sets data-dark itself, following the
appearance setting). Set both, so the theme works in either mode:

  --bg           page background
  --panel        sidebar and boxes
  --line         borders, dividers, hover backgrounds
  --text         body text
  --dim          secondary text
  --accent       links, project headings, primary buttons (their text is --bg)
  --accent-soft  background of selected and highlighted things
  --warn         problems, the status dot
  --warn-soft    background of problems

Example:

  :root { --bg: #f6fbf7; --panel: #ebf5ee; --line: #d3e6d9; --text: #1d2a22; --dim: #6a7d70; --accent: #2e8b57; --accent-soft: #d9efe1; }
  :root[data-dark] { --bg: #131a16; --panel: #1a231d; --line: #2a372f; --text: #e2ece5; --dim: #8fa396; --accent: #6fd39a; --accent-soft: #1d3526; }

Anything else on the page can be restyled too (fonts, spacing, radius), since
a theme is ordinary CSS loaded last. The page cannot load anything from the
internet, so fonts and images must be installed locally or be data: URLs.`

const themeScene = `A scene is what a theme draws behind the page: an HTML fragment with its own
<style>, SVG and CSS animations, given with --scene. It gets elements of its
own, so it can do what a stylesheet alone cannot: several things that each move
by themselves. It fills the window beside the sidebar, and its media queries
see that width. It is only looked at: no script runs in it, clicks pass through
it, it loads nothing (images are data: URLs) and it cannot reach the page. The
text of the page lies on it, so keep the middle calm. <html> has data-dark in
dark mode. Animate transform and opacity, which cost little, and stop under
prefers-reduced-motion.`

func themesDir() string { return filepath.Join(homeDir(), "themes") }

func scenePath(id string) string { return filepath.Join(themesDir(), id+".scene.html") }

// sheet is the stylesheet as the page gets it: with a scene, it also says
// that there is one to show.
func (t Theme) sheet() string {
	if !t.Scene {
		return t.CSS
	}
	return t.CSS + "\n:root { --scene: 1; }\n"
}

// sceneCSP is all a scene may do: draw. Whatever it holds, it has an origin of
// its own, runs nothing and asks the network for nothing.
const sceneCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'; sandbox"

// serveScene sends the scene of the theme in use, as a page of its own.
func serveScene(w http.ResponseWriter, r *http.Request) {
	t := activeTheme(loadConfig())
	raw, err := os.ReadFile(scenePath(t.ID))
	if !t.Scene || err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", sceneCSP)
	dark := ""
	if r.URL.Query().Get("dark") == "1" {
		dark = " data-dark"
	}
	_, _ = fmt.Fprintf(w, "<!doctype html><html%s><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width\"><style>:root { color-scheme: light; } :root[data-dark] { color-scheme: dark; } html, body { margin: 0; height: 100%%; overflow: hidden; }</style></head><body>%s</body></html>", dark, raw)
}

var sceneScript = regexp.MustCompile(`(?i)<script\b`)

// saveScene gives a theme of the user's its scene.
func saveScene(id, html string) error {
	if _, ok := userTheme(id); !ok {
		return fail("see `daybook theme`", "there is no theme %q of yours.", id)
	}
	if err := checkScene(html); err != nil {
		return err
	}
	return writeFile(scenePath(id), []byte(strings.TrimSpace(html)+"\n"))
}

func checkScene(html string) error {
	switch {
	case strings.TrimSpace(html) == "":
		return usageErr("", "the scene is empty.")
	case len(html) > 1<<20:
		return usageErr("", "the scene is over 1 MB.")
	case sceneScript.MatchString(html):
		return usageErr("move things with CSS animations", "a scene runs no script.")
	}
	return nil
}

var (
	themeID   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	themeName = regexp.MustCompile(`(?m)^/\*\s*name:\s*(.+?)\s*\*/`)
	cssVar    = regexp.MustCompile(`--(bg|accent)\s*:\s*([^;}\s]+)`)
)

// swatches reads the background and accent of each mode out of a theme.
func swatches(css string) (Swatch, Swatch) {
	light, dark := baseLight, baseDark
	lightPart, darkPart := css, ""
	if i := strings.Index(css, "[data-dark]"); i >= 0 {
		lightPart, darkPart = css[:i], css[i:]
		if j := strings.Index(darkPart, "}"); j >= 0 {
			// Only the dark block itself; anything after it is light again.
			lightPart += darkPart[j:]
			darkPart = darkPart[:j]
		}
	}
	set := func(s *Swatch, part string) {
		for _, m := range cssVar.FindAllStringSubmatch(part, -1) {
			if m[1] == "bg" {
				s.Bg = m[2]
			} else {
				s.Accent = m[2]
			}
		}
	}
	set(&light, lightPart)
	set(&dark, darkPart)
	return light, dark
}

func userTheme(id string) (Theme, bool) {
	raw, err := os.ReadFile(filepath.Join(themesDir(), id+".css"))
	if err != nil {
		return Theme{}, false
	}
	t := Theme{ID: id, Name: id, CSS: string(raw), Scene: fileExists(scenePath(id))}
	if m := themeName.FindStringSubmatch(t.CSS); m != nil {
		t.Name = m[1]
	}
	return t, true
}

func listThemes() []Theme {
	out := []Theme{}
	for _, t := range builtinThemes {
		out = append(out, t)
	}
	entries, _ := os.ReadDir(themesDir())
	var mine []Theme
	for _, e := range entries {
		if id := strings.TrimSuffix(e.Name(), ".css"); id != e.Name() && themeID.MatchString(id) {
			if t, ok := userTheme(id); ok {
				mine = append(mine, t)
			}
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].Name < mine[j].Name })
	out = append(out, mine...)
	for i := range out {
		out[i].Light, out[i].Dark = swatches(out[i].CSS)
	}
	return out
}

func findTheme(id string) (Theme, bool) {
	for _, t := range listThemes() {
		if t.ID == id {
			return t, true
		}
	}
	return Theme{}, false
}

// activeTheme is the theme in use, or the default when the setting names
// one that is gone.
func activeTheme(cfg Config) Theme {
	if t, ok := findTheme(cfg.Theme); ok {
		return t
	}
	t, _ := findTheme(defaultTheme)
	return t
}

func isBuiltin(id string) bool {
	for _, t := range builtinThemes {
		if t.ID == id {
			return true
		}
	}
	return false
}

// slug turns a display name into an id for the file name.
func slug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteRune('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

// saveUserTheme writes a theme of the user's and returns its id. Saving
// under an existing id replaces that theme, which is how one is adjusted.
func saveUserTheme(id, name, css string) (string, error) {
	if strings.TrimSpace(css) == "" {
		return "", usageErr("", "the theme has no CSS.")
	}
	if len(css) > 256<<10 {
		return "", usageErr("", "the theme is over 256 KB.")
	}
	if id == "" {
		id = slug(name)
		if id == "" {
			// Names in other scripts: number the file instead.
			for n := 1; ; n++ {
				id = fmt.Sprintf("theme-%d", n)
				if _, ok := userTheme(id); !ok {
					break
				}
			}
		}
	}
	if !themeID.MatchString(id) {
		return "", usageErr("", "theme ids are lowercase letters, digits and dashes, not %q.", id)
	}
	if isBuiltin(id) {
		return "", usageErr("pick another --id", "%q is a built-in theme; built-in themes cannot be replaced.", id)
	}
	if name == "" {
		name = id
	}
	css = themeName.ReplaceAllString(css, "")
	body := fmt.Sprintf("/* name: %s */\n%s\n", strings.ReplaceAll(name, "*/", ""), strings.TrimSpace(css))
	if err := writeFile(filepath.Join(themesDir(), id+".css"), []byte(body)); err != nil {
		return "", err
	}
	return id, nil
}

func useTheme(id string) error {
	if _, ok := findTheme(id); !ok {
		return fail("see `daybook theme`", "there is no theme %q.", id)
	}
	cfg := loadConfig()
	cfg.Theme = id
	return saveConfig(cfg)
}

func removeTheme(id string) error {
	if isBuiltin(id) {
		return usageErr("", "%q is a built-in theme and cannot be removed.", id)
	}
	if err := os.Remove(filepath.Join(themesDir(), id+".css")); err != nil {
		if os.IsNotExist(err) {
			return fail("see `daybook theme`", "there is no theme %q.", id)
		}
		return err
	}
	_ = os.Remove(scenePath(id))
	if cfg := loadConfig(); cfg.Theme == id {
		cfg.Theme = defaultTheme
		return saveConfig(cfg)
	}
	return nil
}

// migrateTheme turns the single theme.css of 0.1.2 into a theme of the user's.
func migrateTheme() {
	old := filepath.Join(homeDir(), "theme.css")
	raw, err := os.ReadFile(old)
	if err != nil {
		return
	}
	if strings.TrimSpace(string(raw)) != "" {
		if id, err := saveUserTheme("custom", "Custom", string(raw)); err == nil {
			cfg := loadConfig()
			cfg.Theme = id
			_ = saveConfig(cfg)
		}
	}
	_ = os.Remove(old)
}

func themeList(cfg Config) (map[string]any, string) {
	active := activeTheme(cfg)
	var b strings.Builder
	for _, t := range listThemes() {
		mark, kind := "  ", "built-in"
		if t.ID == active.ID {
			mark = "* "
		}
		if !t.Builtin {
			kind = "yours"
		}
		fmt.Fprintf(&b, "%s%-12s %-16s %s\n", mark, t.ID, t.Name, kind)
	}
	fmt.Fprintf(&b, "\nAppearance: %s (daybook config set appearance auto|light|dark)\n", cfg.Appearance)
	b.WriteString("Switch: daybook theme use <id>. Make one: daybook theme add <name> --css '<css>'.\n")
	return map[string]any{"ok": true, "active": active.ID, "appearance": cfg.Appearance, "themes": listThemes(), "variables": themeVariables}, b.String()
}

func readCSSArg(c *Ctx) (string, error) {
	if c.Has("file") {
		var raw []byte
		var err error
		if c.Str("file") == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(expandPath(c.Str("file")))
		}
		if err != nil {
			return "", fail("", "cannot read the theme: %v", err)
		}
		return string(raw), nil
	}
	if c.Has("css") {
		return strings.ReplaceAll(c.Str("css"), `\n`, "\n"), nil
	}
	return "", usageErr("see `daybook theme add --help`", "give the theme with --css or --file.")
}

func themeCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"theme"},
			Summary: "List the themes of the web page; the one in use is marked.",
			Discussion: "Themes restyle the web page. Some are built in; the user's own are made with `daybook theme add`. " +
				"Light or dark is the separate setting `appearance`.\n\n" + themeVariables,
			Examples: []string{"daybook theme", "daybook theme use ocean", "daybook theme add Mint --css ':root { --accent: #2e8b57; } :root[data-dark] { --accent: #6fd39a; }'"},
			Run: func(c *Ctx) (any, string, error) {
				data, text := themeList(loadConfig())
				return data, text, nil
			},
		},
		{
			Path:     []string{"theme", "use"},
			Summary:  "Switch the page to a theme.",
			Args:     []Arg{{Name: "id", Summary: "Theme id from `daybook theme`."}},
			Examples: []string{"daybook theme use teal", "daybook theme use forest   # the default look"},
			Run: func(c *Ctx) (any, string, error) {
				if err := useTheme(c.Arg(0)); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true, "active": c.Arg(0)}, "Now using " + c.Arg(0) + ".\n", nil
			},
		},
		{
			Path:    []string{"theme", "add"},
			Summary: "Save a theme of the user's and switch to it.",
			Discussion: "The id is made from the name unless --id is given. Adding under an existing id replaces that theme, which is how to adjust one: " +
				"`daybook theme show <id>`, change it, add it again with `--id <id>`. A scene it has is kept unless --scene gives another.\n\n" + themeVariables + "\n\n" + themeScene,
			Args: []Arg{{Name: "name", Summary: "Name shown in the theme list, in any language."}},
			Opts: []Opt{
				{Name: "css", Value: "css", Summary: "The theme."},
				{Name: "file", Value: "path", Summary: "Read the theme from a file. `-` reads stdin."},
				{Name: "scene", Value: "path", Summary: "A file with the scene to draw behind the page: HTML and CSS, no script."},
				{Name: "id", Value: "id", Summary: "File id: lowercase letters, digits, dashes."},
				{Name: "no-use", Summary: "Save it without switching to it."},
			},
			Examples: []string{"daybook theme add 薄荷 --id mint --css ':root { --accent: #2e8b57; --accent-soft: #d9efe1; } :root[data-dark] { --accent: #6fd39a; --accent-soft: #1d3526; }'"},
			Run: func(c *Ctx) (any, string, error) {
				css, err := readCSSArg(c)
				if err != nil {
					return nil, "", err
				}
				scene := ""
				if c.Has("scene") {
					raw, err := os.ReadFile(expandPath(c.Str("scene")))
					if err != nil {
						return nil, "", fail("", "cannot read the scene: %v", err)
					}
					scene = string(raw)
					if err := checkScene(scene); err != nil {
						return nil, "", err
					}
				}
				id, err := saveUserTheme(c.Str("id"), c.Arg(0), css)
				if err != nil {
					return nil, "", err
				}
				if c.Has("scene") {
					if err := saveScene(id, scene); err != nil {
						return nil, "", err
					}
				}
				text := "Saved theme " + id + ".\n"
				if !c.Has("no-use") {
					if err := useTheme(id); err != nil {
						return nil, "", err
					}
					text = "Saved theme " + id + " and switched to it.\n"
				}
				return map[string]any{"ok": true, "id": id}, text, nil
			},
		},
		{
			Path:    []string{"theme", "show"},
			Summary: "Print a theme's CSS, to base a new one on it.",
			Args:    []Arg{{Name: "id", Summary: "Theme id."}},
			Opts:    []Opt{{Name: "scene", Summary: "Print its scene instead."}},
			Run: func(c *Ctx) (any, string, error) {
				t, ok := findTheme(c.Arg(0))
				if !ok {
					return nil, "", fail("see `daybook theme`", "there is no theme %q.", c.Arg(0))
				}
				if c.Has("scene") {
					raw, err := os.ReadFile(scenePath(t.ID))
					if !t.Scene || err != nil {
						return nil, "", fail("", "the theme %q has no scene.", t.ID)
					}
					return map[string]any{"ok": true, "id": t.ID, "name": t.Name, "scene": string(raw)}, string(raw), nil
				}
				css := t.CSS
				if css == "" {
					css = "/* the page's own colours */\n" + paletteCSS(
						palette{"#fbfaf8", "#f3f1ed", "#e3dfd8", "#24221f", "#7a756c", "#2f6f5e", "#e2efea"},
						palette{"#1b1a18", "#232220", "#35332f", "#e9e5de", "#98928a", "#7fc4ae", "#24362f"})
				}
				return map[string]any{"ok": true, "id": t.ID, "name": t.Name, "css": css}, css, nil
			},
		},
		{
			Path:    []string{"theme", "rm"},
			Summary: "Delete a theme of the user's. The page goes back to the default if it was in use.",
			Args:    []Arg{{Name: "id", Summary: "Theme id."}},
			Run: func(c *Ctx) (any, string, error) {
				if err := removeTheme(c.Arg(0)); err != nil {
					return nil, "", err
				}
				return map[string]any{"ok": true}, "Removed " + c.Arg(0) + ".\n", nil
			},
		},
	}
}

func themeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /favicon.png", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Cache-Control", "max-age=86400")
		_, _ = w.Write(faviconPNG)
	})
	mux.HandleFunc("GET /theme.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, activeTheme(loadConfig()).sheet())
	})
	mux.HandleFunc("GET /theme/scene", serveScene)
	mux.HandleFunc("GET /api/themes", func(w http.ResponseWriter, r *http.Request) {
		cfg := loadConfig()
		sendJSON(w, 200, map[string]any{"active": activeTheme(cfg).ID, "appearance": cfg.Appearance, "themes": listThemes()})
	})
	mux.HandleFunc("PUT /api/themes/active", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ID string `json:"id"`
		}
		err := readBody(r, &body)
		if err == nil {
			err = useTheme(body.ID)
		}
		if err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("DELETE /api/themes/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := removeTheme(r.PathValue("id")); err != nil {
			sendErr(w, err)
			return
		}
		sendJSON(w, 200, map[string]any{"ok": true})
	})
}
