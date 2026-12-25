package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

func addTool(server *mcp.Server, name string) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: "a tool"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
}

// serveHTTP must be called before the registry is made: closing the server waits
// for the registry's event stream, and cleanups run in reverse.
func serveHTTP(t *testing.T, name string, server *mcp.Server) config.MCPConfig {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(srv.Close)
	return config.MCPConfig{Name: name, Type: "http", URL: srv.URL}
}

func TestToolListChanged_ListsTheToolsAgain(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "srv", Version: "1"}, nil)
	addTool(server, "first")
	cfg := serveHTTP(t, "srv", server)
	r, store := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	r.toolSettle = 0
	require.NoError(t, r.Connect(context.Background(), cfg))
	require.Equal(t, []string{"first"}, toolNames(r, "srv"))

	addTool(server, "second")
	require.Eventually(t, func() bool { return len(toolNames(r, "srv")) == 2 }, 20*time.Second, time.Millisecond)
	server.RemoveTools("first")
	require.Eventually(t, func() bool {
		entry, err := store.GetEntry("srv")
		return err == nil && entry != nil && len(entry.Tools) == 1 && entry.Tools[0].Name == "second"
	}, 20*time.Second, time.Millisecond, "the next start would offer the old tools")
	assert.Equal(t, []string{"second"}, toolNames(r, "srv"))
}

// The old version still runs after an upgrade in place. Its list must not pass for
// that of the new version, or nothing lists the tools again at the next start.
func TestToolListChanged_DoesNotHideAnUpgrade(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := fakeMCP(t, "srv", "serve", "")
	program, err := os.ReadFile(cfg.Command)
	require.NoError(t, err)
	cfg.Command = filepath.Join(t.TempDir(), filepath.Base(cfg.Command))
	require.NoError(t, os.WriteFile(cfg.Command, program, 0o755))
	r, store := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	require.NoError(t, r.Connect(context.Background(), cfg))
	r.updateCache("srv")
	entry, err := store.GetEntry("srv")
	require.NoError(t, err)
	require.True(t, entry.Matches(cfg))

	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(cfg.Command, later, later))
	r.mu.RLock()
	conn := r.connections["srv"]
	r.mu.RUnlock()
	r.refreshTools("srv", conn)
	entry, err = store.GetEntry("srv")
	require.NoError(t, err)
	assert.False(t, entry.Matches(cfg))
}

// A listing that fails is no reason to forget the tools there are.
func TestToolListChanged_KeepsTheListWithoutANewOne(t *testing.T) {
	server := pingServer()
	var fails atomic.Bool
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" && fails.Load() {
				return nil, assert.AnError
			}
			return next(ctx, method, req)
		}
	})
	cfg := serveHTTP(t, "srv", server)
	r, _ := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	require.NoError(t, r.Connect(context.Background(), cfg))
	fails.Store(true)

	r.refreshTools("srv", r.connections["srv"])
	assert.Equal(t, []string{"ping"}, toolNames(r, "srv"))
	assert.Equal(t, StateConnected, r.GetState("srv"))
}

// The next call dials instead of failing on a server that is known to be gone.
func TestToolListChanged_DropsAServerThatIsGone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return pingServer() }, nil))
	gone := sync.OnceFunc(func() { srv.CloseClientConnections(); srv.Close() })
	defer gone()
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL}))
	r.mu.RLock()
	conn := r.connections["srv"]
	r.mu.RUnlock()

	gone()
	r.refreshTools("srv", conn)
	assert.Equal(t, StateError, r.GetState("srv"))
	assert.Equal(t, []string{"ping"}, toolNames(r, "srv"), "nothing would lead a caller back to it")
}

