// Package policy asks the owner's Rego files whether a request may go on.
package policy

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/util"
)

// ErrNoRules is the error of a directory in which no policy has been written.
var ErrNoRules = errors.New("holds no " + extension + " file")

// Policy is a policy directory, ready to be asked.
type Policy struct {
	folders map[string]question
}

type question struct {
	shape *shape
	deny  rego.PreparedEvalQuery
}

// Load reads dir. checks are the names configured, which input.checks may use.
func Load(dir string, checks []string) (*Policy, error) {
	folders, err := parseFolders(dir, isRule)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(folders)), func(m modules) bool { return len(m) > 0 }) {
		return nil, fmt.Errorf("%s: %w", dir, ErrNoRules)
	}
	p := &Policy{folders: map[string]question{}}
	for _, folder := range decisions {
		rules, exists := folders[folder]
		if !exists {
			continue
		}
		if err := checkDeny(folder, rules); err != nil {
			return nil, err
		}
		facts, err := factsOf(folder, checks)
		if err != nil {
			return nil, err
		}
		deny, err := prepare(folder, facts.loading, join(rules, folders[libFolder]))
		if err != nil {
			return nil, err
		}
		p.folders[folder] = question{shape: facts.shape, deny: deny}
	}
	return p, nil
}

func prepare(folder string, loading schema, files modules) (rego.PreparedEvalQuery, error) {
	compiler := newCompiler(loading)
	if compiler.Compile(files); compiler.Failed() {
		return rego.PreparedEvalQuery{}, compiler.Errors
	}
	return rego.New(
		rego.Query("data.relay."+folder+".deny"),
		rego.Compiler(compiler),
		rego.StrictBuiltinErrors(true),
	).PrepareForEval(context.Background())
}

func newCompiler(loading schema) *ast.Compiler {
	return ast.NewCompiler().
		WithCapabilities(capabilities()).
		WithSchemas(schemas(loading)).
		WithUseTypeCheckAnnotations(true).
		WithStrict(true)
}

func join(sets ...modules) modules {
	all := modules{}
	for _, set := range sets {
		maps.Copy(all, set)
	}
	return all
}

// capabilities leaves a policy nothing to go by but its input: no network, clock,
// environment or chance.
func capabilities() *ast.Capabilities {
	c := ast.CapabilitiesForThisVersion()
	c.Builtins = slices.DeleteFunc(c.Builtins, func(b *ast.Builtin) bool { return b.Nondeterministic })
	c.AllowNet = []string{}
	return c
}

// Decides reports whether the policy has the folder.
func (p *Policy) Decides(folder string) bool {
	_, exists := p.folders[folder]
	return exists
}

// Ask returns the sorted reasons to refuse; none lets the request go on. input is
// anything whose JSON fits what openapi.yaml defines for the folder.
func (p *Policy) Ask(ctx context.Context, folder string, input any) ([]string, error) {
	q, exists := p.folders[folder]
	if !exists {
		return []string{"no policy for " + folder}, nil
	}
	facts, err := q.read(input)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", folder, err)
	}
	results, err := q.deny.Eval(ctx, rego.EvalParsedInput(facts))
	if err != nil {
		return nil, err
	}
	if len(results) != 1 {
		return nil, fmt.Errorf("%s: deny has no value", folder)
	}
	members, isSet := results[0].Expressions[0].Value.([]any)
	if !isSet {
		return nil, fmt.Errorf("%s: deny is not a set", folder)
	}
	return reasonsOf(members)
}

func (q question) read(input any) (ast.Value, error) {
	if err := util.RoundTrip(&input); err != nil {
		return nil, err
	}
	if err := q.shape.check(input, "input"); err != nil {
		return nil, err
	}
	return ast.InterfaceToValue(input)
}

func reasonsOf(members []any) ([]string, error) {
	var reasons []string
	for _, member := range members {
		reason, err := reasonOf(member)
		if err != nil {
			return nil, err
		}
		reasons = append(reasons, reason)
	}
	slices.Sort(reasons)
	return slices.Compact(reasons), nil
}

func reasonOf(member any) (string, error) {
	if message, isText := member.(string); isText {
		return cmp.Or(strings.TrimSpace(message), "refused by the policy"), nil
	}
	encoded, err := json.Marshal(member)
	return string(encoded), err
}
