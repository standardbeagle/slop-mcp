package registry

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/cache"
	"github.com/standardbeagle/slop-mcp/internal/config"
)

const fakeCrash = "Error: API_KEY is not set"

// TestMain lets the test binary stand in for an MCP server: SLOP_TEST_MCP=serve
// offers one tool, new_tool, after SLOP_TEST_MCP_DELAY; =fail exits at once.
// With SLOP_TEST_MCP_CRASH set, =fail prints fakeCrash on stderr first, and
// new_tool prints it and exits instead of answering. Every call of new_tool adds
// a byte to the file SLOP_TEST_MCP_CALLS. =drive-lost-session and
// =drive-server-error make it the driver of a statewalk model instead.
func TestMain(m *testing.M) {
	switch os.Getenv("SLOP_TEST_MCP") {
	case "":
		os.Exit(m.Run())
	case "fail":
		if os.Getenv("SLOP_TEST_MCP_CRASH") != "" {
			fmt.Fprintln(os.Stderr, fakeCrash)
		}
		os.Exit(1)
	case "drive-lost-session":
		driveModel(newLostSession)
		os.Exit(0)
	case "drive-server-error":
		driveModel(newServerErrorScenario)
		os.Exit(0)
	}
	d, _ := time.ParseDuration(os.Getenv("SLOP_TEST_MCP_DELAY"))
	time.Sleep(d)
	s := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "2"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "new_tool", Description: "new"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			if path := os.Getenv("SLOP_TEST_MCP_CALLS"); path != "" {
				if f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
					_, _ = f.WriteString(".")
					_ = f.Close()
				}
			}
			if os.Getenv("SLOP_TEST_MCP_CRASH") != "" {
				fmt.Fprintln(os.Stderr, fakeCrash)
				os.Exit(3)
			}
			return &mcp.CallToolResult{}, nil, nil
		})
	_ = s.Run(context.Background(), &mcp.StdioTransport{})
	os.Exit(0)
}

func fakeMCP(t *testing.T, name, mode, delay string) config.MCPConfig {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return config.MCPConfig{Name: name, Type: "command", Command: exe,
		Env: map[string]string{"SLOP_TEST_MCP": mode, "SLOP_TEST_MCP_DELAY": delay}}
}

// staleEntry caches old_tool for cfg as an earlier binary would have left it.
func staleEntry(t *testing.T, store *cache.Store, cfg config.MCPConfig) {
	t.Helper()
	require.NoError(t, store.SetEntry(cfg.Name, &cache.CacheEntry{
		ConfigHash: cache.ConfigHash(cfg), CommandStamp: "an older binary",
		Tools: []cache.CachedToolInfo{{Name: "old_tool", MCPName: cfg.Name}},
	}))
}

func toolNames(r *Registry, name string) []string {
	var out []string
	for _, tool := range r.SearchTools("", name) {
		out = append(out, tool.Name)
	}
	return out
}

func TestStaleCache_ServesOldToolsUntilRefreshed(t *testing.T) {
	r, store := newTestRegistryWithCache(t)
	defer r.Close()
	cfg := fakeMCP(t, "srv", "serve", "400ms")
	staleEntry(t, store, cfg)
	conf := &config.Config{MCPs: map[string]config.MCPConfig{"srv": cfg}}
	require.Equal(t, 1, r.LoadCache(conf))

	done := make(chan struct{})
	go func() { defer close(done); _ = r.ConnectFromConfig(context.Background(), conf) }()
	time.Sleep(150 * time.Millisecond)
	assert.Equal(t, []string{"old_tool"}, toolNames(r, "srv"), "old list is served during the refresh")
	<-done
	assert.Equal(t, []string{"new_tool"}, toolNames(r, "srv"))

	entry, err := store.GetEntry("srv")
	require.NoError(t, err)
	assert.True(t, entry.Matches(cfg), "the refreshed list is cached for the new binary")
}

func TestStaleCache_FailedRefreshKeepsOldTools(t *testing.T) {
	r, store := newTestRegistryWithCache(t)
	defer r.Close()
	cfg := fakeMCP(t, "srv", "fail", "")
	staleEntry(t, store, cfg)
	conf := &config.Config{MCPs: map[string]config.MCPConfig{"srv": cfg}}
	r.LoadCache(conf)
	_ = r.ConnectFromConfig(context.Background(), conf)
	assert.Equal(t, []string{"old_tool"}, toolNames(r, "srv"))
	assert.Equal(t, StateCached, r.GetState("srv"))
	assert.Error(t, r.EnsureConnected(context.Background(), "srv"), "a call still reports the real failure")
}

func TestConnectFromConfig_SlowServerDoesNotBlockOthers(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	conf := &config.Config{MCPs: map[string]config.MCPConfig{
		"slow1": fakeMCP(t, "slow1", "serve", "1500ms"), "slow2": fakeMCP(t, "slow2", "serve", "1500ms"),
		"slow3": fakeMCP(t, "slow3", "serve", "1500ms"), "fast": fakeMCP(t, "fast", "serve", ""),
	}}
	for _, cfg := range conf.MCPs {
		r.SetConfigured(cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = r.ConnectFromConfig(ctx, conf) }()
	assert.Eventually(t, func() bool { return r.GetState("fast") == StateConnected }, 1200*time.Millisecond, 20*time.Millisecond)
	cancel()
	<-done
}

// Nothing but its age tells that the list of a server behind a URL, npx or uvx
// may be out of date.
func TestStaleCache_AnOldListIsRefreshed(t *testing.T) {
	r, store := newTestRegistryWithCache(t)
	defer r.Close()
	conf := &config.Config{MCPs: map[string]config.MCPConfig{}}
	for name, age := range map[string]time.Duration{"recent": time.Hour, "old": cache.MaxAge + time.Hour} {
		cfg := fakeMCP(t, name, "serve", "")
		conf.MCPs[name] = cfg
		entry := &cache.CacheEntry{
			ConfigHash: cache.ConfigHash(cfg), CommandStamp: cache.CommandStamp(cfg), EveryPage: true,
			CachedAt: time.Now().Add(-age),
			Tools:    []cache.CachedToolInfo{{Name: "old_tool", MCPName: name}},
		}
		require.True(t, entry.Matches(cfg))
		require.NoError(t, store.SetEntry(name, entry))
	}
	require.Equal(t, 2, r.LoadCache(conf))
	require.NoError(t, r.ConnectFromConfig(context.Background(), conf))

	assert.Equal(t, []string{"new_tool"}, toolNames(r, "old"))
	entry, err := store.GetEntry("old")
	require.NoError(t, err)
	assert.False(t, entry.Expired(time.Now()), "the new list is good for another day")

	assert.Equal(t, []string{"old_tool"}, toolNames(r, "recent"))
	assert.Equal(t, StateCached, r.GetState("recent"), "a recent list starts no server")
}
