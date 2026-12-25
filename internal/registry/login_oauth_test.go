//go:build mcp_go_client_oauth

package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/auth"
)

// tokenEndpoint renews every login to the access token "new", or refuses to.
func tokenEndpoint(t *testing.T, refuse bool) (url string, renewals *atomic.Int32) {
	t.Helper()
	renewals = new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		renewals.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if refuse {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"access_token":"new","token_type":"Bearer","refresh_token":"r2"}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, renewals
}

// loginWithoutExpiry stores a login that does not say when it expires.
func loginWithoutExpiry(t *testing.T, g *guardedServer, endpoint string) {
	t.Helper()
	require.NoError(t, auth.NewTokenStore().SetToken(&auth.MCPToken{ServerName: "srv", ServerURL: g.cfg.URL,
		AccessToken: "old", RefreshToken: "r1", TokenEndpoint: endpoint}))
}

// A refresh token may be good for one use only, so the calls share the renewal.
func TestCall_RenewsARefusedLoginOnce(t *testing.T) {
	for _, kind := range []string{"http", "sse"} {
		t.Run(kind, func(t *testing.T) {
			g := startGuarded(t, kind, "old")
			endpoint, renewals := tokenEndpoint(t, false)
			loginWithoutExpiry(t, g, endpoint)
			r := newLoginRegistry(t)
			require.NoError(t, r.Connect(context.Background(), g.cfg))

			// Every call is refused before the first is renewed.
			const calls = 4
			g.accept("new")
			var arrived atomic.Int32
			all := make(chan struct{})
			g.onRefusal(func() {
				if arrived.Add(1) == calls {
					close(all)
				}
				<-all
			})
			var answers []<-chan toolAnswer
			for range calls {
				answers = append(answers, callInBackground(r, "srv", "ping"))
			}
			for _, answer := range answers {
				got := receive(t, answer, "a call does not end")
				require.NoError(t, got.err)
				assert.Equal(t, "pong", got.value)
			}
			assert.Equal(t, int32(1), renewals.Load())
			saved, err := auth.NewTokenStore().GetToken("srv")
			require.NoError(t, err)
			assert.Equal(t, "r2", saved.RefreshToken)
		})
	}
}

func TestConnect_RenewsARefusedLogin(t *testing.T) {
	g := startGuarded(t, "http", "new")
	endpoint, renewals := tokenEndpoint(t, false)
	loginWithoutExpiry(t, g, endpoint)
	r := newLoginRegistry(t)

	require.NoError(t, r.Connect(context.Background(), g.cfg))
	requirePong(t, r)
	assert.Equal(t, int32(1), renewals.Load())
}

func TestCall_ALoginThatCannotBeRenewedAsksForAnother(t *testing.T) {
	g := startGuarded(t, "http", "old")
	endpoint, renewals := tokenEndpoint(t, true)
	loginWithoutExpiry(t, g, endpoint)
	r := newLoginRegistry(t)
	require.NoError(t, r.Connect(context.Background(), g.cfg))

	g.accept("new")
	for range 2 {
		_, err := r.ExecuteTool(context.Background(), "srv", "ping", nil)
		require.ErrorIs(t, err, errLoginNeeded)
	}
	assert.Equal(t, StateNeedsAuth, r.GetState("srv"))
	assert.Equal(t, int32(1), renewals.Load())
}

// The authorization server takes its time and then refuses.
func TestRenewToken_SharesAFailure(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var asked atomic.Int32
	arrived, answer := make(chan struct{}, 8), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		arrived <- struct{}{}
		<-answer
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	var once sync.Once
	release := func() { once.Do(func() { close(answer) }) }
	t.Cleanup(release)
	login := expiredToken(srv.URL)
	login.ExpiresAt = time.Time{}
	require.NoError(t, auth.NewTokenStore().SetToken(login))
	r := newLoginRegistry(t)
	renew := func(ctx context.Context) <-chan *auth.MCPToken {
		done := make(chan *auth.MCPToken, 1)
		go func() { done <- r.renewToken(ctx, "srv", tokenServer, "old") }()
		return done
	}
	waiting := func(n int) func() bool {
		return func() bool {
			r.mu.RLock()
			defer r.mu.RUnlock()
			for _, under := range r.renewals {
				return under.waiting == n
			}
			return false
		}
	}

	ctx, giveUp := context.WithCancel(context.Background())
	first := renew(ctx)
	receive(t, arrived, "the authorization server is not asked")
	second := renew(context.Background())
	require.Eventually(t, waiting(2), 20*time.Second, time.Millisecond, "the second request does not join")
	giveUp()
	assert.Nil(t, receive(t, first, "a request that was given up still waits"))
	release()
	assert.Nil(t, receive(t, second, "the second request does not end"))
	assert.Equal(t, int32(1), asked.Load())
}
