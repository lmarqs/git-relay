package publisher

import (
	"context"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lmarqs/worker/internal/relay"
	"github.com/lmarqs/worker/internal/relaytest"
)

const (
	branch = "refs/heads/agents/x"
	other  = "refs/heads/agents/y"
)

func TestPublish(t *testing.T) {
	t.Parallel()
	t.Run("a new branch is accepted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		tip := f.quarantined("tip", f.shared("base"))

		wantResult(t, f.publish(relay.Publication{Ref: branch, New: tip}), relay.Accepted)

		if got := f.ref(branch); got != tip {
			t.Errorf("upstream has %q, want %q", got, tip)
		}
	})
	t.Run("a fast-forward is accepted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		base := f.shared("base")
		f.setRef(branch, base)
		tip := f.quarantined("tip", base)

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: base, New: tip}), relay.Accepted)

		if got := f.ref(branch); got != tip {
			t.Errorf("upstream has %q, want %q", got, tip)
		}
	})
	t.Run("a fast-forward through a merge's second parent is accepted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		base := f.shared("base")
		old := f.shared("old", base)
		f.setRef(branch, old)
		merge := f.quarantined("merge", f.shared("main", base), f.quarantined("work", old))

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: old, New: merge}), relay.Accepted)

		if got := f.ref(branch); got != merge {
			t.Errorf("upstream has %q, want %q", got, merge)
		}
	})
	t.Run("New that is Old is a fast-forward", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		tip := f.shared("tip")
		f.setRef(branch, tip)

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: tip, New: tip}), relay.Accepted)
	})
	t.Run("a branch changed since Old has moved", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		base := f.shared("base")
		elsewhere := f.shared("elsewhere", base)
		f.setRef(branch, elsewhere)

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: base, New: f.quarantined("tip", base)}), relay.Moved)

		if got := f.ref(branch); got != elsewhere {
			t.Errorf("upstream has %q, want %q", got, elsewhere)
		}
	})
	t.Run("a branch meant to be new that exists has moved", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		elsewhere := f.shared("elsewhere")
		f.setRef(branch, elsewhere)

		wantResult(t, f.publish(relay.Publication{Ref: branch, New: f.quarantined("tip")}), relay.Moved)

		if got := f.ref(branch); got != elsewhere {
			t.Errorf("upstream has %q, want %q", got, elsewhere)
		}
	})
	t.Run("an upstream that already holds New has accepted it", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		base := f.shared("base")
		tip := f.shared("tip", base)
		f.setRef(branch, tip)

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: base, New: tip}), relay.Accepted)
		wantResult(t, f.publish(relay.Publication{Ref: branch, New: tip}), relay.Accepted)
	})
	t.Run("a URL with no repository is unreachable", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		session := f.session()
		session.URL = "file://" + filepath.Join(f.base, "nowhere.git")
		pubs := []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}

		wantResult(t, outcomeOf(t)(f.pusher().publish(context.Background(), session, pubs)), relay.Unreachable)
	})
}

func TestPublishMovedDuringPush(t *testing.T) {
	t.Parallel()
	t.Run("an existing ref", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		base := f.shared("base")
		elsewhere := f.shared("elsewhere", base)
		f.setRef(branch, base)
		f.moveDuringPush(branch, elsewhere)

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: base, New: f.quarantined("tip", base)}), relay.Moved)

		if got := f.ref(branch); got != elsewhere {
			t.Errorf("upstream has %q, want %q", got, elsewhere)
		}
	})
	t.Run("a new ref", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		elsewhere := f.shared("elsewhere")
		f.moveDuringPush(branch, elsewhere)

		wantResult(t, f.publish(relay.Publication{Ref: branch, New: f.quarantined("tip")}), relay.Moved)

		if got := f.ref(branch); got != elsewhere {
			t.Errorf("upstream has %q, want %q", got, elsewhere)
		}
	})
	t.Run("to New itself is accepted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		base := f.shared("base")
		tip := f.shared("tip", base)
		f.setRef(branch, base)
		f.moveDuringPush(branch, tip)

		wantResult(t, f.publish(relay.Publication{Ref: branch, Old: base, New: tip}), relay.Accepted)
	})
}

