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
func TestRunSlop_Assignments(t *testing.T) {
	s := mockServer(nil)
	for script, want := range map[string]any{
		"total = 0\nfor i in range(4):\n    total = total + i\ntotal": int64(6),
		"n = 1\ndef add():\n    n += 1\nadd()\nn":                     int64(2),
		"n = 1\ndef change():\n    n = 2\nchange()\nn":                int64(1),
		"[1, {\"a\": 2}] == [1, {\"a\": 2}]":                          true,
		"7.5 % 2":                                                     1.5,
	} {
		got, err := runScript(t, s, script)
		require.NoError(t, err, script)
		require.EqualValues(t, want, got, script)
	}
	_, err := runScript(t, s, "for i in range(2):\n    if i == 0:\n        best = 10\n    last = best\nlast")
	require.ErrorContains(t, err, "best", "a round does not see what the one before assigned")
}

func TestRunSlop_NoEnvironment(t *testing.T) {
	t.Setenv("SLOP_LIMITS_TEST", "from-the-environment")
	s := mockServer(nil)
	for _, script := range []string{
		`env_get("SLOP_LIMITS_TEST")`, `env_get("SLOP_LIMITS_TEST", "other")`, "env_mode()", "env_debug()",
	} {
		got, err := runScript(t, s, script)
		require.ErrorContains(t, err, "was removed", script)
		require.ErrorContains(t, err, "as an argument", script)
		require.NotContains(t, err.Error(), "from-the-environment")
		require.Nil(t, got, script)
	}
}
