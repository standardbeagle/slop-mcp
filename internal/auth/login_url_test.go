//go:build mcp_go_client_oauth

package auth

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildAuthURL_KeepsTheEndpointsQuery(t *testing.T) {
	for _, endpoint := range []string{"https://auth.example/authorize", "https://auth.example/authorize?policy=a;b"} {
		got, err := buildAuthURL(endpoint, "client", "http://127.0.0.1:1/callback", "https://api.example/mcp", "st", "ch", []string{"a", "b"})
		require.NoError(t, err)
		u, err := url.Parse(got)
		require.NoError(t, err)
		want, _ := url.Parse(endpoint)

		assert.Equal(t, "/authorize", u.Path)
		q := u.Query()
		assert.True(t, strings.HasPrefix(u.RawQuery, want.RawQuery), u.RawQuery)
		assert.Equal(t, "client", q.Get("client_id"))
		assert.Equal(t, "code", q.Get("response_type"))
		assert.Equal(t, "https://api.example/mcp", q.Get("resource"))
		assert.Equal(t, "a b", q.Get("scope"))
		assert.Equal(t, "S256", q.Get("code_challenge_method"))
	}
}
