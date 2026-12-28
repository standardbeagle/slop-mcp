package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLLM is a provider that gives one answer after the other. Only the message
// and the finish reason of an answer are given.
type fakeLLM struct {
	config.LLMProvider
	requests []map[string]any
}

func newFakeLLM(t *testing.T, name string, answers ...string) *fakeLLM {
	t.Helper()
	fake := &fakeLLM{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := map[string]any{"authorization": r.Header.Get("Authorization")}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		fake.requests = append(fake.requests, request)
		if len(fake.requests) > len(answers) {
			http.Error(w, "no more answers", http.StatusTeapot)
			return
		}
		fmt.Fprintf(w, `{"model":"m-1","choices":[%s],"usage":{"prompt_tokens":7,"completion_tokens":3}}`, answers[len(fake.requests)-1])
	}))
	t.Cleanup(server.Close)
	fake.LLMProvider = config.LLMProvider{Name: name, BaseURL: server.URL, Model: "default-model"}
	return fake
}

func llmText(text string) string {
	return fmt.Sprintf(`{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}`, text)
}

func llmServer(t *testing.T, cfg config.LLMConfig) *Server {
	t.Helper()
	s := mockServer(nil)
	s.config = config.NewConfig()
	s.config.LLM = cfg
	return s
}

func evalLLMScript(t *testing.T, s *Server, script string) (any, error) {
	t.Helper()
	_, out, err := s.handleRunSlop(context.Background(), &mcp.CallToolRequest{}, RunSlopInput{Script: script})
	if err != nil {
		// The error is JSON, which escapes the quotes of a message.
		return nil, errors.New(strings.ReplaceAll(err.Error(), `\"`, `"`))
	}
	return extractSlopValue(out.Result), nil
}

// SLOP's own llm service made up an answer when it had no model.
func TestLLM_WithoutAModelIsAnError(t *testing.T) {
	_, err := evalLLMScript(t, mockServer(nil), `llm.call(prompt: "hi", schema: {title: "string"})`)
	require.ErrorContains(t, err, "no language model is configured")
}

func TestLLM_TextAndLast(t *testing.T) {
	fake := newFakeLLM(t, "local", llmText("hello"))
	s := llmServer(t, config.LLMConfig{Providers: []config.LLMProvider{fake.LLMProvider}})

	got, err := evalLLMScript(t, s, `before = llm.last()
text = llm.call("hi", temperature: 0, max_tokens: 50)
last = llm.last()
[before, text, last["provider"], last["model"], last["rounds"], last["input_tokens"], last["output_tokens"], last["stop_reason"]]`)
	require.NoError(t, err)
	want, _ := json.Marshal([]any{nil, "hello", "local", "m-1", 1, 7, 3, "stop"})
	have, _ := json.Marshal(got)
	assert.JSONEq(t, string(want), string(have))

	request := fake.requests[0]
	assert.Equal(t, "", request["authorization"], "a provider without a key gets none")
	assert.Equal(t, "default-model", request["model"])
	assert.EqualValues(t, 0, request["temperature"])
	assert.EqualValues(t, 50, request["max_tokens"])
	assert.NotContains(t, request, "tools", "a model gets no tools that the script does not name")
	assert.Equal(t, []any{map[string]any{"role": "user", "content": "hi"}}, request["messages"])
}

func TestLLM_Schema(t *testing.T) {
	fake := newFakeLLM(t, "local", llmText(`{"title": "Login", "urgent": true, "count": 2}`), llmText(`{"title": 1}`))
	s := llmServer(t, config.LLMConfig{Providers: []config.LLMProvider{fake.LLMProvider}})

	got, err := evalLLMScript(t, s, `r = llm.call(prompt: "sort", system: "Be brief.", schema: {title: "string", urgent: "bool", count: "int"})
str(r["title"]) + " " + str(r["urgent"]) + " " + str(r["count"] + 1)`)
	require.NoError(t, err)
	assert.Equal(t, "Login true 3", got)
	system := fake.requests[0]["messages"].([]any)[0].(map[string]any)
	assert.Equal(t, "system", system["role"])
	assert.Contains(t, system["content"], "Be brief.\n\nAnswer with one JSON value")

	_, err = evalLLMScript(t, s, `llm.call(prompt: "sort", schema: {title: "string"})`)
	require.ErrorContains(t, err, "the answer.title should be of type string")
}

func TestLLM_AgentAndProviders(t *testing.T) {
	t.Setenv("SLOP_TEST_LLM_KEY", "k-1")
	t.Setenv("SLOP_TEST_LLM_NO_KEY", "")
	locked := newFakeLLM(t, "locked")
	locked.APIKeyEnv = "SLOP_TEST_LLM_NO_KEY"
	first := newFakeLLM(t, "first", llmText("one"), llmText("two"))
	first.APIKeyEnv = "SLOP_TEST_LLM_KEY"
	second := newFakeLLM(t, "second", llmText("three"))
	s := llmServer(t, config.LLMConfig{
		Providers: []config.LLMProvider{locked.LLMProvider, first.LLMProvider, second.LLMProvider},
		Agents: map[string]config.LLMAgent{
			"brief":  {System: "Be brief.", Model: "tiny"},
			"other":  {Provider: "second"},
			"locked": {Provider: "locked"},
		},
	})

	got, err := evalLLMScript(t, s, `[llm.call("a", agent: "brief"), llm.call("a", agent: "brief", model: "big", system: "Be long."), llm.call("a", agent: "other")]`)
	require.NoError(t, err)
	assert.Equal(t, []any{"one", "two", "three"}, got)
	assert.Equal(t, "Bearer k-1", first.requests[0]["authorization"])
	assert.Equal(t, "tiny", first.requests[0]["model"])
	assert.Equal(t, "big", first.requests[1]["model"])
	assert.Equal(t, "Be long.", first.requests[1]["messages"].([]any)[0].(map[string]any)["content"])

	_, err = evalLLMScript(t, s, `llm.call("a", agent: "locked")`)
	require.ErrorContains(t, err, "locked needs SLOP_TEST_LLM_NO_KEY")
	assert.Empty(t, locked.requests)
	assert.Len(t, second.requests, 1, "a provider that was named has no fallback")
}

