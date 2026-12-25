//go:build mcp_go_client_oauth

package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/auth"
	"github.com/standardbeagle/slop-mcp/internal/filelock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
	token := r.getValidToken(context.Background(), "srv", tokenServer)

	require.NotNil(t, token)
	assert.Equal(t, "new", token.AccessToken)
	assert.ErrorIs(t, lockErr, filelock.ErrLocked)
	saved, err := store.GetToken("srv")
	require.NoError(t, err)
	require.NotNil(t, saved)
	assert.Equal(t, "new", saved.AccessToken)
}
