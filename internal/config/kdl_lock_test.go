package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/filelock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two agents each register a server. The second acts as early as it can: after
// the first has loaded the config and before it writes it.
func TestUpdateConfigFile_KeepsServerOfOtherProcess(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.kdl")
	lockPath, err := configLockPath(path)
	require.NoError(t, err)
	addSecond := func() {
		require.NoError(t, AddMCPConfigToFile(path, MCPConfig{Name: "second", Command: "b"}))
	}

	wait := false
	require.NoError(t, updateConfigFile(path, func(cfg *Config) error {
		unlock, err := filelock.TryLock(lockPath)
		if err == nil {
			require.NoError(t, unlock())
			addSecond()
		} else {
			require.ErrorIs(t, err, filelock.ErrLocked)
			wait = true
		}
		cfg.MCPs["first"] = MCPConfig{Name: "first", Type: "stdio", Command: "a"}
		return nil
	}))
	if wait {
		addSecond()
	}

	cfg, err := loadConfigFile(path, SourceProject)
	require.NoError(t, err)
	assert.Contains(t, cfg.MCPs, "first")
	assert.Contains(t, cfg.MCPs, "second")
}

func TestConfigLockPath_OneLockPerFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "config.kdl")
	want, err := configLockPath(path)
	require.NoError(t, err)

	t.Chdir(dir)
	got, err := configLockPath("config.kdl")
	require.NoError(t, err)
	assert.Equal(t, want, got, "a relative path names the same lock")

	require.NoError(t, AddMCPConfigToFile(path, MCPConfig{Name: "m", Command: "c"}))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no lock file beside a project's config")
}
