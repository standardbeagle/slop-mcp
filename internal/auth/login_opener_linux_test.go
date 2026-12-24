//go:build mcp_go_client_oauth

package auth

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Over SSH the opener starts and shows nothing. The user must have seen the URL,
// and the error must say how to get it.
func TestLogin_ShowsTheURLWhenTheOpenerSaysNothing(t *testing.T) {
	// The opener reports the URL it was given through a pipe, and does no more.
	bin := t.TempDir()
	pipe := filepath.Join(bin, "opened")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "xdg-open"), []byte("#!/bin/sh\necho \"$1\" > \"$OPENED_PIPE\"\n"), 0o755))
	t.Setenv("PATH", bin)
	t.Setenv("OPENED_PIPE", pipe)
	opened, err := os.OpenFile(pipe, os.O_RDWR, 0) // read-write, so that opening does not wait
	require.NoError(t, err)
	defer opened.Close()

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

	// The user gives up once the opener has run. The timeout is only reached when
	// it never does.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	urls := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(opened).ReadString('\n')
		urls <- strings.TrimSpace(line)
		cancel()
	}()
	_, err = (&OAuthFlow{ServerName: "$(figma)", ServerURL: ts.URL}).DiscoverAndAuth(ctx)

	require.ErrorIs(t, err, context.Canceled, "the opener did not run")
	assert.ErrorContains(t, err, `MCP "$(figma)"`)
	assert.ErrorContains(t, err, "`slop-mcp mcp auth login NAME`", "the name must not be in a command to paste")
	signIn := <-urls
	assert.Contains(t, signIn, ts.URL+"/authorize?")
	assert.Contains(t, signIn, "client_id=client-1")
	printed, readErr := os.ReadFile(stderr.Name())
	require.NoError(t, readErr)
	assert.Contains(t, string(printed), signIn)
	assert.Contains(t, string(printed), "Opening your browser")
}
