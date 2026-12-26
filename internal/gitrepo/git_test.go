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
	t.Parallel()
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
	hanging := filepath.Join(t.TempDir(), "hanging")
	// The trailing command keeps the shell from replacing itself with sleep.
	relaytest.Git(t, r.Path(), "config", "alias.hang", "!: > '"+hanging+"'; sleep 30; :")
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
	if _, err := os.Stat(hanging); err != nil {
		t.Errorf("the time ran out before the alias ran: %v", err)
	}
}

func TestGitErrorNamesTheSubcommandAfterItsSettings(t *testing.T) {
	t.Parallel()
	r := newRepo(t)

	_, err := r.git(context.Background(), "-c", "a.b=c", "-c", "d.e=f", "rev-parse", "--verify", "refs/heads/absent")

	if err == nil || !strings.HasPrefix(err.Error(), "git rev-parse: ") {
		t.Errorf("error = %v, want it to name rev-parse", err)
	}
}

func TestGitKillsWhatKeepsItsOutputOpen(t *testing.T) {
	t.Parallel()
	for name, exit := range map[string]int{"after success": 0, "after failure": 3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			survived := filepath.Join(t.TempDir(), "survived")
			alias := fmt.Sprintf("!(sleep 1; : > '%s') & exit %d", survived, exit)
			relaytest.Git(t, r.Path(), "config", "alias.orphan", alias)
			call := r.command(context.Background(), "orphan")
			call.cmd.WaitDelay = 100 * time.Millisecond

			if _, err := call.run(); err == nil {
				t.Error("no error")
			}

			// Long enough for a surviving grandchild to leave its file.
			time.Sleep(1500 * time.Millisecond)
			if _, err := os.Stat(survived); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the grandchild outlived Git: %v", err)
			}
		})
	}
}

// cancelOnce returns a context that is cancelled as soon as the file exists.
func cancelOnce(t *testing.T, file string) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(file); err == nil {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	return ctx
}

func TestGitAsksItsProcessGroupToStopAndGivesItTime(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	dir := t.TempDir()
	started, leader, helper := filepath.Join(dir, "started"), filepath.Join(dir, "leader"), filepath.Join(dir, "helper")
	// The shells wait for their sleeps, so that a signal runs their traps at once.
	// The helper holds no output open and is slower to leave than Git.
	fakeGit(t, r, "trap \": > '"+leader+"'; exit 1\" TERM\n"+
		"(trap \"sleep 0.5; : > '"+helper+"'; exit 1\" TERM; : > '"+started+"'; sleep 30 & wait) >/dev/null 2>&1 &\n"+
		"wait\nexit 1")

	_, err := r.git(cancelOnce(t, started), "version")

	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	for _, mark := range []string{leader, helper} {
		if _, err := os.Stat(mark); err != nil {
			t.Errorf("no time to stop on SIGTERM: %v", err)
		}
	}
}

func TestGitKillsAGrandchildThatIgnoresTheRequestToStop(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	dir := t.TempDir()
	started, survived := filepath.Join(dir, "started"), filepath.Join(dir, "survived")
	fakeGit(t, r, "(trap '' TERM; : > '"+started+"'; sleep 3; : > '"+survived+"') &\nwait\nexit 1")

	start := time.Now()
	_, err := r.git(cancelOnce(t, started), "version")

	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("returned after %v", elapsed)
	}
	// Long enough for a surviving grandchild to leave its file.
	time.Sleep(time.Until(start.Add(4 * time.Second)))
	if _, err := os.Stat(survived); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the grandchild outlived the call: %v", err)
	}
}

func TestIsolateHidesGitFromTheUsersSettings(t *testing.T) {
	inherited := []string{"GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_NAMESPACE"}
	for _, name := range inherited {
		t.Setenv(name, "inherited")
	}
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	relaytest.Isolate(t)

	for _, name := range inherited {
		if value, set := os.LookupEnv(name); set {
			t.Errorf("%s = %q, want it unset", name, value)
		}
	}
	if home := os.Getenv("XDG_CONFIG_HOME"); home == "" || home == xdg {
		t.Errorf("XDG_CONFIG_HOME = %q, want a directory of the test's own", home)
	}
}
