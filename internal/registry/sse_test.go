package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// pingServer is an MCP server with one tool, ping, that answers "pong".
func pingServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "ping-server", Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "ping", Description: "answers pong"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "pong"}}}, nil, nil
		})
	return s
}

// streamContext records the context the client opens its event stream with.
type streamContext struct {
	base http.RoundTripper
	ctx  context.Context
}

func (s *streamContext) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet {
		s.ctx = req.Context()
	}
	return s.base.RoundTrip(req)
}

// An SSE server must still answer after the connect that opened its stream has
// returned, whichever caller's context that connect ran under.
func TestSSE_CallsWorkAfterConnectReturns(t *testing.T) {
	stream := &streamContext{base: http.DefaultTransport}
	http.DefaultTransport = stream
	t.Cleanup(func() { http.DefaultTransport = stream.base })

	server := pingServer()
	ts := httptest.NewServer(mcp.NewSSEHandler(func(*http.Request) *mcp.Server { return server }, nil))
	defer ts.Close()

	r, _ := newTestRegistryWithCache(t)
	defer r.Close()

	connectCtx, cancelConnect := context.WithCancel(context.Background())
	require.NoError(t, r.Connect(connectCtx, config.MCPConfig{Name: "sse", Type: "sse", URL: ts.URL}))
	cancelConnect()
	// The calls below could win a race against a cancelled stream; its context
	// cannot.
	require.NotNil(t, stream.ctx)
	require.NoError(t, stream.ctx.Err(), "the stream ended with the connect")

	for range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		result, err := r.ExecuteTool(ctx, "sse", "ping", nil)
		cancel()
		require.NoError(t, err)
		assert.Equal(t, "pong", result)
	}
	assert.Equal(t, StateConnected, r.GetState("sse"))

	require.NoError(t, r.Disconnect(context.Background(), "sse"))
	assert.Error(t, stream.ctx.Err(), "closing the session must end its stream")
}

// A server that accepts the request but never sends its first event must not
// hold the connect past its timeout.
func TestSSE_ConnectTimeoutStillApplies(t *testing.T) {
	release := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-req.Context().Done():
		case <-release:
		}
	}))
	defer ts.Close()
	defer close(release)

	r, _ := newTestRegistryWithCache(t)
	defer r.Close()

	done := make(chan error, 1)
	go func() {
		done <- r.Connect(context.Background(), config.MCPConfig{Name: "mute", Type: "sse", URL: ts.URL, Timeout: "200ms"})
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(10 * time.Second):
		t.Fatal("connect did not honor its timeout")
	}
	assert.Equal(t, StateError, r.GetState("mute"))
}

// The SDK refuses a protocol version it does not know without closing the
// session, so the stream has to be closed here or every retry leaks one.
func TestSSE_UnsupportedProtocolVersionClosesTheStream(t *testing.T) {
	answers := make(chan string, 1)
	streamEnded := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost {
			var call struct {
				ID json.RawMessage `json:"id"`
			}
			if err := json.NewDecoder(req.Body).Decode(&call); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			answers <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"1999-01-01","capabilities":{},"serverInfo":{"name":"old","version":"1"}}}`, call.ID)
			w.WriteHeader(http.StatusAccepted)
			return
		}
		defer close(streamEnded)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: endpoint\ndata: /messages\n\n")
		w.(http.Flusher).Flush()
		select {
		case answer := <-answers:
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", answer)
			w.(http.Flusher).Flush()
		case <-req.Context().Done():
			return
		}
		<-req.Context().Done()
	}))
	defer ts.Close()

	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	err := r.Connect(context.Background(), config.MCPConfig{Name: "old", Type: "sse", URL: ts.URL})
	require.ErrorContains(t, err, "1999-01-01")

	select {
	case <-streamEnded:
	case <-time.After(5 * time.Second):
		ts.CloseClientConnections()
		t.Fatal("the stream of the refused session was left open")
	}
}
