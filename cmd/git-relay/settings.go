package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/publisher"
)

const (
	configVariable = "GIT_RELAY_CONFIG"
	defaultConfig  = "/etc/git-relay/config"
)

type settings struct {
	root, hooks, gitleaks, gitShell         string
	socket, state, appID, protocols         string
	bashServe, bashSync, bashPublisherState string
	// 0 leaves the limit to what is timed. A push holds its repository's lock: one
	// that holds it longer than a request waits for it (150 s, internal/gitrepo/lock.go)
	// makes that request fail.
	fetchTimeout, pushTimeout time.Duration
}

func defaultSettings() settings {
	return settings{
		root:               "/srv/git",
		hooks:              "/usr/local/share/git-relay-hooks",
		gitleaks:           "/usr/local/bin/gitleaks",
		gitShell:           "git-shell",
		socket:             publisher.DefaultSocket,
		state:              "/var/lib/git-relay",
		bashServe:          "/usr/local/bin/git-serve-bash",
		bashSync:           "/usr/local/bin/git-sync",
		bashPublisherState: "/var/lib/git-publish",
	}
}

// loadSettings reads the configuration file. sshd, Git and systemd each start
// git-relay with an environment of their own, so a file is what all three share.
func loadSettings(ctx context.Context) (settings, error) {
	file := cmp.Or(os.Getenv(configVariable), defaultConfig)
	if !filepath.IsAbs(file) {
		return settings{}, fmt.Errorf("%s: %s is not an absolute path", configVariable, file)
	}
	config, err := gitrepo.ReadConfig(file)
	if err != nil {
		return settings{}, err
	}
	entries, err := config.Entries(ctx)
	if err != nil {
		return settings{}, err
	}
	// More likely the rest of an interrupted write than a wish for the defaults.
	if len(entries) == 0 {
		return settings{}, fmt.Errorf("%s: sets nothing", file)
	}
	s := defaultSettings()
	for _, entry := range entries {
		if err := s.set(entry.Key, entry.Value); err != nil {
			return settings{}, fmt.Errorf("%s: %s: %w", file, entry.Key, err)
		}
	}
	return s, nil
}

func (s *settings) set(key, value string) error {
	switch key {
	case "relay.root":
		return setPath(&s.root, value)
	case "relay.hooks":
		return setPath(&s.hooks, value)
	case "relay.gitleaks":
		return setProgram(&s.gitleaks, value)
	case "relay.gitshell":
		return setProgram(&s.gitShell, value)
	case "relay.fetchtimeout":
		return setLimit(&s.fetchTimeout, value)
	case "publisher.socket":
		return setPath(&s.socket, value)
	case "publisher.state":
		return setPath(&s.state, value)
	case "publisher.credentials.github.appid":
		s.appID = value
		return nil
	case "publisher.protocols":
		s.protocols = value
		return nil
	case "publisher.pushtimeout":
		return setLimit(&s.pushTimeout, value)
	case "bash.serve":
		return setPath(&s.bashServe, value)
	case "bash.sync":
		return setProgram(&s.bashSync, value)
	case "bash.publisherstate":
		return setPath(&s.bashPublisherState, value)
	}
	return errors.New("unknown setting")
}

// setPath refuses a relative path: the programs that read the settings run in
// different directories.
func setPath(to *string, value string) error {
	if !filepath.IsAbs(value) {
		return fmt.Errorf("%q is not an absolute path", value)
	}
	*to = filepath.Clean(value)
	return nil
}

func setProgram(to *string, value string) error {
	if strings.Contains(value, "/") {
		return setPath(to, value)
	}
	if value == "" {
		return errors.New("names no program")
	}
	*to = value
	return nil
}

func setLimit(to *time.Duration, value string) error {
	d, err := time.ParseDuration(value)
	if err != nil {
		return err
	}
	if d <= 0 {
		return fmt.Errorf("%s is not a positive duration", value)
	}
	*to = d
	return nil
}

func (s settings) bashEnvironment() []string {
	return append(os.Environ(),
		"GIT_ROOT="+s.root, "GITLEAKS="+asFile(s.gitleaks), "GIT_SHELL="+s.gitShell,
		"GIT_SYNC="+s.bashSync, "PUBLISH_STATE="+s.bashPublisherState)
}

// asFile returns the path of a program that may be a name on PATH. The Bash
// server's scripts look for the scanner as a file only.
func asFile(program string) string {
	if path, err := exec.LookPath(program); err == nil {
		return path
	}
	return program
}
