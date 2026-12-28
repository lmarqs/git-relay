package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

// The daemon is another user of the group, which no other test has: they all run
// as one.
func TestShareWithGroup(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	writeMode(t, outside, 0o600)
	quarantine := filepath.Join(t.TempDir(), "incoming")
	pack := filepath.Join(quarantine, "pack")
	if err := os.MkdirAll(pack, 0o700); err != nil {
		t.Fatal(err)
	}
	object, program := filepath.Join(pack, "object"), filepath.Join(quarantine, "program")
	writeMode(t, object, 0o400)
	writeMode(t, program, 0o500)
	if err := os.Symlink(outside, filepath.Join(quarantine, "link")); err != nil {
		t.Fatal(err)
	}

	if _, err := shareWithGroup(quarantine); err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]os.FileMode{
		quarantine: 0o750, pack: 0o750, object: 0o440, program: 0o550, outside: 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", filepath.Base(path), got, want)
		}
	}
}

func writeMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, nil, mode); err != nil {
		t.Fatal(err)
	}
}

func TestLentObjects(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("incoming", 0o700); err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs("incoming")
	if err != nil {
		t.Fatal(err)
	}
	deletes := relay.Publication{Ref: "refs/heads/gone", Old: "old"}
	brings := relay.Publication{Ref: "refs/heads/x", New: "new"}
	for name, c := range map[string]struct {
		quarantine   string
		publications []relay.Publication
		want         string // "" for an error
	}{
		"only deletes":                   {"", []relay.Publication{deletes}, "/srv/o/r.git/objects"},
		"brings objects":                 {"incoming", []relay.Publication{deletes, brings}, absolute},
		"brings some, and no quarantine": {"", []relay.Publication{deletes, brings}, ""},
	} {
		got, err := lentObjects("/srv/o/r.git", c.quarantine, c.publications)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: lentObjects = %q, %v; want %q", name, got, err, c.want)
		}
	}
}

func TestTheHookNamesARepositoryItCannotOpen(t *testing.T) {
	for served, want := range map[string]string{
		"o/r": "push refused: o/r: cannot open the repository; ask the server's owner\n",
		"":    "push refused: cannot open the repository; ask the server's owner\n",
	} {
		dir := t.TempDir()
		t.Chdir(dir)
		t.Setenv(servedRepo, served)
		var logged []string
		replaceLog(t, func(message string) { logged = append(logged, message) })

		code, got := said(t, func() int { return preReceive(context.Background(), settings{}) })

		if code != 1 || got != want {
			t.Errorf("served as %q: preReceive = %d, wrote %q; want 1 and %q", served, code, got, want)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], dir) {
			t.Errorf("served as %q: logged %q, want one message that names %s", served, logged, dir)
		}
	}
}
