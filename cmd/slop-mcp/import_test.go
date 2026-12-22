package main

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

func TestSelectImports_LeavesOutSlopMCPItself(t *testing.T) {
	available := map[string]config.MCPConfig{
		"slop":     {Command: "slop-mcp", Args: []string{"serve"}}, // the name our README uses
		"by-path":  {Command: "/opt/bin/slop-mcp"},
		"windows":  {Command: `C:\Tools\slop-mcp.exe`},
		"npx":      {Command: "npx", Args: []string{"-y", "@standardbeagle/slop-mcp@latest", "serve"}},
		"uvx":      {Command: "uvx", Args: []string{"slop-mcp"}},
		"cmd":      {Command: "cmd", Args: []string{"/c", "npx", "-y", "@standardbeagle/slop-mcp", "serve"}},
		"uv":       {Command: "uv", Args: []string{"tool", "run", "slop-mcp==0.15.0"}},
		"slop-mcp": {Command: "wrapper.sh"},
		"files":    {Command: "npx", Args: []string{"-y", "mcp-server-filesystem", "slop-mcp"}},
		"remote":   {Type: "http", URL: "https://example.com/slop-mcp"},
	}
	want := []string{"files", "remote"}

	assert.Equal(t, want, sortedMCPNames(selectImports(available, nil, "test")))
	assert.Equal(t, want, sortedMCPNames(selectImports(available, []string{"remote", "slop", "files", "npx", "missing"}, "test")))
}
