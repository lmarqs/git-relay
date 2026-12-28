package policy

import (
	_ "embed"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/util"
)

// openAPI defines every fact.
//
//go:embed openapi.yaml
var openAPI []byte

type schema = map[string]any

const refPrefix = "#/components/schemas/"

// facts describes the input of a folder.
type facts struct {
	shape   *shape // what an input has to fit
	loading schema // what OPA checks the folder's files against
}

// factsOf returns the facts of a folder on a server with checks configured. lib has
// none: each folder that uses it brings its own.
func factsOf(folder string, checks []string) (facts, error) {
	name := "RefInput"
	switch folder {
	case libFolder:
		return facts{}, nil
	case reposFolder:
		name = "RepoInput"
	}
	input, err := definition(openAPI, name)
	if err != nil {
		return facts{}, fmt.Errorf("openapi.yaml: %w", err)
	}
	loading := input
	if folder != reposFolder {
		loading = nameChecks(input, checks)
	}
	shape, err := compile(input)
	if err != nil {
		return facts{}, fmt.Errorf("openapi.yaml: %s: %w", name, err)
	}
	return facts{shape: shape, loading: loading}, nil
}

// nameChecks makes input.checks hold exactly checks, and returns the schema to load
// a policy with. That one has no checks when there are none: OPA lets a policy read
// any field of an object whose schema lists none.
func nameChecks(input schema, checks []string) (loading schema) {
	properties := input["properties"].(schema)
	unnamed := properties["checks"].(schema)
	named, required := schema{}, []any{}
	for _, check := range checks {
		named[check] = unnamed["additionalProperties"]
		required = append(required, check)
	}
	exact := maps.Clone(unnamed)
	exact["properties"], exact["required"], exact["additionalProperties"] = named, required, false
	properties["checks"] = exact
	if len(checks) > 0 {
		return input
	}
	loading = maps.Clone(input)
	loading["properties"] = maps.Clone(properties)
	delete(loading["properties"].(schema), "checks")
	loading["required"] = slices.DeleteFunc(slices.Clone(input["required"].([]any)), func(name any) bool { return name == "checks" })
	return loading
}

// definition returns the schema name of document with every $ref replaced by what
// it leads to.
func definition(document []byte, name string) (schema, error) {
	var parsed struct {
		Components struct {
			Schemas map[string]schema `json:"schemas"`
		} `json:"components"`
	}
	if err := util.Unmarshal(document, &parsed); err != nil {
		return nil, err
	}
	return definitions(parsed.Components.Schemas).inline(schema{"$ref": refPrefix + name}, nil)
}

type definitions map[string]schema

// inline copies s. within are the names it is reached through.
func (d definitions) inline(s schema, within []string) (schema, error) {
	if ref, isRef := s["$ref"]; isRef {
		for keyword := range s {
			if keyword != "$ref" && !slices.Contains(annotations, keyword) {
				return nil, fmt.Errorf("%s stands beside $ref, where it would be skipped", keyword)
			}
		}
		text, _ := ref.(string)
		name, local := strings.CutPrefix(text, refPrefix)
		target, exists := d[name]
		if !local || !exists {
			return nil, fmt.Errorf("$ref leads nowhere: %v", ref)
		}
		if slices.Contains(within, name) {
			return nil, fmt.Errorf("%s holds itself", name)
		}
		return d.inline(target, append(slices.Clone(within), name))
	}
	copied := maps.Clone(s)
	for _, keyword := range []string{"items", "additionalProperties", "propertyNames"} {
		if inner, isSchema := s[keyword].(schema); isSchema {
			inlined, err := d.inline(inner, within)
			if err != nil {
				return nil, err
			}
			copied[keyword] = inlined
		}
	}
	if properties, exist := s["properties"].(schema); exist {
		inlined := schema{}
		for name, property := range properties {
			inner, isSchema := property.(schema)
			if !isSchema {
				return nil, fmt.Errorf("the property %s is no schema", name)
			}
			var err error
			if inlined[name], err = d.inline(inner, within); err != nil {
				return nil, err
			}
		}
		copied["properties"] = inlined
	}
	return copied, nil
}

// schemas makes a misspelled fact an error when a folder's files are compiled.
func schemas(loading schema) *ast.SchemaSet {
	if loading == nil {
		return nil
	}
	set := ast.NewSchemaSet()
	set.Put(ast.SchemaRootRef, loading)
	return set
}
