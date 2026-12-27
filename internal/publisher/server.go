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
	"strconv"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

// DefaultSocket is where the daemon listens.
const DefaultSocket = "/run/git-relay/publisher.sock"

const (
	publishPath   = "/publish"
	readTokenPath = "/read-token"
	// What one request can make the daemon hold: the git user sends what it
	// likes. The limit counts the body as encoded, where a quote takes two bytes
	// and U+2028 six: 100 publications with plain names of 1 kB fit, and fewer
	// with names of such characters. A body decodes into no more than a few MB.
	maxBody   = 128 << 10
	maxHeader = 4 << 10
	// For a request to arrive, and for each of its logged fields.
	requestTimeout = 10 * time.Second
	// For a response to leave, and for the requests to end on a stop.
	responseTimeout = 10 * time.Second
	stopTimeout     = 10 * time.Second
	maxLogged       = 4 << 10
	// For a publish, waiting for a slot included.
	publishTimeout = 120 * time.Second
	// Under the 30 s a caller has for a refresh, so that it hears that GitHub
	// hangs before it gives up.
	maxTokenWait = 20 * time.Second
	// Publishes under way at once, and token requests apart from them; of each,
	// maxHeld are read at once, those that wait included.
	maxConcurrent = 4
	maxHeld       = 16
	busy          = "the publisher is busy"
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
	Root           string // git root the sessions' paths must lie in
	State          string // the daemon's own directory
	PushToken      Token
	ReadToken      Token
	Protocols      string        // the setting publisher.protocols
	PublishTimeout time.Duration // for a publish, waiting included; 0 is 120 s
	// Limit is context.WithTimeout when nil; only tests set it, to start the clock
	// of a publish later.
	Limit func(context.Context, time.Duration) (context.Context, context.CancelFunc)

	readTimeout     time.Duration // for a request to arrive; 0 is 10 s
	tokenTimeout    time.Duration // for ReadToken; 0 is 20 s
	writeTimeout    time.Duration // for a response to leave; 0 is 10 s
	shutdownTimeout time.Duration // for requests to end on a stop; 0 is 10 s
	gitPath         string        // "" is git from PATH; only tests set it
}

// ListenAndServe serves on socket until ctx ends, which also kills the pushes
// under way, and returns once their requests have finished, or after 10 s,
// closing the connections of those that have not.
func (s *Server) ListenAndServe(ctx context.Context, socket string) error {
	scratch, err := s.prepareState()
	if err != nil {
		return err
	}
	listener, err := listen(socket)
	if err != nil {
		return err
	}
	return s.serve(ctx, listener, s.handler(scratch))
}

