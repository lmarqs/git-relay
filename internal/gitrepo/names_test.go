package gitrepo

import (
	"context"
	"maps"
	"reflect"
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
			dolt := "refs/dolt/" + name
			want := map[string]string{
				"refs/heads/main": commit, "refs/heads/" + name: commit, "refs/heads/w-" + name: commit,
				"refs/tags/" + name: commit, dolt: commit,
			}

			for range 3 {
				refreshInto(t, r, want)
			}

			s, err := r.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if s.Head != name || s.Dolt[name] != commit {
				t.Errorf("Head = %q, Dolt = %q, want %q and %q", s.Head, s.Dolt, name, name)
			}
			if got := headOf(t, r); got != "refs/heads/"+name {
				t.Errorf("HEAD = %q, want %q", got, "refs/heads/"+name)
			}

			u.setHead(t, "main")
			u.push(t, ":refs/heads/"+name, ":refs/heads/agents/w-"+name, ":refs/tags/"+name, ":"+dolt)
			onlyMain := map[string]string{"refs/heads/main": commit}
			refreshInto(t, r, onlyMain)
			refreshInto(t, r, onlyMain)
			if s, err = r.Snapshot(context.Background()); err != nil || len(s.Dolt) != 0 {
				t.Errorf("Dolt = %q, %v, want none", s.Dolt, err)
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
			relaytest.Git(t, v.repo.Path(), "symbolic-ref", "refs/relay/HEAD", "refs/relay/heads/up-"+name)
			v.orphan(t, "store")
			store := v.commit(t, map[string]string{"manifest": "1"})
			v.ref(t, "refs/relay/dolt/"+name, store)
			grown := v.commit(t, map[string]string{"manifest": "2"})
			v.checkout(t, held)
			clean := v.commit(t, map[string]string{"f": "1"})
			large := v.commit(t, map[string]string{"big.bin": zeros(blobLimit + 1)})

			type vetted struct {
				target, revisions string
				files             []string
			}
			for _, c := range []struct {
				update relay.Update
				want   vetted
			}{
				{relay.Update{Ref: "refs/heads/" + name, New: clean},
					vetted{"agents/" + name, clean + " --not " + held, []string{"f"}}},
				{relay.Update{Ref: "refs/heads/" + name, New: large},
					vetted{"agents/" + name, large + " --not " + held, []string{"big.bin", "f"}}},
				{relay.Update{Ref: "refs/heads/up-" + name, New: clean},
					vetted{"up-" + name, clean + " --not " + held, []string{"f"}}},
				{relay.Update{Ref: "refs/dolt/" + name, Old: store, New: grown},
					vetted{name, grown + " --not " + store, []string{"manifest"}}},
			} {
				var got vetted
				s, err := v.repo.Snapshot(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				refusal := relay.AcceptPush(context.Background(), "o/r", relay.Remote{}, "worker-1", s, []relay.Update{c.update}, relay.PushDeps{
					Commits: v.repo.Commits(),
					Ask: func(_ context.Context, _ string, input any) ([]string, error) {
						in := input.(relay.RefInput)
						got.target = in.Target.Name
						for _, file := range in.Files {
							got.files = append(got.files, file.Path)
						}
						// A branch's files are listed again for what merging it would change.
						slices.Sort(got.files)
						got.files = slices.Compact(got.files)
						return nil, nil
					},
					RunChecks: func(_ context.Context, r relay.Request) (map[string][]relay.Finding, error) {
						got.revisions = r.Revisions
						return nil, nil
					},
					Lock: func(context.Context) (map[string]string, error) {
						return map[string]string{c.update.Ref: c.update.Old}, nil
					},
					Publish: func(context.Context, []relay.Publication) (relay.Outcome, error) {
						return relay.Outcome{Result: relay.Accepted}, nil
					},
				})

				if refusal != "" || !reflect.DeepEqual(got, c.want) {
					t.Errorf("%q: refusal = %q, vetted %+v, want %+v", c.update.Ref, refusal, got, c.want)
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