// git ls-remote matches the tail of a name, so another ref can answer for branch.
func TestPublishMatchesRefNamesExactly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.setRef("refs/decoy/"+branch, f.shared("elsewhere"))
	f.hook(f.upstream, "pre-receive", "exit 1")

	wantResult(t, f.publish(relay.Publication{Ref: branch, New: f.quarantined("tip")}), relay.Refused)
}

func TestPublishIsAtomic(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	base := f.shared("base")
	elsewhere := f.shared("elsewhere", base)
	f.setRef(other, elsewhere)
	tip := f.quarantined("tip", base)

	wantResult(t, f.publish(
		relay.Publication{Ref: branch, New: tip},
		relay.Publication{Ref: other, Old: base, New: tip},
	), relay.Moved)

	if got := f.ref(branch); got != "" {
		t.Errorf("%s was created at %q", branch, got)
	}
	if got := f.ref(other); got != elsewhere {
		t.Errorf("%s is at %q, want %q", other, got, elsewhere)
	}
}

type attempt struct {
	pusher  pusher
	session Session
	pubs    []relay.Publication
}

func TestPublishRefusesBeforeContact(t *testing.T) {
	t.Parallel()
	zeros := strings.Repeat("0", 40)
	ref := func(name string) func(*fixture, *attempt) {
		return func(_ *fixture, a *attempt) { a.pubs[0].Ref = name }
	}
	newID := func(id string) func(*fixture, *attempt) {
		return func(_ *fixture, a *attempt) { a.pubs[0].New = id }
	}
	oldID := func(id string) func(*fixture, *attempt) {
		return func(_ *fixture, a *attempt) { a.pubs[0].Old = id }
	}
	url := func(raw, protocols string) func(*fixture, *attempt) {
		return func(_ *fixture, a *attempt) { a.session.URL, a.pusher.protocols = raw, protocols }
	}
	outsideRepo := func(f *fixture) string {
		dir := filepath.Join(f.base, "outside.git")
		f.initBare(dir)
		return dir
	}
	link := func(f *fixture, target string) string {
		path := filepath.Join(f.root, "Owner", "link")
		if err := os.Symlink(target, path); err != nil {
			f.t.Fatal(err)
		}
		return path
	}
	insideRepo := func(f *fixture, name string) string {
		dir := filepath.Join(f.root, "Owner", name)
		f.initBare(dir)
		return dir
	}

	cases := map[string]func(*fixture, *attempt){
		"main":                ref("refs/heads/main"),
		"a tag":               ref("refs/tags/v1"),
		"a ref climbing out":  ref("refs/heads/agents/../main"),
		"a deletion":          newID(""),
		"a zero New":          newID(zeros),
		"a short New":         newID("abc123"),
		"a New that is a ref": newID(strings.Repeat("g", 40)),
		"a short Old":         oldID("abc123"),
		"a zero Old":          oldID(zeros),
		"a SHA-256 New":       newID(strings.Repeat("1", 64)),
		"a SHA-256 Old":       oldID(strings.Repeat("1", 64)),
		"101 publications": func(_ *fixture, a *attempt) {
			for i := range 100 {
				a.pubs = append(a.pubs, relay.Publication{Ref: fmt.Sprintf("%s-%d", branch, i), New: a.pubs[0].New})
			}
		},
		"no publications": func(_ *fixture, a *attempt) { a.pubs = nil },
		"a repo outside the root": func(f *fixture, a *attempt) {
			a.session.Repo = outsideRepo(f)
		},
		"a repo linking outside the root": func(f *fixture, a *attempt) {
			a.session.Repo = link(f, outsideRepo(f))
		},
		"a repo whose objects link outside the root": func(f *fixture, a *attempt) {
			dir := filepath.Join(f.root, "Owner", "Linked.git")
			f.mkdir(dir)
			if err := os.Symlink(filepath.Join(outsideRepo(f), "objects"), filepath.Join(dir, "objects")); err != nil {
				f.t.Fatal(err)
			}
			a.session.Repo = dir
		},
		"a quarantine outside the root": func(f *fixture, a *attempt) {
			a.session.Quarantine = filepath.Join(outsideRepo(f), "objects")
		},
		"a quarantine linking outside the root": func(f *fixture, a *attempt) {
			a.session.Quarantine = link(f, filepath.Join(outsideRepo(f), "objects"))
		},
		"the root itself": func(f *fixture, a *attempt) { a.session.Quarantine = f.root },
		"a relative repo": func(_ *fixture, a *attempt) { a.session.Repo = "Owner/Repo.git" },
		"a missing repo":  func(f *fixture, a *attempt) { a.session.Repo = filepath.Join(f.root, "Owner", "No.git") },
		"a repo with a colon": func(f *fixture, a *attempt) {
			a.session.Repo = insideRepo(f, "a:b.git")
		},
		"a quarantine with a newline": func(f *fixture, a *attempt) {
			a.session.Quarantine = filepath.Join(insideRepo(f, "a\nb.git"), "objects")
		},
		"an ssh URL":                     url("ssh://git@github.com/o/r.git", ""),
		"an scp-like URL":                url("git@github.com:o/r.git", ""),
		"a URL with a password":          url("https://x-access-token:s3cret@github.com/o/r.git", ""),
		"a file URL where only https is": url("file:///srv/upstream.git", ""),
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			a := attempt{f.pusher(), f.session(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}}
			minted := false
			a.pusher.token = func(context.Context, string) (string, error) {
				minted = true
				return "", nil
			}
			change(f, &a)

			got := outcomeOf(t)(a.pusher.publish(context.Background(), a.session, a.pubs))

			wantResult(t, got, relay.Refused)
			if minted {
				t.Error("a token was asked for")
			}
			if refs := f.refs(); refs != "" {
				t.Errorf("upstream has refs:\n%s", refs)
			}
			if strings.Contains(got.Detail, "s3cret") {
				t.Errorf("detail echoes the password: %s", got.Detail)
			}
		})
	}
}

