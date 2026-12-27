package gitrepo

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

// takeLock holds the repository's lock until the test ends.
func takeLock(t *testing.T, r *Repo) *RepoLock {
	t.Helper()
	l, err := r.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// openLock returns the repository's lock file, open and unlocked. Open every one
// a test needs before locking any.
func openLock(t *testing.T, r *Repo) *RepoLock {
	t.Helper()
	l := takeLock(t, r)
	if err := l.Unlock(); err != nil {
		t.Fatal(err)
	}
	return l
}

func lockWithin(l *RepoLock, wait time.Duration) error {
	l.wait = wait
	return l.Lock(context.Background())
}

func shareSettings(t *testing.T, root string) *SettingsLock {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l, err := ShareSettings(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// flocked locks path as how says, as a script would and without this package.
func flocked(t *testing.T, path string, how int) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		t.Fatalf("flock %s: %v", path, err)
	}
	return f
}

// descriptorsOn returns this process's descriptors of the file at path.
func descriptorsOn(t *testing.T, path string) (descriptors []int) {
	t.Helper()
	var file, open syscall.Stat_t
	if err := syscall.Stat(path, &file); err != nil {
		t.Fatal(err)
	}
	for descriptor := range 1024 {
		if syscall.Fstat(descriptor, &open) == nil && open.Dev == file.Dev && open.Ino == file.Ino {
			descriptors = append(descriptors, descriptor)
		}
	}
	return descriptors
}

func closedOnExec(t *testing.T, descriptor int) bool {
	t.Helper()
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(descriptor), syscall.F_GETFD, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	return flags&syscall.FD_CLOEXEC != 0
}

// Not parallel: the umask, which would hide a mode wider than 0644, is the whole
// process's.
func TestLockFiles(t *testing.T) {
	r := newRepo(t)
	root := t.TempDir()
	umask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(umask) })

	takeLock(t, r)
	shareSettings(t, root)

	for _, file := range []string{filepath.Join(r.Path(), "git-sync.lock"), filepath.Join(root, ".relay-settings.lock")} {
		info, err := os.Stat(file)
		if err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %o, want 644", file, info.Mode().Perm())
		}
	}
}

func TestLock(t *testing.T) {
	r := newRepo(t)
	first, second, third := openLock(t, r), openLock(t, r), openLock(t, r)
	if want := filepath.Join(r.Path(), "git-sync.lock"); first.file.Name() != want {
		t.Errorf("lock file = %q, want %q", first.file.Name(), want)
	}
	if err := lockWithin(first, time.Second); err != nil {
		t.Fatalf("free lock: %v", err)
	}

	start := time.Now()
	if err := lockWithin(second, 200*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Errorf("held lock: %v, want ErrLocked", err)
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Errorf("gave up after %v, want at least 200ms", elapsed)
	}

	first.Close()
	if err := lockWithin(second, time.Second); err != nil {
		t.Fatalf("released lock: %v", err)
	}

	waited := make(chan error, 1)
	go func() { waited <- lockWithin(third, 10*time.Second) }()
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
	if err := lockWithin(holder, time.Second); err != nil {
		t.Fatal(err)
	}
	released := time.AfterFunc(500*time.Millisecond, func() { holder.Close() })
	t.Cleanup(func() { released.Stop() })

	// A poll that would pass the limit, with room for a slow machine around the
	// release.
	err := flock(context.Background(), waiter.file, syscall.LOCK_EX, 100*time.Millisecond, 2*time.Second)

	if !errors.Is(err, ErrLocked) {
		t.Errorf("flock = %v, want ErrLocked", err)
	}
}

func TestLockWithoutAWaitStillTries(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	first, second := openLock(t, r), openLock(t, r)

	if err := lockWithin(first, 0); err != nil {
		t.Errorf("free lock: %v", err)
	}
	if err := lockWithin(second, 0); !errors.Is(err, ErrLocked) {
		t.Errorf("held lock: %v, want ErrLocked", err)
	}
}

func TestLockIsNotTakenOnceItsContextHasEnded(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := r.Lock(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("Lock of a free lock = %v, want context.Canceled", err)
	}
}

func TestSettingsLock(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first, second := shareSettings(t, root), shareSettings(t, root)
	if _, err := ChangeSettings(context.Background(), root, 10*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Errorf("a change while two share = %v, want ErrLocked", err)
	}
	first.Close()
	second.Close()

	change, err := ChangeSettings(context.Background(), root, time.Second)
	if err != nil {
		t.Fatalf("a change once nobody shares: %v", err)
	}
	brief, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := ShareSettings(brief, root); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("sharing during a change = %v, want it to wait", err)
	}
	change.Close()
	shareSettings(t, root)
}

