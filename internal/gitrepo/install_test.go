package gitrepo

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// upstream is a local bare repository that a Repo takes for its upstream, and
// the work tree that fills it.
type upstream struct {
	dir  string
	work *relaytest.Work
}

func newUpstream(t *testing.T, r *Repo) upstream {
	t.Helper()
	u := upstream{dir: relaytest.NewBare(t, filepath.Join(t.TempDir(), "upstream.git")), work: relaytest.NewWork(t)}
	setUpstreamURL(t, r, u.dir)
	return u
}

func setUpstreamURL(t *testing.T, r *Repo, url string) {
	t.Helper()
	relaytest.Git(t, r.Path(), "config", "remote.github.url", url)
}

func (u upstream) push(t *testing.T, refspecs ...string) {
	t.Helper()
	u.work.Git(t, append([]string{"push", "--quiet", u.dir}, refspecs...)...)
}

// unrelatedCommit returns a commit that shares no history with the work tree's.
func (u upstream) unrelatedCommit(t *testing.T) string {
	t.Helper()
	return u.work.Git(t, "commit-tree", "-m", "unrelated", u.work.Git(t, "write-tree"))
}

func anonymous(context.Context, string) (relay.Login, error) { return relay.Login{}, nil }

// refsIn maps the refs of the repository at dir that match the patterns to
// their objects.
func refsIn(t *testing.T, dir string, patterns ...string) map[string]string {
	t.Helper()
	out := relaytest.Git(t, dir, append([]string{"for-each-ref", "--format=%(refname) %(objectname)"}, patterns...)...)
	refs := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if ref, object, found := strings.Cut(line, " "); found {
			refs[ref] = object
		}
	}
	return refs
}

func managedRefs(t *testing.T, r *Repo) map[string]string {
	t.Helper()
	return refsIn(t, r.Path(), "refs/heads", "refs/tags", "refs/dolt")
}

func TestFetchThenInstall(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	relaytest.Git(t, u.dir, "symbolic-ref", "HEAD", "refs/heads/master")
	main := u.work.Commit(t, "one", map[string]string{"a": "1"})
	agent := u.work.Commit(t, "two", map[string]string{"a": "2"})
	u.work.Git(t, "tag", "-a", "-m", "release", "v1", main)
	tag := u.work.Git(t, "rev-parse", "refs/tags/v1")
	u.push(t, main+":refs/heads/master", main+":refs/heads/dev", main+":refs/heads/foo",
		agent+":refs/heads/agents/fix", "refs/tags/v1", main+":refs/dolt/data", main+":refs/dolt/other")
	u.work.Git(t, "push", "--quiet", r.Path(),
		agent+":refs/heads/stale", agent+":refs/dolt/other", agent+":refs/keep/heads/keep")

	want := map[string]string{
		"refs/heads/master": main,
		"refs/heads/dev":    main,
		"refs/heads/foo":    main,
		"refs/heads/fix":    agent,
		"refs/tags/v1":      tag,
		"refs/dolt/data":    main,
		"refs/dolt/other":   main,
	}
	refreshAndCompare := func(step string) {
		t.Helper()
		if _, err := relay.Refresh(context.Background(), r.Mirror(anonymous)); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := managedRefs(t, r); !maps.Equal(got, want) {
			t.Errorf("%s: refs = %v, want %v", step, got, want)
		}
		if head := relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD"); head != "refs/heads/master" {
			t.Errorf("%s: HEAD = %q, want refs/heads/master", step, head)
		}
	}

	refreshAndCompare("first fetch")
	if kept := refsIn(t, r.Path(), "refs/keep"); kept["refs/keep/heads/keep"] != agent {
		t.Errorf("unmanaged refs = %v, want refs/keep/heads/keep", kept)
	}

	data := u.unrelatedCommit(t)
	u.push(t, ":refs/heads/dev", ":refs/tags/v1", "+"+data+":refs/dolt/data")
	delete(want, "refs/heads/dev")
	delete(want, "refs/tags/v1")
	want["refs/dolt/data"] = data
	refreshAndCompare("deleted and rewritten upstream")

	u.push(t, ":refs/dolt/data")
	u.push(t, data+":refs/dolt/data/x")
	delete(want, "refs/dolt/data")
	want["refs/dolt/data/x"] = data
	refreshAndCompare("a Dolt ref became a directory")

	u.push(t, ":refs/heads/foo")
	u.push(t, main+":refs/heads/foo/bar")
	delete(want, "refs/heads/foo")
	want["refs/heads/foo/bar"] = main
	refreshAndCompare("a branch became a directory")
}

