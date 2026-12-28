package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"unicode/utf8"
)

// annotations are the keywords that ask nothing of a value.
var annotations = []string{"description", "examples", "format"}

// shape is a schema, ready to check values. A keyword that is not there is the zero
// value and asks nothing.
type shape struct {
	is         string
	enum       []any
	pattern    *regexp.Regexp
	minLength  int64
	minimum    *int64
	items      *shape
	required   []string
	properties map[string]*shape
	names      *shape
	closed     bool   // no property but those above
	others     *shape // what any other property is
}

var types = []string{"object", "array", "string", "integer", "boolean"}

// compile fails on a keyword that check would not hold values to.
func compile(s schema) (*shape, error) {
	compiled := &shape{}
	for _, keyword := range slices.Sorted(maps.Keys(s)) {
		if err := compiled.add(keyword, s[keyword]); err != nil {
			return nil, fmt.Errorf("%s: %w", keyword, err)
		}
	}
	return compiled, nil
}

func (s *shape) add(keyword string, value any) (err error) {
	switch keyword {
	case "type":
		if s.is, _ = value.(string); !slices.Contains(types, s.is) {
			return fmt.Errorf("unknown type %v", value)
		}
	case "enum":
		s.enum, err = as[[]any](value)
	case "pattern":
		var pattern string
		if pattern, err = as[string](value); err == nil {
			s.pattern, err = regexp.Compile(pattern)
		}
	case "minLength":
		s.minLength, err = integer(value)
	case "minimum":
		var minimum int64
		minimum, err = integer(value)
		s.minimum = &minimum
	case "items":
		s.items, err = compileAny(value)
	case "required":
		s.required, err = texts(value)
	case "properties":
		s.properties, err = compileEach(value)
	case "propertyNames":
		s.names, err = compileAny(value)
	case "additionalProperties":
		if allowed, isBool := value.(bool); isBool {
			s.closed = !allowed
			return nil
		}
		s.others, err = compileAny(value)
	default:
		if !slices.Contains(annotations, keyword) {
			return errors.New("unknown keyword")
		}
	}
	return err
}

func compileAny(value any) (*shape, error) {
	s, err := as[schema](value)
	if err != nil {
		return nil, err
	}
	return compile(s)
}

func compileEach(value any) (map[string]*shape, error) {
	properties, err := as[schema](value)
	if err != nil {
		return nil, err
	}
	compiled := map[string]*shape{}
	for _, name := range slices.Sorted(maps.Keys(properties)) {
		if compiled[name], err = compileAny(properties[name]); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return compiled, nil
}

func texts(value any) ([]string, error) {
	items, err := as[[]any](value)
	if err != nil {
		return nil, err
	}
	var list []string
	for _, item := range items {
		text, err := as[string](item)
		if err != nil {
			return nil, err
		}
		list = append(list, text)
	}
	return list, nil
}

func as[T any](value any) (T, error) {
	typed, ok := value.(T)
	if !ok {
		return typed, fmt.Errorf("is a %T instead of a %T", value, typed)
	}
	return typed, nil
}

func integer(value any) (int64, error) {
	number, err := as[json.Number](value)
	if err != nil {
		return 0, err
	}
	whole, err := number.Int64()
	if err != nil {
		return 0, errors.New("is no 64-bit integer")
	}
	return whole, nil
}

// check makes sure that value, of the kind that util.RoundTrip leaves, fits s. Rego
// skips a rule that reads something missing, so the rule would refuse nothing. An
// error names the place and not the value, which whoever pushes may have written.
func (s *shape) check(value any, at string) error {
	same := func(allowed any) bool { return reflect.DeepEqual(allowed, value) }
	if s.enum != nil && !slices.ContainsFunc(s.enum, same) {
		return fmt.Errorf("%s is none of its values", at)
	}
	switch value := value.(type) {
	case map[string]any:
		return s.checkObject(value, at)
	case []any:
		return s.checkArray(value, at)
	case string:
		return s.checkText(value, at)
	case json.Number:
		return s.checkNumber(value, at)
	case bool:
		return s.checkType("boolean", at)
	}
	return fmt.Errorf("%s is a %T", at, value)
}

func (s *shape) checkType(is, at string) error {
	if s.is != "" && s.is != is {
		return fmt.Errorf("%s is of type %s instead of %s", at, is, s.is)
	}
	return nil
}

func (s *shape) checkObject(object map[string]any, at string) error {
	if err := s.checkType("object", at); err != nil {
		return err
	}
	for _, name := range s.required {
		if _, exists := object[name]; !exists {
			return fmt.Errorf("%s.%s is missing", at, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(object)) {
		inner := at + "." + name
		if s.names != nil {
			if err := s.names.check(name, "the name of "+inner); err != nil {
				return err
			}
		}
		property, listed := s.properties[name]
		if !listed {
			if s.closed {
				return fmt.Errorf("%s is unknown", inner)
			}
			property = s.others
		}
		if property == nil {
			continue
		}
		if err := property.check(object[name], inner); err != nil {
			return err
		}
	}
	return nil
}

func (s *shape) checkArray(array []any, at string) error {
	if err := s.checkType("array", at); err != nil || s.items == nil {
		return err
	}
	for i, item := range array {
		if err := s.items.check(item, fmt.Sprintf("%s[%d]", at, i)); err != nil {
			return err
		}
	}
	return nil
}

func (s *shape) checkText(text, at string) error {
	if err := s.checkType("string", at); err != nil {
		return err
	}
	if int64(utf8.RuneCountInString(text)) < s.minLength {
		return fmt.Errorf("%s is too short", at)
	}
	if s.pattern != nil && !s.pattern.MatchString(text) {
		return fmt.Errorf("%s does not match %s", at, s.pattern)
	}
	return nil
}

func (s *shape) checkNumber(number json.Number, at string) error {
	if err := s.checkType("integer", at); err != nil {
		return err
	}
	whole, err := integer(number)
	if err != nil {
		return fmt.Errorf("%s %w", at, err)
	}
	if s.minimum != nil && whole < *s.minimum {
		return fmt.Errorf("%s is under %d", at, *s.minimum)
	}
	return nil
}
