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
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(dir, "config.kdl")
	lockPath := configLockPath(UserConfigDirPath(), path)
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

func TestAddMCPConfig_WithoutUserConfigDir(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(notADir, nil, 0o600))
	for name, configHome := range map[string]string{"no home": "", "not usable": notADir} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", configHome)
			t.Setenv("HOME", "")
			t.Setenv("USERPROFILE", "")
			path := filepath.Join(t.TempDir(), "config.kdl")
			require.NoError(t, AddMCPConfigToFile(path, MCPConfig{Name: "m", Command: "c"}))
			cfg, err := loadConfigFile(path, SourceProject)
			require.NoError(t, err)
			assert.Contains(t, cfg.MCPs, "m")
		})
	}
}

func TestAddMCPConfig_NoLockFileInProject(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, AddMCPConfigToFile("config.kdl", MCPConfig{Name: "a", Command: "c"}))
	require.NoError(t, AddMCPConfigToFile(filepath.Join(dir, "config.kdl"), MCPConfig{Name: "b", Command: "c"}))

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "a lock file beside a project's config")
	locks, err := os.ReadDir(filepath.Join(UserConfigDirPath(), "locks"))
	require.NoError(t, err)
	assert.Len(t, locks, 1, "a relative and an absolute path take the same lock")
}
