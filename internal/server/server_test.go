package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/standardbeagle/slop-mcp/internal/cache"
	"github.com/standardbeagle/slop-mcp/internal/cli"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/logging"
	"github.com/standardbeagle/slop-mcp/internal/overrides"
	"github.com/standardbeagle/slop-mcp/internal/registry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthCheckInterval(t *testing.T) {
	tests := []struct {
		name string
		cfg  *config.Config
		want string
	}{
		{
			name: "nil config",
		},
		{
			name: "empty config",
			cfg:  config.NewConfig(),
		},
		{
			name: "disabled values",
			cfg: configWithHealthIntervals(map[string]string{
				"a": "",
				"b": "0",
			}),
		},
		{
			name: "single interval",
			cfg: configWithHealthIntervals(map[string]string{
				"a": "30s",
			}),
			want: "30s",
		},
		{
			name: "shortest interval wins",
			cfg: configWithHealthIntervals(map[string]string{
				"a": "1m",
				"b": "15s",
				"c": "30s",
			}),
			want: "15s",
		},
		{
			name: "invalid intervals are left out",
			cfg: configWithHealthIntervals(map[string]string{
				"a": "bad",
				"b": "-1s",
				"c": "30s",
			}),
			want: "30s",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, healthCheckInterval(tt.cfg))
		})
	}
}

// One bad entry stops its own server only, and the server list says why.
func TestServerStart_AnInvalidSettingStopsOnlyItsServer(t *testing.T) {
	cfg := configWithHealthIntervals(map[string]string{"bad-interval": "not-a-duration", "other": ""})
	cfg.MCPs["bad-timeout"] = config.MCPConfig{Name: "bad-timeout", Type: "stdio", Command: "example", Timeout: "30"}
	s := newServerForStartTest(cfg)
	s.registry = registry.NewWithCache(logging.Default(), cache.NewStoreWithPath(filepath.Join(t.TempDir(), "tools.json")))
	defer s.Close()
	require.NoError(t, s.Start(context.Background()))

	errors := func() map[string]string {
		found := map[string]string{}
		for _, status := range s.registry.Status() {
			if status.State == registry.StateError {
				found[status.Name] = status.Error
			}
		}
		return found
	}
	require.Eventually(t, func() bool { return len(errors()) == 3 }, 10*time.Second, 10*time.Millisecond)
	got := errors()
	assert.Contains(t, got["bad-interval"], `invalid health_check_interval "not-a-duration"`)
	assert.Contains(t, got["bad-timeout"], `invalid timeout "30"`)
	assert.NotContains(t, got["other"], "invalid", "it was tried; there is no such program")
}

func TestOpenOverrideStoreHonorsXDGConfigHome(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)

	store, err := openOverrideStore(registry.New())
	require.NoError(t, err)

	err = store.SetCustom(overrides.ScopeUser, "xdg_tool", overrides.CustomTool{
		Description: "stored under xdg config home",
		Body:        "1",
	})
	require.NoError(t, err)
	require.NoError(t, store.Close())

	expected := filepath.Join(xdg, "slop-mcp", "memory", "_slop", overrides.BankCustomTools+".json")
	_, err = os.Stat(expected)
	require.NoError(t, err)
}

func configWithHealthIntervals(intervals map[string]string) *config.Config {
	cfg := config.NewConfig()
	for name, interval := range intervals {
		cfg.MCPs[name] = config.MCPConfig{
			Name:                name,
			Type:                "stdio",
			Command:             "example",
			HealthCheckInterval: interval,
		}
	}
	return cfg
}

func newServerForStartTest(cfg *config.Config) *Server {
	return &Server{
		registry:     registry.New(),
		cliRegistry:  cli.NewRegistry(),
		config:       cfg,
		logger:       logging.Default(),
		sessionStore: builtins.NewSessionStore(),
		memoryStore:  builtins.NewMemoryStore(),
	}
}
