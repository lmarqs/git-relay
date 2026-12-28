package relaytest_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/publisher"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

const notReached = "not on this server, and the GitHub App cannot reach it; ask the server's owner to add it\n"

// gitHub stands in for GitHub and the daemon's App, so that nothing reaches the
// network: the server's Git reads https://github.com/ from a local directory.
type gitHub struct {
	s   *server
	dir string
	// asked counts the read logins the daemon was asked for.
	asked atomic.Int32
}

// newGitHub serves the server's requests from a daemon that logs in with read,
// or, when read is nil, with a token for each repository that is there.
func (s *server) newGitHub(read publisher.LogIn) *gitHub {
	s.t.Helper()
	g := &gitHub{s: s, dir: s.path("github")}
	if read == nil {
		read = func(_ context.Context, url string) (relay.Login, error) {
			if !g.has(url) {
				return relay.Login{Host: "github.com"}, nil
			}
			return token()
		}
	}
	s.settings = append(s.settings, "GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=url.file://"+g.dir+"/.insteadOf", "GIT_CONFIG_VALUE_0=https://github.com/")
	s.serveFromHere(&publisher.Server{
		ReadLogin: func(ctx context.Context, url string) (relay.Login, error) {
			g.asked.Add(1)
			return read(ctx, url)
		},
		PushLogin: func(context.Context, string) (relay.Login, error) { return token() },
	})
	return g
}

func token() (relay.Login, error) {
	return relay.Login{Host: "github.com", User: "x-access-token", Token: "made-up"}, nil
}

func (g *gitHub) path(url string) string {
	return filepath.Join(g.dir, strings.TrimPrefix(url, "https://github.com/")+".git")
}

func (g *gitHub) has(url string) bool {
	_, err := os.Stat(g.path(url))
	return err == nil
}

// newRepo makes the GitHub repository name, with the branches main and dev.
func (g *gitHub) newRepo(name string) string {
	g.s.t.Helper()
	repo := relaytest.NewBare(g.s.t, g.path("https://github.com/"+name))
	seed := relaytest.NewWork(g.s.t)
	seed.Commit(g.s.t, "initial", map[string]string{"file": name + "\n"})
	seed.Git(g.s.t, "push", "-q", repo, "main", "main:dev")
	return repo
}

