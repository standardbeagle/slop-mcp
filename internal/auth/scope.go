package auth

import (
	"net/url"
	"strings"
)

// SameOrigin reports whether two URLs have the same scheme, host and port.
func SameOrigin(a, b *url.URL) bool {
	return a.Host != "" && strings.EqualFold(a.Scheme, b.Scheme) &&
		strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}

func port(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	switch strings.ToLower(u.Scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	}
	return ""
}

// IsFor reports whether the token was issued for the server at serverURL. Tokens
// are stored by the name of an MCP, and another config can give that name to
// another server.
//
// A token for a whole origin is good for every path there. Otherwise the path
// and the query count too: a host can serve several people's servers.
func (t *MCPToken) IsFor(serverURL string) bool {
	server, err := url.Parse(serverURL)
	if err != nil {
		return false
	}
	issued, err := url.Parse(t.ServerURL)
	if err != nil || !SameOrigin(issued, server) {
		return false
	}
	if resource, err := url.Parse(t.resource()); err == nil && SameOrigin(resource, server) &&
		strings.Trim(resource.Path, "/") == "" && resource.RawQuery == "" {
		return true
	}
	return strings.TrimSuffix(issued.EscapedPath(), "/") == strings.TrimSuffix(server.EscapedPath(), "/") &&
		issued.RawQuery == server.RawQuery
}
