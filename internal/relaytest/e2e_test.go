package relaytest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/publisher"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

var (
	binaries string // holds git-relay under each name it acts by
	gitShell string
)

// lookForVariable has the test binary, run by a script, look for the file it
// names among the descriptors the script was given.
const lookForVariable = "RELAYTEST_LOOK_FOR"

func TestMain(m *testing.M) {
	if file := os.Getenv(lookForVariable); file != "" {
		os.Exit(lookFor(file, strings.Join(os.Args[1:], " ")))
	}
	os.Exit(buildAndRun(m))
}

// lookFor prints "held label" where a descriptor of this process is open on
// file, and "free label" where none is.
func lookFor(file, label string) int {
	var wanted, open syscall.Stat_t
	if err := syscall.Stat(file, &wanted); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	holds := "free"
	for descriptor := range 1024 {
		if syscall.Fstat(descriptor, &open) == nil && open.Dev == wanted.Dev && open.Ino == wanted.Ino {
			holds = "held"
		}
	}
	fmt.Println(holds, label)
	return 0
}

func buildAndRun(m *testing.M) int {
	dir, err := os.MkdirTemp("", "gr")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	binaries = dir
	// Before relaytest.Run hides HOME, which Go's build cache is found by.
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "git-relay"), "github.com/lmarqs/git-relay/cmd/git-relay")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build git-relay:", err)
		return 1
	}
	for _, name := range []string{"git-serve", "pre-receive"} {
		if err := os.Symlink("git-relay", filepath.Join(dir, name)); err != nil {
			panic(err)
		}
	}
	if gitShell, err = findGitShell(); err != nil {
		fmt.Fprintln(os.Stderr, "find git-shell:", err)
		return 1
	}
	return relaytest.Run(m)
}

// findGitShell also looks where Git keeps it, the only place on some Macs.
func findGitShell() (string, error) {
	if path, err := exec.LookPath("git-shell"); err == nil {
		return path, nil
	}
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		return "", err
	}
	return exec.LookPath(filepath.Join(strings.TrimSpace(string(out)), "git-shell"))
}

// limit is how long any one command of a test may take.
const limit = 60 * time.Second

// server is a relay of the test's own: an upstream, the git root with o/r.git
// mirroring it, a fake gitleaks and the publisher daemon.
type server struct {
	t                                 *testing.T
	dir, root, upstream, repo, socket string
	// For serve, the hook and the daemon: a name with a dot in it is a key of the
	// configuration file, any other a variable.
	settings  []string
	shim      string // what GIT_SSH_COMMAND names
	daemonLog *buffer
	daemon    *exec.Cmd
}

func newServer(t *testing.T, settings ...string) *server {
	t.Helper()
	// Not t.TempDir: a Unix socket's path may hold little more than 100 bytes.
	dir, err := os.MkdirTemp("", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s := &server{
		t:         t,
		dir:       dir,
		root:      filepath.Join(dir, "srv"),
		upstream:  filepath.Join(dir, "up", "r.git"),
		socket:    filepath.Join(dir, "s.sock"),
		shim:      filepath.Join(dir, "ssh"),
		daemonLog: &buffer{},
	}
	s.repo = filepath.Join(s.root, "o", "r.git")

	relaytest.NewBare(t, s.upstream)
	seed := relaytest.NewWork(t)
	seed.Commit(t, "initial", map[string]string{"file": "one\n"})
	seed.Git(t, "push", "-q", s.upstream, "main")

	s.newRepo("o/r")
	relaytest.Git(t, s.repo, "config", "remote.github.url", "file://"+s.upstream)

	s.gitleaks("exit 0")
	s.settings = append([]string{
		"relay.root=" + s.root,
		"relay.gitleaks=" + s.path("gitleaks"),
		"publisher.socket=" + s.socket,
		"publisher.state=" + s.path("state"),
		"publisher.protocols=https:file",
		"relay.gitShell=" + gitShell,
	}, settings...)
	s.writeShim()
	s.startDaemon()
	return s
}

// hooks is the directory in repo that git-serve points Git's hooks at.
func hooks(repo string) string { return filepath.Join(repo, "relay-hooks") }

// linkHook links target as the pre-receive hook of repo, as whatever was there
// before git-serve would have.
func linkHook(t *testing.T, repo, target string) {
	t.Helper()
	if err := os.MkdirAll(hooks(repo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(hooks(repo), "pre-receive")); err != nil {
		t.Fatal(err)
	}
}

// serveFromHere has the requests from now on go to daemon, running in the test's
// own process so that the test can set what the command has no setting for.
func (s *server) serveFromHere(daemon *publisher.Server) {
	s.t.Helper()
	none := func(context.Context, string) (relay.Login, error) { return relay.Login{}, nil }
	daemon.Root, daemon.State, daemon.Protocols = s.root, s.path("own-state"), "https:file"
	daemon.PushLogin, daemon.ReadLogin = none, none
	socket := s.path("own.sock")
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- daemon.ListenAndServe(ctx, socket) }()
	s.t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			s.t.Errorf("the daemon: %v", err)
		}
	})
	for deadline := time.Now().Add(limit); ; time.Sleep(10 * time.Millisecond) {
		conn, err := net.Dial("unix", socket)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("no daemon on %s: %v", socket, err)
		}
	}
	s.settings = append(s.settings, "publisher.socket="+socket)
	s.writeShim()
}

func (s *server) path(elements ...string) string {
	return filepath.Join(append([]string{s.dir}, elements...)...)
}

// newRepo makes <root>/name.git, without an upstream.
func (s *server) newRepo(name string) string {
	s.t.Helper()
	return relaytest.NewBare(s.t, filepath.Join(s.root, name+".git"))
}

func (s *server) gitleaks(script string) {
	s.t.Helper()
	// Anything it does to another repo must not reach the one under vetting.
	unset := "unset GIT_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_QUARANTINE_PATH\n"
	relaytest.WriteScript(s.t, s.path("gitleaks"), unset+identity+script)
}

// identity lets a script commit, in an environment that holds no one's.
const identity = `export GIT_AUTHOR_NAME=Other GIT_AUTHOR_EMAIL=other@example.test
export GIT_COMMITTER_NAME=Other GIT_COMMITTER_EMAIL=other@example.test
`

// waiting is a script's line that waits for the test to create file.
func waiting(file string) string {
	return fmt.Sprintf(`n=0; while [ ! -e %s ]; do sleep 0.05; n=$((n+1)); [ $n -lt 900 ] || exit 9; done`, quote(file))
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// environment is all that a process of the server's gets.
func (s *server) environment(more ...string) []string {
	s.t.Helper()
	var config, variables []string
	for _, setting := range slices.Concat(s.settings, more) {
		if name, _, _ := strings.Cut(setting, "="); strings.Contains(name, ".") {
			config = append(config, setting)
		} else {
			variables = append(variables, setting)
		}
	}
	return append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + s.root,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_RELAY_CONFIG=" + s.writeNewConfig(config),
	}, variables...)
}

func (s *server) writeNewConfig(settings []string) (file string) {
	s.t.Helper()
	var content strings.Builder
	for _, setting := range settings {
		name, value, _ := strings.Cut(setting, "=")
		// Between a section and a key, the subsection: any dots in it are its own.
		section, key, _ := strings.Cut(name, ".")
		if last := strings.LastIndex(key, "."); last >= 0 {
			section, key = fmt.Sprintf("%s %q", section, key[:last]), key[last+1:]
		}
		fmt.Fprintf(&content, "[%s]\n\t%s = %q\n", section, key, value)
	}
	f, err := os.CreateTemp(s.dir, "config-")
	if err != nil {
		s.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(content.String()); err != nil {
		s.t.Fatal(err)
	}
	return f.Name()
}

// writeShim makes the command that stands in for ssh and sshd: the user of the
// address is the actor, as the key is on the server.
func (s *server) writeShim() {
	s.t.Helper()
	var env strings.Builder
	for _, variable := range s.environment() {
		env.WriteString(" " + quote(variable))
	}
	relaytest.WriteScript(s.t, s.shim, fmt.Sprintf(`cd %s || exit 1
exec env -i%s "GIT_ACTOR=${1%%@*}" "SSH_ORIGINAL_COMMAND=$2" %s`,
		quote(s.root), env.String(), quote(filepath.Join(binaries, "git-serve"))))
}

func (s *server) startDaemon() {
	s.t.Helper()
	s.daemon = exec.Command(filepath.Join(binaries, "git-relay"), "publisher")
	s.daemon.Dir = s.dir
	s.daemon.Env = s.environment()
	s.daemon.Stderr = s.daemonLog
	if err := s.daemon.Start(); err != nil {
		s.t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- s.daemon.Wait() }()
	s.t.Cleanup(func() {
		s.daemon.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			s.daemon.Process.Kill()
			s.t.Error("the daemon did not stop on SIGTERM")
		}
		if s.t.Failed() {
			s.t.Logf("daemon:\n%s", s.daemonLog)
		}
	})
	for deadline := time.Now().Add(limit); ; time.Sleep(10 * time.Millisecond) {
		conn, err := net.Dial("unix", s.socket)
		if err == nil {
			conn.Close()
			return
		}
		select {
		case err := <-exited:
			exited <- err
			s.t.Fatalf("the daemon exited: %v\n%s", err, s.daemonLog)
		default:
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("no daemon on %s: %v\n%s", s.socket, err, s.daemonLog)
		}
	}
}

// served is what one run of git-serve did.
type served struct {
	stdout, stderr string
	exit           int
}

// serveCommand is git-serve as sshd would start it for command.
func (s *server) serveCommand(command string, env ...string) (*exec.Cmd, *buffer, *buffer) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	s.t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, filepath.Join(binaries, "git-serve"))
	cmd.Dir = s.root
	cmd.Env = s.environment(append([]string{"GIT_ACTOR=worker-1", "SSH_ORIGINAL_COMMAND=" + command}, env...)...)
	stdout, stderr := &buffer{}, &buffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = time.Second
	return cmd, stdout, stderr
}

func (s *server) serve(command string, env ...string) served {
	s.t.Helper()
	cmd, stdout, stderr := s.serveCommand(command, env...)
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	return served{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}
}

// fakeShell returns the setting that replaces git-shell with a report of how it
// was run.
func (s *server) fakeShell() string {
	s.t.Helper()
	path := s.path("shell")
	relaytest.WriteScript(s.t, path, `echo "shell $*"
echo "lock=${GIT_RELAY_LOCK_FD-unset}"`)
	return "relay.gitShell=" + path
}

// The number of the lock's descriptor is the kernel's choice.
var lockLine = regexp.MustCompile(`lock=[0-9]+\n`)

// ran is what the fake git-shell prints for command, run with the lock.
func ran(command string) string {
	if command == "" {
		return "shell \nlock=unset\n"
	}
	return "shell -c " + command + "\nlock=N\n"
}

func (r served) shell() string { return lockLine.ReplaceAllString(r.stdout, "lock=N\n") }

// relay runs git-relay itself, as the git user would.
func (s *server) relay(args ...string) served {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(binaries, "git-relay"), args...)
	cmd.Dir = s.dir
	cmd.Env = s.environment()
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	return served{stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()}
}

