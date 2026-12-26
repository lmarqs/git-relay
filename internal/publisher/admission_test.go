package publisher

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/worker/internal/relay"
)

// sendHeaders opens a request and sends no body. It returns the connection, to
// read the daemon's answer from.
func sendHeaders(t *testing.T, d *daemon, path, extra string) (net.Conn, *bufio.Reader) {
	t.Helper()
	connection, err := net.Dial("unix", d.client.Socket)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the daemon's, so it runs first.
	t.Cleanup(func() { connection.Close() })
	fmt.Fprintf(connection, "POST %s HTTP/1.1\r\nHost: publisher\r\nContent-Length: 100\r\n%s\r\n", path, extra)
	connection.SetReadDeadline(time.Now().Add(5 * time.Second))
	return connection, bufio.NewReader(connection)
}

// admitted reports whether the daemon waits for the body of one more request.
func admitted(t *testing.T, d *daemon, path string) (net.Conn, bool) {
	t.Helper()
	connection, answer := sendHeaders(t, d, path, "Expect: 100-continue\r\n")
	line, err := answer.ReadString('\n')
	if err != nil {
		t.Fatalf("no answer to %s: %v", path, err)
	}
	return connection, strings.HasPrefix(line, "HTTP/1.1 100 ")
}

// fill has the daemon hold count more requests, each still sending its body.
func fill(t *testing.T, d *daemon, path string, count int) (held []net.Conn) {
	t.Helper()
	for n := range count {
		connection, ok := admitted(t, d, path)
		if !ok {
			t.Fatalf("request %d of %d was not admitted", n+1, count)
		}
		held = append(held, connection)
	}
	return held
}

// wantBusy fails unless one more request is answered in full, and turned away,
// while its body has yet to be sent.
func wantBusy(t *testing.T, d *daemon, path string) {
	t.Helper()
	_, answer := sendHeaders(t, d, path, "")
	response, err := http.ReadResponse(answer, nil)
	if err != nil {
		t.Fatalf("no answer to %s: %v", path, err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "busy") {
		t.Errorf("%s: answer = %d %q, %v, want busy", path, response.StatusCode, body, err)
	}
}

// wantRoomAgain fails unless the daemon admits a request once one of held ends.
func wantRoomAgain(t *testing.T, d *daemon, path string, held net.Conn) {
	t.Helper()
	held.Close()
	eventually(t, 5*time.Second, "no room for another request", func() bool {
		connection, ok := admitted(t, d, path)
		if !ok {
			connection.Close()
		}
		return ok
	})
}

func TestHoldsSixteenPublishes(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	s := f.server()
	s.readTimeout = time.Minute
	d, g, tip, running := busyDaemon(t, f, s)
	held := fill(t, d, publishPath, 12)

	wantBusy(t, d, publishPath)
	// The largest request a push can make still hears why.
	long := largestPush(tip, tip)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := d.client.Publish(f.session())(ctx, long)
	if got != (relay.Outcome{}) || err == nil || !strings.Contains(err.Error(), "busy") {
		t.Errorf("Publish = %+v, %v, want busy and no outcome", got, err)
	}

	// Tokens are counted apart.
	if _, err := d.client.ReadToken(ctx, "https://github.com/o/r.git"); err != nil {
		t.Errorf("ReadToken = %v", err)
	}

	wantRoomAgain(t, d, publishPath, held[0])
	g.release(4)
	for _, done := range running {
		wantAccepted(t, done)
	}
}

// A client that asks to close may still be sending when it is turned away. The
// daemon reads on, or the client would see a broken pipe in place of the answer.
func TestReadsOnAfterTurningARequestAway(t *testing.T) {
	t.Parallel()
	s := newFixture(t).server()
	s.readTimeout = time.Minute
	d := start(t, s, shortSocket(t))
	fill(t, d, readTokenPath, maxHeld)
	connection, answer := sendHeaders(t, d, readTokenPath, "Connection: close\r\n")
	response, err := http.ReadResponse(answer, nil)
	if err != nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("answer = %v, %v", response, err)
	}
	// Longer than net/http waits before it closes a connection it gave up on.
	time.Sleep(time.Second)

	if _, err := connection.Write(make([]byte, 100)); err != nil {
		t.Errorf("sending the body: %v", err)
	}
}

func TestHoldsSixteenTokenRequests(t *testing.T) {
	t.Parallel()
	const url = "https://github.com/o/r.git"
	f := newFixture(t)
	s := f.server()
	s.readTimeout = time.Minute
	g := newGate()
	s.ReadToken = g.token
	d := startGated(t, s, g)
	answered := make(chan error, 4)
	for range 4 {
		go func() {
			_, err := d.client.ReadToken(context.Background(), url)
			answered <- err
		}()
	}
	g.wantEntered(t, 4)
	held := fill(t, d, readTokenPath, 12)

	wantBusy(t, d, readTokenPath)
	wantAccepted(t, f.publishNew(context.Background(), d, f.quarantined("tip"), 0))

	wantRoomAgain(t, d, readTokenPath, held[0])
	g.release(4)
	for range 4 {
		if err := <-answered; err != nil {
			t.Error(err)
		}
	}
}

func TestTooManyPublicationsDoNotWait(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	d, g, tip, running := busyDaemon(t, f, f.server())
	var pubs []relay.Publication
	for n := range maxPublications + 1 {
		pubs = append(pubs, relay.Publication{Ref: fmt.Sprintf("%s-%d", branch, n), New: tip})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	got, err := d.client.Publish(f.session())(ctx, pubs)

	want := relay.Outcome{Result: relay.Refused, Detail: "a push publishes 1 to 100 refs, not 101"}
	if err != nil || got != want {
		t.Errorf("Publish = %+v, %v, want %+v", got, err, want)
	}
	g.release(4)
	for _, done := range running {
		wantAccepted(t, done)
	}
}
