package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

func TestParseMCPAddArgs_Separator(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		command string
		cmdArgs []string
		scope   config.Scope
	}{
		{"the command's options are its own",
			[]string{"web", "--user", "--", "uvx", "my-server", "-p", "8080", "--local"},
			"uvx", []string{"my-server", "-p", "8080", "--local"}, config.ScopeUser},
		{"before the name",
			[]string{"--", "web", "uvx", "-h"},
			"uvx", []string{"-h"}, config.ScopeProject},
		{"a later separator belongs to the command",
			[]string{"figma", "--", "beaglectl", "secret", "run", "TOKEN", "--", "figma-query"},
			"beaglectl", []string{"secret", "run", "TOKEN", "--", "figma-query"}, config.ScopeProject},
		{"without one before the command, it is the command's",
			[]string{"figma", "beaglectl", "secret", "run", "TOKEN", "--", "figma-query", "--user"},
			"beaglectl", []string{"secret", "run", "TOKEN", "--", "figma-query"}, config.ScopeUser},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, showHelp, err := parseMCPAddArgs(tt.args)
			require.NoError(t, err)
			assert.False(t, showHelp)
			assert.Equal(t, tt.command, opts.command)
			assert.Equal(t, tt.cmdArgs, opts.cmdArgs)
			assert.Equal(t, tt.scope, opts.scope)
		})
	}

	_, _, err := parseMCPAddArgs([]string{"web", "--"})
	require.Error(t, err, "a separator is not a command")
}
