package gitrepo

import (
	"context"
	"errors"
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
// Add returns that one's repository.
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
	err = os.Rename(dir, final)
	if err == nil {
		return repoAt(final), nil
	}
	if first, missing := Find(root, name); missing == nil {
		return first, nil
	}
	if made {
		// It stays when another request has put something in it.
		_ = os.Remove(owner)
	}
	return nil, err
}
