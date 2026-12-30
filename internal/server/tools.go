package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// registerTools registers all server tools with manually crafted schemas.
// This avoids the Go SDK's auto-generated schemas which use patterns like
// "type": ["null", "object"] that Claude Code's strict validator rejects.
func (s *Server) registerTools() {
	// For tools that change nothing, whatever their arguments: a client may then
	// call them without asking. get_metadata is not one, file_path writes a file.
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}

	// 1. search_tools - Search registered MCP tools
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "search_tools",
			Description: "Find a tool on the connected MCPs by what it does. Use one to three plain words. Ranked. Each hit shows its arguments (? = optional), so execute_tool can follow. Paginated (default: 8, max: 100). Use offset for next page. Response includes total and has_more.",
			InputSchema: searchToolsInputSchema,
			Annotations: readOnly,
		},
		s.wrapSearchTools,
	)

	// 2. execute_tool - Execute an MCP tool
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "execute_tool",
			Description: "Run a tool found with search_tools. Pass its arguments in parameters, named as its args name them. Returns underlying MCP response as-is, or only the fields you name.",
			InputSchema: executeToolInputSchema,
		},
		s.wrapExecuteTool,
	)

	// 3. run_slop - Execute a SLOP script
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name: "run_slop",
			Description: `Run several tool calls in one SLOP script: use it for three or more calls, or to count, sum or filter answers. Has access to all registered MCPs. Inline script or file path. Returns final expression value as text.

Call MCP tools as mcp_name.tool_name(param: value). Example patterns:

Chain results between tools:
  data = api.fetch(id: 42)
  summary = ai.summarize(text: data["content"])
  emit(summary)

Loop and collect:
  results = []
  for id in [1, 2, 3]:
      results = results + [api.get(id: id)]
  emit(items: results, count: len(results))

Transform with builtins:
  repos = github.search(query: "mcp")
  names = map(repos, (r) -> r["name"])
  emit(join("\n", names))

Pipe for chaining transforms (left value becomes first arg):
  [1, 2, 3, 4, 5] | filter((x) -> x > 2) | map((x) -> x * 10)
  data | json_stringify()

Session memory persists across run_slop calls (thread-safe):
  store_set("key", value)
  prev = store_get("key")

Persistent memory survives restarts (disk-backed):
  mem_save("bank", "key", value, description: "what this stores")
  data = mem_load("bank", "key")
  entries = mem_list("bank")
  matches = mem_search("query")

A script that stops at an error, a breakpoint or pause gives a debug_token. action "inspect" shows its variables, "resume" goes on from there, with "set" to change variables, so finished calls are not made again.

Use recipe parameter: recipe: "list" to see available templates, recipe: "<name>" to load one.
Use slop_reference to browse built-in functions (map, filter, reduce, json_parse, regex_match, etc.).`,
			InputSchema: runSlopInputSchema,
		},
		s.wrapRunSlop,
	)

	// 4. manage_mcps - Register, unregister, or list MCP servers
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "manage_mcps",
			Description: "Manage MCP connections. Actions: register, unregister, reconnect, list, status, health_check, list_stale_overrides. Returns text.",
			InputSchema: manageMCPsInputSchema,
		},
		s.wrapManageMCPs,
	)

	// 5. auth_mcp - Authenticate with MCP servers using OAuth
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "auth_mcp",
			Description: "OAuth for MCP servers. Actions: login (start flow), logout (drop token), status (check), list (all authenticated). Returns text.",
			InputSchema: authMCPInputSchema,
		},
		s.wrapAuthMCP,
	)

	// 6. get_metadata - Get full metadata for all MCPs
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "get_metadata",
			Description: "List the tools of one MCP (mcp_name), or show one tool in full (mcp_name+tool_name). Compact by default (one line and arguments per tool). verbose=true for full descriptions and schemas.",
			InputSchema: getMetadataInputSchema,
		},
		s.wrapGetMetadata,
	)

	// 7. slop_reference - Search SLOP language built-in functions
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "slop_reference",
			Description: "Search SLOP built-in functions. Compact output (name+signature) by default. verbose=true for full details. list_categories=true for category counts.",
			InputSchema: slopReferenceInputSchema,
			Annotations: readOnly,
		},
		s.wrapSlopReference,
	)

	// 8. slop_help - Get detailed help for a specific SLOP function
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "slop_help",
			Description: "Full details for SLOP function by name. Returns formatted text.",
			InputSchema: slopHelpInputSchema,
			Annotations: readOnly,
		},
		s.wrapSlopHelp,
	)

	// 9. agnt_watch - Build a shell command to stream agnt daemon events.
	// Pairs with Claude Code's Monitor tool: take the returned `command`
	// and run it as a persistent monitor source.
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "agnt_watch",
			Description: "Build shell command streaming agnt daemon events via `agnt monitor`. Returns `command` for Claude Code Monitor tool or any shell runner. Filters: target (errors/interactions/process/all), proxy_id, process_id, severity, format.",
			InputSchema: agntWatchInputSchema,
			Annotations: readOnly,
		},
		s.wrapAgntWatch,
	)

	// 10. customize_tools - Override tool descriptions and define custom tools.
	s.mcpServer.AddTool(
		&mcp.Tool{
			Name:        "customize_tools",
			Description: "Override tool descriptions, define custom tools. Actions: set_override, remove_override, list_overrides, define_custom, remove_custom, list_custom, export, import.",
			InputSchema: customizeToolsInputSchema,
		},
		s.wrapCustomizeTools,
	)
}

