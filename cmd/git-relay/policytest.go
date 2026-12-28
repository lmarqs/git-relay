package main

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/lmarqs/git-relay/internal/policy"
)

func testPolicy(ctx context.Context, dir string, checks []string) int {
	if err := policy.Test(ctx, dir, checks, os.Stdout); err != nil {
		say("git-relay policy test: %s: %v", dir, err)
		return 1
	}
	return 0
}

// checkNames are the checks that a policy may name.
func checkNames(settings) []string { return nil }

// unlessMissing lets a policy be tested where git-relay is not installed.
func unlessMissing(s settings, err error) (settings, error) {
	if !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	say("git-relay policy test: testing with no checks configured: %v", err)
	return defaultSettings(), nil
}
