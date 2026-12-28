package main

import (
	"context"
	"errors"
	"io/fs"
	"log/syslog"
	"os"
	"path/filepath"
	"sync"
	"time"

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

// noPolicy is all a client is told of a server that has no policy.
const noPolicy = "no policy on this server allows this"

// brokenPolicy is all a client is told of a policy that cannot answer: why holds
// the server's paths.
const brokenPolicy = "the policy on this server is broken or cannot be read"

// logFault writes what only the server's owner may read, to syslog: serve's
// standard error goes to the client. A syslog that cannot be reached changes no
// answer.
var logFault = func(message string) {
	writer, err := syslog.New(syslog.LOG_ERR|syslog.LOG_DAEMON, "git-relay")
	if err != nil {
		return
	}
	defer writer.Close()
	_ = writer.Err(message)
}

// logWait is how long a refusal waits for its line in the log.
const logWait = time.Second

// logBriefly is logFault, given up on after logWait: log/syslog sets no deadline,
// and a log daemon that is stuck must not hold back an answer.
func logBriefly(message string) {
	write := logFault
	written := make(chan struct{})
	go func() {
		defer close(written)
		write(message)
	}()
	select {
	case <-written:
	case <-time.After(logWait):
	}
}

// askPolicy asks the owner's policy, which it loads when first asked. A process
// serves one request, so an edit applies from the next one.
func askPolicy(s settings) relay.Ask {
	load := sync.OnceValue(func() relay.Ask { return loadPolicy(s) })
	return func(ctx context.Context, folder string, input map[string]any) ([]string, error) {
		return load()(ctx, folder, input)
	}
}

// loadPolicy returns what answers for the policy as it is now. Where there is
// none, everything is refused.
func loadPolicy(s settings) relay.Ask {
	loaded, err := policy.Load(s.policy, checkNames(s))
	if missing := missingPolicy(s.policy, loaded, err); missing != "" {
		logBriefly("refusing everything, for there is no policy: " + missing)
		return func(context.Context, string, map[string]any) ([]string, error) { return []string{noPolicy}, nil }
	}
	if err != nil {
		unusable := cannotAnswer(err)
		return func(context.Context, string, map[string]any) ([]string, error) { return nil, unusable }
	}
	return func(ctx context.Context, folder string, input map[string]any) ([]string, error) {
		reasons, err := loaded.Ask(ctx, folder, input)
		if err != nil {
			return nil, cannotAnswer(err)
		}
		return reasons, nil
	}
}

// cannotAnswer logs why the policy cannot, and returns what the client is told.
func cannotAnswer(why error) error {
	logBriefly("refusing, for the policy cannot answer: " + why.Error())
	return errors.New(brokenPolicy)
}

// missingPolicy says what is not there of the policy in dir, as Load found it.
// It is "" for a policy that can be asked, and for one that is broken.
func missingPolicy(dir string, loaded *policy.Policy, err error) string {
	switch {
	// Not by err, which a link inside dir that lost its target would give too.
	case err != nil && absent(dir):
		return dir + " does not exist"
	case errors.Is(err, policy.ErrNoRules):
		return err.Error()
	case err == nil && !loaded.Decides("repos"):
		return filepath.Join(dir, "repos") + " does not exist"
	}
	return ""
}

func absent(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}
