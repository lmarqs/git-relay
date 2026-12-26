package main

import (
	"cmp"
	"fmt"
	"os"
	"time"

	"github.com/lmarqs/worker/internal/publisher"
)

type settings struct {
	root, gitleaks, socket, protocols, state string
	// 0 leaves the limit to what is timed.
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
		state: cmp.Or(os.Getenv("STATE_DIRECTORY"), "/var/lib/git-relay"),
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