// client is a clone of the relay's o/r that pushes as actor.
type client struct {
	t         *testing.T
	s         *server
	dir, home string
	actor     string
}

func (s *server) clone(actor string) *client {
	s.t.Helper()
	c := &client{t: s.t, s: s, dir: s.t.TempDir(), home: s.t.TempDir(), actor: actor}
	c.git("clone", "-q", actor+"@relay:o/r.git", ".")
	return c
}

func (c *client) environment() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + c.home, "LC_ALL=C", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_SSH_COMMAND=" + quote(c.s.shim), "GIT_SSH_VARIANT=simple",
	}
	for _, role := range []string{"AUTHOR", "COMMITTER"} {
		env = append(env, "GIT_"+role+"_NAME="+c.actor, "GIT_"+role+"_EMAIL="+c.actor+"@example.test")
	}
	return env
}

// command is git in the client's clone, in a process group of its own.
func (c *client) command(args ...string) (*exec.Cmd, *buffer, *buffer) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	c.t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = c.dir, c.environment()
	stdout, stderr := &buffer{}, &buffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	return cmd, stdout, stderr
}

func (c *client) run(args ...string) (stdout, stderr string, err error) {
	cmd, out, errs := c.command(args...)
	err = cmd.Run()
	return out.String(), errs.String(), err
}

// git runs git in the clone, which must succeed, and returns its output.
func (c *client) git(args ...string) string {
	c.t.Helper()
	stdout, stderr, err := c.run(args...)
	if err != nil {
		c.t.Fatalf("git %q as %s: %v\n%s", args, c.actor, err, stderr)
	}
	return strings.TrimRight(stdout, "\n")
}

// refused runs git, which must fail saying want.
func (c *client) refused(want string, args ...string) (stdout, stderr string) {
	c.t.Helper()
	stdout, stderr, err := c.run(args...)
	if err == nil {
		c.t.Fatalf("git %q succeeded, want it to fail with %q\n%s", args, want, stderr)
	}
	if !strings.Contains(stderr, want) {
		c.t.Fatalf("git %q failed without %q:\n%s", args, want, stderr)
	}
	return stdout, stderr
}

type outcome struct {
	stderr string
	err    error
}

// start runs git while the test goes on.
func (c *client) start(args ...string) <-chan outcome {
	c.t.Helper()
	cmd, _, stderr := c.command(args...)
	if err := cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	done := make(chan outcome, 1)
	go func() { err := cmd.Wait(); done <- outcome{stderr.String(), err} }()
	return done
}

func (c *client) commit(name, content string) string {
	c.t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, name), []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
	c.git("add", "-A")
	c.git("commit", "-q", "-m", name)
	return c.git("rev-parse", "HEAD")
}

// objectAt is what ref holds in repo, "" when it has no such ref.
func objectAt(t *testing.T, repo, ref string) string {
	t.Helper()
	return relaytest.Git(t, repo, "for-each-ref", "--format=%(objectname)", ref)
}

func allRefs(t *testing.T, repo string) string {
	t.Helper()
	return relaytest.Git(t, repo, "for-each-ref", "--format=%(refname) %(objectname)")
}

// upstreamCommit adds a commit to the upstream's main, behind the relay's back.
func (s *server) upstreamCommit(message string) string {
	s.t.Helper()
	tree := relaytest.Git(s.t, s.upstream, "rev-parse", "main^{tree}")
	commit := relaytest.Git(s.t, s.upstream, "commit-tree", "-p", "main", "-m", message, tree)
	relaytest.Git(s.t, s.upstream, "update-ref", "refs/heads/main", commit)
	return commit
}

func waitFor(t *testing.T, file string) {
	t.Helper()
	for deadline := time.Now().Add(limit); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(file); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not appear", file)
		}
	}
}

func touch(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

// lockWithin takes the repo's lock from outside, as a refresh would, and gives
// it back.
func (s *server) lockWithin(wait time.Duration) error {
	s.t.Helper()
	lock, err := s.lock(wait)
	if err == nil {
		lock.Close()
	}
	return err
}

// lock takes the repo's lock from outside, waiting at most wait.
func (s *server) lock(wait time.Duration) (*gitrepo.RepoLock, error) {
	s.t.Helper()
	repo, err := gitrepo.Find(s.root, "o/r")
	if err != nil {
		s.t.Fatal(err)
	}
	repo.LimitLock(wait)
	return repo.Lock(context.Background())
}

// takeLock holds the repo's lock, which must be free.
func (s *server) takeLock() *gitrepo.RepoLock {
	s.t.Helper()
	lock, err := s.lock(time.Second)
	if err != nil {
		s.t.Fatal(err)
	}
	return lock
}

func (s *server) optIn(pattern string) {
	s.t.Helper()
	repo, err := gitrepo.Find(s.root, "o/r")
	if err != nil {
		s.t.Fatal(err)
	}
	if err := repo.EditPolicy(context.Background(), gitrepo.PolicyEdit{Add: []string{pattern}}); err != nil {
		s.t.Fatal(err)
	}
}

// silent is an upstream that accepts connections and never answers.
type silent struct {
	url       string
	connected chan net.Conn
	count     atomic.Int32
}

func newSilent(t *testing.T) *silent {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	u := &silent{url: "http://" + listener.Addr().String() + "/r.git", connected: make(chan net.Conn, 64)}
	var open []net.Conn
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			u.count.Add(1)
			open = append(open, conn)
			u.connected <- conn
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-stopped
		for _, conn := range open {
			conn.Close()
		}
	})
	return u
}

// buffer collects the output of a process that may still be writing it.
type buffer struct {
	mu    sync.Mutex
	bytes bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.bytes.String()
}

const (
	unreachableFetch = "fetch refused: o/r: cannot reach the upstream; try again later"
	unreachablePush  = "push refused: o/r: cannot reach the upstream; try again later"
	unconfirmed      = "push refused: refs/heads/x: the upstream did not confirm the push; push again later"
)

// retryPhrases is what bd sync retries a push on, which only a ref that moved
// may make it do.
var retryPhrases = regexp.MustCompile(
	`(?i)behind|fast.?forward|not (an )?ancestor|stale info|fetch first|contains work that you do not have`)

func TestPushReachesUpstream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")

	head := c.commit("work", "work\n")
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")
	if relay, upstream := objectAt(t, s.repo, "refs/heads/x"), objectAt(t, s.upstream, "refs/heads/agents/x"); relay != head || upstream != head {
		t.Errorf("after the push the relay has %q and the upstream %q, want %q", relay, upstream, head)
	}

	// A branch at a commit the relay already has sends no object.
	c.git("push", "-q", "origin", "HEAD:refs/heads/again")
	if got := objectAt(t, s.upstream, "refs/heads/agents/again"); got != head {
		t.Errorf("a push that sent no object left the upstream at %q, want %q", got, head)
	}

	// Git allows a name with a space that is not ASCII's.
	c.git("push", "-q", "origin", "HEAD:refs/heads/a\u00a0b")
	if got := objectAt(t, s.upstream, "refs/heads/agents/a\u00a0b"); got != head {
		t.Errorf("a branch with a no-break space left the upstream at %q, want %q", got, head)
	}
}

func TestUpstreamMovesDuringPush(t *testing.T) {
	t.Parallel()
	for name, parent := range map[string]string{"a normal commit": "-p main", "an unrelated root": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			c := s.clone("worker-1")
			c.commit("work", "work\n")
			// Someone else's x reaches the upstream while the worker's is vetted.
			s.gitleaks(fmt.Sprintf(`[ -e %[1]s ] && exit 0
: > %[1]s
tree=$(git --git-dir=%[2]s hash-object -t tree -w /dev/null)
commit=$(git --git-dir=%[2]s commit-tree %[3]s -m moved "$tree") || exit 9
git --git-dir=%[2]s update-ref refs/heads/agents/x "$commit" || exit 9`,
				quote(s.path("moved")), quote(s.upstream), parent))

			c.refused("non-fast-forward", "push", "origin", "HEAD:refs/heads/x")
			moved := objectAt(t, s.upstream, "refs/heads/agents/x")
			if moved == "" || objectAt(t, s.repo, "refs/heads/x") != "" {
				t.Fatalf("the upstream has %q and the relay %q", moved, objectAt(t, s.repo, "refs/heads/x"))
			}

			c.git("fetch", "-q", "origin")
			c.git("merge", "-q", "--allow-unrelated-histories", "-m", "merge", "origin/x")
			head := c.git("rev-parse", "HEAD")
			c.git("push", "-q", "origin", "HEAD:refs/heads/x")
			if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != head {
				t.Errorf("the upstream has %q, want %q", got, head)
			}
		})
	}
}

func TestUpstreamDown(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	before := allRefs(t, s.repo)
	away := s.upstream + ".away"
	if err := os.Rename(s.upstream, away); err != nil {
		t.Fatal(err)
	}

	c.refused(unreachablePush, "push", "origin", "HEAD:refs/heads/x")
	listed, _ := c.refused(unreachableFetch, "ls-remote", "origin")
	if listed != "" {
		t.Errorf("the refused fetch listed %q", listed)
	}
	if after := allRefs(t, s.repo); after != before {
		t.Errorf("the relay's refs changed from\n%s\nto\n%s", before, after)
	}

	if err := os.Rename(away, s.upstream); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(s.repo, "relay-outage")); err != nil {
		t.Fatal(err)
	}
	if listed := c.git("ls-remote", "origin"); !strings.Contains(listed, "refs/heads/main") {
		t.Errorf("ls-remote = %q", listed)
	}
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")
}

func TestThirtyTwoRetriesAreFast(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	upstream := newSilent(t)
	relaytest.Git(t, s.repo, "config", "remote.github.url", upstream.url)
	// Set after the clone, and long enough for the first push to reach the
	// upstream on a slow machine.
	const fetchTimeout = 10 * time.Second
	s.settings = append(s.settings, "relay.fetchTimeout="+fetchTimeout.String())
	s.writeShim()
	push := func() { c.refused(unreachablePush, "push", "origin", "HEAD:refs/heads/x") }

	push()
	mark := filepath.Join(s.repo, "relay-outage")
	recorded, err := os.ReadFile(mark)
	if err != nil {
		t.Fatalf("the first push recorded no outage: %v", err)
	}

	// Dolt's retries follow one another, against the mark the first push left.
	// A slowed machine needs a few seconds for each.
	const retries, within = 4, 25 * time.Second
	started := time.Now()
	for range retries {
		push()
	}
	if took := time.Since(started); took > within {
		t.Errorf("%d retries in a row took %v", retries, took)
	}
	if left, err := os.ReadFile(mark); string(left) != string(recorded) {
		t.Errorf("the retries left the mark %q, %v; want %q", left, err, recorded)
	}

	repo, err := gitrepo.Find(s.root, "o/r")
	if err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	for range 31 {
		// The outage is remembered for 30 s, which a slow machine's retries can
		// outlast together.
		if err := repo.MarkOutage(time.Now()); err != nil {
			t.Fatal(err)
		}
		push()
	}
	// A retry that waited for the upstream would take all of fetchTimeout.
	if took := time.Since(started); took > 31*fetchTimeout/2 {
		t.Errorf("31 retries took %v", took)
	}
	if connections := upstream.count.Load(); connections != 1 {
		t.Errorf("the upstream was connected to %d times, want once", connections)
	}
}

