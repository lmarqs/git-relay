package gitleaks

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// findsSecrets logs its arguments and, as gitleaks would, reads what the range
// adds: it reports and exits 3 when that holds FAKESECRET.
const findsSecrets = `printf '%s\n' "$*" >> "$GITLEAKS_LOG"
for arg do
	case $arg in --log-opts=*) opts=${arg#--log-opts=} ;; esac
done
# The options are separate words, and their patterns are for Git to expand.
set -f
added=$(git log -p $opts) || exit 1
case $added in
*FAKESECRET*)
	printf '[\n {\n  "Fingerprint": "abc123:s.txt:fake-rule:1"\n }\n]\n'
	exit 3
	;;
esac
echo '[]'`

var mirrored = relay.Snapshot{Upstream: "https://github.com/o/r"}

// fixture is a repo whose upstream has base on main, and the work tree that
// pushes to it.
type fixture struct {
	repo string
	work *relaytest.Work
	base string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	relaytest.Isolate(t)
	s := fixture{repo: relaytest.NewBare(t, filepath.Join(t.TempDir(), "repo.git")), work: relaytest.NewWork(t)}
	s.base = s.commit(t, map[string]string{"c.txt": "base"})
	s.ref(t, "refs/relay/heads/main", s.base)
	return s
}

// publish brings commit into the repo with no ref, as quarantine holds it.
func (s fixture) publish(t *testing.T, commit string) {
	t.Helper()
	s.work.Git(t, "push", "--quiet", s.repo, commit+":refs/tags/in-quarantine")
	relaytest.Git(t, s.repo, "update-ref", "-d", "refs/tags/in-quarantine")
}

func (s fixture) commit(t *testing.T, files map[string]string) string {
	t.Helper()
	id := s.work.Commit(t, "change", files)
	s.publish(t, id)
	return id
}

func (s fixture) ref(t *testing.T, name, commit string) {
	t.Helper()
	s.publish(t, commit)
	relaytest.Git(t, s.repo, "update-ref", name, commit)
}

func branchRange(commit string) relay.Range {
	return relay.ToVet(mirrored, relay.Update{Ref: "refs/heads/feat/a", New: commit})
}

// fake writes an executable that stands for gitleaks and returns its path.
func fake(t *testing.T, script string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "gitleaks")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

