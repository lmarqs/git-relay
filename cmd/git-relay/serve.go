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

	"github.com/lmarqs/git-relay/internal/githubapp"
	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/publisher"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/sshcmd"
)

// servedRepo names, for the hook, the repository that serve let the push into.
const servedRepo = "GIT_RELAY_SERVED_REPO"

var errBeyondTheApp = errors.New(
	"not on this server, and the GitHub App cannot reach it; ask the server's owner to add it")

// serve is the forced command of every authorized key. It passes to git-shell the
// fetch and push that the policy admits, after adding a repo that is not on the
// server, and making a repo that has an upstream show what the upstream has now.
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
	name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(path, s.root+"/"), "/"), ".git")
	var found string
	repo, err := gitrepo.Find(s.root, name)
	linked := errors.Is(err, gitrepo.ErrLinked)
	if err == nil {
		found = fullName(repo)
	} else if linked {
		found = name
	} else if unadded, ok := gitrepo.Unadded(name); ok {
		found = unadded
	} else {
		say("git-serve: %s: %v; name it as OWNER/REPO", path, err)
		return 1
	}
	onServer := repo != nil
	// An archive reads any ref, hidden ones too.
	if strings.HasSuffix(service, "upload-archive") {
		say("git-serve: %s: git archive is refused", found)
		return 1
	}
	operation := "fetch"
	if strings.HasSuffix(service, "receive-pack") {
		operation = "push"
	}
	// Before the policy, which would have to be told what the link leads to.
	if linked {
		return refuse(operation, found, fault(ctx, found, "cannot open the repository", err))
	}
	remote, err := remoteOf(ctx, repo, found)
	if err != nil {
		return refuse(operation, found, err.Error())
	}
	// Before anything is shown or downloaded.
	if refusal := relay.Admit(ctx, askPolicy(s), relay.RepoInput{
		Actor: relay.Named{Name: os.Getenv("GIT_ACTOR")}, Operation: operation,
		Repo: relay.RepoNamed(found), Remote: remote, OnServer: onServer,
	}); refusal != "" {
		// Admit has filtered it, and say would do no more.
		fmt.Fprintln(os.Stderr, refusal)
		return 1
	}
	if !onServer {
		repo, err = add(ctx, s, found)
		if err != nil {
			return refuse(operation, found, refreshFailure(ctx, found, err))
		}
		found = fullName(repo)
	}
	lock, err := refresh(ctx, s, repo)
	if err != nil {
		return refuse(operation, found, refreshFailure(ctx, found, err))
	}
	// After the refresh, so that nothing slow stands between the check and git-shell.
	if operation == "push" {
		if err := linkHook(hooksDir(repo)); err != nil {
			return refuse("push", found, fault(ctx, found, "cannot link the pre-receive hook", err))
		}
		if err := checkHook(hooksDir(repo)); err != nil {
			return refuse("push", found, fault(ctx, found, "the server's pre-receive hook is not git-relay's", err))
		}
	}
	config, err := readRequestConfig(ctx, service, repo)
	if err != nil {
		return refuse(operation, found, fault(ctx, found, "cannot read the repository", err))
	}
	return handOver(ctx, operation, found, func() error {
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
		// The hook names it even when it cannot open the repository.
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

// remoteOf is where repo is read from or, when it is nil, where name would be added
// from. Its error is worded for the client.
func remoteOf(ctx context.Context, repo *gitrepo.Repo, name string) (relay.Remote, error) {
	if repo == nil {
		return gitrepo.RemoteOf(githubapp.Address(name))
	}
	remote, err := repo.Remote(ctx)
	if err != nil && !errors.Is(err, gitrepo.ErrUnknownRemote) {
		return relay.Remote{}, errors.New(fault(ctx, name, "cannot read remote.github.url", err))
	}
	return remote, err
}

// handOver replaces this process with git-shell, as replace does, unless it was
// told to stop.
func handOver(ctx context.Context, operation, repo string, replace func() error) int {
	err := ctx.Err()
	if err == nil {
		err = replace()
	}
	return refuse(operation, repo, fault(ctx, repo, "cannot start git-shell", err))
}

// hooksDir is where Git looks for the hooks of a request on repo.
func hooksDir(repo *gitrepo.Repo) string {
	return filepath.Join(repo.Path(), "relay-hooks")
}

// thisProgram is the file this process runs. macOS names the link it was started
// by, git-serve, where Linux names the file.
func thisProgram() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

// linkHook makes the pre-receive hook in hooks a link to this program. A new link
// is renamed into place, so that another push never finds the hook missing.
func linkHook(hooks string) error {
	path := filepath.Join(hooks, "pre-receive")
	self, err := thisProgram()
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
	self, err := thisProgram()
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

// add puts on the server the repository name of GitHub, if the GitHub App
// reaches it.
func add(ctx context.Context, s settings, name string) (*gitrepo.Repo, error) {
	address := githubapp.Address(name)
	asking, cancel := context.WithTimeout(ctx, s.fetchTimeout)
	defer cancel()
	login, err := publisher.Client{Socket: s.socket}.ReadLogin(asking, address)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		// As for a refresh, without an answer the upstream is out of reach.
		return nil, fmt.Errorf("%w: %w", relay.ErrUnreachable, err)
	}
	// GitHub shows a public repository to anyone, and a key could fill the disk
	// with them.
	if login.Token == "" {
		return nil, errBeyondTheApp
	}
	return gitrepo.Add(ctx, s.root, name, address, func(repo *gitrepo.Repo) error {
		// Another login could have no token, and download anonymously.
		checked := func(context.Context, string) (relay.Login, error) { return login, nil }
		// What it skips, the refresh after this one names.
		lock, _, err := mirror(ctx, s, repo, checked)
		if err != nil {
			return err
		}
		return lock.Close()
	})
}

// refresh makes repo show what its upstream has, under the repo's lock, and
// returns that lock, open and unlocked. A repo without an upstream contacts
// nothing.
func refresh(ctx context.Context, s settings, repo *gitrepo.Repo) (*gitrepo.RepoLock, error) {
	lock, skipped, err := mirror(ctx, s, repo, publisher.Client{Socket: s.socket}.ReadLogin)
	if err != nil {
		return nil, err
	}
	for _, branch := range skipped {
		say("warning: %s: not showing branch %s, which cannot exist beside a branch of the upstream",
			fullName(repo), branch)
	}
	return lock, nil
}

// mirror is refresh without the warnings.
func mirror(ctx context.Context, s settings, repo *gitrepo.Repo, logIn gitrepo.LogIn) (
	*gitrepo.RepoLock, []string, error,
) {
	lock, err := repo.Lock(ctx)
	if err != nil {
		return nil, nil, err
	}
	repo.LimitFetch(s.fetchTimeout)
	skipped, err := relay.Refresh(ctx, repo.Mirror(logIn), s.branchPrefix)
	if err := errors.Join(err, lock.Unlock()); err != nil {
		lock.Close()
		return nil, nil, err
	}
	return lock, skipped, nil
}

// refreshFailure is what a client is told when name cannot be added or refreshed.
func refreshFailure(ctx context.Context, name string, err error) string {
	switch {
	case errors.Is(err, relay.ErrUnreachable):
		return "cannot reach the upstream; try again later"
	case errors.Is(err, gitrepo.ErrLocked):
		return "the repository is locked by another operation; try again later"
	case errors.Is(err, errBeyondTheApp):
		return errBeyondTheApp.Error()
	}
	return fault(ctx, name, "cannot refresh from the upstream", err)
}

// fullName is a repo's OWNER/REPO, as its directories spell it.
func fullName(repo *gitrepo.Repo) string {
	dir := repo.Path()
	return filepath.Base(filepath.Dir(dir)) + "/" + strings.TrimSuffix(filepath.Base(dir), ".git")
}
