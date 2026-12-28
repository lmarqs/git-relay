package publisher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

func TestClientPublishes(t *testing.T) {
	t.Parallel()
	t.Run("a publication is accepted", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		d := start(t, f.server(), shortSocket(t))
		tip := f.quarantined("tip", f.shared("base"))

		got, err := d.client.Publish(f.session())(context.Background(), []relay.Publication{{Ref: branch, New: tip}})

		if err != nil || got != (relay.Outcome{Result: relay.Accepted}) {
			t.Fatalf("outcome = %+v, %v", got, err)
		}
		if at := f.ref(branch); at != tip {
			t.Errorf("upstream has %q, want %q", at, tip)
		}
	})
	t.Run("a refusal comes with its detail", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		d := start(t, f.server(), shortSocket(t))
		pubs := []relay.Publication{{Ref: "refs/notes/x", New: f.quarantined("tip")}}

		got, err := d.client.Publish(f.session())(context.Background(), pubs)

		want := relay.Outcome{Result: relay.Refused, Detail: `"refs/notes/x" cannot be published`}
		if err != nil || got != want {
			t.Errorf("outcome = %+v, %v, want %+v", got, err, want)
		}
	})
	t.Run("a moved ref comes without detail", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		d := start(t, f.server(), shortSocket(t))
		f.setRef(branch, f.shared("elsewhere"))

		got, err := d.client.Publish(f.session())(context.Background(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}})

		if err != nil || got != (relay.Outcome{Result: relay.Moved}) {
			t.Errorf("outcome = %+v, %v", got, err)
		}
	})
	t.Run("an unreachable upstream is an outcome without detail", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		d := start(t, f.server(), shortSocket(t))
		session := f.session()
		session.URL = "file://" + filepath.Join(f.base, "absent.git")

		got, err := d.client.Publish(session)(context.Background(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}})

		if err != nil || got != (relay.Outcome{Result: relay.Unreachable}) {
			t.Errorf("outcome = %+v, %v", got, err)
		}
	})
}

func TestPublishTimeoutAboveTheDefault(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	s.PublishTimeout = 5 * time.Minute
	var left time.Duration
	// The token is asked for with the context the push then runs under.
	s.PushLogin = func(ctx context.Context, _ string) (relay.Login, error) {
		if deadline, ok := ctx.Deadline(); ok {
			left = time.Until(deadline)
		}
		return relay.Login{}, nil
	}
	d := start(t, s, shortSocket(t))

	got, err := d.client.Publish(f.session())(context.Background(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}})

	if err != nil || got != (relay.Outcome{Result: relay.Accepted}) {
		t.Fatalf("outcome = %+v, %v", got, err)
	}
	if left <= 4*time.Minute || left > 5*time.Minute {
		t.Errorf("the push had %s left, want 5 min", left)
	}
}

func TestClientReadsToken(t *testing.T) {
	t.Parallel()
	const url = "https://github.com/o/r.git"
	f := newFixture(t)
	s := f.server()
	var bound time.Duration
	s.ReadLogin = func(ctx context.Context, asked string) (relay.Login, error) {
		if deadline, ok := ctx.Deadline(); ok {
			bound = time.Until(deadline)
		}
		return relay.Login{Host: "git.example.test", User: "bot", Token: "fake-token-for " + asked}, nil
	}
	d := start(t, s, shortSocket(t))

	got, err := d.client.ReadLogin(context.Background(), url)

	want := relay.Login{Host: "git.example.test", User: "bot", Token: "fake-token-for " + url}
	if err != nil || got != want {
		t.Errorf("ReadLogin = %+v, %v, want %+v", got, err, want)
	}
	// Under the 30 s the caller has for a refresh.
	if bound <= 15*time.Second || bound > 20*time.Second {
		t.Errorf("the token function had %s, want 20 s", bound)
	}
}

func TestReadTokenError(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	s.ReadLogin = func(context.Context, string) (relay.Login, error) {
		return relay.Login{}, errors.New("GitHub answered 503")
	}
	d := start(t, s, shortSocket(t))

	got, err := d.client.ReadLogin(context.Background(), "https://github.com/o/r.git")

	if got != (relay.Login{}) || err == nil || !strings.Contains(err.Error(), "GitHub answered 503") {
		t.Errorf("ReadLogin = %q, %v", got, err)
	}
	if errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("%v: GitHub was reached", err)
	}
}

