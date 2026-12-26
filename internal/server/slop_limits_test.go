package server

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func runScript(t *testing.T, s *Server, script string) (any, error) {
	t.Helper()
	_, out, err := s.handleRunSlop(context.Background(), &mcp.CallToolRequest{}, RunSlopInput{Script: script})
	return out.Result, err
}

// Endless recursion used up the stack, which Go cannot recover from: it ended
// slop-mcp, and this test binary, with every session.
func TestRunSlop_EndlessRecursionIsAnError(t *testing.T) {
	s := mockServer(nil)
	for name, script := range map[string]string{
		"function":      "def f(n):\n    return f(n + 1)\nf(0)",
		"through map":   "def f(n):\n    return map([n], f)\nf(0)",
		"caught":        "def f(n):\n    try:\n        return f(n + 1)\n    catch e:\n        return missing\nf(0)",
		"two functions": "def a(n):\n    return b(n)\ndef b(n):\n    return a(n)\na(0)",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runScript(t, s, script)
			require.ErrorContains(t, err, "call depth limit")
			got, err := runScript(t, s, "1 + 2")
			require.NoError(t, err, "the next script must run")
			require.EqualValues(t, 3, got)
		})
	}
}

// What scripts rely on, across versions of slop.
func TestRunSlop_AssignmentsAndEnv(t *testing.T) {
	t.Setenv("SLOP_LIMITS_TEST", "here")
	s := mockServer(nil)
	for script, want := range map[string]any{
		"total = 0\nfor i in range(4):\n    total = total + i\ntotal": int64(6),
		"n = 1\ndef add():\n    n += 1\nadd()\nn":                     int64(2),
		`env_get("SLOP_LIMITS_TEST")`:                                 "here",
		`env_get("SLOP_LIMITS_TEST_MISSING", "other")`:                "other",
	} {
		got, err := runScript(t, s, script)
		require.NoError(t, err, script)
		require.EqualValues(t, want, got, script)
	}
}
