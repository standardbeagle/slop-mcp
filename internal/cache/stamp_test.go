package cache

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatches_UpgradedBinaryInvalidatesEntry(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "server")
	require.NoError(t, os.WriteFile(bin, []byte("v1"), 0o755))
	cfg := config.MCPConfig{Name: "s", Type: "command", Command: bin}
	entry := &CacheEntry{ConfigHash: ConfigHash(cfg), CommandStamp: CommandStamp(cfg), EveryPage: true}
	assert.True(t, entry.Matches(cfg))

	require.NoError(t, os.WriteFile(bin, []byte("v2, longer"), 0o755))
	assert.False(t, entry.Matches(cfg), "a replaced binary may offer other tools")
}

func TestMatches_SameSizeRebuildInvalidatesEntry(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "server")
	require.NoError(t, os.WriteFile(bin, []byte("v1"), 0o755))
	cfg := config.MCPConfig{Command: bin}
	entry := &CacheEntry{ConfigHash: ConfigHash(cfg), CommandStamp: CommandStamp(cfg), EveryPage: true}
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(bin, later, later))
	assert.False(t, entry.Matches(cfg))
}

func TestMatches_RetargetedSymlinkInvalidatesEntry(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "server")
	old := time.Now().Add(-time.Hour)
	for _, v := range []string{"a", "b"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, v), []byte("same"), 0o755))
		require.NoError(t, os.Chtimes(filepath.Join(dir, v), old, old))
	}
	if err := os.Symlink(filepath.Join(dir, "a"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	cfg := config.MCPConfig{Command: link}
	entry := &CacheEntry{ConfigHash: ConfigHash(cfg), CommandStamp: CommandStamp(cfg), EveryPage: true}
	require.NoError(t, os.Remove(link))
	require.NoError(t, os.Symlink(filepath.Join(dir, "b"), link))
	assert.False(t, entry.Matches(cfg))
}

func TestMatches_EntryWithoutStampIsRefreshedOnceForCommandsOnly(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "server")
	require.NoError(t, os.WriteFile(bin, []byte("v1"), 0o755))
	cmd := config.MCPConfig{Command: bin}
	assert.False(t, (&CacheEntry{ConfigHash: ConfigHash(cmd), EveryPage: true}).Matches(cmd))

	url := config.MCPConfig{Type: "http", URL: "https://example.com/mcp"}
	assert.True(t, (&CacheEntry{ConfigHash: ConfigHash(url), EveryPage: true}).Matches(url))
	assert.False(t, (&CacheEntry{ConfigHash: ConfigHash(url)}).Matches(url), "may lack the tools after the first page")
	assert.False(t, (*CacheEntry)(nil).Matches(url))
}

func TestExpired(t *testing.T) {
	now := time.Now()
	for name, tt := range map[string]struct {
		age  time.Duration
		want bool
	}{
		"new":           {0, false},
		"almost a day":  {MaxAge - time.Second, false},
		"a day":         {MaxAge, true},
		"in the future": {-time.Hour, true},
	} {
		assert.Equal(t, tt.want, (&CacheEntry{CachedAt: now.Add(-tt.age)}).Expired(now), name)
	}
	assert.True(t, (&CacheEntry{}).Expired(now), "an entry without a date")
}
