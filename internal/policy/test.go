package policy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/open-policy-agent/opa/v1/tester"
)

// Test loads dir, runs its tests and writes to out which failed. A folder's tests
// see what Ask sees: that folder and lib.
func Test(ctx context.Context, dir string, checks []string, out io.Writer) error {
	if _, err := Load(dir, checks); err != nil {
		return err
	}
	rules, err := parseFolders(dir, isRule)
	if err != nil {
		return err
	}
	tests, err := parseFolders(dir, isTest)
	if err != nil {
		return err
	}
	var results []*tester.Result
	for _, folder := range append(slices.Clone(decisions), libFolder) {
		if len(tests[folder]) == 0 {
			continue
		}
		facts, err := factsOf(folder, checks)
		if err != nil {
			return err
		}
		more, err := runFolder(ctx, facts.loading, join(rules[folder], rules[libFolder], tests[folder]))
		if err != nil {
			return err
		}
		results = append(results, more...)
	}
	return report(results, out)
}

func runFolder(ctx context.Context, loading schema, files modules) ([]*tester.Result, error) {
	// The rules Ask evaluates drop print; a test's keeps it.
	running, err := tester.NewRunner().
		SetCompiler(newCompiler(loading).WithEnablePrintStatements(true)).
		SetModules(files).
		StrictBuiltinErrors(true).
		CapturePrintOutput(true).
		EnableTracing(true).
		RunTests(ctx, nil)
	if err != nil {
		return nil, err
	}
	var results []*tester.Result
	for result := range running {
		results = append(results, result)
	}
	return results, ctx.Err()
}

func report(results []*tester.Result, out io.Writer) error {
	if len(results) == 0 {
		_, err := fmt.Fprintln(out, "no tests")
		return err
	}
	passed := true
	stream := make(chan *tester.Result, len(results))
	for _, result := range results {
		passed = passed && (result.Pass() || result.Skip)
		stream <- result
	}
	close(stream)
	if err := (tester.PrettyReporter{Output: out, FailureLine: true}).Report(stream); err != nil {
		return err
	}
	if !passed {
		return errors.New("a test failed")
	}
	return nil
}
