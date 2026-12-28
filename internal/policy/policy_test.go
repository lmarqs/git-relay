package policy

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/lmarqs/git-relay/internal/relay"
)

type files map[string]string

func write(t *testing.T, policy files) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range policy {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, policy files, checks ...string) *Policy {
	t.Helper()
	p, err := Load(write(t, policy), checks)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// request is an ordinary push of a ref, with change made to it.
func request(change map[string]any) map[string]any {
	input := map[string]any{
		"repo": "acme/api", "actor": "worker-1", "name": "fix", "target": "agents/fix", "action": "create",
		"on_github": true, "default_branch": "main", "commits": []any{}, "files": []any{},
	}
	maps.Copy(input, change)
	return input
}

func checkAnswer(t *testing.T, p *Policy, folder string, change map[string]any, want ...string) {
	t.Helper()
	input := request(change)
	got, err := p.Ask(context.Background(), folder, input)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Ask(%s, %v) = %q, %v; want %q", folder, input, got, err, want)
	}
}

func file(path string) map[string]any { return map[string]any{"path": path, "size": 1, "commit": "c1"} }

func TestFilesOfAFolderAddUp(t *testing.T) {
	p := load(t, files{
		"branches/a.rego": "package relay.branches\n\ndeny contains \"z\" if input.action == \"delete\"\n",
		"branches/b.rego": "package relay.branches\n\ndeny contains \"a\" if input.actor == \"worker-1\"\n",
	})
	checkAnswer(t, p, "branches", map[string]any{"action": "delete", "actor": "worker-1"}, "a", "z")
	checkAnswer(t, p, "branches", map[string]any{"action": "delete", "actor": "user-1"}, "z")
	checkAnswer(t, p, "branches", map[string]any{"action": "create", "actor": "user-1"})
}

func TestLibIsShared(t *testing.T) {
	p := load(t, files{
		"lib/paths.rego": "package relay.lib\n\ninside(file, dir) if startswith(file, concat(\"\", [dir, \"/\"]))\n",
		"branches/files.rego": `package relay.branches

import data.relay.lib

deny contains file.path if {
	some file in input.files
	lib.inside(file.path, "a")
}
`,
	})
	changed := []any{file("a/b"), file("b")}
	checkAnswer(t, p, "branches", map[string]any{"files": changed}, "a/b")
}

func TestAPolicyReadsWhatItsFilesDefine(t *testing.T) {
	p := load(t, files{
		"lib/a.rego": `package relay.lib

owners := {"acme/api": {"user-1"}}

limits["agents/fix"] := 1

even(n) if n % 2 == 0
`,
		"tags/a.rego": `package relay.tags

import data.relay.lib

deny contains "not an owner" if not input.actor in lib.owners[input.repo]

deny contains "no owners" if not lib.owners["acme/api"]

deny contains "limited" if lib.limits[input.target] == 1

deny contains sprintf("odd %s", [key]) if {
	some key, n in data.relay.tags.counts
	not lib.even(n)
}

deny contains sprintf("found %s", [name]) if {
	some name
	data.relay.lib[name]["agents/fix"] == 1
}

counts := {"a": 1, "b": 2}
`,
	})
	checkAnswer(t, p, "tags", nil, "found limits", "limited", "not an owner", "odd a")
	checkAnswer(t, p, "tags", map[string]any{"actor": "user-1", "target": "x"}, "found limits", "odd a")
}

func TestAMissingFolderRefuses(t *testing.T) {
	p := load(t, files{"repos/a.rego": "package relay.repos\n\ndeny contains \"x\" if false\n"})
	checkAnswer(t, p, "tags", nil, "no policy for tags")
}

func TestEveryMemberOfDenyRefuses(t *testing.T) {
	for member, want := range map[string]string{
		`""`:         "refused by the policy",
		`" \n"`:      "refused by the policy",
		`false`:      "false",
		`null`:       "null",
		`{"why": 1}`: `{"why":1}`,
	} {
		p := load(t, files{"tags/a.rego": "package relay.tags\n\ndeny contains " + member + "\n"})
		checkAnswer(t, p, "tags", nil, want)
	}
}

