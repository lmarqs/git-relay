package publisher

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

// JSON would replace the bytes that are not UTF-8, so the daemon would act on a
// name other than the one the git user pushed.
func TestClientSendsNothingThatJSONWouldChange(t *testing.T) {
	t.Parallel()
	socket := shortSocket(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		io.WriteString(w, `{"Result":1,"token":"t"}`)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	client := Client{Socket: socket}
	const bad = "\xff"
	session := Session{Repo: "/srv/git/o/r.git", URL: "https://github.com/o/r.git", Quarantine: "/srv/git/o/r.git/objects/q"}
	pub := relay.Publication{Ref: branch, New: strings.Repeat("1", 40)}
	with := func(change func(*Session, *relay.Publication)) (Session, []relay.Publication) {
		s, p := session, pub
		change(&s, &p)
		// The bad one comes second: every publication is looked at.
		return s, []relay.Publication{pub, p}
	}
	cases := map[string]func(*Session, *relay.Publication){
		"a ref":        func(_ *Session, p *relay.Publication) { p.Ref += bad },
		"an old ID":    func(_ *Session, p *relay.Publication) { p.Old = bad },
		"a new ID":     func(_ *Session, p *relay.Publication) { p.New += bad },
		"the repo":     func(s *Session, _ *relay.Publication) { s.Repo += bad },
		"the URL":      func(s *Session, _ *relay.Publication) { s.URL += bad },
		"a quarantine": func(s *Session, _ *relay.Publication) { s.Quarantine += bad },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			s, pubs := with(change)

			got, err := client.Publish(s)(context.Background(), pubs)

			want := relay.Outcome{Result: relay.Refused, Detail: "a ref or path that is not valid UTF-8 cannot be published"}
			if err != nil || got != want {
				t.Errorf("Publish = %+v, %v, want %+v", got, err, want)
			}
		})
	}
	t.Run("the URL of a token", func(t *testing.T) {
		login, err := client.ReadLogin(context.Background(), session.URL+bad)

		if err == nil || login != (relay.Login{}) {
			t.Errorf("ReadLogin = %q, %v, want an error", login, err)
		}
	})

	if got := asked.Load(); got != 0 {
		t.Errorf("%d requests left", got)
	}
}
