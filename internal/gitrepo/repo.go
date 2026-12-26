// Package gitrepo connects git-relay to one bare repository through system git.
package gitrepo

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ErrNotFound says that no repository has the name asked for.
var ErrNotFound = errors.New("no such repository")

const (
	defaultFetchTimeout = 30 * time.Second
	defaultLockWait     = 150 * time.Second
)

var (
	ownerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	repoName  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// Repo is one bare repository.
type Repo struct {
	dir                    string
	fetchTimeout, lockWait time.Duration
}

// Find returns the repository <root>/OWNER/REPO.git that name, OWNER/REPO with
// an optional .git, stands for. GitHub's names ignore case, so it does too.
func Find(root, name string) (*Repo, error) {
	owner, repo, _ := strings.Cut(strings.TrimSuffix(name, ".git"), "/")
	if !ownerName.MatchString(owner) || !repoName.MatchString(repo) || strings.Contains(name, "..") {
		return nil, ErrNotFound
	}
	for _, ownerDir := range subdirectories(root, owner) {
		if dirs := subdirectories(ownerDir, repo+".git"); len(dirs) > 0 {
			return &Repo{dir: dirs[0], fetchTimeout: defaultFetchTimeout, lockWait: defaultLockWait}, nil
		}
	}
	return nil, ErrNotFound
}

// Path is the bare repository's directory.
func (r *Repo) Path() string { return r.dir }

// subdirectories returns the directories in dir, symlinked ones included, that
// are called name in any case, the one spelled exactly so first.
func subdirectories(dir, name string) []string {
	// An unreadable directory holds no repository that could be served.
	entries, _ := os.ReadDir(dir)
	var found []string
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), name) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			continue
		}
		if entry.Name() == name {
			found = append([]string{path}, found...)
		} else {
			found = append(found, path)
		}
	}
	return found
}