func TestReadTokenUnreachable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	s.ReadLogin = func(context.Context, string) (relay.Login, error) {
		return relay.Login{}, fmt.Errorf("GitHub answered 503: %w", relay.ErrUnreachable)
	}
	d := start(t, s, shortSocket(t))

	_, err := d.client.ReadLogin(context.Background(), "https://github.com/o/r.git")

	if !errors.Is(err, relay.ErrUnreachable) || !strings.Contains(err.Error(), "GitHub answered 503") {
		t.Errorf("ReadLogin = %v", err)
	}
}

func TestOnlyAGatewayTimeoutIsUnreachable(t *testing.T) {
	t.Parallel()
	for status, want := range map[int]bool{400: false, 500: false, 502: false, 503: false, 504: true} {
		client := Client{Socket: fakeDaemon(t, status, "no token")}

		_, err := client.ReadLogin(context.Background(), "https://github.com/o/r.git")

		if err == nil || errors.Is(err, relay.ErrUnreachable) != want {
			t.Errorf("%d: ReadLogin = %v, unreachable want %t", status, err, want)
		}
	}
}

// hangingLogIn fails once its context ends, as githubapp's does, and reports
// how it ended.
func hangingLogIn(ended chan<- error) LogIn {
	return func(ctx context.Context, _ string) (relay.Login, error) {
		<-ctx.Done()
		ended <- ctx.Err()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return relay.Login{}, fmt.Errorf("no answer: %w", relay.ErrUnreachable)
		}
		return relay.Login{}, ctx.Err()
	}
}

// observed is logIn, closing asked and setting at when the daemon calls it, once.
func observed(logIn LogIn) (wrapped LogIn, asked <-chan struct{}, at *time.Time) {
	called := make(chan struct{})
	at = new(time.Time)
	return func(ctx context.Context, url string) (relay.Login, error) {
		*at = time.Now()
		close(called)
		return logIn(ctx, url)
	}, called, at
}

// Such a daemon does not know the path.
func TestADaemonOfAnOlderReleaseIsNamed(t *testing.T) {
	t.Parallel()
	client := Client{Socket: fakeDaemon(t, http.StatusNotFound, "404 page not found")}

	login, err := client.ReadLogin(context.Background(), "https://github.com/o/r.git")

	if err == nil || !strings.Contains(err.Error(), "restart it") || login != (relay.Login{}) {
		t.Errorf("ReadLogin = %+v, %v, want an error that says to restart the daemon", login, err)
	}
}

func wantEnded(t *testing.T, ended <-chan error, want error) {
	t.Helper()
	select {
	case got := <-ended:
		if !errors.Is(got, want) {
			t.Errorf("the token function's context ended with %v, want %v", got, want)
		}
	case <-time.After(5 * time.Second):
		t.Error("the token function's context did not end")
	}
}

func TestReadTokenHonoursTheCallersDeadline(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	ended := make(chan error, 1)
	logIn, asked, askedAt := observed(hangingLogIn(ended))
	s.ReadLogin = logIn
	d := start(t, s, shortSocket(t))
	// The caller's clock starts once the daemon has the request.
	ctx, cancel := relaytest.ClockFrom(asked)(context.Background(), 500*time.Millisecond)
	defer cancel()

	_, err := d.client.ReadLogin(ctx, "https://github.com/o/r.git")

	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("ReadLogin = %v", err)
	}
	if took := time.Since(*askedAt); took > 5*time.Second {
		t.Errorf("returned %s after the daemon was asked", took)
	}
	// The daemon sees the connection close, which cancels the request.
	wantEnded(t, ended, context.Canceled)
}

func TestReadTokenBoundsTheTokenFunction(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	ended := make(chan error, 1)
	logIn, _, askedAt := observed(hangingLogIn(ended))
	s.ReadLogin = logIn
	s.tokenTimeout = 200 * time.Millisecond
	d := start(t, s, shortSocket(t))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := d.client.ReadLogin(ctx, "https://github.com/o/r.git")

	if !errors.Is(err, relay.ErrUnreachable) || ctx.Err() != nil {
		t.Errorf("ReadLogin = %v, the caller's context: %v", err, ctx.Err())
	}
	// Well under the 20 s the daemon has without a limit of its own.
	if took := time.Since(*askedAt); took > 5*time.Second {
		t.Errorf("returned %s after the daemon asked for the token", took)
	}
	wantEnded(t, ended, context.DeadlineExceeded)
}

