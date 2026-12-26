package publisher

import (
	"context"
	"testing"

	"github.com/lmarqs/worker/internal/githubapp"
	"github.com/lmarqs/worker/internal/relay"
)

// With no App installed, a push to github.com is refused before it is tried,
// and one to another host goes out without credentials.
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
	tip := f.quarantined("tip", f.shared("base"))
	publish := func(host string) relay.Outcome {
		session := f.session()
		session.URL = "https://" + host + "/o/r.git"
		return outcomeOf(t)(p.publish(context.Background(), session, []relay.Publication{{Ref: branch, New: tip}}))
	}
	asked := func(host string) (requested, authorized bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.requested[host], w.authorized[host]
	}

	got := publish("github.com")

	want := relay.Outcome{Result: relay.Refused, Detail: "no GitHub App on this server"}
	if got != want {
		t.Errorf("publish to github.com = %+v, want %+v", got, want)
	}
	if requested, _ := asked("github.com"); requested {
		t.Error("github.com was asked")
	}

	wantResult(t, publish("git.example.test"), relay.Accepted)

	if at := f.ref(branch); at != tip {
		t.Errorf("upstream has %q, want %q", at, tip)
	}
	if requested, authorized := asked("git.example.test"); !requested || authorized {
		t.Errorf("git.example.test: asked = %t, with a credential = %t", requested, authorized)
	}
}
