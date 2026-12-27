package server

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/registry"
)

func TestInstructions_NameTheMCPsAndSomeTools(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s, err := NewFromConfig(&config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var tools []registry.ToolInfo
	for i := range 8 {
		tools = append(tools, registry.ToolInfo{Name: fmt.Sprintf("ticket_%d", i)})
	}
	// Known only after the server is made, as with a cached list.
	s.registry.SetConfigured(config.MCPConfig{Name: "helpdesk", Type: "command", Command: "x"})
	s.registry.SetConfigured(config.MCPConfig{Name: "archive", Type: "command", Command: "x"})
	s.registry.AddToolsForTesting("helpdesk", tools)

	ctx := context.Background()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := s.mcpServer.Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	got := session.InitializeResult().Instructions
	want := "MCP servers behind this one: archive; helpdesk (ticket_0, ticket_1, ticket_2, ticket_3, ticket_4, ticket_5, ...).\n"
	if !strings.HasPrefix(got, want) || !strings.Contains(got, "search_tools") {
		t.Errorf("instructions = %q", got)
	}
}

func TestInstructions_StayShortWithManyMCPs(t *testing.T) {
	s := mockServer(nil)
	if got := s.instructions(); got != "" {
		t.Errorf("no MCP, no instructions; got %q", got)
	}
	// At 34 the list alone is just below the limit, and the whole text above it.
	for i := range 60 {
		if i == 34 {
			if got := s.instructions(); len(got) > maxInstructions || !strings.Contains(got, "mcp-33") {
				t.Errorf("34 MCPs: %d bytes, want at most %d with every MCP", len(got), maxInstructions)
			}
		}
		name := fmt.Sprintf("mcp-%02d", i)
		s.registry.SetConfigured(config.MCPConfig{Name: name})
		s.registry.AddToolsForTesting(name, []registry.ToolInfo{{Name: strings.Repeat("long_tool_name_", 5)}})
	}
	got := s.instructions()
	if len(got) > maxInstructions || !strings.Contains(got, "mcp-59") || strings.Contains(got, "long_tool_name") {
		t.Errorf("want every MCP and no tool names in %d bytes, got %d: %.80q", maxInstructions, len(got), got)
	}
}
