package config

import (
	"fmt"
	"os"
	"testing"
)

// TestMain keeps the config locks out of the developer's own config directory.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "slop-mcp-config-test")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = os.Setenv("XDG_CONFIG_HOME", dir)
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}