func TestPublishRefusesNonFastForwardBranch(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	base := f.shared("base")
	f.setRef(branch, base)

	got := f.publish(relay.Publication{Ref: branch, Old: base, New: f.quarantined("unrelated")})

	wantResult(t, got, relay.Refused)
	if want := branch + " would rewrite history"; got.Detail != want {
		t.Errorf("detail = %q, want %q", got.Detail, want)
	}
	if at := f.ref(branch); at != base {
		t.Errorf("upstream has %q, want %q", at, base)
	}
}

func TestPublishRefusesHistoryItCannotCheck(t *testing.T) {
	t.Parallel()
	cases := map[string]func(*fixture) (tip string){
		"a missing New": func(*fixture) string { return strings.Repeat("2", 40) },
		"a New that is a blob": func(f *fixture) string {
			return f.quarantinedObject("blob", "not a commit")
		},
		"a missing parent": func(f *fixture) string {
			parent := f.quarantined("gone")
			tip := f.quarantined("tip", parent)
			if err := os.Remove(filepath.Join(f.quarantine, parent[:2], parent[2:])); err != nil {
				f.t.Fatal(err)
			}
			return tip
		},
		"a commit over 16 MiB": func(f *fixture) string {
			return f.quarantinedObject("commit", commitHead+commitSigners+"\n"+strings.Repeat("x", maxCommit))
		},
	}
	for name, newTip := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			old := f.shared("old")
			f.setRef(branch, old)

			got := f.publish(relay.Publication{Ref: branch, Old: old, New: newTip(f)})

			wantResult(t, got, relay.Refused)
			if want := "cannot check " + branch; got.Detail != want {
				t.Errorf("detail = %q, want %q", got.Detail, want)
			}
			if at := f.ref(branch); at != old {
				t.Errorf("upstream has %q, want %q", at, old)
			}
		})
	}
}

// The git user writes the objects the daemon borrows, so one could hold anything
// under any name.
func TestPublishIgnoresAForgedObject(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := f.shared("old", f.shared("base"))
	side := f.shared("side")
	elsewhere := f.shared("elsewhere", side)
	f.setRef(branch, old)
	f.forge(side, old)

	got := f.publish(relay.Publication{Ref: branch, Old: old, New: elsewhere})

	wantResult(t, got, relay.Refused)
	if want := "cannot check " + branch; got.Detail != want {
		t.Errorf("detail = %q, want %q", got.Detail, want)
	}
	if at := f.ref(branch); at != old {
		t.Errorf("upstream has %q, want %q", at, old)
	}
}

