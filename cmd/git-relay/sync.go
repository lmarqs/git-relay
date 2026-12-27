package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/lmarqs/git-relay/internal/gitrepo"
)

// syncRepos runs the Bash server's git-sync with names, its arguments, unchanged,
// and refreshes the repos switched to git-relay, which git-sync skips. The name of
// a switched repo goes to the refresh alone. One that fails does not stop the
// others.
func syncRepos(ctx context.Context, s settings, names []string) int {
	failed := 0
	report := func(name string, err error) {
		failed = 1
		say("git-relay sync: %s: %s", name, oneLine(err))
	}
	held, err := gitrepo.ShareSettings(ctx, s.root)
	if err != nil {
		report(s.root, err)
		return failed
	}
	defer held.Close()

	repos, err := switchedRepos(ctx, s.root, names, report)
	if err != nil {
		report(s.root, err)
		return failed
	}
	if len(names) == 0 || len(repos) == 0 {
		if err := bashSync(ctx, s, names); err != nil {
			report(strings.Join(names, " "), err)
		}
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			report(fullName(repo), ctx.Err())
			break
		}
		lock, err := refresh(ctx, s, repo)
		if err != nil {
			report(fullName(repo), err)
			continue
		}
		lock.Close()
	}
	return failed
}

// switchedRepos returns the switched repos among every repo or, with a name, the
// one that git-sync would take it for. It reports those it cannot tell of.
func switchedRepos(ctx context.Context, root string, names []string, report func(string, error)) ([]*gitrepo.Repo, error) {
	var repos []*gitrepo.Repo
	if len(names) == 0 {
		all, err := gitrepo.List(root)
		if err != nil {
			return nil, err
		}
		repos = all
	} else {
		// As git-sync spells it, in that case alone.
		dir := root + "/" + names[0] + ".git"
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		repo, err := gitrepo.Open(dir)
		if err != nil {
			return nil, err
		}
		repos = []*gitrepo.Repo{repo}
	}
	var switched []*gitrepo.Repo
	for _, repo := range repos {
		relayed, err := repo.Relayed(ctx)
		if err != nil {
			report(fullName(repo), err)
		}
		if relayed {
			switched = append(switched, repo)
		}
	}
	return switched, nil
}

func bashSync(ctx context.Context, s settings, names []string) error {
	cmd := exec.CommandContext(ctx, s.bashSync, names...)
	cmd.Env = s.bashEnvironment()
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
