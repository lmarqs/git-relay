package main

import (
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

	"github.com/lmarqs/worker/internal/gitrepo"
	"github.com/lmarqs/worker/internal/publisher"
	"github.com/lmarqs/worker/internal/relay"
	"github.com/lmarqs/worker/internal/sshcmd"
)

// plainName is a repository path serve reads by itself. A request that opens a
// switched repository must name it so.
var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// serve is the forced command of every authorized key. A request that opens no
// repository switched to git-relay is the Bash server's. Of the others it passes
// Git's fetch and push to git-shell, after making a repo that has an upstream
// show what the upstream has now.
func serve(ctx context.Context, s settings) int {
	command := os.Getenv("SSH_ORIGINAL_COMMAND")
	service, path, err := sshcmd.Parse(command)
	// The interactive login, other commands and what git-shell refuses as
	// unquoted open no repository.
	if err != nil {
		return delegate(ctx, s, nil)
	}
	// Before the first setting is read, and until the request ends.
	held, err := shareSettings(ctx, s)
	if err != nil {
		say("git-serve: %v", err)
		return 1
	}

	name := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(path, s.root+"/"), "/"), ".git")
	plain := plainName.MatchString(name) && !strings.Contains(name, "..")
	switched, err := opensSwitched(ctx, s.root, path, name, plain)
	if err != nil {
		say("git-serve: %v", err)
		return 1
	}
	if !switched {
		return delegate(ctx, s, held)
	}

	if !plain {
		return refuseSpelling(path)
	}
	repo, err := gitrepo.Find(s.root, name)
	if err != nil {
		return refuseSpelling(path)
	}
	// The switched repository is another one that the request could mean.
	if relayed, err := repo.Relayed(ctx); err != nil {
		say("git-serve: %v", err)
		return 1
	} else if !relayed {
		return refuseSpelling(path)
	}

	found := fullName(repo)
	// An archive reads any ref, hidden ones too.
	if strings.HasSuffix(service, "upload-archive") {
		say("git-serve: %s: git archive is refused on a repository switched to git-relay", found)
		return 1
	}
	if strings.HasSuffix(service, "receive-pack") {
		if err := checkHook(s.hooks); err != nil {
			say("push refused: %s: the server's pre-receive hook is not git-relay's: %v", found, err)
			return 1
		}
	}
	lockFile, err := refresh(ctx, s, repo)
	if err != nil {
		verb := "fetch refused"
		if strings.HasSuffix(service, "receive-pack") {
			verb = "push refused"
		}
		say("%s: %s: %s", verb, found, refreshFailure(err))
		return 1
	}
	return handOver(ctx, held, func() error {
		if err := setRequestConfig(ctx, s, service, repo); err != nil {
			return err
		}
		// git-shell opens a relative path from where it runs.
		if err := os.Chdir(s.root); err != nil {
			return err
		}
		// The directory that was checked, not the client's spelling of it, which
		// Git could read as another.
		return sshcmd.Exec(service, found+".git", lockFile)
	})
}

// delegate replaces this process with the Bash server's git-serve, which finds
// the command, the environment and the directory as sshd left them.
func delegate(ctx context.Context, s settings, held *os.File) int {
	return handOver(ctx, held, func() error {
		err := syscall.Exec(s.serveBash, []string{s.serveBash}, os.Environ())
		return fmt.Errorf("run %s: %w", s.serveBash, err)
	})
}

// handOver replaces this process with git-shell, as replace does, unless it was
// told to stop. The program it becomes keeps the settings lock of held, if any.
func handOver(ctx context.Context, held *os.File, replace func() error) int {
	if err := ctx.Err(); err != nil {
		say("git-serve: %v", err)
		return 1
	}
	if held != nil {
		// The duplicate, unlike held's own descriptor, outlives exec. It is made
		// this late so that the refresh's auto gc, detached, does not hold the lock,
		// and above the descriptors a shell script redirects, which would close it.
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, held.Fd(), syscall.F_DUPFD, 10); errno != 0 {
			say("git-serve: pass on %s: %v", held.Name(), errno)
			return 1
		}
	}
	say("git-serve: %v", replace())
	return 1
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

// setRequestConfig adds requestConfig to the environment git-shell inherits.
func setRequestConfig(ctx context.Context, s settings, service string, repo *gitrepo.Repo) error {
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		return err
	}
	variables, err := requestConfig(service, s.hooks, snapshot.Upstream, os.Getenv("GIT_CONFIG_COUNT"))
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

// requestConfig is the environment that gives Git, after the count settings the
// environment already has and over the repository's own, what a switched
// repository stores nowhere: git-relay's hook. A repository with an upstream also
// shows no ref but branches, tags and Dolt refs, and its receive-pack starts no
// auto gc, which, detached, would inherit the lock's descriptor and keep the lock
// after the push. The fetch of each refresh still runs it.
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
			settings = append(settings, [2]string{"receive.autogc", "false"})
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

func refuseSpelling(path string) int {
	say("git-serve: %s: name the repository as on GitHub, OWNER/REPO", path)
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
		// Git opens the first of them and no other.
		break
	}
	for _, repo := range repos {
		if relayed, err := repo.Relayed(ctx); relayed || err != nil {
			return relayed, err
		}
	}
	return false, nil
}

// opened returns the directories with a HEAD that git-shell, run in root, may
// open for path, in the order it tries them. known is false for a home directory
// that cannot be looked up.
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
