package publisher

import (
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

const doltData = "refs/dolt/data"

// decoysOf are the refs git would take for ref, by its guessing of short names,
// when ref itself is not there.
func decoysOf(ref string) []string {
	return []string{
		"refs/" + ref, "refs/tags/" + ref, "refs/heads/" + ref,
		"refs/remotes/" + ref, "refs/remotes/" + ref + "/HEAD",
	}
}

func (f *fixture) refSet() map[string]string {
	f.t.Helper()
	set := map[string]string{}
	for _, line := range strings.Split(f.git(f.upstream, "for-each-ref", "--format=%(refname) %(objectname)"), "\n") {
		if name, object, found := strings.Cut(line, " "); found {
			set[name] = object
		}
	}
	return set
}

func (f *fixture) wantRefs(want map[string]string) {
	f.t.Helper()
	if got := f.refSet(); !maps.Equal(got, want) {
		f.t.Errorf("upstream has %v, want %v", got, want)
	}
}

func TestPublishWritesOnlyTheRefAsked(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{branch, doltData} {
		for _, decoy := range decoysOf(ref) {
			t.Run("an update of an absent "+ref+" beside "+decoy, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				base := f.shared("base")
				f.setRef(decoy, base)
				before := f.refSet()

				got := f.publish(relay.Publication{Ref: ref, Old: base, New: f.quarantined("tip", base)})

				wantResult(t, got, relay.Moved)
				f.wantRefs(before)
			})
			for where, atNew := range map[string]bool{"at its value": true, "elsewhere": false} {
				t.Run("a create of "+ref+" beside "+decoy+" "+where, func(t *testing.T) {
					t.Parallel()
					f := newFixture(t)
					base := f.shared("base")
					tip := f.shared("tip", base)
					f.setRef(decoy, map[bool]string{true: tip, false: base}[atNew])
					want := f.refSet()
					want[ref] = tip
					pub := relay.Publication{Ref: ref, New: tip}

					wantResult(t, f.publish(pub), relay.Accepted)
					f.wantRefs(want)

					// Again, it is up to date, on the ref itself.
					wantResult(t, f.publish(pub), relay.Accepted)
					f.wantRefs(want)
				})
			}
		}
	}
}

func TestPublishOfSeveralRefsBesideADecoy(t *testing.T) {
	t.Parallel()
	arrange := func(t *testing.T) (f *fixture, base, tip string) {
		f = newFixture(t)
		base = f.shared("base")
		f.setRef(other, base)
		f.setRef("refs/heads/"+branch, base)
		f.setRef("refs/heads/"+doltData, base)
		return f, base, f.quarantined("tip", base)
	}
	t.Run("one stale lease stops the whole push", func(t *testing.T) {
		t.Parallel()
		f, base, tip := arrange(t)
		before := f.refSet()

		got := f.publish(
			relay.Publication{Ref: other, Old: base, New: tip},
			relay.Publication{Ref: branch, Old: base, New: tip},
		)

		wantResult(t, got, relay.Moved)
		f.wantRefs(before)
	})
	t.Run("each ref is written under its own name", func(t *testing.T) {
		t.Parallel()
		f, base, tip := arrange(t)
		want := f.refSet()
		want[other], want[branch], want[doltData] = tip, tip, tip

		got := f.publish(
			relay.Publication{Ref: other, Old: base, New: tip},
			relay.Publication{Ref: branch, New: tip},
			relay.Publication{Ref: doltData, New: tip},
		)

		wantResult(t, got, relay.Accepted)
		f.wantRefs(want)
	})
}

// gitTakes asks git itself about a ref name.
func gitTakes(t *testing.T, ref string) bool {
	t.Helper()
	err := exec.Command("git", "check-ref-format", ref).Run()
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return err == nil
}

