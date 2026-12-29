package server

import (
	"context"
	"sort"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// instructionTools is how many tool names of an MCP the instructions give.
	instructionTools = 6
	// maxInstructions bounds the instructions in bytes; clients cut long ones.
	maxInstructions = 3000
)

const howToCall = "To use one: search_tools with one to three words. Each hit shows its arguments. " +
	"Then execute_tool. For three or more calls, or to count, sum or filter answers, write one run_slop script."

const howToCallDirectly = "Their tools are listed here as server__tool: call them like any other. " +
	"For three or more calls, or to count, sum or filter answers, write one run_slop script, which calls them as server.tool(name: value)."

// addInstructions answers initialize with what is behind this server. A client
// that defers tool definitions shows a model little else, and "search_tools" alone
// does not say that tickets or browsers can be found there. It is worked out per
// session, as the cached tool lists are loaded after the server is made.
func (s *Server) addInstructions() {
	s.mcpServer.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, req)
			if init, ok := result.(*mcp.InitializeResult); ok && err == nil {
				init.Instructions = s.instructions()
			}
			return result, err
		}
	})
}

// instructions names the MCPs with some of their tools, and how to call one.
// Tool names are left out where they would make it too long.
func (s *Server) instructions() string {
	mcps := s.registry.List()
	if len(mcps) == 0 {
		return ""
	}
	names := make([]string, len(mcps))
	for i, status := range mcps {
		names[i] = status.Name
	}
	sort.Strings(names)

	entries := make([]string, len(names))
	for i, name := range names {
		entries[i] = name
		tools := s.registry.SearchTools("", name)
		if len(tools) == 0 {
			continue
		}
		var shown []string
		for _, tool := range tools[:min(len(tools), instructionTools)] {
			shown = append(shown, tool.Name)
		}
		if len(tools) > instructionTools {
			shown = append(shown, "...")
		}
		entries[i] = name + " (" + strings.Join(shown, ", ") + ")"
	}
	text := s.instructionText(strings.Join(entries, "; "))
	if len(text) > maxInstructions {
		text = s.instructionText(strings.Join(names, ", "))
	}
	return text
}

func (s *Server) instructionText(mcps string) string {
	how := howToCall
	if s.directTools != nil {
		how = howToCallDirectly
	}
	return "MCP servers behind this one: " + mcps + ".\n" + how
}
