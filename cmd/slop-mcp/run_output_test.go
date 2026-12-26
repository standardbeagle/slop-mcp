package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/stretchr/testify/require"
)

// runScript runs `slop-mcp run` as a program of its own, without any config.
func runScript(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	home := t.TempDir()
	cmd := exec.Command(exe, append([]string{"run", "--timeout=60s"}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "SLOP_TEST_MAIN=1", "HOME="+home, "USERPROFILE="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"XDG_RUNTIME_DIR="+home)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func TestRun_PrintsPlainValues(t *testing.T) {
	const script = `emit(9007199254740993)
emit([1, "two", {"three": 3}])
emit("<text>")
[9007199254740993, none]`

	t.Run("text", func(t *testing.T) {
		out, stderr, err := runScript(t, "-e", script)
		require.NoError(t, err, stderr)
		result, emitted, found := strings.Cut(out, "\nEmitted values:\n")
		require.True(t, found, out)
		require.JSONEq(t, `[9007199254740993, null]`, result)
		require.Contains(t, result, "9007199254740993")
		require.Contains(t, emitted, "  [0] 9007199254740993\n")
		require.Contains(t, emitted, "\"two\"")
		require.Contains(t, emitted, "  [2] <text>\n")
		require.NotContains(t, out, "Elements")
		require.NotContains(t, out, "Value\"")
	})

	t.Run("json", func(t *testing.T) {
		out, stderr, err := runScript(t, "--json", "-e", script)
		require.NoError(t, err, stderr)
		require.JSONEq(t, `{"result": [9007199254740993, null], "emitted": [9007199254740993, [1, "two", {"three": 3}], "<text>"]}`, out)
		require.Equal(t, 2, strings.Count(out, "9007199254740993"), "JSONEq compares rounded numbers")
	})

	t.Run("no result", func(t *testing.T) {
		out, stderr, err := runScript(t, "-e", "none")
		require.NoError(t, err, stderr)
		require.Empty(t, out)
	})
}

func TestRun_ReportsWhatJSONCannotHold(t *testing.T) {
	out, stderr, err := runScript(t, "--json", "-e", `float("nan")`)
	require.Error(t, err)
	require.Empty(t, out)
	require.Contains(t, stderr, "Error writing the output")
}

func TestRun_AnErrorValueKeepsItsText(t *testing.T) {
	require.Equal(t, []any{map[string]any{"e": "gone"}}, plainValue([]any{map[string]any{"e": errors.New("gone")}}))
}

func TestRun_HelpExamplesParse(t *testing.T) {
	help, stderr, err := runScript(t, "--help")
	require.NoError(t, err, stderr)
	rt := builtins.NewRuntime()
	defer rt.Close()
	examples := regexp.MustCompile(`run -e '([^<'][^']*)'`).FindAllStringSubmatch(help, -1)
	require.NotEmpty(t, examples)
	for _, example := range examples {
		_, err := rt.Parse(example[1])
		require.NoError(t, err, example[1])
	}
}
