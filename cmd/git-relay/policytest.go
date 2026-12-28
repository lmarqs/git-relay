package main

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/lmarqs/git-relay/internal/policy"
)

// policyTest tests the policy in the directory operands name, or the installed one.
func policyTest(ctx context.Context, s settings, operands []string) int {
	dir := s.policy
	if len(operands) > 0 {
		dir = operands[0]
	}
	if err := policy.Test(ctx, dir, checkNames(s), os.Stdout); err != nil {
		say("git-relay policy test: %s: %v", dir, err)
		return 1
	}
	return 0
}

// unlessMissing lets a policy be tested where git-relay is not installed.
func unlessMissing(s settings, err error) (settings, error) {
	if !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	say("git-relay policy test: testing with no checks configured: %v", err)
	return defaultSettings(), nil
}
