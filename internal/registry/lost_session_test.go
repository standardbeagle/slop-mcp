package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// A restarted HTTP server answers 404 "session not found" to the old session ID.
// That is a lost session, not a missing tool, and the next call opens a new one.
func TestLostSession_HTTPServerRestart(t *testing.T) {
	newHandler := func() http.Handler {
		server := pingServer()
		// The client does not end a session the server no longer knows.
		t.Cleanup(func() {
			for session := range server.Sessions() {
				_ = session.Close()
			}
		})
		return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	}
	var current atomic.Value
	current.Store(newHandler())
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		current.Load().(http.Handler).ServeHTTP(w, req)
	}))
	defer ts.Close()

	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "web", Type: "http", URL: ts.URL}))

	current.Store(newHandler())

	_, err := r.ExecuteTool(context.Background(), "web", "ping", nil)
	require.ErrorIs(t, err, mcp.ErrSessionMissing)
	require.ErrorContains(t, err, "connection lost calling tool 'ping'")

	result, err := r.ExecuteTool(context.Background(), "web", "ping", nil)
	require.NoError(t, err)
	assert.Equal(t, "pong", result)
	assert.Equal(t, StateConnected, r.GetState("web"))
}

func TestLostSession_ServerDiedWhileIdle(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	require.NoError(t, r.Connect(context.Background(), fakeMCP(t, "idle", "serve", "")))

	r.mu.RLock()
	conn := r.connections["idle"]
	r.mu.RUnlock()
	require.NoError(t, conn.transport.(*mcp.CommandTransport).Command.Process.Kill())
	select {
	case <-conn.ended:
	case <-time.After(30 * time.Second):
		t.Fatal("the session did not end with its server")
	}

	_, err := r.ExecuteTool(context.Background(), "idle", "new_tool", nil)
	require.NoError(t, err)
	assert.Equal(t, StateConnected, r.GetState("idle"))
}

// A server that crashes in a call may have done its work: that call is not
// repeated. The one after it dials at once instead of waiting out
// ErrorRetryInterval, and the tools stay findable in between.
func TestLostSession_CrashInACall(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	cfg := fakeMCP(t, "crasher", "serve", "")
	calls := filepath.Join(t.TempDir(), "calls")
	cfg.Env["SLOP_TEST_MCP_CRASH"] = "1"
	cfg.Env["SLOP_TEST_MCP_CALLS"] = calls
	require.NoError(t, r.Connect(context.Background(), cfg))

	for i := range 2 {
		_, err := r.ExecuteTool(context.Background(), "crasher", "new_tool", nil)
		require.ErrorContains(t, err, "connection lost calling tool 'new_tool'")
		ran, err := os.ReadFile(calls)
		require.NoError(t, err)
		assert.Len(t, ran, i+1, "each call reached the server exactly once")
		assert.Equal(t, StateError, r.GetState("crasher"))
		assert.Equal(t, []string{"new_tool"}, toolNames(r, "crasher"))
		metadata := r.GetMetadata(context.Background())
		require.Len(t, metadata, 1)
		assert.Len(t, metadata[0].Tools, 1)
		assert.NotEmpty(t, metadata[0].Error)
	}
}

// A call that fails on a session already replaced must leave the new one alone.
func TestMarkConnectionFailed_IgnoresAReplacedConnection(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	cfg := config.MCPConfig{Name: "m", Type: "stdio", Command: "x"}
	installFakeConnection(r, cfg, true)

	r.markConnectionFailed(context.Background(), "m", &mcpConnection{config: cfg}, assert.AnError)

	assert.Equal(t, StateConnected, r.GetState("m"))
	assert.Len(t, r.GetConfigs(), 1)
}

// The background reconnect may get its turn only after a call has reconnected
// the server; it must not replace that session.
func TestReconnectWithBackoff_LeavesALiveSessionAlone(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	cfg := config.MCPConfig{Name: "m", Type: "stdio", Command: "/nonexistent-slop-mcp-test-binary"}
	installFakeConnection(r, cfg, true)

	require.NoError(t, r.ReconnectWithBackoff(context.Background(), "m", 1))
	assert.Equal(t, StateConnected, r.GetState("m"))
}

// indexWatch is an OverrideProvider that records the state an MCP is in when its
// tool first gets into the index.
type indexWatch struct {
	r     *Registry
	tool  string
	state MCPState
}

func (w *indexWatch) OverrideFor(mcpName, toolName string) (string, map[string]string, string, bool) {
	if toolName == w.tool && w.state == "" {
		w.state = w.r.GetState(mcpName)
	}
	return "", nil, "", false
}

func (*indexWatch) CustomTools() []CustomToolDecl { return nil }

// A call that finds an MCP connected is checked against the index, so the tools
// of the new session have to be in it by then.
func TestConnect_IndexesToolsBeforeTheSessionIsSeen(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	watch := &indexWatch{r: r, tool: "new_tool"}
	r.SetOverrideProvider(watch)

	require.NoError(t, r.Connect(context.Background(), fakeMCP(t, "m", "serve", "")))
	assert.Equal(t, StateConnecting, watch.state)
	assert.Equal(t, []string{"new_tool"}, toolNames(r, "m"))
}

// A server that reconnected without giving its tool list leaves the old one in
// place. No call may be refused on it, or none would ever get through.
func TestPreflight_IgnoresASchemaTheSessionDidNotConfirm(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.AddToolsForTesting("m", []ToolInfo{{Name: "t", MCPName: "m", InputSchema: map[string]any{
		"properties": map[string]any{"version": map[string]any{"type": "integer"}},
		"required":   []any{"version"},
	}}})
	cfg := config.MCPConfig{Name: "m", Type: "stdio", Command: "x"}

	installFakeConnection(r, cfg, true)
	require.Error(t, r.PreflightParameters("m", "t", []byte(`{}`)))
	installFakeConnection(r, cfg, false)
	require.NoError(t, r.PreflightParameters("m", "t", []byte(`{}`)))
}
