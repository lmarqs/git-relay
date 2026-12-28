package checks

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// A made-up token, in two parts so that no scanner takes this file for a leak.
const secret = "token = ghp_" + "x7Kq2mVt9RzL4wPc8NbY3sHd6FgJ1aUe5TiQ"

// Found before a test hides the HOME that mise is configured in.
var gitleaks, jq = installed("gitleaks"), installed("jq")

func installed(program string) string {
	path, err := exec.Command("mise", "which", program).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(path))
}

type scanned struct {
	repo string
	work *relaytest.Work
	base string
}

// newScanned makes a repository whose upstream has base on main, and the work tree
// that pushes to it.
func newScanned(t *testing.T) scanned {
	t.Helper()
	if gitleaks == "" || jq == "" {
		t.Fatal("mise has no gitleaks or no jq; run mise install")
	}
	t.Setenv("PATH", strings.Join([]string{filepath.Dir(gitleaks), filepath.Dir(jq), os.Getenv("PATH")}, ":"))
	relaytest.Isolate(t)
	s := scanned{repo: relaytest.NewBare(t, filepath.Join(t.TempDir(), "repo.git")), work: relaytest.NewWork(t)}
	s.base = s.work.Commit(t, "base", map[string]string{"c.txt": "base\n"})
	s.setUpstream(t, s.base)
	return s
}

func (s scanned) setUpstream(t *testing.T, commit string) {
	t.Helper()
	s.work.Git(t, "push", "--quiet", "--force", s.repo, commit+":refs/relay/heads/main")
}

func (s scanned) push(t *testing.T, commit string) {
	t.Helper()
	s.work.Git(t, "push", "--quiet", s.repo, commit+":refs/heads/pushed")
}

func (s scanned) scan(t *testing.T, commit string, env ...string) ([]relay.Finding, error) {
	t.Helper()
	return s.scanWithin(t, time.Minute, commit, env...)
}

func (s scanned) scanWithin(t *testing.T, limit time.Duration, commit string, env ...string) ([]relay.Finding, error) {
	t.Helper()
	script, err := filepath.Abs("../../examples/checks/gitleaks")
	if err != nil {
		t.Fatal(err)
	}
	pushed := relay.Range{New: commit, Except: []string{"refs/relay/heads/*"}}
	env = append(env, "GIT_RELAY_REVISIONS="+strings.Join(pushed.Revisions(), " "))
	example := check(script)
	example.Timeout = limit
	return Run(t.Context(), example, s.repo, env)
}

// wantSecret expects one finding, at path as gitleaks reports it.
func (s scanned) wantSecret(t *testing.T, commit, path string) {
	t.Helper()
	findings, err := s.scan(t, commit)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want one", findings)
	}
	found := findings[0]
	if found.Rule != "github-pat" || found.Path != path || found.Commit != commit ||
		!strings.HasPrefix(found.ID, commit+":"+path+":github-pat:") {
		t.Errorf("finding = %+v, want github-pat in %s of %s", found, path, commit)
	}
}

func TestGitleaksExample(t *testing.T) {
	t.Run("a secret", func(t *testing.T) {
		s := newScanned(t)
		leak := s.work.Commit(t, "leak", map[string]string{"s.txt": secret})
		s.push(t, leak)
		s.wantSecret(t, leak, "s.txt")
	})
	t.Run("a secret that a later commit removes", func(t *testing.T) {
		s := newScanned(t)
		leak := s.work.Commit(t, "leak", map[string]string{"s.txt": secret})
		s.push(t, s.work.Commit(t, "remove", map[string]string{"s.txt": "none"}))
		s.wantSecret(t, leak, "s.txt")
	})
	t.Run("a clean range after the upstream's secret", func(t *testing.T) {
		s := newScanned(t)
		s.setUpstream(t, s.work.Commit(t, "leak", map[string]string{"s.txt": secret}))
		next := s.work.Commit(t, "clean", map[string]string{"c.txt": "clean\n"})
		s.push(t, next)
		if findings, err := s.scan(t, next); err != nil || len(findings) > 0 {
			t.Errorf("findings = %+v, %v; want none", findings, err)
		}
	})
	t.Run("a secret only a merge resolution adds", func(t *testing.T) {
		s := newScanned(t)
		main := s.work.Commit(t, "main", map[string]string{"c.txt": "main\n"})
		s.setUpstream(t, main)
		s.work.Git(t, "checkout", "--quiet", "--detach", s.base)
		s.work.Commit(t, "feature", map[string]string{"c.txt": "feature\n"})
		s.work.Git(t, "merge", "--quiet", "--no-ff", "--no-commit", "-s", "ours", main)
		resolved := s.work.Commit(t, "resolve", map[string]string{"c.txt": secret})
		s.push(t, resolved)
		// gitleaks 8.30.1 leaves the b/ of Git's diff on the path of a conflict.
		s.wantSecret(t, resolved, "b/c.txt")
	})
	t.Run("a secret in a root commit", func(t *testing.T) {
		s := newScanned(t)
		s.work.Git(t, "checkout", "--quiet", "--orphan", "unrelated")
		s.work.Git(t, "rm", "--quiet", "-r", "--force", ".")
		root := s.work.Commit(t, "root", map[string]string{"s.txt": secret})
		s.push(t, root)
		// The server's configuration may hide the changes of a root commit.
		relaytest.Git(t, s.repo, "config", "log.showRoot", "false")
		s.wantSecret(t, root, "s.txt")
	})
	t.Run("a secret marked as allowed", func(t *testing.T) {
		s := newScanned(t)
		leak := s.work.Commit(t, "leak", map[string]string{"s.txt": secret + " # gitleaks:allow"})
		s.push(t, leak)
		s.wantSecret(t, leak, "s.txt")
	})
	t.Run("a secret in quarantine", func(t *testing.T) {
		s := newScanned(t)
		leak := s.work.Commit(t, "leak", map[string]string{"s.txt": secret})
		quarantine(t, s.repo, s.work)
		s.wantSecret(t, leak, "s.txt")
	})
}

