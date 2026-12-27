package relaytest_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/githubapp"
	"github.com/lmarqs/git-relay/internal/publisher"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// The daemon tells the App's failures apart only by the kinds relay names, which
// neither package's own tests see the other side of.
func TestPublishWithoutAnAppToken(t *testing.T) {
	t.Parallel()
	generated, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(generated)})
	unauthorized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(unauthorized.Close)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()

	for name, c := range map[string]struct {
		id      string
		key     []byte
		api     string
		want    relay.Outcome
		failure string // in the error that comes in place of an outcome
	}{
		"no App": {
			api:  closed.URL,
			want: relay.Outcome{Result: relay.Refused, Detail: "no GitHub App on this server"},
		},
		"a final refusal": {
			id: "12345", key: key, api: unauthorized.URL,
			want: relay.Outcome{Result: relay.Refused, Detail: "GET /repos/o/r/installation: 401 Unauthorized"},
		},
		"an unreachable GitHub": {
			id: "12345", key: key, api: closed.URL,
			want: relay.Outcome{Result: relay.Unreachable},
		},
		"an unusable key": {
			id: "12345", key: []byte("no key"), api: closed.URL,
			failure: "could not start the push",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, err := githubapp.New(c.id, c.key)
			if err != nil {
				t.Fatal(err)
			}
			app.API = c.api

			got, err := publishWith(t, withholding(t, app.PushLogin))

			if got != c.want {
				t.Errorf("outcome = %+v, want %+v", got, c.want)
			}
			if c.failure == "" && err != nil || c.failure != "" && (err == nil || !strings.Contains(err.Error(), c.failure)) {
				t.Errorf("Publish = %v, want the error %q", err, c.failure)
			}
		})
	}
}

// withholding is logIn, except that it gives none out: with one, or with none
// and no error, the daemon would push to github.com itself.
func withholding(t *testing.T, logIn publisher.LogIn) publisher.LogIn {
	return func(ctx context.Context, url string) (relay.Login, error) {
		if _, err := logIn(ctx, url); err != nil {
			return relay.Login{}, err
		}
		t.Error("the App answered with no error")
		return relay.Login{}, errors.New("the test lets no push out")
	}
}

// publishWith asks a daemon that logs in with logIn to publish a branch of a
// repository of its own to github.com.
func publishWith(t *testing.T, logIn publisher.LogIn) (relay.Outcome, error) {
	t.Helper()
	// Not t.TempDir: a Unix socket's path may hold little more than 100 bytes.
	dir, err := os.MkdirTemp("", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	root := filepath.Join(dir, "srv")
	repo := relaytest.NewBare(t, filepath.Join(root, "o", "r.git"))
	work := relaytest.NewWork(t)
	tip := work.Commit(t, "initial", map[string]string{"file": "one\n"})
	work.Git(t, "push", "-q", repo, "main")
	quarantine := filepath.Join(repo, "objects", "incoming-test")
	if err := os.Mkdir(quarantine, 0o755); err != nil {
		t.Fatal(err)
	}

	daemon := &publisher.Server{Root: root, State: filepath.Join(dir, "state"), PushLogin: logIn}
	socket := filepath.Join(dir, "p.sock")
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- daemon.ListenAndServe(ctx, socket) }()
	t.Cleanup(func() {
		stop()
		if err := <-served; err != nil {
			t.Errorf("the daemon: %v", err)
		}
	})
	for deadline := time.Now().Add(limit); ; time.Sleep(10 * time.Millisecond) {
		conn, err := net.Dial("unix", socket)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no daemon on %s: %v", socket, err)
		}
	}

	asking, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	session := publisher.Session{Repo: repo, URL: "https://github.com/o/r", Quarantine: quarantine}
	publish := publisher.Client{Socket: socket}.Publish(session)
	return publish(asking, []relay.Publication{{Ref: "refs/heads/agents/x", New: tip}})
}
