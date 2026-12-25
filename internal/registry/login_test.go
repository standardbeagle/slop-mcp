package registry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/auth"
	"github.com/standardbeagle/slop-mcp/internal/config"
)

// guardedServer is an MCP server that wants the access token it accepts, which
// can change.
type guardedServer struct {
	cfg      config.MCPConfig
	mu       sync.Mutex
	accepts  string
	refusals atomic.Int32
	refusing func() // called while a request is being refused
}

func startGuarded(t *testing.T, kind, accepts string) *guardedServer {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	g := &guardedServer{accepts: accepts, refusing: func() {}}
	server := pingServer()
	get := func(*http.Request) *mcp.Server { return server }
	var handler http.Handler = mcp.NewStreamableHTTPHandler(get, nil)
	if kind == "sse" {
		handler = mcp.NewSSEHandler(get, nil)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		g.mu.Lock()
		ok, refusing := req.Header.Get("Authorization") == "Bearer "+g.accepts, g.refusing
		g.mu.Unlock()
		if !ok {
			if req.Method != http.MethodDelete { // the end of a session, in the background
				g.refusals.Add(1)
				refusing()
			}
			http.Error(w, "who are you?", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		for session := range server.Sessions() {
			_ = session.Close()
		}
	})
	g.cfg = config.MCPConfig{Name: "srv", Type: kind, URL: srv.URL}
	return g
}

func (g *guardedServer) accept(accessToken string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.accepts = accessToken
}

func (g *guardedServer) onRefusal(do func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refusing = do
}

func (g *guardedServer) login(t *testing.T, accessToken string) {
	t.Helper()
	assert.NoError(t, auth.NewTokenStore().SetToken(
		&auth.MCPToken{ServerName: "srv", ServerURL: g.cfg.URL, AccessToken: accessToken}))
}

func newLoginRegistry(t *testing.T) *Registry {
	t.Helper()
	r, _ := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func requirePong(t *testing.T, r *Registry) {
	t.Helper()
	value, err := r.ExecuteTool(context.Background(), "srv", "ping", nil)
	require.NoError(t, err)
	require.Equal(t, "pong", value)
}

// `slop-mcp mcp auth login` runs in another process: all this one sees of it is
// the stored login.
func TestNeedsAuth_NoticesALogin(t *testing.T) {
	for _, kind := range []string{"http", "sse"} {
		t.Run(kind, func(t *testing.T) {
			g := startGuarded(t, kind, "good")
			r := newLoginRegistry(t)
			require.Error(t, r.Connect(context.Background(), g.cfg))
			require.Equal(t, StateNeedsAuth, r.GetState("srv"))

			before := g.refusals.Load()
			_, err := r.ExecuteTool(context.Background(), "srv", "ping", nil)
			require.ErrorIs(t, err, errLoginNeeded)
			require.ErrorContains(t, err, "auth_mcp")
			require.ErrorContains(t, err, "slop-mcp mcp auth login")
			assert.Equal(t, before, g.refusals.Load(), "the server was asked again without a login")

			g.login(t, "good")
			requirePong(t, r)
		})
	}
}

// The login is stored after the request has left without it, and before the
// refusal is noted.
func TestNeedsAuth_NoticesALoginMadeDuringTheRefusal(t *testing.T) {
	g := startGuarded(t, "http", "good")
	var once sync.Once
	g.onRefusal(func() { once.Do(func() { g.login(t, "good") }) })
	r := newLoginRegistry(t)
	require.Error(t, r.Connect(context.Background(), g.cfg))

	requirePong(t, r)
}

func TestCall_ARefusedLoginIsNotTriedAgain(t *testing.T) {
	for _, kind := range []string{"http", "sse"} {
		t.Run(kind, func(t *testing.T) {
			g := startGuarded(t, kind, "old")
			g.login(t, "old")
			r := newLoginRegistry(t)
			require.NoError(t, r.Connect(context.Background(), g.cfg))
			requirePong(t, r)

			g.accept("new")
			_, err := r.ExecuteTool(context.Background(), "srv", "ping", nil)
			require.ErrorIs(t, err, errLoginNeeded)
			assert.Equal(t, StateNeedsAuth, r.GetState("srv"))
			before := g.refusals.Load()
			_, err = r.ExecuteTool(context.Background(), "srv", "ping", nil)
			require.ErrorIs(t, err, errLoginNeeded)
			assert.Equal(t, before, g.refusals.Load(), "the refused login was sent again")

			g.login(t, "new")
			requirePong(t, r)
		})
	}
}

// A login made while the MCP is connected is used by the call that needs it.
func TestCall_UsesALoginMadeSince(t *testing.T) {
	g := startGuarded(t, "http", "old")
	g.login(t, "old")
	r := newLoginRegistry(t)
	require.NoError(t, r.Connect(context.Background(), g.cfg))

	g.accept("new")
	g.onRefusal(func() { g.login(t, "new") })
	requirePong(t, r)
	assert.Equal(t, int32(1), g.refusals.Load())
}

// Some servers want a login for a few of their tools only.
func TestCall_AToolThatNeedsALoginLeavesTheOthers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var private atomic.Bool
	server := pingServer()
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if private.Load() {
			http.Error(w, "who are you?", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r := newLoginRegistry(t)
	require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL}))

	private.Store(true)
	_, err := r.ExecuteTool(context.Background(), "srv", "ping", nil)
	require.ErrorIs(t, err, errLoginNeeded)
	private.Store(false)
	requirePong(t, r)
	for session := range server.Sessions() {
		_ = session.Close()
	}
}

