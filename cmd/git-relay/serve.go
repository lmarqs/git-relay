package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/publisher"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/sshcmd"
)

// servedRepo names, for the hook, the repository that serve let the push into.
const servedRepo = "GIT_RELAY_SERVED_REPO"

// serve is the forced command of every authorized key. It passes to git-shell the
// fetch and push that the policy admits, after making a repo that has an upstream
// show what the upstream has now.
func serve(ctx context.Context, s settings) int {
	command := os.Getenv("SSH_ORIGINAL_COMMAND")
	if command == "" {
		say("git-serve: there is no shell here, only git fetch and git push")
		return 1
	}
	service, path, err := sshcmd.Parse(command)
	if err != nil {
		say("git-serve: %v: %s", err, command)
		return 1
	}
	// Before the first setting is read, and until the request ends.
	held, err := gitrepo.ShareSettings(ctx, s.root)
	if err != nil {
		say("git-serve: %v", err)
		return 1
	}
	name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(path, s.root+"/"), "/"), ".git")
	repo, err := gitrepo.Find(s.root, name)
	if err != nil {
		say("git-serve: %s: %v; name it as OWNER/REPO", path, err)
		return 1
	}

	found := fullName(repo)
	// An archive reads any ref, hidden ones too.
	if strings.HasSuffix(service, "upload-archive") {
		say("git-serve: %s: git archive is refused", found)
		return 1
	}
	operation := "fetch"
	if strings.HasSuffix(service, "receive-pack") {
		operation = "push"
	}
	// Before anything is shown or downloaded.
	if refusal := relay.Admit(ctx, askPolicy(s), found, os.Getenv("GIT_ACTOR"), operation); refusal != "" {
		// Admit has filtered it, and say would do no more.
		fmt.Fprintln(os.Stderr, refusal)
		return 1
	}
	lock, err := refresh(ctx, s, repo)
	if err != nil {
		say("%s refused: %s: %s", operation, found, refreshFailure(err))
		return 1
	}
	// After the refresh, so that nothing slow stands between the check and git-shell.
	if operation == "push" {
		if err := linkHook(hooksDir(repo)); err != nil {
			say("push refused: %s: cannot link the pre-receive hook: %v", found, err)
			return 1
		}
		if err := checkHook(hooksDir(repo)); err != nil {
			say("push refused: %s: the server's pre-receive hook is not git-relay's: %v", found, err)
			return 1
		}
	}
	config, err := readRequestConfig(ctx, service, repo)
	if err != nil {
		say("git-serve: %v", err)
		return 1
	}
	return handOver(ctx, held, func() error {
		for name, value := range config {
			if err := os.Setenv(name, value); err != nil {
				return err
			}
		}
		// git-shell opens a relative path from where it runs.
		if err := os.Chdir(s.root); err != nil {
			return err
		}
		// The directory that was checked, not the client's spelling of it, which
		// Git could read as another.
		// The hook resolves symbolic links, and would give the policy another name.
		if err := os.Setenv(servedRepo, found); err != nil {
			return err
		}
		env, err := lock.HandOn(os.Environ())
		if err != nil {
			return err
		}
		return sshcmd.Exec(s.gitShell, service, found+".git", env)
	})
}

// handOver replaces this process with git-shell, as replace does, unless it was
// told to stop. The program it becomes keeps the settings lock of held.
func handOver(ctx context.Context, held *gitrepo.SettingsLock, replace func() error) int {
	if err := ctx.Err(); err != nil {
		say("git-serve: %v", err)
		return 1
	}
	// Last before exec: whatever serve starts after this, such as the refresh's
	// auto gc, detached, would keep the lock.
	if err := held.HandOn(); err != nil {
		say("git-serve: %v", err)
		return 1
	}
	say("git-serve: %v", replace())
	return 1
}

// hooksDir is where Git looks for the hooks of a request on repo.
func hooksDir(repo *gitrepo.Repo) string {
	return filepath.Join(repo.Path(), "relay-hooks")
}

// linkHook makes the pre-receive hook in hooks a link to this program. A new link
// is renamed into place, so that another push never finds the hook missing.
func linkHook(hooks string) error {
	path := filepath.Join(hooks, "pre-receive")
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if target, err := os.Readlink(path); err == nil && target == self {
		return nil
	}
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		return err
	}
	beside := path + "." + strconv.Itoa(os.Getpid())
	// An earlier process of the same number may have stopped before its rename.
	if err := os.Remove(beside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Symlink(self, beside); err != nil {
		return err
	}
	if err := os.Rename(beside, path); err != nil {
		return errors.Join(err, os.Remove(beside))
	}
	return nil
}

