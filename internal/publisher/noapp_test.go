package publisher

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/lmarqs/git-relay/internal/githubapp"
	"github.com/lmarqs/git-relay/internal/relay"
)

// With no App installed, a push to github.com is refused before it is tried,
// and one to another host goes out without credentials.
func TestPublishWithoutAnApp(t *testing.T) {
	t.Parallel()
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

// A github.com address no token is minted for is not tried either.
func TestPublishToAnUnsupportedGitHubAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	w := serveUpstream(f, "")
	var minted atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { minted.Add(1) }))
	t.Cleanup(api.Close)
	tip := f.quarantined("tip", f.shared("base"))
	for name, c := range map[string]struct {
		id     string
		key    []byte
		detail string
	}{
		"with an App":    {"12345", []byte("never read"), "unsupported GitHub address: use https://github.com/<owner>/<repo>"},
		"without an App": {"", nil, "no GitHub App on this server"},
	} {
		app, err := githubapp.New(c.id, c.key)
		if err != nil {
			t.Fatal(err)
		}
		app.API = api.URL
		p := f.pusher()
		p.protocols = ""
		p.token = app.PushToken
		p.extraEnv = []string{"https_proxy=" + w.proxy, "GIT_SSL_NO_VERIFY=true"}
		for _, url := range []string{"https://github.com/o/r.git/", "https://github.com:443/o/r.git"} {
			session := f.session()
			session.URL = url

			got := outcomeOf(t)(p.publish(context.Background(), session, []relay.Publication{{Ref: branch, New: tip}}))

			if want := (relay.Outcome{Result: relay.Refused, Detail: c.detail}); got != want {
				t.Errorf("%s, %s: outcome = %+v, want %+v", name, url, got, want)
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.requested) != 0 || minted.Load() != 0 {
		t.Errorf("asked the upstream as %v and the API %d times", w.requested, minted.Load())
	}
}
