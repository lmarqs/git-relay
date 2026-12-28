package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	pushed := append(slices.Clip(mirrored), "receive.autogc=false",
		"receive.denyNonFastForwards=false", "receive.denyDeletes=false", "receive.denyDeleteCurrent=ignore")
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

// Git runs no hook where it finds none, and then takes every push.
func TestCheckHook(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	write := func(mode os.FileMode) func(string) error {
		return func(hook string) error { return os.WriteFile(hook, []byte("#!/bin/sh\n"), mode) }
	}
	ours := func(hook string) error { return os.Symlink(self, hook) }
	for _, test := range []struct {
		name    string
		make    func(hook string) error
		refused bool
	}{
		{"a link to this program", ours, false},
		{"missing", func(string) error { return nil }, true},
		{"a directory", func(hook string) error { return os.Mkdir(hook, 0o755) }, true},
		{"another program", write(0o755), true},
		{"a file that does not run", write(0o644), true},
		{"this program, which does not run", func(hook string) error {
			info, err := os.Stat(self)
			if err != nil {
				return err
			}
			t.Cleanup(func() {
				if err := os.Chmod(self, info.Mode()); err != nil {
					t.Error(err)
				}
			})
			return errors.Join(os.Chmod(self, 0o644), ours(hook))
		}, true},
	} {
		hooks := t.TempDir()
		if err := test.make(filepath.Join(hooks, "pre-receive")); err != nil {
			t.Fatal(err)
		}
		if err := checkHook(hooks); (err != nil) != test.refused {
			t.Errorf("%s: checkHook = %v, want refused %v", test.name, err, test.refused)
		}
	}
}

// The program can stop being one this user runs while it serves, as when an
// upgrade installs it with other permissions. Git would then take the push
// without asking anyone.
func TestServeRefusesAPushWhoseHookWouldNotRun(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(self)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(self, info.Mode()); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(self, 0o644); err != nil {
		t.Fatal(err)
	}
	root, hooks := t.TempDir(), t.TempDir()
	if err := os.Symlink(self, filepath.Join(hooks, "pre-receive")); err != nil {
		t.Fatal(err)
	}
	relaytest.NewBare(t, filepath.Join(root, "o", "r.git"))
	policy, err := filepath.Abs(examplePolicy)
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	replaceLog(t, func(message string) { logged = append(logged, message) })
	t.Setenv("SSH_ORIGINAL_COMMAND", "git-receive-pack 'o/r.git'")
	t.Setenv("GIT_ACTOR", "user-1")

	// No git-shell is there: a push let through would replace the test.
	code, got := said(t, func() int {
		return serve(context.Background(),
			settings{root: root, policy: policy, hooks: hooks, gitShell: filepath.Join(root, "no-shell")})
	})

	const want = "push refused: o/r: the server's pre-receive hook is not git-relay's; ask the server's owner\n"
	if code != 1 || got != want {
		t.Errorf("serve = %d, wrote %q; want 1 and %q", code, got, want)
	}
	if repair := "; as root, run: chmod 755 '" + self + "'"; len(logged) != 1 || !strings.HasSuffix(logged[0], repair) {
		t.Errorf("logged %q, want one message that ends with %q", logged, repair)
	}
}

