package registry

import (
	"encoding/json"
	"testing"
)

func TestSignature(t *testing.T) {
	tests := []struct{ name, schema, want string }{
		{"no arguments", `{"type":"object"}`, "()"},
		{"required first, in the schema's order, then optional by name",
			`{"properties":{"text":{"type":"string"},"after":{"type":"string"},"queue":{"type":"string"},"limit":{"type":"integer"}},"required":["queue","limit"]}`,
			"(queue: string, limit: int, after?: string, text?: string)"},
		{"allowed values, also inside a list",
			`{"properties":{"status":{"type":"array","items":{"type":"string","enum":["open","closed"]}},"level":{"enum":[1,2]}}}`,
			`(level?: 1|2, status?: ["open"|"closed"])`},
		{"object with and without declared fields",
			`{"properties":{"patch":{"type":"object","properties":{"title":{},"body":{}}},"extra":{"type":"object"}},"required":["patch"]}`,
			"(patch: {body, title}, extra?: object)"},
		{"no type, a list of types, a required name without a property",
			`{"properties":{"a":{},"b":{"type":["string","null"]}},"required":["c"]}`,
			"(c: any, a?: any, b?: any)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var schema map[string]any
			if err := json.Unmarshal([]byte(tt.schema), &schema); err != nil {
				t.Fatal(err)
			}
			if got := Signature(schema); got != tt.want {
				t.Errorf("Signature() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestSignature_CLIToolSchema(t *testing.T) {
	schema := map[string]any{
		"properties": map[string]any{
			"path":   map[string]any{"type": "string"},
			"format": map[string]any{"type": "string", "enum": []string{"json", "text"}},
		},
		"required": []string{"path"},
	}
	if got, want := Signature(schema), `(path: string, format?: "json"|"text")`; got != want {
		t.Errorf("Signature() = %s, want %s", got, want)
	}
	if got := Signature(nil); got != "()" {
		t.Errorf("Signature(nil) = %s, want ()", got)
	}
}
