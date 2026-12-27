package gitrepo

// git-relay and the Bash scripts keep out of each other with flock(2) on two
// files. <root>/.relay-settings.lock stands for the settings of every
// repository: shared to serve or sync one, held alone to change one.
// <repo>/git-sync.lock stands for one repository: held alone to change it,
// shared by a script that only reads it. Take the settings lock first, never
// while holding a repository's.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ErrLocked says that a lock did not come free in time.
var ErrLocked = errors.New("locked by another operation")

// SettingsWait is how long a change of settings waits for the requests under
// way.
const SettingsWait = 5 * time.Minute

const (
	repoLockFile     = "git-sync.lock"
	settingsLockFile = ".relay-settings.lock"
	// lockVariable tells the pre-receive hook which descriptor holds the
	// repository's lock file.
	lockVariable = "GIT_RELAY_LOCK_FD"

	defaultLockWait = 150 * time.Second
	lockPoll        = 50 * time.Millisecond
	noLimit         = time.Duration(math.MaxInt64)
)

// RepoLock is the open file of a repository's lock, locked or not.
type RepoLock struct {
	file *os.File
	wait time.Duration
}

// Lock holds the repository's lock alone. It waits until ctx ends, and gives up
// with ErrLocked after 150 s, or what LimitLock set. Whoever takes the settings
// lock too takes that one first.
func (r *Repo) Lock(ctx context.Context) (*RepoLock, error) {
	file, err := os.OpenFile(filepath.Join(r.dir, repoLockFile), os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	lock := &RepoLock{file: file, wait: r.lockWait}
	if err := lock.Lock(ctx); err != nil {
		file.Close()
		return nil, err
	}
	return lock, nil
}

// KeepLockFromChildren keeps the lock file that HandOn passed to this process, if
// any, from the processes that it starts from then on.
func KeepLockFromChildren() {
	if descriptor, err := strconv.Atoi(os.Getenv(lockVariable)); err == nil {
		syscall.CloseOnExec(descriptor)
	}
}

// InheritedLock takes over the lock file of the repository at dir as HandOn
// passed it to this process, open and unlocked: a lock taken on it lasts until
// every process that holds that open file has ended. It is nil when the
// environment names no descriptor of the file.
func InheritedLock(dir string) *RepoLock {
	descriptor, err := strconv.Atoi(os.Getenv(lockVariable))
	if err != nil {
		return nil
	}
	var held, wanted syscall.Stat_t
	if syscall.Fstat(descriptor, &held) != nil || syscall.Stat(filepath.Join(dir, repoLockFile), &wanted) != nil {
		return nil
	}
	if held.Dev != wanted.Dev || held.Ino != wanted.Ino {
		return nil
	}
	return &RepoLock{file: os.NewFile(uintptr(descriptor), repoLockFile), wait: defaultLockWait}
}

// LimitLock sets how long to wait for the repository's lock; 0 keeps 150 s.
func (r *Repo) LimitLock(d time.Duration) {
	if d > 0 {
		r.lockWait = d
	}
}

// Lock locks the open file again, or for the first time, as Repo.Lock does.
func (l *RepoLock) Lock(ctx context.Context) error {
	return flock(ctx, l.file, syscall.LOCK_EX, l.wait, lockPoll)
}

// Unlock releases the lock and keeps the file open.
func (l *RepoLock) Unlock() error { return syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN) }

// Close closes the file, which releases the lock unless HandOn passed it on.
func (l *RepoLock) Close() error { return l.file.Close() }

// HandOn keeps the file open in the program this process becomes, and returns
// environ with the variable that tells InheritedLock where.
func (l *RepoLock) HandOn(environ []string) ([]string, error) {
	// Unlike l's own descriptor, the duplicate is not close-on-exec.
	descriptor, err := syscall.Dup(int(l.file.Fd()))
	if err != nil {
		return nil, fmt.Errorf("pass on %s: %w", l.file.Name(), err)
	}
	env := slices.DeleteFunc(slices.Clone(environ), func(variable string) bool {
		return strings.HasPrefix(variable, lockVariable+"=")
	})
	return append(env, lockVariable+"="+strconv.Itoa(descriptor)), nil
}

// SettingsLock is the lock on the settings of every repository under a root.
type SettingsLock struct{ file *os.File }

// ShareSettings keeps the settings under root as they are, beside others that
// do, until the lock is closed: take it before reading one, and before any
// repository's lock. It waits for a change under way until ctx ends.
func ShareSettings(ctx context.Context, root string) (*SettingsLock, error) {
	return lockSettings(ctx, root, syscall.LOCK_SH, noLimit)
}

// ChangeSettings waits at most wait for the requests under way to end, and holds
// others back until the lock is closed. Take it before a repository's lock.
func ChangeSettings(ctx context.Context, root string, wait time.Duration) (*SettingsLock, error) {
	lock, err := lockSettings(ctx, root, syscall.LOCK_EX, wait)
	if errors.Is(err, ErrLocked) {
		err = fmt.Errorf("requests are still under way after %v, so nothing changed: %w", wait, err)
	}
	return lock, err
}

func lockSettings(ctx context.Context, root string, how int, limit time.Duration) (*SettingsLock, error) {
	// A lock needs no write access, which the publisher does not have there.
	file, err := os.OpenFile(filepath.Join(root, settingsLockFile), os.O_RDONLY|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	if err := flock(ctx, file, how, limit, lockPoll); err != nil {
		file.Close()
		return nil, err
	}
	return &SettingsLock{file}, nil
}

// Close releases the lock unless HandOn passed it on.
func (l *SettingsLock) Close() error { return l.file.Close() }

// HandOn keeps the lock held by the program this process becomes and by what
// that starts.
func (l *SettingsLock) HandOn() error {
	// The duplicate, unlike l's own descriptor, outlives exec. It is above the
	// descriptors a shell script redirects, which would close it.
	if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, l.file.Fd(), syscall.F_DUPFD, 10); errno != 0 {
		return fmt.Errorf("pass on %s: %w", l.file.Name(), errno)
	}
	return nil
}

// flock waits for how, LOCK_SH or LOCK_EX, on f. It tries at least once unless
// ctx has ended, gives up with ErrLocked after limit and with ctx.Err() when
// ctx ends. It never blocks in the kernel, so the caller may close f whatever it
// returns.
func flock(ctx context.Context, f *os.File, how int, limit, poll time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, syscall.EWOULDBLOCK):
			return fmt.Errorf("lock %s: %w", f.Name(), err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(poll, time.Until(deadline))):
		}
		if !time.Now().Before(deadline) {
			return ErrLocked
		}
	}
}