// serve serves handler on listener until ctx ends or serving fails, and returns
// once the requests, cancelled either way, have finished or been closed.
func (s *Server) serve(ctx context.Context, listener *net.UnixListener, handler http.Handler) error {
	serving, stopServing := context.WithCancel(ctx)
	server := &http.Server{
		Handler:     handler,
		BaseContext: func(net.Listener) context.Context { return serving },
		// A half-sent request must not hold up a stop. net/http lifts this
		// deadline once the body is read, so a long push runs on.
		ReadTimeout:    cmp.Or(s.readTimeout, requestTimeout),
		MaxHeaderBytes: maxHeader,
	}
	shutDown := make(chan struct{})
	context.AfterFunc(serving, func() {
		defer close(shutDown)
		grace, cancel := context.WithTimeout(context.Background(), cmp.Or(s.shutdownTimeout, stopTimeout))
		defer cancel()
		if server.Shutdown(grace) != nil {
			server.Close()
		}
	})
	err := server.Serve(boundedListener{listener, cmp.Or(s.writeTimeout, responseTimeout)})
	stopServing()
	// Serve returns as soon as Shutdown begins.
	<-shutDown
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// boundedListener gives each write on its connections a deadline: a client that
// stops reading must not hold a request for ever.
type boundedListener struct {
	*net.UnixListener
	wait time.Duration
}

func (l boundedListener) Accept() (net.Conn, error) {
	conn, err := l.AcceptUnix()
	if err != nil {
		return nil, err
	}
	return boundedConn{conn, l.wait}, nil
}

type boundedConn struct {
	*net.UnixConn
	wait time.Duration
}

// The deadline starts with the write, so that it does not count a push.
func (c boundedConn) Write(p []byte) (int, error) {
	if err := c.SetWriteDeadline(time.Now().Add(c.wait)); err != nil {
		return 0, err
	}
	return c.UnixConn.Write(p)
}

// prepareState makes the daemon's directory, closed to the git group it runs
// in, and in it an empty one for the repositories pushes are made from.
func (s *Server) prepareState() (scratch string, err error) {
	if err := os.MkdirAll(s.State, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(s.State, 0o700); err != nil {
		return "", err
	}
	scratch = filepath.Join(s.State, "publishing")
	// A daemon that was killed leaves its repositories behind.
	if err := os.RemoveAll(scratch); err != nil {
		return "", err
	}
	return scratch, os.Mkdir(scratch, 0o700)
}

// listen opens socket, open to the daemon's group.
func listen(socket string) (*net.UnixListener, error) {
	if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o660); err != nil {
		listener.Close()
		return nil, err
	}
	return listener, nil
}

func (s *Server) handler(scratch string) http.Handler {
	p := pusher{root: s.Root, scratch: scratch, token: s.PushToken, protocols: s.Protocols, gitPath: s.gitPath}
	limit := s.Limit
	if limit == nil {
		limit = context.WithTimeout
	}
	publishes, tokens := make(slots, maxConcurrent), make(slots, maxConcurrent)
	mux := http.NewServeMux()
	handle := func(path string, serve http.HandlerFunc) {
		mux.Handle("POST "+path, holding(make(slots, maxHeld), serve))
	}
	handle(publishPath, func(w http.ResponseWriter, r *http.Request) {
		var request publishRequest
		if !decode(w, r, &request) {
			return
		}
		session := Session{Repo: request.Repo, URL: request.URL, Quarantine: request.Quarantine}
		// Before waiting: a list too long is not worth holding.
		if err := checkCount(request.Publications); err != nil {
			reply(w, report(session.Repo, refused(err.Error())))
			return
		}
		ctx, cancel := limit(r.Context(), cmp.Or(s.PublishTimeout, publishTimeout))
		defer cancel()
		var outcome relay.Outcome
		var failed error
		if !publishes.run(ctx, func() { outcome, failed = p.publish(ctx, session, request.Publications) }) {
			// Not an Outcome: nothing is known of the upstream.
			log.Printf("publish %q: gave up waiting for a free slot", loggable(session.Repo))
			http.Error(w, busy, http.StatusServiceUnavailable)
			return
		}
		if failed != nil {
			// Not an Outcome either.
			log.Printf("publish %q: %q", loggable(session.Repo), loggable(failed.Error()))
			http.Error(w, "the publisher could not start the push", http.StatusInternalServerError)
			return
		}
		reply(w, report(session.Repo, outcome))
	})
	handle(readTokenPath, func(w http.ResponseWriter, r *http.Request) {
		var request tokenRequest
		if !decode(w, r, &request) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), cmp.Or(s.tokenTimeout, maxTokenWait))
		defer cancel()
		var token string
		var err error
		if !tokens.run(ctx, func() { token, err = s.ReadToken(ctx, request.URL) }) {
			log.Print("read-token: gave up waiting for a free slot")
			http.Error(w, busy, http.StatusServiceUnavailable)
			return
		}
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

// holding answers busy to a request beyond those that held has room for, and
// keeps nothing of it.
func holding(held slots, serve http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case held <- struct{}{}:
		default:
			log.Printf("%s: too many requests at once", r.URL.Path)
			turnAway(w, r)
			return
		}
		defer func() { <-held }()
		serve(w, r)
	}
}

// turnAway answers busy at once, then takes the body off the client's hands: a
// client still writing would see a broken pipe in place of the answer.
func turnAway(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	// Failures from here on mean the client is gone.
	controller.EnableFullDuplex()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(busy)))
	w.WriteHeader(http.StatusServiceUnavailable)
	io.WriteString(w, busy)
	controller.Flush()
	io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, maxBody))
}

// slots bounds the requests of one kind at one stage.
type slots chan struct{}

// run runs work once a slot is free, and reports false if ctx ends first.
func (s slots) run(ctx context.Context, work func()) bool {
	select {
	case s <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-s }()
	// Both may have been ready at once.
	if ctx.Err() != nil {
		return false
	}
	work()
	return true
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
