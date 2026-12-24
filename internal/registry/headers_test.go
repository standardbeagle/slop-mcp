package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// silentServer is an MCP server that sends no headers in answer to a request of
// the given method. held hears of each such request.
func silentServer(t *testing.T, method string) (cfg config.MCPConfig, held <-chan struct{}) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := pingServer()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	requests, over := make(chan struct{}, 16), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == method {
			requests <- struct{}{}
			select {
			case <-over:
			case <-req.Context().Done():
			}
			return
		}
		handler.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		close(over)
		for session := range server.Sessions() {
			_ = session.Close()
		}
	})
	return config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL, Timeout: "20s"}, requests
}

// Connecting waits for the headers of the server's event stream, without
// looking at its own deadline.
func TestStreamable_ConnectsWithoutTheServersStream(t *testing.T) {
	cfg, held := silentServer(t, http.MethodGet)
	r, _ := newTestRegistryWithCache(t)
	r.headerWait = 50 * time.Millisecond
	defer r.Close()

	done := make(chan error, 1)
	go func() { done <- r.Connect(context.Background(), cfg) }()
	receive(t, held, "the stream is not asked for")
	require.NoError(t, receive(t, done, "connecting waits for the stream"))

	got := receive(t, callInBackground(r, "srv", "ping"), "the call does not end")
	require.NoError(t, got.err)
	assert.Equal(t, "pong", got.value)
}

func TestStreamable_DisconnectsWithoutAnAnswer(t *testing.T) {
	cfg, held := silentServer(t, http.MethodDelete)
	r, _ := newTestRegistryWithCache(t)
	r.headerWait = 50 * time.Millisecond
	require.NoError(t, r.Connect(context.Background(), cfg))
	r.mu.RLock()
	conn := r.connections["srv"]
	r.mu.RUnlock()

	done := make(chan error, 1)
	go func() { done <- conn.session.Close() }()
	receive(t, held, "the session is not ended")
	require.ErrorContains(t, receive(t, done, "closing waits for the server"), "no answer to DELETE")
}

func TestHeaderWait_StaysWithinTheTimeout(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	assert.Equal(t, 5*time.Second, r.headerWaitFor(config.MCPConfig{}))
	assert.Equal(t, time.Second, r.headerWaitFor(config.MCPConfig{Timeout: "2s"}))
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// Only the wait for the headers of the first stream is bounded. A stream stays
// open, a tool call may take longer, and nothing waits for a resumed stream.
func TestHeaderTimeout_LeavesStreamsAndCallsAlone(t *testing.T) {
	var sent *http.Request
	transport := &headerTimeout{wait: time.Minute, base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent = req
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	roundTrip := func(method, lastEvent string) (req *http.Request, resp *http.Response) {
		req = httptest.NewRequest(method, "/", nil)
		if lastEvent != "" {
			req.Header.Set("Last-Event-ID", lastEvent)
		}
		resp, err := transport.RoundTrip(req)
		require.NoError(t, err)
		return req, resp
	}

	req, _ := roundTrip(http.MethodPost, "")
	assert.Same(t, req, sent, "a call is bounded")
	req, _ = roundTrip(http.MethodGet, "7")
	assert.Same(t, req, sent, "the stream of a call is bounded")

	req, resp := roundTrip(http.MethodGet, "")
	assert.NotSame(t, req, sent, "the first stream is not bounded")
	require.NoError(t, sent.Context().Err(), "the stream ended with its headers")
	require.NoError(t, resp.Body.Close())
	require.Error(t, sent.Context().Err(), "the closed stream leaves its context behind")

	req, _ = roundTrip(http.MethodGet, "")
	assert.Same(t, req, sent, "a resumed stream is bounded")
}
