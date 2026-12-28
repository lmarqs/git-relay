package relaytest_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relaytest"
)

// The hooks are put there after git-serve has checked its own, by what it hands
// the push over to: the client decides how long the time from there to the hook is.
func TestAPushRunsNoHookOfTheRepository(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"relay-hooks", "hooks"} {
		for _, hook := range []string{"pre-receive", "update", "post-receive", "reference-transaction"} {
			t.Run(dir+"/"+hook, func(t *testing.T) {
				t.Parallel()
				s := newServer(t)
				ran := s.path("ran")
				relaytest.WriteScript(t, s.path("planted"), ": > "+quote(ran))
				path := filepath.Join(s.repo, dir, hook)
				relaytest.WriteScript(t, s.path("shell"), fmt.Sprintf(
					"mkdir -p %s && ln -sf %s %s || exit\nexec %s \"$@\"",
					quote(filepath.Dir(path)), quote(s.path("planted")), quote(path), quote(gitShell)))
				s.settings = append(s.settings, "relay.gitShell="+s.path("shell"))
				s.writeShim()
				c := s.clone("worker-1")
				head := c.commit("work", "work\n")

				c.refused("push refused: main: a push may only write to agents/ on GitHub", "push", "origin", "HEAD:refs/heads/main")
				c.git("push", "-q", "origin", "HEAD:refs/heads/x")

				if _, err := os.Lstat(path); err != nil {
					t.Fatalf("no hook was planted: %v", err)
				}
				if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the push ran %s/%s of the repository: %v", dir, hook, err)
				}
				if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != head {
					t.Errorf("the upstream has %q, want %q", got, head)
				}
			})
		}
	}
}

func TestAPushNeedsOurHook(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(t *testing.T, s *server, hook string){
		"no link":      func(*testing.T, *server, string) {},
		"no directory": func(t *testing.T, s *server, _ string) { remove(t, s.hooksDir()) },
		"a link to an older program": func(t *testing.T, s *server, _ string) {
			older := s.path("older")
			relaytest.WriteScript(t, older, "exit 0")
			linkHook(t, s.hooksDir(), older)
		},
		"a link to a missing program": func(t *testing.T, s *server, _ string) { linkHook(t, s.hooksDir(), s.path("gone")) },
		"another program":             func(t *testing.T, _ *server, hook string) { relaytest.WriteScript(t, hook, "exit 0") },
		"a file that does not run":    func(t *testing.T, _ *server, hook string) { touch(t, hook) },
		"a directory":                 func(t *testing.T, _ *server, hook string) { relaytest.NewBare(t, hook) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newServer(t)
			c := s.clone("worker-1")
			c.commit("work", "work\n")
			hook := filepath.Join(s.hooksDir(), "pre-receive")
			remove(t, hook)
			spoil(t, s, hook)
			before := allRefs(t, s.repo)

			_, stderr := c.refused("push refused: o/r: the server's pre-receive hook is not git-relay's; ask the server's owner\n",
				"push", "origin", "HEAD:refs/heads/x")

			if strings.Contains(stderr, s.dir) {
				t.Errorf("the client was told a path of the server:\n%s", stderr)
			}
			if got := allRefs(t, s.repo); got != before {
				t.Errorf("the repo holds\n%s\nwant\n%s", got, before)
			}
			if got := objectAt(t, s.upstream, "refs/heads/agents/x"); got != "" {
				t.Errorf("the upstream has %q", got)
			}
			// A fetch runs no hook.
			c.git("fetch", "-q")
		})
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func TestARequestMakesNoHook(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	c := s.clone("worker-1")
	c.commit("work", "work\n")
	c.git("push", "-q", "origin", "HEAD:refs/heads/x")

	if _, err := os.Lstat(hooks(s.repo)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after a clone and a push, the repository has hooks: %v", err)
	}
	if entries, err := os.ReadDir(s.hooksDir()); err != nil || len(entries) != 1 {
		t.Errorf("%s holds %v, %v, want the link alone", s.hooksDir(), entries, err)
	}
}
