package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/llm"
	"github.com/standardbeagle/slop-mcp/internal/registry"
	"github.com/standardbeagle/slop/pkg/slop"
)

// llmScriptTimeout is the time a script gets when it can call a language model,
// the same as with slop-mcp run: one answer can take longer than the usual limit.
const llmScriptTimeout = 5 * time.Minute

// maxToolResult is how much of a tool's result goes to the model, in bytes.
const maxToolResult = 100_000

func (s *Server) llmConfig() config.LLMConfig {
	if s.config == nil {
		return config.LLMConfig{}
	}
	return s.config.LLM
}

func (s *Server) scriptTimeout() time.Duration {
	if len(s.llmConfig().Providers) > 0 {
		return llmScriptTimeout
	}
	return defaultSlopExecutionTimeout
}

// RegisterLLM gives a script llm.call and llm.last. It replaces SLOP's own llm
// service, which answers with made-up values as long as it has no model.
func RegisterLLM(ctx context.Context, rt *slop.Runtime, cfg config.LLMConfig, reg *registry.Registry) {
	// SLOP reads a script's schema only on the way to its client, so this keeps
	// its service and a client that hands the schema back.
	reader := &schemaReader{}
	rt.SetLLMClient(reader)
	reader.service = rt.Services()["llm"]
	rt.RegisterExternalService("llm", &llmService{ctx: ctx, cfg: cfg, registry: reg, schemas: reader})
}

type schemaReader struct {
	service interface {
		Call(method string, args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error)
	}
	mu     sync.Mutex
	schema *slop.Schema
}

// Complete implements slop.LLMClient.
func (r *schemaReader) Complete(_ context.Context, request *slop.LLMRequest) (*slop.LLMResponse, error) {
	r.schema = request.Schema
	return &slop.LLMResponse{}, nil
}

func (r *schemaReader) read(schema slop.Value) (*llm.Shape, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.service.Call("call", nil, map[string]slop.Value{"prompt": slop.NewStringValue(""), "schema": schema}); err != nil {
		return nil, err
	}
	return llm.NewShape(r.schema)
}

type llmService struct {
	ctx      context.Context
	cfg      config.LLMConfig
	registry *registry.Registry
	schemas  *schemaReader

	mu   sync.Mutex
	last map[string]any
}

// Call implements slop.Service.
func (s *llmService) Call(method string, args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
	switch method {
	case "call":
		value, err := s.call(args, kwargs)
		if err != nil {
			return nil, fmt.Errorf("llm.call: %w", err)
		}
		return slop.GoToValue(value), nil
	case "last":
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.last == nil {
			return slop.NewNullValue(), nil
		}
		return slop.GoToValue(s.last), nil
	default:
		return nil, fmt.Errorf("llm has no %q; it has call and last", method)
	}
}

func (s *llmService) call(args []slop.Value, kwargs map[string]slop.Value) (any, error) {
	call, err := s.readCall(args, kwargs)
	if err != nil {
		return nil, err
	}
	provider, key, err := s.choose(call.Provider)
	if err != nil {
		return nil, err
	}
	request := llm.Request{
		Model:       firstOf(call.Model, provider.Model),
		Temperature: call.Temperature,
		MaxTokens:   call.MaxTokens,
		MaxRounds:   call.MaxRounds,
	}
	if request.Model == "" {
		return nil, fmt.Errorf("no model is set: give provider %q one in the config, or pass model", provider.Name)
	}
	system := call.System
	if call.shape != nil {
		system = strings.TrimSpace(system + "\n\n" + call.shape.Instructions())
	}
	if system != "" {
		request.Messages = append(request.Messages, llm.Message{Role: "system", Content: system})
	}
	request.Messages = append(request.Messages, call.messages...)
	if request.Tools, err = s.tools(call.Tools); err != nil {
		return nil, err
	}

	answer, err := llm.Ask(s.ctx, llm.Endpoint{Name: provider.Name, BaseURL: provider.BaseURL, Key: key}, request)
	if answer.Rounds > 0 {
		s.mu.Lock()
		s.last = map[string]any{
			"provider":      provider.Name,
			"model":         answer.Model,
			"rounds":        int64(answer.Rounds),
			"stop_reason":   answer.StopReason,
			"input_tokens":  int64(answer.InputTokens),
			"output_tokens": int64(answer.OutputTokens),
		}
		s.mu.Unlock()
	}
	if err != nil {
		return nil, err
	}
	if call.shape == nil {
		return answer.Text, nil
	}
	value, err := call.shape.Parse(answer.Text)
	if err != nil && answer.StopReason == "length" {
		return nil, fmt.Errorf("max_tokens cut off the answer: %w", err)
	}
	return value, err
}

