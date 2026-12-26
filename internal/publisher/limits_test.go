package publisher

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/worker/internal/relay"
)

// The git user can send what it likes, so what one request can make the daemon
// hold is small.
func TestRejectsAnOversizedHeader(t *testing.T) {
	t.Parallel()
	d := start(t, newFixture(t).server(), shortSocket(t))
	connection, err := net.Dial("unix", d.client.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	connection.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(connection, "POST /read-token HTTP/1.1\r\nHost: publisher\r\nX-Padding: %s\r\nContent-Length: 2\r\n\r\n{}",
		strings.Repeat("x", 16<<10))

	status, err := bufio.NewReader(connection).ReadString('\n')

	if !strings.Contains(status, " 431 ") {
		t.Errorf("answer = %q, %v, want the header refused", status, err)
	}
	token, err := d.client.ReadToken(context.Background(), "https://github.com/o/r.git")
	if err != nil || token != "fake-read-token" {
		t.Errorf("the next request: ReadToken = %q, %v", token, err)
	}
}

type finalRefusal string

func (r finalRefusal) Error() string { return string(r) }
func (finalRefusal) Refused() bool   { return true }

// largestPush is as many publications as a push may hold, with long names.
func largestPush(base, tip string) (pubs []relay.Publication) {
	for n := range maxPublications {
		name := fmt.Sprintf("%s-%03d-", branch, n)
		name += strings.Repeat("x", 1000-len(name))
		pubs = append(pubs, relay.Publication{Ref: name, Old: base, New: tip})
	}
	return pubs
}

func TestTakesTheLargestPush(t *testing.T) {
	t.Parallel()
	// HTML escaping would send each & as six bytes, past what the daemon reads.
	for name, filler := range map[string]string{"plain names": "x", "names of ampersands": "&"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			got, err := publishLargest(t, filler)

			if want := (relay.Outcome{Result: relay.Refused, Detail: reachedToken}); err != nil || got != want {
				t.Errorf("Publish = %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

// As many characters, in more bytes: JSON sends each quote as two.
func TestRejectsAPushTooLargeOnceEncoded(t *testing.T) {
	t.Parallel()

	_, err := publishLargest(t, `"`)

	if err == nil || !strings.Contains(err.Error(), "oversized") {
		t.Errorf("Publish = %v, want the request refused as oversized", err)
	}
}

const reachedToken = "got as far as the token"

// publishLargest asks for the largest push, its names filled with filler. The
// daemon asks for a token once it has taken the whole request, and gets none:
// the names are too long to be refs on every system's disk.
func publishLargest(t *testing.T, filler string) (relay.Outcome, error) {
	t.Helper()
	f := newFixture(t)
	s := f.server()
	s.PushToken = func(context.Context, string) (string, error) { return "", finalRefusal(reachedToken) }
	d := start(t, s, shortSocket(t))
	base := f.shared("base")
	pubs := largestPush(base, f.quarantined("tip", base))
	for i := range pubs {
		pubs[i].Ref = strings.ReplaceAll(pubs[i].Ref, "x", filler)
	}
	return d.client.Publish(f.session())(context.Background(), pubs)
}
