package gitrepo

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

const addedURL = "https://github.com/acme/api"

func TestUnadded(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"acme/api":     "acme/api",
		"Acme/API":     "acme/api",
		"acme/.github": "acme/.github",
		"api":          "",
		"a/b/c":        "",
		"/api":         "",
		"acme/":        "",
		"-x/api":       "",
		"acme/a..b":    "",
		".adding-1/r":  "",
		// GitHub reads it as acme/api, a name that a rule about acme/api misses.
		"acme/api.git": "",
		"acme/api.GIT": "",
		// The Kelvin sign, which lowers into k.
		"acme/\u212Ait": "",
	} {
		got, ok := Unadded(name)
		if got != want || ok != (want != "") {
			t.Errorf("Unadded(%q) = %q, %t, want %q", name, got, ok, want)
		}
	}
}

// tree lists every path below root.
func tree(t *testing.T, root string) []string {
	t.Helper()
	var paths []string
	err := filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		paths = append(paths, strings.TrimPrefix(path, root))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func listedPaths(t *testing.T, root string) []string {
	t.Helper()
	repos, err := List(root)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, r := range repos {
		paths = append(paths, r.Path())
	}
	return paths
}

func TestAdd(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var filled string

	r, err := Add(context.Background(), root, "acme/api", addedURL, func(r *Repo) error {
		filled = r.Path()
		return os.WriteFile(filepath.Join(r.Path(), "filled"), nil, 0o644)
	})

	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "acme", "api.git")
	if r.Path() != want {
		t.Errorf("Add = %q, want %q", r.Path(), want)
	}
	if !strings.HasPrefix(filled, filepath.Join(root, ".adding-")) {
		t.Errorf("filled %q, want it in an .adding- directory of the root", filled)
	}
	if found, err := Find(root, "Acme/API"); err != nil || found.Path() != want {
		t.Errorf("Find = %v, %v", found, err)
	}
	if got := listedPaths(t, root); !slices.Equal(got, []string{want}) {
		t.Errorf("List = %q", got)
	}
	if got := relaytest.Git(t, want, "config", "remote.github.url"); got != addedURL {
		t.Errorf("remote.github.url = %q", got)
	}
	if _, err := os.Stat(filepath.Join(want, "filled")); err != nil {
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, ".adding-*")); len(left) != 0 {
		t.Errorf("left %q", left)
	}
	// The publisher daemon reads it as another user of the group.
	byHand := relaytest.NewBare(t, filepath.Join(root, "acme", "hand.git"))
	wanted, err := os.Stat(byHand)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Stat(want); err != nil || got.Mode() != wanted.Mode() {
		t.Errorf("mode = %v, %v, want %v", got.Mode(), err, wanted.Mode())
	}
}

func TestAddLeavesNothingWhenItFails(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	for name, c := range map[string]struct {
		fill func(context.CancelFunc, *Repo) error
		want error
	}{
		"a failing fill": {func(context.CancelFunc, *Repo) error { return broken }, broken},
		"an ended context": {func(cancel context.CancelFunc, _ *Repo) error { cancel(); return nil },
			context.Canceled},
		"nothing left to rename": {func(_ context.CancelFunc, r *Repo) error { return os.RemoveAll(r.Path()) },
			fs.ErrNotExist},
	} {
		for _, owner := range []string{"new", "there"} {
			t.Run(name+", owner "+owner, func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				if owner == "there" {
					if err := os.Mkdir(filepath.Join(root, "acme"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				before := tree(t, root)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()

				r, err := Add(ctx, root, "acme/api", addedURL, func(r *Repo) error { return c.fill(cancel, r) })

				if r != nil || !errors.Is(err, c.want) {
					t.Errorf("Add = %v, %v, want %v", r, err, c.want)
				}
				if after := tree(t, root); !slices.Equal(after, before) {
					t.Errorf("the root holds %q, want %q", after, before)
				}
			})
		}
	}
}

func TestAddAtOnce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var inside, done sync.WaitGroup
	inside.Add(2)
	both := make(chan struct{})
	go func() { inside.Wait(); close(both) }()
	// One that fails may never reach fill, where the other would wait for it.
	failing, abandon := context.WithCancel(context.Background())
	defer abandon()
	var added [2]*Repo
	var failed [2]error
	for i := range added {
		done.Add(1)
		go func() {
			defer done.Done()
			added[i], failed[i] = Add(context.Background(), root, "acme/api", addedURL, func(r *Repo) error {
				// Neither sees the other's, nor its own.
				if _, err := Find(root, "acme/api"); !errors.Is(err, ErrNotFound) {
					t.Errorf("Find while adding: %v", err)
				}
				if got := listedPaths(t, root); len(got) != 0 {
					t.Errorf("List while adding = %q", got)
				}
				inside.Done()
				select {
				case <-both:
				case <-failing.Done():
				}
				return nil
			})
			if failed[i] != nil {
				abandon()
			}
		}()
	}
	done.Wait()

	want := filepath.Join(root, "acme", "api.git")
	for i := range added {
		if failed[i] != nil || added[i].Path() != want {
			t.Errorf("Add = %v, %v, want %q", added[i], failed[i], want)
		}
	}
	if got := listedPaths(t, root); !slices.Equal(got, []string{want}) {
		t.Errorf("List = %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(root, ".adding-*")); len(left) != 0 {
		t.Errorf("left %q", left)
	}
}
