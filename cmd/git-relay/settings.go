package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lmarqs/git-relay/internal/checks"
	"github.com/lmarqs/git-relay/internal/gitrepo"
	"github.com/lmarqs/git-relay/internal/publisher"
	"github.com/lmarqs/git-relay/internal/relay"
)

const (
	configVariable = "GIT_RELAY_CONFIG"
	defaultConfig  = "/etc/git-relay/config"

	defaultCheckTimeout = 5 * time.Minute
)

var (
	errUnknownSetting = errors.New("unknown setting")
	errSetTwice       = errors.New("is set twice")

	// The names that Rego reads as input.checks.NAME.
	checkName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

type settings struct {
	root, policy, hooks, gitShell   string
	socket, state, appID, protocols string
	branchPrefix                    relay.BranchPrefix
	// A push holds its repository's lock: one that holds it longer than a request
	// waits for it (150 s, internal/gitrepo/lock.go) makes that request fail.
	fetchTimeout, pushTimeout time.Duration
	checks                    []checks.Check
}

func defaultSettings() settings {
	return settings{
		root:         "/srv/git",
		policy:       "/etc/git-relay/policy",
		hooks:        "/usr/local/lib/git-relay/hooks",
		branchPrefix: relay.DefaultBranchPrefix,
		gitShell:     "git-shell",
		socket:       publisher.DefaultSocket,
		state:        "/var/lib/git-relay",
		fetchTimeout: gitrepo.DefaultFetchTimeout,
		pushTimeout:  publisher.DefaultPushTimeout,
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
	if err := s.completeChecks(); err != nil {
		return settings{}, fmt.Errorf("%s: %w", file, err)
	}
	return s, nil
}

// settable are the settings of a configuration file, but those of its checks,
// spelled as docs/interfaces/configuration.md does.
var settable = []struct {
	key string
	set func(*settings, string) error
}{
	{"relay.root", func(s *settings, v string) error { return setPath(&s.root, v) }},
	{"relay.policy", func(s *settings, v string) error { return setPath(&s.policy, v) }},
	{"relay.hooks", func(s *settings, v string) error { return setPath(&s.hooks, v) }},
	{"relay.branchPrefix", func(s *settings, v string) error { return setBranchPrefix(&s.branchPrefix, v) }},
	{"relay.gitShell", func(s *settings, v string) error { return setProgram(&s.gitShell, v) }},
	{"relay.fetchTimeout", func(s *settings, v string) error { return setLimit(&s.fetchTimeout, v) }},
	{"publisher.socket", func(s *settings, v string) error { return setPath(&s.socket, v) }},
	{"publisher.state", func(s *settings, v string) error { return setPath(&s.state, v) }},
	{"publisher.credentials.github.appId", func(s *settings, v string) error { return setText(&s.appID, v) }},
	{"publisher.pushTimeout", func(s *settings, v string) error { return setLimit(&s.pushTimeout, v) }},
	{"publisher.protocols", func(s *settings, v string) error { return setText(&s.protocols, v) }},
}

// checkFields are the settings of one check, check.NAME.key.
var checkFields = []struct {
	key string
	set func(*checks.Check, string) error
}{
	{"command", func(c *checks.Check, v string) error { return setCommand(&c.Command, v) }},
	{"timeout", setCheckTimeout},
}

// listed is a key as Git lists it: in lower case, but for a subsection.
func listed(key string) string {
	first, last := strings.Index(key, "."), strings.LastIndex(key, ".")
	return strings.ToLower(key[:first]) + key[first:last] + strings.ToLower(key[last:])
}

func (s *settings) set(key, value string) error {
	if check, found := strings.CutPrefix(key, "check."); found {
		return s.setCheck(check, value)
	}
	for _, setting := range settable {
		if key == listed(setting.key) {
			return setting.set(s, value)
		}
	}
	return errUnknownSetting
}

// setCheck takes the key without its section: NAME.command or NAME.timeout.
func (s *settings) setCheck(key, value string) error {
	dot := strings.LastIndex(key, ".")
	if dot < 0 {
		return errUnknownSetting
	}
	name, key := key[:dot], key[dot+1:]
	if !checkName.MatchString(name) {
		return fmt.Errorf("the name %q does not match [a-z][a-z0-9_]*", name)
	}
	for _, field := range checkFields {
		if key == field.key {
			return field.set(s.check(name), value)
		}
	}
	return errUnknownSetting
}

func setCheckTimeout(c *checks.Check, value string) error {
	if c.Timeout != 0 {
		return errSetTwice
	}
	return setLimit(&c.Timeout, value)
}

func setText(to *string, value string) error {
	*to = value
	return nil
}

// check returns the check of that name, added if it is new.
func (s *settings) check(name string) *checks.Check {
	at := slices.IndexFunc(s.checks, func(c checks.Check) bool { return c.Name == name })
	if at < 0 {
		at = len(s.checks)
		s.checks = append(s.checks, checks.Check{Name: name})
	}
	return &s.checks[at]
}

func (s *settings) completeChecks() error {
	for i := range s.checks {
		check := &s.checks[i]
		if check.Command == "" {
			return fmt.Errorf("check.%s: has no command", check.Name)
		}
		check.Timeout = cmp.Or(check.Timeout, defaultCheckTimeout)
	}
	return nil
}

func setCommand(to *string, value string) error {
	if *to != "" {
		return errSetTwice
	}
	if strings.TrimSpace(value) == "" {
		return errors.New("is empty")
	}
	*to = value
	return nil
}

// setBranchPrefix takes what makes a branch name when one is put after it, and
// "" for no prefix.
func setBranchPrefix(to *relay.BranchPrefix, value string) error {
	if value != "" && !relay.Publishable("refs/heads/"+value+"x") {
		return fmt.Errorf("%q cannot begin a branch name", value)
	}
	*to = relay.BranchPrefix(value)
	return nil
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