func TestFetchKeepsEachUpstreamRefOnce(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", map[string]string{"a": "1"})
	fix := u.work.Commit(t, "two", map[string]string{"a": "2"})
	nested := u.work.Commit(t, "three", map[string]string{"a": "3"})
	u.push(t, main+":refs/heads/main", fix+":refs/heads/agents/fix", nested+":refs/heads/agents/agents/fix",
		main+":refs/tags/v1", main+":refs/dolt/data")

	s := fetch(t, r)

	held := map[string]string{
		"refs/relay/HEAD":                    main,
		"refs/relay/heads/main":              main,
		"refs/relay/heads/agents/fix":        fix,
		"refs/relay/heads/agents/agents/fix": nested,
		"refs/relay/tags/v1":                 main,
		"refs/relay/dolt/data":               main,
	}
	if got := refsIn(t, r.Path()); !maps.Equal(got, held) {
		t.Errorf("refs = %v, want %v", got, held)
	}
	if want := (map[string]string{"main": main}); !maps.Equal(s.Heads, want) {
		t.Errorf("Heads = %v, want %v", s.Heads, want)
	}
	if want := (map[string]string{"fix": fix, "agents/fix": nested}); !maps.Equal(s.Agents, want) {
		t.Errorf("Agents = %v, want %v", s.Agents, want)
	}
}

func TestInstallPointsHeadOnlyAtABranchOfTheView(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	u.work.Git(t, "push", "--quiet", r.Path(), main+":refs/heads/dev")
	branches := map[string]string{"refs/heads/dev": main}

	for _, step := range []struct{ head, want string }{
		{"absent", "refs/heads/main"},
		{"dev", "refs/heads/dev"},
		{"agents/dev", "refs/heads/dev"},
		{"", "refs/heads/dev"},
	} {
		if err := r.Mirror(anonymous).Install(context.Background(), relay.View{Refs: branches, Head: step.head}); err != nil {
			t.Fatalf("Head %q: %v", step.head, err)
		}
		if head := relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD"); head != step.want {
			t.Errorf("Head %q: HEAD = %q, want %q", step.head, head, step.want)
		}
	}
}

// The view shows agents/fix as fix, so HEAD has to name it so, and has nothing to
// name while the upstream's own fix hides it.
func TestRefreshPointsHeadAtAWorkersBranchByTheNameItIsShownUnder(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	u.push(t, main+":refs/heads/master", main+":refs/heads/agents/fix", main+":refs/heads/fix")

	for _, step := range []struct{ upstreamHead, deleted, want string }{
		{"refs/heads/master", "", "refs/heads/master"},
		{"refs/heads/agents/fix", "", "refs/heads/master"},
		{"refs/heads/agents/fix", "refs/heads/fix", "refs/heads/fix"},
	} {
		if step.deleted != "" {
			relaytest.Git(t, u.dir, "update-ref", "-d", step.deleted)
		}
		relaytest.Git(t, u.dir, "symbolic-ref", "HEAD", step.upstreamHead)
		if _, err := relay.Refresh(context.Background(), r.Mirror(anonymous)); err != nil {
			t.Fatal(err)
		}
		if head := relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD"); head != step.want {
			t.Errorf("upstream %+v: HEAD = %q, want %q", step, head, step.want)
		}
	}
}

func TestFetchForgetsADefaultBranchTheUpstreamNoLongerNames(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	main := u.work.Commit(t, "one", nil)
	u.push(t, main+":refs/heads/master")
	relaytest.Git(t, u.dir, "symbolic-ref", "HEAD", "refs/heads/master")
	if s := fetch(t, r); s.Head != "master" {
		t.Fatalf("Head = %q, want master", s.Head)
	}

	// An upstream whose HEAD names no branch advertises none.
	relaytest.Git(t, u.dir, "symbolic-ref", "HEAD", "refs/heads/gone")

	if s := fetch(t, r); s.Head != "main" || !s.HeadGuessed {
		t.Errorf("Head = %q, guessed %t; want the local one, main, as a guess", s.Head, s.HeadGuessed)
	}
}

// symbolicRef makes name a symbolic ref to a ref, kept outside what Install
// manages, at a commit of its own. It returns that commit.
func symbolicRef(t *testing.T, r *Repo, u upstream, name string) string {
	t.Helper()
	commit := u.work.Commit(t, "kept", map[string]string{"kept": name})
	u.work.Git(t, "push", "--quiet", "--force", r.Path(), commit+":refs/keep/heads/keep")
	relaytest.Git(t, r.Path(), "symbolic-ref", name, "refs/keep/heads/keep")
	return commit
}

func wantTargetKept(t *testing.T, r *Repo, commit string) {
	t.Helper()
	if kept := refsIn(t, r.Path(), "refs/keep"); kept["refs/keep/heads/keep"] != commit {
		t.Errorf("the symbolic ref's target = %v, want %s", kept, commit)
	}
}

func symbolicRefsIn(t *testing.T, r *Repo) string {
	t.Helper()
	return relaytest.Git(t, r.Path(), "for-each-ref", "--format=%(if)%(symref)%(then)%(refname)%(end)",
		"--omit-empty", "refs/heads", "refs/tags", "refs/dolt", "refs/relay/heads", "refs/relay/tags", "refs/relay/dolt")
}