func TestCrashAfterUpstreamAccepted(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	head := c.commit("work", "work\n")

	// Between the hook and the daemon: the daemon's answer kills the push, which
	// never sees it.
	proxy := s.path("p.sock")
	listener, err := net.Listen("unix", proxy)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	s.settings = append(s.settings, "publisher.socket="+proxy)
	s.writeShim()
	cmd, _, stderr := c.command("push", "origin", "HEAD:refs/heads/x")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := make(chan error, 1)
	go func() {
		killed <- func() error {
			hook, err := listener.Accept()
			if err != nil {
				return err
			}
			defer hook.Close()
			daemon, err := net.Dial("unix", s.socket)
			if err != nil {
				return err
			}
			defer daemon.Close()
			go io.Copy(daemon, hook)
			if _, err := daemon.Read(make([]byte, 1)); err != nil {
				return err
			}
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}()
	}()
	select {
	case err := <-killed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(limit):
		t.Fatalf("the daemon did not answer:\n%s", stderr)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("the killed push succeeded")
	}

	if err := s.lockWithin(10 * time.Second); err != nil {
		t.Errorf("after the push was killed: %v", err)
	}
	if relay, upstream := objectAt(t, s.repo, "refs/heads/x"), objectAt(t, s.upstream, "refs/heads/agents/x"); relay != "" || upstream != head {
		t.Fatalf("the crash left the relay at %q and the upstream at %q, want none and %q", relay, upstream, head)
	}
	s.settings = append(s.settings, "publisher.socket="+s.socket)
	s.writeShim()
	c.git("fetch", "-q", "origin")
	if got := c.git("rev-parse", "origin/x"); got != head {
		t.Errorf("the next fetch shows %q, want %q", got, head)
	}
}

func TestTimeoutAfterUpstreamAccepted(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	head := c.commit("work", "work\n")
	applied := s.path("applied")
	relaytest.WriteScript(t, filepath.Join(s.upstream, "hooks", "post-receive"), "(: > "+quote(applied)+"; exec sleep 60); exit 1")
	s.serveFromHere(&publisher.Server{
		PublishTimeout: time.Second, Limit: relaytest.ClockFrom(relaytest.Appears(t, applied)),
	})

	c.refused(unconfirmed, "push", "origin", "HEAD:refs/heads/x")
	if _, err := os.Stat(applied); err != nil {
		t.Fatalf("the upstream never ran the hook that was to outlast the limit: %v", err)
	}
	outage := filepath.Join(s.repo, "relay-outage")
	if err := os.Remove(outage); err != nil {
		t.Fatalf("the unconfirmed push recorded no outage: %v", err)
	}

	c.git("fetch", "-q", "origin")
	if got := c.git("rev-parse", "origin/x"); got != head {
		t.Errorf("the next fetch shows %q, want %q", got, head)
	}
	if _, stderr, err := c.run("push", "origin", "HEAD:refs/heads/x"); err != nil || !strings.Contains(stderr, "Everything up-to-date") {
		t.Errorf("pushing again: %v: %s", err, stderr)
	}
}

func TestFetchDuringLongPush(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	pusher, fetcher := s.clone("worker-1"), s.clone("worker-2")
	pusher.commit("work", "work\n")
	scanning, release := s.path("scanning"), s.path("release")
	s.gitleaks(": > " + quote(scanning) + "\n" + waiting(release))

	pushed := pusher.start("push", "origin", "HEAD:refs/heads/x")
	waitFor(t, scanning)
	added := s.upstreamCommit("added while the push is vetted")
	fetcher.git("fetch", "-q", "origin")
	if got := fetcher.git("rev-parse", "origin/main"); got != added {
		t.Errorf("the fetch shows %q, want %q", got, added)
	}
	select {
	case got := <-pushed:
		t.Fatalf("the push ended while its scan was to wait: %v: %s", got.err, got.stderr)
	default:
	}
	touch(t, release)
	if got := <-pushed; got.err != nil {
		t.Errorf("push: %v: %s", got.err, got.stderr)
	}
}

func TestLockCoversPublishAndRefUpdate(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	head := c.commit("work", "work\n")
	scanning, scanned := s.path("scanning"), s.path("scanned")
	publishing, published := s.path("publishing"), s.path("published")
	prepared, updated := s.path("prepared"), s.path("updated")
	relaytest.WriteScript(t, filepath.Join(s.upstream, "hooks", "pre-receive"),
		": > "+quote(publishing)+"\n"+waiting(published))
	s.gitleaks(": > " + quote(scanning) + "\n" + waiting(scanned))
	relaytest.WriteScript(t, filepath.Join(hooks(s.repo), "reference-transaction"), fmt.Sprintf(`[ "$1" = prepared ] || exit 0
while read -r old new ref; do
	[ "$new" = %s ] || continue
	: > %s
	%s
done`, head, quote(prepared), waiting(updated)))

	pushed := c.start("push", "origin", "HEAD:refs/heads/x")
	waitFor(t, scanning)
	if err := s.lockWithin(10 * time.Second); err != nil {
		t.Errorf("while gitleaks runs: %v", err)
	}
	touch(t, scanned)
	waitFor(t, publishing)
	if err := s.lockWithin(200 * time.Millisecond); !errors.Is(err, gitrepo.ErrLocked) {
		t.Errorf("while the upstream takes the push, locking = %v, want ErrLocked", err)
	}
	touch(t, published)
	waitFor(t, prepared)
	if err := s.lockWithin(200 * time.Millisecond); !errors.Is(err, gitrepo.ErrLocked) {
		t.Errorf("while the relay's ref is updated, locking = %v, want ErrLocked", err)
	}
	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != head {
		t.Errorf("the relay's ref is updated while the upstream has %q, want %q", got, head)
	}
	touch(t, updated)
	if got := <-pushed; got.err != nil {
		t.Fatalf("push: %v: %s", got.err, got.stderr)
	}
	if err := s.lockWithin(10 * time.Second); err != nil {
		t.Errorf("after the push: %v", err)
	}
}

// Git starts auto gc, detached, after a fetch and after a push, and it keeps
// every descriptor its parent had: one started by receive-pack keeps the lock.
func TestAutoGCDoesNotKeepTheLock(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	ran, ranPlain, release := s.path("gc-ran"), s.path("gc-ran-plain"), s.path("gc-release")
	t.Cleanup(func() { touch(t, release) })
	plain := s.newRepo("o/plain")
	for _, repo := range []string{s.repo, plain} {
		// The child that outlives the hook stands for the detached gc.
		relaytest.WriteScript(t, filepath.Join(hooks(repo), "pre-auto-gc"),
			fmt.Sprintf("(%s) </dev/null >/dev/null 2>&1 &\ncase $PWD in */plain.git) : > %s ;; *) : > %s ;; esac\nexit 1",
				waiting(release), quote(ranPlain), quote(ran)))
		// Two packs make auto gc due, and every transfer leaves one.
		for _, setting := range [][]string{
			{"transfer.unpackLimit", "1"}, {"gc.autoPackLimit", "1"}, {"maintenance.strategy", "gc"},
			// For the refresh's fetch too, which git-serve gives no hook.
			{"core.hooksPath", hooks(repo)},
		} {
			relaytest.Git(t, repo, "config", setting[0], setting[1])
		}
	}
	c := s.clone("worker-1")

	s.upstreamCommit("second pack")
	c.git("fetch", "-q")
	// Git 2.50 detaches before it runs the hook, so the command that started gc
	// may be back first.
	waitFor(t, ran)
	if err := s.lockWithin(10 * time.Second); err != nil {
		t.Errorf("after a fetch: %v", err)
	}
	if !s.changeCanStart() {
		t.Error("after a fetch the settings lock is still held")
	}

	c.commit("work", "work\n")
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")
	if err := s.lockWithin(10 * time.Second); err != nil {
		t.Errorf("after a push: %v", err)
	}
	if !s.changeCanStart() {
		t.Error("after a push the settings lock is still held")
	}
	if got := relaytest.Git(t, s.repo, "config", "--default", "unset", "receive.autogc"); got != "unset" {
		t.Errorf("the repo's receive.autogc is %q, want it unset", got)
	}

	// Without an upstream nothing is locked, and only the push can start gc.
	c.git("remote", "set-url", "origin", "worker-1@relay:o/plain.git")
	c.git("push", "-q", "origin", "HEAD:refs/heads/first")
	c.commit("more", "more\n")
	c.git("push", "-q", "origin", "HEAD:refs/heads/second")
	waitFor(t, ranPlain)
}

func TestPushWithOneRefusedRefTakesNone(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	upstream, relayed := allRefs(t, s.upstream), allRefs(t, s.repo)

	c.refused("workers push only branches: refs/tags/v1",
		"push", "origin", "HEAD:refs/heads/good", "HEAD:refs/tags/v1")

	if got := allRefs(t, s.upstream); got != upstream {
		t.Errorf("the upstream holds\n%s\nwant\n%s", got, upstream)
	}
	if got := allRefs(t, s.repo); got != relayed {
		t.Errorf("the relay holds\n%s\nwant\n%s", got, relayed)
	}
}

func TestConcurrentPushes(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.optIn("refs/dolt/data")
	first, second := s.clone("worker-1"), s.clone("worker-2")
	commits := map[*client]string{}
	for _, c := range []*client{first, second} {
		commits[c] = c.commit("manifest", c.actor+"\n")
	}
	s.gitleaks(fmt.Sprintf(`: > %[1]s.$$
n=0; while [ "$(ls %[1]s.* | wc -l)" -lt 2 ]; do sleep 0.05; n=$((n+1)); [ $n -lt 900 ] || exit 9; done`,
		quote(s.path("arrived"))))

	results := map[*client]<-chan outcome{}
	for c := range commits {
		results[c] = c.start("push", "origin", "HEAD:refs/dolt/data")
	}
	var won, lost []*client
	var said []string
	for c, result := range results {
		if got := <-result; got.err == nil {
			won = append(won, c)
		} else {
			lost, said = append(lost, c), append(said, got.stderr)
		}
	}
	if len(won) != 1 || len(lost) != 1 {
		t.Fatalf("%d pushes succeeded and %d failed: %s", len(won), len(lost), said)
	}
	if !strings.Contains(said[0], "non-fast-forward") {
		t.Errorf("the push that lost says %q, want non-fast-forward", said[0])
	}
	if relay, upstream := objectAt(t, s.repo, "refs/dolt/data"), objectAt(t, s.upstream, "refs/dolt/data"); relay != commits[won[0]] || upstream != commits[won[0]] {
		t.Errorf("the relay has %q and the upstream %q, want %q", relay, upstream, commits[won[0]])
	}
}

