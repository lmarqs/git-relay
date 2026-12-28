package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lmarqs/git-relay/internal/checks"
	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestLoadSettings(t *testing.T) {
	t.Setenv(configVariable, writeConfig(t, `
[relay]
	root = /r/
	policy = /p
	hooks = /h/
	branchPrefix = bots/
	gitShell = /bin/shell
	fetchTimeout = 90s
[publisher]
	socket = /s.sock
	state = /state
	protocols = https:file
	pushTimeout = 2m
[publisher "credentials.github"]
	appId = 123
[check "licenses"]
	timeout = 1m
	command = /c/licenses --strict
[check "gitleaks_2"]
	command = /c/gitleaks
`))
	want := settings{
		root: "/r", policy: "/p", hooks: "/h", branchPrefix: "bots/", gitShell: "/bin/shell", fetchTimeout: 90 * time.Second,
		socket: "/s.sock", state: "/state", appID: "123", protocols: "https:file", pushTimeout: 2 * time.Minute,
		checks: []checks.Check{
			{Name: "licenses", Command: "/c/licenses --strict", Timeout: time.Minute},
			{Name: "gitleaks_2", Command: "/c/gitleaks", Timeout: 5 * time.Minute},
		},
	}
	if got, err := loadSettings(context.Background()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("loadSettings = %+v, %v; want %+v", got, err, want)
	}
}

func TestLoadSettingsKeepsTheDefaultsOfWhatIsNotSet(t *testing.T) {
	want := defaultSettings()
	want.root = "/r"
	t.Setenv(configVariable, writeConfig(t, "[relay]\n\troot = /r\n"))
	if got, err := loadSettings(context.Background()); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("loadSettings = %+v, %v; want %+v", got, err, want)
	}
}

func TestLoadSettingsBranchPrefix(t *testing.T) {
	for content, want := range map[string]relay.BranchPrefix{
		"[relay]\n\troot = /r\n":           "agents/",
		"[relay]\n\tbranchPrefix =\n":      "",
		"[relay]\n\tbranchPrefix = bot-\n": "bot-",
		"[relay]\n\tbranchPrefix = a/b/\n": "a/b/",
		"[relay]\n\tbranchPrefix = \"\"\n": "",
	} {
		t.Setenv(configVariable, writeConfig(t, content))
		if got, err := loadSettings(context.Background()); err != nil || got.branchPrefix != want {
			t.Errorf("with %q: branchPrefix = %q, %v; want %q", content, got.branchPrefix, err, want)
		}
	}
}

func TestLoadSettingsRefuses(t *testing.T) {
	for _, test := range []struct{ content, want string }{
		{"[relay]\n\troots = /r\n", "relay.roots: unknown setting"},
		{"[relay]\n\tbranchPrefix = a b/\n", `relay.branchprefix: "a b/" cannot begin a branch name`},
		{"[relay]\n\tbranchPrefix = /\n", `relay.branchprefix: "/" cannot begin`},
		{"[relay]\n\tbranchPrefix = a..\n", `relay.branchprefix: "a.." cannot begin`},
		{"[relay]\n\tbranchPrefix = .a/\n", `relay.branchprefix: ".a/" cannot begin`},
		{"[relay]\n\troot = r\n", `relay.root: "r" is not an absolute path`},
		{"[relay]\n\troot\n", `relay.root: "" is not an absolute path`},
		{"[relay]\n\tgitleaks = /g\n", "relay.gitleaks: unknown setting"},
		{"[relay]\n\thooks = h\n", `relay.hooks: "h" is not an absolute path`},
		{"[relay]\n\tgitShell = bin/git-shell\n", `relay.gitshell: "bin/git-shell" is not an absolute path`},
		{"[relay]\n\tgitShell =\n", "relay.gitshell: names no program"},
		{"[relay]\n\tfetchTimeout = soon\n", "relay.fetchtimeout: "},
		{"[publisher]\n\tpushTimeout = 0s\n", "publisher.pushtimeout: 0s is not a positive duration"},
		{"[check \"Licenses\"]\n\tcommand = c\n", `check.Licenses.command: the name "Licenses" does not match [a-z][a-z0-9_]*`},
		{"[check \"a-b\"]\n\tcommand = c\n", `check.a-b.command: the name "a-b" does not match`},
		{"[check \"a.b\"]\n\tcommand = c\n", `check.a.b.command: the name "a.b" does not match`},
		{"[check \"2a\"]\n\tcommand = c\n", `check.2a.command: the name "2a" does not match`},
		{"[check \"\"]\n\tcommand = c\n", `check..command: the name "" does not match`},
		{"[check]\n\tcommand = c\n", "check.command: unknown setting"},
		{"[check \"a\"]\n\tcommands = c\n", "check.a.commands: unknown setting"},
		{"[check \"a\"]\n\ttimeout = 1m\n", "check.a: has no command"},
		{"[check \"a\"]\n\tcommand = \n", "check.a.command: is empty"},
		{"[check \"a\"]\n\tcommand\n", "check.a.command: is empty"},
		{"[check \"a\"]\n\tcommand = c\n[check \"a\"]\n\tcommand = c\n", "check.a.command: is set twice"},
		{"[check \"a\"]\n\ttimeout = 1m\n\ttimeout = 2m\n", "check.a.timeout: is set twice"},
		{"[check \"a\"]\n\tcommand = c\n\ttimeout = 0s\n", "check.a.timeout: 0s is not a positive duration"},
		{"[check \"a\"]\n\tcommand = c\n\ttimeout = -1m\n", "check.a.timeout: -1m is not a positive duration"},
		{"[check \"a\"]\n\tcommand = c\n\ttimeout = 5\n", "check.a.timeout: "},
		{"[relay\n", "git config: "},
		{"", "sets nothing"},
		{"# nothing\n[relay]\n", "sets nothing"},
		{"[relay]\n\troot = /srv/git\x00x\n", "holds a NUL byte"},
	} {
		file := writeConfig(t, test.content)
		t.Setenv(configVariable, file)
		if _, err := loadSettings(context.Background()); err == nil || !strings.HasPrefix(err.Error(), file+": "+test.want) {
			t.Errorf("with %q: %v, want %q", test.content, err, test.want)
		}
	}
	for _, file := range []string{filepath.Join(t.TempDir(), "missing"), t.TempDir(), "config"} {
		t.Setenv(configVariable, file)
		if _, err := loadSettings(context.Background()); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("with %s=%s: %v, want an error naming it", configVariable, file, err)
		}
	}
}

