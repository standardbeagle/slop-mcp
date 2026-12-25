package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// scriptedServer is an MCP server over HTTP with one tool, do. It answers a
// request with the error that fail returns for its method, if any. The SDK's own
// server cannot send every error code.
func scriptedServer(fail func(ctx context.Context, method string) *jsonrpc.Error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "no stream here", http.StatusMethodNotAllowed)
			return
		}
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(req.Body).Decode(&call); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if call.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": call.ID}
		if err := fail(req.Context(), call.Method); err != nil {
			reply["error"] = map[string]any{"code": err.Code, "message": err.Message}
		} else {
			reply["result"] = map[string]any{
				"initialize": map[string]any{
					"protocolVersion": "2025-06-18",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "scripted", "version": "1"},
				},
				"tools/list": map[string]any{"tools": []any{
					map[string]any{"name": "do", "inputSchema": map[string]any{"type": "object"}},
				}},
				"tools/call": map[string]any{"content": []any{}},
				"ping":       map[string]any{},
			}[call.Method]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	})
}

// connectScripted connects a scripted server that answers the given method with
// the given error.
func connectScripted(t *testing.T, method string, answer *jsonrpc.Error) (*Registry, error) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	srv := httptest.NewServer(scriptedServer(func(_ context.Context, called string) *jsonrpc.Error {
		if called == method {
			return answer
		}
		return nil
	}))
	t.Cleanup(srv.Close)
	r, _ := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	return r, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL})
}

func TestServerError_KeepsTheSessionAndItsText(t *testing.T) {
	for _, answer := range []*jsonrpc.Error{
		{Code: 0, Message: "unexpected EOF"},
		{Code: jsonrpc.CodeInternalError, Message: "dial tcp 10.0.0.1:5432: connection refused"},
		{Code: -32000, Message: "customer 7 not found"},
		{Code: -32001, Message: "unknown column in 'field list'"},
		{Code: codeClientClosing, Message: "no such account"},
		{Code: codeServerClosing, Message: "the broken pipe has no sensor"},
		{Code: codeServerClosing, Message: "server is closing an upstream connection"},
		{Code: codeRejected, Message: "limit exceeded"},
		{Code: codeRejected, Message: "rejected by transport"},
		{Code: jsonrpc.CodeInvalidParams, Message: "date not found"},
		{Code: jsonrpc.CodeInvalidParams, Message: `[{"expected":"record","code":"invalid_type","path":["params","arguments"],"message":"seven"}]`},
		{Code: jsonrpc.CodeMethodNotFound, Message: "tools are switched off"},
	} {
		t.Run(fmt.Sprintf("%d %s", answer.Code, answer.Message), func(t *testing.T) {
			r, err := connectScripted(t, "tools/call", answer)
			require.NoError(t, err)
			r.mu.RLock()
			conn := r.connections["srv"]
			r.mu.RUnlock()

			_, err = r.ExecuteTool(context.Background(), "srv", "do", nil)
			require.ErrorContains(t, err, answer.Message)
			assert.NotContains(t, err.Error(), "connection closed")
			var missing *ToolNotFoundError
			assert.False(t, errors.As(err, &missing), "the server has the tool")

			assert.Equal(t, StateConnected, r.GetState("srv"))
			r.mu.RLock()
			defer r.mu.RUnlock()
			assert.Same(t, conn, r.connections["srv"])
			assert.False(t, conn.calls.owing, "an error is an answer")
		})
	}
}

func TestServerError_MissingTool(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  jsonrpc.Error
		missing bool
	}{
		{"names the tool", jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: `unknown tool "dog"`}, true},
		{"names it with another code", jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "Tool dog not found"}, true},
		{"by its code", jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "no"}, true},
		{"something else is missing", jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "customer not found"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, err := connectScripted(t, "tools/call", &tc.answer)
			require.NoError(t, err)

			_, err = r.ExecuteTool(context.Background(), "srv", "dog", nil)
			require.ErrorContains(t, err, tc.answer.Message)
			var missing *ToolNotFoundError
			if assert.Equal(t, tc.missing, errors.As(err, &missing)) && tc.missing {
				assert.Equal(t, []string{"do"}, missing.AvailableTools)
			}
		})
	}
}

func TestHealthCheck_AnErrorIsASignOfLife(t *testing.T) {
	r, err := connectScripted(t, "ping", &jsonrpc.Error{Code: jsonrpc.CodeMethodNotFound, Message: "Method not found"})
	require.NoError(t, err)

	results := r.HealthCheck(context.Background(), "srv")
	require.Len(t, results, 1)
	assert.Equal(t, HealthStatusHealthy, results[0].Status)
	assert.Equal(t, StateConnected, r.GetState("srv"))
}

// The SDK's own errors, which look like a server's. If this fails after an
// upgrade of the SDK, serverAnswer has to follow it.
func TestServerAnswer_NotTheErrorsOfTheSDK(t *testing.T) {
	r, err := connectScripted(t, "", nil)
	require.NoError(t, err)
	r.mu.RLock()
	session := r.connections["srv"].session
	r.mu.RUnlock()
	require.NoError(t, session.Close())

	_, err = session.CallTool(context.Background(), &mcp.CallToolParams{Name: "do"})
	require.ErrorIs(t, err, mcp.ErrConnectionClosed)
	assert.Nil(t, serverAnswer(err))
	assert.True(t, isConnectionError(err))
	assert.Nil(t, serverAnswer(nil))
}