func TestRepoLockWaitsForASharedFlock(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	held := flocked(t, filepath.Join(r.Path(), "git-sync.lock"), syscall.LOCK_SH)
	r.LimitLock(100 * time.Millisecond)

	if _, err := r.Lock(context.Background()); !errors.Is(err, ErrLocked) {
		t.Errorf("Lock beside a shared flock = %v, want ErrLocked", err)
	}
	// Not Close: a child that another test is forking holds a duplicate until it
	// execs, which would keep the file locked past the 100 ms.
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	takeLock(t, r)
}

// On synctest's clock, which the waits' polling alone moves on.
func TestLockWaits(t *testing.T) {
	t.Parallel()
	// Made out here, as it runs git.
	r := newRepo(t)
	// A root of its own for each: a file an earlier one closed stays locked while
	// a child that another test is forking holds a duplicate.
	newRoot := func(t *testing.T) (root, file string) {
		root = t.TempDir()
		return root, filepath.Join(root, ".relay-settings.lock")
	}
	gaveUpAfter := func(t *testing.T, want time.Duration, wait func() error) {
		t.Helper()
		start := time.Now()
		err := wait()
		if waited := time.Since(start); !errors.Is(err, ErrLocked) || waited != want {
			t.Errorf("waiting = %v after %v, want ErrLocked after %v", err, waited, want)
		}
	}

	t.Run("a repository", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			flocked(t, filepath.Join(r.Path(), "git-sync.lock"), syscall.LOCK_EX)
			gaveUpAfter(t, 150*time.Second, func() error {
				_, err := r.Lock(context.Background())
				return err
			})
		})
	})
	t.Run("a change of settings", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			root, file := newRoot(t)
			flocked(t, file, syscall.LOCK_SH)
			gaveUpAfter(t, 5*time.Minute, func() error {
				_, err := ChangeSettings(context.Background(), root, SettingsWait)
				return err
			})
		})
	})
	t.Run("sharing the settings", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			root, file := newRoot(t)
			changing := flocked(t, file, syscall.LOCK_EX)
			shared := make(chan error, 1)
			go func() {
				l, err := ShareSettings(context.Background(), root)
				if err == nil {
					l.Close()
				}
				shared <- err
			}()
			time.Sleep(time.Hour)
			synctest.Wait()
			select {
			case err := <-shared:
				t.Fatalf("ShareSettings = %v within an hour of a change, want it still waiting", err)
			default:
			}

			changing.Close()

			if err := <-shared; err != nil {
				t.Errorf("ShareSettings once the change ended = %v", err)
			}
		})
	})
}

func TestLimitLock(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	r.LimitLock(0)
	if r.lockWait != 150*time.Second {
		t.Errorf("LimitLock(0) made the wait %v, want 150s", r.lockWait)
	}
	r.LimitLock(2 * time.Second)
	if wait := openLock(t, r).wait; wait != 2*time.Second {
		t.Errorf("LimitLock(2s) made the wait %v", wait)
	}
}

func TestChangeSettingsGivesUp(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	shareSettings(t, root)

	_, err := ChangeSettings(context.Background(), root, 10*time.Millisecond)

	want := "requests are still under way after 10ms, so nothing changed: locked by another operation"
	if !errors.Is(err, ErrLocked) || err.Error() != want {
		t.Errorf("ChangeSettings = %v, want ErrLocked saying %q", err, want)
	}
}

