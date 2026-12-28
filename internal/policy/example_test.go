package policy

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

var commentMark = regexp.MustCompile(`(?m)^# ?`)

func TestTheExamplePolicyRefusesSecretsOnceUncommented(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/policy")); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"branches", "dolt"} {
		file := filepath.Join(dir, folder, "secrets.rego")
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		start := strings.Index(string(text), "# import")
		if start < 0 {
			t.Fatalf("%s holds no example", file)
		}
		uncommented := commentMark.ReplaceAllString(string(text)[start:], "")
		if err := os.WriteFile(file, []byte(string(text)[:start]+uncommented), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(dir, []string{"gitleaks"})
	if err != nil {
		t.Fatal(err)
	}
	found := []relay.Finding{{Rule: "key", Message: "a key in a.go"}}
	for _, folder := range []string{"branches", "dolt"} {
		checkAnswer(t, p, folder, map[string]any{"checks": map[string]any{"gitleaks": found}}, "a key in a.go")
	}
}

func TestLoadTellsNoRuleFileFromABrokenPolicy(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir, nil); !errors.Is(err, ErrNoRules) {
		t.Errorf("an empty directory: %v, want ErrNoRules", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stray.rego"), []byte("package relay.repos\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, nil); err == nil || errors.Is(err, ErrNoRules) {
		t.Errorf("a file in no folder: %v, want another error", err)
	}
}

func TestDecides(t *testing.T) {
	p, err := Load("../../examples/policy", []string{"gitleaks"})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Decides("repos") || p.Decides("lib") {
		t.Errorf("Decides(repos) = %t, Decides(lib) = %t", p.Decides("repos"), p.Decides("lib"))
	}
}