func TestServeLogsHowToRepairTheHook(t *testing.T) {
	self, err := thisProgram()
	if err != nil {
		t.Fatal(err)
	}
	policy, err := filepath.Abs(examplePolicy)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	relaytest.NewBare(t, filepath.Join(root, "o", "r.git"))
	t.Setenv("SSH_ORIGINAL_COMMAND", "git-receive-pack 'o/r.git'")
	t.Setenv("GIT_ACTOR", "user-1")
	for name, test := range map[string]struct {
		target string
		reason func(hook string) string
	}{
		"no link":                   {"", func(hook string) string { return "stat " + hook + ": no such file or directory" }},
		"a link that leads away":    {"/nowhere/git-relay", func(hook string) string { return "stat " + hook + ": no such file or directory" }},
		"a link to another program": {"/bin/sh", func(hook string) string { return hook + " is not " + self }},
	} {
		t.Run(name, func(t *testing.T) {
			hooks := filepath.Join(t.TempDir(), "git-relay", "hooks")
			hook := filepath.Join(hooks, "pre-receive")
			if test.target != "" {
				if err := errors.Join(os.MkdirAll(hooks, 0o755), os.Symlink(test.target, hook)); err != nil {
					t.Fatal(err)
				}
			}
			var logged []string
			replaceLog(t, func(message string) { logged = append(logged, message) })

			code, got := said(t, func() int {
				return serve(context.Background(),
					settings{root: root, policy: policy, hooks: hooks, gitShell: filepath.Join(root, "no-shell")})
			})

			const want = "push refused: o/r: the server's pre-receive hook is not git-relay's; ask the server's owner\n"
			if code != 1 || got != want {
				t.Errorf("serve = %d, wrote %q; want 1 and %q", code, got, want)
			}
			begins := "refusing o/r: the server's pre-receive hook is not git-relay's: " + test.reason(hook) + "; as root, run: "
			if len(logged) != 1 || !strings.HasPrefix(logged[0], begins) {
				t.Fatalf("logged %q, want one message that begins with %q", logged, begins)
			}
			if runtime.GOOS != "linux" {
				t.Skip("the command is for a server, which has GNU's ln")
			}
			repair := strings.TrimPrefix(logged[0], begins)
			if out, err := exec.Command("sh", "-c", "umask 077; "+repair).CombinedOutput(); err != nil {
				t.Fatalf("%s: %v: %s", repair, err, out)
			}
			if err := checkHook(hooks); err != nil {
				t.Errorf("after %s: %v", repair, err)
			}
			info, err := os.Stat(hooks)
			if err != nil || info.Mode().Perm() != 0o755 {
				t.Errorf("after %s: %s is %v, %v, want mode 755", repair, hooks, info.Mode(), err)
			}
			if test.target != "" {
				return
			}
			info, err = os.Stat(filepath.Dir(hooks))
			if err != nil || info.Mode().Perm() != 0o755 {
				t.Errorf("after %s: the parent is %v, %v, want mode 755", repair, info.Mode(), err)
			}
		})
	}
}

