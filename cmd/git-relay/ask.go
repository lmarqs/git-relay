package main

import (
	"context"
	"sync"

	"github.com/lmarqs/git-relay/internal/policy"
	"github.com/lmarqs/git-relay/internal/relay"
)

// checkNames are the checks that a policy may name.
func checkNames(s settings) []string {
	var names []string
	for _, check := range s.checks {
		names = append(names, check.Name)
	}
	return names
}

// askPolicy asks the owner's policy, which it loads when first asked. A process
// serves one request, so an edit applies from the next one.
func askPolicy(s settings) relay.Ask {
	load := sync.OnceValues(func() (*policy.Policy, error) { return policy.Load(s.policy, checkNames(s)) })
	return func(ctx context.Context, folder string, input map[string]any) ([]string, error) {
		loaded, err := load()
		if err != nil {
			return nil, err
		}
		return loaded.Ask(ctx, folder, input)
	}
}