func TestDaemonNotAnswering(t *testing.T) {
	t.Parallel()
	client := Client{Socket: shortSocket(t)}

	got, err := client.Publish(Session{})(context.Background(), nil)
	if err == nil || got != (relay.Outcome{}) {
		t.Errorf("Publish = %+v, %v, want no outcome and an error", got, err)
	}
	login, err := client.ReadLogin(context.Background(), "https://github.com/o/r.git")
	if err == nil || login != (relay.Login{}) || errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("ReadLogin = %q, %v, want an error that is not the upstream's", login, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := client.ReadLogin(ctx, "https://github.com/o/r.git"); !errors.Is(err, context.Canceled) || errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("ReadLogin with a cancelled context = %v", err)
	}
}

func TestUnusableAnswerIsNoOutcome(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		status int
		body   string
	}{
		"a failure":            {http.StatusInternalServerError, `{"Result":1}`},
		"another success code": {http.StatusAccepted, `{"Result":1}`},
		"not JSON":             {http.StatusOK, "no"},
		"cut short":            {http.StatusOK, `{"Result":1`},
		"no result":            {http.StatusOK, `{}`},
		"an unknown result":    {http.StatusOK, `{"Result":5,"Detail":"x"}`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := Client{Socket: fakeDaemon(t, c.status, c.body)}.Publish(Session{})(context.Background(), nil)

			if err == nil || got != (relay.Outcome{}) {
				t.Errorf("Publish = %+v, %v, want no outcome and an error", got, err)
			}
		})
	}
}

func TestClientGone(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := start(t, f.server(), shortSocket(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pid, returned := f.publishIntoHang(ctx, d)

	cancel()

	wantGone(t, pid)
	if got := <-returned; got.err == nil {
		t.Error("a cancelled call returned no error")
	}
	if at := f.ref(branch); at != "" {
		t.Errorf("upstream has %q", at)
	}
}

func TestStopKillsRunningPush(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d := start(t, f.server(), shortSocket(t))
	pid, returned := f.publishIntoHang(context.Background(), d)

	d.stop()

	wantStopped(t, d)
	if d.err != nil {
		t.Errorf("ListenAndServe = %v", d.err)
	}
	wantGone(t, pid)
	if got := <-returned; got.err != nil || got.outcome != (relay.Outcome{Result: relay.Unreachable}) {
		t.Errorf("outcome = %+v, %v, want %+v", got.outcome, got.err, relay.Outcome{Result: relay.Unreachable})
	}
	if at := f.ref(branch); at != "" {
		t.Errorf("upstream has %q", at)
	}
}

// Long enough for a request on a local socket, short enough to wait out.
const testReadTimeout = 2 * time.Second

// How long a test waits for a publish to reach the step it stalls, or to finish,
// which takes git commands: only a hang reaches it. What a test bounds, it bounds
// more tightly, from the stall or the cancellation.
const hangGuard = time.Minute

func TestStopIsNotHeldUpByAHalfSentRequest(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	s.readTimeout = testReadTimeout
	// Longer than wantStopped waits: the read timeout alone must end the request.
	s.shutdownTimeout = 2 * hangGuard
	d := start(t, s, shortSocket(t))
	connection, err := net.Dial("unix", d.client.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	io.WriteString(connection, "POST /publish HTTP/1.1\r\nHost: publisher\r\nContent-Length: 100\r\nExpect: 100-continue\r\n\r\n")
	// The daemon says to continue once it reads the body: the request is under way.
	if line, err := bufio.NewReader(connection).ReadString('\n'); !strings.Contains(line, "100 Continue") {
		t.Fatalf("answer = %q, %v", line, err)
	}
	io.WriteString(connection, "{")

	d.stop()

	wantStopped(t, d)
}

func TestPushOutlastsTheReadTimeout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	s.readTimeout = testReadTimeout
	// Nor does the deadline of a response start before the push ends.
	s.writeTimeout = testReadTimeout
	d := start(t, s, shortSocket(t))
	f.hook(f.upstream, "pre-receive", "sleep 3")

	got, err := d.client.Publish(f.session())(context.Background(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}})

	if err != nil || got != (relay.Outcome{Result: relay.Accepted}) {
		t.Errorf("outcome = %+v, %v", got, err)
	}
}

func TestServeFailureEndsTheRequests(t *testing.T) {
	t.Parallel()
	socket := shortSocket(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	var finished atomic.Bool
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		finished.Store(true)
	})
	served := make(chan error, 1)
	go func() { served <- new(Server).serve(ctx, listener, handler) }()
	go func() {
		if response, err := unixHTTP(socket).Get("http://publisher/"); err == nil {
			response.Body.Close()
		}
	}()
	<-entered

	listener.Close()

	select {
	case err := <-served:
		if err == nil {
			t.Error("serving failed without an error")
		}
		if !finished.Load() {
			t.Error("serve returned with a request still running")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return")
	}
}

func TestDaemonFilesArePrivate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s, socket := f.server(), shortSocket(t)
	planted := filepath.Join(s.State, "publishing", "publish-killed", "hooks", "pre-push")
	f.writeScript(planted, "exit 1")
	if err := os.Chmod(s.State, 0o755); err != nil {
		t.Fatal(err)
	}
	stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	stale.SetUnlinkOnClose(false)
	stale.Close()

	start(t, s, socket)

	for path, want := range map[string]fs.FileMode{s.State: fs.ModeDir | 0o700, socket: fs.ModeSocket | 0o660} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode() & (fs.ModeType | fs.ModePerm); got != want {
			t.Errorf("%s is %s, want %s", path, got, want)
		}
	}
	if _, err := os.Lstat(planted); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a killed daemon's repository survived: %v", err)
	}
}

