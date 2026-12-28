// Package llm asks a language model behind an OpenAI-compatible address and lets
// it use tools.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultMaxRounds is how often the model is asked for one answer: each time
	// it wants to use tools costs a round.
	DefaultMaxRounds = 5

	maxResponseBytes = 16 << 20
	maxErrorBytes    = 512
)

// Endpoint is where a request goes.
type Endpoint struct {
	Name    string
	BaseURL string
	Key     string // "" sends none
}

// Message is a turn of the conversation: role system, user or assistant.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Tool is something the model may call. Name must be one that ToolName returned.
type Tool struct {
	Name        string
	Description string
	Schema      map[string]any
	// Call returns what the model gets to read, failures included.
	Call func(ctx context.Context, arguments json.RawMessage) string
}

// Request is a question to a model.
type Request struct {
	Model       string
	Messages    []Message
	Tools       []Tool
	Temperature *float64
	MaxTokens   int // 0 leaves it to the provider
	MaxRounds   int // 0 is DefaultMaxRounds
}

// Answer is the model's last message and what it took to get it.
type Answer struct {
	Text         string
	Model        string
	StopReason   string
	Rounds       int
	InputTokens  int
	OutputTokens int
}

type toolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type completion struct {
	Model   string `json:"model"`
	Choices []struct {
		// Kept as it came: some providers want fields back that only they know.
		Message      json.RawMessage `json:"message"`
		FinishReason string          `json:"finish_reason"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
}

// client follows no redirect: it would take the conversation, and perhaps the
// key, to an address nobody configured.
var client = &http.Client{
	Timeout:       10 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Ask sends req to the model and runs the tools it asks for until it answers.
// With an error, the Answer still says what was used until then.
func Ask(ctx context.Context, to Endpoint, req Request) (Answer, error) {
	var answer Answer
	body := map[string]any{"model": req.Model}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.MaxTokens > 0 {
		body[maxTokensField(to.BaseURL)] = req.MaxTokens
	}
	tools := make(map[string]Tool, len(req.Tools))
	if len(req.Tools) > 0 {
		specs := make([]any, 0, len(req.Tools))
		for _, tool := range req.Tools {
			tools[tool.Name] = tool
			specs = append(specs, map[string]any{"type": "function", "function": map[string]any{
				"name": tool.Name, "description": tool.Description, "parameters": parameters(tool.Schema),
			}})
		}
		body["tools"] = specs
	}
	messages := make([]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		messages = append(messages, m)
	}

	rounds := req.MaxRounds
	if rounds <= 0 {
		rounds = DefaultMaxRounds
	}
	for answer.Rounds < rounds {
		body["messages"] = messages
		got, err := post(ctx, to, body)
		if err != nil {
			return answer, err
		}
		answer.Rounds++
		answer.InputTokens += got.Usage.PromptTokens
		answer.OutputTokens += got.Usage.CompletionTokens
		answer.Model = got.Model
		if answer.Model == "" {
			answer.Model = req.Model
		}
		if len(got.Choices) == 0 {
			return answer, fmt.Errorf("%s: the answer is empty", to.Name)
		}
		choice := got.Choices[0]
		answer.StopReason = choice.FinishReason
		var message struct {
			Content   string     `json:"content"`
			Refusal   string     `json:"refusal"`
			ToolCalls []toolCall `json:"tool_calls"`
		}
		if err := json.Unmarshal(choice.Message, &message); err != nil {
			return answer, fmt.Errorf("%s: cannot read the answer: %w", to.Name, err)
		}
		if message.Refusal != "" {
			return answer, fmt.Errorf("%s: the model refused: %s", to.Name, message.Refusal)
		}
		if choice.FinishReason == "content_filter" {
			return answer, fmt.Errorf("%s: the provider's content filter stopped the answer", to.Name)
		}
		// Not by FinishReason: some providers say "stop" with tool calls too. A
		// call that was cut off is not one to run.
		if len(message.ToolCalls) == 0 {
			answer.Text = message.Content
			return answer, nil
		}
		if choice.FinishReason == "length" {
			return answer, fmt.Errorf("%s: max_tokens cut off the model's tool call", to.Name)
		}

		messages = append(messages, choice.Message)
		for _, call := range message.ToolCalls {
			result := fmt.Sprintf("error: there is no tool %q", call.Function.Name)
			if tool, ok := tools[call.Function.Name]; ok {
				result = tool.Call(ctx, json.RawMessage(call.Function.Arguments))
			}
			if err := ctx.Err(); err != nil {
				return answer, err
			}
			messages = append(messages, map[string]any{
				"role": "tool", "tool_call_id": call.ID, "content": result,
			})
		}
	}
	return answer, fmt.Errorf("the model still wanted to use tools after %d rounds; raise max_rounds or give it a smaller task", rounds)
}

func post(ctx context.Context, to Endpoint, body map[string]any) (*completion, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(to.BaseURL, "/")+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if to.Key != "" {
		req.Header.Set("Authorization", "Bearer "+to.Key)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", to.Name, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", to.Name, err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: HTTP %d: %s", to.Name, resp.StatusCode, errorText(answer, to.Key))
	}
	if len(answer) > maxResponseBytes {
		return nil, fmt.Errorf("%s: the answer is larger than %d MiB", to.Name, maxResponseBytes>>20)
	}
	var got completion
	if err := json.Unmarshal(answer, &got); err != nil {
		return nil, fmt.Errorf("%s: the answer is not a chat completion; check base_url", to.Name)
	}
	return &got, nil
}

// errorText returns the message in a provider's error, or the start of it.
func errorText(body []byte, key string) string {
	var parsed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	text := strings.TrimSpace(string(body))
	if json.Unmarshal(body, &parsed) == nil && parsed.Error.Message != "" {
		text = parsed.Error.Message
	}
	if key != "" {
		text = strings.ReplaceAll(text, key, "[key]")
	}
	if len(text) > maxErrorBytes {
		text = strings.ToValidUTF8(text[:maxErrorBytes], "") + "..."
	}
	return text
}

// maxTokensField returns the name of the limit. OpenAI's newer models refuse
// max_tokens, and other providers often know nothing else.
func maxTokensField(baseURL string) string {
	if u, err := url.Parse(baseURL); err == nil && u.Hostname() == "api.openai.com" {
		return "max_completion_tokens"
	}
	return "max_tokens"
}

// parameters returns a tool's schema as providers want it: an object, also when
// it takes nothing.
func parameters(schema map[string]any) map[string]any {
	if schema["type"] == "object" && schema["properties"] != nil {
		return schema
	}
	full := map[string]any{"properties": map[string]any{}}
	for name, value := range schema {
		full[name] = value
	}
	full["type"] = "object"
	return full
}

// ToolName returns name in the letters and the length that providers accept, as
// one that is not in taken yet, and adds it there.
func ToolName(name string, taken map[string]bool) string {
	const maxLength = 64
	safe := []byte(name)
	for i, c := range safe {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' && c != '-' {
			safe[i] = '_'
		}
	}
	base := string(safe[:min(len(safe), maxLength)])
	unique := base
	for n := 2; taken[unique]; n++ {
		suffix := fmt.Sprintf("_%d", n)
		unique = base[:min(len(base), maxLength-len(suffix))] + suffix
	}
	taken[unique] = true
	return unique
}

// ErrNoJSON says that an answer that should follow a schema holds no JSON.
var ErrNoJSON = errors.New("the model did not answer with JSON")
