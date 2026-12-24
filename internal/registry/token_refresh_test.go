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
	"github.com/standardbeagle/slop-mcp/internal/filelock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func expiredToken(endpoint string) *auth.MCPToken {
	return &auth.MCPToken{ServerName: "srv", AccessToken: "old", RefreshToken: "r1",
		TokenEndpoint: endpoint, ExpiresAt: time.Now().Add(-time.Hour)}
}

func TestGetValidToken_HoldsLockAcrossRefreshAndSaves(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	store := auth.NewTokenStore()
	var lockErr error
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var unlock filelock.Unlocker
		if unlock, lockErr = filelock.TryLock(store.Path()); lockErr == nil {
			_ = unlock()
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"access_token":"new","token_type":"Bearer","expires_in":3600}`)
	}))
	defer srv.Close()
	require.NoError(t, store.SetToken(expiredToken(srv.URL)))

	r, _ := newTestRegistryWithCache(t)
	token := r.getValidToken(context.Background(), "srv")

	require.NotNil(t, token)
	assert.Equal(t, "new", token.AccessToken)
	assert.ErrorIs(t, lockErr, filelock.ErrLocked)
	saved, err := store.GetToken("srv")
	require.NoError(t, err)
	require.NotNil(t, saved)
	assert.Equal(t, "new", saved.AccessToken)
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

	assert.Nil(t, r.refreshStoredToken(context.Background(), store, read))
	assert.Zero(t, refreshes.Load())
	left, err := store.GetToken("srv")
	require.NoError(t, err)
	assert.Nil(t, left, "the logout was undone")
}
