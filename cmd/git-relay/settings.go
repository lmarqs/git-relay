package main

import (
	"cmp"
	"fmt"
	"os"
	"time"

	"github.com/lmarqs/git-relay/internal/publisher"
)

type settings struct {
	root, gitleaks, socket, protocols, state string
	// What serves a repository that is not switched to git-relay, and the
	// directory of the hook of one that is.
	serveBash, gitSync, hooks string
	// The Bash publisher's state; "" is its usual place.
	publisherState string
	// 0 leaves the limit to what is timed. A push holds its repository's lock: one
	// that holds it longer than a request waits for it (150 s, internal/gitrepo/lock.go)
	// makes that request fail.
	fetchTimeout, pushTimeout time.Duration
}

// loadSettings reads the environment. sshd passes a client's on for none of
// these.
func loadSettings() (settings, error) {
	s := settings{
		root:      cmp.Or(os.Getenv("GIT_ROOT"), "/srv/git"),
		gitleaks:  cmp.Or(os.Getenv("GITLEAKS"), "/usr/local/bin/gitleaks"),
		socket:    cmp.Or(os.Getenv("GIT_RELAY_SOCKET"), publisher.DefaultSocket),
		protocols: os.Getenv("GIT_RELAY_PROTOCOLS"),
		// systemd sets it for the daemon.
		state:     cmp.Or(os.Getenv("STATE_DIRECTORY"), "/var/lib/git-relay"),
		serveBash: cmp.Or(os.Getenv("GIT_SERVE_BASH"), "/usr/local/bin/git-serve-bash"),
		gitSync:   cmp.Or(os.Getenv("GIT_SYNC"), "/usr/local/bin/git-sync"),
		hooks:     cmp.Or(os.Getenv("GIT_RELAY_HOOKS"), "/usr/local/share/git-relay-hooks"),
		// As the Bash scripts name it.
		publisherState: os.Getenv("PUBLISH_STATE"),
	}
	var err error
	if s.fetchTimeout, err = limit("GIT_RELAY_FETCH_TIMEOUT"); err != nil {
		return settings{}, err
	}
	s.pushTimeout, err = limit("GIT_RELAY_PUSH_TIMEOUT")
	return s, err
}

// limit is the duration the variable holds, 0 when it is unset.
func limit(variable string) (time.Duration, error) {
	value := os.Getenv(variable)
	if value == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(value)
	if err == nil && d <= 0 {
		err = fmt.Errorf("%s is not a positive duration", value)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", variable, err)
	}
	return d, nil
}