func TestPushOutsideServeRefused(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")

	linkHook(t, s.repo, filepath.Join(binaries, "pre-receive"))
	relaytest.Git(t, s.repo, "config", "core.hooksPath", hooks(s.repo))
	// Nothing, a descriptor that is not the lock's, one that is not open and no number.
	for _, descriptor := range []string{"", "2", "99", "x"} {
		cmd, _, stderr := c.command("push", s.repo, "HEAD:refs/heads/x")
		cmd.Env = append(append(cmd.Env, s.environment()...), "GIT_ACTOR=worker-1", "GIT_RELAY_LOCK_FD="+descriptor)
		err := cmd.Run()
		if want := "push refused: o/r takes pushes only through git-serve"; err == nil || !strings.Contains(stderr.String(), want) {
			t.Errorf("with GIT_RELAY_LOCK_FD=%q: %v, want %q in:\n%s", descriptor, err, want, stderr)
		}
	}
	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
		t.Errorf("the upstream has %q", got)
	}
}

func TestUserPushesToARepoWithoutUpstream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	plain := s.newRepo("o/plain")
	c := s.clone("user-1")
	head := c.commit("work", "work\n")
	c.git("remote", "set-url", "origin", "user-1@relay:o/plain.git")

	c.git("push", "-q", "origin", "HEAD:refs/heads/main", "HEAD:refs/heads/gone", "HEAD:refs/tags/v1")
	c.git("push", "-q", "origin", ":refs/heads/gone")
	if want := "refs/heads/main " + head + "\nrefs/tags/v1 " + head; allRefs(t, plain) != want {
		t.Errorf("the repo holds\n%s\nwant\n%s", allRefs(t, plain), want)
	}
}

func TestSyncRefreshes(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	plain := s.newRepo("o/plain")
	relaytest.Git(t, plain, "fetch", "-q", s.upstream, "main:refs/heads/kept")

	added := s.upstreamCommit("added")
	for _, args := range [][]string{{"sync"}, {"sync", "o/r"}} {
		added = s.upstreamCommit(strings.Join(args, " "))
		if got := s.relay(args...); got.exit != 0 || got.stdout != "" || got.stderr != "" {
			t.Errorf("git-relay %q = %+v", args, got)
		}
		if got := objectAt(t, s.repo, "refs/heads/main"); got != added {
			t.Errorf("after git-relay %q main is %q, want %q", args, got, added)
		}
	}
	if got := objectAt(t, plain, "refs/heads/kept"); got == "" {
		t.Error("sync deleted a branch of a repo without an upstream")
	}

	// One repo that fails does not stop the others.
	broken := s.newRepo("a/broken")
	relaytest.Git(t, broken, "config", "remote.github.url", "file://"+s.path("missing"))
	added = s.upstreamCommit("after the broken repo")
	got := s.relay("sync")
	if got.exit != 1 || strings.Count(got.stderr, "\n") != 1 || !strings.Contains(got.stderr, "a/broken") {
		t.Errorf("sync with a broken repo = %+v, want one line naming a/broken and exit 1", got)
	}
	if main := objectAt(t, s.repo, "refs/heads/main"); main != added {
		t.Errorf("main is %q, want %q", main, added)
	}
	if got := s.relay("sync", "o/none"); got.exit != 1 || !strings.Contains(got.stderr, "o/none") {
		t.Errorf("sync of a missing repo = %+v", got)
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for _, args := range [][]string{
		{}, {"status"}, {"serve", "x"}, {"sync", "o/r", "o/r"}, {"publisher", "x"}, {"status", "o/r", "x"},
		{"switch", "o/r", "on"}, {"policy"}, {"policy", "o/r"}, {"policy", "o/r", "--add"},
		{"policy", "o/r", "refs/dolt/data"}, {"policy", "o/r", "--drop", "refs/dolt/data"},
	} {
		got := s.relay(args...)
		want := "usage: git-relay serve|pre-receive|sync [OWNER/REPO]|publisher|" +
			"status OWNER/REPO|policy OWNER/REPO [--add REF]... [--remove REF]... [--protect PATH]... [--unprotect PATH]...\n"
		if got.exit != 2 || got.stderr != want {
			t.Errorf("git-relay %q = %+v, want exit 2 and %q", args, got, want)
		}
	}
	s.settings = append(s.settings, "relay.fetchTimeout=soon")
	if got := s.relay("sync"); got.exit != 1 || !strings.Contains(got.stderr, "relay.fetchtimeout: ") {
		t.Errorf("a limit that is no duration = %+v", got)
	}
}

func TestPublisherNeedsBothHalvesOfTheApp(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.settings = append(s.settings, "publisher.credentials.github.appId=123", "publisher.state="+s.path("other-state"),
		"publisher.socket="+s.path("o.sock"))
	got := s.relay("publisher")
	if got.exit != 1 || !strings.Contains(got.stderr, "the App ID is set and its key is empty") {
		t.Errorf("publisher with an ID and no key = %+v", got)
	}
}

func TestPushWithoutADaemonIsNoOutage(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	s.settings = append(s.settings, "publisher.socket="+s.path("none.sock"))
	s.writeShim()

	_, stderr := c.refused(unconfirmed, "push", "origin", "HEAD:refs/heads/x")
	// The pusher also reads why.
	if !strings.Contains(stderr, "none.sock") {
		t.Errorf("the push does not say why it failed:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(s.repo, "relay-outage")); err == nil {
		t.Error("a daemon that does not answer was recorded as an outage of the upstream")
	}
}

func TestDaemonOutlivesAClientThatLeaves(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	started := s.path("started")
	hook := filepath.Join(s.upstream, "hooks", "pre-receive")
	relaytest.WriteScript(t, hook, "(: > "+quote(started)+"; exec sleep 60); exit 1")

	cmd, _, _ := c.command("push", "origin", "HEAD:refs/heads/x")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, started)
	// The daemon then answers a connection that nothing reads.
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	cmd.Wait()
	for deadline := time.Now().Add(limit); !strings.Contains(s.daemonLog.String(), "publish "); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the daemon did not give the push up:\n%s", s.daemonLog)
		}
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}

	// Long enough for a daemon that the broken connection stopped to be gone.
	time.Sleep(time.Second)
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")
}

// What follows ports tests/unit/git-serve.bats of lmarqs/worker, whose script
// the Go serve replaces.

func TestServeRefreshesBeforeUploadPack(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for _, path := range []string{"o/r.git", s.root + "/o/r.git"} {
		added := s.upstreamCommit(path)
		command := "git-upload-pack '" + path + "'"
		got := s.serve(command, s.fakeShell())
		if got.exit != 0 || got.shell() != ran("git-upload-pack 'o/r.git'") || got.stderr != "" {
			t.Errorf("%s = %+v", command, got)
		}
		if main := objectAt(t, s.repo, "refs/heads/main"); main != added {
			t.Errorf("after %s main is %q, want %q", command, main, added)
		}
	}
}

func TestServeKeepsItsOutputOffTheClientsStream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	// A branch the upstream has beside a worker's that cannot exist with it.
	relaytest.Git(t, s.upstream, "update-ref", "refs/heads/behind", "main")
	relaytest.Git(t, s.upstream, "update-ref", "refs/heads/agents/behind/x", "main")

	command := "git-upload-pack 'o/r.git'"
	got := s.serve(command, s.fakeShell())
	if got.exit != 0 || got.shell() != ran(command) {
		t.Errorf("%s = %+v", command, got)
	}
	if !strings.Contains(got.stderr, "o/r") || !strings.Contains(got.stderr, "/x") || retryPhrases.MatchString(got.stderr) {
		t.Errorf("the warning is %q, want it to name the branch without a phrase bd retries on", got.stderr)
	}
}

func TestServeRefusesWhenTheRefreshFails(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	relaytest.Git(t, s.repo, "config", "remote.github.url", "file://"+s.path("missing"))
	shell := s.fakeShell()
	for command, verb := range map[string]string{
		"git-upload-pack 'o/r.git'":  "fetch refused",
		"git upload-pack 'o/r.git'":  "fetch refused",
		"git-receive-pack 'o/r.git'": "push refused",
		"git receive-pack 'o/r.git'": "push refused",
	} {
		got := s.serve(command, shell)
		want := verb + ": o/r: cannot reach the upstream; try again later\n"
		if got.exit != 1 || got.stdout != "" || got.stderr != want {
			t.Errorf("%s = %+v, want exit 1 and %q", command, got, want)
		}
	}
}

func TestServeReportsARefreshThatFailsHere(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	// A policy that Git cannot read fails the refresh before the upstream is asked.
	if err := os.WriteFile(filepath.Join(s.repo, "publish-policy"), []byte("[fetch first"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := s.serve("git-upload-pack 'o/r.git'", s.fakeShell())
	if got.exit != 1 || got.stdout != "" || !strings.HasPrefix(got.stderr, "fetch refused: o/r: cannot refresh from the upstream: ") {
		t.Errorf("serve = %+v", got)
	}
	if retryPhrases.MatchString(got.stderr) {
		t.Errorf("%q holds a phrase bd retries on", got.stderr)
	}
}

func TestServeAsksTheDaemonForAGitHubToken(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	relaytest.Git(t, s.repo, "config", "remote.github.url", "https://github.com/o/r.git")
	// Stands in for the daemon, so that nothing reaches GitHub.
	socket := s.path("t.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan string, 8)
	daemon := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ URL string }
		json.NewDecoder(r.Body).Decode(&request)
		asked <- r.URL.Path + " " + request.URL
		http.Error(w, "GitHub does not answer", http.StatusGatewayTimeout)
	})}
	go daemon.Serve(listener)
	defer daemon.Close()

	got := s.serve("git-upload-pack 'o/r.git'", s.fakeShell(), "publisher.socket="+socket)
	if got.exit != 1 || got.stderr != unreachableFetch+"\n" || got.stdout != "" {
		t.Errorf("serve = %+v", got)
	}
	select {
	case request := <-asked:
		if want := "/read-login https://github.com/o/r.git"; request != want {
			t.Errorf("the daemon was asked %q, want %q", request, want)
		}
	default:
		t.Error("the daemon was not asked for a token")
	}
}

func TestServeRefreshesBeforeReceivePack(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	// The upstream gains dev after the worker last fetched.
	relaytest.Git(t, s.upstream, "update-ref", "refs/heads/dev", "main")

	c.refused("dev belongs to the upstream; push a new branch", "push", "origin", "HEAD:refs/heads/dev")
}

func TestServeDoesNotRefreshARepoWithoutUpstream(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	plain := s.newRepo("o/plain")
	seed := relaytest.NewWork(t)
	seed.Commit(t, "work", map[string]string{"file": "kept\n"})
	// Fetched into place: a push would run the hook.
	relaytest.Git(t, plain, "fetch", "-q", seed.Dir, "main:refs/heads/kept")
	before := allRefs(t, plain)

	command := "git-upload-pack 'o/plain.git'"
	got := s.serve(command, s.fakeShell())
	if got.exit != 0 || got.shell() != ran(command) || got.stderr != "" {
		t.Errorf("%s = %+v", command, got)
	}
	if after := allRefs(t, plain); after != before {
		t.Errorf("the refs changed from %q to %q", before, after)
	}
}

