package registry

import (
	"encoding/json"
	"sort"
	"strings"
)

// Signature renders an input schema as the argument list of a call, such as
// `(limit: int, status?: ["open"|"closed"], text?: string)`: required arguments in
// the order the schema gives them, then the optional ones by name, marked with ?.
// It is what a model needs to write the call, at a fraction of the schema's size.
func Signature(schema map[string]any) string {
	props, _ := schema["properties"].(map[string]any)
	required := requiredNames(schema)

	args := make([]string, 0, len(props))
	seen := make(map[string]bool, len(required))
	for _, name := range required {
		if seen[name] {
			continue
		}
		seen[name] = true
		args = append(args, name+": "+signatureType(props[name]))
	}
	optional := make([]string, 0, len(props))
	for name := range props {
		if !seen[name] {
			optional = append(optional, name)
		}
	}
	sort.Strings(optional)
	for _, name := range optional {
		args = append(args, name+"?: "+signatureType(props[name]))
	}
	return "(" + strings.Join(args, ", ") + ")"
}

// requiredNames reads a schema's required list: []any when it was decoded from
// JSON, []string when a CLI tool built it.
func requiredNames(schema map[string]any) []string {
	switch list := schema["required"].(type) {
	case []string:
		return list
	case []any:
		names := make([]string, 0, len(list))
		for _, item := range list {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
		return names
	}
	return nil
}

// signatureType names the type of one property: its allowed values if it lists
// them, the field names of an object that declares them, else the schema's type.
func signatureType(property any) string {
	prop, _ := property.(map[string]any)
	if values := allowedValues(prop); len(values) > 0 {
		texts := make([]string, 0, len(values))
		for _, value := range values {
			if text, err := json.Marshal(value); err == nil {
				texts = append(texts, string(text))
			}
		}
		return strings.Join(texts, "|")
	}
	switch kind, _ := prop["type"].(string); kind {
	case "integer":
		return "int"
	case "boolean":
		return "bool"
	case "array":
		return "[" + signatureType(prop["items"]) + "]"
	case "object":
		fields, _ := prop["properties"].(map[string]any)
		if len(fields) == 0 {
			return kind
		}
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		sort.Strings(names)
		return "{" + strings.Join(names, ", ") + "}"
	case "":
		return "any"
	default:
		return kind
	}
}

// allowedValues reads a property's enum, in either form requiredNames meets.
func allowedValues(prop map[string]any) []any {
	switch list := prop["enum"].(type) {
	case []any:
		return list
	case []string:
		values := make([]any, len(list))
		for i, value := range list {
			values[i] = value
		}
		return values
	}
	return nil
}
