package relaytest

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"
)

// ClockFrom returns a context.WithTimeout whose clock starts only once started
// is closed, so that a test of a time limit reaches the step it stalls however
// slow the machine.
func ClockFrom(started <-chan struct{}) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	return func(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
		stop := make(chan struct{})
		c := &clocked{Context: parent, done: make(chan struct{})}
		go c.run(started, stop, limit)
		return c, sync.OnceFunc(func() {
			close(stop)
			<-c.done
		})
	}
}

type clocked struct {
	context.Context
	done chan struct{}
	err  error // set before done is closed
}

func (c *clocked) run(started, stop <-chan struct{}, limit time.Duration) {
	defer close(c.done)
	var expired <-chan time.Time
	for {
		select {
		case <-started:
			started, expired = nil, time.After(limit)
		case <-expired:
			c.err = context.DeadlineExceeded
			return
		case <-c.Context.Done():
			c.err = c.Context.Err()
			return
		case <-stop:
			c.err = context.Canceled
			return
		}
	}
}

func (c *clocked) Done() <-chan struct{} { return c.done }

func (c *clocked) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

// Appears returns a channel that is closed once path exists.
func Appears(t testing.TB, path string) <-chan struct{} {
	appeared := make(chan struct{})
	go func() {
		for t.Context().Err() == nil {
			if _, err := os.Stat(path); err == nil {
				close(appeared)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	return appeared
}

// Since is how long ago a stalled step wrote started, the file that says it
// began. The test stops when it never did.
func Since(t testing.TB, started string) time.Duration {
	t.Helper()
	info, err := os.Stat(started)
	if err != nil {
		t.Fatalf("the stalled step never began: %v", err)
	}
	return time.Since(info.ModTime())
}