// everything lists what is below the git root.
func (s *server) everything() []string {
	s.t.Helper()
	var paths []string
	err := filepath.WalkDir(s.root, func(path string, _ fs.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return paths
}

func (s *server) unchanged(before []string) {
	s.t.Helper()
	if after := s.everything(); !slices.Equal(after, before) {
		s.t.Errorf("the root holds %q, want %q", after, before)
	}
}

func TestACloneAddsARepository(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	up := g.newRepo("acme/api")
	clone := func() *client {
		c := &client{t: t, s: s, dir: t.TempDir(), home: t.TempDir(), actor: "worker-1"}
		c.git("clone", "-q", "worker-1@relay:acme/api.git", ".")
		return c
	}

	first := clone()

	for _, branch := range []string{"main", "dev"} {
		if got, want := first.git("rev-parse", "origin/"+branch), objectAt(t, up, "refs/heads/"+branch); got != want {
			t.Errorf("origin/%s = %q, want %q", branch, got, want)
		}
	}
	// Only a repository on the server passes now.
	s.writePolicy("repos/closed.rego",
		"package relay.repos\n\ndeny contains \"closed\" if not input.on_server\n")
	clone()
}

func TestAPushAddsARepository(t *testing.T) {
	// The daemon's Git takes nothing from its environment but PATH, and runs in
	// this process: no t.Parallel.
	s := newServer(t)
	g := s.newGitHub(nil)
	up := g.newRepo("acme/api")
	c := s.clone("worker-1")
	head := c.commit("work", "work\n")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	relaytest.WriteScript(t, s.path("daemon", "git"), "exec "+quote(git)+
		" -c "+quote("url.file://"+g.dir+"/.insteadOf=https://github.com/")+` "$@"`)
	t.Setenv("PATH", s.path("daemon")+string(os.PathListSeparator)+os.Getenv("PATH"))

	c.git("push", "-q", "worker-1@relay:acme/api", "HEAD:refs/heads/x")

	if got := objectAt(t, up, "refs/heads/agents/x"); got != head {
		t.Errorf("the upstream has %q, want %q", got, head)
	}
}

func TestARefusedAdditionAsksTheDaemonNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	g.newRepo("other/api")
	before := s.everything()

	for command, verb := range map[string]string{
		"git-upload-pack 'other/api'":  "fetch refused",
		"git-receive-pack 'other/api'": "push refused",
	} {
		got := s.serve(command, s.fakeShell())
		want := verb + ": other/api: only repositories below acme/ are added on first use\n"
		if got.exit != 1 || got.stdout != "" || got.stderr != want {
			t.Errorf("%s = %+v, want %q", command, got, want)
		}
	}

	if asked := g.asked.Load(); asked != 0 {
		t.Errorf("the daemon was asked %d times", asked)
	}
	s.unchanged(before)
}

func TestARepositoryThatCannotBeAddedLeavesNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		read publisher.LogIn
		want string
	}{
		// What the daemon's App answers where it is not installed, or there is none,
		// though GitHub would show a public repository to anyone.
		"the App is not installed": {
			read: func(context.Context, string) (relay.Login, error) { return relay.Login{Host: "github.com"}, nil },
			want: notReached,
		},
		// The App is installed on no repository that is not there.
		"GitHub does not have it": {want: notReached},
		"GitHub is out of reach": {
			read: func(context.Context, string) (relay.Login, error) { return relay.Login{}, relay.ErrUnreachable },
			want: "cannot reach the upstream; try again later\n",
		},
		"the download fails": {
			read: func(context.Context, string) (relay.Login, error) { return token() },
			want: "cannot reach the upstream; try again later\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			g := s.newGitHub(c.read)
			if name == "the App is not installed" {
				g.newRepo("acme/api")
			}
			before := s.everything()

			for command, verb := range map[string]string{
				"git-upload-pack 'acme/api'":  "fetch refused: acme/api: ",
				"git-receive-pack 'acme/api'": "push refused: acme/api: ",
			} {
				got := s.serve(command, s.fakeShell())
				if got.exit != 1 || got.stdout != "" || got.stderr != verb+c.want {
					t.Errorf("%s = %+v, want %q", command, got, verb+c.want)
				}
			}

			s.unchanged(before)
		})
	}
}

func TestAStoppedFirstDownloadLeavesNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	g.newRepo("acme/api")
	before := s.everything()
	setting, began, _ := s.pausingGit()
	cmd, _, _ := s.serveCommand("git-upload-pack 'acme/api'", setting)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, began)

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}

	if err := cmd.Wait(); err == nil {
		t.Error("serve succeeded")
	}
	s.unchanged(before)
}

func TestEverySpellingAddsOneRepository(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	g.newRepo("acme/api")
	shell := s.fakeShell()

	for _, path := range []string{"Acme/API.git", "acme/api", "ACME/api"} {
		got := s.serve("git-upload-pack '"+path+"'", shell)
		if want := ran("git-upload-pack 'acme/api.git'"); got.exit != 0 || got.shell() != want || got.stderr != "" {
			t.Errorf("%s = %+v, want %q", path, got, want)
		}
	}

	repos, err := filepath.Glob(filepath.Join(s.root, "[aA]*", "*"))
	if want := []string{filepath.Join(s.root, "acme", "api.git")}; err != nil || !slices.Equal(repos, want) {
		t.Errorf("the root holds %q, %v, want %q", repos, err, want)
	}
}

// The Kelvin sign lowers into k, and would name a repository that is there.
func TestANameOutsideASCIIAsksNobody(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	s.newRepo("acme/kit")
	s.writePolicy("repos/closed.rego", "package relay.repos\n\ndeny contains \"asked\" if true\n")
	before := s.everything()

	got := s.serve("git-upload-pack 'acme/\u212Ait'", s.fakeShell())

	want := "git-serve: acme/\u212Ait: no such repository; name it as OWNER/REPO\n"
	if got.exit != 1 || got.stdout != "" || got.stderr != want {
		t.Errorf("serve = %+v, want %q", got, want)
	}
	if asked := g.asked.Load(); asked != 0 {
		t.Errorf("the daemon was asked %d times", asked)
	}
	s.unchanged(before)
}

