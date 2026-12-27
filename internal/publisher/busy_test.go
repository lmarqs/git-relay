package publisher

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/relay"
)

// gate holds the token functions, which ignore their context here, until the
// test lets them go.
type gate struct {
	entered atomic.Int32
	open    chan struct{}
}

func newGate() *gate { return &gate{open: make(chan struct{})} }

func (g *gate) logIn(context.Context, string) (relay.Login, error) {
	g.entered.Add(1)
	<-g.open
	return relay.Login{}, nil
}

func (g *gate) release(count int) {
	for range count {
		g.open <- struct{}{}
	}
}

// startGated starts s, and opens its gates for good before the daemon stops.
func startGated(t *testing.T, s *Server, gates ...*gate) *daemon {
	t.Helper()
	d := start(t, s, shortSocket(t))
	t.Cleanup(func() {
		for _, g := range gates {
			close(g.open)
		}
	})
	return d
}

func (g *gate) wantEntered(t *testing.T, count int32) {
	t.Helper()
	eventually(t, hangGuard, fmt.Sprintf("%d calls did not get in", count), func() bool {
		return g.entered.Load() >= count
	})
}

// publishNew publishes tip as the new branch agents/x<n>.
func (f *fixture) publishNew(ctx context.Context, d *daemon, tip string, n int) <-chan published {
	pubs := []relay.Publication{{Ref: fmt.Sprintf("%s%d", branch, n), New: tip}}
	done := make(chan published, 1)
	go func() {
		outcome, err := d.client.Publish(f.session())(ctx, pubs)
		done <- published{outcome, err}
	}()
	return done
}

func wantPublished(t *testing.T, done <-chan published) published {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(hangGuard):
		t.Fatal("the publish did not return")
		return published{}
	}
}

func wantAccepted(t *testing.T, done <-chan published) {
	t.Helper()
	if got := wantPublished(t, done); got.err != nil || got.outcome != (relay.Outcome{Result: relay.Accepted}) {
		t.Errorf("outcome = %+v, %v", got.outcome, got.err)
	}
}

// busyDaemon has four publishes held at the gate.
func busyDaemon(t *testing.T, f *fixture, s *Server) (d *daemon, g *gate, tip string, held []<-chan published) {
	t.Helper()
	g = newGate()
	s.PushLogin = g.logIn
	d = startGated(t, s, g)
	tip = f.quarantined("tip", f.shared("base"))
	for n := range 4 {
		held = append(held, f.publishNew(context.Background(), d, tip, n))
	}
	g.wantEntered(t, 4)
	return d, g, tip, held
}

// wantFourSlots fails unless four publishes can be under way at once.
func wantFourSlots(t *testing.T, f *fixture, d *daemon, g *gate, tip string) {
	t.Helper()
	before := g.entered.Load()
	var held []<-chan published
	for n := range 4 {
		held = append(held, f.publishNew(context.Background(), d, tip, 10+n))
	}
	g.wantEntered(t, before+4)
	g.release(4)
	for _, done := range held {
		wantPublished(t, done)
	}
}

func TestPublishesFourAtOnce(t *testing.T) {
	f := newFixture(t)
	d, g, tip, held := busyDaemon(t, f, f.server())

	fifth := f.publishNew(context.Background(), d, tip, 4)
	// Long enough for the fifth to have got in, were it let in.
	time.Sleep(500 * time.Millisecond)

	if got := g.entered.Load(); got != 4 {
		t.Errorf("%d publishes are under way", got)
	}
	views, err := filepath.Glob(filepath.Join(f.base, "state", "publishing", "*", "objects-*"))
	if err != nil || len(views) != 8 {
		t.Errorf("%d views of two per publish, %v", len(views), err)
	}
	g.release(5)
	for _, done := range append(held, fifth) {
		wantAccepted(t, done)
	}
}