func TestInstallRemovesASymbolicRefAndNotItsTarget(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"refs/heads/alias", "refs/tags/alias", "refs/dolt/alias"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			u := newUpstream(t, r)
			kept := symbolicRef(t, r, u, name)

			if err := r.Mirror(anonymous).Install(context.Background(), relay.View{}); err != nil {
				t.Fatal(err)
			}

			if got := managedRefs(t, r); len(got) > 0 {
				t.Errorf("refs = %v, want none", got)
			}
			wantTargetKept(t, r, kept)
		})
	}
}

func TestInstallReplacesASymbolicRefAndLeavesItsTarget(t *testing.T) {
	t.Parallel()
	for _, atTheTargetsCommit := range []bool{false, true} {
		t.Run(fmt.Sprintf("view at the target's commit %v", atTheTargetsCommit), func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			u := newUpstream(t, r)
			kept := symbolicRef(t, r, u, "refs/heads/alias")
			wanted := kept
			if !atTheTargetsCommit {
				wanted = u.work.Commit(t, "new", map[string]string{"a": "1"})
				u.work.Git(t, "push", "--quiet", r.Path(), wanted+":refs/elsewhere/new")
			}
			view := relay.View{Refs: map[string]string{"refs/heads/alias": wanted}}

			if err := r.Mirror(anonymous).Install(context.Background(), view); err != nil {
				t.Fatal(err)
			}

			if got := managedRefs(t, r); !maps.Equal(got, view.Refs) {
				t.Errorf("refs = %v, want %v", got, view.Refs)
			}
			if symbolic := symbolicRefsIn(t, r); symbolic != "" {
				t.Errorf("still symbolic: %s", symbolic)
			}
			wantTargetKept(t, r, kept)
		})
	}
}

// Git does not update a fetch's destination that is a symbolic ref, so one left
// in place would keep showing what it pointed at.
func TestFetchRemovesSymbolicRefsAndNotTheirTargets(t *testing.T) {
	t.Parallel()
	for name, listed := range map[string]bool{"refs/relay/heads/main": true, "refs/relay/heads/gone": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			u := newUpstream(t, r)
			main := u.work.Commit(t, "one", nil)
			u.push(t, main+":refs/heads/main")
			kept := symbolicRef(t, r, u, name)

			s := fetch(t, r)

			if want := (map[string]string{"main": main}); !maps.Equal(s.Heads, want) {
				t.Errorf("Heads = %v, want %v (listed upstream: %v)", s.Heads, want, listed)
			}
			if symbolic := symbolicRefsIn(t, r); symbolic != "" {
				t.Errorf("still symbolic: %s", symbolic)
			}
			wantTargetKept(t, r, kept)
		})
	}
}

func TestInstallRecordsWhenItSucceeded(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	u := newUpstream(t, r)
	if at, ok := r.RefreshedAt(); ok {
		t.Errorf("RefreshedAt before any refresh = %v", at)
	}
	u.push(t, u.work.Commit(t, "one", nil)+":refs/heads/main")
	before := time.Now()
	if _, err := relay.Refresh(context.Background(), r.Mirror(anonymous)); err != nil {
		t.Fatal(err)
	}
	at, ok := r.RefreshedAt()
	if !ok || at.Before(before.Add(-time.Second)) || at.After(time.Now()) {
		t.Errorf("RefreshedAt = %v, %v; want about %v", at, ok, before)
	}

	// A failed Install records nothing.
	err := r.Install(context.Background(), relay.View{Refs: map[string]string{"refs/heads/x": strings.Repeat("1", 40)}})
	if again, _ := r.RefreshedAt(); err == nil || !again.Equal(at) {
		t.Errorf("after a failed Install: %v, RefreshedAt = %v, want %v", err, again, at)
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	r := newRepo(t)
	work := relaytest.NewWork(t)
	main := work.Commit(t, "one", map[string]string{"a": "1"})
	other := work.Commit(t, "two", map[string]string{"a": "2"})
	work.Git(t, "push", "--quiet", r.Path(), main+":refs/heads/main", main+":refs/heads/moved", main+":refs/heads/extra",
		main+":refs/dolt/data", other+":refs/keep/heads/other")
	relaytest.Git(t, r.Path(), "symbolic-ref", "refs/heads/alias", "refs/heads/main")

	got, err := r.Compare(context.Background(), relay.View{Refs: map[string]string{
		"refs/heads/main": main, "refs/heads/moved": other, "refs/heads/missing": main, "refs/heads/alias": main,
		"refs/dolt/data": main,
	}})
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{
		"refs/heads/main": true, "refs/heads/moved": false, "refs/heads/missing": false,
		"refs/heads/extra": false, "refs/heads/alias": false, "refs/dolt/data": true,
	}
	if !maps.Equal(got, want) {
		t.Errorf("Compare = %v, want %v", got, want)
	}
}
