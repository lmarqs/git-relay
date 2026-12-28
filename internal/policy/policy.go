// Package policy asks the owner's Rego files whether a request may go on.
package policy

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
)

// Policy is a policy directory, ready to be asked.
type Policy struct {
	deny map[string]rego.PreparedEvalQuery // by folder
}

// Load reads dir. checks are the names configured, which input.checks may use.
func Load(dir string, checks []string) (*Policy, error) {
	folders, err := parseFolders(dir, isRule)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(slices.Collect(maps.Values(folders)), func(m modules) bool { return len(m) > 0 }) {
		return nil, fmt.Errorf("%s: holds no %s file", dir, extension)
	}
	p := &Policy{deny: map[string]rego.PreparedEvalQuery{}}
	for _, folder := range decisions {
		rules, exists := folders[folder]
		if !exists {
			continue
		}
		if err := checkDeny(folder, rules); err != nil {
			return nil, err
		}
		if p.deny[folder], err = prepare(folder, checks, rules, folders[libFolder]); err != nil {
			return nil, err
		}
	}
	return p, nil
}

func prepare(folder string, checks []string, rules, lib modules) (rego.PreparedEvalQuery, error) {
	compiler := newCompiler(folder, checks)
	if compiler.Compile(join(rules, lib)); compiler.Failed() {
		return rego.PreparedEvalQuery{}, compiler.Errors
	}
	return rego.New(
		rego.Query("data.relay."+folder+".deny"),
		rego.Compiler(compiler),
		rego.StrictBuiltinErrors(true),
	).PrepareForEval(context.Background())
}

func newCompiler(folder string, checks []string) *ast.Compiler {
	return ast.NewCompiler().
		WithCapabilities(capabilities()).
		WithSchemas(inputSchema(folder, checks)).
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

// Ask returns the sorted reasons to refuse; none lets the request go on.
func (p *Policy) Ask(ctx context.Context, folder string, input map[string]any) ([]string, error) {
	deny, exists := p.deny[folder]
	if !exists {
		return []string{"no policy for " + folder}, nil
	}
	results, err := deny.Eval(ctx, rego.EvalInput(input))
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