func TestTheFirstDownloadUsesTheLoginThatWasChecked(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	var mu sync.Mutex
	// Whether the repository was in place at each question.
	var placed []bool
	g := s.newGitHub(func(context.Context, string) (relay.Login, error) {
		mu.Lock()
		defer mu.Unlock()
		_, err := os.Stat(filepath.Join(s.root, "acme", "api.git"))
		placed = append(placed, err == nil)
		if len(placed) == 1 {
			return token()
		}
		return relay.Login{Host: "github.com"}, nil
	})
	g.newRepo("acme/api")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	calls := s.path("calls")
	// Not echo, which would split the credential helper's \n into two lines.
	relaytest.WriteScript(t, s.path("bin", "git"), `printf '%s\n' "token=${GIT_RELAY_TOKEN-} $*" >>`+
		quote(calls)+"\nexec "+quote(git)+` "$@"`)

	got := s.serve("git-upload-pack 'acme/api'", s.fakeShell(),
		"PATH="+s.path("bin")+string(os.PathListSeparator)+os.Getenv("PATH"))

	if got.exit != 0 || got.stderr != "" {
		t.Fatalf("serve = %+v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []bool{false, true}; !slices.Equal(placed, want) {
		t.Errorf("in place at each question: %v, want %v", placed, want)
	}
	log, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	var downloads int
	for _, call := range strings.Split(string(log), "\n") {
		if strings.Contains(call, "/.adding-") &&
			(strings.Contains(call, " ls-remote ") || strings.Contains(call, " fetch ")) {
			downloads++
			if !strings.HasPrefix(call, "token=made-up ") {
				t.Errorf("downloaded without the checked token: %s", call)
			}
		}
	}
	if downloads != 2 {
		t.Errorf("%d downloading calls, want ls-remote and fetch:\n%s", downloads, log)
	}
}

func TestArchiveAddsNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	g.newRepo("acme/api")
	before := s.everything()

	got := s.serve("git-upload-archive 'Acme/api'", s.fakeShell())

	if want := "git-serve: acme/api: git archive is refused\n"; got.exit != 1 || got.stderr != want {
		t.Errorf("serve = %+v, want %q", got, want)
	}
	if asked := g.asked.Load(); asked != 0 {
		t.Errorf("the daemon was asked %d times", asked)
	}
	s.unchanged(before)
}

func TestClonesAtOnceAddOneRepository(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	var reaching sync.WaitGroup
	reaching.Add(2)
	both := make(chan struct{})
	go func() { reaching.Wait(); close(both) }()
	var calls atomic.Int32
	// The first two questions, one of each clone, are answered once both are
	// asked: neither clone has added the repository by then.
	g := s.newGitHub(func(context.Context, string) (relay.Login, error) {
		if calls.Add(1) <= 2 {
			reaching.Done()
			select {
			case <-both:
			case <-time.After(10 * time.Second):
				t.Error("the second clone did not ask")
			}
		}
		return token()
	})
	g.newRepo("acme/api")

	var clones []<-chan outcome
	for range 2 {
		c := &client{t: t, s: s, dir: t.TempDir(), home: t.TempDir(), actor: "worker-1"}
		clones = append(clones, c.start("clone", "-q", "worker-1@relay:acme/api", "."))
	}

	for _, clone := range clones {
		if got := <-clone; got.err != nil {
			t.Errorf("clone = %v\n%s", got.err, got.stderr)
		}
	}
	added, err := filepath.Glob(filepath.Join(s.root, "*", "api.git"))
	if err != nil || len(added) != 1 {
		t.Errorf("the root holds %q, %v", added, err)
	}
	if left, _ := filepath.Glob(filepath.Join(s.root, ".adding-*")); len(left) != 0 {
		t.Errorf("left %q", left)
	}
}
