package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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

func TestConnect_NeedsAuthOnlyIfAskedForALogin(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	nobody := "http://" + closed.Addr().String()
	require.NoError(t, closed.Close())
	status := func(code int, challenge string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if challenge != "" {
				w.Header().Set("WWW-Authenticate", challenge)
			}
			http.Error(w, "no", code)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	for _, tc := range []struct {
		name, url string
		want      MCPState
	}{
		{"nobody there, 401 in the address", nobody + "/v401/unauthorized", StateError},
		{"another status", status(http.StatusInternalServerError, "") + "/401", StateError},
		{"a refusal that no login changes", status(http.StatusForbidden, ""), StateError},
		{"401", status(http.StatusUnauthorized, ""), StateNeedsAuth},
		{"a token that is no longer good", status(http.StatusBadRequest, `Bearer error="invalid_token"`), StateNeedsAuth},
		{"the same without quotes", status(http.StatusForbidden, `Bearer realm=x, error = invalid_token`), StateNeedsAuth},
		{"the same in capitals", status(http.StatusForbidden, "Bearer ERROR\t=\t\"invalid_token\""), StateNeedsAuth},
		{"another error that begins alike", status(http.StatusForbidden, `Bearer error="invalid_token_scope"`), StateError},
	} {
		for _, kind := range []string{"http", "sse"} {
			t.Run(kind+" "+tc.name, func(t *testing.T) {
				t.Setenv("XDG_CONFIG_HOME", t.TempDir())
				r, _ := newTestRegistryWithCache(t)
				defer r.Close()
				require.Error(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: kind, URL: tc.url}))
				assert.Equal(t, tc.want, r.GetState("srv"))
			})
		}
	}

	t.Run("in the answer", func(t *testing.T) {
		r, err := connectScripted(t, "initialize", &jsonrpc.Error{Code: -32001, Message: "Unauthorized"})
		require.Error(t, err)
		assert.Equal(t, StateNeedsAuth, r.GetState("srv"))
	})

	for name, refuse := range map[string]http.HandlerFunc{
		"only when it ends the session": func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "no", http.StatusUnauthorized)
		},
		"only behind a redirect when it ends the session": func(w http.ResponseWriter, req *http.Request) {
			http.Redirect(w, req, "/login", http.StatusFound)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			scripted := scriptedServer(func(context.Context, string) *jsonrpc.Error {
				return &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "no database"}
			})
			ended := make(chan struct{}, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodDelete {
					refuse(w, req)
					if name == "only when it ends the session" {
						ended <- struct{}{}
					}
					return
				}
				if req.URL.Path == "/login" {
					http.Error(w, "no", http.StatusUnauthorized)
					ended <- struct{}{}
					return
				}
				w.Header().Set("Mcp-Session-Id", "s")
				scripted.ServeHTTP(w, req)
			}))
			defer srv.Close()
			r, _ := newTestRegistryWithCache(t)
			defer r.Close()
			require.ErrorContains(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL}), "no database")
			receive(t, ended, "the session was not ended, so this test shows nothing")
			assert.Equal(t, StateError, r.GetState("srv"))
		})
	}
}
