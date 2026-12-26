package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/lmarqs/worker/internal/gitrepo"
)

// syncRepos syncs the repo that names holds or, when it is empty, every repo.
// One that fails does not stop the others.
func syncRepos(ctx context.Context, s settings, names []string) int {
	failed := 0
	report := func(name string, err error) {
		failed = 1
		say("git-relay sync: %s: %s", name, oneLine(err))
	}

	held, err := shareSettings(ctx, s)
	if err != nil {
		report(s.root, err)
		return failed
	}
	defer held.Close()

	if len(names) > 0 {
		repo, err := gitrepo.Find(s.root, names[0])
		if err == nil {
			err = syncRepo(ctx, s, repo)
		}
		if err != nil {
			report(names[0], err)
		}
		return failed
	}

	repos, err := gitrepo.List(s.root)
	if err != nil {
		report(s.root, err)
		return failed
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			report(fullName(repo), ctx.Err())
			break
		}
		if err := syncRepo(ctx, s, repo); err != nil {
			report(fullName(repo), err)
		}
	}
	return failed
}

// syncRepo refreshes a repo switched to git-relay, and leaves any other to the
// Bash server's git-sync.
func syncRepo(ctx context.Context, s settings, repo *gitrepo.Repo) error {
	relayed, err := repo.Relayed(ctx)
	if err != nil {
		return err
	}
	if relayed {
		file, err := refresh(ctx, s, repo)
		if err != nil {
			return err
		}
		return file.Close()
	}
	return bashSync(ctx, s, fullName(repo))
}

func bashSync(ctx context.Context, s settings, name string) error {
	cmd := exec.CommandContext(ctx, s.gitSync, name)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	// git-sync starts Git, which stopping the script alone would leave running.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git-sync: %w", err)
	}
	return nil
}

func oneLine(err error) string { return strings.ReplaceAll(err.Error(), "\n", " ") }