func TestLLM_WrongCalls(t *testing.T) {
	fake := newFakeLLM(t, "local")
	s := llmServer(t, config.LLMConfig{Providers: []config.LLMProvider{fake.LLMProvider}, Agents: map[string]config.LLMAgent{"a": {}}})
	for script, want := range map[string]string{
		`llm.call()`:                                              "either a prompt or messages",
		`llm.call("a", "b")`:                                      "only the prompt",
		`llm.call("a", promt: "b")`:                               `unknown argument "promt"`,
		`llm.call("a", agent: "b")`:                               "known: a",
		`llm.call("a", provider: "b")`:                            `no provider "b"`,
		`llm.call("a", tools: "github.x")`:                        "tools must be a list",
		`llm.call("a", tools: ["github.x"])`:                      "no MCP has the tool",
		`llm.call("a", max_tokens: 0)`:                            "max_tokens must be",
		`llm.call("a", temperature: "hot")`:                       "temperature must be a number",
		`llm.call(messages: [{role: "tool"}])`:                    "messages must be",
		`llm.call("a", schema: {when: "date"})`:                   `unknown type "date"`,
		`llm.ask("a")`:                                            "it has call and last",
		`llm.call("a", messages: [{role: "user", content: "b"}])`: "either a prompt or messages",
	} {
		t.Run(script, func(t *testing.T) {
			_, err := evalLLMScript(t, s, script)
			require.ErrorContains(t, err, want)
		})
	}
	assert.Empty(t, fake.requests)
}

// The tools come from an MCP that nothing has connected yet.
func TestLLM_Tools(t *testing.T) {
	mcpServer := mcp.NewServer(&mcp.Implementation{Name: "desk", Version: "1"}, nil)
	var asked []string
	type query struct {
		Q string `json:"q"`
	}
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "find", Description: "finds tickets"},
		func(_ context.Context, _ *mcp.CallToolRequest, in query) (*mcp.CallToolResult, any, error) {
			asked = append(asked, in.Q)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ticket 7"}}}, nil, nil
		})
	mcp.AddTool(mcpServer, &mcp.Tool{Name: "delete", Description: "deletes tickets"},
		func(context.Context, *mcp.CallToolRequest, query) (*mcp.CallToolResult, any, error) {
			t.Error("a tool that was not named was run")
			return nil, nil, nil
		})
	desk := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpServer }, nil))
	defer desk.Close()

	useTool := func(name, arguments string) string {
		return fmt.Sprintf(`{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":%q,"arguments":%q}}]},"finish_reason":"tool_calls"}`, name, arguments)
	}
	fake := newFakeLLM(t, "local",
		useTool("help_desk_find", `{"q":"login"}`), useTool("help_desk_delete", `{"q":"7"}`), useTool("help_desk_find", `{"q":`), llmText("It is ticket 7."), llmText("ok"))
	s := llmServer(t, config.LLMConfig{Providers: []config.LLMProvider{fake.LLMProvider}})
	defer func() { _ = s.registry.Close() }()
	s.registry.SetConfigured(config.MCPConfig{Name: "help.desk", Type: "streamable", URL: desk.URL})

	got, err := evalLLMScript(t, s, `llm.call("which ticket?", tools: ["help.desk.find", "help.desk.find"])`)
	require.NoError(t, err)
	assert.Equal(t, "It is ticket 7.", got)
	assert.Equal(t, []string{"login"}, asked)
	assert.Len(t, fake.requests[0]["tools"], 1)
	messages := fake.requests[3]["messages"].([]any)
	result := func(i int) string { return messages[i].(map[string]any)["content"].(string) }
	assert.Equal(t, "ticket 7", result(2))
	assert.Contains(t, result(4), `there is no tool "help_desk_delete"`)
	assert.Contains(t, result(6), "error: ")

	_, err = evalLLMScript(t, s, `llm.call("hi", tools: ["help.desk.*"])`)
	require.NoError(t, err)
	assert.Len(t, fake.requests[4]["tools"], 2)

	_, err = evalLLMScript(t, s, `llm.call("hi", tools: ["help.desk.nope"])`)
	require.ErrorContains(t, err, `has no tool "nope"`)
}

func TestLLM_AnMCPOfThatNameStaysReachable(t *testing.T) {
	s := llmServer(t, config.LLMConfig{})
	s.registry.SetConfigured(config.MCPConfig{Name: "llm", Type: "stdio", Command: "no-such-command-here"})
	_, err := evalLLMScript(t, s, `llm.call(prompt: "hi")`)
	require.ErrorContains(t, err, `MCP "llm"`)
}

func TestScriptTimeout_LongerWithAModel(t *testing.T) {
	assert.Equal(t, defaultSlopExecutionTimeout, (&Server{}).scriptTimeout())
	s := llmServer(t, config.LLMConfig{Providers: []config.LLMProvider{{Name: "x"}}})
	assert.Equal(t, 5*time.Minute, s.scriptTimeout())
}