const (
	commitHead    = "tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\n"
	commitSigners = "author Test <test@example.test> 1 +0000\ncommitter Test <test@example.test> 1 +0000\n"
)

// Git, here and upstream, reads parents only right after the tree line.
func TestPublishFollowsOnlyTheParentsGitHonours(t *testing.T) {
	t.Parallel()
	cases := map[string]func(old string) string{
		"one after the committer": func(old string) string { return commitSigners + "parent " + old + "\n\nmessage\n" },
		"one in the message":      func(old string) string { return commitSigners + "\nparent " + old + "\n" },
	}
	for name, rest := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			old := f.shared("old")
			f.setRef(branch, old)
			tip := f.quarantinedObject("commit", commitHead+rest(old))

			got := f.publish(relay.Publication{Ref: branch, Old: old, New: tip})

			wantResult(t, got, relay.Refused)
			if want := branch + " would rewrite history"; got.Detail != want {
				t.Errorf("detail = %q, want %q", got.Detail, want)
			}
			if at := f.ref(branch); at != old {
				t.Errorf("upstream has %q, want %q", at, old)
			}
		})
	}
}

// hang makes the git subcommand never answer, and returns the file that shows
// it was run.
func hang(f *fixture, subcommand string) (ran string) {
	f.t.Helper()
	ran = filepath.Join(f.base, "hung")
	shadowGit(f, `case "$*" in *`+subcommand+`*) (: > '`+ran+`'; exec sleep 30); exit 1 ;; esac`)
	return ran
}

func TestPublishTimesOutInTheWalk(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ push, caller time.Duration }{
		"the push timeout":      {push: time.Second, caller: time.Minute},
		"the caller's deadline": {push: time.Minute, caller: time.Second},
	}
	for name, limit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			old := f.shared("old")
			f.setRef(branch, old)
			pubs := []relay.Publication{{Ref: branch, Old: old, New: f.quarantined("tip", old)}}
			ran := hang(f, "cat-file")
			p := f.pusher()
			p.timeout = limit.push
			p.limit = relaytest.ClockFrom(relaytest.Appears(t, ran))
			ctx, cancel := p.limit(context.Background(), limit.caller)
			defer cancel()

			got, err := p.publish(ctx, f.session(), pubs)

			// Nothing was asked of the upstream, so nothing is said of it.
			if got != (relay.Outcome{}) || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("publish = %+v, %v, want no outcome and the deadline", got, err)
			}
			if late := relaytest.Since(t, ran) - min(limit.push, limit.caller); late >= pipeWait {
				t.Errorf("returned %s after the time ran out", late)
			}
		})
	}
}

func TestPublishTimesOutListingRefs(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.hook(f.upstream, "pre-receive", "exit 1")
	pubs := []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}
	ran := hang(f, "ls-remote")
	p := f.pusher()
	p.timeout = 3 * time.Second
	p.limit = relaytest.ClockFrom(relaytest.Appears(t, ran))

	got := outcomeOf(t)(p.publish(context.Background(), f.session(), pubs))

	wantResult(t, got, relay.Unreachable)
	if late := relaytest.Since(t, ran) - p.timeout; late >= pipeWait {
		t.Errorf("returned %s after the time ran out", late)
	}
}

func TestPublishRefusesARefListedTwice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	pub := relay.Publication{Ref: branch, New: f.quarantined("tip")}
	p := f.pusher()
	minted := false
	p.token = func(context.Context, string) (string, error) {
		minted = true
		return "", nil
	}

	got := outcomeOf(t)(p.publish(context.Background(), f.session(), []relay.Publication{pub, pub}))

	wantResult(t, got, relay.Refused)
	if want := branch + " is listed twice"; got.Detail != want {
		t.Errorf("detail = %q, want %q", got.Detail, want)
	}
	if minted {
		t.Error("a token was asked for")
	}
}

// fakeSecret stands for a file that the daemon can read and the git user cannot.
var fakeSecret = []string{"-----BEGIN FAKE SECRET-----", "fakesecret0001", "fakesecret0002", "-----END FAKE SECRET-----"}