// llmCall is a call with its agent's defaults filled in.
type llmCall struct {
	config.LLMAgent
	messages []llm.Message
	shape    *llm.Shape
}

func (s *llmService) readCall(args []slop.Value, kwargs map[string]slop.Value) (call llmCall, err error) {
	if len(args) > 1 {
		return call, errors.New("only the prompt goes without a name")
	}
	values := make(map[string]any, len(kwargs)+1)
	for name, value := range kwargs {
		values[name] = slop.ValueToGo(value)
	}
	if len(args) == 1 {
		if _, twice := values["prompt"]; twice {
			return call, errors.New("the prompt is given twice")
		}
		values["prompt"] = slop.ValueToGo(args[0])
	}

	if name, given := values["agent"]; given {
		text, _ := name.(string)
		agent, ok := s.cfg.Agents[text]
		if !ok {
			return call, fmt.Errorf("no agent %v in the config (known: %s)", name, known(s.cfg.Agents))
		}
		call.LLMAgent = agent
	}
	var prompt string
	for name, value := range values {
		ok := true
		switch name {
		case "agent":
		case "prompt":
			prompt, ok = value.(string)
		case "system":
			call.System, ok = value.(string)
		case "provider":
			call.Provider, ok = value.(string)
		case "model":
			call.Model, ok = value.(string)
		case "tools":
			call.Tools, ok = stringList(value)
		case "messages":
			call.messages, ok = messageList(value)
		case "temperature":
			var number float64
			switch n := value.(type) {
			case int64:
				number = float64(n)
			case float64:
				number = n
			default:
				ok = false
			}
			call.Temperature = &number
		case "max_tokens":
			call.MaxTokens, ok = positive(value)
		case "max_rounds":
			call.MaxRounds, ok = positive(value)
		case "schema":
			if call.shape, err = s.schemas.read(kwargs[name]); err != nil {
				return call, err
			}
		default:
			return call, fmt.Errorf("unknown argument %q (known: %s)", name, strings.Join(llmArguments, ", "))
		}
		if !ok {
			return call, fmt.Errorf("%s must be %s", name, llmArgumentKinds[name])
		}
	}
	if (prompt == "") == (len(call.messages) == 0) {
		return call, errors.New("give it either a prompt or messages")
	}
	if prompt != "" {
		call.messages = []llm.Message{{Role: "user", Content: prompt}}
	}
	return call, nil
}

var llmArgumentKinds = map[string]string{
	"prompt":      "a string",
	"messages":    `a list of maps with a role (system, user or assistant) and content`,
	"schema":      "a type or a map of types",
	"agent":       "the name of an agent in the config",
	"provider":    "the name of a provider in the config",
	"system":      "a string",
	"model":       "a string",
	"tools":       `a list of names such as "github.search_issues", or "github.*" for all of one MCP`,
	"temperature": "a number",
	"max_tokens":  "a whole number above 0",
	"max_rounds":  "a whole number above 0",
}

