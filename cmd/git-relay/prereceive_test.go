package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

// The daemon is another user of the group, which no other test has: they all run
// as one.
func TestShareWithGroup(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside")
	writeMode(t, outside, 0o600)
	quarantine := filepath.Join(t.TempDir(), "incoming")
	pack := filepath.Join(quarantine, "pack")
	if err := os.MkdirAll(pack, 0o700); err != nil {
		t.Fatal(err)
	}
	object, program := filepath.Join(pack, "object"), filepath.Join(quarantine, "program")
	writeMode(t, object, 0o400)
	writeMode(t, program, 0o500)
	if err := os.Symlink(outside, filepath.Join(quarantine, "link")); err != nil {
		t.Fatal(err)
	}

	if _, err := shareWithGroup(quarantine); err != nil {
		t.Fatal(err)
	}

	for path, want := range map[string]os.FileMode{
		quarantine: 0o750, pack: 0o750, object: 0o440, program: 0o550, outside: 0o600,
	} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s has mode %o, want %o", filepath.Base(path), got, want)
		}
	}
}

func writeMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, nil, mode); err != nil {
		t.Fatal(err)
	}
}

func TestLentObjects(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("incoming", 0o700); err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs("incoming")
	if err != nil {
		t.Fatal(err)
	}
	deletes := relay.Publication{Ref: "refs/heads/gone", Old: "old"}
	brings := relay.Publication{Ref: "refs/heads/x", New: "new"}
	for name, c := range map[string]struct {
		quarantine   string
		publications []relay.Publication
		want         string // "" for an error
	}{
		"only deletes":                   {"", []relay.Publication{deletes}, "/srv/o/r.git/objects"},
		"brings objects":                 {"incoming", []relay.Publication{deletes, brings}, absolute},
		"brings some, and no quarantine": {"", []relay.Publication{deletes, brings}, ""},
	} {
		got, err := lentObjects("/srv/o/r.git", c.quarantine, c.publications)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: lentObjects = %q, %v; want %q", name, got, err, c.want)
		}
	}
}

func TestTheHookNamesARepositoryItCannotOpen(t *testing.T) {
	for served, want := range map[string]string{
		"o/r": "push refused: o/r: cannot open the repository; ask the server's owner\n",
		"":    "push refused: cannot open the repository; ask the server's owner\n",
	} {
		dir := t.TempDir()
		t.Chdir(dir)
		t.Setenv(servedRepo, served)
		var logged []string
		replaceLog(t, func(message string) { logged = append(logged, message) })

		code, got := said(t, func() int { return preReceive(context.Background(), settings{}) })

		if code != 1 || got != want {
			t.Errorf("served as %q: preReceive = %d, wrote %q; want 1 and %q", served, code, got, want)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], dir) {
			t.Errorf("served as %q: logged %q, want one message that names %s", served, logged, dir)
		}
	}
}

// daemonAnswering serves answer in the daemon's place, and returns its socket.
func daemonAnswering(t *testing.T, answer http.HandlerFunc) (socket string) {
	t.Helper()
	// Not t.TempDir: a Unix socket's path may hold little more than 100 bytes.
	dir, err := os.MkdirTemp("", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket = filepath.Join(dir, "s.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: answer}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return socket
}

func openBare(t *testing.T) *gitrepo.Repo {
	t.Helper()
	repo, err := gitrepo.Open(relaytest.NewBare(t, filepath.Join(t.TempDir(), "o", "r.git")))
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestPublishTellsAnAnswerOfTheDaemonFromNone(t *testing.T) {
	const noAnswer = "push refused: o/r: the publisher daemon gave no answer; ask the server's owner\n"
	running, cancel := context.WithCancel(context.Background())
	defer cancel()
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	missing := filepath.Join(t.TempDir(), "none.sock")
	for name, c := range map[string]struct {
		ctx    context.Context
		socket string
		want   string
		logged string // "" for nothing
	}{
		"no daemon": {running, missing, noAnswer, missing},
		"a connection that broke": {running, daemonAnswering(t, func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}), noAnswer, "EOF"},
		"a reply that cannot be read": {running, daemonAnswering(t, func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, "no JSON")
		}), noAnswer, "invalid character"},
		"an answer": {running, daemonAnswering(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "the publisher is busy", http.StatusServiceUnavailable)
		}), "push refused: o/r: publisher daemon: the publisher is busy\n", ""},
		"a cancelled push": {canceled, missing, "push refused: o/r: " + cancelledRequest + "\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var logged []string
			replaceLog(t, func(message string) { logged = append(logged, message) })
			send := publish(settings{socket: c.socket}, openBare(t), "o/r", "https://github.com/o/r.git")
			// It brings no object, so there is none to lend.
			deletion := []relay.Publication{{Ref: "refs/heads/gone", Old: strings.Repeat("1", 40)}}

			var err error
			_, got := said(t, func() int {
				_, err = send(c.ctx, deletion)
				return 0
			})

			// ErrNotSent would hide that the push may have gone out.
			if err == nil || errors.Is(err, relay.ErrNotSent) || got != c.want {
				t.Errorf("publish = %v, wrote %q; want an error and %q", err, got, c.want)
			}
			if c.logged == "" && len(logged) != 0 ||
				c.logged != "" && (len(logged) != 1 || !strings.Contains(logged[0], "o/r") || !strings.Contains(logged[0], c.logged)) {
				t.Errorf("logged %q, want %q", logged, c.logged)
			}
		})
	}
}

func TestAnOutageThatCannotBeRecordedIsOnlyLogged(t *testing.T) {
	var logged []string
	replaceLog(t, func(message string) { logged = append(logged, message) })
	repo := openBare(t)
	mark := filepath.Join(repo.Path(), "relay-outage")
	if err := os.Mkdir(mark, 0o755); err != nil {
		t.Fatal(err)
	}

	_, got := said(t, func() int {
		markOutage(repo, "o/r")
		return 0
	})

	if got != "" {
		t.Errorf("the client reads %q", got)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "o/r") || !strings.Contains(logged[0], mark) {
		t.Errorf("logged %q, want one message that names o/r and %s", logged, mark)
	}
}
