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

	"github.com/lmarqs/git-relay/internal/relaytest"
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
	if err := r.EditPolicy(context.Background(), PolicyEdit{Add: add, Remove: remove}); err != nil {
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

	err := r.EditPolicy(context.Background(), PolicyEdit{Add: []string{"refs/dolt/a..b"}})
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
		err := r.EditPolicy(context.Background(), PolicyEdit{Add: c.add, Remove: c.remove})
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

	if err := r.EditPolicy(context.Background(), PolicyEdit{Add: []string{"refs/dolt/data"}}); err == nil {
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
	takeLock(t, r)
	r.lockWait = 100 * time.Millisecond

	if err := r.EditPolicy(context.Background(), PolicyEdit{Add: []string{"refs/dolt/data"}}); !errors.Is(err, ErrLocked) {
		t.Errorf("EditPolicy = %v, want ErrLocked", err)
	}
	if _, err := os.Stat(policyPath(r)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the policy was written: %v", err)
	}
}

func TestEditPolicyStopsWaitingWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	takeLock(t, r)
	r.lockWait = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(time.Second, cancel)

	start := time.Now()
	err := r.EditPolicy(ctx, PolicyEdit{Add: []string{"refs/dolt/data"}})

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
	if got, err := r.protectedPaths(context.Background(), policyPath(r)); err == nil {
		t.Errorf("protectedPaths = %q, want an error", got)
	}
	if err := r.EditPolicy(context.Background(), PolicyEdit{Add: []string{"refs/dolt/data"}}); err == nil {
		t.Error("EditPolicy: no error")
	}
	assertNoTemporaryPolicy(t, r)
}

func TestProtectedPaths(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	edit := func(protect, unprotect []string) {
		t.Helper()
		if err := r.EditPolicy(context.Background(), PolicyEdit{Protect: protect, Unprotect: unprotect}); err != nil {
			t.Fatalf("protect %q, unprotect %q: %v", protect, unprotect, err)
		}
	}
	assertProtected := func(want ...string) {
		t.Helper()
		s, err := r.Snapshot(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.ProtectedPaths, want) {
			t.Errorf("ProtectedPaths = %q, want %q", s.ProtectedPaths, want)
		}
	}

	assertProtected(".github")
	// A policy that says nothing of paths, as every one before them, keeps the default.
	editPolicy(t, r, []string{"refs/dolt/data"}, nil)
	assertProtected(".github")

	edit([]string{"infra/", "CODEOWNERS", "infra"}, nil)
	assertProtected(".github", "infra", "CODEOWNERS")
	edit(nil, []string{".github/", "never-protected"})
	assertProtected("infra", "CODEOWNERS")
	edit(nil, []string{"infra", "CODEOWNERS"})
	assertProtected()
	// Editing the refs leaves the paths as they are.
	editPolicy(t, r, []string{"refs/dolt/x"}, nil)
	assertProtected()

	edit([]string{".github"}, nil)
	assertProtected(".github")
	if content := readFile(t, policyPath(r)); strings.Contains(content, "protectedPath") {
		t.Errorf("the default is written down: %q", content)
	}
}

func TestProtectedPathsAreFromTheRoot(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	for _, path := range []string{"", "/", ".", "..", "/etc", "../x", "a/../b", "./a", "a//b", "a\nb"} {
		for _, edit := range []PolicyEdit{{Protect: []string{"ok", path}}, {Unprotect: []string{path}}} {
			if err := r.EditPolicy(context.Background(), edit); err == nil || !strings.Contains(err.Error(), "invalid path: ") {
				t.Errorf("EditPolicy(%q) = %v, want an invalid path", edit, err)
			}
		}
	}
	if _, err := os.Stat(policyPath(r)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a refused edit wrote a policy: %v", err)
	}
}

// A policy that somebody damaged must not leave less protected than it says.
func TestADamagedPolicyProtectsWhatItSaysOrFails(t *testing.T) {
	t.Parallel()
	for content, want := range map[string]string{
		"[worker]\n\tprotectedPath\n":                               "",
		"[worker]\n\tprotectedPath =\n":                             "",
		"[worker]\n\tprotectedPath = infra\n\tprotectedPath = \\\n": "",
		"[worker]\n\tprotectedPath = /infra\n":                      "",
		"[worker]\n\tprotectedPath = \x00infra\n":                   "",
		"[worker]\n\tunprotectedPath\n":                             "",
		"[worker]\n\tunprotectedPath =\n":                           "",
		"[worker]\n\tprotectedPath = infra/\n":                      ".github infra",
		"[Worker]\n\tPROTECTEDPATH = infra\n":                       ".github infra",
		"[worker]\n\tunprotectedPath = infra\n":                     ".github",
		"[worker]\n\tunprotectedPath = .github/\n":                  "none",
	} {
		r := newRepo(t)
		if err := os.WriteFile(policyPath(r), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := r.Snapshot(context.Background())
		got := strings.Join(s.ProtectedPaths, " ")
		if err == nil && got == "" {
			got = "none"
		}
		if (err != nil) != (want == "") || got != want {
			t.Errorf("with %q: %q, %v; want %q", content, got, err, want)
		}
	}
	r := newRepo(t)
	if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), policyPath(r)); err != nil {
		t.Fatal(err)
	}
	if s, err := r.Snapshot(context.Background()); err == nil {
		t.Errorf("with a link to nothing: %q, want an error", s.ProtectedPaths)
	}
	if err := r.EditPolicy(context.Background(), PolicyEdit{Add: []string{"refs/dolt/data"}}); err == nil {
		t.Error("an edit replaced a link to nothing")
	}
}