func TestNeedsAuth_NamesTheHeaderOfTheConfig(t *testing.T) {
	g := startGuarded(t, "http", "good")
	g.cfg.Headers = map[string]string{"authorization": "Bearer mistyped"}
	r := newLoginRegistry(t)

	err := r.Connect(context.Background(), g.cfg)
	require.ErrorIs(t, err, errLoginNeeded)
	require.ErrorContains(t, err, "Authorization header in the config")
	assert.NotContains(t, err.Error(), "mistyped")
	assert.NotContains(t, err.Error(), "auth_mcp")
}

// A refresh can fail because the authorization server is down for a moment.
func TestAwaitsLogin_TriesARenewableLoginNowAndThen(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	r := newLoginRegistry(t)
	cfg := config.MCPConfig{Name: "srv", Type: "http", URL: tokenServer}
	refused := func(ago time.Duration) {
		r.mu.Lock()
		r.states["srv"] = &mcpState{config: cfg, state: StateNeedsAuth, triedLogin: "old", lastFailure: time.Now().Add(-ago)}
		r.mu.Unlock()
	}
	store := auth.NewTokenStore()
	require.NoError(t, store.SetToken(expiredToken("https://mcp.example.com/token")))
	refused(0)
	require.ErrorIs(t, r.awaitsLogin("srv"), errLoginNeeded)
	refused(ErrorRetryInterval)
	require.NoError(t, r.awaitsLogin("srv"))

	require.NoError(t, store.SetToken(&auth.MCPToken{ServerName: "srv", ServerURL: tokenServer, AccessToken: "old"}))
	require.ErrorIs(t, r.awaitsLogin("srv"), errLoginNeeded, "nothing can renew it")
	require.NoError(t, store.SetToken(&auth.MCPToken{ServerName: "srv", ServerURL: "https://other.example.com/mcp", AccessToken: "new"}))
	require.ErrorIs(t, r.awaitsLogin("srv"), errLoginNeeded, "the login is for another server")
}

// The login has expired and nothing can renew it, so requests go without one.
func TestCall_AnExpiredLoginAsksForAnother(t *testing.T) {
	g := startGuarded(t, "http", "old")
	g.login(t, "old")
	g.cfg.Headers = map[string]string{"Authorization": "Basic own"}
	r := newLoginRegistry(t)
	require.NoError(t, r.Connect(context.Background(), g.cfg))

	require.NoError(t, auth.NewTokenStore().SetToken(&auth.MCPToken{ServerName: "srv", ServerURL: g.cfg.URL,
		AccessToken: "old", ExpiresAt: time.Now().Add(-time.Hour)}))
	_, err := r.ExecuteTool(context.Background(), "srv", "ping", nil)
	require.ErrorContains(t, err, "auth_mcp")
	assert.Equal(t, StateNeedsAuth, r.GetState("srv"))
}

func TestConnect_NamesTheAddressThatWantsALogin(t *testing.T) {
	there := startGuarded(t, "http", "good")
	srv := httptest.NewServer(http.RedirectHandler(there.cfg.URL, http.StatusTemporaryRedirect))
	t.Cleanup(srv.Close)
	r := newLoginRegistry(t)

	err := r.Connect(context.Background(), config.MCPConfig{Name: "srv", Type: "http", URL: srv.URL})
	require.ErrorContains(t, err, "led to "+there.cfg.URL)
	assert.Equal(t, StateError, r.GetState("srv"))
}

// The server has taken the call and wants a login only for the rest of its
// answer, so the tool may have run.
func TestRefusal_OfAStreamIsNoRefusedCall(t *testing.T) {
	r := newLoginRegistry(t)
	conn := &mcpConnection{config: config.MCPConfig{Name: "srv"}}
	lost := r.loseLogin(context.Background(), "srv", "ping", conn, &refusal{stored: true}, errSessionEnded)
	require.ErrorContains(t, lost, "connection lost")
	refused := r.loseLogin(context.Background(), "srv", "ping", conn, &refusal{stored: true, isCall: true}, errSessionEnded)
	require.ErrorContains(t, refused, "refused the call")
}

// The stream is asked for a second time after its login was renewed.
func TestHeaderTimeout_BoundsTheStreamAfterARefusal(t *testing.T) {
	var sent *http.Request
	status := http.StatusUnauthorized
	transport := &headerTimeout{wait: time.Minute, base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent = req
		return &http.Response{StatusCode: status, Body: http.NoBody}, nil
	})}
	for range 2 {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		resp, err := transport.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.NotSame(t, req, sent, "the stream is not bounded")
		status = http.StatusOK
	}
}