func TestLoadRefuses(t *testing.T) {
	const allowsAll = "deny contains \"x\" if false\n"
	for name, test := range map[string]struct {
		policy files
		want   []string
	}{
		"a syntax error": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains if\n"}, []string{"tags/a.rego:3"}},
		"another package": {
			files{"tags/a.rego": "# A\npackage other\n\n" + allowsAll}, []string{"tags/a.rego:2", "relay.tags"}},
		"the package of another folder": {
			files{"tags/a.rego": "package relay.dolt\n\n" + allowsAll}, []string{"tags/a.rego:1", "relay.tags"}},
		"a folder without deny": {
			files{"tags/a.rego": "package relay.tags\n\ndenny contains \"x\"\n"}, []string{"tags: ", "deny"}},
		"an empty folder beside a full one": {
			files{"tags/README": "", "dolt/a.rego": "package relay.dolt\n\n" + allowsAll}, []string{"tags: ", "deny"}},
		"a deny that is a value": {
			files{"tags/a.rego": "package relay.tags\n\ndeny := \"x\"\n"}, []string{"tags/a.rego:3", "deny contains"}},
		"a deny that is a condition": {
			files{"tags/a.rego": "package relay.tags\n\ndeny if input.actor == \"x\"\n"}, []string{"tags/a.rego:3", "deny contains"}},
		"a deny that is an object": {
			files{"tags/a.rego": "package relay.tags\n\ndeny.x contains \"x\"\n"}, []string{"tags/a.rego:3", "deny contains"}},
		"an unknown fact": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if input.knd == \"a\"\n"}, []string{"tags/a.rego:3", "input.knd"}},
		"a fact of the other folders": {
			files{"repos/a.rego": "package relay.repos\n\ndeny contains \"x\" if count(input.files) > 1\n"}, []string{"repos/a.rego:3", "input.files"}},
		"a check that is not configured": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if count(input.checks.gitleeks) > 0\n"}, []string{"tags/a.rego:3", "input.checks.gitleeks"}},
		"an unknown field of a finding": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains found.pth if some found in input.checks.gitleaks\n"}, []string{"tags/a.rego:3", "pth"}},
		"an unknown field of a file": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains file.pth if some file in input.files\n"}, []string{"tags/a.rego:3", "pth"}},
		"an unknown field of a file inside every": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if every f in input.files { f.szie == 0 }\n"}, []string{"tags/a.rego:3", "szie"}},
		"an unknown field of a commit inside every": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if every i, c in input.commits { i >= 0; c.athor != \"\" }\n"}, []string{"tags/a.rego:3", "athor"}},
		"an unknown field of a finding inside nested every": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if {\n\tevery f in input.files {\n\t\tevery found in input.checks.gitleaks { found.pth == f.path }\n\t}\n}\n"}, []string{"tags/a.rego:5", "pth"}},
		"an unknown field inside every of a comprehension under not": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if not count([1 | every f in input.files { f.szie == 0 }]) > 0\n"}, []string{"tags/a.rego:3", "szie"}},
		"an unknown field inside every of lib": {
			files{
				"tags/a.rego": "package relay.tags\n\nimport data.relay.lib\n\ndeny contains \"x\" if lib.empty\n",
				"lib/a.rego":  "package relay.lib\n\nempty if every f in input.files { f.szie == 0 }\n",
			}, []string{"lib/a.rego:3", "szie"}},
		"every over a text, which never holds": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if every c in input.name { c == \"a\" }\n"}, []string{"tags/a.rego:3", "string"}},
		"an unknown function": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if startwith(input.name, \"v\")\n"}, []string{"tags/a.rego:3", "startwith"}},
		"a helper that lib does not define": {
			files{
				"tags/a.rego": "package relay.tags\n\nimport data.relay.lib\n\ndeny contains \"x\" if input.name in lib.nope\n",
				"lib/a.rego":  "package relay.lib\n\nnames := {\"x\"}\n",
			}, []string{"tags/a.rego:5", "data.relay.lib.nope"}},
		"a rule of another folder": {
			files{
				"tags/a.rego":     "package relay.tags\n\ndeny contains why if some why in data.relay.branches.deny\n",
				"branches/a.rego": "package relay.branches\n\n" + allowsAll,
			}, []string{"tags/a.rego:3", "data.relay.branches.deny"}},
		"an unknown folder": {
			files{"tag/a.rego": "package relay.tags\n\n" + allowsAll}, []string{"tag: ", "unknown folder"}},
		"a file outside the folders": {
			files{"a.rego": "package relay.tags\n\n" + allowsAll}, []string{"a.rego: ", "folder"}},
		"a folder in a folder": {
			files{"tags/a.rego": "package relay.tags\n\n" + allowsAll, "tags/more/b.rego": "package relay.tags\n\ndeny contains \"x\"\n"}, []string{"tags/more: "}},
		"no Rego file": {
			files{"README.md": "# Policy\n"}, []string{"holds no .rego file"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Load(write(t, test.policy), []string{"gitleaks"})
			if err == nil {
				t.Fatal("Load accepted it")
			}
			for _, want := range test.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("Load = %v, want it to hold %q", err, want)
				}
			}
		})
	}
}

func TestEveryStillLoadsAndDecides(t *testing.T) {
	p := load(t, files{"branches/a.rego": `package relay.branches

deny contains "small" if {
	every f in input.files { f.size < 10 }
	every f in input.files { f.path != "" }
}

deny contains "keyed" if {
	f := "outer"
	every i, f in input.files {
		x := f.size
		x > i
	}
	f == "outer"
}

deny contains "set" if every a in {input.actor} { a == "worker-1" }

deny contains "object" if every k, v in {"a": input.action} {
	k == "a"
	v == "create"
}

deny contains "comprehension" if count([1 | every n in [input.name] { n == "fix" }]) == 1

deny contains "not" if not count([1 | every n in [input.name] { n == "other" }]) > 0

deny contains "unused" if every _, _ in input.files { true }

deny contains "with" if {
	every f in input.files { f.size == 2 } with input.files as [{"path": "a", "size": 2, "commit": ""}]
}

deny contains "own domain" if {
	files := input.files
	every files in files { files.size == 1 }
}
`})
	checkAnswer(t, p, "branches", map[string]any{"files": []any{file("a")}},
		"comprehension", "keyed", "not", "object", "own domain", "set", "small", "unused", "with")
}

func TestLoadRefusesAMissingDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "policy")
	if _, err := Load(missing, nil); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("Load = %v, want an error naming %s", err, missing)
	}
}

func TestLoadRefusesChecksWhenNoneIsConfigured(t *testing.T) {
	policy := files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if count(input.checks.gitleaks) > 0\n"}
	if _, err := Load(write(t, policy), nil); err == nil || !strings.Contains(err.Error(), "input.checks") {
		t.Errorf("Load = %v, want an error naming input.checks", err)
	}
}

func TestAPolicySeesNothingButItsInput(t *testing.T) {
	for _, call := range []string{
		`http.send({"method": "get", "url": "http://127.0.0.1:1"})`,
		`net.lookup_ip_addr("localhost")`,
		`opa.runtime()`,
		`time.now_ns()`,
		`rand.intn("x", 2)`,
		`uuid.rfc4122("x")`,
	} {
		policy := files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if " + call + "\n"}
		name, _, _ := strings.Cut(call, "(")
		if _, err := Load(write(t, policy), nil); err == nil || !strings.Contains(err.Error(), "undefined function "+name) {
			t.Errorf("Load with %s = %v, want an unknown function", name, err)
		}
	}
}

func TestAFindingReachesThePolicy(t *testing.T) {
	p := load(t, files{"dolt/a.rego": "package relay.dolt\n\ndeny contains found.message if some found in input.checks.gitleaks\n"}, "gitleaks", "licenses")
	found := []relay.Finding{{Rule: "key", Message: "a key"}}
	checkAnswer(t, p, "dolt", map[string]any{"checks": map[string]any{"gitleaks": found, "licenses": []relay.Finding{}}}, "a key")
}

// A rule about a fact that is not there does not apply, so it would refuse nothing.
func TestAMissingFactIsAnError(t *testing.T) {
	p := load(t, files{
		"repos/a.rego": "package relay.repos\n\ndeny contains \"x\" if input.actor == \"x\"\n",
		"tags/a.rego":  "package relay.tags\n\ndeny contains \"x\" if input.name == \"x\"\n",
	}, "gitleaks")
	checked := func(findings any) map[string]any {
		return request(map[string]any{"checks": map[string]any{"gitleaks": findings}})
	}
	but := func(fact string, value any) map[string]any {
		input := checked([]any{})
		input[fact] = value
		return input
	}
	for _, test := range []struct {
		folder string
		input  map[string]any
		want   string
	}{
		{"repos", map[string]any{"repo": "acme/api", "actor": "x"}, "input.operation"},
		{"tags", request(nil), "input.checks"},
		{"tags", request(map[string]any{"checks": map[string]any{}}), "input.checks.gitleaks"},
		{"tags", checked([]any{map[string]any{"rule": "key"}}), "input.checks.gitleaks[0].commit"},
		{"tags", checked(nil), "input.checks.gitleaks"},
		{"tags", checked("none"), "input.checks.gitleaks"},
		{"tags", but("files", []any{map[string]any{"path": "a", "size": 0}}), "input.files[0].commit"},
		{"tags", but("on_github", "yes"), "input.on_github"},
	} {
		if got, err := p.Ask(context.Background(), test.folder, test.input); err == nil || !strings.Contains(err.Error(), test.want+" ") {
			t.Errorf("Ask(%s, %v) = %q, %v; want an error naming %s", test.folder, test.input, got, err, test.want)
		}
	}
}

func TestAnEvaluationErrorIsAnError(t *testing.T) {
	p := load(t, files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if 1 / count(input.files) > 1\n"})
	got, err := p.Ask(context.Background(), "tags", request(nil))
	if err == nil || !strings.Contains(err.Error(), "tags/a.rego:3") {
		t.Errorf("Ask = %q, %v; want an error naming the line", got, err)
	}
}

func TestACancelledQuestionIsAnError(t *testing.T) {
	p := load(t, files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if count([1 | some _ in numbers.range(1, 1000000)]) == 0\n"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := p.Ask(ctx, "tags", request(nil)); err == nil {
		t.Errorf("Ask = %q, want an error", got)
	}
}

func TestTestsAreNotLoaded(t *testing.T) {
	p := load(t, files{
		"tags/a.rego":      "package relay.tags\n\ndeny contains \"x\"\n",
		"tags/a_test.rego": "broken",
	})
	checkAnswer(t, p, "tags", nil, "x")
}
