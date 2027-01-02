package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A theme's scene is served where its stylesheet is, says so in that
// stylesheet, can do nothing but draw, and goes when the theme goes.
func TestThemeScene(t *testing.T) {
	s := newHub(t)
	id, err := saveUserTheme("sea", "Sea", ":root { --bg: #000; }")
	if err != nil {
		t.Fatal(err)
	}
	if err := useTheme(id); err != nil {
		t.Fatal(err)
	}
	if css := s.page("GET", "/theme.css", nil).Body.String(); strings.Contains(css, "--scene") {
		t.Fatal("a theme without a scene says it has one")
	}
	if rec := s.page("GET", "/theme/scene", nil); rec.Code != 404 {
		t.Fatalf("no scene: %d", rec.Code)
	}
	for name, html := range map[string]string{"empty": "  ", "script": "<p>x</p><SCRIPT>1</SCRIPT>", "too long": strings.Repeat("x", 1<<20+1)} {
		if saveScene(id, html) == nil {
			t.Fatalf("saved a scene that is %s", name)
		}
	}
	if saveScene("ocean", "<i></i>") == nil {
		t.Fatal("a built-in theme was given a scene")
	}
	if err := saveScene(id, `<i class="fish"></i>`); err != nil {
		t.Fatal(err)
	}
	if css := s.page("GET", "/theme.css", nil).Body.String(); !strings.Contains(css, "--scene: 1") {
		t.Fatal("the stylesheet does not say there is a scene")
	}
	rec := s.page("GET", "/theme/scene?dark=1", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `<i class="fish">`) || !strings.Contains(rec.Body.String(), "<html data-dark>") {
		t.Fatalf("the scene: %d %s", rec.Code, rec.Body)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.HasPrefix(csp, "default-src 'none'") || !strings.HasSuffix(csp, "; sandbox") || strings.Contains(csp, "script-src") {
		t.Fatalf("what a scene may do: %s", csp)
	}
	// A stranger gets it with a share link only, and not once that is taken back.
	if rec := s.anyone("/theme/scene"); rec.Code == 200 {
		t.Fatal("the scene is open to anybody")
	}
	b := at(decode(t, s.page("POST", "/api/briefs", map[string]any{"title": "x", "checklist": []string{"y"}})), "brief", "id")
	made := decode(t, s.page("POST", "/api/shares", map[string]any{"kind": shareBrief, "ref": b, "days": 7}))
	link := made["link"].(string)
	link = link[strings.Index(link, "/s/"):]
	if rec := s.anyone(link + "/theme/scene"); rec.Code != 200 || rec.Header().Get("Content-Security-Policy") != csp {
		t.Fatalf("the scene of a shared page: %d", rec.Code)
	}
	if page := s.anyone(link); !strings.Contains(page.Header().Get("Content-Security-Policy"), "frame-src 'self'") {
		t.Fatal("a shared page may not show the scene")
	}
	s.page("DELETE", "/api/shares/"+at(made, "share", "id").(string), nil)
	if rec := s.anyone(link + "/theme/scene"); rec.Code == 200 {
		t.Fatal("the scene is still there under a link taken back")
	}
	// Changing the colours keeps the scene; another theme has none.
	if _, err := saveUserTheme(id, "Sea", ":root { --bg: #111; }"); err != nil {
		t.Fatal(err)
	}
	if got, _ := findTheme(id); !got.Scene || len(listThemes()) != len(builtinThemes)+1 {
		t.Fatalf("after a change of colours: %+v", got)
	}
	if err := useTheme("ocean"); err != nil {
		t.Fatal(err)
	}
	if rec := s.page("GET", "/theme/scene", nil); rec.Code != 404 {
		t.Fatalf("the scene of a theme not in use: %d", rec.Code)
	}
	if err := removeTheme(id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(themesDir(), "sea.scene.html")); !os.IsNotExist(err) {
		t.Fatal("the scene outlived its theme")
	}
}