// Wrapper handlers that parse JSON manually and call the typed handlers.

func callToolArguments(req *mcp.CallToolRequest) (json.RawMessage, error) {
	if req == nil || req.Params == nil {
		return nil, fmt.Errorf("invalid parameters: missing params")
	}
	if len(bytes.TrimSpace(req.Params.Arguments)) == 0 {
		return json.RawMessage(`{}`), nil
	}
	return req.Params.Arguments, nil
}

func (s *Server) wrapSearchTools(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input SearchToolsInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleSearchTools(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

// execToolArgs mirrors ExecuteToolInput but keeps `parameters` as verbatim JSON.
// Decoding into map[string]any coerces every JSON number to float64, silently
// corrupting integers above 2^53 (lease tokens, snowflake IDs, ns timestamps)
// before they reach the target MCP. Raw bytes are forwarded losslessly.
type execToolArgs struct {
	MCPName    string          `json:"mcp_name"`
	ToolName   string          `json:"tool_name"`
	Parameters json.RawMessage `json:"parameters,omitempty"`
	Fields     []string        `json:"fields,omitempty"`
}

// parseExecuteToolArgs decodes execute_tool arguments, preserving the raw
// `parameters` payload so numeric precision survives forwarding.
func parseExecuteToolArgs(raw json.RawMessage) (execToolArgs, error) {
	var a execToolArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return a, err
	}
	return a, nil
}

// isEmptyRawParams reports whether a raw `parameters` payload carries no
// meaningful content (absent, blank, null, or an empty object).
func isEmptyRawParams(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) == 0 || string(t) == "null" || string(t) == "{}"
}

func validateExecuteToolParameters(raw json.RawMessage) error {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" {
		return nil
	}
	if t[0] != '{' {
		return fmt.Errorf("parameters must be a JSON object")
	}
	return nil
}

func (s *Server) wrapExecuteTool(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	input, err := parseExecuteToolArgs(args)
	if err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	// Detect common wrong-key typos (`arguments` / `args` / `input`) that
	// Go's silent unknown-field unmarshal would otherwise drop, causing the
	// tool to run with an empty parameter map. Only trigger when the real
	// `parameters` field is absent/empty AND the wrong key carries a
	// non-empty object payload — empty/null wrong-keys are ignored so they
	// don't mask registry-level errors.
	if isEmptyRawParams(input.Parameters) {
		if wrong, ok := detectWrongParametersKey(args); ok {
			return errorResult(fmt.Errorf(
				"unexpected field %q -- execute_tool expects 'parameters' (not %q). "+
					"Did you mean: {\"mcp_name\":..., \"tool_name\":..., \"parameters\":{...}}?",
				wrong, wrong)), nil
		}
	}
	result, err := s.callTool(ctx, req, input)
	if err != nil {
		return nil, err
	}
	return selectAnswerFields(result, input.Fields), nil
}

