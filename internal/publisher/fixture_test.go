package publisher

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// fixture is a relay repository inside the git root, the upstream it publishes
// to outside of it, and the quarantine a push under way leaves its objects in.
type fixture struct {
	t                                                    *testing.T
	base, root, relayRepo, upstream, quarantine, scratch string
	gitPath                                              string // the git its daemon runs
	daemonMade                                           bool   // too late then for shadowGit
}

// newFixture makes repositories of the test's own. Start a test or subtest that
// uses it with t.Parallel(), unless it changes state the whole process shares,
// as t.Setenv and captureLog do, or pauses while the code under test has work to
// do and then checks that something did not happen. A test with a time limit
// checks that what the limit was meant to stop had started.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	base := t.TempDir()
	f := &fixture{
		t:        t,
		base:     base,
		root:     filepath.Join(base, "git"),
		upstream: filepath.Join(base, "o", "r.git"),
		scratch:  filepath.Join(base, "publishing"),
	}
	f.relayRepo = filepath.Join(f.root, "Owner", "Repo.git")
	f.quarantine = filepath.Join(f.relayRepo, "objects", "incoming-test")
	f.initBare(f.relayRepo)
	f.initBare(f.upstream)
	f.mkdir(f.quarantine)
	f.mkdir(f.scratch)
	return f
}

func (f *fixture) mkdir(dir string) {
	f.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
}

// run is a fixture's git command: no one's configuration, and fixed dates so
// that the same commit made in two repositories has one ID.
func (f *fixture) run(env []string, stdin string, args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + f.base, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.test", "GIT_AUTHOR_DATE=2000-01-01T00:00:00Z",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.test", "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
	}, env...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		f.t.Fatalf("git %q: %v\n%s", args, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func (f *fixture) git(repo string, args ...string) string {
	f.t.Helper()
	return f.run(nil, "", append([]string{"--git-dir=" + repo}, args...)...)
}

func (f *fixture) initBare(dir string) {
	f.t.Helper()
	f.run(nil, "", "init", "--bare", "--quiet", "--template=", dir)
}

func (f *fixture) commit(repo string, env []string, message string, parents []string) string {
	f.t.Helper()
	gitDir := "--git-dir=" + repo
	blob := f.run(env, message, gitDir, "hash-object", "-w", "--stdin")
	tree := f.run(env, "100644 blob "+blob+"\tfile\n", gitDir, "mktree")
	args := []string{gitDir, "commit-tree", tree, "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return f.run(env, "", args...)
}

func (f *fixture) quarantineEnv() []string {
	return []string{
		"GIT_OBJECT_DIRECTORY=" + f.quarantine,
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + filepath.Join(f.relayRepo, "objects"),
	}
}

// quarantined makes a commit whose objects only the quarantine holds.
func (f *fixture) quarantined(message string, parents ...string) string {
	f.t.Helper()
	return f.commit(f.relayRepo, f.quarantineEnv(), message, parents)
}

// quarantinedObject stores content, as it is, in the quarantine.
func (f *fixture) quarantinedObject(kind, content string) string {
	f.t.Helper()
	return f.run(f.quarantineEnv(), content, "--git-dir="+f.relayRepo, "hash-object", "-t", kind, "-w", "--stdin")
}

// forge replaces a commit of the relay repository with one in the quarantine
// that goes by the same name and claims parent.
func (f *fixture) forge(id, parent string) {
	f.t.Helper()
	body := "tree " + f.git(f.relayRepo, "rev-parse", id+"^{tree}") + "\nparent " + parent +
		"\nauthor Test <test@example.test> 1 +0000\ncommitter Test <test@example.test> 1 +0000\n\nforged\n"
	var object bytes.Buffer
	compressed := zlib.NewWriter(&object)
	fmt.Fprintf(compressed, "commit %d\x00%s", len(body), body)
	compressed.Close()
	if err := os.Remove(filepath.Join(f.relayRepo, "objects", id[:2], id[2:])); err != nil {
		f.t.Fatal(err)
	}
	f.mkdir(filepath.Join(f.quarantine, id[:2]))
	if err := os.WriteFile(filepath.Join(f.quarantine, id[:2], id[2:]), object.Bytes(), 0o444); err != nil {
		f.t.Fatal(err)
	}
}

// shared makes a commit that the upstream and the relay repository both hold.
func (f *fixture) shared(message string, parents ...string) string {
	f.t.Helper()
	f.commit(f.upstream, nil, message, parents)
	return f.commit(f.relayRepo, nil, message, parents)
}

func (f *fixture) setRef(ref, object string) {
	f.t.Helper()
	f.git(f.upstream, "update-ref", ref, object)
}

// ref is where the upstream has ref, "" when it does not.
func (f *fixture) ref(ref string) string {
	f.t.Helper()
	return f.git(f.upstream, "for-each-ref", "--format=%(objectname)", ref)
}

func (f *fixture) refs() string {
	f.t.Helper()
	return f.git(f.upstream, "for-each-ref")
}

// hook installs a shell script as a hook of the repository repo.
func (f *fixture) hook(repo, name, script string) {
	f.t.Helper()
	f.writeScript(filepath.Join(repo, "hooks", name), script)
}

func (f *fixture) writeScript(path, script string) {
	f.t.Helper()
	relaytest.WriteScript(f.t, path, script)
}

// moveDuringPush makes the upstream move ref after it advertised its refs.
func (f *fixture) moveDuringPush(ref, object string) {
	f.t.Helper()
	f.hook(f.upstream, "pre-receive",
		"env -u GIT_QUARANTINE_PATH -u GIT_OBJECT_DIRECTORY -u GIT_ALTERNATE_OBJECT_DIRECTORIES git update-ref "+ref+" "+object)
}

func (f *fixture) session() Session {
	return Session{Repo: f.relayRepo, URL: "file://" + f.upstream, Quarantine: f.quarantine}
}

func (f *fixture) pusher() pusher {
	f.daemonMade = true
	return pusher{
		root: f.root, scratch: f.scratch, logIn: fixedLogin(""), protocols: "https:file", gitPath: f.gitPath,
	}
}

func (f *fixture) publish(pubs ...relay.Publication) relay.Outcome {
	f.t.Helper()
	return outcomeOf(f.t)(f.pusher().publish(context.Background(), f.session(), pubs))
}

// outcomeOf takes the outcome of a publish the daemon did not fail at.
func outcomeOf(t *testing.T) func(relay.Outcome, error) relay.Outcome {
	return func(outcome relay.Outcome, err error) relay.Outcome {
		t.Helper()
		if err != nil {
			t.Fatalf("publish = %v", err)
		}
		return outcome
	}
}

// tokenError is a failure of a LogIn's, of the kind it names.
type tokenError struct {
	text string
	kind error
}

func (e tokenError) Error() string { return e.text }
func (e tokenError) Unwrap() error { return e.kind }

// fixedLogin answers every URL with GitHub's login and token.
func fixedLogin(token string) LogIn {
	login := relay.Login{Host: "github.com", User: "x-access-token", Token: token}
	return func(context.Context, string) (relay.Login, error) { return login, nil }
}

func wantResult(t *testing.T, got relay.Outcome, want relay.Result) {
	t.Helper()
	if got.Result != want {
		t.Fatalf("result = %d, want %d; detail: %s", got.Result, want, got.Detail)
	}
	if want != relay.Accepted && got.Detail == "" {
		t.Error("no detail says why")
	}
}
