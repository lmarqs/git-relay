package policy

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
)

// checkFacts makes sure that value holds everything s names. Rego skips a rule that
// reads something missing, so the rule would refuse nothing.
func checkFacts(s schema, value any, name string) error {
	switch s["type"] {
	case "object":
		return checkFields(s["properties"].(schema), value, name)
	case "array":
		return checkItems(s["items"].(schema), value, name)
	case "string":
		return checkType[string](value, name)
	case "number":
		return checkType[json.Number](value, name)
	case "boolean":
		return checkType[bool](value, name)
	}
	return fmt.Errorf("%s has no known type", name)
}

func checkFields(fields schema, value any, name string) error {
	if err := checkType[map[string]any](value, name); err != nil {
		return err
	}
	object := value.(map[string]any)
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		at := name + "." + field
		found, exists := object[field]
		if !exists {
			return fmt.Errorf("%s is missing", at)
		}
		if err := checkFacts(fields[field].(schema), found, at); err != nil {
			return err
		}
	}
	return nil
}

func checkItems(item schema, value any, name string) error {
	if err := checkType[[]any](value, name); err != nil {
		return err
	}
	for i, found := range value.([]any) {
		if err := checkFacts(item, found, fmt.Sprintf("%s[%d]", name, i)); err != nil {
			return err
		}
	}
	return nil
}

func checkType[T any](value any, name string) error {
	if _, ok := value.(T); !ok {
		return fmt.Errorf("%s is a %T instead of a %T", name, value, *new(T))
	}
	return nil
}
