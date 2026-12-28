package publisher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// A failure of the daemon's own says nothing about the upstream: an Outcome
// would have it recorded as an outage.
func TestLocalFailureIsNoOutcome(t *testing.T) {
	cases := map[string]struct {
		arrange func(f *fixture, s *Server) []relay.Publication
		asked   int32 // calls of the token function
		logged  string
		hangs   string // the subcommand of the daemon's git that never answers
	}{
		"no room for the repository": {func(f *fixture, _ *Server) []relay.Publication {
			scratch := filepath.Join(f.base, "state", "publishing")
			if err := os.RemoveAll(scratch); err != nil {
				t.Fatal(err)
			}
			f.write(scratch, nil)
			return []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}
		}, 0, "not a directory", ""},
		"a directory outside the root": {func(f *fixture, _ *Server) []relay.Publication {
			tip := f.quarantined("tip")
			f.quarantine = filepath.Join(f.base, "elsewhere")
			f.mkdir(f.quarantine)
			return []relay.Publication{{Ref: branch, New: tip}}
		}, 0, "/elsewhere", ""},
		"a pushed object in a store outside the root": {func(f *fixture, _ *Server) []relay.Publication {
			tip := f.quarantined("tip")
			f.store(f.quarantine, tip[:2], filepath.Join(f.base, "elsewhere"))
			return []relay.Publication{{Ref: branch, New: tip}}
		}, 0, "is a symbolic link", ""},
		"reading the objects runs out of time": {func(f *fixture, _ *Server) []relay.Publication {
			old := f.shared("old")
			f.setRef(branch, old)
			tip := f.quarantined("tip", old)
			return []relay.Publication{{Ref: branch, Old: old, New: tip}}
		}, 0, "deadline exceeded", "cat-file"},
		"an object that is not there": {func(f *fixture, _ *Server) []relay.Publication {
			return []relay.Publication{
				{Ref: branch, New: f.quarantined("tip")},
				{Ref: other, New: strings.Repeat("1", 40)},
			}
		}, 0, "cannot read " + strings.Repeat("1", 40), ""},
		"an unusable App key": {func(f *fixture, _ *Server) []relay.Publication {
			return []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}
		}, 1, "not an RSA private key", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			logged := captureLog(t)
			f := newFixture(t)
			var hung string
			if c.hangs != "" {
				hung = hang(f, c.hangs)
			}
			s := f.server()
			if hung != "" {
				s.PublishTimeout = time.Second
				s.Limit = relaytest.ClockFrom(relaytest.Appears(t, hung))
			}
			var asked atomic.Int32
			s.PushLogin = func(context.Context, string) (relay.Login, error) {
				asked.Add(1)
				if c.asked > 0 {
					unusable := tokenError{"the App key is not an RSA private key", relay.ErrNotAsked}
					return relay.Login{}, fmt.Errorf("token: %w", unusable)
				}
				return relay.Login{}, nil
			}
			d := start(t, s, shortSocket(t))
			pubs := c.arrange(f, s)

			got, err := d.client.Publish(f.session())(context.Background(), pubs)

			if got != (relay.Outcome{}) || err == nil || !strings.Contains(err.Error(), "could not start the push") {
				t.Errorf("Publish = %+v, %v, want no outcome and an error", got, err)
			}
			if err != nil && strings.Contains(err.Error(), f.base) {
				t.Errorf("the answer names a path of the server: %v", err)
			}
			if hung != "" {
				if late := relaytest.Since(t, hung) - s.PublishTimeout; late >= pipeWait {
					t.Errorf("answered %s after the time ran out", late)
				}
			}
			if asked.Load() != c.asked {
				t.Errorf("the token function ran %d times, want %d", asked.Load(), c.asked)
			}
			if !strings.Contains(logged.String(), c.logged) {
				t.Errorf("logged %q, want %q", logged.String(), c.logged)
			}
			if refs := f.refs(); refs != "" && !strings.Contains(name, "reading") {
				t.Errorf("upstream has refs:\n%s", refs)
			}
		})
	}
}
