package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/checks"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// replaceLog keeps a test from writing to the machine's syslog.
func replaceLog(t *testing.T, write func(message string)) {
	t.Helper()
	written := logFault
	t.Cleanup(func() { logFault = written })
	logFault = write
}

func fetchBy(actor string) relay.RepoInput {
	repo := relay.RepoNamed("o/r")
	return relay.RepoInput{
		Actor: relay.Named{Name: actor}, Operation: "fetch", Repo: repo,
		Remote: relay.Remote{Host: "github.com", Repo: repo}, OnServer: true,
	}
}

func TestAskPolicyLoadsOnceWhenFirstAsked(t *testing.T) {
	replaceLog(t, func(string) {})
	dir := filepath.Join(t.TempDir(), "policy")
	ask := askPolicy(settings{policy: dir})
	input := fetchBy("intruder")
	// Written after askPolicy, so loading then would have failed.
	if err := os.CopyFS(dir, os.DirFS(examplePolicy)); err != nil {
		t.Fatal(err)
	}
	if got, err := ask(context.Background(), "repos", input); err != nil || len(got) != 1 {
		t.Fatalf("ask = %q, %v; want the example's reason", got, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := ask(context.Background(), "repos", input); err != nil || len(got) != 1 {
		t.Errorf("asked again: %q, %v; want the policy as it was loaded", got, err)
	}
	got, err := askPolicy(settings{policy: dir})(context.Background(), "repos", input)
	if err != nil || !slices.Equal(got, []string{noPolicy}) {
		t.Errorf("a missing policy answers %q, %v", got, err)
	}
}

// What the log says of a policy that is not there, which the client is not told.
func TestWithoutAPolicyEveryQuestionIsRefused(t *testing.T) {
	for name, c := range map[string]struct {
		spoil  func(t *testing.T, dir string)
		logged func(dir string) string
	}{
		"no folder": {
			func(t *testing.T, dir string) { remove(t, dir) },
			func(dir string) string { return dir + " does not exist" },
		},
		"no rule file": {
			func(t *testing.T, dir string) {
				remove(t, dir)
				if err := os.MkdirAll(filepath.Join(dir, "repos"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			func(dir string) string { return dir + ": holds no .rego file" },
		},
		"no repos folder": {
			func(t *testing.T, dir string) { remove(t, filepath.Join(dir, "repos")) },
			func(dir string) string { return filepath.Join(dir, "repos") + " does not exist" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := copyOfExample(t)
			c.spoil(t, dir)
			var logged []string
			replaceLog(t, func(message string) { logged = append(logged, message) })
			ask := askPolicy(settings{policy: dir, checks: []checks.Check{{Name: "gitleaks"}}})

			for _, folder := range []string{"repos", "branches"} {
				got, err := ask(context.Background(), folder, nil)
				if err != nil || !slices.Equal(got, []string{noPolicy}) {
					t.Errorf("%s: %q, %v; want %q", folder, got, err, noPolicy)
				}
			}

			want := []string{"refusing everything, for there is no policy: " + c.logged(dir)}
			if !slices.Equal(logged, want) {
				t.Errorf("logged %q, want %q", logged, want)
			}
		})
	}
}

// A log daemon that is stuck must not hold back the refusal.
func TestALogThatNeverReturnsChangesNoAnswer(t *testing.T) {
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	replaceLog(t, func(string) { <-stuck })
	ask := askPolicy(settings{policy: filepath.Join(t.TempDir(), "policy")})
	answered := make(chan []string, 1)

	go func() {
		got, _ := ask(context.Background(), "repos", nil)
		answered <- got
	}()

	select {
	case got := <-answered:
		if !slices.Equal(got, []string{noPolicy}) {
			t.Errorf("answered %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer while the log is stuck")
	}
}

// A policy that is there but broken is not taken for none. The log says why, with
// the server's paths; the client learns neither.
func TestABrokenPolicyIsNotNoPolicy(t *testing.T) {
	for name, c := range map[string]struct {
		spoil  func(t *testing.T, dir string)
		logged string
	}{
		"a syntax error": {func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "repos", "broken.rego"), "package relay.repos\n\ndeny contains")
		}, "repos/broken.rego"},
		"a link that lost its target": {func(t *testing.T, dir string) {
			if err := os.Symlink("gone", filepath.Join(dir, "branches", "gone.rego")); err != nil {
				t.Fatal(err)
			}
		}, "branches/gone.rego"},
		"an empty repos folder beside rules": {func(t *testing.T, dir string) {
			remove(t, filepath.Join(dir, "repos"))
			if err := os.Mkdir(filepath.Join(dir, "repos"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, "no file defines deny"},
		"a rule that fails while it runs": {func(t *testing.T, dir string) {
			write(t, filepath.Join(dir, "repos", "failing.rego"),
				"package relay.repos\n\ndeny contains \"big\" if units.parse_bytes(input.actor.name) > 0\n")
		}, "repos/failing.rego"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := copyOfExample(t)
			c.spoil(t, dir)
			var logged []string
			replaceLog(t, func(message string) { logged = append(logged, message) })
			ask := askPolicy(settings{policy: dir, checks: []checks.Check{{Name: "gitleaks"}}})
			input := fetchBy("worker-1")

			got, err := ask(context.Background(), "repos", input)

			if got != nil || err == nil || err.Error() != brokenPolicy {
				t.Errorf("answered %q, %v; want the error %q", got, err, brokenPolicy)
			}
			if len(logged) != 1 || !strings.Contains(logged[0], c.logged) {
				t.Errorf("logged %q, want one line holding %q", logged, c.logged)
			}
		})
	}
}

func TestAPolicyThatACancelledRequestAskedIsNotBroken(t *testing.T) {
	var logged []string
	replaceLog(t, func(message string) { logged = append(logged, message) })
	dir := copyOfExample(t)
	write(t, filepath.Join(dir, "repos", "failing.rego"),
		"package relay.repos\n\ndeny contains \"big\" if units.parse_bytes(input.actor.name) > 0\n")
	ask := askPolicy(settings{policy: dir, checks: []checks.Check{{Name: "gitleaks"}}})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	got, err := ask(canceled, "repos", fetchBy("worker-1"))

	if got != nil || err == nil || err.Error() != cancelledRequest || len(logged) != 0 {
		t.Errorf("answered %q, %v and logged %q; want the error %q and nothing logged", got, err, logged, cancelledRequest)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCheckNames(t *testing.T) {
	s := settings{checks: []checks.Check{{Name: "b"}, {Name: "a"}}}
	if got := checkNames(s); !slices.Equal(got, []string{"b", "a"}) {
		t.Errorf("checkNames = %q", got)
	}
}

func TestCheckEnvironment(t *testing.T) {
	got := checkEnvironment(relay.Request{
		Repo: "o/r", Actor: "worker-1", Kind: "branch", Name: "x", Target: "agents/x", Action: "create",
		Revisions: "c --not b",
	})
	want := []string{
		"GIT_RELAY_REPO=o/r", "GIT_RELAY_ACTOR=worker-1", "GIT_RELAY_KIND=branch", "GIT_RELAY_NAME=x",
		"GIT_RELAY_TARGET=agents/x", "GIT_RELAY_ACTION=create", "GIT_RELAY_REVISIONS=c --not b",
	}
	if !slices.Equal(got, want) {
		t.Errorf("checkEnvironment = %q, want %q", got, want)
	}
}

func TestTheChecksPageListsTheVariables(t *testing.T) {
	var documented, set []string
	for _, row := range relaytest.DocRows(t, "../../docs/interfaces/checks.md", "## What it gets") {
		documented = append(documented, relaytest.DocCode(row[0])...)
	}
	for _, variable := range checkEnvironment(relay.Request{}) {
		name, _, _ := strings.Cut(variable, "=")
		set = append(set, name)
	}
	slices.Sort(documented)
	slices.Sort(set)
	if !slices.Equal(set, documented) {
		t.Errorf("a check gets %q, the page lists %q", set, documented)
	}
}

func TestRunChecks(t *testing.T) {
	repo := relaytest.NewBare(t, filepath.Join(t.TempDir(), "o", "r.git"))
	ran := filepath.Join(t.TempDir(), "ran")
	check := func(name, script string) checks.Check {
		return checks.Check{Name: name, Command: "echo " + name + " >> " + ran + "; " + script, Timeout: time.Minute}
	}
	finds := check("finds", `echo "{\"findings\":[{\"rule\":\"$GIT_RELAY_NAME\",\"message\":\"m\"}]}"`)
	clean := check("clean", `echo '{"findings":[]}'`)
	s := settings{checks: []checks.Check{finds, clean}}

	got, err := runChecks(s, repo)(context.Background(), relay.Request{Name: "x"})

	if err != nil || len(got) != 2 || len(got["clean"]) != 0 ||
		!slices.Equal(got["finds"], []relay.Finding{{Rule: "x", Message: "m"}}) {
		t.Errorf("runChecks = %v, %v", got, err)
	}
	if order, err := os.ReadFile(ran); err != nil || string(order) != "finds\nclean\n" {
		t.Errorf("ran %q, %v", order, err)
	}
	s.checks = []checks.Check{check("broken", "exit 3"), clean}
	got, err = runChecks(s, repo)(context.Background(), relay.Request{})
	if got != nil || err == nil || !strings.Contains(err.Error(), `check "broken"`) {
		t.Errorf("with a broken check: %v, %v", got, err)
	}
}
