package gitrepo

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrLocked says that a lock did not come free in time.
var ErrLocked = errors.New("locked by another operation")

const lockPoll = 50 * time.Millisecond

// OpenLock opens the file that stands for the repository's lock, the one the
// Bash scripts lock. Closing it releases the lock.
func (r *Repo) OpenLock() (*os.File, error) {
	return os.OpenFile(filepath.Join(r.dir, "git-sync.lock"), os.O_RDWR|os.O_CREATE, 0o644)
}

// OpenSettingsLock opens the file that stands for the lock on the settings of
// every repository under root: held shared by whatever serves or syncs one, and
// alone to change a setting. The Bash scripts lock the same file.
func OpenSettingsLock(root string) (*os.File, error) {
	// A lock needs no write access, which the publisher does not have there.
	return os.OpenFile(filepath.Join(root, "relay-settings.lock"), os.O_RDONLY|os.O_CREATE, 0o644)
}

// Share locks f beside others that share it, waiting for as long as one holds it
// alone.
func Share(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return fmt.Errorf("lock %s: %w", f.Name(), err)
	}
	return nil
}

// Lock locks f, waiting at most wait for whoever holds it.
func Lock(f *os.File, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, syscall.EWOULDBLOCK):
			return fmt.Errorf("lock %s: %w", f.Name(), err)
		}
		time.Sleep(min(lockPoll, time.Until(deadline)))
		if !time.Now().Before(deadline) {
			return ErrLocked
		}
	}
}

// Unlock releases the lock on f, which stays open.
func Unlock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