// callTool runs one tool of an MCP, or a local one, and answers as the tool did.
// What goes wrong on the way is an error result that says how to call it right.
func (s *Server) callTool(ctx context.Context, req *mcp.CallToolRequest, input execToolArgs) (*mcp.CallToolResult, error) {
	// Bound the tool call so a hung MCP cannot block the agent indefinitely.
	// context.WithTimeout keeps any shorter deadline the client already set.
	if t := executeToolTimeout(); t > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, t)
		defer cancel()
	}

	if err := validateExecuteToolParameters(input.Parameters); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	if input.MCPName == "" {
		return errorResult(fmt.Errorf("mcp_name is required")), nil
	}
	if input.ToolName == "" {
		return errorResult(fmt.Errorf("tool_name is required")), nil
	}

	// Local routes (custom tools and CLI tools) share handleExecuteTool so the
	// routing contract lives in one place. Custom tools may declare integer
	// params, so decode with json.Number and normalize to int64/float64 to keep
	// large-integer precision (snowflake ids, lease tokens); real MCP calls skip
	// this branch and forward raw bytes below.
	if input.MCPName == "_custom" || s.isCLIRoute(input.MCPName, input.ToolName) {
		var params map[string]any
		if !isEmptyRawParams(input.Parameters) {
			decoded, err := decodeParamsPreservingInts(input.Parameters)
			if err != nil {
				return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
			}
			params = decoded
		}
		result, output, err := s.handleExecuteTool(ctx, req, ExecuteToolInput{
			MCPName:    input.MCPName,
			ToolName:   input.ToolName,
			Parameters: params,
		})
		if err != nil {
			return errorResult(err), nil
		}
		if result != nil {
			return result, nil
		}
		return toCallToolResult(output)
	}

	// Schema preflight: catch the parameter mistakes the target server would
	// reject anyway, before spending the round-trip, and answer with the valid
	// names plus a did-you-mean rather than the server's prose. Conservative by
	// construction — see Registry.PreflightParameters.
	if preflightEnabled() {
		err := s.registry.PreflightParameters(input.MCPName, input.ToolName, input.Parameters)
		if err != nil && s.registry.GetState(input.MCPName) != "" {
			// The schema may be from an earlier session, and the server may have
			// been upgraded since. Rejecting on it would also keep it: only
			// connecting renews the list. An MCP that is connected is checked
			// again too, as another call may have connected it since the check.
			s.registry.HasLiveSession(input.MCPName) // drops a session that has ended
			if connectErr := s.registry.EnsureConnected(ctx, input.MCPName); connectErr != nil {
				return errorResult(fmt.Errorf("cannot call '%s': %w", input.ToolName, connectErr)), nil
			}
			err = s.registry.PreflightParameters(input.MCPName, input.ToolName, input.Parameters)
		}
		if err != nil {
			return errorResult(err), nil
		}
	}

	// For MCP tools, forward the raw parameters byte-for-byte so large integers
	// keep their precision, and pass through the underlying MCP's raw response.
	result, err := s.registry.ExecuteToolRawJSON(ctx, input.MCPName, input.ToolName, input.Parameters)
	if err != nil {
		return errorResult(err), nil
	}

	// A parameter complaint that survived preflight (a constraint the schema
	// does not express — a value enum, an OCC version, mutually exclusive
	// fields) still gets the schema attached. Without this the raw path was the
	// one route where the enriched diagnostics never fired, because they live
	// in ExecuteTool and execute_tool does not go through it.
	if result != nil && result.IsError {
		if enriched := s.enrichParameterError(input, result); enriched != nil {
			return enriched, nil
		}
	}

	return result, nil
}