var llmArguments = func() []string {
	names := make([]string, 0, len(llmArgumentKinds))
	for name := range llmArgumentKinds {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}()

// choose returns the provider of that name, or without a name the first one
// that has its key. A named one has no fallback: the caller decided who gets to
// see the text.
func (s *llmService) choose(name string) (config.LLMProvider, string, error) {
	if len(s.cfg.Providers) == 0 {
		return config.LLMProvider{}, "", errors.New("no language model is configured; add an llm block with a provider to the config")
	}
	var missing []string
	found := false
	for _, p := range s.cfg.Providers {
		if name != "" && p.Name != name {
			continue
		}
		found = true
		if p.APIKeyEnv == "" {
			return p, "", nil
		}
		if key := strings.TrimSpace(os.Getenv(p.APIKeyEnv)); key != "" {
			return p, key, nil
		}
		missing = append(missing, fmt.Sprintf("%s needs %s", p.Name, p.APIKeyEnv))
	}
	if !found {
		return config.LLMProvider{}, "", fmt.Errorf("no provider %q in the config", name)
	}
	return config.LLMProvider{}, "", fmt.Errorf("no provider has its key: %s is not set in slop-mcp's environment", strings.Join(missing, ", "))
}

// tools returns the MCP tools of those names, connecting an MCP whose tools are
// not known yet.
func (s *llmService) tools(names []string) ([]llm.Tool, error) {
	var tools []llm.Tool
	taken, added := map[string]bool{}, map[string]bool{}
	for _, name := range names {
		mcpName, toolName, err := s.splitToolName(name)
		if err != nil {
			return nil, err
		}
		found := s.findTools(mcpName, toolName)
		if len(found) == 0 {
			if err := s.registry.EnsureConnected(s.ctx, mcpName); err != nil {
				return nil, err
			}
			found = s.findTools(mcpName, toolName)
		}
		if len(found) == 0 && toolName != "*" {
			return nil, fmt.Errorf("MCP %q has no tool %q", mcpName, toolName)
		}
		for _, info := range found {
			full := info.MCPName + "." + info.Name
			if added[full] {
				continue
			}
			added[full] = true
			tools = append(tools, llm.Tool{
				Name:        llm.ToolName(full, taken),
				Description: info.Description,
				Schema:      info.InputSchema,
				Call: func(ctx context.Context, arguments json.RawMessage) string {
					return s.useTool(ctx, info, arguments)
				},
			})
		}
	}
	return tools, nil
}

func (s *llmService) splitToolName(name string) (mcpName, toolName string, err error) {
	for _, cfg := range s.registry.AllConfigs() {
		// Both parts may hold a dot, so take the longest name that fits.
		if rest, ok := strings.CutPrefix(name, cfg.Name+"."); ok && rest != "" && len(cfg.Name) > len(mcpName) {
			mcpName, toolName = cfg.Name, rest
		}
	}
	if mcpName == "" {
		return "", "", fmt.Errorf("no MCP has the tool %q; write it as mcp.tool, or mcp.* for all of one MCP", name)
	}
	return mcpName, toolName, nil
}

func (s *llmService) findTools(mcpName, toolName string) []registry.ToolInfo {
	all := s.registry.SearchTools("", mcpName)
	if toolName == "*" {
		return all
	}
	i := slices.IndexFunc(all, func(t registry.ToolInfo) bool { return t.Name == toolName })
	if i < 0 {
		return nil
	}
	return all[i : i+1]
}

// useTool calls a tool for the model. A failure goes to the model too, which can
// mend its arguments.
func (s *llmService) useTool(ctx context.Context, tool registry.ToolInfo, arguments json.RawMessage) string {
	result, err := s.registry.ExecuteToolRawJSON(ctx, tool.MCPName, tool.Name, arguments)
	if err != nil {
		return "error: " + err.Error()
	}
	text := resultText(result)
	if result.IsError {
		text = "error: " + text
	}
	if len(text) > maxToolResult {
		text = strings.ToValidUTF8(text[:maxToolResult], "") + fmt.Sprintf("\n[cut off here; %d bytes in all]", len(text))
	}
	return text
}

func resultText(result *mcp.CallToolResult) string {
	if result.StructuredContent != nil {
		if data, err := json.Marshal(result.StructuredContent); err == nil {
			return string(data)
		}
	}
	parts := make([]string, 0, len(result.Content))
	for _, content := range result.Content {
		switch c := content.(type) {
		case *mcp.TextContent:
			parts = append(parts, c.Text)
		case *mcp.ImageContent:
			parts = append(parts, "[an image, "+c.MIMEType+", left out]")
		case *mcp.AudioContent:
			parts = append(parts, "[a sound, "+c.MIMEType+", left out]")
		default:
			if data, err := json.Marshal(content); err == nil {
				parts = append(parts, string(data))
			}
		}
	}
	return strings.Join(parts, "\n")
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func known(agents map[string]config.LLMAgent) string {
	if len(agents) == 0 {
		return "none"
	}
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func positive(value any) (int, bool) {
	n, ok := value.(int64)
	return int(n), ok && n > 0 && n <= 1<<31-1
}

func stringList(value any) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	texts := make([]string, 0, len(list))
	for _, item := range list {
		text, ok := item.(string)
		if !ok {
			return nil, false
		}
		texts = append(texts, text)
	}
	return texts, true
}

func messageList(value any) ([]llm.Message, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	messages := make([]llm.Message, 0, len(list))
	for _, item := range list {
		fields, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		role, _ := fields["role"].(string)
		content, isText := fields["content"].(string)
		if !isText || len(fields) != 2 || !slices.Contains([]string{"system", "user", "assistant"}, role) {
			return nil, false
		}
		messages = append(messages, llm.Message{Role: role, Content: content})
	}
	return messages, true
}
