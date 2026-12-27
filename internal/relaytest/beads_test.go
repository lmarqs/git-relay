//go:build beads

// bd sync against a relay, with the real bd:
//
//	mise x -- go test -tags beads -run Beads -v -count=1 ./internal/relaytest
//
// Every store is the test's own, under its temporary directories, and bd gets an
// environment built from nothing, so that no other store can be reached.
package relaytest_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

const beadsVersion = "1.4.0"

// Found before TestMain hides the HOME that mise is configured in.
var beadsBinary, beadsBinaryErr = exec.Command("mise", "which", "bd").Output()

// store is a Beads database of its own, syncing through the relay.
type store struct {
	t         *testing.T
	s         *server
	bd        string
	dir, home string
}

func newStore(t *testing.T, s *server) *store {
	t.Helper()
	if beadsBinaryErr != nil {
		t.Fatalf("mise which bd: %v", beadsBinaryErr)
	}
	b := &store{t: t, s: s, bd: strings.TrimSpace(string(beadsBinary)), dir: t.TempDir(), home: t.TempDir()}
	config := "[user]\n\tname = Beads Test\n\temail = beads@example.test\n[init]\n\tdefaultBranch = main\n"
	if err := os.WriteFile(filepath.Join(b.home, ".gitconfig"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	relaytest.Git(t, b.dir, "init", "-q", "-b", "main")
	if version, code := b.run("version"); code != 0 || !strings.Contains(version, "bd version "+beadsVersion) {
		t.Fatalf("%s is not bd %s: %s", b.bd, beadsVersion, version)
	}
	return b
}

func (b *store) run(args ...string) (output string, exit int) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.bd, args...)
	cmd.Dir = b.dir
	cmd.Env = []string{
		// Its own directory first, for whatever bd runs as "bd".
		"PATH=" + filepath.Dir(b.bd) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + b.home,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_SSH_COMMAND=" + quote(b.s.shim),
		"GIT_SSH_VARIANT=simple",
		"BD_NON_INTERACTIVE=1",
	}
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if err != nil && !errors.As(err, &exited) {
		b.t.Fatalf("bd %q: %v\n%s", args, err, out)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

// must runs bd, which has to succeed, and logs how long it took.
func (b *store) must(name string, args ...string) string {
	b.t.Helper()
	started := time.Now()
	out, code := b.run(args...)
	if code != 0 {
		b.t.Fatalf("%s: bd %q exited %d:\n%s", name, args, code, out)
	}
	b.t.Logf("%s: bd %s took %v", name, strings.Join(args, " "), time.Since(started).Round(10*time.Millisecond))
	return out
}

// started checks that the store is the one under the test's own directory.
func (b *store) started() {
	b.t.Helper()
	dir, err := filepath.EvalSymlinks(b.dir)
	if err != nil {
		b.t.Fatal(err)
	}
	where := b.must("where", "where")
	if !strings.Contains(where, dir) && !strings.Contains(where, b.dir) {
		b.t.Fatalf("bd uses a store outside %s:\n%s", b.dir, where)
	}
}

func (b *store) holds(name string, titles ...string) {
	b.t.Helper()
	list, code := b.run("list")
	for _, title := range titles {
		if code != 0 || !strings.Contains(list, title) {
			b.t.Errorf("%s lacks %q:\n%s", name, title, list)
		}
	}
}

func TestBeadsSyncThroughTheRelay(t *testing.T) {
	s := newServer(t)
	s.optIn("refs/dolt/data")
	published := func() string { return objectAt(t, s.upstream, "refs/dolt/data") }
	init := []string{"init", "--prefix", "rt", "--non-interactive", "--skip-agents", "--skip-hooks"}

	first := newStore(t, s)
	first.must("first store", init...)
	first.started()
	first.must("first store", "dolt", "remote", "add", "origin", "worker-1@relay:o/r.git")
	first.must("first store", "dolt", "push")
	if published() == "" {
		t.Fatal("the first push did not reach the upstream")
	}

	second := newStore(t, s)
	// The /./ keeps the path relative to the git root, as the server's addresses are.
	second.must("second store", append(init, "--remote", "git+ssh://worker-2@relay/./o/r.git")...)
	second.started()

	before := published()
	second.must("second store", "create", "from the second store")
	second.must("second store", "sync", "--no-adopt")
	between := published()
	first.must("first store", "create", "from the first store")
	first.must("first store", "sync", "--no-adopt")
	after := published()
	if before == between || between == after {
		t.Errorf("the upstream's refs/dolt/data went %s, %s, %s; each sync should change it", before, between, after)
	}
	if relay := objectAt(t, s.repo, "refs/dolt/data"); relay != after {
		t.Errorf("the relay has %s and the upstream %s", relay, after)
	}
	first.holds("the first store", "from the first store", "from the second store")
	second.must("second store", "sync", "--no-adopt")
	second.holds("the second store", "from the first store", "from the second store")

	// An issue of its own, so that sync has something to push.
	first.must("first store", "create", "while the upstream is down")
	// An upstream that never answers: the worst way to be down, which takes the
	// whole of the refresh's limit.
	upstream := newSilent(t)
	relaytest.Git(t, s.repo, "config", "remote.github.url", upstream.url)
	started := time.Now()
	out, code := first.run("sync", "--no-adopt")
	took := time.Since(started)
	t.Logf("upstream down: bd sync exited %d after %v:\n%s", code, took.Round(10*time.Millisecond), out)
	if code != 1 || took >= time.Minute {
		t.Errorf("bd sync with the upstream down exited %d after %v, want 1 in under a minute", code, took)
	}
	if upstream.count.Load() == 0 || !strings.Contains(out, "cannot reach the upstream") {
		t.Errorf("bd sync failed for another reason, with %d connections to the upstream:\n%s", upstream.count.Load(), out)
	}
}
