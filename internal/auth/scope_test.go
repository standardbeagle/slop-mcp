package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestToken_IsForItsServerOnly(t *testing.T) {
	const server = "https://mcp.example.com/mcp"
	for _, tt := range []struct {
		name, issued, resource, asked string
		want                          bool
	}{
		{"the same", server, "", server, true},
		{"written differently", server, "", "HTTPS://MCP.example.com:443/mcp/", true},
		{"another host", server, "", "https://other.example.com/mcp", false},
		{"another port", server, "", "https://mcp.example.com:8443/mcp", false},
		{"without encryption", server, "", "http://mcp.example.com/mcp", false},
		{"another path", server, server, "https://mcp.example.com/other", false},
		{"another path, for the whole origin", server, "https://mcp.example.com", "https://mcp.example.com/sse", true},
		{"another host, for the whole origin", server, "https://mcp.example.com", "https://other.example.com/mcp", false},
		{"a resource elsewhere", server, "https://other.example.com", "https://other.example.com/mcp", false},
		{"another query", server + "?team=a", "", server + "?team=b", false},
		{"an escaped slash", "https://mcp.example.com/a%2Fb", "", "https://mcp.example.com/a/b", false},
		{"a token without a server", "", "", server, false},
		{"no server", server, "", "", false},
		{"not a URL", server, "", "https://mcp.example.com/%zz", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			token := &MCPToken{ServerURL: tt.issued, Resource: tt.resource}
			assert.Equal(t, tt.want, token.IsFor(tt.asked))
		})
	}
}
