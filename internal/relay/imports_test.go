package relay

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const module = "github.com/lmarqs/git-relay"

func goList(t *testing.T, args ...string) []string {
	t.Helper()
	out, err := exec.Command("go", append([]string{"list"}, args...)...).Output()
	if err != nil {
		t.Fatalf("go list %q: %v", args, err)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n")
}

func TestImports(t *testing.T) {
	allowed := []string{"context", "errors", "fmt", "path", "regexp", "slices", "sort", "strings", "time"}
	for _, imported := range goList(t, "-f", `{{join .Imports "\n"}}`, ".") {
		if !slices.Contains(allowed, imported) {
			t.Errorf("internal/relay imports %q, allowed are %q", imported, allowed)
		}
	}
}

func TestOnlyPolicyImportsOPA(t *testing.T) {
	const opa = "github.com/open-policy-agent/opa"
	format := `{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}`
	found := false
	for _, line := range goList(t, "-f", format, module+"/...") {
		fields := strings.Fields(line)
		pkg, imports := fields[0], fields[1:]
		uses := slices.ContainsFunc(imports, func(imported string) bool {
			return imported == opa || strings.HasPrefix(imported, opa+"/")
		})
		if pkg == module+"/internal/policy" {
			found = uses
		} else if uses {
			t.Errorf("%s imports OPA; only internal/policy does", pkg)
		}
	}
	if !found {
		t.Error("internal/policy was not seen to import OPA")
	}
}

func TestOnlyCmdImportsConnections(t *testing.T) {
	for _, line := range goList(t, "-f", `{{.ImportPath}} {{join .Imports " "}}`, module+"/...") {
		fields := strings.Fields(line)
		pkg, imports := fields[0], fields[1:]
		if strings.HasPrefix(pkg, module+"/cmd/") || pkg == module+"/internal/relaytest" {
			continue
		}
		for _, imported := range imports {
			if strings.HasPrefix(imported, module+"/") && imported != module+"/internal/relay" {
				t.Errorf("%s imports %s; only cmd imports connections", pkg, imported)
			}
		}
	}
}
