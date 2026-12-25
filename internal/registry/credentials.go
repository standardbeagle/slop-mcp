package registry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/auth"
	"github.com/standardbeagle/slop-mcp/internal/config"
)

// credentials adds an MCP's configured headers and its OAuth token to the
// requests to its server. Requests to another origin go out without them: a
// redirect, or the message endpoint an SSE server names, can lead anywhere.
//
// The token is looked up for each request, so a login made in another process is
// used, and one that expires is renewed. A token the server refuses is renewed
// too, once per request: it may have been revoked, or have expired without having
// said when it would.
type credentials struct {
	base    http.RoundTripper
	server  *url.URL
	headers map[string]string
	token   func(context.Context) *auth.MCPToken                   // nil if there is no login to use
	renew   func(_ context.Context, refused string) *auth.MCPToken // nil if there is no other
	stored  func() bool                                            // whether there is a login, usable or not
	tried   atomic.Pointer[string]                                 // the access token of the last request
	refused atomic.Pointer[refusal]                                // the last refusal

	elsewhere     func(*url.URL) // told of the first request to another origin
	elsewhereOnce sync.Once
}

// refusal is an HTTP answer that asks for a login. The SDK reports a status by
// its text only, among others such as the server's address.
type refusal struct {
	tried  string // the access token of the request, or "" if it had none
	stored bool   // there is a login, though it may have expired for good
	from   string // the origin that asked, if it is not the server's
	isCall bool   // it was sent something, not asked for a stream
}

type refusalKey struct{}

// watchRefusal has refused set if a request made with the returned context gets
// an answer that asks for a login.
func watchRefusal(ctx context.Context, refused *atomic.Pointer[refusal]) context.Context {
	return context.WithValue(ctx, refusalKey{}, refused)
}

func (c *credentials) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, seen, err := c.roundTrip(req)
	// The end of a session says nothing about the requests before it: it may
	// carry a login that has been made since.
	if err != nil || endsSession(req) || !asksForLogin(resp) {
		return resp, err
	}
	seen.isCall = req.Method == http.MethodPost
	c.refused.Store(&seen)
	if watch, ok := req.Context().Value(refusalKey{}).(*atomic.Pointer[refusal]); ok {
		watch.Store(&seen)
	}
	return resp, nil
}

// roundTrip also returns what a refusal of the request would be about.
func (c *credentials) roundTrip(req *http.Request) (*http.Response, refusal, error) {
	if !auth.SameOrigin(c.server, req.URL) {
		c.elsewhereOnce.Do(func() { c.elsewhere(req.URL) })
		resp, err := c.base.RoundTrip(req)
		return resp, refusal{from: origin(req.URL)}, err
	}
	token := c.token(req.Context())
	resp, err := c.send(req, token)
	if err != nil || endsSession(req) || !asksForLogin(resp) {
		return resp, refusal{}, err
	}
	if token == nil {
		return resp, refusal{stored: c.stored()}, nil
	}
	seen := refusal{tried: token.AccessToken, stored: true}
	again, ok := repeat(req)
	if !ok {
		return resp, seen, nil
	}
	renewed := c.renew(req.Context(), token.AccessToken)
	if renewed == nil {
		return resp, seen, nil
	}
	_, _ = io.CopyN(io.Discard, resp.Body, 4096) // so that the connection can be used again
	_ = resp.Body.Close()
	seen.tried = renewed.AccessToken
	resp, err = c.send(again, renewed)
	return resp, seen, err
}

func origin(u *url.URL) string { return u.Scheme + "://" + u.Host }

func (c *credentials) send(req *http.Request, token *auth.MCPToken) (*http.Response, error) {
	r := req.Clone(req.Context()) // a RoundTripper must not change its request
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	tried := ""
	if token != nil {
		tried = token.AccessToken
		r.Header.Set("Authorization", "Bearer "+tried)
	}
	if !endsSession(req) {
		c.tried.Store(&tried)
	}
	return c.base.RoundTrip(r)
}

// wantsLogin returns the refusal that a connect failed with, or nil if it failed
// for another reason than the want of a login. A subprocess, without credentials,
// has no login here that could help.
func (c *credentials) wantsLogin(err error) *refusal {
	if c == nil {
		return nil
	}
	if refused := c.refused.Load(); refused != nil {
		return refused
	}
	if !saysLoginNeeded(err) {
		return nil
	}
	seen := &refusal{stored: c.stored(), isCall: true}
	if tried := c.tried.Load(); tried != nil {
		seen.tried = *tried
	}
	return seen
}

// repeat returns a request that can be sent after req has been.
func repeat(req *http.Request) (again *http.Request, ok bool) {
	again = req.Clone(req.Context())
	if req.Body == nil || req.Body == http.NoBody {
		return again, true
	}
	if req.GetBody == nil {
		return nil, false
	}
	body, err := req.GetBody()
	if err != nil {
		return nil, false
	}
	again.Body = body
	return again, true
}