func TestServeRefusesOtherCommands(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	shell := s.fakeShell()
	for command, want := range map[string]string{
		"":                               "there is no shell here, only git fetch and git push",
		"git-serve":                      "command not allowed: git-serve",
		"git-serve x":                    "command not allowed: git-serve x",
		"no-interactive-login":           "command not allowed: no-interactive-login",
		"ls -la":                         "command not allowed: ls -la",
		"git-upload-packx foo":           "command not allowed: git-upload-packx foo",
		"sh -c 'git-upload-pack x'":      "command not allowed: sh -c 'git-upload-pack x'",
		"git-upload-pack o/r.git":        "the command names no quoted path: git-upload-pack o/r.git",
		"git-upload-pack 'o/r.git' x":    "the command names no quoted path: git-upload-pack 'o/r.git' x",
		"a phrase of bd's: fetch  first": "command not allowed: a phrase of bd's: f-etch  first",
	} {
		got := s.serve(command, shell)
		if want := "git-serve: " + want + "\n"; got.exit != 1 || got.stdout != "" || got.stderr != want {
			t.Errorf("%q = %+v, want exit 1 and %q", command, got, want)
		}
	}
}

func TestServePassesTransportCommandsToGitShell(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.newRepo("o/plain")
	shell := s.fakeShell()
	for _, command := range []string{"git-receive-pack 'o/plain.git'", "git upload-pack 'o/plain.git'"} {
		if got := s.serve(command, shell); got.exit != 0 || got.shell() != ran(command) || got.stderr != "" {
			t.Errorf("%s = %+v", command, got)
		}
	}
}

const noSuchRepository = ": no such repository; name it as OWNER/REPO\n"

func TestServeRefusesAPathThatNamesNoRepository(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.newRepo("ownerless")
	s.newRepo("o/plain")
	for _, path := range []string{
		"other/tool.git", "ownerless.git", "../etc.git", s.root + "/../x.git", "o/a..b.git", "-x.git",
		"~nobody-here/o/r.git", "o/r/x.git", "./o/plain.git", "",
	} {
		got := s.serve("git-upload-pack '"+path+"'", s.fakeShell())
		if want := "git-serve: " + path + noSuchRepository; got.exit != 1 || got.stdout != "" || got.stderr != want {
			t.Errorf("%q = %+v, want exit 1 and %q", path, got, want)
		}
	}
}

func TestServeRefusesAnOddPathToAMirroredRepo(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for _, link := range []string{"alias.git", "behind.git"} {
		if err := os.Symlink(s.repo, filepath.Join(s.root, link)); err != nil {
			t.Fatal(err)
		}
	}
	// A directory of the repo's own that a branch name with a quote makes.
	if err := os.MkdirAll(filepath.Join(s.repo, "refs", "heads", "q'"), 0o755); err != nil {
		t.Fatal(err)
	}
	shell := s.fakeShell()
	for _, path := range []string{
		"./o/r.git", "./o/r", "o/./r.git", "o//r.git", "o/r.git/.", "o/../o/r.git", "~/o/r.git", "~/o/r",
		s.root + "/./o/r.git", "alias", "o/r.git/refs/heads/q'/../../..", "./behind.git",
	} {
		// The server's home is the git root, so git opens each of these: without
		// that, refusing it would prove nothing.
		opened := exec.Command("git", "upload-pack", "--advertise-refs", path)
		opened.Dir, opened.Env = s.root, s.environment()
		if out, err := opened.CombinedOutput(); err != nil {
			t.Errorf("git does not open %q: %v: %s", path, err, out)
			continue
		}
		for _, service := range []string{"git-upload-pack", "git receive-pack", "git-upload-archive"} {
			command := service + " " + gitQuote(path)
			got := s.serve(command, shell)
			want := "git-serve: " + strings.Replace(path, "behind", "b-ehind", 1) + noSuchRepository
			if got.exit != 1 || got.stdout != "" || got.stderr != want {
				t.Errorf("%s = %+v, want exit 1 and %q", command, got, want)
			}
		}
	}
}

// gitQuote quotes path as git does in the command it sends.
func gitQuote(path string) string {
	return "'" + strings.NewReplacer(`'`, `'\''`, `!`, `'\!'`).Replace(path) + "'"
}

func TestServeFindsARepoInAnyCase(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	shell := s.fakeShell()
	for _, service := range []string{"git-upload-pack", "git upload-pack"} {
		added := s.upstreamCommit(service)
		got := s.serve(service+" 'O/R'", shell)
		if want := ran(service + " 'o/r.git'"); got.exit != 0 || got.shell() != want || got.stderr != "" {
			t.Errorf("%s 'O/R' = %+v, want %q", service, got, want)
		}
		if main := objectAt(t, s.repo, "refs/heads/main"); main != added {
			t.Errorf("main is %q, want %q", main, added)
		}
	}
}

func TestGitShellRunsGitServeFromItsCommands(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	home := s.path("home")
	commands := filepath.Join(home, "git-shell-commands")
	if err := os.MkdirAll(commands, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(binaries, "git-relay"), filepath.Join(commands, "git-serve")); err != nil {
		t.Fatal(err)
	}
	dispatch := func(env ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		cmd := exec.CommandContext(ctx, gitShell, "-c", "git-serve")
		cmd.Env = s.environment(append([]string{"HOME=" + home, "GIT_ACTOR=worker-1"}, env...)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	added := s.upstreamCommit("added")
	out, err := dispatch("SSH_ORIGINAL_COMMAND=git-upload-pack 'o/r.git'", s.fakeShell())
	if err != nil || !strings.HasPrefix(out, "shell -c git-upload-pack 'o/r.git'\n") {
		t.Errorf("git-shell -c git-serve = %q, %v", out, err)
	}
	if main := objectAt(t, s.repo, "refs/heads/main"); main != added {
		t.Errorf("main is %q, want %q", main, added)
	}

	// Run by the real git-shell, git-serve itself would run git-serve for ever.
	out, err = dispatch("SSH_ORIGINAL_COMMAND=git-serve")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(out, "git-serve: command not allowed") {
		t.Errorf("git-serve asked to run itself = %q, %v", out, err)
	}
}

// Without an upstream there is nothing to show the same as: a user keeps every
// namespace.
func TestLocalRepoHidesNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	repo := s.newRepo("o/local")
	c := s.clone("user-1")
	head := c.commit("work", "work\n")
	address := "user-1@relay:o/local.git"

	c.git("push", "-q", address, "HEAD:refs/notes/test")

	if got := objectAt(t, repo, "refs/notes/test"); got != head {
		t.Errorf("refs/notes/test = %q, want %q", got, head)
	}
	if got, want := c.git("ls-remote", address), head+"\trefs/notes/test"; got != want {
		t.Errorf("ls-remote = %q, want %q", got, want)
	}
}

// Clients of a repository with an upstream see branches, tags and Dolt refs
// alone, whatever else it holds and whatever its own config says.
func TestMirroredRepoShowsNoPrivateRefs(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.optIn("refs/dolt/data")
	relaytest.Git(t, s.upstream, "update-ref", "refs/tags/v1", "main")
	relaytest.Git(t, s.upstream, "update-ref", "refs/dolt/data", "main")
	if got := s.relay("sync", "o/r"); got.exit != 0 {
		t.Fatalf("sync = %+v", got)
	}
	main := objectAt(t, s.repo, "refs/heads/main")
	private := []string{"refs/keep/heads/work", "refs/keep/dolt/old", "refs/notes/one"}
	for _, ref := range private {
		relaytest.Git(t, s.repo, "update-ref", ref, main)
	}
	relaytest.Git(t, s.repo, "config", "transfer.hideRefs", "!refs/keep")
	relaytest.Git(t, s.repo, "config", "core.hooksPath", s.path("nowhere"))
	c := s.clone("worker-1")

	var listed []string
	for _, line := range strings.Split(c.git("ls-remote", "origin"), "\n") {
		_, ref, _ := strings.Cut(line, "\t")
		listed = append(listed, ref)
	}
	if want := []string{"HEAD", "refs/dolt/data", "refs/heads/main", "refs/tags/v1"}; !slices.Equal(listed, want) {
		t.Errorf("ls-remote lists %q, want %q", listed, want)
	}
	for _, ref := range private {
		c.refused("couldn't find remote ref", "fetch", "-q", "origin", ref)
	}
	c.commit("work", "work\n")
	c.refused("deny updating a hidden ref", "push", "origin", "HEAD:refs/keep/heads/work")
	// The hook runs although the repo names no directory that has one.
	c.refused("main belongs to the upstream; push a new branch", "push", "origin", "HEAD:refs/heads/main")
}

func TestServeRefusesArchive(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.newRepo("o/plain")
	for _, name := range []string{"o/r", "o/plain"} {
		got := s.serve("git-upload-archive '"+name+".git'", s.fakeShell())
		want := "git-serve: " + name + ": git archive is refused\n"
		if got.exit != 1 || got.stdout != "" || got.stderr != want {
			t.Errorf("%s = %+v, want exit 1 and %q", name, got, want)
		}
	}
}

// Git runs no hook where it finds none, and then takes every push: git-serve
// puts its own in the repository first.
func TestPushLinksOurHook(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]func(t *testing.T, s *server){
		"no link": func(*testing.T, *server) {},
		"a link to an older program": func(t *testing.T, s *server) {
			older := s.path("older")
			relaytest.WriteScript(t, older, "exit 0")
			linkHook(t, s.repo, older)
		},
		"a link to a missing program": func(t *testing.T, s *server) { linkHook(t, s.repo, s.path("gone")) },
		"a file that does not run": func(t *testing.T, s *server) {
			if err := os.MkdirAll(hooks(s.repo), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(hooks(s.repo), "pre-receive"), []byte("#!/bin/sh\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"another program": func(t *testing.T, s *server) {
			relaytest.WriteScript(t, filepath.Join(hooks(s.repo), "pre-receive"), "exit 0")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			c := s.clone("worker-1")
			head := c.commit("work", "work\n")
			before(t, s)

			c.git("push", "-q", "origin", "HEAD:refs/heads/x")

			if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != head {
				t.Errorf("the upstream has %q, want %q", got, head)
			}
			assertOurHook(t, s.repo)
		})
	}
}

// assertOurHook fails unless repo's pre-receive hook is a link to the built
// git-relay, with nothing left beside it.
func assertOurHook(t *testing.T, repo string) {
	t.Helper()
	ours, err := filepath.EvalSymlinks(filepath.Join(binaries, "git-relay"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.Readlink(filepath.Join(hooks(repo), "pre-receive")); err != nil || got != ours {
		t.Errorf("the hook links to %q, %v, want %q", got, err, ours)
	}
	entries, err := os.ReadDir(hooks(repo))
	if err != nil || len(entries) != 1 {
		t.Errorf("%s holds %v, %v, want the hook alone", hooks(repo), entries, err)
	}
}

func TestPushesAtOnceBothLinkTheHook(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	pushed := map[string]<-chan outcome{}
	heads := map[string]string{}
	for _, actor := range []string{"worker-1", "worker-2"} {
		c := s.clone(actor)
		heads[actor] = c.commit("work", actor+"\n")
		pushed[actor] = c.start("push", "origin", "HEAD:refs/heads/"+actor)
	}

	for actor, result := range pushed {
		if got := <-result; got.err != nil {
			t.Errorf("push of %s: %v: %s", actor, got.err, got.stderr)
		}
		if got := objectAt(t, s.upstream, "refs/heads/agents/"+actor); got != heads[actor] {
			t.Errorf("the upstream has %q for %s, want %q", got, actor, heads[actor])
		}
	}
	assertOurHook(t, s.repo)
}

func TestPushWithoutALinkableHookIsRefused(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, s *server){
		"relay-hooks is a file": func(t *testing.T, s *server) { touch(t, hooks(s.repo)) },
		"pre-receive is a directory": func(t *testing.T, s *server) {
			relaytest.NewBare(t, filepath.Join(hooks(s.repo), "pre-receive"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			c := s.clone("worker-1")
			c.commit("work", "work\n")
			spoil(t, s)
			before := allRefs(t, s.repo)

			c.refused("push refused: o/r: cannot link the pre-receive hook", "push", "origin", "HEAD:refs/heads/x")

			if got := allRefs(t, s.repo); got != before {
				t.Errorf("the repo holds\n%s\nwant\n%s", got, before)
			}
			if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
				t.Errorf("the upstream has %q", got)
			}
			// A fetch asks for no link.
			c.git("fetch", "-q")
		})
	}
}

func TestFetchLinksNoHook(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.git("fetch", "-q")
	if _, err := os.Lstat(hooks(s.repo)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after a clone and a fetch, %s: %v, want none", hooks(s.repo), err)
	}
}

// How serve behaves when others hold the lock or it is told to stop.

func TestServeWaitsForTheLock(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	held := s.takeLock()
	defer held.Close()
	added := s.upstreamCommit("added")

	cmd, stdout, stderr := s.serveCommand("git-upload-pack 'o/r.git'", s.fakeShell())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if stdout.String() != "" || objectAt(t, s.repo, "refs/heads/main") != "" {
		t.Errorf("serve went ahead while the repo was locked: %q", stdout)
	}
	if err := held.Unlock(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("serve: %v: %s", err, stderr)
	}
	if main := objectAt(t, s.repo, "refs/heads/main"); main != added {
		t.Errorf("main is %q, want %q", main, added)
	}
}

func TestServeStopsWaitingForTheLockWhenToldTo(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	held := s.takeLock()
	defer held.Close()

	cmd, stdout, stderr := s.serveCommand("git-upload-pack 'o/r.git'", s.fakeShell())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// Once serve holds the settings lock, only the repository's is left to wait for.
	for deadline := time.Now().Add(limit); s.changeCanStart(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("serve never took the settings lock: %s", stderr)
		}
	}
	time.Sleep(500 * time.Millisecond)
	stopped := time.Now()
	cmd.Process.Signal(syscall.SIGTERM)
	cmd.Wait()
	if took := time.Since(stopped); took > 10*time.Second || cmd.ProcessState.ExitCode() != 1 {
		t.Errorf("serve ended %v after SIGTERM with %v", took, cmd.ProcessState)
	}
	want := "fetch refused: o/r: cannot refresh from the upstream: context canceled\n"
	if stdout.String() != "" || stderr.String() != want {
		t.Errorf("serve said %q and %q, want %q", stdout, stderr, want)
	}
}

func TestServeStoppedDuringTheRefresh(t *testing.T) {
	t.Parallel()
	for _, signal := range []syscall.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT} {
		t.Run(signal.String(), func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			upstream := newSilent(t)
			relaytest.Git(t, s.repo, "config", "remote.github.url", upstream.url)

			cmd, stdout, stderr := s.serveCommand("git-upload-pack 'o/r.git'", s.fakeShell())
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			var conn net.Conn
			select {
			case conn = <-upstream.connected:
			case <-time.After(limit):
				t.Fatalf("serve did not reach the upstream: %s", stderr)
			}
			stopped := time.Now()
			cmd.Process.Signal(signal)
			cmd.Wait()
			if took := time.Since(stopped); took > 10*time.Second || cmd.ProcessState.ExitCode() != 1 {
				t.Errorf("serve ended %v after %v with %v: %s", took, signal, cmd.ProcessState, stderr)
			}
			if stdout.String() != "" {
				t.Errorf("serve went on to git-shell: %q", stdout)
			}
			// The connection ends once no process of the fetch holds it.
			conn.SetReadDeadline(time.Now().Add(10 * time.Second))
			if _, err := io.Copy(io.Discard, conn); err != nil {
				t.Errorf("git outlived serve: %v", err)
			}
			if err := s.lockWithin(10 * time.Second); err != nil {
				t.Errorf("after serve stopped: %v", err)
			}
			if _, err := os.Stat(filepath.Join(s.repo, "relay-outage")); err == nil {
				t.Error("a stopped serve recorded an outage")
			}
		})
	}
}

