package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// lostServer registers an MCP whose connection was lost just now.
func lostServer(r *Registry, cfg config.MCPConfig) {
	r.SetConfigured(cfg)
	r.mu.Lock()
	r.states[cfg.Name].state = StateError
	r.states[cfg.Name].err = errSessionEnded
	r.mu.Unlock()
}

// reconnectInBackground starts the reconnect loop. waiting hears when it begins
// a delay, which lasts until the test sends to goOn.
func reconnectInBackground(ctx context.Context, r *Registry, name string, retries int) (waiting <-chan int, goOn chan<- struct{}, done <-chan error) {
	delays, resume, ended := make(chan int), make(chan struct{}), make(chan error, 1)
	r.backoff = func(attempt int) time.Duration {
		select {
		case delays <- attempt:
		case <-ctx.Done():
			return 0
		}
		select {
		case <-resume:
		case <-ctx.Done():
		}
		return 0
	}
	go func() { ended <- r.ReconnectWithBackoff(ctx, name, retries) }()
	return delays, resume, ended
}

// The delay can last a minute, and the server may be back long before. A call
// has to connect it, and the loop must then leave that session alone.
func TestBackgroundReconnect_ACallConnectsDuringTheDelay(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	lostServer(r, fakeMCP(t, "srv", "serve", ""))
	waiting, goOn, done := reconnectInBackground(context.Background(), r, "srv", 3)
	receive(t, waiting, "the loop does not start")

	got := receive(t, callInBackground(r, "srv", "new_tool"), "the call waits for the delay")
	require.NoError(t, got.err)
	r.mu.RLock()
	conn := r.connections["srv"]
	r.mu.RUnlock()

	goOn <- struct{}{}
	require.NoError(t, receive(t, done, "the loop does not end"))
	assert.Equal(t, StateConnected, r.GetState("srv"))
	r.mu.RLock()
	defer r.mu.RUnlock()
	assert.Same(t, conn, r.connections["srv"])
}

// After a failed attempt a call is told why, and does not add an attempt.
func TestBackgroundReconnect_ACallHearsWhyItFailed(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	lostServer(r, config.MCPConfig{Name: "srv", Type: "stdio", Command: "/nonexistent-slop-mcp-test-binary"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	waiting, goOn, done := reconnectInBackground(ctx, r, "srv", 3)
	receive(t, waiting, "the loop does not start")
	goOn <- struct{}{}
	receive(t, waiting, "no second attempt")

	got := receive(t, callInBackground(r, "srv", "new_tool"), "the call waits for the delay")
	assert.ErrorContains(t, got.err, "nonexistent-slop-mcp-test-binary")
	assert.Equal(t, StateReconnecting, r.GetState("srv"))
	assert.Equal(t, 1, r.GetReconnectAttempts("srv"))
	assert.Contains(t, r.Status()[0].Error, "nonexistent-slop-mcp-test-binary")
	assert.Contains(t, r.GetMetadata(ctx)[0].Error, "nonexistent-slop-mcp-test-binary")

	// Nobody reconnects it any more, so it must not say so.
	cancel()
	require.ErrorIs(t, receive(t, done, "the loop does not end"), context.Canceled)
	assert.Equal(t, StateError, r.GetState("srv"))
}

func TestBackgroundReconnect_StopsWhenALoginIsNeeded(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no token", http.StatusUnauthorized)
	}))
	defer srv.Close()
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	r.backoff = func(int) time.Duration { return 0 }
	lostServer(r, config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL})

	require.ErrorContains(t, r.ReconnectWithBackoff(context.Background(), "srv", 3), "authentication required")
	assert.Equal(t, StateNeedsAuth, r.GetState("srv"))
	assert.Equal(t, 1, r.GetReconnectAttempts("srv"))
}

// The health check found an error; by the time the loop has its turn, a call has
// found out that a login is needed, or the user has disconnected the MCP.
func TestBackgroundReconnect_DoesNotStartTooLate(t *testing.T) {
	for _, state := range []MCPState{StateNeedsAuth, StateDisconnected} {
		r, _ := newTestRegistryWithCache(t)
		cfg := fakeMCP(t, "srv", "serve", "")
		lostServer(r, cfg)
		r.mu.Lock()
		r.states["srv"].state = state
		r.mu.Unlock()
		r.backoff = func(int) time.Duration { return 0 }
		require.ErrorContains(t, r.ReconnectWithBackoff(context.Background(), "srv", 1), string(state))
		assert.Equal(t, state, r.GetState("srv"))
	}
}

func TestBackgroundReconnect_StopsWhenTheMCPIsUnregistered(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	lostServer(r, fakeMCP(t, "srv", "serve", ""))
	waiting, goOn, done := reconnectInBackground(context.Background(), r, "srv", 3)
	receive(t, waiting, "the loop does not start")

	unregistered := make(chan error, 1)
	go func() { unregistered <- r.Unregister(context.Background(), "srv") }()
	require.NoError(t, receive(t, unregistered, "unregistering waits for the delay"))
	goOn <- struct{}{}
	require.Error(t, receive(t, done, "the loop does not end"))
	assert.False(t, r.HasMCP("srv"))
}

// Closing the old session can take 15 s. EnsureConnected waits for an MCP that
// is connecting and refuses one that is disconnected.
func TestReconnect_IsConnectingWhileTheOldSessionCloses(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	release := make(chan struct{})
	closing := connectSlowServer(t, r, "srv", release)
	r.mu.Lock()
	r.states["srv"].config = fakeMCP(t, "srv", "serve", "")
	r.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- r.Reconnect(context.Background(), "srv") }()
	receive(t, closing, "the old session is not closed")
	assert.Equal(t, StateConnecting, r.GetState("srv"))
	call := callInBackground(r, "srv", "new_tool")
	close(release)
	require.NoError(t, receive(t, done, "the reconnect does not end"))
	require.NoError(t, receive(t, call, "the call does not end").err)
}