// linkToSecret makes path, which the git user could, a link to fakeSecret.
func (f *fixture) linkToSecret(path string) {
	f.t.Helper()
	secret := filepath.Join(f.base, "secret")
	if err := os.WriteFile(secret, []byte(strings.Join(fakeSecret, "\n")+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	f.mkdir(filepath.Dir(path))
	if err := os.Symlink(secret, path); err != nil {
		f.t.Fatal(err)
	}
}

func TestPublishEchoesNoFileTheGitUserLinksTo(t *testing.T) {
	t.Parallel()
	alternates := filepath.Join("info", "alternates")
	chain := filepath.Join("pack", "multi-pack-index.d", "multi-pack-index-chain")
	links := map[string]func(*fixture) string{
		"the quarantine's alternates":  func(f *fixture) string { return filepath.Join(f.quarantine, alternates) },
		"the repo's alternates":        func(f *fixture) string { return filepath.Join(f.relayRepo, "objects", alternates) },
		"the quarantine's index chain": func(f *fixture) string { return filepath.Join(f.quarantine, chain) },
		"the repo's index chain":       func(f *fixture) string { return filepath.Join(f.relayRepo, "objects", chain) },
	}
	// A refusal is filtered, so only the other results show all that git printed.
	outcomes := map[string]struct {
		prepare func(f *fixture, base string)
		want    relay.Result
	}{
		"accepted": {func(f *fixture, base string) { f.setRef(branch, base) }, relay.Accepted},
		"refused": {func(f *fixture, base string) {
			f.setRef(branch, base)
			f.hook(f.upstream, "pre-receive", "exit 1")
		}, relay.Refused},
		"moved": {func(f *fixture, base string) { f.setRef(branch, f.shared("elsewhere", base)) }, relay.Moved},
	}
	for linkName, link := range links {
		for outcomeName, outcome := range outcomes {
			t.Run(linkName+", "+outcomeName, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				base := f.shared("base")
				tip := f.quarantined("tip", base)
				outcome.prepare(f, base)
				f.linkToSecret(link(f))

				got := f.publish(relay.Publication{Ref: branch, Old: base, New: tip})

				wantResult(t, got, outcome.want)
				for _, line := range fakeSecret {
					if strings.Contains(got.Detail, line) {
						t.Errorf("detail holds %q: %s", line, got.Detail)
					}
				}
			})
		}
	}
}

func TestPublishRemovesItsRepository(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	base := f.shared("base")
	tip := f.quarantined("tip", base)
	entries := func() (names []string) {
		found, err := os.ReadDir(f.scratch)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range found {
			names = append(names, entry.Name())
		}
		return names
	}
	before := entries()

	wantResult(t, f.publish(relay.Publication{Ref: branch, New: tip}), relay.Accepted)

	if after := entries(); !slices.Equal(before, after) {
		t.Errorf("the daemon's directory holds %v, was %v", after, before)
	}
	f.run(f.quarantineEnv(), "", "--git-dir="+f.relayRepo, "cat-file", "-e", tip)
}

func TestRefusedDetailKeepsOnlyWhatTheUpstreamSaid(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.hook(f.upstream, "pre-receive", "echo no thanks >&2; exit 1")

	got := f.publish(relay.Publication{Ref: branch, New: f.quarantined("tip")})

	wantResult(t, got, relay.Refused)
	if !strings.Contains(got.Detail, "remote: no thanks") {
		t.Errorf("detail lacks what the upstream said: %s", got.Detail)
	}
	for _, line := range strings.Split(got.Detail, "; ") {
		if !strings.HasPrefix(line, "remote:") && !strings.HasPrefix(line, "! ") {
			t.Errorf("detail holds %q", line)
		}
	}

	f.setRef(branch, f.shared("elsewhere"))
	moved := f.publish(relay.Publication{Ref: branch, New: f.quarantined("tip")})

	wantResult(t, moved, relay.Moved)
	if !strings.Contains(moved.Detail, "error: failed to push") {
		t.Errorf("detail of a moved ref lacks what git said: %s", moved.Detail)
	}
}

func TestPublishBoundsWhatItKeepsOfGit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.hook(f.upstream, "pre-receive",
		`awk 'BEGIN { for (i = 0; i < 5000; i++) print "0123456789012345678901234567890123456789" }' >&2; exit 1`)

	got := f.publish(relay.Publication{Ref: branch, New: f.quarantined("tip")})

	wantResult(t, got, relay.Refused)
	if len(got.Detail) > 80<<10 {
		t.Errorf("detail is %d bytes", len(got.Detail))
	}
	if !strings.Contains(got.Detail, "[remote rejected] (pre-receive hook declined)") {
		t.Error("detail lost the per-ref line")
	}
}