// Not parallel: the garbage collector, which would close a file left open, is the
// whole process's.
func TestWaitingForALockStopsWhenItsContextEnds(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	r := newRepo(t)
	root := t.TempDir()
	repoFile := filepath.Join(r.Path(), "git-sync.lock")
	settingsFile := filepath.Join(root, ".relay-settings.lock")
	opened := openLock(t, r)

	for _, test := range []struct {
		name, file string
		wait       func(context.Context) error
	}{
		{"Repo.Lock", repoFile, func(ctx context.Context) error { _, err := r.Lock(ctx); return err }},
		{"RepoLock.Lock", repoFile, opened.Lock},
		{"ShareSettings", settingsFile, func(ctx context.Context) error {
			_, err := ShareSettings(ctx, root)
			return err
		}},
		{"ChangeSettings", settingsFile, func(ctx context.Context) error {
			_, err := ChangeSettings(ctx, root, time.Hour)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			holder := flocked(t, test.file, syscall.LOCK_EX)
			before := len(descriptorsOn(t, test.file))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			time.AfterFunc(200*time.Millisecond, cancel)
			waited := make(chan error, 1)

			go func() { waited <- test.wait(ctx) }()

			select {
			case err := <-waited:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("waiting = %v, want context.Canceled", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("still waits 10 s after its context ended")
			}
			if left := len(descriptorsOn(t, test.file)) - before; left != 0 {
				t.Errorf("%d descriptors left open", left)
			}
			holder.Close()
			// Longer than a waiter left behind would take to try again.
			time.Sleep(200 * time.Millisecond)
			flocked(t, test.file, syscall.LOCK_EX)
		})
	}
}

// Not parallel: a child of another test would inherit the duplicate too.
func TestHandOnPassesTheRepositoryLockToAChild(t *testing.T) {
	r := newRepo(t)
	lock := takeLock(t, r)

	env, err := lock.HandOn([]string{"PATH=" + os.Getenv("PATH"), "GIT_RELAY_LOCK_FD=1"})

	if err != nil {
		t.Fatal(err)
	}
	var passed []string
	for _, variable := range env {
		if value, found := strings.CutPrefix(variable, "GIT_RELAY_LOCK_FD="); found {
			passed = append(passed, value)
		}
	}
	if len(passed) != 1 || passed[0] == "1" {
		t.Fatalf("GIT_RELAY_LOCK_FD = %q, want the duplicate's descriptor alone", passed)
	}
	descriptor, err := strconv.Atoi(passed[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(descriptor) })
	child := exec.Command("bash", "-c", `echo inherited >&"$GIT_RELAY_LOCK_FD"`)
	child.Env = env
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	written, err := os.ReadFile(filepath.Join(r.Path(), "git-sync.lock"))
	if err != nil || string(written) != "inherited\n" {
		t.Errorf("the lock file holds %q, %v; the child did not inherit it", written, err)
	}

	lock.Close()
	if _, err := lock.HandOn(nil); err == nil || !strings.HasPrefix(err.Error(), "pass on "+lock.file.Name()+": ") {
		t.Errorf("HandOn of a closed lock = %v", err)
	}
}

// Not parallel: it sets the environment.
func TestInheritedLock(t *testing.T) {
	r := newRepo(t)
	held := takeLock(t, r)
	for _, value := range []string{"", "2", "99", "x"} {
		t.Setenv("GIT_RELAY_LOCK_FD", value)
		if l := InheritedLock(r.Path()); l != nil {
			t.Errorf("with GIT_RELAY_LOCK_FD=%q, InheritedLock = %v, want nil", value, l.file.Name())
		}
	}
	env, err := held.HandOn(nil)
	if err != nil {
		t.Fatal(err)
	}
	name, value, _ := strings.Cut(env[0], "=")
	t.Setenv(name, value)

	KeepLockFromChildren()
	inherited := InheritedLock(r.Path())

	if inherited == nil {
		t.Fatalf("InheritedLock = nil with %s", env[0])
	}
	t.Cleanup(func() { inherited.Close() })
	if got := strconv.Itoa(int(inherited.file.Fd())); got != value || inherited.file.Name() != "git-sync.lock" {
		t.Errorf("InheritedLock is %s on descriptor %s, want git-sync.lock on %s", inherited.file.Name(), got, value)
	}
	if !closedOnExec(t, int(inherited.file.Fd())) {
		t.Error("what this process starts would inherit the lock")
	}
	// The open file that holds the lock already, not another one.
	if err := lockWithin(inherited, time.Second); err != nil {
		t.Errorf("locking the inherited file: %v", err)
	}
}

// Not parallel: a child of another test would inherit the duplicate and keep the
// lock.
func TestSettingsHandOnKeepsTheLock(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, ".relay-settings.lock")
	held := shareSettings(t, root)

	if err := held.HandOn(); err != nil {
		t.Fatal(err)
	}
	held.Close()

	if _, err := ChangeSettings(context.Background(), root, 10*time.Millisecond); !errors.Is(err, ErrLocked) {
		t.Errorf("a change after HandOn and Close = %v, want ErrLocked", err)
	}
	// What a shell script redirects would close a descriptor below 10.
	left := descriptorsOn(t, file)
	if len(left) != 1 || left[0] < 10 || closedOnExec(t, left[0]) {
		t.Errorf("descriptors left = %v, want one of 10 or more that outlives exec", left)
	}
	for _, descriptor := range left {
		syscall.Close(descriptor)
	}
	change, err := ChangeSettings(context.Background(), root, time.Second)
	if err != nil {
		t.Fatalf("a change once the duplicate is closed: %v", err)
	}
	change.Close()
	if err := held.HandOn(); err == nil || !strings.HasPrefix(err.Error(), "pass on "+file+": ") {
		t.Errorf("HandOn of a closed lock = %v", err)
	}
}
