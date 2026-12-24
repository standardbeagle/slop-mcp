package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/registry"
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

func TestGetMetadata_ReconnectsALostSession(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // connecting writes the tool cache
	newHandler := func() http.Handler {
		server := mcp.NewServer(&mcp.Implementation{Name: "web", Version: "1"}, nil)
		server.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
		return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	}
	var current atomic.Value
	current.Store(newHandler())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		current.Load().(http.Handler).ServeHTTP(w, r)
	}))
	defer ts.Close()

	s := preflightServer()
	defer s.registry.Close()
	ctx := context.Background()
	require.NoError(t, s.registry.Connect(ctx, config.MCPConfig{Name: "web", Type: "http", URL: ts.URL}))
	current.Store(newHandler()) // a restart: the session is unknown now
	_, err := s.registry.ExecuteTool(ctx, "web", "ping", nil)
	require.Error(t, err)
	require.Equal(t, registry.StateError, s.registry.GetState("web"))

	_, out, err := s.handleGetMetadata(ctx, &mcp.CallToolRequest{}, GetMetadataInput{MCPName: "web"})
	require.NoError(t, err)
	require.Len(t, out.Metadata, 1)
	assert.Equal(t, registry.StateConnected, out.Metadata[0].State)
	assert.Len(t, out.Metadata[0].Tools, 1)
}
