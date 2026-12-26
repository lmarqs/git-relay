package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lmarqs/worker/internal/gitrepo"
	"github.com/lmarqs/worker/internal/publisher"
	"github.com/lmarqs/worker/internal/relay"
	"github.com/lmarqs/worker/internal/sshcmd"
)

// lockWait is a variable so that a test need not wait that long.
var lockWait = 150 * time.Second

// plainName is a repository path serve reads by itself: any other goes to
// git-shell, which judges it.
var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// errSwitchedOff says that a repository went back to the Bash server while this
// process waited for its lock.
var errSwitchedOff = errors.New("the repository is no longer switched to git-relay")

// serve is the forced command of every authorized key. A request that opens no
// repository switched to git-relay is the Bash server's. Of the others it passes
// Git's transport commands to git-shell, after making a repo that has an
// upstream show what the upstream has now.
func serve(ctx context.Context, s settings) int {
	command := os.Getenv("SSH_ORIGINAL_COMMAND")
	service, path, err := sshcmd.Parse(command)
	// The interactive login, other commands and what git-shell refuses as
	// unquoted open no repository.
	if err != nil {
		return delegate(ctx, s)
	}

	name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(path, s.root+"/"), "/"), ".git")
	plain := plainName.MatchString(name) && !strings.Contains(name, "..")
	switched, err := opensSwitched(ctx, s.root, path, name, plain)
	if err != nil {
		say("git-serve: %v", err)
		return 1
	}
	if !switched {
		return delegate(ctx, s)
	}

	if !plain {
		if opensMirrored(ctx, s.root, path) {
			return refuseSpelling(path)
		}
		say("git-serve: not refreshing an unexpected repository path")
		return passOn(ctx, s, command)
	}
	repo, err := gitrepo.Find(s.root, name)
	if err != nil {
		if opensMirrored(ctx, s.root, path) {
			return refuseSpelling(path)
		}
		return notOnTheServer(name)
	}
	// The switched repository is another one that the request could mean.
	if relayed, err := repo.Relayed(ctx); err != nil {
		say("git-serve: %v", err)
		return 1
	} else if !relayed {
		return refuseSpelling(path)
	}

	found := fullName(repo)
	lockFile, err := refresh(ctx, s, repo)
	if errors.Is(err, errSwitchedOff) {
		return delegate(ctx, s)
	}
	if err != nil {
		verb := "fetch refused"
		if strings.HasSuffix(service, "receive-pack") {
			verb = "push refused"
		}
		say("%s: %s: %s", verb, found, refreshFailure(err))
		return 1
	}
	return handOver(ctx, func() error {
		if err := setReceiveConfig(ctx, service, repo); err != nil {
			return err
		}
		// git-shell opens a relative path from where it runs, and so was it checked.
		if err := os.Chdir(s.root); err != nil {
			return err
		}
		// GitHub's names ignore case: git-shell is given the repo's own.
		if found != name {
			return sshcmd.Exec(service, found+".git", lockFile)
		}
		return sshcmd.Shell(command, lockFile)
	})
}

// delegate replaces this process with the Bash server's git-serve, which finds
// the command, the environment and the directory as sshd left them.
func delegate(ctx context.Context, s settings) int {
	return handOver(ctx, func() error {
		err := syscall.Exec(s.serveBash, []string{s.serveBash}, os.Environ())
		return fmt.Errorf("run %s: %w", s.serveBash, err)
	})
}

// handOver replaces this process with git-shell, as replace does, unless it was
// told to stop.
func handOver(ctx context.Context, replace func() error) int {
	if err := ctx.Err(); err != nil {
		say("git-serve: %v", err)
		return 1
	}
	say("git-serve: %v", replace())
	return 1
}

// setReceiveConfig adds to the environment git-shell inherits, and leaves the
// repository's own configuration alone, so that nothing stays behind when the
// repository loses its upstream.
func setReceiveConfig(ctx context.Context, service string, repo *gitrepo.Repo) error {
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		return err
	}
	variables, err := withoutReceiveGC(service, snapshot.Upstream, os.Getenv("GIT_CONFIG_COUNT"))
	if err != nil {
		return err
	}
	for name, value := range variables {
		if err := os.Setenv(name, value); err != nil {
			return err
		}
	}
	return nil
}

// withoutReceiveGC is the environment that keeps receive-pack from starting auto
// gc on a repository with an upstream, after the count settings the environment
// already has. That gc, detached, would inherit the lock's descriptor and keep
// the lock after the push. The fetch of each refresh still runs it.
func withoutReceiveGC(service, upstream, count string) (map[string]string, error) {
	if !strings.HasSuffix(service, "receive-pack") || upstream == "" {
		return nil, nil
	}
	var next uint64
	if count != "" {
		var err error
		if next, err = strconv.ParseUint(count, 10, 31); err != nil {
			return nil, fmt.Errorf("GIT_CONFIG_COUNT is %q, not a count", count)
		}
	}
	index := strconv.FormatUint(next, 10)
	return map[string]string{
		"GIT_CONFIG_KEY_" + index:   "receive.autogc",
		"GIT_CONFIG_VALUE_" + index: "false",
		"GIT_CONFIG_COUNT":          strconv.FormatUint(next+1, 10),
	}, nil
}

