package gitrepo

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// Git takes each of these in a ref name, and Go's whitespace-aware splitting and
// trimming take what is unusual in them for a blank.
var spacedNames = []string{
	"release\u00a0notes", "trailing\u00a0", "\u3000leading", "line\u2028separator", "next\u0085line",
}

func TestRefreshKeepsNamesThatHoldUnicodeSpaces(t *testing.T) {
	t.Parallel()
	for _, name := range spacedNames {
		t.Run(strconv.QuoteToASCII(name), func(t *testing.T) {
			t.Parallel()
			r := newRepo(t)
			u := newUpstream(t, r)
			commit := u.work.Commit(t, "one", nil)
			u.push(t, commit+":refs/heads/main", commit+":refs/heads/"+name, commit+":refs/heads/agents/w-"+name,
				commit+":refs/tags/"+name, commit+":refs/dolt/"+name)
			u.setHead(t, name)
			pattern := "refs/dolt/" + name
			editPolicy(t, r, []string{pattern}, nil)
			if got := publishRefs(t, r); !slices.Equal(got, []string{pattern}) {
				t.Fatalf("policy = %q, want %q", got, pattern)
			}
			want := map[string]string{
				"refs/heads/main": commit, "refs/heads/" + name: commit, "refs/heads/w-" + name: commit,
				"refs/tags/" + name: commit, pattern: commit,
			}

			for range 3 {
				refreshInto(t, r, want)
			}

			s, err := r.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if s.Head != name || !slices.Equal(s.DoltPolicy, []string{pattern}) {
				t.Errorf("Head = %q, DoltPolicy = %q, want %q and %q", s.Head, s.DoltPolicy, name, pattern)
			}
			if got := headOf(t, r); got != "refs/heads/"+name {
				t.Errorf("HEAD = %q, want %q", got, "refs/heads/"+name)
			}

			u.setHead(t, "main")
			u.push(t, ":refs/heads/"+name, ":refs/heads/agents/w-"+name, ":refs/tags/"+name, ":"+pattern)
			onlyMain := map[string]string{"refs/heads/main": commit}
			refreshInto(t, r, onlyMain)
			refreshInto(t, r, onlyMain)
			editPolicy(t, r, nil, []string{pattern})
			if s, err = r.Snapshot(context.Background()); err != nil || len(s.DoltPolicy) != 0 {
				t.Errorf("DoltPolicy = %q, %v, want none", s.DoltPolicy, err)
			}
		})
	}
}

func refreshInto(t *testing.T, r *Repo, want map[string]string) {
	t.Helper()
	if _, err := relay.Refresh(context.Background(), r.Mirror(anonymous)); err != nil {
		t.Fatal(err)
	}
	if got := managedRefs(t, r); !maps.Equal(got, want) {
		t.Fatalf("refs = %q, want %q", got, want)
	}
}

func TestAcceptPushVetsNamesThatHoldUnicodeSpaces(t *testing.T) {
	t.Parallel()
	for _, name := range spacedNames {
		t.Run(strconv.QuoteToASCII(name), func(t *testing.T) {
			t.Parallel()
			v := newVetting(t)
			setUpstreamURL(t, v.repo, "https://github.com/o/r")
			// What the upstream holds under such a name is not vetted again.
			held := v.commit(t, map[string]string{".github/x.yml": "x"})
			v.ref(t, "refs/relay/heads/up-"+name, held)
			v.orphan(t, "store")
			store := v.commit(t, map[string]string{"manifest": "1"})
			v.ref(t, "refs/relay/dolt/"+name, store)
			grown := v.commit(t, map[string]string{"manifest": "2"})
			editPolicy(t, v.repo, []string{"refs/dolt/" + name}, nil)
			v.checkout(t, held)
			clean := v.commit(t, map[string]string{"f": "1"})
			large := v.commit(t, map[string]string{"big.bin": zeros(blobLimit + 1)})

			branches := []string{"refs/relay/heads/*"}
			for _, c := range []struct {
				update  relay.Update
				refusal string
				except  []string // what the scanner is told to leave out
			}{
				{relay.Update{Ref: "refs/heads/" + name, New: clean}, "", branches},
				{relay.Update{Ref: "refs/heads/" + name, New: large},
					"push refused: " + name + " adds big.bin, over 5 MiB", nil},
				{relay.Update{Ref: "refs/heads/up-" + name, New: clean},
					"up-" + name + " belongs to the upstream; push a new branch", nil},
				{relay.Update{Ref: "refs/dolt/" + name, Old: store, New: grown}, "",
					append(branches, "refs/relay/dolt/"+name)},
			} {
				var except []string
				s, err := v.repo.Snapshot(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				refusal := relay.AcceptPush(context.Background(), "worker-1", s, []relay.Update{c.update}, relay.PushDeps{
					Commits: v.repo.Commits(),
					Scan: func(_ context.Context, r relay.Range) (relay.Findings, error) {
						except = r.Except
						return relay.Findings{}, nil
					},
					Lock: func(context.Context) (map[string]string, error) {
						return map[string]string{c.update.Ref: c.update.Old}, nil
					},
					Publish: func(context.Context, []relay.Publication) (relay.Outcome, error) {
						return relay.Outcome{Result: relay.Accepted}, nil
					},
				})

				if refusal != c.refusal {
					t.Errorf("%q: refusal = %q, want %q", c.update.Ref, refusal, c.refusal)
				}
				if !slices.Equal(except, c.except) {
					t.Errorf("%q: scanned except %q, want %q", c.update.Ref, except, c.except)
				}
			}
		})
	}
}

func (u upstream) setHead(t *testing.T, branch string) {
	t.Helper()
	relaytest.Git(t, u.dir, "symbolic-ref", "HEAD", "refs/heads/"+branch)
}

func headOf(t *testing.T, r *Repo) string {
	t.Helper()
	return relaytest.Git(t, r.Path(), "symbolic-ref", "HEAD")
}
