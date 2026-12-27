package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
	hooks = /h
	gitleaks = scanner
	gitShell = /bin/shell
	fetchTimeout = 90s
[publisher]
	socket = /s.sock
	state = /state
	protocols = https:file
	pushTimeout = 2m
[publisher "credentials.github"]
	appId = 123
[bash]
	serve = /serve
	sync = /sync
	publisherState = /receipts
`))
	want := settings{
		root: "/r", hooks: "/h", gitleaks: "scanner", gitShell: "/bin/shell", fetchTimeout: 90 * time.Second,
		socket: "/s.sock", state: "/state", appID: "123", protocols: "https:file", pushTimeout: 2 * time.Minute,
		bashServe: "/serve", bashSync: "/sync", bashPublisherState: "/receipts",
	}
	if got, err := loadSettings(context.Background()); err != nil || got != want {
		t.Errorf("loadSettings = %+v, %v; want %+v", got, err, want)
	}
}

func TestLoadSettingsKeepsTheDefaultsOfWhatIsNotSet(t *testing.T) {
	want := defaultSettings()
	want.root = "/r"
	t.Setenv(configVariable, writeConfig(t, "[relay]\n\troot = /r\n"))
	if got, err := loadSettings(context.Background()); err != nil || got != want {
		t.Errorf("loadSettings = %+v, %v; want %+v", got, err, want)
	}
}

func TestLoadSettingsRefuses(t *testing.T) {
	for _, test := range []struct{ content, want string }{
		{"[relay]\n\troots = /r\n", "relay.roots: unknown setting"},
		{"[relay]\n\troot = r\n", `relay.root: "r" is not an absolute path`},
		{"[relay]\n\troot\n", `relay.root: "" is not an absolute path`},
		{"[relay]\n\tgitleaks = bin/gitleaks\n", `relay.gitleaks: "bin/gitleaks" is not an absolute path`},
		{"[bash]\n\tsync = bin/sync\n", `bash.sync: "bin/sync" is not an absolute path`},
		{"[relay]\n\tgitShell =\n", "relay.gitshell: names no program"},
		{"[relay]\n\tfetchTimeout = soon\n", "relay.fetchtimeout: "},
		{"[publisher]\n\tpushTimeout = 0s\n", "publisher.pushtimeout: 0s is not a positive duration"},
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

func TestBashEnvironmentNamesTheScannerByPath(t *testing.T) {
	dir := t.TempDir()
	scanner := filepath.Join(dir, "scanner")
	if err := os.WriteFile(scanner, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	s := defaultSettings()
	s.gitleaks = "scanner"
	if env := s.bashEnvironment(); !slices.Contains(env, "GITLEAKS="+scanner) {
		t.Errorf("the environment lacks GITLEAKS=%s: %q", scanner, env)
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
