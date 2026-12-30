package server

import (
	"context"
	"maps"
	"reflect"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/registry"
)

// directTools lists the tools behind this server as its own, named mcp__tool, for
// clients that load tool definitions on demand: their search takes the place of
// search_tools. Any other client would get every definition at once.
type directTools struct {
	mu     sync.Mutex
	listed map[string]registry.ToolInfo // by the name the client sees
}

// NewWithDirectTools creates a new Server from a config struct that lists the
// tools behind it as its own, in place of search_tools, get_metadata and
// execute_tool.
func NewWithDirectTools(cfg *config.Config) (*Server, error) {
	return newServer(cfg, &directTools{})
}

// syncDirectTools brings the listed tools in line with the known ones. The SDK
// tells the clients if that changed something.
func (s *Server) syncDirectTools() {
	s.directTools.mu.Lock()
	defer s.directTools.mu.Unlock()

	// Read under the lock: of two changes at once, the later sync sees both.
	known := make(map[string]registry.ToolInfo)
	for _, tool := range s.findTools(SearchToolsInput{}) {
		name := tool.MCPName + "__" + tool.Name
		if other, taken := known[name]; taken {
			s.logger.Warn("two tools have the same name, the second is not listed",
				"name", name, "mcp_name", tool.MCPName, "listed_mcp_name", other.MCPName)
			continue
		}
		known[name] = s.asListed(tool)
	}

	var gone []string
	for name := range s.directTools.listed {
		if _, ok := known[name]; !ok {
			gone = append(gone, name)
		}
	}
	s.mcpServer.RemoveTools(gone...)
	for name, tool := range known {
		if old, ok := s.directTools.listed[name]; ok && reflect.DeepEqual(old, tool) {
			continue
		}
		s.mcpServer.AddTool(
			&mcp.Tool{Name: name, Description: tool.Description, InputSchema: tool.InputSchema, Annotations: tool.Annotations},
			s.directToolHandler(tool.MCPName, tool.Name),
		)
	}
	s.directTools.listed = known
}

// asListed applies the overrides of a tool, and gives it the object schema that
// the protocol asks for if the MCP did not.
func (s *Server) asListed(tool registry.ToolInfo) registry.ToolInfo {
	if override := s.overrideFor(tool.MCPName, tool.Name, "", nil); override.HasOverride {
		tool.Description = override.Description
		tool.InputSchema = withParamDescs(tool.InputSchema, override.Params)
	}
	if tool.InputSchema["type"] != "object" {
		schema := map[string]any{}
		maps.Copy(schema, tool.InputSchema)
		schema["type"] = "object"
		tool.InputSchema = schema
	}
	return tool
}

func (s *Server) directToolHandler(mcpName, toolName string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := callToolArguments(req)
		if err != nil {
			return errorResult(err), nil
		}
		return s.callTool(ctx, req, execToolArgs{MCPName: mcpName, ToolName: toolName, Parameters: args})
	}
}