// The git user writes the commit-graph the daemon borrows, so it could claim
// any ancestry.
func TestPublishIgnoresAForgedCommitGraph(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	old := f.shared("old")
	mid := f.shared("mid")
	tip := f.shared("tip", mid)
	f.setRef(branch, old)
	f.run(nil, old+"\n"+mid+"\n"+tip+"\n", "--git-dir="+f.relayRepo, "commit-graph", "write", "--stdin-commits")
	forgeParent(t, filepath.Join(f.relayRepo, "objects", "info", "commit-graph"), mid, old)

	got := f.publish(relay.Publication{Ref: branch, Old: old, New: tip})

	wantResult(t, got, relay.Refused)
	if at := f.ref(branch); at != old {
		t.Errorf("upstream has %q, want %q", at, old)
	}
}

// forgeParent rewrites a SHA-1 commit-graph to claim that the parentless commit
// has parent.
func forgeParent(t *testing.T, path, commit, parent string) {
	t.Helper()
	graph, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	chunks := map[string]int{}
	for i := range int(graph[6]) {
		entry := graph[8+12*i:]
		chunks[string(entry[:4])] = int(binary.BigEndian.Uint64(entry[4:12]))
	}
	position := func(id string) int {
		for i := range int(binary.BigEndian.Uint32(graph[chunks["OIDF"]+255*4:])) {
			if hex.EncodeToString(graph[chunks["OIDL"]+20*i:][:20]) == id {
				return i
			}
		}
		t.Fatalf("%s is not in the commit-graph", id)
		return 0
	}
	record := graph[chunks["CDAT"]+36*position(commit):]
	binary.BigEndian.PutUint32(record[20:], uint32(position(parent)))
	// A topological level above the parent's, so that the walk does not stop short.
	binary.BigEndian.PutUint32(record[28:], 2<<2|binary.BigEndian.Uint32(record[28:])&3)
	sum := sha1.Sum(graph[:len(graph)-sha1.Size])
	copy(graph[len(graph)-sha1.Size:], sum[:])
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, graph, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestPublishReplacesARewrittenDoltRef(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	base := f.shared("base")
	f.setRef("refs/dolt/data", base)
	tip := f.quarantined("unrelated")

	wantResult(t, f.publish(relay.Publication{Ref: "refs/dolt/data", Old: base, New: tip}), relay.Accepted)

	if got := f.ref("refs/dolt/data"); got != tip {
		t.Errorf("upstream has %q, want %q", got, tip)
	}
}

func TestPublishRunsNoRepoHookOrConfig(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	marker := filepath.Join(f.base, "marker")
	touch := "touch '" + marker + "'"
	f.hook(f.relayRepo, "pre-push", touch)
	hooks := filepath.Join(f.base, "hooks")
	f.writeScript(filepath.Join(hooks, "pre-push"), touch)
	f.git(f.relayRepo, "config", "core.hooksPath", hooks)
	f.git(f.relayRepo, "config", "credential.helper", "!"+touch)
	f.git(f.relayRepo, "config", "url.file://"+filepath.Join(f.base, "bogus.git")+".insteadOf", f.session().URL)
	tip := f.quarantined("tip")

	wantResult(t, f.publish(relay.Publication{Ref: branch, New: tip}), relay.Accepted)

	if got := f.ref(branch); got != tip {
		t.Errorf("upstream has %q, want %q", got, tip)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("something of the relay repo ran: %v", err)
	}
}

func TestPublishTimesOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ran := filepath.Join(f.base, "hung")
	f.hook(f.upstream, "pre-receive", "(: > '"+ran+"'; exec sleep 30); exit 1")
	p := f.pusher()
	p.timeout = time.Second
	p.limit = relaytest.ClockFrom(relaytest.Appears(t, ran))
	pubs := []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}

	got := outcomeOf(t)(p.publish(context.Background(), f.session(), pubs))

	wantResult(t, got, relay.Unreachable)
	// A helper left running would hold git's pipes until pipeWait closes them.
	if late := relaytest.Since(t, ran) - p.timeout; late >= pipeWait {
		t.Errorf("returned %s after the time ran out", late)
	}
	if at := f.ref(branch); at != "" {
		t.Errorf("upstream has %q", at)
	}
}

