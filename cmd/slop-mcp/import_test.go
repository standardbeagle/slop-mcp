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

func TestIsSlopMCP_BehindGoRunAndShells(t *testing.T) {
	const pkg = "github.com/standardbeagle/slop-mcp/cmd/slop-mcp"
	for _, tc := range []struct {
		itself  bool
		command string
		args    []string
	}{
		{true, "go", []string{"run", pkg + "@latest", "serve"}},
		{true, "go", []string{"run", "./cmd/slop-mcp/", "serve"}},
		{true, "/usr/local/go/bin/go", []string{"run", "-C", "/src", "-tags", "mcp_go_client_oauth", "./cmd/slop-mcp"}},
		{true, "go.exe", []string{"run", `.\cmd\slop-mcp`}},
		{false, "go", []string{"run", "./cmd/other", "slop-mcp"}},
		{false, "go", []string{"run", "github.com/standardbeagle/slop-mcp/cmd/memory-cli"}},
		{false, "go", []string{"run", "-C", "/src/slop-mcp", "./cmd/other"}},

		{true, "sh", []string{"-c", "slop-mcp serve"}},
		{true, "/bin/bash", []string{"-lc", "exec '/opt/my tools/slop-mcp' serve"}},
		{true, "bash", []string{"-o", "pipefail", "-c", "cd /src && LOG=1 npx -y @standardbeagle/slop-mcp 2>/dev/null"}},
		{true, "zsh", []string{"-l", "-c", ". ~/.profile; uvx slop-mcp"}},
		{true, "sh", []string{"-c", "cd /src\ngo run ./cmd/slop-mcp"}},
		{true, "sh", []string{"-c", `sh -c "slop-mcp serve"`}},
		{true, "cmd", []string{"/c", "bash", "-c", "slop-mcp serve"}},
		{true, "env", []string{"LOG=1", "slop-mcp", "serve"}},
		{false, "sh", []string{"-c", "other-server --root slop-mcp"}},
		{false, "sh", []string{"-c", "other-server --note 'first; slop-mcp serve'"}},
		{false, "sh", []string{"-c", "cd slop-mcp && other-server"}},
		{false, "bash", []string{"wrapper.sh", "slop-mcp"}},
		{false, "bash", []string{"-c"}},
		{false, "bash", []string{"-c", ""}},
		{false, "env", nil},
	} {
		assert.Equal(t, tc.itself, isSlopMCP("srv", config.MCPConfig{Command: tc.command, Args: tc.args}), "%s %q", tc.command, tc.args)
	}
}