func TestRejectsBadRequests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	started := func(context.Context, string) (relay.Login, error) {
		t.Error("work started on a bad request")
		return relay.Login{}, nil
	}
	s.PushLogin, s.ReadLogin = started, started
	d := start(t, s, shortSocket(t))
	// Valid but for its size, so that only the limit can stop it.
	oversized := `{"repo":"` + f.relayRepo + `","url":"file://` + f.upstream + `","quarantine":"` + f.quarantine +
		`","publications":[{"Ref":"` + branch + `","New":"` + f.quarantined("tip") + `"}]` +
		strings.Repeat(" ", 128<<10) + `}`

	for _, path := range []string{"/publish", "/read-login"} {
		for name, body := range map[string]string{"invalid JSON": `{"url":`, "over 128 KiB": oversized} {
			response, err := unixHTTP(d.client.Socket).Post("http://publisher"+path, "application/json", strings.NewReader(body))
			if err != nil {
				t.Fatalf("%s, %s: %v", path, name, err)
			}
			response.Body.Close()
			if response.StatusCode != http.StatusBadRequest {
				t.Errorf("%s, %s: status %d, want 400", path, name, response.StatusCode)
			}
		}
	}
	if at := f.ref(branch); at != "" {
		t.Errorf("upstream has %q", at)
	}
}

func TestDaemonLogsWhatIsNotAccepted(t *testing.T) {
	const token = "fake-push-token"
	logged := captureLog(t)
	f := newFixture(t)
	s := f.server()
	s.PushLogin = fixedLogin(token)
	d := start(t, s, shortSocket(t))
	publish := func() relay.Outcome {
		t.Helper()
		got, err := d.client.Publish(f.session())(context.Background(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	f.hook(f.upstream, "pre-receive", "echo see https://example.test/why, "+token+" >&2; exit 1")
	refusal := publish()
	if refusal.Result != relay.Refused || !strings.Contains(refusal.Detail, "https://example.test/why") {
		t.Errorf("outcome = %+v", refusal)
	}
	for _, want := range []string{strconv.Quote(f.relayRepo), "refused", "pre-receive hook declined", "see "} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logged)
		}
	}

	if err := os.Remove(filepath.Join(f.upstream, "hooks", "pre-receive")); err != nil {
		t.Fatal(err)
	}
	logged.reset()
	if got := publish(); got.Result != relay.Accepted {
		t.Fatalf("outcome = %+v", got)
	}
	if said := logged.String(); said != "" {
		t.Errorf("an accepted publication was logged:\n%s", said)
	}

	for _, unwanted := range []string{token, "://"} {
		if strings.Contains(logged.all(), unwanted) {
			t.Errorf("log holds %q:\n%s", unwanted, logged.all())
		}
	}
}

