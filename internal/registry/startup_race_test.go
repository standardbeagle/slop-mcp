package registry

import (
	"context"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A tool call connects the MCP before its turn comes at startup. Connecting
// again would close the session under that call.
func TestConnectFromConfig_KeepsSessionOfEarlierCall(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	cfg := fakeMCP(t, "srv", "serve", "")
	r.SetConfigured(cfg)
	require.NoError(t, r.EnsureConnected(context.Background(), "srv"))
	session := func() any {
		r.mu.RLock()
		defer r.mu.RUnlock()
		return r.connections["srv"].session
	}
	inUse := session()

	require.NoError(t, r.ConnectFromConfig(context.Background(),
		&config.Config{MCPs: map[string]config.MCPConfig{"srv": cfg}}))

	assert.Same(t, inUse, session(), "startup replaced a session in use")
	_, err := r.ExecuteToolRaw(context.Background(), "srv", "new_tool", nil)
	assert.NoError(t, err)
}

// The user removes the MCP before its turn comes at startup.
func TestConnectFromConfig_LeavesUnregisteredAlone(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	cfg := fakeMCP(t, "srv", "serve", "")
	r.SetConfigured(cfg)
	require.NoError(t, r.Unregister(context.Background(), "srv"))

	require.NoError(t, r.ConnectFromConfig(context.Background(),
		&config.Config{MCPs: map[string]config.MCPConfig{"srv": cfg}}))

	assert.Empty(t, r.List(), "startup brought back a removed MCP")
}