// flocked locks path as how says, as a script would and without gitrepo, until
// the test closes the file.
func flocked(t *testing.T, path string, how int) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	return f
}

// Not parallel: the umask, which would hide a mode wider than 0644, is the whole
// process's.
func TestLockFiles(t *testing.T) {
	s := newServer(t)
	files := []string{filepath.Join(s.root, ".relay-settings.lock"), filepath.Join(s.repo, "git-sync.lock")}
	for _, file := range files {
		if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s is there before any command: %v", file, err)
		}
	}
	umask := syscall.Umask(0)
	t.Cleanup(func() { syscall.Umask(umask) })

	if got := s.relay("sync"); got.exit != 0 {
		t.Fatalf("sync = %+v", got)
	}

	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil {
			t.Error(err)
		} else if info.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %o, want 644", file, info.Mode().Perm())
		}
	}
}

func TestCommandsStopWaitingForTheRepositoryWhenToldTo(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"status": {"status", "o/r"},
		"sync":   {"sync", "o/r"},
		"policy": {"policy", "o/r", "--add", "refs/dolt/data"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			flocked(t, filepath.Join(s.repo, "git-sync.lock"), syscall.LOCK_EX)
			cmd, stdout, stderr := s.relayCommand(args...)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() { cmd.Wait(); close(exited) }()
			select {
			case <-exited:
				t.Fatalf("git-relay %q did not wait: %v: %s", args, cmd.ProcessState, stderr)
			case <-time.After(time.Second):
			}
			// status reads the repository first, which can take a loaded machine longer.
			for deadline := time.Now().Add(limit); name == "status" && !strings.Contains(stdout.String(), "last refresh: "); {
				if time.Now().After(deadline) {
					t.Fatalf("git-relay %q never got to the lock: %s", args, stderr)
				}
				time.Sleep(10 * time.Millisecond)
			}

			cmd.Process.Signal(syscall.SIGTERM)

			select {
			case <-exited:
			case <-time.After(10 * time.Second):
				t.Fatalf("git-relay %q still waits 10 s after SIGTERM", args)
			}
			want := "git-relay " + args[0] + ": o/r: context canceled\n"
			if cmd.ProcessState.ExitCode() != 1 || stderr.String() != want {
				t.Errorf("git-relay %q ended with %v, saying %q, want %q", args, cmd.ProcessState, stderr, want)
			}
			if _, err := os.Stat(filepath.Join(s.repo, "publish-policy")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a policy was written: %v", err)
			}
		})
	}
}

// What the hook starts may outlive the push, and would keep the lock: its Git,
// from the first one, and its scanner. git-receive-pack, which starts the hook,
// has the lock's file, which shows that the test would see it.
func TestNothingTheHookStartsInheritsTheLock(t *testing.T) {
	t.Parallel()
	for name, upstream := range map[string]bool{"with an upstream": true, "without an upstream": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			c, repo := s.clone("worker-1"), s.repo
			if !upstream {
				repo = s.newRepo("o/plain")
				c.git("remote", "set-url", "origin", "worker-1@relay:o/plain.git")
			}
			c.commit("work", "work\n")
			seen := s.recordWhoHasTheLock(repo)

			c.git("push", "-q", "origin", "HEAD:refs/heads/x")

			record, err := os.ReadFile(seen)
			if err != nil {
				t.Fatal(err)
			}
			for line := range strings.Lines(string(record)) {
				holds, started, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
				want := "free"
				if strings.HasPrefix(started, "receive-pack") {
					want = "held"
				}
				if holds != want {
					t.Errorf("the lock's file is %s in %q, want %s", holds, started, want)
				}
			}
			for _, want := range []string{" receive-pack", "rev-parse --git-dir", " gitleaks"} {
				if !strings.Contains(string(record), want) {
					t.Errorf("%q was not looked at:\n%s", want, record)
				}
			}
		})
	}
}

// recordWhoHasTheLock has git-receive-pack, the hook's Git and its scanner each
// record, in the file returned, whether it was given repo's lock file.
func (s *server) recordWhoHasTheLock(repo string) (record string) {
	s.t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		s.t.Fatal(err)
	}
	test, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	record = s.path("seen")
	look := func(label string) string {
		return looking(test, filepath.Join(repo, "git-sync.lock"), label, record)
	}
	// Git puts GIT_EXEC_PATH first on a hook's PATH. --no-replace-objects marks
	// the hook's own Git.
	relaytest.WriteScript(s.t, s.path("exec", "git"), "case \"$*\" in receive-pack*|config*|*--no-replace-objects*)\n"+
		look(`"$*"`)+"\n;; esac\nexec "+quote(git)+` "$@"`)
	s.gitleaks(look("gitleaks"))
	s.settings = append(s.settings, "GIT_EXEC_PATH="+s.path("exec"))
	s.writeShim()
	return record
}

// looking is a line of a script that has test, this test binary, add to record
// whether the script was given file.
func looking(test, file, label, record string) string {
	return lookForVariable + "=" + quote(file) + " " + quote(test) + " " + label + " >> " + quote(record)
}

