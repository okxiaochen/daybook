package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// A backup is the data folder as one file: the days, the briefs and their
// attachments, state, numbers, boards, and the hub's own records. Everything
// in it is the plain Markdown and JSON Daybook already keeps, so the file is
// also the export: it opens with any tool that reads tar.gz, and nothing in
// it needs Daybook to be read.
//
// Left out is what belongs to one machine or is only passing through: logs,
// locks, downloads of updates, and the credentials a machine holds for its
// own sources, which are not copied anywhere unless asked for by name.

const backupManifest = "daybook-backup.json"

// notInBackup are top-level names that never go in: transient, or this
// machine's alone.
var notInBackup = map[string]bool{
	"logs": true, "locks": true, "update": true, "dist": true, "backup": true, "uploads": true,
	"idempotency.json": true, "pushed.json": true, "push-status.json": true, "device-jobs.json": true, "hub-token": true, "local.key": true,
}

// secretsInBackup go in only when asked for.
var secretsInBackup = map[string]bool{"secrets.env": true}

type BackupInfo struct {
	Format      int       `json:"format"`
	Made        time.Time `json:"made_at"`
	Host        string    `json:"host"`
	Version     string    `json:"daybook_version"`
	Files       int       `json:"files"`
	Bytes       int64     `json:"bytes"`
	WithSecrets bool      `json:"with_secrets"`
}

// backupFiles lists what a backup holds, as paths under the data folder.
func backupFiles(withSecrets bool) ([]string, error) {
	root := homeDir()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if rel == "." {
			return nil
		}
		top := strings.Split(filepath.ToSlash(rel), "/")[0]
		if notInBackup[top] || secretsInBackup[top] && !withSecrets {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() || !d.Type().IsRegular() || strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".lock") || name == ".DS_Store" {
			return nil
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	sort.Strings(out)
	return out, err
}

// writeBackup writes the archive. The settings go in without the access
// code unless secrets were asked for: the code lets a browser in as the
// user, and a restored hub makes itself a new one.
func writeBackup(w io.Writer, withSecrets bool) (BackupInfo, error) {
	files, err := backupFiles(withSecrets)
	if err != nil {
		return BackupInfo{}, err
	}
	cfg := loadConfig()
	info := BackupInfo{Format: 1, Made: time.Now(), Host: cfg.Host, Version: Version, WithSecrets: withSecrets}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	add := func(name string, body []byte, mod time.Time) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), ModTime: mod, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(body)
		return err
	}
	root := homeDir()
	for _, rel := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		st, err := os.Stat(path)
		if err != nil {
			continue // removed while the backup was being made
		}
		if rel == "config.json" && !withSecrets {
			var m map[string]any
			raw, _ := os.ReadFile(path)
			if json.Unmarshal(raw, &m) == nil {
				delete(m, "access_token")
				raw, _ = json.MarshalIndent(m, "", "  ")
			}
			if err := add(rel, append(raw, '\n'), st.ModTime()); err != nil {
				return info, err
			}
			info.Files, info.Bytes = info.Files+1, info.Bytes+int64(len(raw))
			continue
		}
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		// The size is read again from the open file: a header that
		// disagrees with what follows makes the whole archive unreadable.
		st, err = f.Stat()
		if err == nil {
			err = tw.WriteHeader(&tar.Header{Name: rel, Mode: 0o644, Size: st.Size(), ModTime: st.ModTime(), Typeflag: tar.TypeReg})
		}
		if err == nil {
			_, err = io.CopyN(tw, f, st.Size())
		}
		f.Close()
		if err != nil {
			return info, fmt.Errorf("%s: %w", rel, err)
		}
		info.Files, info.Bytes = info.Files+1, info.Bytes+st.Size()
	}
	manifest, _ := json.MarshalIndent(info, "", "  ")
	if err := add(backupManifest, append(manifest, '\n'), info.Made); err != nil {
		return info, err
	}
	if err := tw.Close(); err != nil {
		return info, err
	}
	return info, gz.Close()
}

func backupName(cfg Config, now time.Time) string {
	// The name goes into a header and onto other file systems: plain letters only.
	host := strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, cfg.Host), "-.")
	if host == "" {
		host = "hub"
	}
	return "daybook-" + host + "-" + now.Format("20060102-1504") + ".tar.gz"
}

// A restored file is at most this large, and a backup at most this many
// files: bounds on what an archive from somewhere else can make this
// machine write.
const (
	restoreFileLimit = 2 << 30
	restoreFileCount = 500000
)

