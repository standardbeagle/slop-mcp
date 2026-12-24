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
		"uvx_":     {Command: "uvx", Args: []string{"slop_mcp"}},
		"cmd":      {Command: "cmd", Args: []string{"/c", "npx", "-y", "@standardbeagle/slop-mcp", "serve"}},
		"uv":       {Command: "uv", Args: []string{"tool", "run", "slop-mcp==0.15.0"}},
		"python":   {Command: "uvx", Args: []string{"--python", "3.12", "--from", "slop-mcp==0.15.0", "slop-mcp"}},
		"cache":    {Command: "npx", Args: []string{"--cache", "/tmp/npm", "@standardbeagle/slop-mcp"}},
		"slop-mcp": {Command: "wrapper.sh"},
		"with":     {Command: "uvx", Args: []string{"--with", "slop-mcp", "other-server"}},
		"files":    {Command: "npx", Args: []string{"-y", "mcp-server-filesystem", "slop-mcp"}},
		"remote":   {Type: "http", URL: "https://example.com/slop-mcp"},
	}
	want := []string{"files", "remote", "with"}

	assert.Equal(t, want, sortedMCPNames(selectImports(available, nil, "test")))
	assert.Equal(t, want, sortedMCPNames(selectImports(available, []string{"remote", "slop", "with", "files", "npx", "missing"}, "test")))
}