const configurationPage = "../../docs/interfaces/configuration.md"

// documentedDefaults maps each setting of the page to its default.
func documentedDefaults(t *testing.T) map[string]string {
	t.Helper()
	defaults := map[string]string{}
	for _, row := range relaytest.DocRows(t, configurationPage, "```ini") {
		defaults[strings.Trim(row[0], "`")] = strings.Trim(row[1], "`")
	}
	return defaults
}

func TestTheConfigurationPageListsTheSettings(t *testing.T) {
	var settableKeys []string
	for _, setting := range settable {
		settableKeys = append(settableKeys, setting.key)
	}
	for _, field := range checkFields {
		settableKeys = append(settableKeys, "check.NAME."+field.key)
	}
	slices.Sort(settableKeys)
	if documented := slices.Sorted(maps.Keys(documentedDefaults(t))); !slices.Equal(settableKeys, documented) {
		t.Errorf("one may set %q, the page lists %q", settableKeys, documented)
	}
}

// Setting a documented default changes nothing.
func TestTheConfigurationPageGivesTheDefaults(t *testing.T) {
	documented := documentedDefaults(t)
	for _, setting := range settable {
		value := documented[setting.key]
		if value == "empty" {
			value = ""
		}
		got := defaultSettings()
		if err := got.set(listed(setting.key), value); err != nil || !reflect.DeepEqual(got, defaultSettings()) {
			t.Errorf("%s set to %q: %+v, %v; want the defaults", setting.key, value, got, err)
		}
	}

	if got := documented["check.NAME.command"]; got != "none" {
		t.Errorf("the page says check.NAME.command defaults to %q, it has no default", got)
	}
	var check settings
	if err := check.set("check.a.command", "c"); err != nil {
		t.Fatal(err)
	}
	if err := check.completeChecks(); err != nil {
		t.Fatal(err)
	}
	want, err := time.ParseDuration(documented["check.NAME.timeout"])
	if err != nil || check.checks[0].Timeout != want {
		t.Errorf("a check's time limit is %v, the page says %v, %v", check.checks[0].Timeout, want, err)
	}
}

func TestLoadSettingsNeedsTheDefaultFile(t *testing.T) {
	if _, err := os.Lstat(defaultConfig); err == nil {
		t.Skipf("this machine has %s", defaultConfig)
	}
	t.Setenv(configVariable, "")
	if _, err := loadSettings(context.Background()); err == nil || !strings.Contains(err.Error(), defaultConfig) {
		t.Errorf("loadSettings = %v, want an error naming %s", err, defaultConfig)
	}
}
