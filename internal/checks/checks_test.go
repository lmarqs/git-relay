package checks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/lmarqs/git-relay/internal/relay"
	"github.com/lmarqs/git-relay/internal/relaytest"
)

const (
	clean = `echo '{"findings": []}'; `
	// Nothing here takes this long but a check that is waited for in vain.
	tooLong = 30 * time.Second
)

func check(command string) Check {
	return Check{Name: "sample", Command: command, Timeout: time.Minute}
}

func printing(output string) Check {
	return check("cat <<'END'\n" + output + "\nEND")
}

func wantRefusal(t *testing.T, findings []relay.Finding, err error, want string) {
	t.Helper()
	if err == nil || !strings.HasPrefix(err.Error(), `check "sample": `) || !strings.Contains(err.Error(), want) {
		t.Errorf("error = %v, want one of check \"sample\" with %q", err, want)
	}
	if findings != nil {
		t.Errorf("findings = %+v, want none beside an error", findings)
	}
}

func TestRunReturnsTheFindings(t *testing.T) {
	for output, want := range map[string][]relay.Finding{
		`{"findings": []}`: {},
		`{"findings": [
			{"id": "i", "rule": "r", "path": "p", "commit": "0123456789012345678901234567890123456789", "message": "m"},
			{"rule": "r2", "message": "m2"}
		]}`: {{ID: "i", Rule: "r", Path: "p", Commit: "0123456789012345678901234567890123456789", Message: "m"}, {Rule: "r2", Message: "m2"}},
	} {
		got, err := Run(t.Context(), printing(output), t.TempDir(), nil)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %#v, %v; want %#v", output, got, err, want)
		}
	}
}

func TestRunRefusesOtherOutput(t *testing.T) {
	for output, want := range map[string]string{
		``:                                     "EOF",
		`no secrets found`:                     "invalid character",
		`[]`:                                   "array",
		`null`:                                 "null",
		`{}`:                                   `no "findings"`,
		`{"finding": []}`:                      `"finding"`,
		`{"Findings": []}`:                     `"Findings"`,
		`{"findings": null}`:                   "null",
		`{"findings": {}}`:                     "object",
		`{"findings": []} {"findings": []}`:    "after top-level value",
		`{"findings": [], "findings": []}`:     "duplicate",
		`{"findings": [], "version": 1}`:       `"version"`,
		`{"findings": [null]}`:                 "null",
		`{"findings": ["leak"]}`:               "string",
		`{"findings": [{"rule": "r"}]}`:        `no "message"`,
		`{"findings": [{"message": "m"}]}`:     `no "rule"`,
		finding(`"rule": "r", "message": ""`):  `no "message"`,
		finding(`"rule": "", "message": "m"`):  `no "rule"`,
		complete(`"line": "3"`):                `"line"`,
		complete(`"Path": "p"`):                `"Path"`,
		complete(`"path": "p", "path": "q"`):   "duplicate",
		complete(`"path": null`):               "null",
		complete(`"commit": 3`):                "number",
		complete(`"commit": "9f2c"`):           `a "commit" that is not a full object ID`,
		complete(`"commit": "HEAD"`):           `a "commit" that is not a full object ID`,
		complete(`"path": "` + "\xff" + `"`):   "UTF-8",
		complete(`"path": "p"`) + "\ntrailing": "after top-level value",
	} {
		findings, err := Run(t.Context(), printing(output), t.TempDir(), nil)
		t.Run(output, func(t *testing.T) { wantRefusal(t, findings, err, want) })
	}
}

func finding(fields string) string { return `{"findings": [{` + fields + `}]}` }

func complete(more string) string { return finding(`"rule": "r", "message": "m", ` + more) }

func TestRunRefusesAFailedCheck(t *testing.T) {
	for name, test := range map[string]struct {
		check Check
		want  string
	}{
		"missing program":       {check("/missing/program"), "exit status 127: "},
		"exit after a result":   {check(clean + "echo broken >&2; exit 2"), "exit status 2: broken"},
		"ended by a signal":     {check(clean + "kill -TERM $$"), "signal: terminated"},
		"complaint, bad output": {check("echo broken >&2; echo '{}'"), `no "findings": broken`},
		"time limit":            {Check{Name: "sample", Command: "sleep 60", Timeout: 100 * time.Millisecond}, "did not finish in 100ms"},
		"no time limit":         {Check{Name: "sample", Command: clean}, "did not finish in 0s"},
	} {
		t.Run(name, func(t *testing.T) {
			findings, err := Run(t.Context(), test.check, t.TempDir(), nil)
			wantRefusal(t, findings, err, test.want)
		})
	}
}

