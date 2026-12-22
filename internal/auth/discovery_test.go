//go:build mcp_go_client_oauth

package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// metadataServer serves protected resource metadata at the given paths; the
// value is the resource it names, relative to the server.
func metadataServer(t *testing.T, resourceAt map[string]string) *httptest.Server {
	t.Helper()
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resource, ok := resourceAt[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"resource":              ts.URL + resource,
			"authorization_servers": []string{"https://auth.example" + r.URL.Path},
		})
	}))
	t.Cleanup(ts.Close)
	return ts
}

const (
	pathMetadata = "/.well-known/oauth-protected-resource/mcp"
	rootMetadata = "/.well-known/oauth-protected-resource"
)

func TestProtectedResource(t *testing.T) {
	tests := []struct {
		name       string
		resourceAt map[string]string
		wantAuth   string // "" is the server's own origin
		wantFor    string
		problems   int
	}{
		{"at the server's path", map[string]string{pathMetadata: "/mcp", rootMetadata: ""},
			"https://auth.example" + pathMetadata, "/mcp", 0},
		{"at the origin only", map[string]string{rootMetadata: ""},
			"https://auth.example" + rootMetadata, "", 1},
		{"none, as in the first specification", nil, "", "/mcp", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := metadataServer(t, tt.resourceAt)
			flow := &OAuthFlow{ServerURL: ts.URL + "/mcp"}

			prm, problems, err := flow.protectedResource(context.Background())
			require.NoError(t, err)
			wantAuth := tt.wantAuth
			if wantAuth == "" {
				wantAuth = ts.URL
			}
			assert.Equal(t, []string{wantAuth}, prm.AuthorizationServers)
			assert.Equal(t, ts.URL+tt.wantFor, prm.Resource)
			assert.Len(t, problems, tt.problems)
		})
	}
}

// Metadata that is there but cannot be used must not send the user to another
// authorization server.
func TestProtectedResource_StopsOnUnusableMetadata(t *testing.T) {
	t.Run("for another resource", func(t *testing.T) {
		ts := metadataServer(t, map[string]string{pathMetadata: "/other", rootMetadata: ""})
		_, _, err := (&OAuthFlow{ServerURL: ts.URL + "/mcp"}).protectedResource(context.Background())
		require.ErrorContains(t, err, "/other")
	})
	t.Run("server error", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "down", http.StatusInternalServerError)
		}))
		defer ts.Close()
		_, _, err := (&OAuthFlow{ServerURL: ts.URL + "/mcp"}).protectedResource(context.Background())
		require.ErrorContains(t, err, "500")
	})
}

// A site that answers unknown paths with a page has no metadata there.
func TestProtectedResource_WebPageIsNoMetadata(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html></html>"))
	}))
	defer ts.Close()
	prm, _, err := (&OAuthFlow{ServerURL: ts.URL + "/mcp"}).protectedResource(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{ts.URL}, prm.AuthorizationServers)
}

func TestProtectedResource_ServerAtTheRoot(t *testing.T) {
	ts := metadataServer(t, map[string]string{rootMetadata: ""})
	for _, suffix := range []string{"", "/"} {
		prm, _, err := (&OAuthFlow{ServerURL: ts.URL + suffix}).protectedResource(context.Background())
		require.NoError(t, err)
		assert.Equal(t, []string{"https://auth.example" + rootMetadata}, prm.AuthorizationServers)
	}
}

// When nothing works out, the error has to show what was tried.
func TestDiscoverAndAuth_ReportsEveryAttempt(t *testing.T) {
	ts := metadataServer(t, nil)
	_, err := (&OAuthFlow{ServerURL: ts.URL + "/mcp"}).DiscoverAndAuth(context.Background())
	require.Error(t, err)
	for _, tried := range []string{
		`"` + ts.URL + pathMetadata + `"`,
		`"` + ts.URL + rootMetadata + `"`,
		"/.well-known/oauth-authorization-server",
		"/.well-known/openid-configuration",
	} {
		assert.ErrorContains(t, err, tried)
	}
}

// A refresh must ask for the resource the token was issued for.
func TestRefreshToken_KeepsTheResource(t *testing.T) {
	for _, tt := range []struct{ resource, want string }{
		{"https://api.example", "https://api.example"},
		{"", "https://api.example/mcp"}, // stored before the resource was recorded
	} {
		withDefaultTransport(t, func(r *http.Request) (*http.Response, error) {
			assert.Equal(t, tt.want, r.FormValue("resource"))
			return jsonResponse(http.StatusOK, `{"access_token":"new"}`), nil
		})
		refreshed, err := RefreshToken(context.Background(), &MCPToken{
			ServerURL: "https://api.example/mcp", Resource: tt.resource, RefreshToken: "r",
		}, "https://auth.example/token")
		require.NoError(t, err)
		assert.Equal(t, tt.resource, refreshed.Resource)
	}
}