// Git leaves out, without failing, a name in packed-refs that it does not take.
func TestPublishRefusesNamesGitWouldNotTake(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{
		"refs/heads/agents/a..b", "refs/heads/agents/.x", "refs/heads/agents/x/.y",
		"refs/heads/agents/x.lock", "refs/heads/agents/x.lock/y", "refs/heads/agents/x.",
		"refs/heads/agents/a@{b}", "refs/dolt/a..b", "refs/dolt/.x",
	} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			if gitTakes(t, ref) {
				t.Fatal("git takes this name")
			}
			f := newFixture(t)
			tip := f.quarantined("tip", f.shared("base"))
			minted := false
			p := f.pusher()
			p.logIn = func(context.Context, string) (relay.Login, error) {
				minted = true
				return relay.Login{}, nil
			}

			got := outcomeOf(t)(p.publish(context.Background(), f.session(),
				[]relay.Publication{{Ref: branch, New: tip}, {Ref: ref, New: tip}}))

			wantResult(t, got, relay.Refused)
			if minted {
				t.Error("a token was asked for")
			}
			f.wantRefs(map[string]string{})
		})
	}
	for _, ref := range []string{
		"refs/heads/agents/@", "refs/heads/agents/a.b@c", "refs/heads/agents/x.locked",
		"refs/heads/agents/{x}", "refs/heads/agents/ü", "refs/heads/agents/-x", "refs/dolt/a.b",
	} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			if !gitTakes(t, ref) {
				t.Fatal("git does not take this name")
			}
			f := newFixture(t)
			tip := f.shared("tip")

			wantResult(t, f.publish(relay.Publication{Ref: ref, New: tip}), relay.Accepted)

			f.wantRefs(map[string]string{ref: tip})
		})
	}
}

// Should git leave a ref out all the same, a success does not stand for it.
func TestPublishIsNotAcceptedForARefGitLeftOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tip := f.quarantined("tip", f.shared("base"))
	shadowGit(f, `case " $* " in *" push "*) grep -v '`+other+`' "$GIT_DIR/packed-refs" > "$GIT_DIR/kept"; mv "$GIT_DIR/kept" "$GIT_DIR/packed-refs" ;; esac`)

	got := f.publish(relay.Publication{Ref: branch, New: tip}, relay.Publication{Ref: other, New: tip})

	wantResult(t, got, relay.Refused)
	if !strings.Contains(got.Detail, other) {
		t.Errorf("detail = %q, want it to name %s", got.Detail, other)
	}
}

// The repository a push is made from holds the refs to publish, and nothing of
// it outlives the publish.
func TestPushRepositoryHoldsTheRefsAndIsRemoved(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	held := filepath.Join(f.base, "packed-refs")
	shadowGit(f, `case " $* " in *" push "*) cp "$GIT_DIR/packed-refs" '`+held+`' ;; esac`)
	s := f.server()
	d := start(t, s, shortSocket(t))
	base := f.shared("base")
	tip := f.quarantined("tip", base)
	publish := func(pubs ...relay.Publication) {
		t.Helper()
		d.client.Publish(f.session())(context.Background(), pubs)
		left, err := filepath.Glob(filepath.Join(s.State, "*", "*"))
		if err != nil || len(left) != 0 {
			t.Errorf("left behind: %q, %v", left, err)
		}
	}

	publish(relay.Publication{Ref: branch, New: tip}, relay.Publication{Ref: doltData, New: tip})

	written, err := os.ReadFile(held)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(written)), "\n")
	slices.Sort(lines)
	want := []string{tip + " " + doltData, tip + " " + branch}
	slices.Sort(want)
	if !slices.Equal(lines, want) {
		t.Errorf("packed-refs = %q, want %q", lines, want)
	}
	// Refused by the walk, by the upstream, and failed by the daemon.
	publish(relay.Publication{Ref: branch, Old: tip, New: base})
	f.hook(f.upstream, "pre-receive", "exit 1")
	publish(relay.Publication{Ref: other, New: tip})
	publish(relay.Publication{Ref: other, New: strings.Repeat("1", 40)})
}

// git ls-remote matches the tail of a name, so a decoy at New answers beside the
// ref that a rejected push never made: taken for it, the push would pass for
// done.
func TestRejectedPublishIsNotAnsweredByADecoy(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{branch, doltData} {
		for _, decoy := range decoysOf(ref) {
			t.Run(decoy, func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				tip := f.shared("tip")
				f.setRef(decoy, tip)
				f.hook(f.upstream, "pre-receive", "exit 1")
				before := f.refSet()

				got := f.publish(relay.Publication{Ref: ref, New: tip})

				wantResult(t, got, relay.Refused)
				f.wantRefs(before)
			})
		}
	}
}