func TestRunStopsACheckThatPrintsTooMuch(t *testing.T) {
	for name, command := range map[string]string{
		"valid JSON":         `printf '{"findings": []'; head -c 2097152 /dev/zero | tr '\0' ' '; echo '}'`,
		"then waits":         `head -c 2097152 /dev/zero; sleep 60`,
		"never stops":        `trap '' PIPE; line=$(printf '%01000d' 0); while :; do echo "$line" 2>/dev/null; done`,
		"a child that waits": `(trap '' PIPE; head -c 2097152 /dev/zero; sleep 60) & wait`,
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			findings, err := Run(t.Context(), check(command), t.TempDir(), nil)
			wantRefusal(t, findings, err, "wrote over 1 MiB")
			if took := time.Since(start); took > tooLong {
				t.Errorf("returned after %v", took)
			}
		})
	}
}

func TestRunShowsTheEndOfStderr(t *testing.T) {
	_, err := Run(t.Context(), check(`printf 'line %d\n' 1 2 3 4 5 6 7 >&2; exit 1`), t.TempDir(), nil)
	if want := "check \"sample\": exit status 1: line 3\nline 4\nline 5\nline 6\nline 7"; err == nil || err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

func TestRunKeepsErrorsShortAndPlain(t *testing.T) {
	for name, command := range map[string]string{
		"stderr":        `head -c 3000000 /dev/zero | tr '\0' x >&2; printf '\033[31mred\007\302\233\342\200\256\377\r\n' >&2; exit 1`,
		"unknown field": `printf '{"'; head -c 500000 /dev/zero | tr '\0' x; printf 'red": 1}'`,
	} {
		_, err := Run(t.Context(), check(command), t.TempDir(), nil)
		if err == nil || !strings.Contains(err.Error(), "red") {
			t.Fatalf("%s: error = %v, want the end of what went wrong", name, err)
		}
		if size := len(err.Error()); size > 8192 {
			t.Errorf("%s: the error has %d bytes", name, size)
		}
		if at := strings.IndexFunc(err.Error(), func(r rune) bool { return !unicode.IsPrint(r) }); at >= 0 {
			t.Errorf("%s: the error holds %q", name, err.Error()[at:])
		}
	}
}

func TestRunKillsWhatItStarted(t *testing.T) {
	const quiet = `sleep 60 >/dev/null 2>&1 & echo $! > "$PID_FILE"; `
	const holdsOutput = `sleep 60 & echo $! > "$PID_FILE"; `
	for name, test := range map[string]struct{ command, want string }{
		"after success":           {quiet + clean, ""},
		"after a failure":         {quiet + "exit 1", "exit status 1"},
		"holding a good result":   {holdsOutput + clean, "left a program running"},
		"holding a failed result": {holdsOutput + "exit 1", "exit status 1"},
	} {
		t.Run(name, func(t *testing.T) {
			pid := filepath.Join(t.TempDir(), "pid")
			start := time.Now()
			findings, err := Run(t.Context(), check(test.command), t.TempDir(), []string{"PID_FILE=" + pid})
			if took := time.Since(start); took > tooLong {
				t.Errorf("returned after %v", took)
			}
			relaytest.WantGone(t, pid)
			if test.want != "" {
				wantRefusal(t, findings, err, test.want)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
}

// The shell has exited, so nothing but the limit itself stops what it left.
func TestRunRefusesAResultThatArrivesAfterTheTimeLimit(t *testing.T) {
	arrived := filepath.Join(t.TempDir(), "arrived")
	late := Check{
		Name: "sample", Timeout: 500 * time.Millisecond,
		Command: `(sleep 1; : > "$ARRIVED"; ` + clean + `) & exit 0`,
	}

	findings, err := Run(t.Context(), late, t.TempDir(), []string{"ARRIVED=" + arrived})

	wantRefusal(t, findings, err, "did not finish in 500ms")
	if _, err := os.Stat(arrived); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the program went on past the time limit: %v", err)
	}
}

func TestRunCancelled(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		<-relaytest.Appears(t, pid)
		cancel()
	}()
	command := `sleep 60 & echo $! > "$PID_FILE.new"; mv "$PID_FILE.new" "$PID_FILE"; wait`

	findings, err := Run(ctx, check(command), t.TempDir(), []string{"PID_FILE=" + pid})

	wantRefusal(t, findings, err, "canceled")
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	relaytest.WantGone(t, pid)
}

func TestRunEnvironment(t *testing.T) {
	for name, value := range map[string]string{
		"GIT_DIR": ".", "GIT_WORK_TREE": "inherited", "GIT_NO_REPLACE_OBJECTS": "0",
		"GIT_OBJECT_DIRECTORY": "inherited", "GIT_QUARANTINE_PATH": "inherited", "GIT_RELAY_REPO": "inherited",
	} {
		t.Setenv(name, value)
	}
	repo, seen := t.TempDir(), t.TempDir()
	t.Chdir(filepath.Dir(repo))

	command := `env > "$SEEN/env"; pwd -P > "$SEEN/cwd"; ` + clean
	env := []string{"SEEN=" + seen, "GIT_RELAY_REPO=o/r"}
	if _, err := Run(t.Context(), check(command), filepath.Base(repo), env); err != nil {
		t.Fatal(err)
	}

	variables := lines(t, filepath.Join(seen, "env"))
	directory, found := variableIn(variables, "GIT_DIR")
	if !found || !filepath.IsAbs(directory) || !sameFile(t, directory, repo) {
		t.Errorf("GIT_DIR = %q, want the absolute path of %s", directory, repo)
	}
	for _, want := range []string{
		"GIT_NO_REPLACE_OBJECTS=1", "GIT_OBJECT_DIRECTORY=inherited", "GIT_QUARANTINE_PATH=inherited", "GIT_RELAY_REPO=o/r",
	} {
		if !slices.Contains(variables, want) {
			t.Errorf("the check did not get %q", want)
		}
	}
	if _, found := variableIn(variables, "GIT_WORK_TREE"); found {
		t.Error("the check got GIT_WORK_TREE")
	}
	if cwd := lines(t, filepath.Join(seen, "cwd"))[0]; !sameFile(t, cwd, repo) {
		t.Errorf("the check ran in %s, want %s", cwd, repo)
	}
}

func lines(t *testing.T, file string) []string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(content), "\n"), "\n")
}

