package policy

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

var commentMark = regexp.MustCompile(`(?m)^# ?`)

func TestTheStarterRefusesSecretsOnceUncommented(t *testing.T) {
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../policy")); err != nil {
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
		checkAnswer(t, p, folder, map[string]any{"checks": map[string]any{"gitleaks": found}}, "fix: a key in a.go")
	}
}
