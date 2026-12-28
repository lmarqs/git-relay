package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Unadded returns the name, OWNER/REPO in lower case, that a repository Find
// does not have gets: GitHub ignores case, and the client chose the spelling.
func Unadded(name string) (string, bool) {
	owner, repo, _ := strings.Cut(name, "/")
	// Checked as spelled: some letters outside ASCII lower into ASCII.
	if !named(owner, repo) {
		return "", false
	}
	lower := strings.ToLower(name)
	// GitHub drops a .git at the end, and would take the name for another's.
	if strings.HasSuffix(lower, ".git") {
		return "", false
	}
	return lower, true
}

// Add makes the repository <root>/name.git that mirrors url, name being what
// Unadded returned. fill brings it up to date where neither Find nor List sees
// it. Nothing is left when fill fails or ctx ends. When another Add was first,
// Add returns that one's repository. Where the owner or the repository is a
// symbolic link, it fails with ErrLinked.
func Add(ctx context.Context, root, name, url string, fill func(*Repo) error) (added *Repo, err error) {
	// No owner's name begins with a dot.
	temporary, err := os.MkdirTemp(root, ".adding-*")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(temporary)) }()

	// Not temporary itself, which MkdirTemp closes to the publisher daemon.
	r := repoAt(filepath.Join(temporary, "new.git"))
	if _, err := newGitCommand(ctx, "git", "init", "init", "--quiet", "--bare", r.dir).run(); err != nil {
		return nil, err
	}
	if _, err := r.git(ctx, "config", "remote.github.url", url); err != nil {
		return nil, err
	}
	if err := fill(r); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return place(r.dir, root, name)
}

// place renames the repository at dir to <root>/name.git.
func place(dir, root, name string) (*Repo, error) {
	final := filepath.Join(root, filepath.FromSlash(name)+".git")
	owner := filepath.Dir(final)
	err := os.Mkdir(owner, 0o755)
	made := err == nil
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	// Only the git user could put a link there between this and the rename.
	entry, err := os.Lstat(owner)
	if err != nil {
		return nil, err
	}
	if entry.Mode()&fs.ModeSymlink != 0 {
		return nil, ErrLinked
	}
	// It replaces no link at final: rename(2) follows none, and puts no directory
	// in the place of one.
	err = os.Rename(dir, final)
	if err == nil {
		return repoAt(final), nil
	}
	first, missing := Find(root, name)
	if missing == nil {
		return first, nil
	}
	if made {
		// It stays when another request has put something in it.
		_ = os.Remove(owner)
	}
	if errors.Is(missing, ErrLinked) {
		return nil, fmt.Errorf("%w: %w", missing, err)
	}
	return nil, err
}
