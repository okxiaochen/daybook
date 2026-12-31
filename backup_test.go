package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What a backup holds, what it leaves out, and what a restore will not do.

func archiveOf(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(tr)
		out[h.Name] = string(body)
	}
}

// archive builds a tar.gz by hand, the way somebody else's file might be made.
func archive(t *testing.T, entries ...tar.Header) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, h := range entries {
		body := []byte("x")
		if h.Name == backupManifest {
			body = []byte(`{"format":1,"host":"elsewhere"}`)
		}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		h.Mode = 0o644
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			_, _ = tw.Write(body)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	path := filepath.Join(t.TempDir(), "made-by-hand.tar.gz")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBackupAndRestore(t *testing.T) {
	s := newHub(t)
	cfg := loadConfig()
	cfg.AccessToken, cfg.Host = "the-access-code", "my mac/1"
	if err := saveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	att, err := saveAttachment("label.pdf", "application/pdf", strings.NewReader("%PDF-1.4 a label"), byYou)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := createBrief(BriefInput{Title: ptr("Return the boots"), Checklist: &[]CheckItem{{Text: "Print the label"}}, Attachments: &[]AttachmentRef{{ID: att.ID}}}, byYou)
	if err != nil {
		t.Fatal(err)
	}
	agent := s.token("muse", "briefs:write")
	if _, _, err := addNote(time.Now().Format(dateFmt), "a note worth keeping", nil, "", byYou); err != nil {
		t.Fatal(err)
	}
	if err := saveSecrets(map[string]string{"DASH_KEY": "s3cret-value"}); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"logs/run.log": "noise", "update/daybook.new": "binary", "hub-token": "dbk_device", "hub.lock": "", "days/x.tmp": "half", "idempotency.json": "{}"} {
		path := filepath.Join(homeDir(), filepath.FromSlash(name))
		_ = os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var plain bytes.Buffer
	info, err := writeBackup(&plain, false)
	if err != nil || info.Files == 0 || info.WithSecrets {
		t.Fatalf("a backup: %+v %v", info, err)
	}
	got := archiveOf(t, plain.Bytes())
	for _, want := range []string{"config.json", "tokens.json", "audit.jsonl", "briefs/" + b.ID + "/brief.json", "notes.jsonl", backupManifest} {
		if _, ok := got[want]; !ok {
			t.Errorf("the backup lacks %s: %v", want, keysOf(got))
		}
	}
	var file string
	for name, body := range got {
		if strings.HasPrefix(name, "attachments/") && body == "%PDF-1.4 a label" {
			file = name
		}
		for _, never := range []string{"s3cret-value", "the-access-code", "dbk_device", agent} {
			if strings.Contains(body, never) {
				t.Errorf("%s carries a secret (%s)", name, never)
			}
		}
		if strings.HasPrefix(name, "logs/") || strings.HasPrefix(name, "update/") || strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".lock") ||
			name == "hub-token" || name == "secrets.env" || name == "idempotency.json" {
			t.Errorf("%s does not belong in a backup", name)
		}
	}
	if file == "" {
		t.Fatalf("an attachment's bytes are in the backup: %v", keysOf(got))
	}
	if !strings.Contains(got["tokens.json"], hashToken(agent)) {
		t.Fatal("tokens go along as hashes, so that agents keep working after a move")
	}
	var with bytes.Buffer
	if info, err := writeBackup(&with, true); err != nil || !info.WithSecrets {
		t.Fatal(err)
	}
	full := archiveOf(t, with.Bytes())
	if !strings.Contains(full["secrets.env"], "s3cret-value") || !strings.Contains(full["config.json"], "the-access-code") {
		t.Fatal("--with-secrets brings the credentials and the access code")
	}
	if name := backupName(cfg, time.Date(2026, 12, 24, 21, 5, 0, 0, time.Local)); name != "daybook-my-mac-1-20261224-2105.tar.gz" {
		t.Fatalf("the file's name: %s", name)
	}

	// The page downloads one; a token never does.
	rec := s.page("GET", "/api/backup", nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/gzip" || !strings.Contains(rec.Header().Get("Content-Disposition"), "daybook-my-mac-1-") {
		t.Fatalf("downloading: %d %v", rec.Code, rec.Header())
	}
	if page := archiveOf(t, rec.Body.Bytes()); page["secrets.env"] != "" || strings.Contains(page["config.json"], "the-access-code") || page[backupManifest] == "" {
		t.Fatal("the page's download carries no secrets")
	}
	if rec := s.agent(s.token("boss", "all", "admin:write"), "GET", "/api/backup", nil); rec.Code != 403 {
		t.Fatalf("a token downloaded everything: %d", rec.Code)
	}

	// Onto a machine that has nothing.
	saved := filepath.Join(t.TempDir(), "daybook.tar.gz")
	if err := os.WriteFile(saved, plain.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(t.TempDir(), "elsewhere", ".daybook")
	t.Setenv("DAYBOOK_HOME", fresh)
	back, aside, err := restoreBackup(saved, false)
	if err != nil || aside != "" || back.Host != "my mac/1" {
		t.Fatalf("restoring onto an empty machine: %+v %q %v", back, aside, err)
	}
	if again, err := readBrief(b.ID); err != nil || again.Title != "Return the boots" || len(again.Attachments) != 1 {
		t.Fatalf("the brief came back: %+v", again)
	}
	if raw, err := os.ReadFile(filepath.Join(fresh, filepath.FromSlash(file))); err != nil || string(raw) != "%PDF-1.4 a label" {
		t.Fatalf("the attachment came back: %v", err)
	}
	if _, ok := findToken(agent); !ok {
		t.Fatal("an agent's token works on the restored hub")
	}
	if loadConfig().AccessToken != "" {
		t.Fatal("the access code is not carried over")
	}
	if left, _ := filepath.Glob(fresh + ".restoring-*"); len(left) != 0 {
		t.Fatalf("a working folder was left behind: %v", left)
	}

	// Onto one that has: only when told to, and nothing is deleted.
	_ = os.WriteFile(filepath.Join(fresh, "hub-token"), []byte("this-machine"), 0o600)
	_ = os.WriteFile(filepath.Join(fresh, "secrets.env"), []byte("LOCAL=1\n"), 0o600)
	_ = os.WriteFile(filepath.Join(fresh, "only-here.md"), []byte("mine"), 0o644)
	if _, _, err := restoreBackup(saved, false); err == nil || !strings.Contains(err.(*CLIError).Hint, "--replace") {
		t.Fatalf("a restore over a Daybook has to be asked for: %v", err)
	}
	_, aside, err = restoreBackup(saved, true)
	if err != nil || aside == "" {
		t.Fatalf("restore --replace: %q %v", aside, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(aside, "only-here.md")); string(raw) != "mine" {
		t.Fatal("what was there before is kept aside")
	}
	if raw, _ := os.ReadFile(filepath.Join(fresh, "hub-token")); string(raw) != "this-machine" {
		t.Fatal("the machine keeps its own place on a hub")
	}
	if raw, _ := os.ReadFile(filepath.Join(fresh, "secrets.env")); string(raw) != "LOCAL=1\n" {
		t.Fatal("the machine keeps its own credentials when the backup brings none")
	}
	if _, err := os.Stat(filepath.Join(fresh, "only-here.md")); err == nil {
		t.Fatal("the folder is the backup's, not a mix of both")
	}

	// The assistant does neither.
	t.Setenv("DAYBOOK_CHAT", "1")
	for _, argv := range [][]string{{"backup", filepath.Join(t.TempDir(), "x.tar.gz")}, {"restore", saved, "--replace"}} {
		cmd, rest := findCmd(commands(), argv)
		ctx, err := parse(cmd, rest)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := cmd.Run(ctx); err == nil {
			t.Fatalf("the assistant ran %v", argv)
		}
	}
}

func keysOf(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestRestoreTakesOnlyPlainFiles(t *testing.T) {
	sandbox(t)
	home := filepath.Join(t.TempDir(), "target", ".daybook")
	t.Setenv("DAYBOOK_HOME", home)
	outside := filepath.Join(filepath.Dir(home), "escaped")
	manifest := tar.Header{Name: backupManifest}
	for name, entries := range map[string][]tar.Header{
		"a path that climbs out":  {manifest, {Name: "../escaped"}},
		"a path that climbs deep": {manifest, {Name: "days/../../escaped"}},
		"an absolute path":        {manifest, {Name: outside}},
		"a link":                  {manifest, {Name: "days/link", Typeflag: tar.TypeSymlink, Linkname: outside}},
		"a hard link":             {manifest, {Name: "days/link", Typeflag: tar.TypeLink, Linkname: "config.json"}},
		"a device":                {manifest, {Name: "days/dev", Typeflag: tar.TypeChar}},
		"somebody else's archive": {{Name: "days/2026-12-24/report.md"}},
	} {
		if _, _, err := restoreBackup(archive(t, entries...), true); err == nil {
			t.Errorf("%s was restored", name)
		}
		if _, err := os.Stat(outside); err == nil {
			t.Fatalf("%s wrote outside the data folder", name)
		}
		if _, err := os.Stat(home); err == nil {
			t.Fatalf("%s left a data folder behind", name)
		}
		if left, _ := filepath.Glob(home + ".restoring-*"); len(left) != 0 {
			t.Fatalf("%s left its working folder: %v", name, left)
		}
	}
	if _, _, err := restoreBackup(filepath.Join(t.TempDir(), "nothing.tar.gz"), false); err == nil {
		t.Fatal("a file that is not there")
	}
	notGzip := filepath.Join(t.TempDir(), "x.tar.gz")
	_ = os.WriteFile(notGzip, []byte("plain text"), 0o644)
	if _, _, err := restoreBackup(notGzip, false); err == nil {
		t.Fatal("a file that is not an archive")
	}
	// What a machine keeps for itself is not taken from an archive either.
	ok := archive(t, manifest, tar.Header{Name: "days/2026-12-24/report.md"}, tar.Header{Name: "logs/run.log"}, tar.Header{Name: "hub-token"}, tar.Header{Name: "./briefs/b.json"})
	if _, _, err := restoreBackup(ok, false); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"days/2026-12-24/report.md": true, "briefs/b.json": true, "logs/run.log": false, "hub-token": false} {
		_, err := os.Stat(filepath.Join(home, filepath.FromSlash(name)))
		if (err == nil) != want {
			t.Errorf("%s restored: %v, want %v", name, err == nil, want)
		}
	}
}
