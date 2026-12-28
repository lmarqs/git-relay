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
	facts schema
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
		facts := factsOf(folder, checks)
		deny, err := prepare(folder, facts, join(rules, folders[libFolder]))
		if err != nil {
			return nil, err
		}
		p.folders[folder] = question{facts: facts, deny: deny}
	}
	// Otherwise lib is compiled with each folder that uses it.
	if len(p.folders) == 0 {
		if _, err := compile(newCompiler, nil, folders[libFolder]); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func compile(newOne func(schema) *ast.Compiler, facts schema, files modules) (*ast.Compiler, error) {
	compiler := newOne(facts)
	if compiler.Compile(files); compiler.Failed() {
		return nil, compiler.Errors
	}
	if err := checkEvery(newOne(facts), files); err != nil {
		return nil, err
	}
	return compiler, checkReferences(compiler)
}

func prepare(folder string, facts schema, files modules) (rego.PreparedEvalQuery, error) {
	compiler, err := compile(newCompiler, facts, files)
	if err != nil {
		return rego.PreparedEvalQuery{}, err
	}
	return rego.New(
		rego.Query("data.relay."+folder+".deny"),
		rego.Compiler(compiler),
		rego.StrictBuiltinErrors(true),
	).PrepareForEval(context.Background())
}

func newCompiler(facts schema) *ast.Compiler {
	return ast.NewCompiler().
		WithCapabilities(capabilities()).
		WithSchemas(schemas(facts)).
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

// Ask returns the sorted reasons to refuse; none lets the request go on. input must
// hold every fact of the folder, and what each configured check found.
func (p *Policy) Ask(ctx context.Context, folder string, input map[string]any) ([]string, error) {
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

func (q question) read(input map[string]any) (ast.Value, error) {
	var facts any = input
	if err := util.RoundTrip(&facts); err != nil {
		return nil, err
	}
	if err := checkFacts(q.facts, facts, "input"); err != nil {
		return nil, err
	}
	return ast.InterfaceToValue(facts)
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
