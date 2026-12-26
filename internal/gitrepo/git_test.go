package gitrepo

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/worker/internal/relaytest"
)

func TestGitEnvironment(t *testing.T) {
	r := newRepo(t)
	relaytest.Git(t, r.Path(), "config", "alias.printenv", "!env")
	for _, name := range []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_NAMESPACE", "GIT_RELAY_TOKEN",
	} {
		t.Setenv(name, "inherited")
	}
	objects := filepath.Join(r.Path(), "objects")
	quarantine := []string{"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_QUARANTINE_PATH"}
	for _, name := range quarantine {
		t.Setenv(name, objects)
	}

	out, err := r.git(context.Background(), "printenv")
	if err != nil {
		t.Fatal(err)
	}

	env := strings.Split(out, "\n")
	want := []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "LC_ALL=C"}
	for _, name := range quarantine {
		want = append(want, name+"="+objects)
	}
	for _, variable := range want {
		if !slices.Contains(env, variable) {
			t.Errorf("Git did not get %q", variable)
		}
	}
	for _, variable := range env {
		if strings.HasSuffix(variable, "=inherited") {
			t.Errorf("Git got %q", variable)
		}
	}
}

func TestGitErrorNamesTheSubcommandAndStderr(t *testing.T) {
	r := newRepo(t)

	_, err := r.git(context.Background(), "rev-parse", "--verify", "refs/heads/absent")

	if err == nil {
		t.Fatal("no error")
	}
	message := err.Error()
	if !strings.HasPrefix(message, "git rev-parse: ") || !strings.Contains(message, "fatal: ") {
		t.Errorf("error %q lacks the subcommand or Git's stderr", message)
	}
	if strings.Contains(message, "refs/heads/absent") || strings.Contains(message, "--verify") {
		t.Errorf("error %q holds the arguments", message)
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 128 {
		t.Errorf("error %q does not keep exit code 128", message)
	}
}

func TestGitKillsItsProcessGroupWhenTheContextEnds(t *testing.T) {
	r := newRepo(t)
	// The trailing command keeps the shell from replacing itself with sleep.
	relaytest.Git(t, r.Path(), "config", "alias.hang", "!sleep 30; :")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := r.git(ctx, "hang")

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want context.DeadlineExceeded", err)
	}
	// A surviving grandchild would hold the output pipe until the wait delay passes.
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("returned after %v", elapsed)
	}
}