// git-shell alone is given the locks: what else git-serve starts may outlive the
// request, and would keep them.
func TestServeGivesTheLocksToGitShellAlone(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	// Makes both lock files, so that there is something to look for from the
	// first Git on.
	if got := s.relay("sync"); got.exit != 0 {
		t.Fatalf("sync = %+v", got)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	test, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	seen := s.path("seen")
	look := func(label string) string {
		return looking(test, filepath.Join(s.root, ".relay-settings.lock"), "settings "+label, seen) + "\n" +
			looking(test, filepath.Join(s.repo, "git-sync.lock"), "repository "+label, seen)
	}
	relaytest.WriteScript(t, s.path("bin", "git"), look(`"$*"`)+"\nexec "+quote(git)+` "$@"`)
	relaytest.WriteScript(t, s.path("shell"), look("git-shell"))

	got := s.serve("git-upload-pack 'o/r.git'", "relay.gitShell="+s.path("shell"),
		"PATH="+s.path("bin")+string(os.PathListSeparator)+os.Getenv("PATH"))

	record, err := os.ReadFile(seen)
	if got.exit != 0 || err != nil {
		t.Fatalf("serve = %+v, %v", got, err)
	}
	for line := range strings.Lines(string(record)) {
		holds, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		lock, started, _ := strings.Cut(rest, " ")
		want := "free"
		if started == "git-shell" {
			want = "held"
		}
		if holds != want {
			t.Errorf("the %s lock's file is %s in %q, want %s", lock, holds, started, want)
		}
	}
	// The last of what serve reads, and git-shell, which shows that the test
	// would see a lock's file.
	for _, want := range []string{"for-each-ref", "settings git-shell", "repository git-shell"} {
		if !strings.Contains(string(record), want) {
			t.Errorf("%q was not looked at:\n%s", want, record)
		}
	}
}

// shareSettings holds the server's settings lock from outside, as a request does.
func (s *server) shareSettings() *gitrepo.SettingsLock {
	s.t.Helper()
	lock, err := gitrepo.ShareSettings(context.Background(), s.root)
	if err != nil {
		s.t.Fatal(err)
	}
	return lock
}

// changeSettings holds it as a change does; no request may be under way.
func (s *server) changeSettings() *gitrepo.SettingsLock {
	s.t.Helper()
	lock, err := gitrepo.ChangeSettings(context.Background(), s.root, time.Second)
	if err != nil {
		s.t.Fatal(err)
	}
	return lock
}

// changeCanStart reports whether a change of settings would get the server's
// lock, so that no request holds it.
func (s *server) changeCanStart() bool {
	s.t.Helper()
	lock, err := gitrepo.ChangeSettings(context.Background(), s.root, 200*time.Millisecond)
	if errors.Is(err, gitrepo.ErrLocked) {
		return false
	}
	if err != nil {
		s.t.Fatal(err)
	}
	lock.Close()
	return true
}

// relayCommand is git-relay as the git user would start it.
func (s *server) relayCommand(args ...string) (*exec.Cmd, *buffer, *buffer) {
	cmd, stdout, stderr := s.serveCommand("")
	cmd.Path, cmd.Args, cmd.Dir = filepath.Join(binaries, "git-relay"), append([]string{"git-relay"}, args...), s.dir
	return cmd, stdout, stderr
}

// pausing returns a script that reports it began and then waits for the test.
func (s *server) pausing() (script, began, release string) {
	began, release = s.path("began"), s.path("release")
	s.t.Cleanup(func() { touch(s.t, release) })
	return ": > " + quote(began) + "\n" + waiting(release), began, release
}

// pausingGit puts first on PATH a git that pauses before it lists the
// upstream's refs.
func (s *server) pausingGit() (setting, began, release string) {
	s.t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		s.t.Fatal(err)
	}
	pause, began, release := s.pausing()
	relaytest.WriteScript(s.t, s.path("bin", "git"),
		"case \"$*\" in *ls-remote*)\n"+pause+"\n;; esac\nexec "+quote(git)+` "$@"`)
	return "PATH=" + s.path("bin") + string(os.PathListSeparator) + os.Getenv("PATH"), began, release
}

// Each kind of request holds the settings lock from before it reads a setting
// until it ends, across the programs it hands over to.
func TestRequestsHoldTheSettingsLock(t *testing.T) {
	t.Parallel()
	type request func(s *server) (cmd *exec.Cmd, began, release string)
	for name, start := range map[string]request{
		"a fetch handed to git-shell": func(s *server) (*exec.Cmd, string, string) {
			pause, began, release := s.pausing()
			relaytest.WriteScript(s.t, s.path("next"), pause)
			cmd, _, _ := s.serveCommand("git-upload-pack 'o/r.git'", "relay.gitShell="+s.path("next"))
			return cmd, began, release
		},
		"a push in the hook": func(s *server) (*exec.Cmd, string, string) {
			c := s.clone("worker-1")
			c.commit("work", "work\n")
			pause, began, release := s.pausing()
			s.gitleaks(pause)
			cmd, _, _ := c.command("push", "-q", "origin", "HEAD:refs/heads/x")
			return cmd, began, release
		},
		"a fetch during its refresh": func(s *server) (*exec.Cmd, string, string) {
			path, began, release := s.pausingGit()
			cmd, _, _ := s.serveCommand("git-upload-pack 'o/r.git'", s.fakeShell(), path)
			return cmd, began, release
		},
		"a sync": func(s *server) (*exec.Cmd, string, string) {
			path, began, release := s.pausingGit()
			cmd, _, _ := s.relayCommand("sync", "o/r")
			cmd.Env = append(cmd.Env, path)
			return cmd, began, release
		},
		"a status": func(s *server) (*exec.Cmd, string, string) {
			path, began, release := s.pausingGit()
			cmd, _, _ := s.relayCommand("status", "o/r")
			cmd.Env = append(cmd.Env, path)
			return cmd, began, release
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			cmd, began, release := start(s)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			waitFor(t, began)
			if s.changeCanStart() {
				t.Error("a change could start under the request")
			}
			touch(t, release)
			if err := cmd.Wait(); err != nil {
				t.Errorf("the request: %v", err)
			}
			if !s.changeCanStart() {
				t.Error("the lock is still held after the request")
			}
		})
	}
}

// A request that starts while settings change waits, then goes by the new ones.
func TestRequestsWaitForAChangeUnderWay(t *testing.T) {
	t.Parallel()
	for name, args := range map[string][]string{
		"a fetch":  nil,
		"a sync":   {"sync", "o/r"},
		"a status": {"status", "o/r"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			changing := s.changeSettings()
			defer changing.Close()
			cmd, stdout, stderr := s.serveCommand("git-upload-pack 'o/r.git'", s.fakeShell())
			if args != nil {
				cmd, stdout, stderr = s.relayCommand(args...)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
			if stdout.String() != "" || stderr.String() != "" {
				t.Errorf("the request went ahead during the change: %q, %q", stdout, stderr)
			}
			relaytest.Git(t, s.repo, "config", "remote.github.url", "file://"+s.path("elsewhere"))
			if err := changing.Close(); err != nil {
				t.Fatal(err)
			}
			cmd.Wait()
			if got := stderr.String(); !strings.Contains(got, "cannot reach the upstream") {
				t.Errorf("the request said %q, want it to use the new address", got)
			}
		})
	}
}

// A change of settings waits for the requests under way.
func TestChangesWaitForRequestsUnderWay(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	policy := filepath.Join(s.repo, "publish-policy")
	request := s.shareSettings()
	defer request.Close()
	cmd, _, stderr := s.relayCommand("policy", "o/r", "--add", "refs/dolt/data")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	select {
	case err := <-exited:
		t.Fatalf("policy did not wait: %v: %s", err, stderr)
	case <-time.After(500 * time.Millisecond):
	}
	if _, err := os.Stat(policy); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the policy changed under a request: %v", err)
	}
	if err := request.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-exited; err != nil {
		t.Fatalf("policy: %v: %s", err, stderr)
	}
	if _, err := os.Stat(policy); err != nil {
		t.Errorf("nothing changed: %v", err)
	}
}

// The settings lock comes first: a command that waited for it with a repository's
// lock in hand could block the one that holds it and wants that repository.
func TestNoCommandTakesARepositoryBeforeTheSettings(t *testing.T) {
	t.Parallel()
	change, request := (*server).changeSettings, (*server).shareSettings
	for name, c := range map[string]struct {
		hold func(*server) *gitrepo.SettingsLock // whom the command waits for
		args []string                            // of git-relay, nil for a fetch from git-serve
	}{
		"a fetch":  {change, nil},
		"a sync":   {change, []string{"sync", "o/r"}},
		"a status": {change, []string{"status", "o/r"}},
		"policy":   {request, []string{"policy", "o/r", "--add", "refs/dolt/data"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			held := c.hold(s)
			defer held.Close()
			cmd, _, stderr := s.serveCommand("git-upload-pack 'o/r.git'", s.fakeShell())
			if c.args != nil {
				cmd, _, stderr = s.relayCommand(c.args...)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			select {
			case err := <-exited:
				t.Fatalf("the command did not wait for the settings: %v: %s", err, stderr)
			case <-time.After(500 * time.Millisecond):
			}
			if err := s.lockWithin(200 * time.Millisecond); err != nil {
				t.Errorf("while the command waits for the settings, the repo's lock: %v", err)
			}
			if err := held.Close(); err != nil {
				t.Fatal(err)
			}
			if err := <-exited; err != nil {
				t.Errorf("the command: %v: %s", err, stderr)
			}
		})
	}
}

func TestServeStopsWaitingForAChangeWhenToldTo(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	changing := s.changeSettings()
	defer changing.Close()
	cmd, stdout, stderr := s.serveCommand("git-upload-pack 'o/r.git'", s.fakeShell())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	cmd.Process.Signal(syscall.SIGTERM)
	cmd.Wait()
	// Before the signal is caught, it ends the process outright.
	if cmd.ProcessState.ExitCode() == 0 || stdout.String() != "" {
		t.Errorf("serve ended with %v, saying %q and %q", cmd.ProcessState, stdout, stderr)
	}
}

func TestServeStopsWhenItCannotHandOver(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	got := s.serve("git-upload-pack 'o/r.git'", "relay.gitShell="+s.path("missing"))
	if got.exit != 1 || got.stdout != "" || !strings.HasPrefix(got.stderr, "git-serve: ") {
		t.Errorf("serve = %+v, want exit 1 and a reason", got)
	}
}

// A refresh while a push is vetted can take the place of a branch the push
// creates: the push must not reach the upstream and then be refused here.
func TestPushPublishesNothingItHasNoRoomFor(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	pause, began, release := s.pausing()
	s.gitleaks(pause)
	cmd, _, stderr := c.command("push", "--atomic", "origin", "HEAD:refs/heads/newfoo/bar", "HEAD:refs/heads/also")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, began)
	relaytest.Git(t, s.upstream, "update-ref", "refs/heads/newfoo", "main")
	if got := s.relay("sync", "o/r"); got.exit != 0 {
		t.Fatalf("sync = %+v", got)
	}
	touch(t, release)

	err := cmd.Wait()

	if err == nil || !strings.Contains(stderr.String(), "the upstream changed (non-fast-forward)") {
		t.Errorf("push = %v, want it refused as a race\n%s", err, stderr)
	}
	if got := objectAt(t, s.upstream, "refs/heads/agents"); got != "" {
		t.Errorf("the upstream got %s", got)
	}
}

func TestPushNeverSentSaysWhy(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	// Once vetted, the relay's refs cannot be read, and Git's reason holds a
	// phrase bd would retry on.
	s.gitleaks("printf 'fetch first\\n' > " + quote(filepath.Join(s.repo, "packed-refs")))

	_, stderr := c.refused("push refused: refs/heads/x: ", "push", "origin", "HEAD:refs/heads/x")

	if !strings.Contains(stderr, "packed-refs") {
		t.Errorf("the push does not say why it was never sent:\n%s", stderr)
	}
	for _, unwanted := range []string{"did not confirm", "push refused: o/r:"} {
		if strings.Contains(stderr, unwanted) {
			t.Errorf("the push says %q:\n%s", unwanted, stderr)
		}
	}
	if retryPhrases.MatchString(stderr) {
		t.Errorf("the push makes bd sync retry:\n%s", stderr)
	}
	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
		t.Errorf("the upstream got %s", got)
	}
	if _, err := os.Stat(filepath.Join(s.repo, "relay-outage")); err == nil {
		t.Error("a push that was never sent was recorded as an outage of the upstream")
	}
}

