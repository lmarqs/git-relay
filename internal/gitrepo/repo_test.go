package gitrepo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/lmarqs/worker/internal/relaytest"
)

func TestMain(m *testing.M) { relaytest.Main(m) }

// newRepo makes a repository of the test's own. Start a test or subtest that
// uses it with t.Parallel(), unless it changes state the whole process shares,
// as t.Setenv does, or has work that must be done in less than half a second to
// prove anything. A test with a time limit checks that what the limit was meant
// to stop had started.
func newRepo(t *testing.T) *Repo {
	t.Helper()
	root := t.TempDir()
	relaytest.NewBare(t, filepath.Join(root, "Medprev", "app.git"))
	r, err := Find(root, "Medprev/app")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFind(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := relaytest.NewBare(t, filepath.Join(root, "Medprev", "app.git"))
	owner := t.TempDir()
	relaytest.NewBare(t, filepath.Join(owner, "tool.git"))
	if err := os.Symlink(owner, filepath.Join(root, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Medprev", "file.git"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	found := map[string]string{
		"medprev/app":     app,
		"medprev/app.git": app,
		"MEDPREV/APP":     app,
		"linked/tool":     filepath.Join(root, "linked", "tool.git"),
	}
	for name, path := range found {
		r, err := Find(root, name)
		if err != nil {
			t.Errorf("Find(%q): %v", name, err)
			continue
		}
		if r.Path() != path {
			t.Errorf("Find(%q).Path() = %q, want %q", name, r.Path(), path)
		}
	}

	missing := []string{
		"../x", "a/../b", "missing/app", "Medprev/missing", "app", "a/b/c", "",
		"Medprev/app/", "/Medprev/app", "Medprev/app..git", "Medprev/file", "-Medprev/app",
	}
	for _, name := range missing {
		if r, err := Find(root, name); !errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%q) = %v, %v; want ErrNotFound", name, r, err)
		}
	}
}

func TestFindPrefersTheExactCase(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	upper := relaytest.NewBare(t, filepath.Join(root, "Medprev", "app.git"))
	if _, err := os.Stat(filepath.Join(root, "medprev")); err == nil {
		t.Skip("the filesystem folds case, so no two repositories differ only in case")
	}
	lower := relaytest.NewBare(t, filepath.Join(root, "medprev", "app.git"))
	only := relaytest.NewBare(t, filepath.Join(root, "Medprev", "only.git"))

	for name, path := range map[string]string{"Medprev/app": upper, "medprev/app": lower, "medprev/only": only} {
		r, err := Find(root, name)
		if err != nil {
			t.Errorf("Find(%q): %v", name, err)
			continue
		}
		if r.Path() != path {
			t.Errorf("Find(%q).Path() = %q, want %q", name, r.Path(), path)
		}
	}
}
