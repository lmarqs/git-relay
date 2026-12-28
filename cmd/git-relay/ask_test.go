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

func TestAskPolicyLoadsOnceWhenFirstAsked(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "policy")
	ask := askPolicy(settings{policy: dir})
	input := map[string]any{"repo": "o/r", "actor": "intruder", "operation": "fetch"}
	// Written after askPolicy, so loading then would have failed.
	if err := os.CopyFS(dir, os.DirFS(starter)); err != nil {
		t.Fatal(err)
	}
	if got, err := ask(context.Background(), "repos", input); err != nil || len(got) != 1 {
		t.Fatalf("ask = %q, %v; want the starter's reason", got, err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if got, err := ask(context.Background(), "repos", input); err != nil || len(got) != 1 {
		t.Errorf("asked again: %q, %v; want the policy as it was loaded", got, err)
	}
	if _, err := askPolicy(settings{policy: dir})(context.Background(), "repos", input); err == nil {
		t.Error("a missing policy answers")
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
		Revisions: "c --not --glob=refs/heads/*",
	})
	want := []string{
		"GIT_RELAY_REPO=o/r", "GIT_RELAY_ACTOR=worker-1", "GIT_RELAY_KIND=branch", "GIT_RELAY_NAME=x",
		"GIT_RELAY_TARGET=agents/x", "GIT_RELAY_ACTION=create", "GIT_RELAY_REVISIONS=c --not --glob=refs/heads/*",
	}
	if !slices.Equal(got, want) {
		t.Errorf("checkEnvironment = %q, want %q", got, want)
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
