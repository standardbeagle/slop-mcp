package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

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

// Reconnect drops the session first. Giving up then must not leave the MCP
// disconnected, a state no call connects from.
func TestReconnect_CancelLeavesItConnectable(t *testing.T) {
	cfg, attempts, answer := startingServer(t)
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	r.SetConfigured(cfg)
	r.mu.Lock()
	r.states["srv"].state = StateDisconnected // as Reconnect's own disconnect leaves it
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