// said runs start, and returns its exit code and what it wrote to standard error.
func said(t *testing.T, start func() int) (code int, text string) {
	t.Helper()
	written, err := os.Create(filepath.Join(t.TempDir(), "written"))
	if err != nil {
		t.Fatal(err)
	}
	defer written.Close()
	stderr := os.Stderr
	os.Stderr = written
	defer func() { os.Stderr = stderr }()
	code = start()
	content, err := os.ReadFile(written.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(content)
}

func TestServeLogsWhatOnlyTheOwnerMayRead(t *testing.T) {
	relaytest.Isolate(t)
	root := t.TempDir()
	repo, upstream := filepath.Join(root, "o", "r.git"), filepath.Join(t.TempDir(), "o", "r.git")
	relaytest.NewBare(t, repo)
	relaytest.NewBare(t, upstream)
	work := relaytest.NewWork(t)
	work.Git(t, "push", "-q", upstream, work.Commit(t, "one", nil)+":refs/heads/stuck")
	relaytest.Git(t, repo, "config", "remote.github.url", "file://"+upstream)
	// What a Git that was killed leaves behind.
	lock := filepath.Join(repo, "refs", "heads", "stuck.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	policy, err := filepath.Abs(examplePolicy)
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	replaceLog(t, func(message string) { logged = append(logged, message) })
	t.Setenv("SSH_ORIGINAL_COMMAND", "git-upload-pack 'o/r.git'")
	t.Setenv("GIT_ACTOR", "user-1")
	s := settings{root: root, policy: policy, branchPrefix: "agents/", gitShell: filepath.Join(root, "no-shell")}

	code, got := said(t, func() int { return serve(context.Background(), s) })

	const want = "fetch refused: o/r: cannot refresh from the upstream; ask the server's owner\n"
	if code != 1 || got != want {
		t.Errorf("serve = %d, wrote %q; want 1 and %q", code, got, want)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "o/r") || !strings.Contains(logged[0], lock) {
		t.Errorf("logged %q, want one message that names o/r and %s", logged, lock)
	}
}

func TestServeLogsThatARepositoryIsALink(t *testing.T) {
	relaytest.Isolate(t)
	root, outside := t.TempDir(), t.TempDir()
	relaytest.NewBare(t, filepath.Join(outside, "r.git"))
	if err := os.Symlink(outside, filepath.Join(root, "o")); err != nil {
		t.Fatal(err)
	}
	var logged []string
	replaceLog(t, func(message string) { logged = append(logged, message) })
	t.Setenv("SSH_ORIGINAL_COMMAND", "git-upload-pack 'o/r.git'")
	t.Setenv("GIT_ACTOR", "user-1")

	code, got := said(t, func() int { return serve(context.Background(), settings{root: root}) })

	const want = "fetch refused: o/r: cannot open the repository; ask the server's owner\n"
	if code != 1 || got != want {
		t.Errorf("serve = %d, wrote %q; want 1 and %q", code, got, want)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "o/r") || !strings.Contains(logged[0], "symbolic link") {
		t.Errorf("logged %q, want one message that names o/r and the link", logged)
	}
}

func TestACancelledRequestIsNoFault(t *testing.T) {
	var logged []string
	replaceLog(t, func(message string) { logged = append(logged, message) })
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	got := fault(canceled, "o/r", "cannot read the repository", errors.New("git config: signal: terminated"))

	if want := cancelledRequest; got != want || len(logged) != 0 {
		t.Errorf("fault = %q and logged %q, want %q and nothing", got, logged, want)
	}
}

func TestServeRefusesARepositoryItCannotReadAfterTheRefresh(t *testing.T) {
	relaytest.Isolate(t)
	root := t.TempDir()
	relaytest.NewBare(t, filepath.Join(root, "o", "r.git"))
	policy, err := filepath.Abs(examplePolicy)
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	// The refresh lists the refs first.
	bin, listed := t.TempDir(), filepath.Join(t.TempDir(), "listed")
	relaytest.WriteScript(t, filepath.Join(bin, "git"), `case "$*" in *for-each-ref*)
if [ -e '`+listed+`' ]; then echo 'fatal: cannot read `+root+`' >&2; exit 128; fi
: > '`+listed+`';; esac
exec '`+git+`' "$@"`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var logged []string
	replaceLog(t, func(message string) { logged = append(logged, message) })
	t.Setenv("SSH_ORIGINAL_COMMAND", "git-upload-pack 'o/r.git'")
	t.Setenv("GIT_ACTOR", "user-1")

	code, got := said(t, func() int {
		return serve(context.Background(), settings{root: root, policy: policy, gitShell: filepath.Join(root, "no-shell")})
	})

	const want = "fetch refused: o/r: cannot read the repository; ask the server's owner\n"
	if code != 1 || got != want {
		t.Errorf("serve = %d, wrote %q; want 1 and %q", code, got, want)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "o/r") || !strings.Contains(logged[0], root) {
		t.Errorf("logged %q, want one message that names o/r and %s", logged, root)
	}
}

func TestHandOver(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, c := range map[string]struct {
		ctx    context.Context
		runs   bool
		want   string
		logged []string
	}{
		"git-shell does not start": {
			context.Background(), true, "push refused: o/r: cannot start git-shell; ask the server's owner\n",
			[]string{"refusing o/r: cannot start git-shell: run /srv/git-shell: no such file"},
		},
		"told to stop": {canceled, false, "push refused: o/r: " + cancelledRequest + "\n", nil},
	} {
		t.Run(name, func(t *testing.T) {
			var logged []string
			replaceLog(t, func(message string) { logged = append(logged, message) })
			ran := false

			code, got := said(t, func() int {
				return handOver(c.ctx, "push", "o/r", func() error {
					ran = true
					return errors.New("run /srv/git-shell: no such file")
				})
			})

			if code != 1 || got != c.want || ran != c.runs {
				t.Errorf("handOver = %d, wrote %q, ran %v; want 1, %q, %v", code, got, ran, c.want, c.runs)
			}
			if !slices.Equal(logged, c.logged) {
				t.Errorf("logged %q, want %q", logged, c.logged)
			}
		})
	}
}
