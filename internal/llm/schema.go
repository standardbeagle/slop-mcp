package llm

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/standardbeagle/slop-mcp/internal/jsonnum"
	"github.com/standardbeagle/slop/pkg/slop"
)

// Shape is a schema an answer has to follow.
type Shape struct {
	schema *slop.Schema
	text   string
}

// NewShape checks a schema as SLOP read it. A property whose name ends with "?"
// may be missing in the answer.
func NewShape(schema *slop.Schema) (*Shape, error) {
	clean, err := cleanSchema(schema, "schema")
	if err != nil {
		return nil, err
	}
	text, err := json.Marshal(clean)
	if err != nil {
		return nil, err
	}
	return &Shape{schema: clean, text: string(text)}, nil
}

func cleanSchema(s *slop.Schema, path string) (*slop.Schema, error) {
	if s == nil {
		return nil, fmt.Errorf("%s is missing", path)
	}
	clean := *s
	switch s.Type {
	case "string", "integer", "number", "boolean":
	case "array":
		if s.Items != nil {
			items, err := cleanSchema(s.Items, path+"[]")
			if err != nil {
				return nil, err
			}
			clean.Items = items
		}
	case "object":
		clean.Properties = make(map[string]*slop.Schema, len(s.Properties))
		clean.Required = nil
		for key, property := range s.Properties {
			name, optional := strings.CutSuffix(key, "?")
			cleaned, err := cleanSchema(property, path+"."+name)
			if err != nil {
				return nil, err
			}
			clean.Properties[name] = cleaned
			if !optional {
				clean.Required = append(clean.Required, name)
			}
		}
		sort.Strings(clean.Required)
	default:
		return nil, fmt.Errorf("%s: unknown type %q (known: string, int, float, bool, list, map)", path, s.Type)
	}
	return &clean, nil
}

// Instructions tells the model to follow the shape. It is text, as not every
// provider takes a schema of its own.
func (s *Shape) Instructions() string {
	return "Answer with one JSON value that matches this JSON schema, and with nothing else:\n" + s.text
}

// Parse returns the value in an answer, or an error if it has another shape.
func (s *Shape) Parse(answer string) (any, error) {
	value, err := findJSON(answer)
	if err != nil {
		if s.schema.Type != "string" {
			return nil, err
		}
		value = strings.TrimSpace(answer) // a model often leaves out the quotes
	}
	return check(value, s.schema, "the answer")
}

// findJSON reads the JSON value in an answer, also with a code fence or a
// sentence around it.
func findJSON(answer string) (any, error) {
	answer = strings.TrimSpace(answer)
	if value, err := jsonnum.Decode([]byte(answer)); err == nil {
		return value, nil
	}
	for _, brackets := range []string{"{}", "[]"} {
		start, end := strings.IndexByte(answer, brackets[0]), strings.LastIndexByte(answer, brackets[1])
		if other := strings.IndexAny(answer, "{["); start < 0 || start != other || end < start {
			continue
		}
		if value, err := jsonnum.Decode([]byte(answer[start : end+1])); err == nil {
			return value, nil
		}
	}
	return nil, ErrNoJSON
}

// check returns value with whole numbers as integers where the schema has them.
func check(value any, s *slop.Schema, path string) (any, error) {
	wrong := func() (any, error) {
		return nil, fmt.Errorf("%s should be of type %s", path, s.Type)
	}
	switch s.Type {
	case "string":
		text, ok := value.(string)
		if !ok {
			return wrong()
		}
		if len(s.Enum) > 0 && !slices.Contains(s.Enum, text) {
			return nil, fmt.Errorf("%s is %q and should be one of %s", path, text, strings.Join(s.Enum, ", "))
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return wrong()
		}
	case "integer":
		switch n := value.(type) {
		case int64:
		case float64:
			if n != math.Trunc(n) || math.Abs(n) > 1<<53 {
				return wrong()
			}
			return int64(n), nil
		default:
			return wrong()
		}
	case "number":
		switch value.(type) {
		case int64, float64:
		default:
			return wrong()
		}
	case "array":
		list, ok := value.([]any)
		if !ok {
			return wrong()
		}
		if s.Items == nil {
			return list, nil
		}
		for i, item := range list {
			checked, err := check(item, s.Items, fmt.Sprintf("%s[%d]", path, i))
			if err != nil {
				return nil, err
			}
			list[i] = checked
		}
	case "object":
		object, ok := value.(map[string]any)
		if !ok {
			return wrong()
		}
		for _, name := range s.Required {
			if _, ok := object[name]; !ok {
				return nil, fmt.Errorf("%s has no %q", path, name)
			}
		}
		for name, property := range s.Properties {
			item, ok := object[name]
			if !ok {
				continue
			}
			if item == nil && !slices.Contains(s.Required, name) {
				continue
			}
			checked, err := check(item, property, path+"."+name)
			if err != nil {
				return nil, err
			}
			object[name] = checked
		}
	}
	return value, nil
}
