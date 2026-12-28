package policy

import (
	"context"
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

const objectID = "0123456789012345678901234567890123456789"

// request is an ordinary push of a ref by actor, with change made to it.
func request(actor string, checks []string, change func(*relay.RefInput)) relay.RefInput {
	acme := relay.RepoNamed("acme/api")
	input := relay.RefInput{
		Actor: relay.Named{Name: actor}, Action: "create", Repo: acme,
		Remote: relay.Remote{Host: "github.com", Repo: acme},
		Ref:    relay.Ref{Type: "branch", Name: "fix"}, Target: relay.Named{Name: "agents/fix"},
		DefaultBranch: relay.Named{Name: "main"},
		After:         relay.Tip{ID: objectID, Commit: relay.CommitRef{ID: objectID}},
		Annotations:   []relay.Annotation{}, Commits: []relay.Commit{}, Files: []relay.File{},
		Merge: relay.MergeResult{Status: relay.MergeClean}, Checks: map[string]relay.CheckResult{},
	}
	for _, check := range checks {
		input.Checks[check] = relay.CheckResult{Findings: []relay.CheckFinding{}}
	}
	if change != nil {
		change(&input)
	}
	return input
}

func checkAnswer(t *testing.T, p *Policy, folder string, input relay.RefInput, want ...string) {
	t.Helper()
	got, err := p.Ask(context.Background(), folder, input)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("Ask(%s, %+v) = %q, %v; want %q", folder, input, got, err, want)
	}
}

func file(path string) relay.File {
	return relay.File{Path: path, Source: relay.FromMergePreview, Action: "create", After: relay.FileState{Type: "file", ID: objectID}}
}

func finding(message string) relay.CheckResult {
	return relay.CheckResult{Findings: []relay.CheckFinding{{Rule: relay.CheckRule{ID: "key"}, Message: message}}}
}

func TestFilesOfAFolderAddUp(t *testing.T) {
	p := load(t, files{
		"branches/a.rego": "package relay.branches\n\ndeny contains \"z\" if input.action == \"delete\"\n",
		"branches/b.rego": "package relay.branches\n\ndeny contains \"a\" if input.actor.name == \"worker-1\"\n",
	})
	deletion := func(input *relay.RefInput) { input.Action = "delete" }
	checkAnswer(t, p, "branches", request("worker-1", nil, deletion), "a", "z")
	checkAnswer(t, p, "branches", request("user-1", nil, deletion), "z")
	checkAnswer(t, p, "branches", request("user-1", nil, nil))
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
	checkAnswer(t, p, "branches", request("worker-1", nil, func(input *relay.RefInput) {
		input.Files = []relay.File{file("a/b"), file("b")}
	}), "a/b")
}

func TestAMissingFolderRefuses(t *testing.T) {
	p := load(t, files{"repos/a.rego": "package relay.repos\n\ndeny contains \"x\" if false\n"})
	checkAnswer(t, p, "tags", request("worker-1", nil, nil), "no policy for tags")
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
		checkAnswer(t, p, "tags", request("worker-1", nil, nil), want)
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
			files{"tags/a.rego": "package relay.tags\n\ndeny if input.actor.name == \"x\"\n"}, []string{"tags/a.rego:3", "deny contains"}},
		"a deny that is an object": {
			files{"tags/a.rego": "package relay.tags\n\ndeny.x contains \"x\"\n"}, []string{"tags/a.rego:3", "deny contains"}},
		"an unknown fact": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if input.knd == \"a\"\n"}, []string{"tags/a.rego:3", "input.knd"}},
		"a fact of the other folders": {
			files{"repos/a.rego": "package relay.repos\n\ndeny contains \"x\" if count(input.files) > 1\n"}, []string{"repos/a.rego:3", "input.files"}},
		"a check that is not configured": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if count(input.checks.gitleeks.findings) > 0\n"}, []string{"tags/a.rego:3", "input.checks.gitleeks"}},
		"an unknown field of a finding": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains found.pth if some found in input.checks.gitleaks.findings\n"}, []string{"tags/a.rego:3", "pth"}},
		"an unknown field of a file": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains file.pth if some file in input.files\n"}, []string{"tags/a.rego:3", "pth"}},
		"an unknown function": {
			files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if startwith(input.ref.name, \"v\")\n"}, []string{"tags/a.rego:3", "startwith"}},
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

func TestLoadRefusesAMissingDirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "policy")
	if _, err := Load(missing, nil); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("Load = %v, want an error naming %s", err, missing)
	}
}

func TestLoadRefusesACheckThatIsNotConfigured(t *testing.T) {
	for _, folder := range []string{"branches", "tags", "dolt"} {
		policy := files{folder + "/a.rego": "package relay." + folder +
			"\n\ndeny contains \"x\" if count(input.checks.gitleeks.findings) > 0\n"}
		for _, checks := range [][]string{nil, {"gitleaks"}} {
			_, err := Load(write(t, policy), checks)
			if err == nil || !strings.Contains(err.Error(), folder+"/a.rego:3") || !strings.Contains(err.Error(), "input.checks") {
				t.Errorf("%s with the checks %q: Load = %v, want an error naming the line and input.checks", folder, checks, err)
			}
		}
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
	p := load(t, files{"dolt/a.rego": "package relay.dolt\n\ndeny contains found.message if some found in input.checks.gitleaks.findings\n"}, "gitleaks", "licenses")
	checkAnswer(t, p, "dolt", request("worker-1", []string{"licenses"}, func(input *relay.RefInput) {
		input.Checks["gitleaks"] = finding("a key")
	}), "a key")
}

// A rule about a fact that is not there does not apply, so it would refuse nothing.
func TestAnInputThatDoesNotFitIsAnError(t *testing.T) {
	const allowsAll = "deny contains \"x\" if false\n"
	policy := files{"repos/a.rego": "package relay.repos\n\n" + allowsAll, "tags/a.rego": "package relay.tags\n\n" + allowsAll}
	scanned, unscanned := load(t, policy, "gitleaks"), load(t, policy)
	for _, test := range []struct {
		p      *Policy
		folder string
		input  any
		want   string
	}{
		{scanned, "repos", map[string]any{}, "input.actor is missing"},
		{scanned, "tags", request("x", nil, nil), "input.checks.gitleaks is missing"},
		{scanned, "tags", request("x", []string{"gitleaks", "other"}, nil), "input.checks.other is unknown"},
		{unscanned, "tags", request("x", []string{"other"}, nil), "input.checks.other is unknown"},
		{unscanned, "tags", request("x", nil, func(input *relay.RefInput) { input.Checks = nil }), "input.checks is a <nil>"},
	} {
		got, err := test.p.Ask(context.Background(), test.folder, test.input)
		if err == nil || !strings.HasSuffix(err.Error(), test.folder+": "+test.want) {
			t.Errorf("Ask(%s, %+v) = %q, %v; want the error %q", test.folder, test.input, got, err, test.want)
		}
	}
}

func TestAnEvaluationErrorIsAnError(t *testing.T) {
	p := load(t, files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if 1 / count(input.files) > 1\n"})
	got, err := p.Ask(context.Background(), "tags", request("worker-1", nil, nil))
	if err == nil || !strings.Contains(err.Error(), "tags/a.rego:3") {
		t.Errorf("Ask = %q, %v; want an error naming the line", got, err)
	}
}

func TestACancelledQuestionIsAnError(t *testing.T) {
	p := load(t, files{"tags/a.rego": "package relay.tags\n\ndeny contains \"x\" if count([1 | some _ in numbers.range(1, 1000000)]) == 0\n"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got, err := p.Ask(ctx, "tags", request("worker-1", nil, nil)); err == nil {
		t.Errorf("Ask = %q, want an error", got)
	}
}

func TestTestsAreNotLoaded(t *testing.T) {
	p := load(t, files{
		"tags/a.rego":      "package relay.tags\n\ndeny contains \"x\"\n",
		"tags/a_test.rego": "broken",
	})
	checkAnswer(t, p, "tags", request("worker-1", nil, nil), "x")
}
