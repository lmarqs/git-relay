package policy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/tester"
)

// Test loads dir, runs its tests and writes to out which failed. A folder's tests
// see what Ask sees: that folder and lib. Like the rules, they may read only what
// a file defines: what none does is undefined, and "not" of it holds.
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
		more, err := runFolder(ctx, factsOf(folder, checks), join(rules[folder], rules[libFolder], tests[folder]))
		if err != nil {
			return err
		}
		results = append(results, more...)
	}
	return report(results, out)
}

func runFolder(ctx context.Context, facts schema, files modules) ([]*tester.Result, error) {
	// The runner does not look at what the references name.
	if _, err := compile(testCompiler, facts, files); err != nil {
		return nil, err
	}
	running, err := tester.NewRunner().
		SetCompiler(testCompiler(facts)).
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

// testCompiler keeps print, which the rules Ask evaluates drop.
func testCompiler(facts schema) *ast.Compiler {
	return newCompiler(facts).WithEnablePrintStatements(true)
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