type tokenError struct{ refused bool }

func (tokenError) Error() string   { return "no token for you" }
func (e tokenError) Refused() bool { return e.refused }

func TestPublishTokenFailure(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		err  error
		want relay.Result
	}{
		"a refusal":             {tokenError{refused: true}, relay.Refused},
		"a wrapped refusal":     {fmt.Errorf("mint: %w", tokenError{refused: true}), relay.Refused},
		"a transient API error": {tokenError{refused: false}, relay.Unreachable},
		"any other error":       {errors.New("connection reset"), relay.Unreachable},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			p := f.pusher()
			p.token = func(context.Context, string) (string, error) { return "", c.err }

			got := outcomeOf(t)(p.publish(context.Background(), f.session(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}))

			wantResult(t, got, c.want)
			if got.Detail != c.err.Error() {
				t.Errorf("detail = %q, want %q", got.Detail, c.err)
			}
			if refs := f.refs(); refs != "" {
				t.Errorf("upstream has refs:\n%s", refs)
			}
		})
	}
}

func TestDetailHidesTheToken(t *testing.T) {
	t.Parallel()
	const token = "fake-push-token"
	f := newFixture(t)
	f.hook(f.upstream, "pre-receive", `printf 'saw\t%s\n' `+token+` >&2; exit 1`)
	p := f.pusher()
	p.token = fixedToken(token)

	got := outcomeOf(t)(p.publish(context.Background(), f.session(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}))

	wantResult(t, got, relay.Refused)
	for _, want := range []string{"remote: saw ***", "[remote rejected] (pre-receive hook declined)", "; "} {
		if !strings.Contains(got.Detail, want) {
			t.Errorf("detail lacks %q: %s", want, got.Detail)
		}
	}
	for _, unwanted := range []string{token, "To file:", "Done", "hint:", "\t", "\n"} {
		if strings.Contains(got.Detail, unwanted) {
			t.Errorf("detail holds %q: %q", unwanted, got.Detail)
		}
	}
}

// web serves the fixture's upstream over HTTPS to whoever has token, anyone if
// it is "", behind a proxy that takes every host there.
type web struct {
	proxy      string
	mu         sync.Mutex
	requested  map[string]bool
	authorized map[string]bool
}

func serveUpstream(f *fixture, token string) *web {
	f.t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		f.t.Fatal(err)
	}
	f.git(f.upstream, "config", "http.receivepack", "true")
	backend := &cgi.Handler{Path: gitPath, Args: []string{"http-backend"}, Env: []string{
		"GIT_PROJECT_ROOT=" + f.base, "GIT_HTTP_EXPORT_ALL=1",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
	}}
	w := &web{requested: map[string]bool{}, authorized: map[string]bool{}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.requested[r.Host] = true
		if r.Header.Get("Authorization") != "" {
			w.authorized[r.Host] = true
		}
		w.mu.Unlock()
		user, password, ok := r.BasicAuth()
		if token != "" && (!ok || user != "x-access-token" || password != token) {
			out.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			out.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(out, r)
	}))
	f.t.Cleanup(server.Close)
	proxy := httptest.NewServer(tunnelTo(server.Listener.Addr().String()))
	f.t.Cleanup(proxy.Close)
	w.proxy = proxy.URL
	return w
}

func tunnelTo(address string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		server, err := net.Dial("tcp", address)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer server.Close()
		client, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() {
			io.Copy(server, buffered)
			server.Close()
		}()
		io.Copy(client, server)
	}
}