// enrichParameterError re-frames a target server's parameter rejection with the
// tool's own schema. Returns nil when the failure is not about parameters, so
// ordinary tool errors pass through verbatim.
func (s *Server) enrichParameterError(input execToolArgs, result *mcp.CallToolResult) *mcp.CallToolResult {
	var msg string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			msg += text.Text
		}
	}
	if msg == "" {
		return nil
	}
	enriched := s.registry.EnrichParameterError(input.MCPName, input.ToolName, msg, input.Parameters)
	if enriched == nil {
		return nil
	}
	return errorResult(enriched)
}

// decodeParamsPreservingInts unmarshals a JSON object into map[string]any while
// keeping integers as int64 instead of float64. Numbers that fit an int64
// exactly become int64; everything else stays float64. Nested objects and
// arrays are normalized recursively.
func decodeParamsPreservingInts(raw json.RawMessage) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return normalizeNumbers(m).(map[string]any), nil
}

// normalizeNumbers walks a decoded JSON value and converts json.Number to int64
// when integral (preserving precision beyond 2^53) or float64 otherwise.
func normalizeNumbers(v any) any {
	switch val := v.(type) {
	case map[string]any:
		for k, e := range val {
			val[k] = normalizeNumbers(e)
		}
		return val
	case []any:
		for i, e := range val {
			val[i] = normalizeNumbers(e)
		}
		return val
	case json.Number:
		if i, err := val.Int64(); err == nil {
			return i
		}
		if f, err := val.Float64(); err == nil {
			return f
		}
		return val.String()
	default:
		return v
	}
}

func (s *Server) wrapRunSlop(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input RunSlopInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleRunSlop(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

func (s *Server) wrapManageMCPs(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input ManageMCPsInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleManageMCPs(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

func (s *Server) wrapAuthMCP(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input AuthMCPInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleAuthMCP(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

func (s *Server) wrapGetMetadata(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input GetMetadataInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleGetMetadata(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

func (s *Server) wrapSlopReference(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input SlopReferenceInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleSlopReference(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

func (s *Server) wrapSlopHelp(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input SlopHelpInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleSlopHelp(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

func (s *Server) wrapAgntWatch(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input AgntWatchInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	// Protect against clients probing the internal override field.
	input.AgntBinary = ""

	_, output, err := s.handleAgntWatch(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

func (s *Server) wrapCustomizeTools(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	args, err := callToolArguments(req)
	if err != nil {
		return errorResult(err), nil
	}
	var input CustomizeToolsInput
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Errorf("invalid parameters: %w", err)), nil
	}

	_, output, err := s.handleCustomizeTools(ctx, req, input)
	if err != nil {
		return errorResult(err), nil
	}

	return toCallToolResult(output)
}

// detectWrongParametersKey inspects raw execute_tool arguments for common
// typos used in place of the canonical `parameters` field. Returns the
// offending key and true when one is present with a non-empty value. Empty
// objects and null values are ignored -- they indicate the caller probably
// sent no params at all, not a typo worth surfacing.
func detectWrongParametersKey(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return "", false
	}
	// Order matters: `arguments` is the most common MCP-native typo, check first.
	for _, k := range []string{"arguments", "args", "input"} {
		v, ok := probe[k]
		if !ok {
			continue
		}
		if isEmptyJSONValue(v) {
			continue
		}
		return k, true
	}
	return "", false
}

// isEmptyJSONValue reports whether a raw JSON value is null, {}, [], or "".
// Whitespace-only payloads are treated as empty.
func isEmptyJSONValue(v json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(v))
	switch trimmed {
	case "", "null", "{}", "[]", `""`:
		return true
	}
	return false
}

// errorResult creates an error CallToolResult.
func errorResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError: true,
		Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
	}
}

// toCallToolResult converts any output to a CallToolResult with JSON text content.
func toCallToolResult(output any) (*mcp.CallToolResult, error) {
	data, err := json.Marshal(output)
	if err != nil {
		return errorResult(err), nil
	}

	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(data)}},
	}, nil
}
