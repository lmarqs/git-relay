package gitrepo

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openLock(t *testing.T, r *Repo) *os.File {
	t.Helper()
	f, err := r.OpenLock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestLock(t *testing.T) {
	r := newRepo(t)
	first, second, third := openLock(t, r), openLock(t, r), openLock(t, r)
	if want := filepath.Join(r.Path(), "git-sync.lock"); first.Name() != want {
		t.Errorf("lock file = %q, want %q", first.Name(), want)
	}
	if err := Lock(first, time.Second); err != nil {
		t.Fatalf("free lock: %v", err)
	}

	start := time.Now()
	if err := Lock(second, 200*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Errorf("held lock: %v, want ErrLocked", err)
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Errorf("gave up after %v, want at least 200ms", elapsed)
	}

	first.Close()
	if err := Lock(second, time.Second); err != nil {
		t.Fatalf("released lock: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- Lock(third, 10*time.Second) }()
	select {
	case err := <-waited:
		t.Fatalf("waiter returned while the lock was held: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	second.Close()
	if err := <-waited; err != nil {
		t.Errorf("waiter: %v", err)
	}
}

func TestLockDoesNotTakeALockThatComesFreeAfterTheLimit(t *testing.T) {
	r := newRepo(t)
	holder, waiter := openLock(t, r), openLock(t, r)
	if err := Lock(holder, time.Second); err != nil {
		t.Fatal(err)
	}
	// A poll that would pass the limit, with room for a slow machine around the
	// release.
	poll := lockPoll
	lockPoll = 2 * time.Second
	t.Cleanup(func() { lockPoll = poll })
	released := time.AfterFunc(500*time.Millisecond, func() { holder.Close() })
	t.Cleanup(func() { released.Stop() })

	if err := Lock(waiter, 100*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Errorf("Lock = %v, want ErrLocked", err)
	}
}

func TestLockWithoutAWaitStillTries(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	first, second := openLock(t, r), openLock(t, r)

	if err := Lock(first, 0); err != nil {
		t.Errorf("free lock: %v", err)
	}
	if err := Lock(second, 0); !errors.Is(err, ErrLocked) {
		t.Errorf("held lock: %v, want ErrLocked", err)
	}
}
