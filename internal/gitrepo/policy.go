package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// The policy is a Git config file whose values are the refs the repo publishes.
const (
	policyFile = "publish-policy"
	policyKey  = "worker.publishRef"

	doltPatternPrefix = "refs/dolt/"
	tagPatternPrefix  = "refs/tags/"
)

// EditPolicy adds and removes publish patterns, all of them or none.
func (r *Repo) EditPolicy(add, remove []string) error {
	ctx := context.Background()
	if err := r.checkPatterns(ctx, add, doltPatternPrefix); err != nil {
		return err
	}
	// Old policies hold tag patterns, which can only be removed.
	if err := r.checkPatterns(ctx, remove, doltPatternPrefix, tagPatternPrefix); err != nil {
		return err
	}

	lock, err := r.OpenLock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := Lock(lock, r.lockWait); err != nil {
		return err
	}
	return r.rewritePolicy(ctx, add, remove)
}

func (r *Repo) checkPatterns(ctx context.Context, patterns []string, prefixes ...string) error {
	for _, pattern := range patterns {
		if !slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(pattern, prefix) }) {
			return fmt.Errorf("unsupported publish ref: %s", pattern)
		}
		ref := pattern
		if strings.HasSuffix(ref, "/") {
			ref += "ref"
		}
		_, err := r.git(ctx, "check-ref-format", ref)
		switch {
		case saidNo(err):
			return fmt.Errorf("invalid ref pattern: %s", pattern)
		case err != nil:
			return err
		}
	}
	return nil
}

// rewritePolicy edits a copy and renames it over the policy, so that a failure
// leaves the policy as it was.
func (r *Repo) rewritePolicy(ctx context.Context, add, remove []string) error {
	policy := filepath.Join(r.dir, policyFile)
	draft, err := copyToTemporary(policy)
	if err != nil {
		return err
	}
	// Finds nothing to remove once the draft has been renamed.
	defer os.Remove(draft)

	for _, pattern := range add {
		if err := r.addPattern(ctx, draft, pattern); err != nil {
			return err
		}
	}
	for _, pattern := range remove {
		if err := r.removePattern(ctx, draft, pattern); err != nil {
			return err
		}
	}
	// Others than the owner read the policy, and a temporary file is private.
	if err := os.Chmod(draft, 0o644); err != nil {
		return err
	}
	return os.Rename(draft, policy)
}

func (r *Repo) addPattern(ctx context.Context, file, pattern string) error {
	held, err := r.holdsPattern(ctx, file, pattern)
	// Git would add a second copy of a value the file holds.
	if err != nil || held {
		return err
	}
	_, err = r.git(ctx, "config", "--file", file, "--add", policyKey, pattern)
	return err
}

func (r *Repo) removePattern(ctx context.Context, file, pattern string) error {
	held, err := r.holdsPattern(ctx, file, pattern)
	// Git fails to unset a value the file lacks.
	if err != nil || !held {
		return err
	}
	_, err = r.git(ctx, "config", "--file", file, "--fixed-value", "--unset-all", policyKey, pattern)
	return err
}

func (r *Repo) holdsPattern(ctx context.Context, file, pattern string) (bool, error) {
	_, err := r.git(ctx, "config", "--file", file, "--fixed-value", "--get-all", policyKey, pattern)
	if saidNo(err) {
		return false, nil
	}
	return err == nil, err
}

// copyToTemporary copies path, which may not exist yet, to a new file beside it.
func copyToTemporary(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*")
	if err != nil {
		return "", err
	}
	_, err = f.Write(content)
	if err = errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// doltPolicy returns the patterns that opt Dolt refs in.
func (r *Repo) doltPolicy(ctx context.Context) ([]string, error) {
	policy := filepath.Join(r.dir, policyFile)
	// git config answers "no" to a file it cannot read, and a refresh deletes the
	// Dolt refs that nothing opts in: only a missing policy may read as empty.
	if _, err := os.ReadFile(policy); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	out, err := r.git(ctx, "config", "--file", policy, "-z", "--get-all", policyKey)
	// An empty policy opts nothing in either.
	if saidNo(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(strings.Split(out, "\x00"), func(pattern string) bool {
		return !strings.HasPrefix(pattern, doltPatternPrefix)
	}), nil
}

// saidNo reports whether Git's answer was "no", which it gives as exit code 1.
func saidNo(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}
