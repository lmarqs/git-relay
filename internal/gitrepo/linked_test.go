package gitrepo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// linkedRoot is a root with the repository real/app and links to it, to one
// outside the root and to nothing.
func linkedRoot(t *testing.T) (root, outside string) {
	t.Helper()
	root, outside = t.TempDir(), t.TempDir()
	relaytest.NewBare(t, filepath.Join(root, "real", "app.git"))
	relaytest.NewBare(t, filepath.Join(outside, "app.git"))
	link(t, "real", filepath.Join(root, "owner-inside"))
	link(t, outside, filepath.Join(root, "owner-outside"))
	link(t, "gone", filepath.Join(root, "owner-gone"))
	link(t, "app.git", filepath.Join(root, "real", "inside.git"))
	link(t, filepath.Join(outside, "app.git"), filepath.Join(root, "real", "outside.git"))
	link(t, "gone.git", filepath.Join(root, "real", "gone.git"))
	return root, outside
}

func TestFindRefusesALink(t *testing.T) {
	t.Parallel()
	root, _ := linkedRoot(t)
	for _, name := range []string{
		"owner-inside/app", "owner-outside/app", "OWNER-OUTSIDE/APP", "owner-gone/app",
		// Nobody looks into the link's target to tell whether it has the repository.
		"owner-inside/none", "owner-outside/none",
		"real/inside", "real/outside", "REAL/OUTSIDE", "real/gone",
	} {
		if r, err := Find(root, name); !errors.Is(err, ErrLinked) || errors.Is(err, ErrNotFound) {
			t.Errorf("Find(%q) = %v, %v; want ErrLinked", name, r, err)
		}
	}
	if _, err := Find(root, "real/none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Find of a missing repository = %v, want ErrNotFound", err)
	}
}

func TestFindBesideALinkOfAnotherCase(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	relaytest.NewBare(t, filepath.Join(outside, "app.git"))
	app := relaytest.NewBare(t, filepath.Join(root, "acme", "app.git"))
	if _, err := os.Stat(filepath.Join(root, "Acme")); err == nil {
		t.Skip("the filesystem folds case, so no two entries differ only in case")
	}
	link(t, outside, filepath.Join(root, "Acme"))
	link(t, app, filepath.Join(root, "acme", "App.git"))
	link(t, app, filepath.Join(root, "acme", "Only.git"))

	for _, name := range []string{"acme/app", "ACME/app", "acme/APP", "ACME/APP"} {
		if r, err := Find(root, name); err != nil || r.Path() != app {
			t.Errorf("Find(%q) = %v, %v; want %q", name, r, err, app)
		}
	}
	for _, name := range []string{
		"Acme/app", "Acme/APP", "Acme/none", "ACME/none", "acme/App", "acme/only", "acme/Only",
	} {
		if r, err := Find(root, name); !errors.Is(err, ErrLinked) {
			t.Errorf("Find(%q) = %v, %v; want ErrLinked", name, r, err)
		}
	}
	// The client named the real owner, which does not have it.
	if r, err := Find(root, "acme/none"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Find below the real owner = %v, %v; want ErrNotFound", r, err)
	}
}

func TestListLeavesOutLinks(t *testing.T) {
	t.Parallel()
	root, _ := linkedRoot(t)

	want := []string{filepath.Join(root, "real", "app.git")}
	if got := listedPaths(t, root); !slices.Equal(got, want) {
		t.Errorf("List = %q, want %q", got, want)
	}
}

func TestAddWritesThroughNoLink(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"owner-inside/new", "owner-outside/new", "owner-gone/new", "real/inside", "real/outside", "real/gone",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root, outside := linkedRoot(t)
			before, beforeOutside := tree(t, root), tree(t, outside)

			r, err := Add(context.Background(), root, name, addedURL, func(*Repo) error { return nil })

			if r != nil || !errors.Is(err, ErrLinked) {
				t.Errorf("Add = %v, %v, want ErrLinked", r, err)
			}
			if after := tree(t, root); !slices.Equal(after, before) {
				t.Errorf("the root holds %q, want %q", after, before)
			}
			if after := tree(t, outside); !slices.Equal(after, beforeOutside) {
				t.Errorf("outside the root there is %q, want %q", after, beforeOutside)
			}
		})
	}
}

func TestTheRootMayBeALink(t *testing.T) {
	t.Parallel()
	target := t.TempDir()
	relaytest.NewBare(t, filepath.Join(target, "acme", "app.git"))
	root := filepath.Join(t.TempDir(), "root")
	link(t, target, root)
	app, api := filepath.Join(root, "acme", "app.git"), filepath.Join(root, "acme", "api.git")

	if r, err := Find(root, "acme/app"); err != nil || r.Path() != app {
		t.Errorf("Find = %v, %v, want %q", r, err, app)
	}
	if r, err := Add(context.Background(), root, "acme/api", addedURL, func(*Repo) error { return nil }); err != nil ||
		r.Path() != api {
		t.Errorf("Add = %v, %v, want %q", r, err, api)
	}
	if got, want := listedPaths(t, root), []string{api, app}; !slices.Equal(got, want) {
		t.Errorf("List = %q, want %q", got, want)
	}
}
