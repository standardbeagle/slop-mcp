package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// provider answers one request after the other and keeps what it was sent.
func provider(t *testing.T, answers ...string) (Endpoint, *[]map[string]any) {
	t.Helper()
	var got []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]any{}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		assert.Equal(t, "/v1/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer sk-test", r.Header.Get("Authorization"))
		got = append(got, body)
		if len(got) > len(answers) {
			http.Error(w, "no more answers", http.StatusTeapot)
			return
		}
		fmt.Fprint(w, answers[len(got)-1])
	}))
	t.Cleanup(server.Close)
	return Endpoint{Name: "test", BaseURL: server.URL + "/v1/", Key: "sk-test"}, &got
}

func says(text, reason string) string {
	return fmt.Sprintf(`{"model":"m-1","choices":[{"message":{"role":"assistant","content":%q},"finish_reason":%q}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`, text, reason)
}

// Some providers say "stop" with a tool call, and want fields back that only
// they know.
const wantsTool = `{"choices":[{"message":{"role":"assistant","content":null,"signature":"abc","tool_calls":[{"id":"c1","type":"function","function":{"name":"mcp_find","arguments":"{\"q\":1}"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`

func hello() Request {
	return Request{Model: "m", Messages: []Message{{Role: "user", Content: "hello"}}}
}

