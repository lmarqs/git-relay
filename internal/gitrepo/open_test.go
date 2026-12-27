package gitrepo

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

func TestOpen(t *testing.T) {
	t.Parallel()
	root := resolved(t, t.TempDir())
	bare := relaytest.NewBare(t, filepath.Join(root, "Medprev", "app.git"))
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(bare, "refs"), link); err != nil {
		t.Fatal(err)
	}
	work := relaytest.NewWork(t)

	opened := map[string]string{
		bare: bare,
		// Git resolves ".." after following the link, and so must Open.
		link + "/..":                    bare,
		filepath.Join(work.Dir, ".git"): resolved(t, filepath.Join(work.Dir, ".git")),
	}
	for dir, path := range opened {
		r, err := Open(dir)
		if err != nil {
			t.Errorf("Open(%q): %v", dir, err)
			continue
		}
		if r.Path() != path {
			t.Errorf("Open(%q).Path() = %q, want %q", dir, r.Path(), path)
		}
	}

	for _, dir := range []string{root, filepath.Join(root, "missing"), work.Dir, filepath.Join(bare, "HEAD")} {
		if r, err := Open(dir); err == nil {
			t.Errorf("Open(%q) = %q, want an error", dir, r.Path())
		}
	}
}

func TestOpenAsFind(t *testing.T) {
	t.Parallel()
	found := newRepo(t)
	opened, err := Open(found.Path())
	if err != nil {
		t.Fatal(err)
	}
	if opened.fetchTimeout != found.fetchTimeout || opened.lockWait != found.lockWait {
		t.Errorf("Open limits are %v and %v, Find's are %v and %v",
			opened.fetchTimeout, opened.lockWait, found.fetchTimeout, found.lockWait)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	app := relaytest.NewBare(t, filepath.Join(root, "Medprev", "app.git"))
	tool := relaytest.NewBare(t, filepath.Join(root, "lmarqs", "tool.git"))
	relaytest.NewBare(t, filepath.Join(root, "top.git"))
	owner := t.TempDir()
	relaytest.NewBare(t, filepath.Join(owner, "far.git"))
	links := map[string]string{
		// A second way to each of two repositories, and the only one to a third.
		filepath.Join(root, "Medprev", "alias.git"): app,
		filepath.Join(root, "other"):                filepath.Dir(tool),
		filepath.Join(root, "linked"):               owner,
	}
	for link, target := range links {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{"Medprev/file.git", "Medprev/notes", "stray"} {
		if err := os.WriteFile(filepath.Join(root, file), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "Medprev", "plain"), 0o755); err != nil {
		t.Fatal(err)
	}

	repos, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range repos {
		paths = append(paths, r.Path())
		if r.fetchTimeout != defaultFetchTimeout || r.lockWait != defaultLockWait {
			t.Errorf("%s has limits %v and %v", r.Path(), r.fetchTimeout, r.lockWait)
		}
	}
	// Each directory once: alias.git sorts before app.git, lmarqs before other.
	want := []string{
		filepath.Join(root, "Medprev", "alias.git"),
		filepath.Join(root, "linked", "far.git"),
		tool,
	}
	if !slices.Equal(paths, want) {
		t.Errorf("List = %q, want %q", paths, want)
	}

	if _, err := List(filepath.Join(root, "missing")); err == nil {
		t.Error("List of a missing root succeeded")
	}
}

func TestUnlock(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	first, second := openLock(t, r), openLock(t, r)
	if err := lockWithin(first, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := lockWithin(second, 10*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock = %v, want ErrLocked", err)
	}
	if err := first.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := lockWithin(second, time.Second); err != nil {
		t.Errorf("lock after Unlock: %v", err)
	}
	// The file stays open, to be locked again.
	if _, err := first.file.Stat(); err != nil {
		t.Errorf("Unlock closed the file: %v", err)
	}
}

func TestLimitFetch(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.LimitFetch(0)
	if r.fetchTimeout != 30*time.Second {
		t.Errorf("LimitFetch(0) made the limit %v, want 30s", r.fetchTimeout)
	}
	r.LimitFetch(2 * time.Second)
	if r.fetchTimeout != 2*time.Second {
		t.Errorf("LimitFetch(2s) made the limit %v", r.fetchTimeout)
	}
}

func resolved(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}
