package registry

import (
	"context"
	"net/http"
	"net/url"
	"sync"

	"github.com/standardbeagle/slop-mcp/internal/auth"
	"github.com/standardbeagle/slop-mcp/internal/config"
)

// credentials adds an MCP's configured headers and its OAuth token to the
// requests to its server. Requests to another origin go out without them: a
// redirect, or the message endpoint an SSE server names, can lead anywhere.
//
// The token is looked up for each request, so one that expires while the MCP is
// connected is renewed instead of failing every call from then on.
type credentials struct {
	base          http.RoundTripper
	server        *url.URL
	headers       map[string]string
	token         func(context.Context) *auth.MCPToken // nil without a stored login
	elsewhere     func(*url.URL)                       // told of the first request to another origin
	elsewhereOnce sync.Once
}

func (c *credentials) RoundTrip(req *http.Request) (*http.Response, error) {
	if !auth.SameOrigin(c.server, req.URL) {
		c.elsewhereOnce.Do(func() { c.elsewhere(req.URL) })
		return c.base.RoundTrip(req)
	}
	r := req.Clone(req.Context()) // a RoundTripper must not change its request
	for k, v := range c.headers {
		r.Header.Set(k, v)
	}
	if c.token != nil {
		if token := c.token(r.Context()); token != nil {
			r.Header.Set("Authorization", "Bearer "+token.AccessToken)
		}
	}
	return c.base.RoundTrip(r)
}

// buildHTTPClient returns an HTTP client that sends an MCP's credentials to its
// server. Its requests go out through base.
func (r *Registry) buildHTTPClient(cfg config.MCPConfig, base http.RoundTripper) *http.Client {
	stored, _ := auth.NewTokenStore().GetToken(cfg.Name)
	if stored == nil && len(cfg.Headers) == 0 {
		return &http.Client{Transport: base}
	}
	server, err := url.Parse(cfg.URL)
	if err != nil {
		return &http.Client{Transport: base} // the connect fails on the URL
	}
	c := &credentials{
		base:    base,
		server:  server,
		headers: cfg.Headers,
		elsewhere: func(to *url.URL) {
			r.logger.Warn("MCP server led to another address, which gets neither its headers nor its login",
				"mcp_name", cfg.Name, "address", to.Scheme+"://"+to.Host)
		},
	}
	if stored != nil {
		if !stored.IsFor(cfg.URL) {
			r.logger.Warn("the stored login is for another server and is not used; log in again", "mcp_name", cfg.Name)
		}
		c.token = func(ctx context.Context) *auth.MCPToken { return r.getValidToken(ctx, cfg.Name, cfg.URL) }
	}
	return &http.Client{Transport: c}
}