func TestWaitingTooLongIsNoOutcome(t *testing.T) {
	logged := captureLog(t)
	f := newFixture(t)
	s := f.server()
	s.PublishTimeout = time.Second
	// Only the publish that finds no slot is on the clock: the others take as long
	// as the machine needs.
	var onTheClock atomic.Bool
	s.Limit = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		if onTheClock.Load() {
			return context.WithTimeout(ctx, d)
		}
		return context.WithCancel(ctx)
	}
	d, g, tip, held := busyDaemon(t, f, s)

	onTheClock.Store(true)
	sent := time.Now()
	got := wantPublished(t, f.publishNew(context.Background(), d, tip, 4))
	onTheClock.Store(false)
	if took := time.Since(sent); took > 10*time.Second {
		t.Errorf("gave up after %s", took)
	}

	if got.outcome != (relay.Outcome{}) || got.err == nil || !strings.Contains(got.err.Error(), "busy") {
		t.Errorf("Publish = %+v, %v, want no outcome and an error", got.outcome, got.err)
	}
	if !strings.Contains(logged.String(), "gave up waiting") {
		t.Errorf("logged %q", logged.String())
	}
	g.release(4)
	for _, done := range held {
		wantPublished(t, done)
	}
	wantFourSlots(t, f, d, g, tip)
}

func TestCancelledWhileWaiting(t *testing.T) {
	logged := captureLog(t)
	f := newFixture(t)
	s := f.server()
	// The daemon starts a publish's clock as the last thing before it waits.
	var clocks atomic.Int32
	s.Limit = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		defer clocks.Add(1)
		return context.WithTimeout(ctx, d)
	}
	d, g, tip, held := busyDaemon(t, f, s)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	before := clocks.Load()
	fifth := f.publishNew(ctx, d, tip, 4)
	eventually(t, hangGuard, "the fifth publish did not arrive", func() bool { return clocks.Load() > before })

	cancelled := time.Now()
	cancel()

	if got := wantPublished(t, fifth); got.outcome != (relay.Outcome{}) || !errors.Is(got.err, context.Canceled) {
		t.Errorf("Publish = %+v, %v", got.outcome, got.err)
	}
	if took := time.Since(cancelled); took > 5*time.Second {
		t.Errorf("returned %s after it was cancelled", took)
	}
	eventually(t, 5*time.Second, "the daemon kept the request waiting", func() bool {
		return strings.Contains(logged.String(), "gave up waiting")
	})
	g.release(4)
	for _, done := range held {
		wantAccepted(t, done)
	}
	if got := g.entered.Load(); got != 4 {
		t.Errorf("%d publishes ran, the cancelled one among them", got)
	}
	if at := f.ref(branch + "4"); at != "" {
		t.Errorf("upstream has %q", at)
	}
	wantFourSlots(t, f, d, g, tip)
}

func TestReadsFourTokensAtOnce(t *testing.T) {
	t.Parallel()
	const url = "https://github.com/o/r.git"
	f := newFixture(t)
	s := f.server()
	g := newGate()
	s.ReadLogin = g.logIn
	s.tokenTimeout = time.Second
	d := startGated(t, s, g)
	held := make(chan error, 4)
	for range 4 {
		go func() {
			_, err := d.client.ReadLogin(context.Background(), url)
			held <- err
		}()
	}
	g.wantEntered(t, 4)

	// Tokens being bounded apart, a publish still runs.
	wantAccepted(t, f.publishNew(context.Background(), d, f.quarantined("tip"), 0))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := d.client.ReadLogin(ctx, url)

	if err == nil || !strings.Contains(err.Error(), "busy") || errors.Is(err, relay.ErrUnreachable) {
		t.Errorf("ReadLogin = %v, want busy, and GitHub not blamed", err)
	}
	if got := g.entered.Load(); got != 4 {
		t.Errorf("%d token requests are under way", got)
	}
	g.release(4)
	for range 4 {
		if err := <-held; err != nil {
			t.Error(err)
		}
	}
	for range 4 {
		go func() {
			_, err := d.client.ReadLogin(context.Background(), url)
			held <- err
		}()
	}
	g.wantEntered(t, 8)
	g.release(4)
}
