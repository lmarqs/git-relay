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
