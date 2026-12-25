package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/auth"
	"github.com/standardbeagle/slop-mcp/internal/config"
)

// seenHeaders records what a server was sent in two headers.
type seenHeaders struct {
	mu   sync.Mutex
	auth []string
	key  []string
}

func (s *seenHeaders) record(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, req.Header.Get("Authorization"))
		s.key = append(s.key, req.Header.Get("X-Api-Key"))
		s.mu.Unlock()
		next.ServeHTTP(w, req)
	})
}

// only asserts that there were requests, and that each had these values.
func (s *seenHeaders) only(t *testing.T, authorization, key string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.NotEmpty(t, s.auth, "the server was not asked")
	for i := range s.auth {
		assert.Equal(t, authorization, s.auth[i])
		assert.Equal(t, key, s.key[i])
	}
}

// startServer starts an MCP server, streamable or SSE.
func startServer(t *testing.T, seen *seenHeaders, sse bool) string {
	t.Helper()
	server := pingServer()
	get := func(*http.Request) *mcp.Server { return server }
	var handler http.Handler = mcp.NewStreamableHTTPHandler(get, nil)
	if sse {
		handler = mcp.NewSSEHandler(get, nil)
	}
	srv := httptest.NewServer(seen.record(handler))
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for session := range server.Sessions() {
			_ = session.Close()
		}
	})
	return srv.URL
}

func storeLogin(t *testing.T, serverURL string) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	require.NoError(t, auth.NewTokenStore().SetToken(
		&auth.MCPToken{ServerName: "srv", ServerURL: serverURL, AccessToken: "secret"}))
}

func TestConnect_SendsItsLoginAndHeaders(t *testing.T) {
	for _, kind := range []string{"http", "sse"} {
		t.Run(kind, func(t *testing.T) {
			seen := &seenHeaders{}
			url := startServer(t, seen, kind == "sse")
			storeLogin(t, url)
			r, _ := newTestRegistryWithCache(t)
			defer r.Close()

			require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: kind, URL: url,
				Headers: map[string]string{"X-Api-Key": "key"}}))
			seen.only(t, "Bearer secret", "key")
		})
	}
}

// A config can give a server the name of another one that has a login.
func TestConnect_KeepsALoginForAnotherServer(t *testing.T) {
	for _, kind := range []string{"http", "sse"} {
		t.Run(kind, func(t *testing.T) {
			seen := &seenHeaders{}
			url := startServer(t, seen, kind == "sse")
			storeLogin(t, "https://mcp.example.com/mcp")
			r, _ := newTestRegistryWithCache(t)
			defer r.Close()

			require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: kind, URL: url,
				Headers: map[string]string{"Authorization": "Basic own"}}))
			seen.only(t, "Basic own", "")
		})
	}
}

func TestConnect_RedirectElsewhereGetsNoCredentials(t *testing.T) {
	there, here := &seenHeaders{}, &seenHeaders{}
	target := startServer(t, there, false)
	srv := httptest.NewServer(here.record(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, target, http.StatusTemporaryRedirect)
	})))
	defer srv.Close()
	storeLogin(t, srv.URL)
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()

	require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL,
		Headers: map[string]string{"X-Api-Key": "key"}}))
	here.only(t, "Bearer secret", "key")
	there.only(t, "", "")
}
