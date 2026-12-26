package gitrepo

import (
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

// How long a Git that was told to stop may keep its output open.
const gitWaitDelay = 10 * time.Second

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
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir=" + r.dir, "--no-replace-objects"}, args...)...)
	cmd.Env = gitEnvironment()
	// Git starts helpers of its own: stopping only Git would leave them running.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = gitWaitDelay
	for len(args) > 2 && args[0] == "-c" {
		args = args[2:]
	}
	return &gitCommand{cmd: cmd, ctx: ctx, subcommand: args[0]}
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

func killGroup(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

// gitEnvironment keeps the object and quarantine variables: a pre-receive hook's
// objects are found through them.
func gitEnvironment() []string {
	dropped := []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_NAMESPACE", "GIT_RELAY_TOKEN",
	}
	env := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(dropped, name)
	})
	return append(env, "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", "LC_ALL=C")
}
