//go:build unix

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A script that is stopped while a server is starting leaves nothing of that
// server behind. The server here never answers, and has a child that notices
// neither the end of its input nor SIGTERM.
func TestScriptStopped_EndsAStartingServer(t *testing.T) {
	exe, err := os.Executable()
	require.NoError(t, err)
	const server = `sh -c 'trap "" TERM; echo $$ >"$0"; exec sleep 600' "$0" </dev/null >/dev/null 2>&1 & exec wc`
	for name, c := range map[string]struct {
		args []string
		sig  syscall.Signal // 0: the script's own time limit
	}{
		"run, time limit":        {args: []string{"run", "--timeout=3s", "-e", "slow.tool()"}},
		"run, terminal closed":   {[]string{"run", "--timeout=60s", "-e", "slow.tool()"}, syscall.SIGHUP},
		"monitor, asked to stop": {[]string{"monitor", "--timeout=60s", "-e", "slow.tool()"}, syscall.SIGTERM},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.sig == syscall.SIGHUP && signal.Ignored(syscall.SIGHUP) {
				t.Skip("the tests themselves run under nohup")
			}
			home, project := t.TempDir(), t.TempDir()
			up := filepath.Join(home, "up")
			config := fmt.Sprintf("mcp \"slow\" {\n    command \"sh\"\n    args \"-c\" %q %q\n}\n", server, up)
			require.NoError(t, os.WriteFile(filepath.Join(project, ".slop-mcp.kdl"), []byte(config), 0o600))
			cmd := exec.Command(exe, c.args...)
			cmd.Dir = project
			cmd.Env = append(os.Environ(), "SLOP_TEST_MAIN=1", "HOME="+home,
				"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_CACHE_HOME="+filepath.Join(home, "cache"),
				"XDG_RUNTIME_DIR="+home)
			require.NoError(t, cmd.Start())
			ended := make(chan struct{})
			go func() { _ = cmd.Wait(); close(ended) }()

			child := 0
			require.Eventually(t, func() bool {
				text, _ := os.ReadFile(up)
				child, _ = strconv.Atoi(strings.TrimSpace(string(text)))
				return child > 1
			}, 20*time.Second, 10*time.Millisecond, "the server was not started")
			there := func() bool { return syscall.Kill(child, 0) == nil }
			t.Cleanup(func() {
				if there() {
					_ = syscall.Kill(child, syscall.SIGKILL)
				}
			})
			if c.sig != 0 {
				require.NoError(t, cmd.Process.Signal(c.sig))
			}
			select {
			case <-ended:
			case <-time.After(25 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatal("slop-mcp goes on")
			}
			require.Eventually(t, func() bool { return !there() }, 5*time.Second, 10*time.Millisecond,
				"the server's child is still there")
		})
	}
}
