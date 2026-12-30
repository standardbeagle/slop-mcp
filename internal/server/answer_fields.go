package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/standardbeagle/slop-mcp/internal/jsonnum"
)

// maxNamedFields limits the names in a note: an object keyed by id has thousands.
const maxNamedFields = 20

// selectAnswerFields returns answer with only the given fields of its JSON, in
// structured content and in text. A field is a path such as "items.title", which
// goes through lists. What is not a JSON object or list stays whole, as the tool
// has already run, and a note tells of it and of fields that match nothing.
func selectAnswerFields(answer *mcp.CallToolResult, fields []string) *mcp.CallToolResult {
	if len(fields) == 0 || answer == nil || answer.IsError {
		return answer
	}
	sel := &fieldSelection{found: map[string]bool{}, names: map[string]bool{}}
	for _, field := range fields {
		sel.fields = append(sel.fields, fieldPath{field: field, rest: field})
	}

	selected := *answer
	selected.Content = make([]mcp.Content, 0, len(answer.Content)+1)
	jsonText := false
	for _, content := range answer.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			if part, ok := sel.fromText(text.Text); ok {
				short := *text
				short.Text = part
				content = &short
				jsonText = true
			}
		}
		selected.Content = append(selected.Content, content)
	}
	structured, jsonStructured := sel.from(answer.StructuredContent)
	if jsonStructured {
		selected.StructuredContent = structured
	}

	note := sel.note(jsonText || jsonStructured)
	if note == "" {
		return &selected
	}
	// Clients that get structured content may show only that and lose the note, so
	// everything is text then.
	if jsonStructured {
		if !jsonText {
			if text, err := compactJSON(structured); err == nil {
				selected.Content = append(selected.Content, &mcp.TextContent{Text: text})
				jsonText = true
			}
		}
		if jsonText {
			selected.StructuredContent = nil
		}
	}
	selected.Content = append(selected.Content, &mcp.TextContent{Text: note})
	return &selected
}

// fieldPath is what is left of a wanted field at some depth of an answer.
type fieldPath struct {
	field string // as the caller wrote it
	rest  string
}

// fieldSelection takes the wanted fields from the parts of one answer, and keeps
// what a note needs.
type fieldSelection struct {
	fields []fieldPath
	found  map[string]bool // the wanted fields that matched
	names  map[string]bool // the top-level fields of the answer
}

// fromText is from for a text that holds JSON.
func (sel *fieldSelection) fromText(text string) (string, bool) {
	var v any
	if jsonnum.Unmarshal([]byte(text), &v) != nil {
		return "", false
	}
	part, ok := sel.from(v)
	if !ok {
		return "", false
	}
	short, err := compactJSON(part)
	return short, err == nil
}

// from returns the wanted fields of v, or false if v is not an object or a list.
func (sel *fieldSelection) from(v any) (any, bool) {
	switch val := v.(type) {
	case map[string]any:
		sel.addNames(val)
	case []any:
		for _, e := range val {
			if obj, ok := e.(map[string]any); ok {
				sel.addNames(obj)
			}
		}
	default:
		return nil, false
	}
	part, _ := sel.pick(v, sel.fields)
	return part, true
}

func (sel *fieldSelection) addNames(obj map[string]any) {
	for name := range obj {
		sel.names[name] = true
	}
}

// pick returns the parts of v that paths name, and whether there are any. An empty
// list and a null have no fields to miss, so they match every path.
func (sel *fieldSelection) pick(v any, paths []fieldPath) (any, bool) {
	switch val := v.(type) {
	case map[string]any:
		part := map[string]any{}
		for name, child := range val {
			whole := false
			var deeper []fieldPath
			for _, p := range paths {
				if p.rest == name {
					whole = true
					sel.found[p.field] = true
				} else if rest, ok := strings.CutPrefix(p.rest, name+"."); ok {
					deeper = append(deeper, fieldPath{field: p.field, rest: rest})
				}
			}
			if len(deeper) > 0 {
				if sub, ok := sel.pick(child, deeper); ok {
					part[name] = sub
				}
			}
			if whole {
				part[name] = child
			}
		}
		return part, len(part) > 0
	case []any:
		if len(val) == 0 {
			sel.foundAll(paths)
			return val, true
		}
		part, matched := []any{}, false
		for _, e := range val {
			sub, ok := sel.pick(e, paths)
			matched = matched || ok
			if sub != nil || e == nil { // plain values among the objects are left out
				part = append(part, sub)
			}
		}
		return part, matched
	case nil:
		sel.foundAll(paths)
		return nil, true
	}
	return nil, false
}

func (sel *fieldSelection) foundAll(paths []fieldPath) {
	for _, p := range paths {
		sel.found[p.field] = true
	}
}

// note says what the caller would otherwise take for the answer: that nothing was
// selected, or which fields matched nothing. It is empty when all went well.
func (sel *fieldSelection) note(isJSON bool) string {
	if !isJSON {
		return "fields: not applied, this answer is not a JSON object or list."
	}
	var missing []string
	for _, p := range sel.fields {
		if !sel.found[p.field] {
			missing = append(missing, fmt.Sprintf("%q", p.field))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	note := fmt.Sprintf("fields: nothing in this answer matches %s.", strings.Join(missing, ", "))
	names := slices.Sorted(maps.Keys(sel.names))
	if len(names) == 0 {
		return note
	}
	more := ""
	if len(names) > maxNamedFields {
		more = fmt.Sprintf(" and %d more", len(names)-maxNamedFields)
		names = names[:maxNamedFields]
	}
	return note + fmt.Sprintf(" It has: %s%s.", strings.Join(names, ", "), more)
}

// compactJSON is json.Marshal without the escapes for HTML, which cost tokens.
func compactJSON(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}