func logged(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gitleaks.log")
	t.Setenv("GITLEAKS_LOG", path)
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func scan(t *testing.T, bin, repo string, r relay.Range) relay.Findings {
	t.Helper()
	findings, err := Scanner(bin, repo)(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

var oneLeak = relay.Findings{Found: true, Fingerprints: []string{"abc123:s.txt:fake-rule:1"}}

func TestScanFindsSecrets(t *testing.T) {
	s := newFixture(t)
	log := logged(t)
	bin := fake(t, findsSecrets)
	leak := s.commit(t, map[string]string{"s.txt": "FAKESECRET"})

	if got := scan(t, bin, s.repo, branchRange(leak)); !reflect.DeepEqual(got, oneLeak) {
		t.Errorf("findings = %+v, want %+v", got, oneLeak)
	}
	want := "git --no-banner --no-color --log-level error --redact --ignore-gitleaks-allow --exit-code 3 " +
		"--report-format json --report-path - --log-opts=--root --diff-merges=remerge " + leak +
		" --not --glob=refs/relay/heads/* .\n"
	if got := read(t, log); got != want {
		t.Errorf("arguments = %q, want %q", got, want)
	}
}

func TestScanCleanRange(t *testing.T) {
	s := newFixture(t)
	log := logged(t)
	bin := fake(t, findsSecrets)
	// The secret is the upstream's: on the Dolt ref, which only that ref's push excludes.
	stored := s.commit(t, map[string]string{"s.txt": "FAKESECRET"})
	s.ref(t, "refs/relay/dolt/data", stored)
	update := s.commit(t, map[string]string{"manifest": "two"})
	upstream := relay.Snapshot{Upstream: mirrored.Upstream, Dolt: map[string]string{"data": stored}}

	got := scan(t, bin, s.repo, relay.ToVet(upstream, relay.Update{Ref: "refs/dolt/data", New: update}))

	if !reflect.DeepEqual(got, relay.Findings{}) {
		t.Errorf("findings = %+v, want none", got)
	}
	if args := read(t, log); !strings.Contains(args, "--glob=refs/relay/heads/* refs/relay/dolt/data .\n") {
		t.Errorf("arguments = %q, want the Dolt ref excluded as a revision", args)
	}
}

func TestScanFindsASecretOnlyAMergeResolutionAdds(t *testing.T) {
	s := newFixture(t)
	logged(t)
	bin := fake(t, findsSecrets)
	main := s.commit(t, map[string]string{"c.txt": "main"})
	s.ref(t, "refs/relay/heads/main", main)
	s.work.Git(t, "checkout", "--quiet", "--detach", s.base)
	s.commit(t, map[string]string{"c.txt": "feature"})
	s.work.Git(t, "merge", "--quiet", "--no-ff", "--no-commit", "-s", "ours", main)
	resolved := s.commit(t, map[string]string{"c.txt": "FAKESECRET"})

	if got := scan(t, bin, s.repo, branchRange(resolved)); !reflect.DeepEqual(got, oneLeak) {
		t.Errorf("findings = %+v, want %+v", got, oneLeak)
	}
}

// git log shows no patch for a root commit when log.showRoot is off, which the
// server's configuration may set.
func TestScanFindsASecretInARootCommitWhateverShowRootSays(t *testing.T) {
	s := newFixture(t)
	bin := fake(t, findsSecrets)
	logged(t)
	s.work.Git(t, "checkout", "--quiet", "--orphan", "unrelated")
	s.work.Git(t, "rm", "--quiet", "-r", "--force", ".")
	root := s.commit(t, map[string]string{"s.txt": "FAKESECRET"})
	relaytest.Git(t, s.repo, "config", "log.showRoot", "false")

	if got := scan(t, bin, s.repo, branchRange(root)); !reflect.DeepEqual(got, oneLeak) {
		t.Errorf("findings = %+v, want %+v", got, oneLeak)
	}
}

func TestScanTakesARelativeRepoPath(t *testing.T) {
	s := newFixture(t)
	logged(t)
	bin := fake(t, findsSecrets)
	leak := s.commit(t, map[string]string{"s.txt": "FAKESECRET"})
	t.Chdir(filepath.Dir(s.repo))

	got := scan(t, bin, filepath.Base(s.repo), branchRange(leak))

	if !reflect.DeepEqual(got, oneLeak) {
		t.Errorf("findings = %+v, want %+v", got, oneLeak)
	}
}

func TestScanSeesQuarantinedObjects(t *testing.T) {
	s := newFixture(t)
	logged(t)
	bin := fake(t, findsSecrets)
	leak := s.work.Commit(t, "quarantined", map[string]string{"s.txt": "FAKESECRET"})
	// The environment of a pre-receive hook.
	t.Setenv("GIT_DIR", ".")
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(s.work.Dir, ".git", "objects"))
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", filepath.Join(s.repo, "objects"))

	if got := scan(t, bin, s.repo, branchRange(leak)); !reflect.DeepEqual(got, oneLeak) {
		t.Errorf("findings = %+v, want %+v", got, oneLeak)
	}
}

func TestScanEnvironment(t *testing.T) {
	repo := t.TempDir()
	dir := t.TempDir()
	env, cwd := filepath.Join(dir, "env"), filepath.Join(dir, "cwd")
	bin := fake(t, "env > '"+env+"'\npwd -P > '"+cwd+"'")
	for name, value := range map[string]string{
		"GIT_DIR": "inherited", "GIT_WORK_TREE": "inherited", "GIT_NO_REPLACE_OBJECTS": "0",
		"GIT_OBJECT_DIRECTORY": "inherited", "SCAN_SETTING": "inherited",
	} {
		t.Setenv(name, value)
	}

	scan(t, bin, repo, branchRange("new"))

	variables := strings.Split(read(t, env), "\n")
	for _, want := range []string{
		"GIT_DIR=" + repo, "GIT_NO_REPLACE_OBJECTS=1", "GIT_OBJECT_DIRECTORY=inherited", "SCAN_SETTING=inherited",
	} {
		if !slices.Contains(variables, want) {
			t.Errorf("gitleaks did not get %q", want)
		}
	}
	if slices.Contains(variables, "GIT_WORK_TREE=inherited") {
		t.Error("gitleaks got GIT_WORK_TREE")
	}
	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSuffix(read(t, cwd), "\n"); got != resolved {
		t.Errorf("gitleaks ran in %q, want %q", got, resolved)
	}
}

func TestScanExitThreeWithoutReport(t *testing.T) {
	for name, script := range map[string]string{
		"no report":  "exit 3",
		"not a list": "echo 'leaks found'; exit 3",
	} {
		got := scan(t, fake(t, script), t.TempDir(), branchRange("new"))

		if !got.Found || len(got.Fingerprints) > 0 {
			t.Errorf("%s: findings = %+v, want found without fingerprints", name, got)
		}
	}
}

func TestScanOtherExitsFail(t *testing.T) {
	for script, want := range map[string]string{
		"echo 'config file is broken' >&2; exit 1": "config file is broken\n",
		"echo 'config file is broken' >&2; exit 2": "config file is broken\n",
		"echo '[]'; exit 2":                        "exit status 2",
	} {
		got, err := Scanner(fake(t, script), t.TempDir())(context.Background(), branchRange("new"))

		if err == nil || err.Error() != want {
			t.Errorf("%s: error = %v, want %q", script, err, want)
		}
		if !reflect.DeepEqual(got, relay.Findings{}) {
			t.Errorf("%s: findings = %+v, want none", script, got)
		}
	}
}

// gitleaks exits 0, with an empty report, when the Git it runs fails.
func TestScanFailsWhenGitleaksReportsAnErrorButExitsZero(t *testing.T) {
	bin := fake(t, "echo 'fatal: unable to read blob' >&2; echo '[]'")

	_, err := Scanner(bin, t.TempDir())(context.Background(), branchRange("new"))

	if want := "fatal: unable to read blob\n"; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestScanKillsWhatAFailedScannerLeavesRunning(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	bin := fake(t, "sleep 60 >/dev/null 2>&1 &\necho $! > '"+pid+"'\nexit 1")

	if _, err := Scanner(bin, t.TempDir())(context.Background(), branchRange("new")); err == nil {
		t.Error("no error")
	}

	relaytest.WantGone(t, pid)
}

func TestScanMissingBinary(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "gitleaks")

	_, err := Scanner(bin, t.TempDir())(context.Background(), branchRange("new"))

	if want := bin + " is missing"; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
}

func TestScanTimesOut(t *testing.T) {
	if scanLimit != 300*time.Second {
		t.Fatalf("scanLimit = %v, want 300s", scanLimit)
	}
	started := filepath.Join(t.TempDir(), "started")
	// The child leaves the mark: a kill that follows it cannot miss a child still
	// being forked. The trailing command keeps the shell from replacing itself.
	bin := fake(t, "(: > '"+started+"'; exec sleep 60); exit 1")
	clock := relaytest.ClockFrom(relaytest.Appears(t, started))

	_, err := scanner(bin, t.TempDir(), time.Second, clock)(context.Background(), branchRange("new"))

	if err == nil || err.Error() != "gitleaks did not finish in 1s" {
		t.Errorf("error = %v, want it to name the limit", err)
	}
	// A child left running would hold the output until waitDelay.
	if late := relaytest.Since(t, started) - time.Second; late >= waitDelay/2 {
		t.Errorf("returned %v after the time ran out", late)
	}
}

func TestScanCancelled(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	bin := fake(t, "(: > '"+started+"'; exec sleep 60); exit 1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	_, err := Scanner(bin, t.TempDir())(ctx, branchRange("new"))

	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if late := relaytest.Since(t, started); late >= waitDelay/2 {
		t.Errorf("returned %v after it was cancelled", late)
	}
}