func TestPushReadsTheRefsUnderTheLock(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	began, release := s.pauseListingInstalledRefs()
	pushed := c.start("push", "origin", "HEAD:refs/heads/x")
	waitFor(t, began)
	if err := s.lockWithin(200 * time.Millisecond); !errors.Is(err, gitrepo.ErrLocked) {
		t.Errorf("while the installed refs are listed, locking = %v, want ErrLocked", err)
	}
	relaytest.Git(t, s.repo, "update-ref", "refs/heads/x", "main")
	touch(t, release)

	got := <-pushed

	if got.err == nil || !strings.Contains(got.stderr, "the upstream changed (non-fast-forward)") {
		t.Errorf("push = %v, want it refused as a race\n%s", got.err, got.stderr)
	}
	if held := objectAt(t, s.upstream, "refs/heads/agents/x"); held != "" {
		t.Errorf("the upstream got %s", held)
	}
}

// pauseListingInstalledRefs pauses the hook's Git before it lists the refs the
// repository holds. Git puts GIT_EXEC_PATH first on a hook's PATH.
func (s *server) pauseListingInstalledRefs() (began, release string) {
	s.t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		s.t.Fatal(err)
	}
	pause, began, release := s.pausing()
	relaytest.WriteScript(s.t, s.path("exec", "git"),
		"case \"$*\" in *for-each-ref*' refs/heads refs/tags refs/dolt')\n"+pause+"\n;; esac\nexec "+quote(git)+` "$@"`)
	s.settings = append(s.settings, "GIT_EXEC_PATH="+s.path("exec"))
	s.writeShim()
	return began, release
}

// Git closes the objects of a push to all but the hook's user, which the hook
// undoes for the publisher.
func TestPushSharesTheQuarantineOnlyWhereThereIsRoom(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory closed to everyone")
	}
	tests := map[string]struct {
		moved bool
		want  string
	}{
		"no room": {true, "the upstream changed (non-fast-forward)"},
		"room":    {false, "push refused: refs/heads/x: nothing was sent: "},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			c := s.clone("worker-1")
			c.commit("work", "work\n")
			pause, began, release := s.pausing()
			s.gitleaks(pause)
			pushed := c.start("push", "origin", "HEAD:refs/heads/x")
			waitFor(t, began)
			quarantine, err := filepath.Glob(filepath.Join(s.repo, "objects", "*incoming*"))
			if err != nil || len(quarantine) != 1 {
				t.Fatalf("quarantine = %q, %v", quarantine, err)
			}
			// Sharing cannot walk into it.
			if err := os.Mkdir(filepath.Join(quarantine[0], "closed"), 0); err != nil {
				t.Fatal(err)
			}
			if test.moved {
				relaytest.Git(t, s.repo, "update-ref", "refs/heads/x", "main")
			}
			touch(t, release)

			got := <-pushed

			if got.err == nil || !strings.Contains(got.stderr, test.want) {
				t.Errorf("push = %v, want it refused with %q\n%s", got.err, test.want, got.stderr)
			}
			if strings.Contains(got.stderr, "did not confirm") {
				t.Errorf("a push that was never sent is called unconfirmed:\n%s", got.stderr)
			}
			if held := objectAt(t, s.upstream, "refs/heads/agents/x"); held != "" {
				t.Errorf("the upstream got %s", held)
			}
		})
	}
}

// OWNER/REPO means the directory OWNER/REPO.git: o/local and o/local.git are two
// repositories, and a client's path loses one .git at most.
func TestOneNameOneDirectory(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("user-1")
	head := c.commit("work", "work\n")
	dirs := map[string]string{"o/local": s.newRepo("o/local"), "o/local.git": s.newRepo("o/local.git")}
	for repo, dir := range dirs {
		branch := "for-" + filepath.Base(dir)
		address := "user-1@relay:" + repo + ".git"
		c.git("push", "-q", address, "HEAD:refs/heads/"+branch)
		if got := objectAt(t, dir, "refs/heads/"+branch); got != head {
			t.Errorf("a push to %s left %s without it", address, dir)
		}
		if got, want := c.git("ls-remote", address), head+"\trefs/heads/"+branch; got != want {
			t.Errorf("ls-remote %s = %q, want %q", address, got, want)
		}
		for _, command := range []string{"sync", "status"} {
			if got := s.relay(command, repo); got.exit != 0 {
				t.Errorf("%s %s = %+v", command, repo, got)
			}
		}
		pattern := "refs/dolt/" + filepath.Base(dir)
		if got := s.relay("policy", repo, "--add", pattern); got.exit != 0 {
			t.Errorf("policy %s = %+v", repo, got)
		}
		if got := relaytest.Git(t, dir, "config", "--file", "publish-policy", "--get-all", "worker.publishRef"); got != pattern {
			t.Errorf("%s has the policy %q", dir, got)
		}
	}
}

// Git reads a path without .git as the directory of that name before the .git one.
func TestServeGivesGitTheDirectoryItChecked(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	relaytest.NewBare(t, filepath.Join(s.root, "o", "r"))

	got := s.clone("worker-1").git("ls-remote", "worker-1@relay:o/r", "refs/heads/main")

	if want := objectAt(t, s.upstream, "refs/heads/main") + "\trefs/heads/main"; got != want {
		t.Errorf("ls-remote o/r = %q, want %q", got, want)
	}
}

var refreshLine = regexp.MustCompile(`last refresh: \d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ\n`)

func TestStatus(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.optIn("refs/dolt/data")
	s.optIn("refs/dolt/beads/")
	relaytest.Git(t, s.upstream, "update-ref", "refs/heads/dev", "main")
	const policy = "allow refs/dolt/data\nallow refs/dolt/beads/\nprotect .github\n"
	status := func(want string) served {
		t.Helper()
		got := s.relay("status", "O/R")
		if out := refreshLine.ReplaceAllString(got.stdout, "last refresh: then\n"); got.exit != 0 || out != want {
			t.Errorf("status = %+v, want exit 0 and %q", got, want)
		}
		return got
	}

	got := status(policy + "last refresh: never\ndiffers refs/heads/dev\ndiffers refs/heads/main\n")
	if managed := objectAt(t, s.repo, "refs/heads"); got.stderr != "" || managed != "" {
		t.Errorf("status said %q and installed %q", got.stderr, managed)
	}

	if got := s.relay("sync"); got.exit != 0 {
		t.Fatalf("sync = %+v", got)
	}
	status(policy + "last refresh: then\nsame refs/heads/dev\nsame refs/heads/main\n")

	s.upstreamCommit("added")
	relaytest.Git(t, s.repo, "update-ref", "refs/heads/extra", "refs/heads/dev")
	status(policy + "last refresh: then\nsame refs/heads/dev\ndiffers refs/heads/extra\ndiffers refs/heads/main\n")

	if err := os.Rename(s.upstream, s.upstream+".away"); err != nil {
		t.Fatal(err)
	}
	// The last fetch saw the commit the status above found.
	got = status(policy + "last refresh: then\nsame refs/heads/dev\ndiffers refs/heads/extra\ndiffers refs/heads/main\n")
	if !strings.Contains(got.stderr, "cannot reach the upstream") {
		t.Errorf("status with the upstream down warned %q", got.stderr)
	}

	plain := s.newRepo("o/plain")
	relaytest.Git(t, plain, "fetch", "-q", s.upstream+".away", "main:refs/heads/kept")
	if got := s.relay("status", "o/plain"); got.exit != 0 || got.stdout != "protect .github\nlast refresh: never\n" || got.stderr != "" {
		t.Errorf("status of a repo without an upstream = %+v", got)
	}
}

func TestPolicy(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	allowed := func() string {
		t.Helper()
		return relaytest.Git(t, s.repo, "config", "--file", filepath.Join(s.repo, "publish-policy"),
			"--get-all", "worker.publishRef")
	}

	got := s.relay("policy", "O/R", "--add", "refs/dolt/data", "--add", "refs/dolt/beads/")
	if got.exit != 0 || got.stdout != "" || got.stderr != "" || allowed() != "refs/dolt/data\nrefs/dolt/beads/" {
		t.Errorf("policy --add = %+v, allowing %q", got, allowed())
	}
	got = s.relay("policy", "o/r", "--remove", "refs/dolt/data", "--add", "refs/dolt/x")
	if got.exit != 0 || allowed() != "refs/dolt/beads/\nrefs/dolt/x" {
		t.Errorf("policy --remove = %+v, allowing %q", got, allowed())
	}
	got = s.relay("policy", "o/r", "--add", "refs/tags/v1")
	if got.exit != 1 || !strings.Contains(got.stderr, "unsupported publish ref: refs/tags/v1") {
		t.Errorf("policy --add of a tag = %+v", got)
	}
}

func TestPushToAProtectedPath(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	change := func(branch, path string) {
		t.Helper()
		c.git("checkout", "-q", "-B", branch, "origin/main")
		file := filepath.Join(c.dir, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(branch+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		c.git("add", path)
		c.git("commit", "-q", "-m", branch)
	}
	policy := func(args ...string) {
		t.Helper()
		if got := s.relay(append([]string{"policy", "o/r"}, args...)...); got.exit != 0 {
			t.Fatalf("policy %q = %+v", args, got)
		}
	}

	change("workflow", ".github/workflows/ci.yml")
	c.refused("push refused: workflow changes .github, a protected path", "push", "origin", "workflow")
	change("infra", "infra/main.tf")
	c.git("push", "-q", "origin", "infra")

	policy("--protect", "infra/", "--unprotect", ".github")
	c.git("push", "-q", "origin", "workflow")
	change("more-infra", "infra/more.tf")
	c.refused("push refused: more-infra changes infra, a protected path", "push", "origin", "more-infra")
}

// A branch from before the upstream moved a file into .github/ edits it at its
// old path, and GitHub's merge of the two carries the edit into .github/.
func TestPushThatAMergeCarriesIntoAProtectedPath(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	upstream := relaytest.NewWork(t)
	upstream.Git(t, "pull", "-q", s.upstream, "main")
	workflow := strings.Repeat("a step\n", 20)
	upstream.Commit(t, "workflow", map[string]string{"ci.yml": workflow})
	upstream.Git(t, "push", "-q", s.upstream, "main")
	c.git("fetch", "-q")
	c.git("checkout", "-q", "-b", "edit", "origin/main")
	c.commit("ci.yml", workflow+"another step\n")
	c.git("checkout", "-q", "-b", "other", "origin/main")
	c.commit("other", "x\n")

	if err := os.MkdirAll(filepath.Join(upstream.Dir, ".github"), 0o755); err != nil {
		t.Fatal(err)
	}
	upstream.Git(t, "mv", "ci.yml", ".github/ci.yml")
	upstream.Commit(t, "move", nil)
	upstream.Git(t, "push", "-q", s.upstream, "main")

	c.refused("push refused: edit changes .github, a protected path, once merged into main", "push", "origin", "edit")
	c.git("push", "-q", "origin", "other")
}