func variableIn(variables []string, name string) (string, bool) {
	for _, variable := range variables {
		if value, found := strings.CutPrefix(variable, name+"="); found {
			return value, true
		}
	}
	return "", false
}

func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	infoA, err := os.Stat(a)
	if err != nil {
		t.Fatal(err)
	}
	infoB, err := os.Stat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(infoA, infoB)
}

func TestRunSeesTheNewCommits(t *testing.T) {
	relaytest.Isolate(t)
	repo := relaytest.NewBare(t, filepath.Join(t.TempDir(), "repo.git"))
	work := relaytest.NewWork(t)
	commit := work.Commit(t, "new", map[string]string{"a.txt": "a"})
	command := check(fmt.Sprintf("git cat-file -e %s && %s", commit, clean))

	if _, err := Run(t.Context(), command, repo, nil); err == nil {
		t.Fatal("the repository has the commit outside quarantine")
	}
	quarantine(t, repo, work)
	if _, err := Run(t.Context(), command, repo, nil); err != nil {
		t.Error(err)
	}
}

// quarantine sets what a pre-receive hook gets, with the objects of work as the
// ones pushed.
func quarantine(t *testing.T, repo string, work *relaytest.Work) {
	t.Helper()
	t.Setenv("GIT_DIR", ".")
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(work.Dir, ".git", "objects"))
	t.Setenv("GIT_ALTERNATE_OBJECT_DIRECTORIES", filepath.Join(repo, "objects"))
}

// A range that does not fit must refuse the push, never reach the check cut short.
func TestRunFailsWhenTheRevisionsDoNotFitTheEnvironment(t *testing.T) {
	revisions := "GIT_RELAY_REVISIONS=" + strings.Repeat("0123456789012345678901234567890123456789 ", 1<<16)

	found, err := Run(t.Context(), check(`echo '{"findings":[]}'`), t.TempDir(), []string{revisions})

	if err == nil {
		t.Errorf("Run = %+v, want an error", found)
	}
}
