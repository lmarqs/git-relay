package policy

import (
	"strings"
	"testing"

	"github.com/open-policy-agent/opa/v1/util"
)

// document holds one schema, Input, beside the definitions of others.
func document(input string) []byte {
	return []byte("components:\n  schemas:\n    Id: {type: string, pattern: \"^[0-9a-f]+$\"}\n" +
		"    Loop: {type: array, items: {$ref: \"#/components/schemas/Loop\"}}\n    Input: " + input + "\n")
}

func compileInput(input string) (*shape, error) {
	s, err := definition(document(input), "Input")
	if err != nil {
		return nil, err
	}
	return compile(s)
}

// checkValue checks JSON as Ask checks an input.
func checkValue(t *testing.T, s *shape, value string) string {
	t.Helper()
	var parsed any
	if err := util.UnmarshalJSON([]byte(value), &parsed); err != nil {
		t.Fatal(err)
	}
	if err := s.check(parsed, "input"); err != nil {
		return err.Error()
	}
	return ""
}

func TestEachKeywordRefusesWhatDoesNotFit(t *testing.T) {
	for _, c := range []struct{ input, fits, value, want string }{
		{`{type: object}`, `{"a": 1}`, `[]`, "input is of type array instead of object"},
		{`{type: array}`, `[1]`, `{}`, "input is of type object instead of array"},
		{`{type: string}`, `""`, `1`, "input is of type integer instead of string"},
		{`{type: boolean}`, `false`, `"false"`, "input is of type string instead of boolean"},
		{`{type: integer}`, `9223372036854775807`, `true`, "input is of type boolean instead of integer"},
		{`{type: integer}`, `0`, `1.5`, "input is no 64-bit integer"},
		{`{type: string}`, `"a"`, `null`, "input is a <nil>"},
		{`{type: integer, minimum: 0}`, `0`, `-1`, "input is under 0"},
		{`{type: string, minLength: 2}`, `"éé"`, `"é"`, "input is too short"},
		{`{type: string, enum: [a, ""]}`, `""`, `"b"`, "input is none of its values"},
		{`{type: string, pattern: "^a"}`, `"ab"`, `"ba"`, "input does not match ^a"},
		{`{type: object, required: [a]}`, `{"a": 1}`, `{"b": 1}`, "input.a is missing"},
		{`{type: object, properties: {a: {type: string}}}`, `{"b": 1}`, `{"a": 1}`, "input.a is of type integer instead of string"},
		{`{type: object, additionalProperties: false, properties: {a: {}}}`, `{"a": 1}`, `{"b": 1}`, "input.b is unknown"},
		{`{type: object, additionalProperties: {type: string}, properties: {a: {}}}`, `{"a": 1, "b": "c"}`, `{"b": 1}`,
			"input.b is of type integer instead of string"},
		{`{type: object, propertyNames: {pattern: "^a$"}}`, `{"a": 1}`, `{"b": 1}`, "the name of input.b does not match ^a$"},
		{`{type: array, items: {type: string}}`, `["a"]`, `["a", 1]`, "input[1] is of type integer instead of string"},
		{`{type: array, items: {description: An id., $ref: "#/components/schemas/Id"}}`, `["1f"]`, `["g"]`,
			"input[0] does not match ^[0-9a-f]+$"},
	} {
		s, err := compileInput(c.input)
		if err != nil {
			t.Errorf("%s: %v", c.input, err)
			continue
		}
		if got := checkValue(t, s, c.fits); got != "" {
			t.Errorf("%s refuses %s: %s", c.input, c.fits, got)
		}
		if got := checkValue(t, s, c.value); got != c.want {
			t.Errorf("%s says %q of %s, want %q", c.input, got, c.value, c.want)
		}
	}
}

func TestASchemaThatCannotBeCheckedIsAnError(t *testing.T) {
	for input, want := range map[string]string{
		`{maxLength: 1}`: "maxLength: unknown keyword",
		`{type: array, items: {uniqueItems: true}}`:              "uniqueItems: unknown keyword",
		`{properties: {a: {oneOf: []}}}`:                         "a: oneOf: unknown keyword",
		`{additionalProperties: {const: 1}}`:                     "const: unknown keyword",
		`{propertyNames: {maxLength: 1}}`:                        "maxLength: unknown keyword",
		`{$ref: "#/components/schemas/Id", minLength: 1}`:        "minLength stands beside $ref",
		`{$ref: "#/components/schemas/None"}`:                    "leads nowhere",
		`{$ref: "other.yaml#/Id"}`:                               "leads nowhere",
		`{properties: {a: {$ref: "#/components/schemas/Loop"}}}`: "Loop holds itself",
		`{type: number}`:                                         "unknown type number",
		`{type: [string, "null"]}`:                               "unknown type",
		`{pattern: "("}`:                                         "pattern: ",
		`{minimum: 0.5}`:                                         "minimum: is no 64-bit integer",
		`{required: a}`:                                          "required: ",
		`{properties: {a: true}}`:                                "a is no schema",
	} {
		if _, err := compileInput(input); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want an error holding %q", input, err, want)
		}
	}
}