func TestGitleaksExampleRefuses(t *testing.T) {
	needed := []string{"git", "gitleaks", "jq", "tee", "wc"}
	for _, missing := range []string{"gitleaks", "jq"} {
		t.Run(missing+" is missing", func(t *testing.T) {
			s := newScanned(t)
			s.push(t, s.work.Commit(t, "clean", map[string]string{"c.txt": "clean\n"}))
			path := t.TempDir()
			for _, program := range needed {
				if program != missing {
					link(t, program, path)
				}
			}
			findings, err := s.scan(t, "refs/heads/pushed", "PATH="+path)
			wantRefusal(t, findings, err, missing+": command not found")
		})
	}
	t.Run("the Git that gitleaks runs fails", func(t *testing.T) {
		s := newScanned(t)
		path := t.TempDir()
		relaytest.WriteScript(t, filepath.Join(path, "git"), "echo 'fatal: unable to read blob' >&2; exit 128")
		findings, err := s.scan(t, s.base, "PATH="+path+":"+os.Getenv("PATH"))
		wantRefusal(t, findings, err, "[git] fatal: unable to read blob\n")
	})
	for name, fake := range map[string]struct{ script, want string }{
		"gitleaks writes only a newline to standard error": {"echo '[]'; echo >&2", "exit status 1"},
		"gitleaks fails and says nothing":                  {"echo '[]'; exit 3", "exit status 3"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newScanned(t)
			path := t.TempDir()
			relaytest.WriteScript(t, filepath.Join(path, "gitleaks"), fake.script)
			findings, err := s.scan(t, s.base, "PATH="+path+":"+os.Getenv("PATH"))
			wantRefusal(t, findings, err, fake.want)
		})
	}
	t.Run("gitleaks never ends", func(t *testing.T) {
		s := newScanned(t)
		path, temporary := t.TempDir(), t.TempDir()
		relaytest.WriteScript(t, filepath.Join(path, "gitleaks"), "echo 'scan stuck' >&2; exec sleep 60")
		findings, err := s.scanWithin(t, 2*time.Second, s.base,
			"PATH="+path+":"+os.Getenv("PATH"), "TMPDIR="+temporary)
		wantRefusal(t, findings, err, "did not finish in 2s: scan stuck")
		if err != nil && strings.Count(err.Error(), "scan stuck") != 1 {
			t.Errorf("error = %v, want what gitleaks said once", err)
		}
		if left, readErr := os.ReadDir(temporary); readErr != nil || len(left) > 0 {
			t.Errorf("left in TMPDIR = %v, %v; want nothing", left, readErr)
		}
	})
	t.Run("the commit is not there", func(t *testing.T) {
		s := newScanned(t)
		findings, err := s.scan(t, strings.Repeat("1", 40))
		wantRefusal(t, findings, err, "bad object")
	})
}

func link(t *testing.T, program, dir string) {
	t.Helper()
	path, err := exec.LookPath(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, filepath.Join(dir, program)); err != nil {
		t.Fatal(err)
	}
}
