package sshcmd_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmarqs/worker/internal/relaytest"
	"github.com/lmarqs/worker/internal/sshcmd"
)

func TestParse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		command, service, repo string
		err                    error
	}{
		{"git-upload-pack 'Medprev/r.git'", "git-upload-pack", "Medprev/r.git", nil},
		{"git-receive-pack '/srv/git/Medprev/r.git'", "git-receive-pack", "/srv/git/Medprev/r.git", nil},
		{"git-upload-archive 'r'", "git-upload-archive", "r", nil},
		{"git upload-pack './o/r.git'", "git upload-pack", "./o/r.git", nil},
		{"git upload-archive 'a b\nc'", "git upload-archive", "a b\nc", nil},
		{"git-upload-pack ''", "git-upload-pack", "", nil},
		// How git itself quotes a ' and a !, which git-shell undoes.
		{`git-upload-pack 'a'\''b'`, "git-upload-pack", "a'b", nil},
		{`git-upload-pack 'a'\!'b'\'''`, "git-upload-pack", "a!b'", nil},

		// git-shell takes none of these for a path.
		{"git-upload-pack ", "git-upload-pack", "", sshcmd.ErrNoPath},
		{"git-upload-pack Medprev/r.git", "git-upload-pack", "", sshcmd.ErrNoPath},
		{"git-upload-pack  'r'", "git-upload-pack", "", sshcmd.ErrNoPath},
		{"git-upload-pack 'r' ", "git-upload-pack", "", sshcmd.ErrNoPath},
		{"git-upload-pack 'r'\n", "git-upload-pack", "", sshcmd.ErrNoPath},
		{"git-upload-pack 'a' 'b'", "git-upload-pack", "", sshcmd.ErrNoPath},
		{"git-upload-pack 'r", "git-upload-pack", "", sshcmd.ErrNoPath},
		{`git upload-pack 'a'\b'c'`, "git upload-pack", "", sshcmd.ErrNoPath},
		{`git-upload-pack 'a'\''`, "git-upload-pack", "", sshcmd.ErrNoPath},
		{`git-upload-pack 'a'\'b`, "git-upload-pack", "", sshcmd.ErrNoPath},

		{"git-serve", "", "", sshcmd.ErrNotAllowed},
		{"git-serve x", "", "", sshcmd.ErrNotAllowed},
		{"no-interactive-login", "", "", sshcmd.ErrNotAllowed},
		{"ls -la", "", "", sshcmd.ErrNotAllowed},
		{"git-upload-packx foo", "", "", sshcmd.ErrNotAllowed},
		{"sh -c 'git-upload-pack x'", "", "", sshcmd.ErrNotAllowed},
		{"git-upload-pack", "", "", sshcmd.ErrNotAllowed},
		{"git\tupload-pack 'r'", "", "", sshcmd.ErrNotAllowed},
		{"git  upload-pack 'r'", "", "", sshcmd.ErrNotAllowed},
		{" git-upload-pack 'r'", "", "", sshcmd.ErrNotAllowed},
		{"ls\ngit-upload-pack 'r'", "", "", sshcmd.ErrNotAllowed},
		{"", "", "", sshcmd.ErrNotAllowed},
	}
	for _, c := range cases {
		service, repo, err := sshcmd.Parse(c.command)
		if service != c.service || repo != c.repo || !errors.Is(err, c.err) {
			t.Errorf("Parse(%q) = %q, %q, %v; want %q, %q, %v", c.command, service, repo, err, c.service, c.repo, c.err)
		}
	}
}

