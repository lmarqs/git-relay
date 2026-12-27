package gitrepo

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/worker/internal/relaytest"
)

func policyPath(r *Repo) string { return filepath.Join(r.Path(), "publish-policy") }

// publishRefs reads every value, the ones doltPolicy leaves out included.
func publishRefs(t *testing.T, r *Repo) []string {
	t.Helper()
	out := relaytest.Git(t, r.Path(), "config", "--file", policyPath(r), "-z", "--get-all", "worker.publishRef")
	// Each value ends in a NUL.
	return strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
}

func editPolicy(t *testing.T, r *Repo, add, remove []string) {
	t.Helper()
	if err := r.EditPolicy(context.Background(), add, remove); err != nil {
		t.Fatalf("EditPolicy(%q, %q): %v", add, remove, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func assertNoTemporaryPolicy(t *testing.T, r *Repo) {
	t.Helper()
	left, err := filepath.Glob(filepath.Join(r.Path(), "publish-policy.*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("temporary files left: %q", left)
	}
}

func TestEditPolicy(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	editPolicy(t, r, []string{"refs/dolt/data"}, nil)
	assertRefs := func(want ...string) {
		t.Helper()
		if got := publishRefs(t, r); !slices.Equal(got, want) {
			t.Errorf("policy = %q, want %q", got, want)
		}
	}

	editPolicy(t, r, []string{"refs/dolt/"}, []string{"refs/dolt/data"})
	assertRefs("refs/dolt/")
	editPolicy(t, r, []string{"refs/dolt/"}, nil)
	assertRefs("refs/dolt/")
	editPolicy(t, r, nil, []string{"refs/dolt/data"})
	assertRefs("refs/dolt/")

	relaytest.Git(t, r.Path(), "config", "--file", policyPath(r), "--add", "worker.publishRef", "refs/tags/v1")
	editPolicy(t, r, nil, []string{"refs/tags/v1"})
	assertRefs("refs/dolt/")

	err := r.EditPolicy(context.Background(), []string{"refs/dolt/a..b"}, nil)
	if err == nil || err.Error() != "invalid ref pattern: refs/dolt/a..b" {
		t.Errorf("EditPolicy of a..b = %v", err)
	}
	assertRefs("refs/dolt/")

	info, err := os.Stat(policyPath(r))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("policy mode = %o, want 644", info.Mode().Perm())
	}
	assertNoTemporaryPolicy(t, r)
}

func TestEditPolicyIsAllOrNothing(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	editPolicy(t, r, []string{"refs/dolt/data"}, nil)
	before := readFile(t, policyPath(r))

	refused := []struct {
		add, remove []string
		message     string
	}{
		{[]string{"refs/dolt/", "refs/tags/x"}, nil, "unsupported publish ref: refs/tags/x"},
		{[]string{"refs/dolt/"}, []string{"refs/heads/main"}, "unsupported publish ref: refs/heads/main"},
		{[]string{"refs/dolt/"}, []string{"refs/tags/a..b"}, "invalid ref pattern: refs/tags/a..b"},
	}
	for _, c := range refused {
		err := r.EditPolicy(context.Background(), c.add, c.remove)
		if err == nil || err.Error() != c.message {
			t.Errorf("EditPolicy(%q, %q) = %v, want %q", c.add, c.remove, err, c.message)
		}
		if after := readFile(t, policyPath(r)); after != before {
			t.Errorf("EditPolicy(%q, %q) changed the policy to %q", c.add, c.remove, after)
		}
		assertNoTemporaryPolicy(t, r)
	}
}

func TestEditPolicyLeavesAMalformedPolicyAlone(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	const malformed = "[worker\n"
	if err := os.WriteFile(policyPath(r), []byte(malformed), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := r.EditPolicy(context.Background(), []string{"refs/dolt/data"}, nil); err == nil {
		t.Error("no error")
	}
	if after := readFile(t, policyPath(r)); after != malformed {
		t.Errorf("policy = %q, want it unchanged", after)
	}
	assertNoTemporaryPolicy(t, r)
}

func TestEditPolicyWaitsForTheLock(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	if err := Lock(openLock(t, r), time.Second); err != nil {
		t.Fatal(err)
	}
	r.lockWait = 100 * time.Millisecond

	if err := r.EditPolicy(context.Background(), []string{"refs/dolt/data"}, nil); !errors.Is(err, ErrLocked) {
		t.Errorf("EditPolicy = %v, want ErrLocked", err)
	}
	if _, err := os.Stat(policyPath(r)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the policy was written: %v", err)
	}
}

func TestEditPolicyStopsWaitingWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	if err := Lock(openLock(t, r), time.Second); err != nil {
		t.Fatal(err)
	}
	r.lockWait = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(100*time.Millisecond, cancel)

	start := time.Now()
	err := r.EditPolicy(ctx, []string{"refs/dolt/data"}, nil)

	if waited := time.Since(start); !errors.Is(err, context.Canceled) || waited > 10*time.Second {
		t.Errorf("EditPolicy = %v after %v, want context.Canceled", err, waited)
	}
	if _, err := os.Stat(policyPath(r)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the policy was written: %v", err)
	}
}

func TestDoltPolicy(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	assertPolicy := func(want ...string) {
		t.Helper()
		got, err := r.doltPolicy(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("doltPolicy = %q, want %q", got, want)
		}
	}

	assertPolicy()
	for _, pattern := range []string{"refs/dolt/data", "refs/tags/v1", "refs/dolt/x/"} {
		relaytest.Git(t, r.Path(), "config", "--file", policyPath(r), "--add", "worker.publishRef", pattern)
	}
	assertPolicy("refs/dolt/data", "refs/dolt/x/")

	if err := os.WriteFile(policyPath(r), []byte("[worker\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.doltPolicy(context.Background()); err == nil {
		t.Error("no error for a malformed policy")
	}
}

// git config answers "no" to a file it cannot read, as to an absent value. A
// directory cannot be read even by root.
func TestUnreadablePolicyIsAnError(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	if err := os.Mkdir(policyPath(r), 0o755); err != nil {
		t.Fatal(err)
	}

	if got, err := r.doltPolicy(context.Background()); err == nil {
		t.Errorf("doltPolicy = %q, want an error", got)
	}
	if err := r.EditPolicy(context.Background(), []string{"refs/dolt/data"}, nil); err == nil {
		t.Error("EditPolicy: no error")
	}
	assertNoTemporaryPolicy(t, r)
}