func TestAsk_ToolsThenAnswer(t *testing.T) {
	to, got := provider(t, wantsTool, says("done", "stop"))
	req := hello()
	var arguments string
	req.Tools = []Tool{{Name: "mcp_find", Description: "finds", Call: func(_ context.Context, a json.RawMessage) string {
		arguments = string(a)
		return "" // a result without text is still a result
	}}}

	answer, err := Ask(context.Background(), to, req)
	require.NoError(t, err)
	assert.Equal(t, Answer{Text: "done", Model: "m-1", StopReason: "stop", Rounds: 2, InputTokens: 15, OutputTokens: 3}, answer)
	assert.JSONEq(t, `{"q":1}`, arguments)

	tool := (*got)[0]["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)
	assert.Equal(t, map[string]any{"type": "object", "properties": map[string]any{}}, tool["parameters"])
	messages := (*got)[1]["messages"].([]any)
	require.Len(t, messages, 3)
	assert.Equal(t, "abc", messages[1].(map[string]any)["signature"])
	assert.Equal(t, map[string]any{"role": "tool", "tool_call_id": "c1", "content": ""}, messages[2])
}

func TestAsk_AToolThatWasNotOffered(t *testing.T) {
	to, got := provider(t, wantsTool, says("sorry", "stop"))
	_, err := Ask(context.Background(), to, hello())
	require.NoError(t, err)
	assert.Contains(t, (*got)[1]["messages"].([]any)[2].(map[string]any)["content"], `no tool "mcp_find"`)
}

func TestAsk_StopsAfterMaxRounds(t *testing.T) {
	to, got := provider(t, wantsTool, wantsTool, wantsTool)
	req := hello()
	req.MaxRounds = 2
	answer, err := Ask(context.Background(), to, req)
	require.ErrorContains(t, err, "2 rounds")
	assert.Len(t, *got, 2)
	assert.Equal(t, 10, answer.InputTokens, "what was used is known also then")
}

func TestAsk_Errors(t *testing.T) {
	for name, tt := range map[string]struct {
		answer string
		want   string
	}{
		"no choices":        {`{"choices":[]}`, "empty"},
		"not a completion":  {`<html>`, "base_url"},
		"refused":           {`{"choices":[{"message":{"refusal":"I will not"}}]}`, "I will not"},
		"filtered":          {says("", "content_filter"), "content filter"},
		"tool call cut off": {strings.Replace(wantsTool, `"stop"`, `"length"`, 1), "max_tokens"},
	} {
		t.Run(name, func(t *testing.T) {
			to, _ := provider(t, tt.answer)
			_, err := Ask(context.Background(), to, hello())
			require.ErrorContains(t, err, tt.want)
		})
	}
}

func TestAsk_AnErrorDoesNotShowTheKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"bad key sk-test"}}`)
	}))
	defer server.Close()
	_, err := Ask(context.Background(), Endpoint{Name: "test", BaseURL: server.URL, Key: "sk-test"}, hello())
	require.EqualError(t, err, "test: HTTP 401: bad key [key]")
}

func TestAsk_FollowsNoRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the conversation went to another address")
	}))
	defer other.Close()
	server := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer server.Close()
	_, err := Ask(context.Background(), Endpoint{Name: "test", BaseURL: server.URL}, hello())
	require.ErrorContains(t, err, "HTTP 307")
}

func TestAsk_EndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	to, got := provider(t, wantsTool, says("too late", "stop"))
	req := hello()
	req.Tools = []Tool{{Name: "mcp_find", Call: func(context.Context, json.RawMessage) string { cancel(); return "x" }}}
	_, err := Ask(ctx, to, req)
	require.ErrorIs(t, err, context.Canceled)
	assert.Len(t, *got, 1)
}

func TestMaxTokensField(t *testing.T) {
	assert.Equal(t, "max_completion_tokens", maxTokensField("https://api.openai.com/v1"))
	assert.Equal(t, "max_tokens", maxTokensField("http://localhost:11434/v1"))
}

func TestToolName(t *testing.T) {
	taken := map[string]bool{}
	long := strings.Repeat("x", 80)
	for _, tt := range [][2]string{
		{"git.hub.search", "git_hub_search"},
		{"git_hub.search", "git_hub_search_2"},
		{"é.a", "___a"},
		{long, long[:64]},
		{long + "y", long[:62] + "_2"},
	} {
		assert.Equal(t, tt[1], ToolName(tt[0], taken))
	}
}

func TestShape(t *testing.T) {
	text, whole := &slop.Schema{Type: "string"}, &slop.Schema{Type: "integer"}
	object := &slop.Schema{Type: "object", Properties: map[string]*slop.Schema{
		"title": text, "count": whole, "note?": text, "tags?": {Type: "array", Items: text},
	}, Required: []string{"title", "count"}}
	enum := &slop.Schema{Type: "string", Enum: []string{"low", "high"}}
	full := map[string]any{"title": "a", "count": int64(3)}

	for name, tt := range map[string]struct {
		schema *slop.Schema
		answer string
		want   any
		err    string
	}{
		"plain":              {object, `{"title":"a","count":3}`, full, ""},
		"code fence":         {object, "Here you are:\n```json\n{\"title\":\"a\",\"count\":3}\n```\nBye {", full, ""},
		"fence":              {object, "```json\n{\"title\":\"a\",\"count\":3}\n```", full, ""},
		"optional null":      {object, `{"title":"a","count":3,"note":null}`, map[string]any{"title": "a", "count": int64(3), "note": nil}, ""},
		"missing":            {object, `{"title":"a"}`, nil, `the answer has no "count"`},
		"null":               {object, `{"title":null,"count":3}`, nil, "the answer.title should be of type string"},
		"fraction":           {object, `{"title":"a","count":3.5}`, nil, "the answer.count should be of type integer"},
		"inside a list":      {object, `{"title":"a","count":3,"tags":["x",1]}`, nil, "the answer.tags[1] should be of type string"},
		"no JSON":            {object, "I cannot do that", nil, "did not answer with JSON"},
		"list with a word":   {&slop.Schema{Type: "array", Items: whole}, `Sure: [1, 2]`, []any{int64(1), int64(2)}, ""},
		"large number":       {whole, "9007199254740993", int64(9007199254740993), ""},
		"text without quote": {text, "hi there\n", "hi there", ""},
		"enum":               {enum, `"low"`, "low", ""},
		"not in the enum":    {enum, "medium", nil, "low, high"},
	} {
		t.Run(name, func(t *testing.T) {
			shape, err := NewShape(tt.schema)
			require.NoError(t, err)
			got, err := shape.Parse(tt.answer)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	shape, err := NewShape(object)
	require.NoError(t, err)
	assert.Contains(t, shape.Instructions(), `"required":["count","title"]`)
	assert.NotContains(t, shape.Instructions(), "?")

	_, err = NewShape(&slop.Schema{Type: "object", Properties: map[string]*slop.Schema{"when": {Type: "date"}}})
	require.ErrorContains(t, err, `schema.when: unknown type "date"`)
}