// The forced order of models/races/tool-list-race.kdl: the old server's listing
// arrives when the tools of its replacement are in the index already.
func TestToolListChanged_LeavesAReplacementAlone(t *testing.T) {
	server := pingServer()
	var held atomic.Bool
	listing, answer := make(chan struct{}, 1), make(chan struct{})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" && held.Load() {
				listing <- struct{}{}
				<-answer
			}
			return next(ctx, method, req)
		}
	})
	cfg := serveHTTP(t, "srv", server)
	r, _ := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	letAnswer := sync.OnceFunc(func() { close(answer) })
	t.Cleanup(letAnswer)
	require.NoError(t, r.Connect(context.Background(), cfg))
	r.mu.RLock()
	old := r.connections["srv"]
	r.mu.RUnlock()

	held.Store(true)
	refreshed := make(chan struct{})
	go func() { defer close(refreshed); r.refreshTools("srv", old) }()
	receive(t, listing, "the tools are not listed again")

	// Holding up the index keeps the new session from its place.
	r.rebuildMu.Lock()
	unlock := sync.OnceFunc(r.rebuildMu.Unlock)
	defer unlock()
	connected := make(chan error, 1)
	replacement := fakeMCP(t, "srv", "serve", "")
	go func() { connected <- r.Connect(context.Background(), replacement) }()
	require.Eventually(t, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return len(r.tools["srv"]) == 1 && r.tools["srv"][0].Name == "new_tool"
	}, 20*time.Second, time.Millisecond)

	letAnswer()
	time.Sleep(200 * time.Millisecond) // for a refresh that does not wait to do its harm
	unlock()
	require.NoError(t, receive(t, connected, "the replacement does not end"))
	receive(t, refreshed, "the refresh does not end")
	assert.Equal(t, []string{"new_tool"}, toolNames(r, "srv"))
}

// A replacement may take longer than a listing is given, and then fail.
func TestToolListChanged_OutlastsAReplacementThatFails(t *testing.T) {
	server := pingServer()
	cfg := serveHTTP(t, "srv", server)
	cfg.Timeout = "3s"
	r, _ := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	require.NoError(t, r.Connect(context.Background(), cfg))
	r.mu.RLock()
	conn := r.connections["srv"]
	r.mu.RUnlock()

	release, err := r.acquireConnectMu(context.Background(), "srv")
	require.NoError(t, err)
	unlock := sync.OnceFunc(release)
	defer unlock()
	addTool(server, "second")
	time.Sleep(3500 * time.Millisecond)
	assert.Zero(t, conn.calls.activity().running, "waiting for the lock is no call")
	assert.Equal(t, []string{"ping"}, toolNames(r, "srv"))
	unlock()
	require.Eventually(t, func() bool { return len(toolNames(r, "srv")) == 2 }, 20*time.Second, time.Millisecond)
}

// Disconnecting must not wait for a server that does not list its tools.
func TestToolListChanged_EndsWithTheConnection(t *testing.T) {
	listing, hang := make(chan struct{}, 1), make(chan struct{})
	server := pingServer()
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				listing <- struct{}{}
				<-hang
			}
			return next(ctx, method, req)
		}
	})
	r, _ := newTestRegistryWithCache(t)
	connectInMemory(t, r, "srv", server, nil)
	t.Cleanup(func() { close(hang) })
	r.mu.RLock()
	conn := r.connections["srv"]
	r.mu.RUnlock()
	refreshed := make(chan struct{})
	go func() { defer close(refreshed); r.refreshTools("srv", conn) }()
	receive(t, listing, "the tools are not listed")

	disconnected := make(chan error, 1)
	go func() { disconnected <- r.Disconnect(context.Background(), "srv") }()
	require.NoError(t, receive(t, disconnected, "waits for the listing"))
	receive(t, refreshed, "the listing goes on without its server")
}

func TestToolWatch(t *testing.T) {
	var watch toolWatch
	begun, goOn := make(chan struct{}, 10), make(chan struct{})
	refresh := func() { begun <- struct{}{}; <-goOn }

	watch.notify()
	watch.listing()
	watch.installed(500*time.Millisecond, refresh)
	assert.False(t, watch.running, "the connect has listed what changed before")

	idle := func() {
		require.Eventually(t, func() bool {
			watch.mu.Lock()
			defer watch.mu.Unlock()
			return !watch.running
		}, 20*time.Second, time.Millisecond)
	}
	for range 3 {
		watch.notify()
		time.Sleep(20 * time.Millisecond)
	}
	receive(t, begun, "nothing is listed")
	goOn <- struct{}{}
	idle()
	assert.Empty(t, begun, "one listing is enough for those that come close together")

	watch.notify()
	receive(t, begun, "nothing is listed")
	for range 5 {
		watch.notify()
	}
	goOn <- struct{}{}
	receive(t, begun, "what changed during the listing is lost")
	goOn <- struct{}{}
	idle()
	assert.Empty(t, begun, "one listing is enough for what changed during another")

	var early toolWatch
	early.listing()
	early.notify()
	early.installed(0, refresh)
	receive(t, begun, "a change after the connect's listing is lost")
	goOn <- struct{}{}
}
