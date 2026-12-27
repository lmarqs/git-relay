package gitrepo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// The policy is a Git config file that holds the refs the repo publishes and the
// paths a push may not change.
const (
	policyFile = "publish-policy"
	policyKey  = "worker.publishRef"
	// What it protects beyond defaultProtected, and what of that it does not. A
	// policy that lost a line protects no less than the default.
	protectedKey   = "worker.protectedPath"
	unprotectedKey = "worker.unprotectedPath"

	doltPatternPrefix = "refs/dolt/"
	tagPatternPrefix  = "refs/tags/"
)

// defaultProtected is what a repository protects until its policy says
// otherwise: GitHub runs the workflows in it with the repository's secrets.
var defaultProtected = []string{".github"}

// PolicyEdit is a change to a repository's policy.
type PolicyEdit struct {
	Add, Remove        []string // patterns of the refs it publishes
	Protect, Unprotect []string // paths a push may not change
}

// EditPolicy applies the whole of edit or none of it. It takes the repository's
// lock; its caller holds the settings lock.
func (r *Repo) EditPolicy(ctx context.Context, edit PolicyEdit) error {
	if err := r.checkPatterns(ctx, edit.Add, doltPatternPrefix); err != nil {
		return err
	}
	// Old policies hold tag patterns, which can only be removed.
	if err := r.checkPatterns(ctx, edit.Remove, doltPatternPrefix, tagPatternPrefix); err != nil {
		return err
	}
	for _, paths := range []*[]string{&edit.Protect, &edit.Unprotect} {
		cleaned, err := cleanPaths(*paths)
		if err != nil {
			return err
		}
		*paths = cleaned
	}

	lock, err := r.Lock(ctx)
	if err != nil {
		return err
	}
	defer lock.Close()
	return r.rewritePolicy(ctx, edit)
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
func (r *Repo) rewritePolicy(ctx context.Context, edit PolicyEdit) error {
	policy := filepath.Join(r.dir, policyFile)
	draft, err := copyToTemporary(policy)
	if err != nil {
		return err
	}
	// Finds nothing to remove once the draft has been renamed.
	defer os.Remove(draft)

	for _, pattern := range edit.Add {
		if err := r.addPattern(ctx, draft, pattern); err != nil {
			return err
		}
	}
	for _, pattern := range edit.Remove {
		if err := r.removePattern(ctx, draft, pattern); err != nil {
			return err
		}
	}
	if len(edit.Protect)+len(edit.Unprotect) > 0 {
		if err := r.editProtected(ctx, draft, edit.Protect, edit.Unprotect); err != nil {
			return err
		}
	}
	// Others than the owner read the policy, and a temporary file is private.
	if err := os.Chmod(draft, 0o644); err != nil {
		return err
	}
	return os.Rename(draft, policy)
}

// cleanPaths returns paths as Git names files: from the root, without a slash at
// the end.
func cleanPaths(paths []string) ([]string, error) {
	var cleaned []string
	for _, given := range paths {
		p := strings.TrimSuffix(given, "/")
		if !fs.ValidPath(p) || p == "." || strings.ContainsFunc(p, unicode.IsControl) {
			return nil, fmt.Errorf("invalid path: %q; name a file or directory from the repository's root", given)
		}
		cleaned = append(cleaned, p)
	}
	return cleaned, nil
}

func (r *Repo) editProtected(ctx context.Context, file string, protect, unprotect []string) error {
	paths, err := r.protectedPaths(ctx, file)
	if err != nil {
		return err
	}
	for _, path := range protect {
		if !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	paths = without(paths, unprotect)

	if err := r.setAll(ctx, file, protectedKey, without(paths, defaultProtected)); err != nil {
		return err
	}
	return r.setAll(ctx, file, unprotectedKey, without(defaultProtected, paths))
}

func without(paths, removed []string) []string {
	return slices.DeleteFunc(slices.Clone(paths), func(path string) bool { return slices.Contains(removed, path) })
}

// setAll makes values all that file has for key.
func (r *Repo) setAll(ctx context.Context, file, key string, values []string) error {
	_, err := r.git(ctx, "config", "--file", file, "--get-all", key)
	if err == nil {
		_, err = r.git(ctx, "config", "--file", file, "--unset-all", key)
	} else if saidNo(err) {
		err = nil
	}
	for _, value := range values {
		if err != nil {
			return err
		}
		_, err = r.git(ctx, "config", "--file", file, "--add", key, value)
	}
	return err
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

var errNoPolicy = errors.New("no policy")

func ignoreNoPolicy(err error) error {
	if errors.Is(err, errNoPolicy) {
		return nil
	}
	return err
}

// readPolicy returns what the policy file holds, or errNoPolicy when there is
// none. A link to nothing is no missing policy, but one that was lost.
func readPolicy(file string) ([]byte, error) {
	if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
		return nil, errNoPolicy
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	// Git ends a value at a NUL, so that it could read as an empty one.
	if bytes.IndexByte(content, 0) >= 0 {
		return nil, fmt.Errorf("%s: holds a NUL byte", file)
	}
	return content, nil
}

// copyToTemporary copies path, which may not exist yet, to a new file beside it.
func copyToTemporary(path string) (string, error) {
	content, err := readPolicy(path)
	if ignoreNoPolicy(err) != nil {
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
	content, err := readPolicy(filepath.Join(r.dir, policyFile))
	if err != nil {
		return nil, ignoreNoPolicy(err)
	}
	patterns, err := r.policyValues(ctx, content, policyKey)
	return slices.DeleteFunc(patterns, func(pattern string) bool {
		return !strings.HasPrefix(pattern, doltPatternPrefix)
	}), err
}

// ProtectedBeyondDefault returns the paths that only the repository's policy
// protects.
func (r *Repo) ProtectedBeyondDefault(ctx context.Context) ([]string, error) {
	paths, err := r.protectedPaths(ctx, filepath.Join(r.dir, policyFile))
	return without(paths, defaultProtected), err
}

// protectedPaths returns the paths that the policy in file protects.
func (r *Repo) protectedPaths(ctx context.Context, file string) ([]string, error) {
	// Read once: another policy may replace it between two reads.
	content, err := readPolicy(file)
	if ignoreNoPolicy(err) != nil {
		return nil, err
	}
	var listed [2][]string
	for i, key := range []string{protectedKey, unprotectedKey} {
		values, err := r.policyValues(ctx, content, key)
		if err != nil {
			return nil, err
		}
		// Written by hand, one may be spelled as no changed file's name is.
		if listed[i], err = cleanPaths(values); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", file, key, err)
		}
	}
	protected, unprotected := listed[0], listed[1]
	return append(without(defaultProtected, unprotected), protected...), nil
}

// policyValues returns the values that a policy has for key.
func (r *Repo) policyValues(ctx context.Context, content []byte, key string) ([]string, error) {
	// Git gets what was read: it takes a file that it cannot open, an included one
	// too, for an empty one.
	call := r.command(ctx, "config", "--file", "-", "--no-includes", "-z", "--get-all", key)
	call.cmd.Stdin = bytes.NewReader(content)
	out, err := call.run()
	if saidNo(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", policyFile, err)
	}
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"), nil
}

// saidNo reports whether Git's answer was "no", which it gives as exit code 1.
func saidNo(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}
