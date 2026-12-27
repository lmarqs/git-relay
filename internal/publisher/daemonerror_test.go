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

	"github.com/lmarqs/worker/internal/relay"
	"github.com/lmarqs/worker/internal/relaytest"
)

// localFault is how a Token says that it failed before asking anything.
type localFault struct{}

func (localFault) Error() string { return "the App key is not an RSA private key" }
func (localFault) Local() bool   { return true }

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
		"the history walk runs out of time": {func(f *fixture, _ *Server) []relay.Publication {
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
			s.PushToken = func(context.Context, string) (string, error) {
				asked.Add(1)
				if c.asked > 0 {
					return "", fmt.Errorf("token: %w", localFault{})
				}
				return "", nil
			}
			d := start(t, s, shortSocket(t))
			pubs := c.arrange(f, s)

			got, err := d.client.Publish(f.session())(context.Background(), pubs)

			if got != (relay.Outcome{}) || err == nil || !strings.Contains(err.Error(), "could not start the push") {
				t.Errorf("Publish = %+v, %v, want no outcome and an error", got, err)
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
			if refs := f.refs(); refs != "" && !strings.Contains(name, "walk") {
				t.Errorf("upstream has refs:\n%s", refs)
			}
		})
	}
}
