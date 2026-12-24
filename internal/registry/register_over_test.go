package registry

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// Registering a config that does not work must not cost the user the MCP they
// have under that name.
func TestConnect_ABadConfigKeepsTheWorkingServer(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	good := fakeMCP(t, "srv", "serve", "")
	require.NoError(t, r.Connect(context.Background(), good))

	require.Error(t, r.Connect(context.Background(), fakeMCP(t, "srv", "fail", "")))

	assert.Equal(t, StateConnected, r.GetState("srv"))
	_, err := r.ExecuteTool(context.Background(), "srv", "new_tool", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"new_tool"}, toolNames(r, "srv"))

	// A later reconnect uses the config that works.
	require.NoError(t, r.Reconnect(context.Background(), "srv"))
}

func TestConnect_ABadConfigKeepsACachedServer(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	good := fakeMCP(t, "srv", "serve", "")
	r.SetCached(good, []ToolInfo{{Name: "new_tool", MCPName: "srv"}})

	require.Error(t, r.Connect(context.Background(), fakeMCP(t, "srv", "fail", "")))

	assert.Equal(t, StateCached, r.GetState("srv"))
	_, err := r.ExecuteTool(context.Background(), "srv", "new_tool", nil)
	require.NoError(t, err)
}

// The new server may take its time, or never answer. Calls to the MCP go on
// until it has.
func TestConnect_CallsGoOnWhileAReplacementStarts(t *testing.T) {
	replacement, attempts, answer := startingServer(t)
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	require.NoError(t, r.Connect(context.Background(), fakeMCP(t, "srv", "serve", "")))

	done := make(chan error, 1)
	go func() { done <- r.Connect(context.Background(), replacement) }()
	receive(t, attempts, "the replacement is not started")
	got := receive(t, callInBackground(r, "srv", "new_tool"), "the call waits for the replacement")
	require.NoError(t, got.err)
	close(answer)
	require.ErrorContains(t, receive(t, done, "the replacement does not end"), "stays as it was")
	assert.Equal(t, StateConnected, r.GetState("srv"))
}

// A server that connects and then does not list its tools would leave the MCP
// with the tools of the old one.
func TestConnect_AServerWithoutItsListReplacesNothing(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	require.NoError(t, r.Connect(context.Background(), fakeMCP(t, "srv", "serve", "")))

	require.ErrorContains(t, r.Connect(context.Background(), withoutList(t, pingServer())), "no list today")

	_, err := r.ExecuteTool(context.Background(), "srv", "new_tool", nil)
	require.NoError(t, err)
}

// A server that never claimed to have tools may refuse to list them. It must
// not pass for the owner of the old server's.
func TestConnect_AServerWithoutToolsInheritsNone(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	require.NoError(t, r.Connect(context.Background(), fakeMCP(t, "srv", "serve", "")))
	noTools := mcp.NewServer(&mcp.Implementation{Name: "srv", Version: "1"}, &mcp.ServerOptions{HasPrompts: true})

	require.NoError(t, r.Connect(context.Background(), withoutList(t, noTools)))

	assert.Empty(t, toolNames(r, "srv"))
}

// withoutList serves the server over HTTP and fails its tools/list.
func withoutList(t *testing.T, server *mcp.Server) config.MCPConfig {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				return nil, errors.New("no list today")
			}
			return next(ctx, method, req)
		}
	})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(srv.Close)
	return config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL}
}

func TestConnect_AGoodConfigReplacesTheServer(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	connectHangingServer(t, r, "srv")
	r.mu.RLock()
	old := r.connections["srv"]
	r.mu.RUnlock()

	// Holding up the index keeps the new session from its place.
	r.rebuildMu.Lock()
	unlock := sync.OnceFunc(r.rebuildMu.Unlock)
	defer unlock()
	done := make(chan error, 1)
	replacement := fakeMCP(t, "srv", "serve", "")
	go func() { done <- r.Connect(context.Background(), replacement) }()
	require.Eventually(t, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return len(r.tools["srv"]) == 1 && r.tools["srv"][0].Name == "new_tool"
	}, 20*time.Second, time.Millisecond)
	assert.Equal(t, StateConnecting, r.GetState("srv"), "a call would be checked against tools its session does not have")
	call := callInBackground(r, "srv", "new_tool")
	unlock()
	require.NoError(t, receive(t, done, "the replacement does not end"))
	require.NoError(t, receive(t, call, "the call got no answer").err)
	assert.Equal(t, []string{"new_tool"}, toolNames(r, "srv"))
	r.mu.RLock()
	defer r.mu.RUnlock()
	assert.NotSame(t, old, r.connections["srv"])
	assert.Equal(t, StateConnected, r.states["srv"].state)
}
