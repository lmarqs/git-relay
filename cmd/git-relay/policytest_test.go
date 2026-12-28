package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const examplePolicy = "../../examples/policy"

// runPolicyTest returns the exit code and all that was written.
func runPolicyTest(t *testing.T, operands ...string) (int, string) {
	t.Helper()
	written, err := os.Create(filepath.Join(t.TempDir(), "written"))
	if err != nil {
		t.Fatal(err)
	}
	defer written.Close()
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = written, written
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()

	code := run(append([]string{"git-relay", "policy", "test"}, operands...))
	text, err := os.ReadFile(written.Name())
	if err != nil {
		t.Fatal(err)
	}
	return code, string(text)
}

func copyOfExample(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(examplePolicy)); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestPolicyTest(t *testing.T) {
	t.Setenv(configVariable, writeConfig(t, "[relay]\n\troot = /r\n"))
	if code, out := runPolicyTest(t, examplePolicy); code != 0 || !strings.Contains(out, "PASS: ") {
		t.Errorf("exit %d, wrote %q; want the example policy to pass", code, out)
	}
	for rule, failing := range map[string]string{
		"branches/actions.rego":         "test_delete_is_refused",
		"branches/names.rego":           "test_a_target_outside_agents_is_refused_with_an_upstream",
		"branches/protected_files.rego": "test_protected_files_are_refused",
		"branches/file_size.rego":       "test_a_file_over_5_mib_is_refused",
		"branches/merges.rego":          "test_a_merge_of_three_is_refused",
		"dolt/actions.rego":             "test_an_unknown_action_is_refused",
		"dolt/file_size.rego":           "test_a_file_over_100_mib_is_refused",
		"dolt/file_type.rego":           "test_a_symlink_is_refused",
		"dolt/merges.rego":              "test_a_merge_of_three_is_refused",
		"dolt/paths.rego":               "test_other_files_are_refused",
		"dolt/protected_files.rego":     "test_protected_files_are_refused",
	} {
		dir := copyOfExample(t)
		if err := os.Remove(filepath.Join(dir, rule)); err != nil {
			t.Fatal(err)
		}
		if code, out := runPolicyTest(t, dir); code != 1 || !strings.Contains(out, failing+": FAIL") {
			t.Errorf("without %s: exit %d, wrote %q; want exit 1 naming %s", rule, code, out, failing)
		}
	}
}

func TestPolicyTestTestsTheInstalledOne(t *testing.T) {
	dir := copyOfExample(t)
	t.Setenv(configVariable, writeConfig(t, "[relay]\n\tpolicy = "+dir+"\n"))
	if code, out := runPolicyTest(t); code != 0 || !strings.Contains(out, "PASS: ") {
		t.Errorf("exit %d, wrote %q; want a pass", code, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "tags", "more.rego"), []byte("package relay.tags\n\ndeny contains \"x\" if input.knd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out := runPolicyTest(t); code != 1 || !strings.Contains(out, "tags/more.rego:3") {
		t.Errorf("exit %d, wrote %q; want exit 1 naming the line", code, out)
	}
}

func TestPolicyTestNeedsNoConfigurationForADirectory(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "config")
	t.Setenv(configVariable, missing)
	if code, out := runPolicyTest(t, examplePolicy); code != 0 || !strings.Contains(out, missing) {
		t.Errorf("exit %d, wrote %q; want a pass that names the missing configuration", code, out)
	}
	if code, out := runPolicyTest(t); code != 1 || !strings.Contains(out, missing) {
		t.Errorf("without a directory: exit %d, wrote %q; want exit 1", code, out)
	}
	t.Setenv(configVariable, writeConfig(t, "[relay]\n\troots = /r\n"))
	if code, out := runPolicyTest(t, examplePolicy); code != 1 || !strings.Contains(out, "unknown setting") {
		t.Errorf("with a wrong configuration: exit %d, wrote %q; want exit 1", code, out)
	}
}

func TestPolicyTestTakesOneDirectory(t *testing.T) {
	if code, out := runPolicyTest(t, "a", "b"); code != 2 || !strings.Contains(out, "policy test [DIR]") {
		t.Errorf("exit %d, wrote %q; want the usage", code, out)
	}
}

func TestPolicyTestWarnsThatWithoutReposEverythingIsRefused(t *testing.T) {
	t.Setenv(configVariable, writeConfig(t, "[relay]\n\troot = /r\n"))
	const warning = "without repos/ every fetch and push is refused"
	if _, out := runPolicyTest(t, examplePolicy); strings.Contains(out, warning) {
		t.Errorf("wrote %q for a policy that has repos/", out)
	}
	dir := copyOfExample(t)
	remove(t, filepath.Join(dir, "repos"))
	if code, out := runPolicyTest(t, dir); code != 0 || !strings.Contains(out, "PASS: ") || !strings.Contains(out, warning) {
		t.Errorf("exit %d, wrote %q; want a pass and the warning", code, out)
	}
	remove(t, filepath.Join(dir, "branches", "actions.rego"))
	if code, out := runPolicyTest(t, dir); code != 1 || !strings.Contains(out, warning) {
		t.Errorf("exit %d, wrote %q; want exit 1 and the warning", code, out)
	}
}