// checkHook fails unless the pre-receive hook in hooks is this program, and one
// this user can run: Git runs no hook where it finds none, and then takes every
// push.
func checkHook(hooks string) error {
	path := filepath.Join(hooks, "pre-receive")
	self, err := os.Executable()
	if err != nil {
		return err
	}
	running, err := os.Stat(self)
	if err != nil {
		return err
	}
	hook, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(hook, running) {
		return fmt.Errorf("%s is not %s", path, self)
	}
	const executable = 1 // access(2)'s X_OK, which syscall does not name
	if err := syscall.Access(path, executable); err != nil {
		return fmt.Errorf("run %s: %w", path, err)
	}
	return nil
}

// readRequestConfig is requestConfig for a request on repo.
func readRequestConfig(ctx context.Context, service string, repo *gitrepo.Repo) (map[string]string, error) {
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return requestConfig(service, hooksDir(repo), snapshot.Upstream, os.Getenv("GIT_CONFIG_COUNT"))
}

// requestConfig is the environment that gives Git, after the count settings the
// environment already has and over the repository's own, what no repository
// stores: git-relay's hook. A repository with an upstream also
// shows no ref but branches, tags and Dolt refs, and its receive-pack starts no
// auto gc, which, detached, would inherit the lock's descriptor and keep the lock
// after the push. The fetch of each refresh still runs it. Nor does its
// receive-pack refuse a rewrite or a deletion.
func requestConfig(service, hooks, upstream, count string) (map[string]string, error) {
	var next uint64
	if count != "" {
		var err error
		if next, err = strconv.ParseUint(count, 10, 31); err != nil {
			return nil, fmt.Errorf("GIT_CONFIG_COUNT is %q, not a count", count)
		}
	}
	settings := [][2]string{{"core.hooksPath", hooks}}
	if upstream != "" {
		settings = append(settings,
			// The last pattern that matches a ref decides.
			[2]string{"transfer.hideRefs", "refs/"},
			[2]string{"transfer.hideRefs", "!refs/heads/"},
			[2]string{"transfer.hideRefs", "!refs/tags/"},
			[2]string{"transfer.hideRefs", "!refs/dolt/"})
		if strings.HasSuffix(service, "receive-pack") {
			settings = append(settings, [2]string{"receive.autogc", "false"},
				// The upstream decides: what it has taken must not be refused here.
				[2]string{"receive.denyNonFastForwards", "false"},
				[2]string{"receive.denyDeletes", "false"},
				[2]string{"receive.denyDeleteCurrent", "ignore"})
		}
	}
	variables := map[string]string{}
	for _, setting := range settings {
		index := strconv.FormatUint(next, 10)
		variables["GIT_CONFIG_KEY_"+index], variables["GIT_CONFIG_VALUE_"+index] = setting[0], setting[1]
		next++
	}
	variables["GIT_CONFIG_COUNT"] = strconv.FormatUint(next, 10)
	return variables, nil
}

// refresh makes repo show what its upstream has, under the repo's lock, and
// returns that lock, open and unlocked. A repo without an upstream contacts
// nothing.
func refresh(ctx context.Context, s settings, repo *gitrepo.Repo) (*gitrepo.RepoLock, error) {
	lock, err := repo.Lock(ctx)
	if err != nil {
		return nil, err
	}
	repo.LimitFetch(s.fetchTimeout)
	repo.SetBranchPrefix(s.branchPrefix)
	client := publisher.Client{Socket: s.socket}
	skipped, err := relay.Refresh(ctx, repo.Mirror(client.ReadLogin))
	if err := errors.Join(err, lock.Unlock()); err != nil {
		lock.Close()
		return nil, err
	}
	for _, branch := range skipped {
		say("warning: %s: not showing branch %s, which cannot exist beside a branch of the upstream",
			fullName(repo), branch)
	}
	return lock, nil
}

func refreshFailure(err error) string {
	switch {
	case errors.Is(err, relay.ErrUnreachable):
		return "cannot reach the upstream; try again later"
	case errors.Is(err, gitrepo.ErrLocked):
		return "the repository is locked by another operation; try again later"
	}
	return "cannot refresh from the upstream: " + err.Error()
}

// fullName is a repo's OWNER/REPO, as its directories spell it.
func fullName(repo *gitrepo.Repo) string {
	dir := repo.Path()
	return filepath.Base(filepath.Dir(dir)) + "/" + strings.TrimSuffix(filepath.Base(dir), ".git")
}
