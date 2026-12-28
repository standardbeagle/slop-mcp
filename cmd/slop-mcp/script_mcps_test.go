package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// TestMain lets the test binary stand in for two programs: SLOP_TEST_MCP=serve
// makes it an MCP server whose tool says whether it has a PATH, and
// SLOP_TEST_MAIN=1 makes it slop-mcp itself.
func TestMain(m *testing.M) {
	switch {
	case os.Getenv("SLOP_TEST_MCP") == "serve":
		s := mcp.NewServer(&mcp.Implementation{Name: "probe", Version: "1"}, nil)
		mcp.AddTool(s, &mcp.Tool{Name: "path_is_set", Description: "whether PATH is set"},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
				text := fmt.Sprintf("PATH set: %t", os.Getenv("PATH") != "")
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
			})
		_ = s.Run(context.Background(), &mcp.StdioTransport{})
	case os.Getenv("SLOP_TEST_MAIN") != "":
		main()
	default:
		os.Exit(m.Run())
	}
}

// A server with an env block of its own got nothing but that block from run and
// monitor: no PATH, no HOME.
func TestScriptMCPs_KeepTheEnvironment(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)
	home, project := t.TempDir(), t.TempDir()
	config := fmt.Sprintf("mcp \"probe\" {\n    command %q\n    env {\n        SLOP_TEST_MCP \"serve\"\n    }\n}\n"+
		"mcp \"broken\" {\n    command \"no-such-command-here\"\n}\n", exe)
	require.NoError(t, os.WriteFile(filepath.Join(project, ".slop-mcp.kdl"), []byte(config), 0o600))

	for name, args := range map[string][]string{
		"run":     {"run", "--timeout=60s", "-e", "probe.path_is_set()"},
		"monitor": {"monitor", "--timeout=60s", "-e", "print(probe.path_is_set())"},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(exe, args...)
			cmd.Dir = project
			cmd.Env = append(os.Environ(), "SLOP_TEST_MAIN=1", "HOME="+home, "USERPROFILE="+home,
				"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_CACHE_HOME="+filepath.Join(home, "cache"),
				"XDG_RUNTIME_DIR="+home)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			require.NoError(t, err, "stderr: %s", stderr.String())
			require.Contains(t, string(out), "PATH set: true")
			require.NotContains(t, stderr.String(), "no-such-command-here", "a server the script does not call is not started")
		})
	}
}

// Both commands ask the model of the project's config.
func TestScripts_CallALanguageModel(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"key %t"},"finish_reason":"stop"}]}`, r.Header.Get("Authorization") == "Bearer k-1")
	}))
	defer provider.Close()
	home, project := t.TempDir(), t.TempDir()
	config := fmt.Sprintf("llm {\n    provider \"test\" {\n        base_url %q\n        api_key_env \"SLOP_TEST_KEY\"\n        model \"m\"\n    }\n}\n", provider.URL)
	require.NoError(t, os.WriteFile(filepath.Join(project, ".slop-mcp.kdl"), []byte(config), 0o600))

	for name, args := range map[string][]string{
		"run":     {"run", "--timeout=60s", "-e", `llm.call("hi")`},
		"monitor": {"monitor", "--timeout=60s", "-e", `print(llm.call("hi"))`},
	} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command(exe, args...)
			cmd.Dir = project
			cmd.Env = append(os.Environ(), "SLOP_TEST_MAIN=1", "SLOP_TEST_KEY=k-1", "HOME="+home, "USERPROFILE="+home,
				"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_CACHE_HOME="+filepath.Join(home, "cache"),
				"XDG_RUNTIME_DIR="+home)
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			require.NoError(t, err, "stderr: %s", stderr.String())
			require.Contains(t, string(out), "key true")
		})
	}
}
