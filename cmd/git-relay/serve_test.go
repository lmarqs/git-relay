package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

func TestRefreshClosesALockFileItCouldNotLock(t *testing.T) {
	repo, err := gitrepo.Open(relaytest.NewBare(t, filepath.Join(t.TempDir(), "o", "r.git")))
	if err != nil {
		t.Fatal(err)
	}
	holder, err := repo.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	repo.LimitLock(10 * time.Millisecond)
	// A finalizer would close a file left open, at a time of its own.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	file := filepath.Join(repo.Path(), "git-sync.lock")

	for _, test := range []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"the lock did not come free", context.Background(), gitrepo.ErrLocked},
		{"told to stop", canceled, context.Canceled},
	} {
		before := descriptorsOn(t, file)
		if _, err := refresh(test.ctx, settings{}, repo); !errors.Is(err, test.want) {
			t.Errorf("%s: refresh = %v, want %v", test.name, err, test.want)
		}
		if left := descriptorsOn(t, file) - before; left != 0 {
			t.Errorf("%s: refresh leaves %d descriptors open, want 0", test.name, left)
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

func TestRequestConfig(t *testing.T) {
	const upstream, hooks = "https://github.com/o/r.git", "/hooks"
	local := []string{"core.hooksPath=/hooks"}
	mirrored := append(slices.Clip(local),
		"transfer.hideRefs=refs/", "transfer.hideRefs=!refs/heads/", "transfer.hideRefs=!refs/tags/",
		"transfer.hideRefs=!refs/dolt/")
	pushed := append(slices.Clip(mirrored), "receive.autogc=false")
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
		{"fetch", "git-upload-pack", upstream, "", environment(0, mirrored)},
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

func TestLinkHookKeepsALinkToThisProgram(t *testing.T) {
	hooks := filepath.Join(t.TempDir(), "relay-hooks")
	link := func() os.FileInfo {
		t.Helper()
		if err := linkHook(hooks); err != nil {
			t.Fatal(err)
		}
		info, err := os.Lstat(filepath.Join(hooks, "pre-receive"))
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	if first, second := link(), link(); !os.SameFile(first, second) {
		t.Error("a link to this program was replaced")
	}
}
