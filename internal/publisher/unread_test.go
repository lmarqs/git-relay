package publisher

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

// More than the socket buffers hold, so that writing it waits for the reader.
const unreadLength = 8 << 20

// askAndStopReading asks for a token too long to fit the buffers, and returns
// once the daemon has begun to answer.
func askAndStopReading(t *testing.T, s *Server) (*daemon, net.Conn) {
	t.Helper()
	s.ReadLogin = func(context.Context, string) (relay.Login, error) {
		return relay.Login{Token: strings.Repeat("t", unreadLength)}, nil
	}
	d := start(t, s, shortSocket(t))
	connection, err := net.Dial("unix", d.client.Socket)
	if err != nil {
		t.Fatal(err)
	}
	// Registered after the daemon's, so it runs first and frees a stuck write.
	t.Cleanup(func() { connection.Close() })
	io.WriteString(connection, "POST /read-login HTTP/1.1\r\nHost: publisher\r\nContent-Length: 2\r\n\r\n{}")
	connection.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(connection, make([]byte, len("HTTP/1.1 200"))); err != nil {
		t.Fatal(err)
	}
	return d, connection
}

func TestGivesUpOnAResponseThatIsNotRead(t *testing.T) {
	s := newFixture(t).server()
	s.writeTimeout = 200 * time.Millisecond
	_, connection := askAndStopReading(t, s)
	// Far past the write timeout, however late a slow machine runs its timer.
	time.Sleep(3 * time.Second)

	read, _ := io.Copy(io.Discard, connection)

	if read >= unreadLength {
		t.Errorf("the daemon still wrote all %d bytes", read)
	}
}

func TestStopClosesConnectionsThatDoNotEnd(t *testing.T) {
	t.Parallel()
	s := newFixture(t).server()
	s.writeTimeout = time.Minute
	s.shutdownTimeout = 200 * time.Millisecond
	d, _ := askAndStopReading(t, s)

	d.stop()

	wantStopped(t, d)
}
