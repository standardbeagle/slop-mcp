package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokenServer is the MCP server that expiredToken is for.
const tokenServer = "https://mcp.example.com/mcp"

func expiredToken(endpoint string) *auth.MCPToken {
	return &auth.MCPToken{ServerName: "srv", ServerURL: tokenServer, AccessToken: "old", RefreshToken: "r1",
		TokenEndpoint: endpoint, ExpiresAt: time.Now().Add(-time.Hour)}
}

// The user logs out after a call has read the expired token and before that
// call gets the lock. Renewing the token would log the user in again.
func TestRefreshStoredToken_LogoutWins(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refreshes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"new","token_type":"Bearer"}`)
	}))
	defer srv.Close()
	store := auth.NewTokenStore()
	require.NoError(t, store.SetToken(expiredToken(srv.URL)))
	read, err := store.GetToken("srv")
	require.NoError(t, err)

	require.NoError(t, store.DeleteToken("srv"))
	r, _ := newTestRegistryWithCache(t)

	assert.Nil(t, r.refreshStoredToken(context.Background(), store, read, tokenServer, ""))
	assert.Zero(t, refreshes.Load())
	left, err := store.GetToken("srv")
	require.NoError(t, err)
	assert.Nil(t, left, "the logout was undone")
}

// While a call waits for the lock, another slop-mcp process renews the refused
// login. Its refresh token may be good for one use only, so the call takes the
// new login instead of renewing it once more.
func TestRefreshStoredToken_TakesTheLoginAnotherProcessRenewed(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var refreshes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refreshes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"newer","token_type":"Bearer"}`)
	}))
	defer srv.Close()
	store := auth.NewTokenStore()
	read := expiredToken(srv.URL)
	read.ExpiresAt = time.Time{} // refused although it had not expired
	renewed := *read
	renewed.AccessToken, renewed.RefreshToken = "new", "r2"
	require.NoError(t, store.SetToken(&renewed))
	r, _ := newTestRegistryWithCache(t)

	got := r.refreshStoredToken(context.Background(), store, read, tokenServer, "old")

	require.NotNil(t, got)
	assert.Equal(t, "new", got.AccessToken)
	assert.Zero(t, refreshes.Load(), "a refresh token was spent again")
}

// While a call waits for the lock, the user logs in to another server that a
// config gives the same name. That login is not for this call's server.
func TestRefreshStoredToken_LoginElsewhereIsNotUsed(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	store := auth.NewTokenStore()
	read := expiredToken("https://mcp.example.com/token")
	other := &auth.MCPToken{ServerName: "srv", ServerURL: "https://other.example.com/mcp", AccessToken: "other"}
	require.NoError(t, store.SetToken(other))
	r, _ := newTestRegistryWithCache(t)

	assert.Nil(t, r.refreshStoredToken(context.Background(), store, read, tokenServer, ""))
	left, err := store.GetToken("srv")
	require.NoError(t, err)
	require.NotNil(t, left)
	assert.Equal(t, "other", left.AccessToken)
}