// passOn gives git-shell the command as it came, with no lock: nothing was
// refreshed for it.
func passOn(ctx context.Context, s settings, command string) int {
	return handOver(ctx, func() error {
		if err := os.Chdir(s.root); err != nil {
			return err
		}
		return sshcmd.Shell(command, nil)
	})
}

func refuseSpelling(path string) int {
	say("git-serve: %s: name the repository as on GitHub, OWNER/REPO", path)
	return 1
}

func notOnTheServer(name string) int {
	if strings.Contains(name, "/") {
		say("git-serve: %s is not on the git server; add it from the workstation: "+
			"mise run git-server:repo %s --from https://github.com/%s.git", name, name, name)
	} else {
		say("git-serve: %s has no owner; name the repository as on GitHub, OWNER/%s", name, name)
	}
	return 1
}

// opensSwitched reports whether the request could open a repository switched to
// git-relay: by Git's reading of path, or by the name the Bash server's git-serve
// looks up, in any case and whichever of the matches it takes.
func opensSwitched(ctx context.Context, root, path, name string, plain bool) (bool, error) {
	var repos []*gitrepo.Repo
	if plain {
		repos = gitrepo.FindAll(root, name)
	}
	dirs, known := opened(root, path)
	if !known {
		// It may open any of them.
		all, err := gitrepo.List(root)
		if err != nil {
			return false, err
		}
		repos = append(repos, all...)
	}
	for _, dir := range dirs {
		// Git takes no directory for a repository that lacks one of these.
		if !exists(dir+"/objects") || !exists(dir+"/refs") {
			continue
		}
		repo, err := gitrepo.Open(dir)
		if err != nil {
			return false, err
		}
		repos = append(repos, repo)
	}
	for _, repo := range repos {
		if relayed, err := repo.Relayed(ctx); relayed || err != nil {
			return relayed, err
		}
	}
	return false, nil
}

// opensMirrored reports whether git-shell, given path, would open a repository
// that has an upstream, and so must not serve it unrefreshed. Where it cannot
// tell, it reports that it would.
func opensMirrored(ctx context.Context, root, path string) bool {
	dirs, known := opened(root, path)
	if !known {
		return true
	}
	for _, dir := range dirs {
		repo, err := gitrepo.Open(dir)
		if err != nil {
			return true
		}
		if snapshot, err := repo.Snapshot(ctx); err != nil || snapshot.Upstream != "" {
			return true
		}
	}
	return false
}

// opened returns the directories with a HEAD that git-shell, run in root, may
// open for path. known is false for a home directory that cannot be looked up.
func opened(root, path string) (dirs []string, known bool) {
	// What follows is how git's enter_repo reads a path.
	for len(path) > 1 && strings.HasSuffix(path, "/") {
		path = path[:len(path)-1]
	}
	path, known = expandHome(path)
	if !known {
		return nil, false
	}
	if !filepath.IsAbs(path) {
		// Not filepath.Join, which would apply ".." before the links are followed.
		path = root + "/" + path
	}
	for _, suffix := range []string{"/.git", "", ".git/.git", ".git"} {
		if exists(path + suffix + "/HEAD") {
			dirs = append(dirs, path+suffix)
		}
	}
	return dirs, true
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// expandHome replaces a leading ~ or ~user with that home directory.
func expandHome(path string) (expanded string, known bool) {
	if !strings.HasPrefix(path, "~") {
		return path, true
	}
	name, rest, below := strings.Cut(path[1:], "/")
	home := os.Getenv("HOME")
	if name != "" {
		account, err := user.Lookup(name)
		if err != nil {
			return "", false
		}
		home = account.HomeDir
	}
	if below {
		home += "/" + rest
	}
	return home, true
}

// refresh makes repo, which is switched to git-relay, show what its upstream has,
// under the repo's lock, and returns the lock file, open and unlocked. A repo
// without an upstream contacts nothing.
func refresh(ctx context.Context, s settings, repo *gitrepo.Repo) (*os.File, error) {
	file, err := repo.OpenLock()
	if err != nil {
		return nil, err
	}
	if err := lock(ctx, file); err != nil {
		// Once ctx has ended, lock's goroutine may still be using the file.
		if ctx.Err() == nil {
			file.Close()
		}
		return nil, err
	}
	// A switch holds the lock too: what was switched may no longer be, and the
	// Bash server's repository must not be refreshed.
	if relayed, err := repo.Relayed(ctx); err != nil || !relayed {
		file.Close()
		return nil, cmp.Or(err, errSwitchedOff)
	}
	repo.LimitFetch(s.fetchTimeout)
	client := publisher.Client{Socket: s.socket}
	skipped, err := relay.Refresh(ctx, repo.Mirror(client.ReadToken))
	if err := errors.Join(err, gitrepo.Unlock(file)); err != nil {
		file.Close()
		return nil, err
	}
	for _, branch := range skipped {
		say("warning: %s: not showing branch %s, which cannot exist beside a branch of the upstream",
			fullName(repo), branch)
	}
	return file, nil
}

// lock waits for the repository's lock until ctx ends, so that a signal does not
// leave the process waiting. The caller then exits, which gives up a lock that
// comes later.
func lock(ctx context.Context, file *os.File) error {
	locked := make(chan error, 1)
	go func(wait time.Duration) { locked <- gitrepo.Lock(file, wait) }(lockWait)
	select {
	case err := <-locked:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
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
