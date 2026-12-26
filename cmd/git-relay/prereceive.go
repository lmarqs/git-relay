package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/lmarqs/worker/internal/gitleaks"
	"github.com/lmarqs/worker/internal/gitrepo"
	"github.com/lmarqs/worker/internal/publisher"
	"github.com/lmarqs/worker/internal/relay"
)

// preReceive is the pre-receive hook. Git runs it in the repository, with the
// ref updates of a push on standard input, and takes all of them or none.
func preReceive(ctx context.Context, s settings) int {
	updates, err := readUpdates(os.Stdin)
	if err != nil {
		say("push refused: %v", err)
		return 1
	}
	repo, err := gitrepo.Open(".")
	if err != nil {
		say("push refused: %v", err)
		return 1
	}
	snapshot, err := repo.Snapshot(ctx)
	if err != nil {
		say("push refused: %s: %v", fullName(repo), err)
		return 1
	}
	var lockFile *os.File
	if snapshot.Upstream != "" {
		if lockFile = inheritedLock(repo); lockFile == nil {
			say("push refused: %s takes pushes only through git-serve", fullName(repo))
			return 1
		}
	}
	refusal := relay.AcceptPush(ctx, os.Getenv("GIT_ACTOR"), snapshot, updates, relay.PushDeps{
		Commits: repo.Commits(),
		Scan:    gitleaks.Scanner(s.gitleaks, repo.Path()),
		Publish: publish(s, repo, snapshot.Upstream, lockFile, updates),
	})
	if refusal != "" {
		// AcceptPush has filtered it, and alone may say that a ref moved.
		fmt.Fprintln(os.Stderr, refusal)
		return 1
	}
	return 0
}

// readUpdates reads "old new ref" lines. An all-zero ID stands for no object.
func readUpdates(input io.Reader) ([]relay.Update, error) {
	text, err := io.ReadAll(input)
	if err != nil {
		return nil, err
	}
	var updates []relay.Update
	for line := range strings.Lines(string(text)) {
		// Not strings.Fields: a ref name may hold what Unicode counts as a space.
		fields := strings.Split(strings.TrimSuffix(line, "\n"), " ")
		if len(fields) != 3 {
			return nil, fmt.Errorf("unexpected ref update %q", line)
		}
		updates = append(updates, relay.Update{Ref: fields[2], Old: objectOrNone(fields[0]), New: objectOrNone(fields[1])})
	}
	return updates, nil
}

func objectOrNone(id string) string {
	if strings.Trim(id, "0") == "" {
		return ""
	}
	return id
}

// inheritedLock is the repository's lock file as git-serve opened it, on a
// descriptor that git-receive-pack holds too: a lock taken on it lasts until
// git-receive-pack has updated the refs and ended. It is nil when the
// environment names no descriptor of that file.
func inheritedLock(repo *gitrepo.Repo) *os.File {
	descriptor, err := strconv.Atoi(os.Getenv("GIT_RELAY_LOCK_FD"))
	if err != nil {
		return nil
	}
	var held, wanted syscall.Stat_t
	if syscall.Fstat(descriptor, &held) != nil || syscall.Stat(filepath.Join(repo.Path(), "git-sync.lock"), &wanted) != nil {
		return nil
	}
	if held.Dev != wanted.Dev || held.Ino != wanted.Ino {
		return nil
	}
	// Nothing this hook starts is to hold the lock.
	syscall.CloseOnExec(descriptor)
	return os.NewFile(uintptr(descriptor), "git-sync.lock")
}

// publish sends a push to the daemon under the repository's lock, which it
// leaves taken, unless a refresh since the push was judged has left no room for
// updates here. It tells the pusher why there is no outcome.
func publish(s settings, repo *gitrepo.Repo, upstream string, lockFile *os.File, updates []relay.Update) relay.Publish {
	return func(ctx context.Context, publications []relay.Publication) (relay.Outcome, error) {
		send := func() (relay.Outcome, error) {
			if err := lock(ctx, lockFile); err != nil {
				return relay.Outcome{}, err
			}
			installed, err := repo.Installed(ctx)
			if err != nil {
				return relay.Outcome{}, err
			}
			if !relay.RoomFor(installed, updates) {
				return relay.Outcome{Result: relay.Moved}, nil
			}
			quarantine, err := shareWithGroup(os.Getenv("GIT_QUARANTINE_PATH"))
			if err != nil {
				return relay.Outcome{}, err
			}
			session := publisher.Session{Repo: repo.Path(), URL: upstream, Quarantine: quarantine}
			return publisher.Client{Socket: s.socket}.Publish(session)(ctx, publications)
		}
		outcome, err := send()
		if err != nil {
			say("push refused: %s: %v", fullName(repo), err)
			return outcome, err
		}
		if outcome.Result == relay.Unreachable {
			if err := repo.MarkOutage(time.Now()); err != nil {
				say("warning: %s: %v", fullName(repo), err)
			}
		}
		return outcome, nil
	}
}

// shareWithGroup lets the daemon, which is in the git group, read the objects in
// quarantine, as chmod -R g+rX would: Git makes the directory closed to all but
// its owner. It returns the directory's absolute path.
func shareWithGroup(quarantine string) (string, error) {
	if quarantine == "" {
		return "", errors.New("GIT_QUARANTINE_PATH is not set")
	}
	dir, err := filepath.Abs(quarantine)
	if err != nil {
		return "", err
	}
	return dir, filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		// A link's mode is its target's, which may be anything.
		if err != nil || entry.Type()&fs.ModeSymlink != 0 {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		mode := info.Mode() | 0o040
		if info.IsDir() || info.Mode()&0o111 != 0 {
			mode |= 0o010
		}
		return os.Chmod(path, mode)
	})
}
