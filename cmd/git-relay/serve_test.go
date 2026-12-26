package main

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"testing"
	"time"

	"github.com/lmarqs/worker/internal/gitrepo"
	"github.com/lmarqs/worker/internal/relaytest"
)

func TestRefreshClosesALockFileItCouldNotLock(t *testing.T) {
	repo, err := gitrepo.Open(relaytest.NewBare(t, filepath.Join(t.TempDir(), "o", "r.git")))
	if err != nil {
		t.Fatal(err)
	}
	holder, err := repo.OpenLock()
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if err := gitrepo.Lock(holder, time.Second); err != nil {
		t.Fatal(err)
	}
	wait := lockWait
	lockWait = 10 * time.Millisecond
	defer func() { lockWait = wait }()
	// A finalizer would close a file left open, at a time of its own.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	for _, test := range []struct {
		name string
		ctx  context.Context
		want error
		left int // descriptors refresh leaves open
	}{
		{"the lock did not come free", context.Background(), gitrepo.ErrLocked, 0},
		// The goroutine that waits for the lock still uses the file.
		{"told to stop", canceled, context.Canceled, 1},
	} {
		before := descriptorsOn(t, holder.Name())
		if _, err := refresh(test.ctx, settings{}, repo); !errors.Is(err, test.want) {
			t.Errorf("%s: refresh = %v, want %v", test.name, err, test.want)
		}
		if left := descriptorsOn(t, holder.Name()) - before; left != test.left {
			t.Errorf("%s: refresh leaves %d descriptors open, want %d", test.name, left, test.left)
		}
	}
}

// descriptorsOn counts this process's descriptors of the file at path.
func descriptorsOn(t *testing.T, path string) (count int) {
	t.Helper()
	var file, open syscall.Stat_t
	if err := syscall.Stat(path, &file); err != nil {
		t.Fatal(err)
	}
	for descriptor := range 1024 {
		if syscall.Fstat(descriptor, &open) == nil && open.Dev == file.Dev && open.Ino == file.Ino {
			count++
		}
	}
	return count
}

func TestWithoutReceiveGC(t *testing.T) {
	const upstream = "https://github.com/o/r.git"
	first := map[string]string{
		"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "receive.autogc", "GIT_CONFIG_VALUE_0": "false",
	}
	third := map[string]string{
		"GIT_CONFIG_COUNT": "3", "GIT_CONFIG_KEY_2": "receive.autogc", "GIT_CONFIG_VALUE_2": "false",
	}
	for _, test := range []struct {
		name, service, upstream, count string
		want                           map[string]string
	}{
		{"push", "git-receive-pack", upstream, "", first},
		{"push, spelled apart", "git receive-pack", upstream, "0", first},
		{"after what is already set", "git-receive-pack", upstream, "2", third},
		{"push without an upstream", "git-receive-pack", "", "", nil},
		{"fetch", "git-upload-pack", upstream, "", nil},
		{"archive", "git-upload-archive", upstream, "", nil},
	} {
		got, err := withoutReceiveGC(test.service, test.upstream, test.count)
		if err != nil || !maps.Equal(got, test.want) {
			t.Errorf("%s: withoutReceiveGC = %v, %v, want %v", test.name, got, err, test.want)
		}
	}
	for _, count := range []string{"two", "-1", "1 "} {
		if got, err := withoutReceiveGC("git-receive-pack", upstream, count); err == nil {
			t.Errorf("with GIT_CONFIG_COUNT=%q, withoutReceiveGC = %v, want an error", count, got)
		}
	}
}
