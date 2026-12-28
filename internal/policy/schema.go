package policy

import "github.com/open-policy-agent/opa/v1/ast"

type schema = map[string]any

var (
	text    = schema{"type": "string"}
	number  = schema{"type": "number"}
	boolean = schema{"type": "boolean"}
)

func object(fields schema) schema {
	return schema{"type": "object", "additionalProperties": false, "properties": fields}
}

func list(item schema) schema { return schema{"type": "array", "items": item} }

func reposFacts() schema {
	return schema{"repo": text, "actor": text, "operation": text, "on_server": boolean}
}

func refFacts(checks []string) schema {
	facts := schema{
		"repo": text, "actor": text,
		"name": text, "target": text, "action": text,
		"on_github": boolean, "default_branch": text,
		"commits": list(object(schema{"id": text, "parents": number, "author": text, "message": text})),
		"files":   list(object(schema{"path": text, "size": number, "commit": text})),
	}
	// OPA lets a policy read any field of an object whose schema lists none.
	if len(checks) > 0 {
		facts["checks"] = object(findingsOf(checks))
	}
	return facts
}

func findingsOf(checks []string) schema {
	findings := list(object(schema{"id": text, "rule": text, "path": text, "commit": text, "message": text}))
	byCheck := schema{}
	for _, check := range checks {
		byCheck[check] = findings
	}
	return byCheck
}

// factsOf describes the input of a folder. lib has none: each folder that uses it
// brings its own.
func factsOf(folder string, checks []string) schema {
	switch folder {
	case libFolder:
		return nil
	case reposFolder:
		return object(reposFacts())
	}
	return object(refFacts(checks))
}

// schemas makes a misspelled fact an error when a folder's files are compiled.
func schemas(facts schema) *ast.SchemaSet {
	if facts == nil {
		return nil
	}
	set := ast.NewSchemaSet()
	set.Put(ast.SchemaRootRef, facts)
	return set
}
