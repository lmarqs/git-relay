package publisher

import (
	"context"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

const (
	tag        = "refs/tags/v1"
	mainBranch = "refs/heads/main"
)

// Over https git hands the push to a second git, which matches names again.
func overEachTransport(t *testing.T, test func(t *testing.T, f *fixture, remote transport)) {
	t.Parallel()
	for _, name := range []string{"file", "https"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, newFixture(t), transport(name))
		})
	}
}

type transport string

// publish makes its daemon only now, so that a shadowGit set before serves it.
func (remote transport) publish(f *fixture, pubs ...relay.Publication) relay.Outcome {
	f.t.Helper()
	p, session := f.pusher(), f.session()
	if remote == "https" {
		w := serveUpstream(f, "")
		p.protocols = ""
		p.extraEnv = []string{"https_proxy=" + w.proxy, "GIT_SSL_NO_VERIFY=true"}
		session.URL = "https://github.com/o/r.git"
	}
	return outcomeOf(f.t)(p.publish(context.Background(), session, pubs))
}

// annotate makes, in the quarantine, a tag object that leads to target.
func (f *fixture) annotate(target, kind, message string) string {
	f.t.Helper()
	return f.quarantinedObject("tag", "object "+target+"\ntype "+kind+"\ntag v1\n"+
		"tagger Test <test@example.test> 1 +0000\n\n"+message+"\n")
}

// beforeThePush runs a git command on the upstream once the daemon has listed its
// refs and is about to push.
func (f *fixture) beforeThePush(args string) {
	f.t.Helper()
	shadowGit(f, `case " $* " in *" push "*) env -u GIT_DIR -u GIT_OBJECT_DIRECTORY -u GIT_ALTERNATE_OBJECT_DIRECTORIES `+
		`git --git-dir='`+f.upstream+`' `+args+` ;; esac`)
}

func TestPublishRewrites(t *testing.T) {
	overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
		base := f.shared("base")
		f.setRef(mainBranch, base)
		tip := f.quarantined("unrelated")

		wantResult(t, remote.publish(f, relay.Publication{Ref: mainBranch, Old: base, New: tip}), relay.Accepted)

		f.wantRefs(map[string]string{mainBranch: tip})
	})
}

func TestPublishTags(t *testing.T) {
	t.Parallel()
	kinds := map[string]func(f *fixture) string{
		"light":     func(f *fixture) string { return f.quarantined("tip") },
		"annotated": func(f *fixture) string { return f.annotate(f.quarantined("tip"), "commit", "one") },
		"to a blob": func(f *fixture) string { return f.quarantinedObject("blob", "text") },
		"annotated, to a blob": func(f *fixture) string {
			return f.annotate(f.quarantinedObject("blob", "text"), "blob", "one")
		},
		"to a tree": func(f *fixture) string {
			return f.git(f.relayRepo, "rev-parse", f.shared("base")+"^{tree}")
		},
	}
	for name, object := range kinds {
		t.Run(name, func(t *testing.T) {
			overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
				want := object(f)

				wantResult(t, remote.publish(f, relay.Publication{Ref: tag, New: want}), relay.Accepted)

				f.wantRefs(map[string]string{tag: want})
			})
		})
	}
	t.Run("replaced", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			old, replacement := f.shared("old"), f.annotate(f.quarantined("tip"), "commit", "two")
			f.setRef(tag, old)

			wantResult(t, remote.publish(f, relay.Publication{Ref: tag, Old: old, New: replacement}), relay.Accepted)

			f.wantRefs(map[string]string{tag: replacement})
		})
	})
	t.Run("replaced since Old", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			old, elsewhere := f.shared("old"), f.shared("elsewhere")
			f.setRef(tag, elsewhere)

			wantResult(t, remote.publish(f, relay.Publication{Ref: tag, Old: old, New: f.quarantined("tip")}), relay.Moved)

			f.wantRefs(map[string]string{tag: elsewhere})
		})
	})
}

func TestPublishDeletes(t *testing.T) {
	for _, ref := range []string{branch, tag, doltData} {
		t.Run(ref, func(t *testing.T) {
			overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
				old := f.shared("old")
				f.setRef(ref, old)
				f.setRef(other, old)

				wantResult(t, remote.publish(f, relay.Publication{Ref: ref, Old: old}), relay.Accepted)

				f.wantRefs(map[string]string{other: old})
			})
		})
	}
	t.Run("not a ref that moved", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			old, elsewhere := f.shared("old"), f.shared("elsewhere")
			f.setRef(branch, elsewhere)

			wantResult(t, remote.publish(f, relay.Publication{Ref: branch, Old: old}), relay.Moved)

			f.wantRefs(map[string]string{branch: elsewhere})
		})
	})
	t.Run("not a ref the upstream keeps", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			old := f.shared("old")
			f.setRef(branch, old)
			f.hook(f.upstream, "pre-receive", "echo no thanks >&2; exit 1")

			got := remote.publish(f, relay.Publication{Ref: branch, Old: old})

			wantResult(t, got, relay.Refused)
			if !strings.Contains(got.Detail, "remote: no thanks") {
				t.Errorf("detail lacks what the upstream said: %s", got.Detail)
			}
			f.wantRefs(map[string]string{branch: old})
		})
	})
}

