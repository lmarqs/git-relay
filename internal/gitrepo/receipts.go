package gitrepo

// The Bash publisher queues a worker's tip under refs/vetted/heads, and keeps a
// receipt of what it has published of each branch. git-publish has still to push
// a queued tip that no receipt holds, and git-pre-receive takes a worker's tag
// only on a commit that a receipt of a queued branch holds.

import (
	"context"
	"crypto/sha1"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/lmarqs/worker/internal/relay"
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

// restorePublisherRecords queues, with a receipt, exactly the worker branches
// that s has: nothing is left to publish, and they stay recognized as published.
func (r *Repo) restorePublisherRecords(ctx context.Context, s relay.Snapshot) error {
	current, err := r.refs(ctx, strings.TrimSuffix(queuePrefix, "/"))
	if err != nil {
		return err
	}
	// The receipts first: a run cut short still finds in the queue the branches
	// whose receipts are to go.
	want := map[string]string{}
	for branch, object := range s.Agents {
		want[queuedHeads+branch] = object
		if err := r.writeReceipt(branch, object); err != nil {
			return err
		}
	}
	for ref := range current {
		if _, kept := want[ref]; !kept {
			if err := r.removeReceipt(strings.TrimPrefix(ref, queuedHeads)); err != nil {
				return err
			}
		}
	}
	return r.makeRefs(ctx, current, want, func(string) bool { return true })
}

func (r *Repo) writeReceipt(branch, object string) error {
	path, err := r.receipt(branch)
	if err != nil {
		return err
	}
	// git-publish makes the directory on its first pass, which may not have come.
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	draft, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	// Finds nothing to remove once the draft has been renamed.
	defer os.Remove(draft.Name())
	_, err = fmt.Fprintln(draft, object)
	// git-publish reads it as another user, and a temporary file is private.
	if err := errors.Join(err, draft.Chmod(0o644), draft.Close()); err != nil {
		return err
	}
	return os.Rename(draft.Name(), path)
}

func (r *Repo) removeReceipt(branch string) error {
	path, err := r.receipt(branch)
	if err != nil {
		return err
	}
	if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