// serve hands a command with no path to git-shell without refreshing anything,
// which is safe only while git-shell opens nothing for it.
func TestGitShellAgreesOnWhatIsAPath(t *testing.T) {
	t.Parallel()
	shell, err := exec.LookPath("git-shell")
	if err != nil {
		out, err := exec.Command("git", "--exec-path").Output()
		if err != nil {
			t.Fatal(err)
		}
		shell = filepath.Join(strings.TrimSpace(string(out)), "git-shell")
	}
	dir := t.TempDir()
	for _, name := range []string{"r", "a'b", "a!b"} {
		relaytest.NewBare(t, filepath.Join(dir, name))
	}
	run := func(command string) (string, error) {
		cmd := exec.Command(shell, "-c", command)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader("0000")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	for _, command := range []string{
		"git-upload-pack 'r'", "git upload-pack 'r'", `git-upload-pack 'a'\''b'`, `git-upload-pack 'a'\!'b'`,
	} {
		if out, err := run(command); err != nil {
			t.Errorf("git-shell refused %q: %v: %s", command, err, out)
		}
	}
	for _, command := range []string{
		"git-upload-pack ", "git-upload-pack r", "git-upload-pack  'r'", "git-upload-pack 'r' ", "git-upload-pack 'r'\n",
		"git-upload-pack 'r' 'r'", "git-upload-pack 'r", `git-upload-pack 'r'\''`, `git-upload-pack 'r'\'x`,
		`git-upload-pack 'r'\b''`,
	} {
		if _, _, err := sshcmd.Parse(command); !errors.Is(err, sshcmd.ErrNoPath) {
			t.Errorf("Parse(%q) = %v, want ErrNoPath", command, err)
		}
		if out, err := run(command); err == nil || !strings.Contains(out, "bad argument") {
			t.Errorf("git-shell took %q: %v: %s", command, err, out)
		}
	}
}

// Exec and Shell replace the process, so the test binary stands in as the
// process to be replaced: TestMain makes the call this variable names.
const helperVariable = "SSHCMD_TEST_CALL"

func TestMain(m *testing.M) {
	if call := os.Getenv(helperVariable); call != "" {
		fmt.Println(replaceThisProcess(call, os.Args[1:]))
		os.Exit(3)
	}
	os.Exit(m.Run())
}

func replaceThisProcess(call string, args []string) error {
	var lock *os.File
	if path := os.Getenv("SSHCMD_TEST_LOCK"); path != "" {
		// Close-on-exec, as gitrepo's lock file is.
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
		if err != nil {
			return err
		}
		lock = f
	}
	if call == "exec" {
		return sshcmd.Exec(args[0], args[1], lock)
	}
	return sshcmd.Shell(args[0], lock)
}

// fakeShell reports how it was run, and writes to the descriptor it was told of.
const fakeShell = `echo "args=$#"
for arg; do echo "arg=$arg"; done
echo "lock=${GIT_RELAY_LOCK_FD-unset}"
if [ -n "${GIT_RELAY_LOCK_FD-}" ]; then echo inherited >&"$GIT_RELAY_LOCK_FD"; fi`

// replaced runs call in a process of its own, with env added to it.
func replaced(t *testing.T, call string, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), helperVariable + "=" + call}, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestExec(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shell := filepath.Join(dir, "shell")
	relaytest.WriteScript(t, shell, fakeShell)
	lock := filepath.Join(dir, "lock")

	out, err := replaced(t, "exec", []string{"GIT_SHELL=" + shell, "SSHCMD_TEST_LOCK=" + lock},
		"git upload-pack", "Medprev/r.git")
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if want := "args=2\narg=-c\narg=git upload-pack 'Medprev/r.git'\nlock="; !strings.HasPrefix(out, want) {
		t.Errorf("git-shell got %q, want it to start with %q", out, want)
	}
	written, err := os.ReadFile(lock)
	if err != nil || string(written) != "inherited\n" {
		t.Errorf("the lock file holds %q, %v; git-shell did not inherit it", written, err)
	}
}

func TestShell(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shell := filepath.Join(dir, "shell")
	relaytest.WriteScript(t, shell, fakeShell)
	// The descriptor a caller's environment names is not one of this process's.
	env := []string{"GIT_SHELL=" + shell, "GIT_RELAY_LOCK_FD=1"}

	out, err := replaced(t, "shell", env, "git-upload-pack 'x'")
	if want := "args=2\narg=-c\narg=git-upload-pack 'x'\nlock=unset\n"; err != nil || out != want {
		t.Errorf("with a command git-shell got %q, %v; want %q", out, err, want)
	}
	out, err = replaced(t, "shell", env, "")
	if want := "args=0\nlock=unset\n"; err != nil || out != want {
		t.Errorf("without a command git-shell got %q, %v; want %q", out, err, want)
	}
}

func TestShellIsGitShellFromPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	relaytest.WriteScript(t, filepath.Join(dir, "git-shell"), fakeShell)

	out, err := replaced(t, "shell", []string{"PATH=" + dir}, "")
	if want := "args=0\nlock=unset\n"; err != nil || out != want {
		t.Errorf("git-shell on PATH got %q, %v; want %q", out, err, want)
	}
}

func TestShellReportsAMissingGitShell(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "git-shell")
	out, err := replaced(t, "shell", []string{"GIT_SHELL=" + missing}, "")
	if err == nil || !strings.Contains(out, missing) {
		t.Errorf("Shell = %q, %v; want an error naming %s", out, err, missing)
	}
}