func TestPublishMixesAll(t *testing.T) {
	arrange := func(f *fixture) (old string, pubs []relay.Publication) {
		old = f.shared("old")
		for _, ref := range []string{mainBranch, branch, tag} {
			f.setRef(ref, old)
		}
		return old, []relay.Publication{
			{Ref: mainBranch, Old: old, New: f.quarantined("unrelated")},
			{Ref: other, New: f.quarantined("new", old)},
			{Ref: tag, Old: old, New: f.annotate(f.quarantined("tagged"), "commit", "two")},
			{Ref: doltData, New: f.quarantined("store")},
			{Ref: branch, Old: old},
		}
	}
	t.Run("all are published", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			_, pubs := arrange(f)
			want := map[string]string{}
			for _, pub := range pubs[:4] {
				want[pub.Ref] = pub.New
			}

			wantResult(t, remote.publish(f, pubs...), relay.Accepted)

			f.wantRefs(want)
		})
	})
	for stale := range 5 {
		t.Run("one stale lease leaves all as they were", func(t *testing.T) {
			overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
				old, pubs := arrange(f)
				f.setRef(pubs[stale].Ref, f.shared("elsewhere", old))
				before := f.refSet()

				wantResult(t, remote.publish(f, pubs...), relay.Moved)

				f.wantRefs(before)
			})
		})
	}
}

// Git deletes a lookalike of a ref that is not there.
func TestDeletingAnAbsentRefDeletesNothing(t *testing.T) {
	moments := map[string]func(f *fixture, old string){
		"gone before": func(*fixture, string) {},
		"gone after the listing": func(f *fixture, old string) {
			f.setRef(branch, old)
			f.beforeThePush("update-ref -d " + branch)
		},
	}
	for moment, arrange := range moments {
		t.Run(moment, func(t *testing.T) {
			for _, decoy := range append(decoysOf(branch), other) {
				t.Run(decoy, func(t *testing.T) {
					overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
						old := f.shared("old")
						f.setRef(decoy, old)
						arrange(f, old)

						wantResult(t, remote.publish(f, relay.Publication{Ref: branch, Old: old}), relay.Moved)

						f.wantRefs(map[string]string{decoy: old})
					})
				})
			}
		})
	}
	t.Run("nor what is pushed with it", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			old := f.shared("old")
			decoy := "refs/heads/" + branch
			f.setRef(decoy, old)
			f.setRef(branch, old)
			f.beforeThePush("update-ref -d " + branch)

			got := remote.publish(f, relay.Publication{Ref: other, New: f.quarantined("tip")}, relay.Publication{Ref: branch, Old: old})

			wantResult(t, got, relay.Moved)
			f.wantRefs(map[string]string{decoy: old})
		})
	})
	t.Run("nor a lookalike's own", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			old := f.shared("old")
			far := "refs/heads/refs/heads/" + branch
			f.setRef(far, old)
			f.setRef(branch, old)
			tip := f.quarantined("tip")

			got := remote.publish(f, relay.Publication{Ref: branch, Old: old}, relay.Publication{Ref: far, Old: old, New: tip})

			wantResult(t, got, relay.Accepted)
			f.wantRefs(map[string]string{far: tip})
		})
	})
}

// A push that git will not make because of a lookalike has reached the upstream,
// and pushing again later does not help.
func TestPublishBesideALookalikeIsRefusedNotUnreachable(t *testing.T) {
	decoy := "refs/heads/" + branch
	want := "git cannot tell " + branch + " from " + decoy
	publishes := map[string]struct {
		pub        func(f *fixture, old string) relay.Publication
		transports []transport
	}{
		"a deletion": {func(_ *fixture, old string) relay.Publication {
			return relay.Publication{Ref: branch, Old: old}
		}, []transport{"file", "https"}},
		"an update": {func(f *fixture, old string) relay.Publication {
			return relay.Publication{Ref: branch, Old: old, New: f.quarantined("tip")}
		}, []transport{"https"}},
		"a new ref": {func(f *fixture, _ string) relay.Publication {
			return relay.Publication{Ref: branch, New: f.quarantined("tip")}
		}, []transport{"https"}},
	}
	for name, c := range publishes {
		for _, remote := range c.transports {
			t.Run(name+" over "+string(remote), func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				old := f.shared("old")
				f.setRef(decoy, old)
				pub := c.pub(f, old)
				if pub.Old != "" {
					f.setRef(branch, old)
				}
				before := f.refSet()

				got := remote.publish(f, pub)

				wantResult(t, got, relay.Refused)
				if got.Detail != want {
					t.Errorf("detail = %q, want %q", got.Detail, want)
				}
				f.wantRefs(before)
			})
		}
	}
	t.Run("both in one push", func(t *testing.T) {
		overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
			tip := f.quarantined("tip")

			got := remote.publish(f, relay.Publication{Ref: branch, New: tip}, relay.Publication{Ref: decoy, New: tip})

			wantResult(t, got, relay.Refused)
			if got.Detail != want {
				t.Errorf("detail = %q, want %q", got.Detail, want)
			}
			f.wantRefs(map[string]string{})
		})
	})
}

// Upstream hashes what it receives, so an object under another's name reaches no
// ref there.
func TestPublishOfAForgedObjectChangesNothing(t *testing.T) {
	overEachTransport(t, func(t *testing.T, f *fixture, remote transport) {
		old := f.shared("old")
		f.setRef(branch, old)
		tip := f.commit(f.relayRepo, nil, "tip", nil)
		f.forge(tip, old)

		if got := remote.publish(f, relay.Publication{Ref: branch, Old: old, New: tip}); got.Result == relay.Accepted {
			t.Error("a forged object was accepted")
		}

		f.wantRefs(map[string]string{branch: old})
	})
}