func TestDaemonLogIsBounded(t *testing.T) {
	logged := captureLog(t)
	f := newFixture(t)
	d := start(t, f.server(), shortSocket(t))
	session := f.session()
	// The error quotes the path, so both logged fields are as long as it.
	session.Repo = "https://example.test/why " + strings.Repeat("r", 100<<10)

	got, err := d.client.Publish(session)(context.Background(), []relay.Publication{{Ref: branch, New: f.quarantined("tip")}})

	if got != (relay.Outcome{}) || err == nil {
		t.Fatalf("Publish = %+v, %v, want no outcome and an error", got, err)
	}
	said := logged.String()
	if len(said) > 10<<10 {
		t.Errorf("the log line is %d bytes", len(said))
	}
	if strings.Contains(said, "://") || strings.Count(said, "<url>") != 2 {
		t.Errorf("want a redacted URL in the path and in the error: %.300s", said)
	}
}

// fakeDaemon answers every request with status and body, and returns its socket.
func fakeDaemon(t *testing.T, status int, body string) (socket string) {
	t.Helper()
	socket = shortSocket(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.WriteHeader(status)
		io.WriteString(w, body)
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return socket
}

// server is a daemon of the fixture's git root that has yet to start.
func (f *fixture) server() *Server {
	f.daemonMade = true
	return &Server{
		gitPath:   f.gitPath,
		Root:      f.root,
		State:     filepath.Join(f.base, "state"),
		PushLogin: fixedLogin(""),
		ReadLogin: fixedLogin("fake-read-token"),
		Protocols: "https:file",
	}
}

type published struct {
	outcome relay.Outcome
	err     error
}

// publishIntoHang starts a publication and returns once the upstream's hook hangs
// on it, in the process pid.
func (f *fixture) publishIntoHang(ctx context.Context, d *daemon) (pid int, returned <-chan published) {
	f.t.Helper()
	file := filepath.Join(f.base, "hook.pid")
	f.hook(f.upstream, "pre-receive",
		`sh -c 'echo $$ > "$1.new" && mv "$1.new" "$1"; exec sleep 30' _ '`+file+`'; exit 1`)
	pubs := []relay.Publication{{Ref: branch, New: f.quarantined("tip")}}
	done := make(chan published, 1)
	go func() {
		outcome, err := d.client.Publish(f.session())(ctx, pubs)
		done <- published{outcome, err}
	}()
	eventually(f.t, hangGuard, "the upstream's hook did not run", func() bool {
		written, err := os.ReadFile(file)
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(written)))
		return err == nil
	})
	return pid, done
}

func eventually(t *testing.T, within time.Duration, failure string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(within); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(failure)
		}
	}
}

func wantGone(t *testing.T, pid int) {
	t.Helper()
	// The kill is done or under way, and the hook would sleep for far longer.
	eventually(t, 5*time.Second, "the upstream's hook still runs", func() bool {
		return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	})
}

// daemon is a Server that is serving.
type daemon struct {
	client Client
	stop   context.CancelFunc
	done   chan struct{}
	err    error // of ListenAndServe, once done is closed
}

func start(t *testing.T, s *Server, socket string) *daemon {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	d := &daemon{client: Client{Socket: socket}, stop: cancel, done: make(chan struct{})}
	go func() {
		defer close(d.done)
		d.err = s.ListenAndServe(ctx, socket)
	}()
	t.Cleanup(func() {
		cancel()
		wantStopped(t, d)
	})
	eventually(t, 10*time.Second, "the daemon did not answer", func() bool {
		select {
		case <-d.done:
			t.Fatalf("ListenAndServe = %v", d.err)
		default:
		}
		response, err := unixHTTP(socket).Get("http://publisher/")
		if err != nil {
			return false
		}
		response.Body.Close()
		return true
	})
	return d
}

func wantStopped(t *testing.T, d *daemon) {
	t.Helper()
	select {
	case <-d.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon did not stop")
	}
}

// shortSocket is a path for a socket: t.TempDir's can be too long for one.
func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "p.sock")
}

func unixHTTP(socket string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", socket)
		},
	}}
}

type logBuffer struct {
	mu            sync.Mutex
	since, before strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.since.Write(p)
}

// String is what was logged since the last reset.
func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.since.String()
}

func (l *logBuffer) reset() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.before.WriteString(l.since.String())
	l.since.Reset()
}

func (l *logBuffer) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.before.String() + l.since.String()
}

func captureLog(t *testing.T) *logBuffer {
	// The log is the process's. Setenv panics in a parallel test, which would
	// read the lines of others.
	t.Setenv("GIT_RELAY_TEST_LOG_CAPTURED", "1")
	logged := &logBuffer{}
	previous := log.Writer()
	log.SetOutput(logged)
	t.Cleanup(func() { log.SetOutput(previous) })
	return logged
}
