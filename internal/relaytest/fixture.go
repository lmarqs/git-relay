// Package relaytest builds real Git repositories for tests.
package relaytest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Isolate hides the user's and system's Git settings from the test and the code under it.
func Isolate(t testing.TB) {
	t.Helper()
	isolate(t.Setenv, t.TempDir)
}

// Main is Isolate for all the tests of a package at once, for TestMain to call.
// Tests that run in parallel need it: t.Setenv refuses to serve them.
func Main(m *testing.M) { os.Exit(Run(m)) }

// Run is Main for a TestMain that has something of its own to clean up: it
// returns the tests' exit code.
func Run(m *testing.M) int {
	dir, err := os.MkdirTemp("", "relaytest")
	if err != nil {
		panic(err)
	}
	// A variable that cannot be set would let the user's settings in.
	setenv := func(name, value string) {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	isolate(setenv, func() string { return dir })
	defer os.RemoveAll(dir)
	return m.Run()
}

func isolate(setenv func(name, value string), emptyDir func() string) {
	setenv("HOME", emptyDir())
	setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Git reads ignore and attribute files from there.
	setenv("XDG_CONFIG_HOME", emptyDir())
	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		setenv("GIT_"+role+"_NAME", "Relay Test")
		setenv("GIT_"+role+"_EMAIL", "relay@example.test")
	}
	for _, name := range []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_QUARANTINE_PATH", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS",
		"GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_NAMESPACE",
	} {
		// t.Setenv restores the variable when the test ends; only then may it be unset.
		setenv(name, "")
		os.Unsetenv(name)
	}
}

// WriteScript makes path a shell script that runs script, and its directory.
func WriteScript(t testing.TB, path, script string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// No process may be forked while the file is open for writing: the child of a
	// parallel test would hold it so until it execs, and running it then fails as
	// "text file busy".
	syscall.ForkLock.RLock()
	err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755)
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
}

// Git runs git in dir and returns its output without the trailing newlines. A ref
// name may end in what strings.TrimSpace takes for a blank.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var stderr []byte
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) {
			stderr = exit.Stderr
		}
		t.Fatalf("git %q in %q: %v: %s", args, dir, err, stderr)
	}
	return strings.TrimRight(string(out), "\n")
}

// NewBare creates a bare repository at path and returns path.
func NewBare(t testing.TB, path string) string {
	t.Helper()
	Git(t, "", "init", "--bare", "-b", "main", path)
	return path
}

// Work is a repository with a work tree, on branch main.
type Work struct{ Dir string }

// NewWork creates an empty Work in a temporary directory.
func NewWork(t testing.TB) *Work {
	t.Helper()
	w := &Work{Dir: t.TempDir()}
	w.Git(t, "init", "-b", "main")
	return w
}

// Git runs git in the work tree and returns its trimmed output.
func (w *Work) Git(t testing.TB, args ...string) string {
	t.Helper()
	return Git(t, w.Dir, args...)
}

// Commit writes files (path to content), commits everything, and returns the commit's id.
func (w *Work) Commit(t testing.TB, message string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(w.Dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w.Git(t, "add", "-A")
	w.Git(t, "commit", "--allow-empty", "-m", message)
	return w.Git(t, "rev-parse", "HEAD")
}