// shadowGit has the fixture's daemon run, in place of git, one that runs script
// before the real one. It serves the daemons made after it.
func shadowGit(f *fixture, script string) {
	f.t.Helper()
	if f.daemonMade {
		f.t.Fatal("shadowGit: the daemon is already made")
	}
	f.gitPath = writeShadow(f, script)
}

// shadowGitOnPath puts the same git in front of PATH, so that it also sees a git
// run by name. A test that needs that cannot run in parallel.
func shadowGitOnPath(f *fixture, script string) {
	f.t.Helper()
	shadow := writeShadow(f, script)
	f.t.Setenv("PATH", filepath.Dir(shadow)+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.gitPath = shadow
}

func writeShadow(f *fixture, script string) (path string) {
	f.t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		f.t.Fatal(err)
	}
	path = filepath.Join(f.base, "bin", "git")
	f.writeScript(path, script+"\nexec '"+realGit+`' "$@"`)
	return path
}

// logGit records the arguments of every git run from PATH.
func logGit(f *fixture) (log string) {
	f.t.Helper()
	log = filepath.Join(f.base, "argv.log")
	shadowGitOnPath(f, `printf '%s\n' "$*" >> '`+log+`'`)
	return log
}

func TestTokenGoesToGitHubOnly(t *testing.T) {
	const token = "fake-push-token"
	f := newFixture(t)
	w := serveUpstream(f, token)
	log := logGit(f)
	p := f.pusher()
	p.protocols = ""
	p.token = fixedToken(token)
	p.extraEnv = []string{"https_proxy=" + w.proxy, "GIT_SSL_NO_VERIFY=true"}
	publish := func(host string, pub relay.Publication) relay.Outcome {
		session := f.session()
		session.URL = "https://" + host + "/o/r.git"
		return outcomeOf(t)(p.publish(context.Background(), session, []relay.Publication{pub}))
	}
	base := f.shared("base")
	elsewhere := f.shared("elsewhere", base)
	tip := f.quarantined("tip", base)

	wantResult(t, publish("github.com", relay.Publication{Ref: branch, New: tip}), relay.Accepted)
	if got := f.ref(branch); got != tip {
		t.Errorf("upstream has %q, want %q", got, tip)
	}

	wantResult(t, publish("git.example.test", relay.Publication{Ref: other, New: tip}), relay.Unreachable)

	// Telling a ref that moved from a refusal takes a second, authorized call.
	f.setRef(other, base)
	f.moveDuringPush(other, elsewhere)
	wantResult(t, publish("github.com", relay.Publication{Ref: other, Old: base, New: tip}), relay.Moved)

	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.requested["git.example.test"] {
		t.Error("git.example.test was never asked")
	}
	if w.authorized["git.example.test"] {
		t.Error("git.example.test was sent a credential")
	}
	argv, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range []string{" push ", " ls-remote "} {
		if !strings.Contains(string(argv), call) {
			t.Errorf("no%sin the argument log:\n%s", call, argv)
		}
	}
	if strings.Contains(string(argv), token) {
		t.Errorf("the token is in an argument list:\n%s", argv)
	}
}

// Part of a token would slip past the scrubbing, so a line cut short is dropped.
func TestCappedOutputEndsAtAWholeLine(t *testing.T) {
	t.Parallel()
	out := &capped{max: 20}
	for _, part := range []string{"first line\n", "fake-push-", "token\n", "more\n"} {
		if n, err := io.WriteString(out, part); n != len(part) || err != nil {
			t.Fatalf("Write(%q) = %d, %v", part, n, err)
		}
	}

	if got, want := out.String(), "first line\n"; got != want {
		t.Errorf("kept %q, want %q", got, want)
	}
}

func TestClassifyLostReply(t *testing.T) {
	t.Parallel()
	tip := strings.Repeat("a", 40)
	report := "To https://github.com/o/r.git\n" +
		"!\t" + tip + ":" + branch + "\t[remote failure] (remote failed to report status)\n" +
		"Done\n"

	got, settled := classify(report, []relay.Publication{{Ref: branch, New: tip}})

	if !settled || got != relay.Unreachable {
		t.Errorf("classify = %d, %t, want %d, true", got, settled, relay.Unreachable)
	}
}
