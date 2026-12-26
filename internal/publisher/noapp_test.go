package publisher

import (
	"context"
	"testing"

	"github.com/lmarqs/worker/internal/githubapp"
	"github.com/lmarqs/worker/internal/relay"
)

// With no App installed, a push goes out without credentials.
func TestPublishWithoutAnApp(t *testing.T) {
	f := newFixture(t)
	w := serveUpstream(f, "")
	app, err := githubapp.New("", nil)
	if err != nil {
		t.Fatal(err)
	}
	p := f.pusher()
	p.protocols = ""
	p.token = app.PushToken
	p.extraEnv = []string{"https_proxy=" + w.proxy, "GIT_SSL_NO_VERIFY=true"}
	session := f.session()
	session.URL = "https://github.com/o/r.git"
	tip := f.quarantined("tip", f.shared("base"))

	got := outcomeOf(t)(p.publish(context.Background(), session, []relay.Publication{{Ref: branch, New: tip}}))

	wantResult(t, got, relay.Accepted)
	if at := f.ref(branch); at != tip {
		t.Errorf("upstream has %q, want %q", at, tip)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.requested["github.com"] || w.authorized["github.com"] {
		t.Errorf("asked = %t, with a credential = %t", w.requested["github.com"], w.authorized["github.com"])
	}
}