// restoreInto unpacks an archive into a folder that does not exist yet.
// Only plain files are taken, and only at paths inside the folder.
func restoreInto(r io.Reader, dir string) (BackupInfo, error) {
	var info BackupInfo
	gz, err := gzip.NewReader(r)
	if err != nil {
		return info, fail("a backup is the .tar.gz that `daybook backup` writes", "this is not a backup: %v.", err)
	}
	tr := tar.NewReader(gz)
	seen, known := 0, false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return info, fail("", "the backup is damaged: %v.", err)
		}
		name := filepath.ToSlash(filepath.Clean(filepath.FromSlash(h.Name)))
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if h.Typeflag != tar.TypeReg || name == "." || name == ".." || strings.HasPrefix(name, "../") || strings.HasPrefix(name, "/") || filepath.IsAbs(filepath.FromSlash(name)) ||
			strings.Contains(name, "\\") || strings.ContainsRune(name, 0) {
			return info, fail("", "the backup holds %q, which is not a plain file inside the data folder; nothing more was unpacked.", cut(h.Name, 120))
		}
		if h.Size > restoreFileLimit {
			return info, fail("", "the backup holds a file larger than 2 GB (%s).", name)
		}
		if seen++; seen > restoreFileCount {
			return info, fail("", "the backup holds more files than a Daybook ever has.")
		}
		if name == backupManifest {
			raw, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			if json.Unmarshal(raw, &info) != nil || info.Format != 1 {
				return info, fail("update Daybook on this machine first", "this backup was made by a newer Daybook.")
			}
			known = true
			continue
		}
		top := strings.Split(name, "/")[0]
		if notInBackup[top] {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return info, err
		}
		mode := os.FileMode(0o644)
		if secretsInBackup[top] {
			mode = 0o600
		}
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, mode)
		if err != nil {
			return info, err
		}
		_, err = io.Copy(f, io.LimitReader(tr, restoreFileLimit))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return info, fail("", "the backup is damaged at %s: %v.", name, err)
		}
		if !h.ModTime.IsZero() {
			_ = os.Chtimes(path, h.ModTime, h.ModTime)
		}
	}
	if !known {
		return info, fail("a backup is the .tar.gz that `daybook backup` writes", "this archive was not made by `daybook backup`.")
	}
	return info, nil
}

// hasData says the data folder holds something a restore would replace.
func hasData() bool {
	files, _ := backupFiles(true)
	return len(files) > 0
}

// restoreBackup puts a backup in place of the data folder. What was there
// is moved aside, never deleted.
func restoreBackup(path string, replace bool) (BackupInfo, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return BackupInfo{}, "", fail("", "the backup cannot be opened: %v.", err)
	}
	defer f.Close()
	home := homeDir()
	if hasData() && !replace {
		return BackupInfo{}, "", fail("to put the backup in its place, add --replace: what is there now is moved aside, not deleted",
			"%s already holds a Daybook.", home)
	}
	parent := filepath.Dir(home)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return BackupInfo{}, "", err
	}
	stamp := time.Now().Format("20060102-150405")
	work := home + ".restoring-" + stamp
	if err := os.Mkdir(work, 0o755); err != nil {
		return BackupInfo{}, "", err
	}
	info, err := restoreInto(f, work)
	if err != nil {
		_ = os.RemoveAll(work)
		return info, "", err
	}
	// This machine's own things stay: its credentials and its place on a hub.
	keep := []string{"hub-token", "device-jobs.json", "pushed.json", "push-status.json", "local.key"}
	if !info.WithSecrets {
		keep = append(keep, "secrets.env")
	}
	for _, name := range keep {
		if raw, err := os.ReadFile(filepath.Join(home, name)); err == nil {
			_ = os.WriteFile(filepath.Join(work, name), raw, 0o600)
		}
	}
	aside := ""
	if _, err := os.Stat(home); err == nil {
		aside = home + ".before-restore-" + stamp
		if err := os.Rename(home, aside); err != nil {
			_ = os.RemoveAll(work)
			return info, "", fail("stop Daybook first (`daybook uninstall`), then try again", "the data folder cannot be moved aside: %v.", err)
		}
	}
	if err := os.Rename(work, home); err != nil {
		if aside != "" {
			_ = os.Rename(aside, home)
		}
		return info, "", err
	}
	return info, aside, nil
}

