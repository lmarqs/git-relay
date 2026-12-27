package publisher

import (
	"context"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

// A push that never ran asked the upstream nothing, so it is no outage.
func TestPushThatDoesNotStartIsNoOutcome(t *testing.T) {
	cases := map[string]func(t *testing.T, cancel context.CancelFunc){
		"git cannot be run":                  func(t *testing.T, _ context.CancelFunc) { t.Setenv("PATH", t.TempDir()) },
		"the caller is gone before it could": func(_ *testing.T, cancel context.CancelFunc) { cancel() },
	}
	for name, stop := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			pubs := []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			p := f.pusher()
			// The token is the last thing before the push.
			p.logIn = func(context.Context, string) (relay.Login, error) {
				stop(t, cancel)
				return relay.Login{}, nil
			}

			got, err := p.publish(ctx, f.session(), pubs)

			if got != (relay.Outcome{}) || err == nil {
				t.Errorf("publish = %+v, %v, want no outcome and an error", got, err)
			}
		})
	}
}
