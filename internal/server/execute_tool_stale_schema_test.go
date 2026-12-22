package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// A cached schema that asks for a parameter the upgraded server no longer has
// must not block the call: the check connects and looks again.
func TestWrapExecuteTool_StaleSchemaIsRenewedBeforeRejecting(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // connecting writes the tool cache
	upgraded := mcp.NewServer(&mcp.Implementation{Name: "upgraded", Version: "2"}, nil)
	upgraded.AddTool(&mcp.Tool{Name: "task_update", InputSchema: map[string]any{
		"type":       "object",
		"properties": map[string]any{"id": map[string]any{"type": "string"}},
		"required":   []any{"id"},
	}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "updated"}}}, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upgraded }, nil))
	defer ts.Close()

	s := preflightServer() // knows the old schema, where "version" is required
	defer s.registry.Close()
	s.registry.SetConfigured(config.MCPConfig{Name: "test-mcp", Type: "http", URL: ts.URL})

	result := callExecuteTool(t, s, `{"id":"01A"}`)
	assert.False(t, result.IsError, "%+v", result.Content)
}
