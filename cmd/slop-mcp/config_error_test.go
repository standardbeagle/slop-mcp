package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A file that does not load may be the one that has the MCP, so its error must
// not be turned into "not found".
func TestFindMCPConfigFromFiles_ReportsABrokenConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	old := getwd
	getwd = func() (string, error) { return dir, nil }
	t.Cleanup(func() { getwd = old })
	path := filepath.Join(dir, ".slop-mcp.kdl")
	require.NoError(t, os.WriteFile(path, []byte("mcp \"figma\" {\n url \"https://example.com\"\n devkey \"figma\"\n}\n"), 0o600))

	_, err := findMCPConfigFromFiles("figma")
	require.ErrorContains(t, err, path)
	require.ErrorContains(t, err, "devkey")
	require.NotContains(t, err.Error(), "not found")
}
