// Package checks runs the programs the server's owner lists to look at a push.
package checks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

// How long a program that a check left running may keep the check's output open.
const waitDelay = 2 * time.Second

type Check struct {
	Name    string
	Command string // for sh
	Timeout time.Duration
}

// Run returns what c finds in the bare repository at repoPath. env adds to the
// environment of this process.
func Run(ctx context.Context, c Check, repoPath string, env []string) ([]relay.Finding, error) {
	var stderr tail
	found, err := findings(ctx, c, repoPath, env, &stderr)
	if err == nil {
		return found, nil
	}
	err = fmt.Errorf("check %q: %w", c.Name, err)
	if complaint := stderr.String(); complaint != "" {
		err = fmt.Errorf("%w: %s", err, complaint)
	}
	return nil, err
}

func findings(ctx context.Context, c Check, repoPath string, env []string, stderr io.Writer) ([]relay.Finding, error) {
	// A relative path would be applied twice: as the directory, then as GIT_DIR
	// inside it.
	dir, err := filepath.Abs(repoPath)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeoutCause(ctx, c.Timeout, fmt.Errorf("did not finish in %s", c.Timeout))
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)

	cmd := command(ctx, c.Command, dir, env)
	stdout := limited{exceeded: stop}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	if err := run(ctx, cmd); err != nil {
		return nil, err
	}
	return parse(stdout.written)
}

func command(ctx context.Context, script, dir string, env []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Dir = dir
	cmd.Env = environment(dir, env)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = waitDelay
	return cmd
}

// environment keeps the object and quarantine variables: a pre-receive hook's
// objects are found through them.
func environment(dir string, added []string) []string {
	inherited := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, "GIT_WORK_TREE=")
	})
	// The last of two values for a name is the one that counts.
	return slices.Concat(inherited, added, []string{"GIT_DIR=" + dir, "GIT_NO_REPLACE_OBJECTS=1"})
}

// run leaves nothing of the check's process group running, and holds the limit
// of ctx until the output is complete.
func run(ctx context.Context, cmd *exec.Cmd) error {
	err := cmd.Start()
	if err == nil {
		// Wait stops watching ctx once the shell has exited.
		stop := context.AfterFunc(ctx, func() { _ = killGroup(cmd) })
		err = cmd.Wait()
		stop()
		// ESRCH, the usual answer, means nothing outlived the check.
		_ = killGroup(cmd)
	}
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx)
	case errors.Is(err, exec.ErrWaitDelay):
		return errors.New("left a program running that holds its output open")
	}
	return err
}

func killGroup(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
