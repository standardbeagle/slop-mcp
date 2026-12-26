package registry

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// startingServer is an MCP server that is still starting: it reports each
// connection attempt and answers when the test says so, with a failure.
func startingServer(t *testing.T) (cfg config.MCPConfig, attempts chan struct{}, answer chan struct{}) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	attempts, answer = make(chan struct{}, 16), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		if !bytes.Contains(body, []byte(`"initialize"`)) {
			w.WriteHeader(http.StatusAccepted) // such as the client's note that it cancelled
			return
		}
		attempts <- struct{}{}
		select {
		case <-answer:
		case <-req.Context().Done():
		}
		http.Error(w, "broken", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL, Timeout: "20s"}, attempts, answer
}

func TestEnsureConnected_CancelIsNotAServerFailure(t *testing.T) {
	for _, state := range []MCPState{StateConfigured, StateCached} {
		t.Run(string(state), func(t *testing.T) {
			cfg, attempts, answer := startingServer(t)
			r, _ := newTestRegistryWithCache(t)
			defer r.Close()
			if state == StateCached {
				r.SetCached(cfg, []ToolInfo{{Name: "tool", MCPName: "srv"}})
			} else {
				r.SetConfigured(cfg)
			}

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- r.EnsureConnected(ctx, "srv") }()
			<-attempts // the server is starting
			cancel()   // the caller gives up
			require.Error(t, <-done)

			assert.Equal(t, state, r.GetState("srv"))
			if state == StateCached {
				assert.Equal(t, []string{"tool"}, toolNames(r, "srv"), "the cached tools are still offered")
			}

			// The next caller reaches the server, and its answer does count.
			close(answer)
			require.Error(t, r.EnsureConnected(context.Background(), "srv"))
			assert.NotEmpty(t, attempts, "the next caller was refused without asking the server")
			assert.Equal(t, StateError, r.GetState("srv"))
		})
	}
}

// A reconnect starts from "disconnected", which it caused itself, or, after a
// login, from "needs auth". No call connects from those states, so giving up
// must not leave the MCP there.
func TestReconnect_CancelLeavesItConnectable(t *testing.T) {
	for _, before := range []MCPState{StateDisconnected, StateNeedsAuth} {
		t.Run(string(before), func(t *testing.T) { cancelledReconnect(t, before) })
	}
}

func cancelledReconnect(t *testing.T, before MCPState) {
	cfg, attempts, answer := startingServer(t)
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	r.SetConfigured(cfg)
	r.mu.Lock()
	r.states["srv"].state = before
	r.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Reconnect(ctx, "srv") }()
	<-attempts
	cancel()
	require.Error(t, <-done)

	assert.Equal(t, StateConfigured, r.GetState("srv"))
	close(answer)
	require.Error(t, r.EnsureConnected(context.Background(), "srv"))
	assert.NotEmpty(t, attempts, "the next caller was refused without asking the server")
}

// The caller gives up when the server has connected and is listing its tools.
// Keeping that session would leave the MCP connected without any tools. The
// server does not answer the session's end either, which must hold up nobody.
func TestEnsureConnected_CancelDuringToolList(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	listing := make(chan struct{})
	var once sync.Once
	server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "tool", Description: "d"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				first := false
				once.Do(func() { first = true })
				if first {
					close(listing)
					<-ctx.Done()
					return nil, ctx.Err()
				}
			}
			return next(ctx, method, req)
		}
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	testOver := make(chan struct{})
	ending := make(chan struct{})
	var onceDelete sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodDelete {
			first := false
			onceDelete.Do(func() { first = true })
			if first {
				close(ending)
				<-testOver
			}
		}
		handler.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(testOver) })
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	r.SetConfigured(config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL, Timeout: "20s"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.EnsureConnected(ctx, "srv") }()
	<-listing
	cancel()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("the cancelled call waits for the server to end the session")
	}
	assert.Equal(t, StateConfigured, r.GetState("srv"))
	<-ending

	require.NoError(t, r.EnsureConnected(context.Background(), "srv"))
	assert.Equal(t, []string{"tool"}, toolNames(r, "srv"))
}

// A server that does not answer in the time its caller had did fail.
func TestConnect_DeadlineIsAFailure(t *testing.T) {
	cfg, _, answer := startingServer(t)
	close(answer)
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	r.SetConfigured(cfg)
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()

	require.Error(t, r.connectLocked(ctx, cfg))
	assert.Equal(t, StateError, r.GetState("srv"))
}

// There is no process to end, so Close does not wait for a server on the
// network to hear that nobody waits for it any more.
func TestClose_DoesNotWaitForAnHTTPServerThatIsConnecting(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	asked, testOver := make(chan struct{}, 16), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		asked <- struct{}{}
		<-testOver // answers nothing, not even the end of the session
	}))
	t.Cleanup(srv.Close)
	r, _ := newTestRegistryWithCache(t)
	r.SetConfigured(config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL, Timeout: "20s"})
	connected := make(chan error, 1)
	go func() { connected <- r.EnsureConnected(context.Background(), "srv") }()
	receive(t, asked, "the server was not asked")

	require.NoError(t, r.Close())
	select {
	case <-connected:
		t.Error("the attempt was over before Close returned, so this shows nothing")
	default:
	}
	close(testOver)
	require.Error(t, receive(t, connected, "the attempt goes on"))
}
