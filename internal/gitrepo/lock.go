package gitrepo

// Processes of git-relay keep out of each other with flock(2) on
// <repo>/git-sync.lock, held alone to change a repository.

import (
	"context"
	"errors"
	"fmt"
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

const (
	repoLockFile = "git-sync.lock"
	// lockVariable tells the pre-receive hook which descriptor holds the
	// repository's lock file.
	lockVariable = "GIT_RELAY_LOCK_FD"

	defaultLockWait = 150 * time.Second
	lockPoll        = 50 * time.Millisecond
)

// RepoLock is the open file of a repository's lock, locked or not.
type RepoLock struct {
	file *os.File
	wait time.Duration
}

// Lock holds the repository's lock alone. It waits until ctx ends, and gives up
// with ErrLocked after 150 s, or what LimitLock set.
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
	return flock(ctx, l.file, l.wait, lockPoll)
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

// flock waits to hold f alone. It tries at least once unless
// ctx has ended, gives up with ErrLocked after limit and with ctx.Err() when
// ctx ends. It never blocks in the kernel, so the caller may close f whatever it
// returns.
func flock(ctx context.Context, f *os.File, limit, poll time.Duration) error {
	deadline := time.Now().Add(limit)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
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