// newCredentials returns the transport that sends an MCP's credentials to its
// server. Its requests go out through base.
func (r *Registry) newCredentials(cfg config.MCPConfig, base http.RoundTripper) *credentials {
	server, err := url.Parse(cfg.URL)
	if err != nil {
		server = &url.URL{} // the connect fails on the URL
	}
	if stored, _ := auth.NewTokenStore().GetToken(cfg.Name); stored != nil && !stored.IsFor(cfg.URL) {
		r.logger.Warn("the stored login is for another server and is not used; log in again", "mcp_name", cfg.Name)
	}
	return &credentials{
		base:    base,
		server:  server,
		headers: cfg.Headers,
		token: func(ctx context.Context) *auth.MCPToken {
			return r.getValidToken(ctx, cfg.Name, cfg.URL)
		},
		renew: func(ctx context.Context, refused string) *auth.MCPToken {
			return r.renewToken(ctx, cfg.Name, cfg.URL, refused)
		},
		stored: func() bool {
			token, _ := auth.NewTokenStore().GetToken(cfg.Name)
			return token != nil && token.IsFor(cfg.URL)
		},
		elsewhere: func(to *url.URL) {
			r.logger.Warn("MCP server led to another address, which gets neither its headers nor its login",
				"mcp_name", cfg.Name, "address", origin(to))
		},
	}
}

// renewToken returns a token to use instead of the access token refused, which
// the server no longer accepts. That can be one that another call, another
// process or a new login has stored since.
func (r *Registry) renewToken(ctx context.Context, serverName, serverURL, refused string) *auth.MCPToken {
	store := auth.NewTokenStore()
	token, err := store.GetToken(serverName)
	if err != nil || token == nil || !token.IsFor(serverURL) {
		return nil
	}
	if token.AccessToken != refused && !token.IsExpired() {
		return token
	}
	if token.RefreshToken == "" || token.TokenEndpoint == "" {
		return nil
	}
	return r.shareRefresh(ctx, store, token, serverURL, refused)
}

// errLoginNeeded is part of every error about an MCP that waits for a login.
var errLoginNeeded = errors.New("authentication required")

// explain describes why a server refused an MCP and what the user can do. The
// name stays out of the command: it can hold anything, and the command is there
// to be pasted into a shell.
func (f *refusal) explain(cfg config.MCPConfig, cause error) error {
	if f.from != "" {
		return fmt.Errorf("%w: %w\nThe server of MCP %q led to %s, which gets neither its login nor its headers. "+
			"If you trust that address, put it into the MCP's url", errLoginNeeded, cause, cfg.Name, f.from)
	}
	if !f.stored {
		for name := range cfg.Headers {
			if strings.EqualFold(name, "Authorization") {
				return fmt.Errorf("%w: %w\nThe server does not accept the Authorization header in the config of MCP %q. "+
					"Correct it there and restart slop-mcp, or register the MCP again", errLoginNeeded, cause, cfg.Name)
			}
		}
	}
	return fmt.Errorf("%w: %w\nLog in to MCP %q with the auth_mcp tool (action \"login\"), "+
		"or run `slop-mcp mcp auth login NAME` with its name in a terminal. The next call then connects",
		errLoginNeeded, cause, cfg.Name)
}

// state is what an MCP is in after a refusal. Another address than the server's
// is a fault of the config, which no login mends.
func (f *refusal) state() MCPState {
	if f.from != "" {
		return StateError
	}
	return StateNeedsAuth
}

// awaitsLogin returns the error of an MCP that waits for a login, or nil if it
// does not, or if it is worth another try: there is a login that the server has
// not refused yet, or one that may be renewed after all, which is tried once per
// ErrorRetryInterval.
//
// It compares the stored login with that of the refused request, not times: one
// made while the refusal was on its way counts.
func (r *Registry) awaitsLogin(name string) error {
	r.mu.RLock()
	state := r.states[name]
	if state == nil || state.state != StateNeedsAuth {
		r.mu.RUnlock()
		return nil
	}
	cfg, tried, refusedAt, err := state.config, state.triedLogin, state.lastFailure, state.err
	r.mu.RUnlock()

	token, _ := auth.NewTokenStore().GetToken(name)
	if token != nil && token.IsFor(cfg.URL) {
		if !token.IsExpired() && token.AccessToken != tried {
			return nil
		}
		if token.RefreshToken != "" && time.Since(refusedAt) >= ErrorRetryInterval {
			return nil
		}
	}
	if err == nil {
		err = errLoginNeeded
	}
	return err
}

// renewal is a refresh under way. The requests that need it wait for it together.
type renewal struct {
	done    chan struct{}
	token   *auth.MCPToken // nil if it failed; set once done is closed
	waiting int            // guarded by Registry.mu
}

// shareRefresh is refreshStoredToken for requests that come at the same time:
// they share the outcome, a failure too. Otherwise each would ask an authorization
// server that does not answer in turn. A request that is given up stops waiting;
// the refresh goes on, as its refresh token may be spent already.
func (r *Registry) shareRefresh(ctx context.Context, store *auth.TokenStore, token *auth.MCPToken, serverURL, refused string) *auth.MCPToken {
	key := renewalKey{token.ServerName, serverURL, token.AccessToken, refused}
	r.mu.Lock()
	under := r.renewals[key]
	if under == nil {
		under = &renewal{done: make(chan struct{})}
		r.renewals[key] = under
		go func() {
			under.token = r.refreshStoredToken(context.WithoutCancel(ctx), store, token, serverURL, refused)
			r.mu.Lock()
			delete(r.renewals, key)
			r.mu.Unlock()
			close(under.done)
		}()
	}
	under.waiting++
	r.mu.Unlock()
	select {
	case <-under.done:
		return under.token
	case <-ctx.Done():
		return nil
	}
}

type renewalKey struct{ name, serverURL, accessToken, refused string }
