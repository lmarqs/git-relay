package main

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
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

func TestAChangeOfSettingsGivesUp(t *testing.T) {
	s := settings{root: t.TempDir()}
	request, err := gitrepo.OpenSettingsLock(s.root)
	if err != nil {
		t.Fatal(err)
	}
	defer request.Close()
	if err := gitrepo.Share(request); err != nil {
		t.Fatal(err)
	}
	wait := settingsWait
	settingsWait = 10 * time.Millisecond
	defer func() { settingsWait = wait }()

	_, err = changeSettings(context.Background(), s)

	if !errors.Is(err, gitrepo.ErrLocked) || !strings.Contains(err.Error(), "nothing changed") {
		t.Errorf("changeSettings = %v, want ErrLocked and that nothing changed", err)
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

func TestRequestConfig(t *testing.T) {
	const upstream, hooks = "https://github.com/o/r.git", "/hooks"
	local := []string{"core.hooksPath=/hooks"}
	switched := append(slices.Clip(local),
		"transfer.hideRefs=refs/", "transfer.hideRefs=!refs/heads/", "transfer.hideRefs=!refs/tags/",
		"transfer.hideRefs=!refs/dolt/")
	pushed := append(slices.Clip(switched), "receive.autogc=false")
	// What GIT_CONFIG_COUNT and its variables hold after after settings of the environment's.
	environment := func(after int, settings []string) map[string]string {
		want := map[string]string{"GIT_CONFIG_COUNT": strconv.Itoa(after + len(settings))}
		for i, setting := range settings {
			key, value, _ := strings.Cut(setting, "=")
			want["GIT_CONFIG_KEY_"+strconv.Itoa(after+i)] = key
			want["GIT_CONFIG_VALUE_"+strconv.Itoa(after+i)] = value
		}
		return want
	}
	for _, test := range []struct {
		name, service, upstream, count string
		want                           map[string]string
	}{
		{"push", "git-receive-pack", upstream, "", environment(0, pushed)},
		{"push, spelled apart", "git receive-pack", upstream, "0", environment(0, pushed)},
		{"after what is already set", "git-receive-pack", upstream, "2", environment(2, pushed)},
		{"push without an upstream", "git-receive-pack", "", "", environment(0, local)},
		{"fetch without an upstream", "git-upload-pack", "", "", environment(0, local)},
		{"fetch", "git-upload-pack", upstream, "", environment(0, switched)},
	} {
		got, err := requestConfig(test.service, hooks, test.upstream, test.count)
		if err != nil || !maps.Equal(got, test.want) {
			t.Errorf("%s: requestConfig = %v, %v, want %v", test.name, got, err, test.want)
		}
	}
	for _, count := range []string{"two", "-1", "1 "} {
		if got, err := requestConfig("git-receive-pack", hooks, upstream, count); err == nil {
			t.Errorf("with GIT_CONFIG_COUNT=%q, requestConfig = %v, want an error", count, got)
		}
	}
}
