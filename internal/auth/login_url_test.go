//go:build mcp_go_client_oauth

package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildAuthURL_KeepsTheEndpointsQuery(t *testing.T) {
	for _, endpoint := range []string{"https://auth.example/authorize", "https://auth.example/authorize?policy=a;b"} {
		got, err := buildAuthURL(endpoint, "client", "http://127.0.0.1:1/callback", "https://api.example/mcp", "st", "ch", []string{"a", "b"})
		require.NoError(t, err)
		u, err := url.Parse(got)
		require.NoError(t, err)
		want, _ := url.Parse(endpoint)

		assert.Equal(t, "/authorize", u.Path)
		q := u.Query()
		assert.True(t, strings.HasPrefix(u.RawQuery, want.RawQuery), u.RawQuery)
		assert.Equal(t, "client", q.Get("client_id"))
		assert.Equal(t, "code", q.Get("response_type"))
		assert.Equal(t, "https://api.example/mcp", q.Get("resource"))
		assert.Equal(t, "a b", q.Get("scope"))
		assert.Equal(t, "S256", q.Get("code_challenge_method"))
	}
}

// Over SSH the opener starts and shows nothing. The user must have seen the URL,
// and the error must say how to get it.
func TestLogin_ShowsTheURLWhenTheOpenerSaysNothing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("stands in for xdg-open")
	}
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	t.Setenv("PATH", bin)

	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case rootMetadata:
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": ts.URL, "authorization_servers": []string{ts.URL}})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer": ts.URL, "authorization_endpoint": ts.URL + "/authorize", "token_endpoint": ts.URL + "/token",
				"registration_endpoint": ts.URL + "/register", "jwks_uri": ts.URL + "/jwks",
				"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			})
		case "/register":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "client-1", "redirect_uris": []string{"http://127.0.0.1/callback"}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	require.NoError(t, err)
	defer stderr.Close()
	original := os.Stderr
	os.Stderr = stderr
	defer func() { os.Stderr = original }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = (&OAuthFlow{ServerName: "figma", ServerURL: ts.URL}).DiscoverAndAuth(ctx)

	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.ErrorContains(t, err, `slop-mcp mcp auth login "figma"`)
	printed, readErr := os.ReadFile(stderr.Name())
	require.NoError(t, readErr)
	assert.Contains(t, string(printed), ts.URL+"/authorize?")
	assert.Contains(t, string(printed), "client_id=client-1")
}
