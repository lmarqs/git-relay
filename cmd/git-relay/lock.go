package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/lmarqs/worker/internal/gitrepo"
)

// lockWait and settingsWait, how long a request waits for a repository and a
// change for the requests under way, are variables so that a test need not wait
// that long.
var (
	lockWait     = 150 * time.Second
	settingsWait = 5 * time.Minute
)

// shareSettings keeps every repository's settings as they are until the returned
// file is closed: take it before reading one.
func shareSettings(ctx context.Context, s settings) (*os.File, error) {
	return settingsLock(ctx, s, gitrepo.Share)
}

// changeSettings waits for the requests under way to end, and holds others back
// until the returned file is closed. Take it before a repository's lock.
func changeSettings(ctx context.Context, s settings) (*os.File, error) {
	wait := settingsWait
	file, err := settingsLock(ctx, s, func(f *os.File) error { return gitrepo.Lock(f, wait) })
	if errors.Is(err, gitrepo.ErrLocked) {
		err = fmt.Errorf("requests are still under way after %v, so nothing changed: %w", wait, err)
	}
	return file, err
}

func settingsLock(ctx context.Context, s settings, take func(*os.File) error) (*os.File, error) {
	file, err := gitrepo.OpenSettingsLock(s.root)
	if err != nil {
		return nil, err
	}
	if err := await(ctx, func() error { return take(file) }); err != nil {
		// Once ctx has ended, await's goroutine may still be using the file.
		if ctx.Err() == nil {
			file.Close()
		}
		return nil, err
	}
	return file, nil
}

// lock waits for the repository's lock until ctx ends.
func lock(ctx context.Context, file *os.File) error {
	wait := lockWait
	return await(ctx, func() error { return gitrepo.Lock(file, wait) })
}

// await runs take, which waits for a lock, until ctx ends, so that a signal does
// not leave the process waiting. The caller then exits, which gives up a lock
// that comes later.
func await(ctx context.Context, take func() error) error {
	taken := make(chan error, 1)
	go func() { taken <- take() }()
	select {
	case err := <-taken:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
