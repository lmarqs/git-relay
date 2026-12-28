package relaytest_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

const linkedRefusal = ": cannot open the repository; ask the server's owner\n"

// links puts in the root links to o/r and its owner, and to a repository and an
// owner outside the root, and returns the name that each serves under.
func (s *server) links() (names []string) {
	s.t.Helper()
	outside := relaytest.NewBare(s.t, s.path("outside", "r.git"))
	relaytest.Git(s.t, outside, "fetch", "-q", s.upstream, "main:refs/heads/main")
	for path, target := range map[string]string{
		"inside": "o", "outside": filepath.Dir(outside), "o/inside.git": "r.git", "o/outside.git": outside,
	} {
		if err := os.Symlink(target, filepath.Join(s.root, path)); err != nil {
			s.t.Fatal(err)
		}
	}
	return []string{"inside/r", "outside/r", "o/inside", "o/outside"}
}

func TestALinkedRepositoryIsNotServed(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	names := s.links()
	c := s.clone("user-1")
	c.commit("work", "work\n")
	before := map[string]string{}
	for _, repo := range []string{s.repo, s.upstream, s.path("outside", "r.git")} {
		before[repo] = allRefs(t, repo)
	}

	for _, name := range names {
		address := "user-1@relay:" + name + ".git"
		stdout, stderr := c.refused("fetch refused: "+name+linkedRefusal, "ls-remote", address)
		if stdout != "" {
			t.Errorf("ls-remote %s showed %q", name, stdout)
		}
		_, pushed := c.refused("push refused: "+name+linkedRefusal, "push", address, "HEAD:refs/heads/x")
		if strings.Contains(stderr+pushed, s.dir) {
			t.Errorf("%s: the client was told a path of the server:\n%s%s", name, stderr, pushed)
		}
	}

	for repo, refs := range before {
		if got := allRefs(t, repo); got != refs {
			t.Errorf("%s holds\n%s\nwant\n%s", repo, got, refs)
		}
	}
	c.git("ls-remote", "origin")
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")
}

func TestAFirstUseBelowALinkAddsNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	outside := s.path("outside")
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(s.root, "acme")); err != nil {
		t.Fatal(err)
	}
	g.newRepo("acme/api")
	before := s.everything()

	for command, verb := range map[string]string{
		"git-upload-pack 'acme/api'":  "fetch refused: acme/api",
		"git-receive-pack 'acme/api'": "push refused: acme/api",
	} {
		got := s.serve(command, s.fakeShell())
		if got.exit != 1 || got.stdout != "" || got.stderr != verb+linkedRefusal {
			t.Errorf("%s = %+v, want %q", command, got, verb+linkedRefusal)
		}
	}

	if asked := g.asked.Load(); asked != 0 {
		t.Errorf("the daemon was asked %d times", asked)
	}
	s.unchanged(before)
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Errorf("the link's target holds %v, %v, want nothing", entries, err)
	}
}

func TestAFirstUseBelowARealOwnerIgnoresALinkOfAnotherCase(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	g.newRepo("acme/api")
	outside := s.path("outside")
	for _, dir := range []string{outside, filepath.Join(s.root, "acme")} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(s.root, "Acme")); err == nil {
		t.Skip("the filesystem folds case, so no two entries differ only in case")
	}
	if err := os.Symlink(outside, filepath.Join(s.root, "Acme")); err != nil {
		t.Fatal(err)
	}

	got := s.serve("git-upload-pack 'acme/api'", s.fakeShell())

	if want := ran("git-upload-pack 'acme/api.git'"); got.exit != 0 || got.shell() != want || got.stderr != "" {
		t.Errorf("serve = %+v, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(s.root, "acme", "api.git")); err != nil {
		t.Error(err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Errorf("the link's target holds %v, %v, want nothing", entries, err)
	}
}

func TestAnArchiveOfALinkIsRefusedAsAnyOther(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	s.links()

	got := s.serve("git-upload-archive 'o/inside'", s.fakeShell())

	if want := "git-serve: o/inside: git archive is refused\n"; got.exit != 1 || got.stderr != want {
		t.Errorf("serve = %+v, want %q", got, want)
	}
}

func TestTheCommandsSayThatARepositoryIsALink(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for _, name := range s.links() {
		for _, command := range []string{"status", "sync"} {
			got := s.relay("repo", command, name)
			want := "git-relay repo " + command + ": " + name +
				": the repository or its owner's directory is a symbolic link, which git-relay does not serve\n"
			if got.exit != 1 || got.stdout != "" || got.stderr != want {
				t.Errorf("%s %s = %+v, want %q", command, name, got, want)
			}
		}
	}
	// Refreshing the repository outside the root would fail.
	relaytest.Git(t, s.path("outside", "r.git"), "config", "remote.github.url", "file://"+s.path("missing"))
	if got := s.relay("repo", "sync"); got.exit != 0 || got.stderr != "" {
		t.Errorf("sync = %+v", got)
	}
}

func TestALinkedRootIsServed(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	g := s.newGitHub(nil)
	g.newRepo("acme/api")
	if err := os.Rename(s.root, s.root+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("srv.real", s.root); err != nil {
		t.Fatal(err)
	}

	c := s.clone("worker-1")
	head := c.commit("work", "work\n")
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")
	c.git("ls-remote", "worker-1@relay:acme/api")

	if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != head {
		t.Errorf("the upstream has %q, want %q", got, head)
	}
	for _, name := range []string{"o/r", "acme/api"} {
		if got := s.relay("repo", "sync", name); got.exit != 0 {
			t.Errorf("sync %s = %+v", name, got)
		}
	}
	repos, err := filepath.Glob(filepath.Join(s.root+".real", "[ao]*", "*.git"))
	want := []string{filepath.Join(s.root+".real", "acme", "api.git"), filepath.Join(s.root+".real", "o", "r.git")}
	if err != nil || !slices.Equal(repos, want) {
		t.Errorf("the root holds %q, %v, want %q", repos, err, want)
	}
}
