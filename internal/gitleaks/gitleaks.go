// Package gitleaks looks for secrets with the gitleaks program.
package gitleaks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

const (
	scanLimit = 300 * time.Second
	// How long a scanner that was told to stop may keep its output open.
	waitDelay = 10 * time.Second
	// gitleaks exits 1 on its own errors, so findings get a code of their own.
	leaksExit = 3
)

// Findings is what a secret scan found. The pusher is shown the Fingerprints,
// so they locate each secret without holding it.
type Findings struct {
	Found        bool
	Fingerprints []string
}

// Scan looks for secrets in what the commits of r add, merge resolutions
// included, and heeds no allow mark in the pushed content. An error means the
// scan did not finish.
type Scan func(ctx context.Context, r relay.Range) (Findings, error)

// Scanner returns a Scan that runs bin in the bare repository at repoPath.
func Scanner(bin, repoPath string) Scan {
	return scanner(bin, repoPath, scanLimit, context.WithTimeout)
}

// withTimeout is context.WithTimeout but in a test, which starts the clock later.
func scanner(bin, repoPath string, limit time.Duration,
	withTimeout func(context.Context, time.Duration) (context.Context, context.CancelFunc)) Scan {
	return func(caller context.Context, r relay.Range) (Findings, error) {
		if _, err := exec.LookPath(bin); err != nil {
			return Findings{}, fmt.Errorf("%s is missing", bin)
		}
		// A relative path would be applied twice: as the directory, then as
		// GIT_DIR inside it.
		dir, err := filepath.Abs(repoPath)
		if err != nil {
			return Findings{}, err
		}
		ctx, cancel := withTimeout(caller, limit)
		defer cancel()

		cmd := command(ctx, bin, dir, r)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr

		err = cmd.Run()
		if err == nil {
			return Findings{}, nil
		}
		// What gitleaks started may outlive it; ESRCH means nothing did.
		if cmd.Process != nil {
			_ = killGroup(cmd)
		}
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit) && exit.ExitCode() == leaksExit:
			return parseReport(stdout.String()), nil
		case caller.Err() != nil:
			return Findings{}, caller.Err()
		case ctx.Err() != nil:
			return Findings{}, fmt.Errorf("gitleaks did not finish in %s", limit)
		case stderr.Len() > 0:
			return Findings{}, errors.New(stderr.String())
		}
		return Findings{}, err
	}
}

func command(ctx context.Context, bin, repoPath string, r relay.Range) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, arguments(r)...)
	cmd.Dir = repoPath
	cmd.Env = environment(repoPath)
	// gitleaks runs Git: stopping only gitleaks would leave that running.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }
	cmd.WaitDelay = waitDelay
	return cmd
}

func arguments(r relay.Range) []string {
	return []string{
		"git", "--no-banner", "--no-color", "--log-level", "error", "--redact",
		// A worker could mark its own secret as allowed.
		"--ignore-gitleaks-allow",
		"--exit-code", strconv.Itoa(leaksExit), "--report-format", "json", "--report-path", "-",
		// git log shows no diff for a merge, which would hide a secret typed into
		// a conflict resolution, nor for a root commit when log.showRoot is off.
		"--log-opts=--root --diff-merges=remerge " + strings.Join(r.Revisions(), " "),
		".",
	}
}

// environment keeps the object and quarantine variables: a pre-receive hook's
// objects are found through them.
func environment(repoPath string) []string {
	env := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return name == "GIT_WORK_TREE"
	})
	// The last of two values for a name is the one that counts.
	return append(env, "GIT_DIR="+repoPath, "GIT_NO_REPLACE_OBJECTS=1")
}

// parseReport reads the report of a scan that found secrets. One that does not
// parse leaves them unnamed, but still found.
func parseReport(report string) Findings {
	var leaks []struct{ Fingerprint string }
	findings := Findings{Found: true}
	if json.Unmarshal([]byte(report), &leaks) != nil {
		return findings
	}
	for _, leak := range leaks {
		findings.Fingerprints = append(findings.Fingerprints, leak.Fingerprint)
	}
	return findings
}

func killGroup(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
