package publisher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/lmarqs/worker/internal/relay"
)

// DefaultSocket is where the daemon listens.
const DefaultSocket = "/run/git-relay/publisher.sock"

const (
	publishPath   = "/publish"
	readTokenPath = "/read-token"
	maxBody       = 1 << 20
	// For a request to arrive, and for each of its logged fields.
	requestTimeout = 10 * time.Second
	maxLogged      = 4 << 10
	// Under the 30 s a caller has for a refresh, so that it hears that GitHub
	// hangs before it gives up.
	maxTokenWait = 20 * time.Second
)

type publishRequest struct {
	Repo         string              `json:"repo"`
	URL          string              `json:"url"`
	Quarantine   string              `json:"quarantine"`
	Publications []relay.Publication `json:"publications"`
}

type tokenRequest struct {
	URL string `json:"url"`
}

type tokenReply struct {
	Token string `json:"token"`
}

// Server is the publisher daemon.
type Server struct {
	Root      string // git root the sessions' paths must lie in
	State     string // the daemon's own directory
	PushToken Token
	ReadToken Token
	Protocols string // value of GIT_RELAY_PROTOCOLS

	readTimeout  time.Duration // for a request to arrive; 0 is 10 s
	tokenTimeout time.Duration // for ReadToken; 0 is 20 s
}

// ListenAndServe serves on socket until ctx ends, which also kills the pushes
// under way, and returns once their requests have finished.
func (s *Server) ListenAndServe(ctx context.Context, socket string) error {
	gitDir, err := s.prepareState(ctx)
	if err != nil {
		return err
	}
	listener, err := listen(socket)
	if err != nil {
		return err
	}
	return s.serve(ctx, listener, s.handler(gitDir))
}

// serve serves handler on listener until ctx ends or serving fails, and returns
// once the requests, cancelled either way, have finished.
func (s *Server) serve(ctx context.Context, listener net.Listener, handler http.Handler) error {
	serving, stopServing := context.WithCancel(ctx)
	server := &http.Server{
		Handler:     handler,
		BaseContext: func(net.Listener) context.Context { return serving },
		// A half-sent request must not hold up a stop. net/http lifts this
		// deadline once the body is read, so a long push runs on.
		ReadTimeout: cmp.Or(s.readTimeout, requestTimeout),
	}
	shutDown := make(chan struct{})
	context.AfterFunc(serving, func() {
		defer close(shutDown)
		server.Shutdown(context.Background())
	})
	err := server.Serve(listener)
	stopServing()
	// Serve returns as soon as Shutdown begins.
	<-shutDown
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// prepareState makes the daemon's directory, closed to the git group it runs
// in, and an empty repository to push from.
func (s *Server) prepareState(ctx context.Context) (gitDir string, err error) {
	if err := os.MkdirAll(s.State, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(s.State, 0o700); err != nil {
		return "", err
	}
	gitDir = filepath.Join(s.State, "push.git")
	return gitDir, initRepo(ctx, gitDir)
}

// listen opens socket, open to the daemon's group.
func listen(socket string) (net.Listener, error) {
	if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o660); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func (s *Server) handler(gitDir string) http.Handler {
	p := pusher{root: s.Root, gitDir: gitDir, token: s.PushToken, protocols: s.Protocols}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+publishPath, func(w http.ResponseWriter, r *http.Request) {
		var request publishRequest
		if !decode(w, r, &request) {
			return
		}
		session := Session{Repo: request.Repo, URL: request.URL, Quarantine: request.Quarantine}
		reply(w, report(session.Repo, p.publish(r.Context(), session, request.Publications)))
	})
	mux.HandleFunc("POST "+readTokenPath, func(w http.ResponseWriter, r *http.Request) {
		var request tokenRequest
		if !decode(w, r, &request) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), cmp.Or(s.tokenTimeout, maxTokenWait))
		defer cancel()
		token, err := s.ReadToken(ctx, request.URL)
		if err != nil {
			// The client tells an unreachable upstream by the status.
			status := http.StatusBadGateway
			if errors.Is(err, relay.ErrUnreachable) {
				status = http.StatusGatewayTimeout
			}
			http.Error(w, err.Error(), status)
			return
		}
		reply(w, tokenReply{Token: token})
	})
	return mux
}

// decode reads the body to its end before any work starts: only then does the
// server notice that the client is gone.
func decode(w http.ResponseWriter, r *http.Request, into any) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err == nil {
		err = json.Unmarshal(body, into)
	}
	if err != nil {
		http.Error(w, "malformed or oversized request", http.StatusBadRequest)
		return false
	}
	return true
}

func reply(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	// A failure means the client is gone: there is no one left to tell.
	json.NewEncoder(w).Encode(body)
}

var resultNames = map[relay.Result]string{
	relay.Moved:       "moved",
	relay.Unreachable: "unreachable",
	relay.Refused:     "refused",
}

// The client, git and the upstream can name URLs, which stay out of the log.
var anyURL = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s'"]*`)

// report logs an outcome that is not Accepted and returns what the client is
// told of it: unless it is a refusal, Detail holds all of git's stderr.
func report(repo string, outcome relay.Outcome) relay.Outcome {
	if outcome.Result == relay.Accepted {
		return outcome
	}
	log.Printf("publish %q: %s: %q", loggable(repo), resultNames[outcome.Result], loggable(outcome.Detail))
	if outcome.Result != relay.Refused {
		outcome.Detail = ""
	}
	return outcome
}

// loggable is text without URLs and of bounded length.
func loggable(text string) string {
	text = anyURL.ReplaceAllString(text, "<url>")
	if len(text) > maxLogged {
		return text[:maxLogged] + "..."
	}
	return text
}
