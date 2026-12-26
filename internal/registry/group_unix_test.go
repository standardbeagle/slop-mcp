//go:build unix

package registry

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

const (
	// Neither notices that the server's input ended, nor holds any of its pipes.
	deafChild   = `trap "" TERM; echo $$ >"$UP"; exec sleep 600`
	politeChild = `trap "echo bye >&9; exit" TERM; echo $$ >"$UP"; sleep 600 & wait`
)

// withChild wraps a fake server the way npx or sh -c does: the started process
// first starts child, and becomes the server once child has written its number
// to the file $UP. The channel gets what child wrote to its descriptor 9, when
// every process that child became or started is gone.
func withChild(t *testing.T, mode, start, child string) (config.MCPConfig, <-chan string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fifo")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	cfg := fakeMCP(t, "srv", mode, "0s")
	cfg.Env["UP"] = path + ".up"
	cfg.Args = []string{"-c", start + ` sh -c "$2" 9>"$3" </dev/null >/dev/null 2>&1 &
		while ! [ -s "$UP" ]; do sleep 0.01; done; exec "$1"`,
		"sh", cfg.Command, child, path}
	cfg.Command = "sh"

	said := make(chan string, 1)
	go func() {
		f, err := os.Open(path) // opens when the child does
		if err != nil {
			said <- err.Error()
			return
		}
		defer f.Close()
		all, _ := io.ReadAll(f)
		said <- string(all)
	}()
	return cfg, said
}

func TestClose_EndsWhatTheServerStarted(t *testing.T) {
	for name, end := range map[string]func(*Registry) error{
		"disconnect": func(r *Registry) error { return r.Disconnect(context.Background(), "srv") },
		"unregister": func(r *Registry) error { return r.Unregister(context.Background(), "srv") },
		"shutdown":   func(r *Registry) error { return r.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newTestRegistryWithCache(t)
			r.groupGrace = 50 * time.Millisecond
			defer r.Close()
			cfg, said := withChild(t, "serve", "", deafChild)
			require.NoError(t, r.Connect(context.Background(), cfg))
			require.NoError(t, end(r))
			receive(t, said, "the server's child is still there")
		})
	}
}

// A server that does not get through the handshake leaves nothing behind either.
func TestConnect_FailureEndsWhatTheServerStarted(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.groupGrace = 50 * time.Millisecond
	defer r.Close()
	cfg, said := withChild(t, "fail", "", deafChild)
	require.Error(t, r.Connect(context.Background(), cfg))
	receive(t, said, "the server's child is still there")
}

// What is left is asked to end before it is killed.
func TestClose_LetsTheChildrenEndInOrder(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.groupGrace = 20 * time.Second
	defer r.Close()
	cfg, said := withChild(t, "serve", "", politeChild)
	require.NoError(t, r.Connect(context.Background(), cfg))
	require.NoError(t, r.Disconnect(context.Background(), "srv"))
	assert.Equal(t, "bye\n", receive(t, said, "the server's child is still there"))
}

// Who gives up on a close kills the children with the server.
func TestClose_GivingUpKillsWhatTheServerStarted(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.groupGrace = 10 * time.Minute
	r.closeWait = 300 * time.Millisecond
	defer r.Close()
	cfg, said := withChild(t, "serve", "", deafChild)
	require.NoError(t, r.Connect(context.Background(), cfg))
	require.NoError(t, r.Disconnect(context.Background(), "srv"))
	receive(t, said, "the server's child is still there")
}

// agnt and lci start a daemon that serves every client and outlives them. It
// has a process group of its own.
func TestClose_LeavesADaemonAlone(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("needs setsid")
	}
	r, _ := newTestRegistryWithCache(t)
	r.groupGrace = 50 * time.Millisecond
	defer r.Close()
	cfg, said := withChild(t, "serve", "setsid", deafChild)
	require.NoError(t, r.Connect(context.Background(), cfg))
	data, err := os.ReadFile(cfg.Env["UP"])
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)
	require.Greater(t, pid, 1)
	require.NoError(t, r.Disconnect(context.Background(), "srv"))

	select {
	case <-said:
		t.Error("the daemon ended with the server")
	case <-time.After(200 * time.Millisecond):
	}
	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
	receive(t, said, "the daemon is still there")
}

// A server that is still starting is in no connection yet, so Close has to know
// of the attempt.
func TestClose_EndsAServerThatIsStillConnecting(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.groupGrace = 50 * time.Millisecond
	cfg, said := withChild(t, "serve", "", deafChild)
	cfg.Args[3] = "wc" // reads until its input ends, and answers nothing
	r.SetConfigured(cfg)
	connected := make(chan error, 1)
	go func() { connected <- r.EnsureConnected(context.Background(), "srv") }()
	require.Eventually(t, func() bool {
		up, err := os.ReadFile(cfg.Env["UP"])
		return err == nil && len(up) > 0
	}, 20*time.Second, 10*time.Millisecond, "the server was not started")

	require.NoError(t, r.Close())
	require.Error(t, receive(t, connected, "the attempt goes on"))
	receive(t, said, "the server's child is still there")
	require.ErrorIs(t, r.EnsureConnected(context.Background(), "srv"), errRegistryClosed)
}
