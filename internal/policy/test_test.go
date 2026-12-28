package policy

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

const noDeletions = "package relay.branches\n\ndeny contains \"no\" if input.action == \"delete\"\n"

func runTests(t *testing.T, policy files, checks ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := Test(context.Background(), write(t, policy), checks, &out)
	return out.String(), err
}

func TestTestReportsEachFolder(t *testing.T) {
	out, err := runTests(t, files{
		"branches/a.rego": noDeletions,
		"branches/a_test.rego": `package relay.branches_test

import data.relay.branches

test_refused if branches.deny == {"no"} with input as {"action": "delete"}

test_allowed if count(branches.deny) == 0 with input as {"action": "create"}
`,
		"lib/a.rego":      "package relay.lib\n\ndouble(n) := n * 2\n",
		"lib/a_test.rego": "package relay.lib_test\n\nimport data.relay.lib\n\ntest_double if lib.double(2) == 4\n",
	})
	if err != nil || !strings.Contains(out, "PASS: 3/3") {
		t.Errorf("Test = %v, wrote %q; want 3 passes", err, out)
	}
}

func TestTestFails(t *testing.T) {
	for name, test := range map[string]struct{ test, want string }{
		"a test that does not hold": {"test_kept if count(branches.deny) == 0 with input as {\"action\": \"delete\"}", "test_kept: FAIL"},
		"an evaluation error":       {"test_kept if 1 / count(branches.deny) > 1 with input as {}", "test_kept: ERROR"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := runTests(t, files{
				"branches/a.rego":      noDeletions,
				"branches/a_test.rego": "package relay.branches_test\n\nimport data.relay.branches\n\n" + test.test + "\n",
			})
			if err == nil || !strings.Contains(out, test.want) || !strings.Contains(out, "branches/a_test.rego:5") {
				t.Errorf("Test = %v, wrote %q; want a failure naming %q and its line", err, out, test.want)
			}
		})
	}
}

func TestTestRefuses(t *testing.T) {
	for name, test := range map[string]struct{ file, want string }{
		"a broken test":                 {"broken", "branches/a_test.rego:1"},
		"an unknown fact":               {"package relay.branches_test\n\ntest_a if input.knd == \"x\"\n", "input.knd"},
		"an unknown field inside every": {"package relay.branches_test\n\ntest_a if every f in input.files { f.szie == 0 }\n", "szie"},
		"a test that joins the policy":  {"package relay.branches\n\ndeny contains \"more\"\n", "relay.branches_test"},
		"a test of a folder's neighbor": {"package relay.tags_test\n\ntest_a if true\n", "relay.branches_test"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runTests(t, files{"branches/a.rego": noDeletions, "branches/a_test.rego": test.file})
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Errorf("Test = %v, want an error holding %q", err, test.want)
			}
		})
	}
}

func TestTestLoadsThePolicyFirst(t *testing.T) {
	if _, err := runTests(t, files{"branches/a.rego": "package relay.branches\n\nallow := 1\n"}); err == nil || !strings.Contains(err.Error(), "deny") {
		t.Errorf("Test = %v, want the error of Load", err)
	}
}

func TestTestSaysThatThereAreNoTests(t *testing.T) {
	out, err := runTests(t, files{"branches/a.rego": noDeletions})
	if err != nil || out != "no tests\n" {
		t.Errorf("Test = %v, wrote %q", err, out)
	}
}

func TestTestShowsWhatAFailingTestPrints(t *testing.T) {
	out, _ := runTests(t, files{
		"branches/a.rego":      noDeletions,
		"branches/a_test.rego": "package relay.branches_test\n\ntest_a if {\n\tprint(\"seen\")\n\tfalse\n}\n",
	})
	if !strings.Contains(out, "seen") {
		t.Errorf("wrote %q, want what the test printed", out)
	}
}

// No folder compiles lib along with itself when lib is all there is.
func TestTestCompilesLibThatNoFolderUses(t *testing.T) {
	for name, c := range map[string]struct{ helper, want string }{
		"an unsafe variable": {"double(n) := m * 2", "lib/a.rego:3"},
		"an unknown name":    {"double(n) := data.relay.lib.nope + n", "data.relay.lib.nope"},
	} {
		_, err := runTests(t, files{"lib/a.rego": "package relay.lib\n\n" + c.helper + "\n"})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Test = %v, want an error holding %q", name, err, c.want)
		}
	}
}

// A misspelled name is undefined, so the test that reads it would pass.
func TestTestRefusesATestThatReadsWhatNoFileDefines(t *testing.T) {
	for name, c := range map[string]struct{ folder, test, want string }{
		"a misspelled rule": {"branches", "import data.relay.branches\n\ntest_a if not branches.denny[\"no\"]", "data.relay.branches.denny"},
		"another folder":    {"branches", "import data.relay.tags\n\ntest_a if not tags.deny[\"no\"]", "data.relay.tags.deny"},
		"in print":          {"branches", "import data.relay.branches\n\ntest_a if print(branches.denny)", "data.relay.branches.denny"},
		"a lib test":        {"lib", "import data.relay.lib\n\ntest_a if not lib.nope\n# end", "data.relay.lib.nope"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runTests(t, files{
				"branches/a.rego":         noDeletions,
				"lib/a.rego":              "package relay.lib\n\ndouble(n) := n * 2\n",
				c.folder + "/a_test.rego": "package relay." + c.folder + "_test\n\n" + c.test + "\n",
			})
			if err == nil || !strings.Contains(err.Error(), c.folder+"/a_test.rego:5") || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Test = %v, want an error naming line 5 and %q", err, c.want)
			}
		})
	}
}

func TestTestAllowsATestsOwnHelpers(t *testing.T) {
	out, err := runTests(t, files{
		"branches/a.rego": noDeletions,
		"branches/a_test.rego": `package relay.branches_test

import data.relay.branches

deletion := {"action": "delete"}

refused(facts) if branches.deny == {"no"} with input as facts

test_refused if refused(deletion)

test_mocked if count(branches.deny) == 0 with branches.deny as set()
`,
	})
	if err != nil || !strings.Contains(out, "PASS: 2/2") {
		t.Errorf("Test = %v, wrote %q; want 2 passes", err, out)
	}
}
