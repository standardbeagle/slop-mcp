package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/registry"
)

// pingMCP serves one tool, ping. Every request waits until the gate opens, and is
// refused as one of an unknown session once gone is set.
func pingMCP(t *testing.T, name string, gate <-chan struct{}, gone *atomic.Bool) config.MCPConfig {
	t.Helper()
	server := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "ping", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gone != nil && gone.Load() {
			http.Error(w, "session not found", http.StatusNotFound)
			return
		}
		// The server sees that a client has gone only after the body was read.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		select {
		case <-gate:
			handler.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(ts.Close)
	return config.MCPConfig{Name: name, Type: "http", URL: ts.URL}
}

// searchServer closes its connections before the servers made earlier, which wait
// for them.
func searchServer(t *testing.T, tools ...registry.ToolInfo) *Server {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // connecting writes the tool cache
	s := mockServer(tools)
	t.Cleanup(func() { _ = s.registry.Close() })
	return s
}

func startConnecting(t *testing.T, s *Server, cfg config.MCPConfig) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.registry.Connect(ctx, cfg) }()
	t.Cleanup(func() { cancel(); <-done })
	require.Eventually(t, func() bool { return s.registry.GetState(cfg.Name) == registry.StateConnecting },
		5*time.Second, time.Millisecond)
}

// The first search of a session comes while the servers are still connecting. It
// answers with the first one that has a match and does not wait for the rest.
func TestSearchTools_WaitsForAConnectingServer(t *testing.T) {
	open := make(chan struct{})
	web, hung := pingMCP(t, "web", open, nil), pingMCP(t, "hung", nil, nil)
	s := searchServer(t)
	startConnecting(t, s, web)
	startConnecting(t, s, hung)
	time.AfterFunc(100*time.Millisecond, func() { close(open) })

	_, out, err := s.handleSearchTools(context.Background(), nil, SearchToolsInput{Query: "ping"})
	require.NoError(t, err)
	require.Len(t, out.Tools, 1, out.Hint)
	assert.Equal(t, "web", out.Tools[0].MCPName)
	assert.Equal(t, registry.StateConnecting, s.registry.GetState("hung"))
}

func TestSearchTools_DoesNotWaitWhenItCannotHelp(t *testing.T) {
	hung := pingMCP(t, "hung", nil, nil)
	s := searchServer(t, registry.ToolInfo{Name: "tool_one"})
	startConnecting(t, s, hung)

	for _, input := range []SearchToolsInput{{Query: "tool_one"}, {Query: "zzz", MCPName: "test-mcp"}} {
		start := time.Now()
		_, _, err := s.handleSearchTools(context.Background(), nil, input)
		require.NoError(t, err)
		assert.Less(t, time.Since(start), searchWait/2, "%+v", input)
	}

	// Without a match it does wait, but no longer than the client does.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, out, err := s.handleSearchTools(ctx, nil, SearchToolsInput{Query: "zzz"})
	require.NoError(t, err)
	assert.Contains(t, out.Hint, "hung (tools not known: connecting")
	assert.Contains(t, out.Hint, "in a moment")
}

// Its known tools were searched, so the hint must not say they are unknown.
func TestSearchTools_HintCountsTheToolsOfALostServer(t *testing.T) {
	open := make(chan struct{})
	close(open)
	var gone atomic.Bool
	web := pingMCP(t, "web", open, &gone)
	s := searchServer(t)
	ctx := context.Background()
	require.NoError(t, s.registry.Connect(ctx, web))
	gone.Store(true)
	_, err := s.registry.ExecuteTool(ctx, "web", "ping", nil)
	require.Error(t, err)
	require.Equal(t, registry.StateError, s.registry.GetState("web"))

	_, out, err := s.handleSearchTools(ctx, nil, SearchToolsInput{Query: "zzz"})
	require.NoError(t, err)
	assert.Contains(t, out.Hint, "web (1 tools)")
	assert.NotContains(t, out.Hint, "not known")
}
