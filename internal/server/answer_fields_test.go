package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/cli"
	"github.com/standardbeagle/slop-mcp/internal/config"
)

// answerWithFields has an MCP give answer, and returns what execute_tool makes of
// it with the given fields, a JSON list, or without the argument when that is "".
func answerWithFields(t *testing.T, answer *mcp.CallToolResult, fields string) *mcp.CallToolResult {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // connecting writes the tool cache
	server := mcp.NewServer(&mcp.Implementation{Name: "tasks", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "search", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { return answer, nil })
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(ts.Close)

	s := mockServer(nil)
	t.Cleanup(func() { s.registry.Close() })
	s.registry.SetConfigured(config.MCPConfig{Name: "tasks", Type: "http", URL: ts.URL})
	return executeWithFields(t, s, `"mcp_name":"tasks","tool_name":"search"`, fields)
}

func executeWithFields(t *testing.T, s *Server, call, fields string) *mcp.CallToolResult {
	t.Helper()
	if fields != "" {
		call += `,"fields":` + fields
	}
	result, err := s.wrapExecuteTool(t.Context(), &mcp.CallToolRequest{
		Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(`{` + call + `}`)},
	})
	require.NoError(t, err)
	return result
}

func textAnswer(texts ...string) *mcp.CallToolResult {
	result := &mcp.CallToolResult{}
	for _, text := range texts {
		result.Content = append(result.Content, &mcp.TextContent{Text: text})
	}
	return result
}

func answerTexts(t *testing.T, result *mcp.CallToolResult) []string {
	t.Helper()
	var texts []string
	for _, content := range result.Content {
		text, ok := content.(*mcp.TextContent)
		require.True(t, ok, "%T", content)
		texts = append(texts, text.Text)
	}
	return texts
}

func TestAnswerFields_Select(t *testing.T) {
	const tasks = `{"items":[{"id":1,"title":"a <b>","body":"long","by":{"name":"x","mail":"y"}},` +
		`{"id":2,"title":"c","body":"long","by":null}],"next":null,"total":2}`

	for name, tc := range map[string]struct{ answer, fields, want string }{
		"top level":           {tasks, `["total"]`, `{"total":2}`},
		"through a list":      {tasks, `["items.id","items.title"]`, `{"items":[{"id":1,"title":"a <b>"},{"id":2,"title":"c"}]}`},
		"nested, null parent": {tasks, `["items.by.name"]`, `{"items":[{"by":{"name":"x"}},{"by":null}]}`},
		"null value":          {tasks, `["next"]`, `{"next":null}`},
		"list as the answer":  {`[{"id":1,"b":2},{"id":3}]`, `["id"]`, `[{"id":1},{"id":3}]`},
		"list in a list":      {`{"rows":[[{"a":1,"b":2}],[]]}`, `["rows.a"]`, `{"rows":[[{"a":1}],[]]}`},
		"empty list":          {`{"items":[],"total":0}`, `["items.id"]`, `{"items":[]}`},
		"missing in some":     {`[{"id":1},{"x":2}]`, `["id"]`, `[{"id":1},{}]`},
		"whole and part":      {`{"a":{"b":1,"c":2}}`, `["a.b","a"]`, `{"a":{"b":1,"c":2}}`},
		"name with a dot":     {`{"a.b":{"c":1,"d":2}}`, `["a.b.c"]`, `{"a.b":{"c":1}}`},
		"large integer":       {`{"id":9007199254740993,"n":18446744073709551615,"x":1}`, `["id","n"]`, `{"id":9007199254740993,"n":18446744073709551615}`},
	} {
		t.Run(name, func(t *testing.T) {
			result := answerWithFields(t, textAnswer(tc.answer), tc.fields)
			assert.False(t, result.IsError)
			assert.Equal(t, []string{tc.want}, answerTexts(t, result))
		})
	}
}

func TestAnswerFields_StructuredContent(t *testing.T) {
	const both = `{"id":9007199254740993,"body":"long"}`
	answer := textAnswer(both)
	answer.StructuredContent = json.RawMessage(both)

	result := answerWithFields(t, answer, `["id"]`)
	assert.Equal(t, []string{`{"id":9007199254740993}`}, answerTexts(t, result))
	structured, err := json.Marshal(result.StructuredContent)
	require.NoError(t, err)
	assert.Equal(t, `{"id":9007199254740993}`, string(structured))
}

// A client that gets structured content may show only that, so a note would be lost.
func TestAnswerFields_NoteIsNotHiddenByStructuredContent(t *testing.T) {
	answer := textAnswer("Found one.")
	answer.StructuredContent = json.RawMessage(`{"id":1,"body":"long"}`)

	result := answerWithFields(t, answer, `["id","titel"]`)
	assert.Nil(t, result.StructuredContent)
	assert.Equal(t, []string{"Found one.", `{"id":1}`,
		`fields: nothing in this answer matches "titel". It has: body, id.`}, answerTexts(t, result))
}

func TestAnswerFields_NothingMatches(t *testing.T) {
	result := answerWithFields(t, textAnswer(`[{"id":1,"body":"long"}]`), `["titel","id.x"]`)
	assert.False(t, result.IsError)
	assert.Equal(t, []string{`[{}]`,
		`fields: nothing in this answer matches "titel", "id.x". It has: body, id.`}, answerTexts(t, result))
}

func TestAnswerFields_NotJSONComesBackWhole(t *testing.T) {
	for _, text := range []string{"updated", `"id"`, `{"id":1} and more`} {
		result := answerWithFields(t, textAnswer(text), `["id"]`)
		assert.False(t, result.IsError)
		assert.Equal(t, []string{text, "fields: not applied, this answer is not a JSON object or list."}, answerTexts(t, result))
	}
}

func TestAnswerFields_ErrorComesBackWhole(t *testing.T) {
	const text = `{"problem":"busy","id":1}`
	answer := textAnswer(text)
	answer.IsError = true

	result := answerWithFields(t, answer, `["id"]`)
	assert.True(t, result.IsError)
	assert.Equal(t, []string{text}, answerTexts(t, result))
}

func TestAnswerFields_WithoutFieldsNothingChanges(t *testing.T) {
	const text = `{ "z": 1,  "a": 9007199254740993 }`
	for _, fields := range []string{"", "[]", "null"} {
		answer := textAnswer(text)
		answer.StructuredContent = json.RawMessage(text)
		result := answerWithFields(t, answer, fields)
		assert.Equal(t, []string{text}, answerTexts(t, result))
		assert.NotNil(t, result.StructuredContent)
	}
}

func TestAnswerFields_LocalTool(t *testing.T) {
	s := mockServer(nil)
	s.cliRegistry.Register(&cli.ToolConfig{Name: "hello", Command: "echo", Args: []cli.ArgConfig{
		{Name: "text", Position: 0, Type: "string", Default: "hi"},
	}})
	result := executeWithFields(t, s, `"mcp_name":"cli","tool_name":"hello"`, `["exit_code"]`)
	assert.Equal(t, []string{`{"exit_code":0}`}, answerTexts(t, result))
}

// A wrong argument is refused before the tool runs.
func TestAnswerFields_MustBeAList(t *testing.T) {
	result := answerWithFields(t, textAnswer(`{"id":1}`), `"id"`)
	assert.True(t, result.IsError)
	assert.Contains(t, answerTexts(t, result)[0], "fields")
}
