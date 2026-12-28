package gitrepo

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	// How long a Git that was told to stop may keep its output open.
	gitWaitDelay = 10 * time.Second
	// How long a Git that is asked to stop has before it is killed.
	gitStopGrace = 2 * time.Second
	gitStopPoll  = 10 * time.Millisecond
)

// gitCommand is a Git call that has not run yet, so that its caller can add to
// its environment or give it input.
type gitCommand struct {
	cmd        *exec.Cmd
	ctx        context.Context
	subcommand string
}

// command prepares a Git call on the repo. args are any -c settings, then the
// subcommand, the only argument an error names.
func (r *Repo) command(ctx context.Context, args ...string) *gitCommand {
	full := append([]string{"--git-dir=" + r.dir, "--no-replace-objects"}, args...)
	for len(args) > 2 && args[0] == "-c" {
		args = args[2:]
	}
	return newGitCommand(ctx, cmp.Or(r.gitPath, "git"), args[0], full...)
}

// newGitCommand prepares a Git call that runs no hook file, whatever the
// repository's configuration and the environment say: Git reads -c last. It does
// not stop a hook that the configuration defines as a command, hook.NAME.command,
// which Git has from 2.54 on.
func newGitCommand(ctx context.Context, git, subcommand string, args ...string) *gitCommand {
	cmd := exec.CommandContext(ctx, git, append([]string{"-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Env = gitEnvironment()
	// Git starts helpers of its own: stopping only Git would leave them running.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return stopGroup(cmd) }
	cmd.WaitDelay = gitWaitDelay
	return &gitCommand{cmd: cmd, ctx: ctx, subcommand: subcommand}
}

// run returns what Git printed, also when it failed.
func (c *gitCommand) run() (string, error) {
	var stdout, stderr strings.Builder
	c.cmd.Stdout, c.cmd.Stderr = &stdout, &stderr

	err := c.cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}
	// A helper may outlive a Git that exited by itself. ESRCH, the usual answer,
	// means none did.
	if c.cmd.Process != nil {
		_ = killGroup(c.cmd)
	}
	if ended := c.ctx.Err(); ended != nil && !errors.Is(err, ended) {
		err = fmt.Errorf("%w: %w", ended, err)
	}
	return stdout.String(), fmt.Errorf("git %s: %w: %s", c.subcommand, err, strings.TrimSpace(stderr.String()))
}

// git runs a Git call that needs no environment or input of its own.
func (r *Repo) git(ctx context.Context, args ...string) (string, error) {
	return r.command(ctx, args...).run()
}

// stopGroup sends SIGTERM first, on which Git removes its lock files, and kills
// what is still running after the grace. A lock file left behind fails every
// later change of its ref.
func stopGroup(cmd *exec.Cmd) error {
	if err := signalGroup(cmd, syscall.SIGTERM); err != nil {
		return err
	}
	for deadline := time.Now().Add(gitStopGrace); time.Now().Before(deadline); time.Sleep(gitStopPoll) {
		// Signal 0 only asks whether the group still has a process.
		if signalGroup(cmd, 0) != nil {
			return nil
		}
	}
	return killGroup(cmd)
}

func killGroup(cmd *exec.Cmd) error { return signalGroup(cmd, syscall.SIGKILL) }

func signalGroup(cmd *exec.Cmd, signal syscall.Signal) error {
	return syscall.Kill(-cmd.Process.Pid, signal)
}

// gitEnvironment keeps the object and quarantine variables: a pre-receive hook's
// objects are found through them.
func gitEnvironment() []string {
	dropped := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_NAMESPACE", tokenVariable,
	}
	env := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(dropped, name)
	})
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "LC_ALL=C")
}

// saidNo reports whether Git's answer was "no", which it gives as exit code 1.
func saidNo(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 1
}
