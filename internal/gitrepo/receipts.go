package gitrepo

// The Bash publisher queues a worker's tip under refs/vetted/heads, and keeps a
// receipt of what it has published of each branch. git-publish has still to push
// a queued tip that no receipt holds, and git-pre-receive takes a worker's tag
// only on a commit that a receipt of a queued branch holds. Only git-publish
// writes receipts: its user can read the App's key, so git must not steer where
// it writes.

import (
	"crypto/sha1"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	queuedHeads           = queuePrefix + "heads/"
	defaultPublisherState = "/var/lib/git-publish"
)

// UsePublisherState sets where the Bash publisher keeps its receipts; "" keeps
// /var/lib/git-publish.
func (r *Repo) UsePublisherState(dir string) {
	if dir != "" {
		r.publisherState = dir
	}
}

// receipt is the file the scripts name after the repository's physical path and
// the branch.
func (r *Repo) receipt(branch string) (string, error) {
	dir, err := filepath.EvalSymlinks(r.dir)
	if err != nil {
		return "", err
	}
	name := fmt.Sprintf("%x", sha1.Sum([]byte(dir+" "+branch)))
	return filepath.Join(r.publisherState, "marks", name), nil
}

// published reports whether ref is a queued tip that a receipt holds. One that
// cannot be read counts as none, which only keeps a copy too many.
func (r *Repo) published(ref, object string) bool {
	branch, queued := strings.CutPrefix(ref, queuedHeads)
	if !queued {
		return false
	}
	path, err := r.receipt(branch)
	if err != nil {
		return false
	}
	held, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(held)) == object
}