func backupCommands() []*Cmd {
	return []*Cmd{
		{
			Path:    []string{"backup"},
			Summary: "Write everything this Daybook holds into one file: the export, and what `daybook restore` reads.",
			Discussion: "The file is a .tar.gz of the data folder as it is: reports and notes as Markdown and JSON under days/, briefs under briefs/ with their files under attachments/, " +
				"state, numbers, boards, tokens (as hashes) and the audit log. It opens with any archive tool.\n\n" +
				"Left out: logs, downloads, and what belongs to this machine alone. The credentials of metric sources (secrets.env) and the access code go in only with --with-secrets; " +
				"a file made that way lets whoever holds it in, so keep it like a password.",
			Args: []Arg{{Name: "file", Summary: "Where to write it. Default: daybook-<host>-<date>.tar.gz in the current folder. - writes to standard output.", Optional: true}},
			Opts: []Opt{{Name: "with-secrets", Summary: "Include the credentials of metric sources and the access code."}},
			Examples: []string{
				"daybook backup",
				"daybook backup ~/Backups/daybook.tar.gz",
				"daybook backup - | ssh me@server 'cat > daybook.tar.gz'",
			},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a backup is made"); err != nil {
					return nil, "", err
				}
				cfg := loadConfig()
				path := c.Arg(0)
				if path == "-" {
					info, err := writeBackup(os.Stdout, c.Has("with-secrets"))
					if err != nil {
						return nil, "", err
					}
					fmt.Fprintf(os.Stderr, "%d files, %s.\n", info.Files, sizeText(info.Bytes))
					return nil, "", nil
				}
				if path == "" {
					path = backupName(cfg, time.Now())
				}
				tmp := path + ".part"
				f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
				if err != nil {
					return nil, "", fail("", "the backup cannot be written: %v.", err)
				}
				info, err := writeBackup(f, c.Has("with-secrets"))
				if cerr := f.Close(); err == nil {
					err = cerr
				}
				if err == nil {
					err = os.Rename(tmp, path)
				}
				if err != nil {
					_ = os.Remove(tmp)
					return nil, "", err
				}
				abs, _ := filepath.Abs(path)
				text := fmt.Sprintf("Wrote %s: %d files, %s.", abs, info.Files, sizeText(info.Bytes))
				if info.WithSecrets {
					text += "\nIt holds credentials and the access code: keep it like a password."
				}
				return map[string]any{"ok": true, "file": abs, "backup": info}, text, nil
			},
		},
		{
			Path:    []string{"restore"},
			Summary: "Put a backup in place of this machine's data folder, to move a Daybook to another machine or bring one back.",
			Discussion: "What is in the data folder now is moved aside to a folder beside it, never deleted. This machine keeps its own credentials and, if it is a collector, its place on its hub.\n\n" +
				"Afterwards run `daybook init`: it puts the schedule and the page back, and makes a new access code if the backup had none. " +
				"Tokens and connected devices from the backup keep working when the hub is reached at the same address; passkeys are tied to the address they were made for.",
			Args: []Arg{{Name: "file", Summary: "The file `daybook backup` wrote."}},
			Opts: []Opt{{Name: "replace", Summary: "Go ahead when this machine already holds a Daybook."}},
			Examples: []string{
				"daybook restore daybook-mac-20261224-2100.tar.gz",
				"daybook restore daybook.tar.gz --replace",
			},
			Run: func(c *Ctx) (any, string, error) {
				if err := userOnly("a backup is restored"); err != nil {
					return nil, "", err
				}
				info, aside, err := restoreBackup(c.Arg(0), c.Has("replace"))
				if err != nil {
					return nil, "", err
				}
				text := fmt.Sprintf("Restored %d files from %s, made %s.", info.Files, info.Host, info.Made.Local().Format("2006-01-02 15:04"))
				if aside != "" {
					text += "\nWhat was here before is in " + aside + "."
				}
				text += "\nNow run `daybook init`, then `daybook doctor`."
				return map[string]any{"ok": true, "backup": info, "moved_aside": aside, "home": homeDir()}, text, nil
			},
		},
	}
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// backupRoutes: the page's download. It is the user's alone, like the
// settings, and never carries the secrets.
func backupRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/backup", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+backupName(loadConfig(), time.Now())+`"`)
		w.Header().Set("Cache-Control", "no-store")
		if _, err := writeBackup(w, false); err != nil {
			// The answer has begun; all that is left is to end it short,
			// which the archive's reader notices.
			return
		}
		audit(byYou, "backup.download", "", "")
	})
}
