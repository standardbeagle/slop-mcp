package registry

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func statusError(t *testing.T, r *Registry, name string) string {
	t.Helper()
	for _, s := range r.Status() {
		if s.Name == name {
			return s.Error
		}
	}
	t.Fatalf("no status for %s", name)
	return ""
}

// "EOF" does not tell a user that the server wants an API key; its stderr does.
func TestConnectError_CarriesServerStderr(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	cfg := fakeMCP(t, "needs-key", "fail", "")
	cfg.Env["SLOP_TEST_MCP_CRASH"] = "1"

	err := r.Connect(context.Background(), cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to connect to MCP needs-key")
	assert.Contains(t, err.Error(), fakeCrash)
	assert.Contains(t, statusError(t, r, "needs-key"), fakeCrash)
}

func TestConnectError_MasksSecretsFromOutsideTheEnvBlock(t *testing.T) {
	connect := func(t *testing.T, args ...string) {
		r, _ := newTestRegistryWithCache(t)
		defer r.Close()
		cfg := fakeMCP(t, "leaky", "fail", "")
		cfg.Env["SLOP_TEST_MCP_CRASH"] = "1"
		cfg.Args = args
		err := r.Connect(context.Background(), cfg)
		require.ErrorContains(t, err, "***")
		assert.NotContains(t, err.Error(), fakeCrash)
	}
	t.Run("argument", func(t *testing.T) { connect(t, "--api-key", fakeCrash) })
	t.Run("inherited", func(t *testing.T) {
		t.Setenv("SLOP_TEST_INHERITED_KEY", fakeCrash)
		connect(t)
	})
}

func TestCallError_CarriesStderrOfACrash(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	cfg := fakeMCP(t, "crasher", "serve", "")
	cfg.Env["SLOP_TEST_MCP_CRASH"] = "1"
	require.NoError(t, r.Connect(context.Background(), cfg))

	_, err := r.ExecuteTool(context.Background(), "crasher", "new_tool", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection lost calling tool 'new_tool'")
	assert.Contains(t, err.Error(), fakeCrash)
	assert.Contains(t, statusError(t, r, "crasher"), fakeCrash)
}

func TestStderrTail_NothingToAdd(t *testing.T) {
	var none *stderrTail
	assert.Equal(t, assert.AnError, none.explain(assert.AnError), "a server without a process")
	assert.Equal(t, assert.AnError, newStderrTail(nil, nil, nil).explain(assert.AnError))
}

func TestStderrTail_KeepsTheEnd(t *testing.T) {
	const line = "an old line of output\n"
	tail := newStderrTail(nil, nil, nil)
	for range 1000 {
		n, err := tail.Write([]byte(line))
		require.NoError(t, err)
		require.Equal(t, len(line), n)
	}
	_, _ = tail.Write([]byte("the last line\n"))

	text := tail.text()
	assert.LessOrEqual(t, len(text), stderrShown+len("...\n"))
	assert.True(t, strings.HasPrefix(text, "...\n"+line), "starts at a whole line: %q", text[:40])
	assert.True(t, strings.HasSuffix(text, "the last line"))
	assert.ErrorIs(t, tail.explain(assert.AnError), assert.AnError)
}

func TestStderrTail_LineEdges(t *testing.T) {
	whole := strings.Repeat("k", stderrShown)
	tail := newStderrTail(nil, nil, nil)
	_, _ = tail.Write([]byte("cut off\n" + whole + "\n"))
	assert.Equal(t, "...\n"+whole, tail.text(), "a line that fits exactly is kept")

	// One line longer than the limit keeps its end, where the reason usually is.
	tail = newStderrTail(nil, nil, nil)
	_, _ = tail.Write([]byte(strings.Repeat("x", 3*stderrKept) + " reason: disk full\n"))
	assert.True(t, strings.HasSuffix(tail.text(), "reason: disk full"))
}

func TestStderrTail_MasksConfiguredValues(t *testing.T) {
	tail := newStderrTail(map[string]string{
		"API_KEY": "sk-0123456789", "LONGER": "sk-0123456789-suffix", "DB_PASSWORD": "1234", "MODE": "debug",
	}, nil, nil)
	_, _ = tail.Write([]byte("debug: rejected sk-0123456789, sk-0123456789-suffix and 1234\n"))
	assert.Equal(t, "debug: rejected ***, *** and ***", tail.text())

	// A secret across the edge of what is shown must be masked before the cut.
	pem := strings.Repeat("0123456789abcdef\n", 60)
	tail = newStderrTail(map[string]string{"PEM": pem}, nil, nil)
	_, _ = tail.Write([]byte(pem + strings.Repeat("z", stderrShown-100) + "\n"))
	assert.NotContains(t, tail.text(), "0123456789abcdef")
}

// A server's key does not have to come from its env block: it can inherit it, or
// get it as an argument.
func TestStderrTail_MasksInheritedAndArgumentSecrets(t *testing.T) {
	tail := newStderrTail(nil,
		[]string{"OPENAI_API_KEY=sk-inherited", "DATABASE_URL=postgres://app:db-password@db.example/app", "HOME=/home/someone"},
		[]string{"--api-key", "sk-separate", "--token=sk-joined", "--header", "Authorization: Bearer sk-header",
			"-c", `CLIENT_SECRET="sk-script" exec server`, "--dir", "/srv/data"})
	for _, secret := range []string{"sk-inherited", "db-password", "sk-separate", "sk-joined", "sk-header", "sk-script"} {
		_, _ = tail.Write([]byte("rejected " + secret + "\n"))
	}
	_, _ = tail.Write([]byte("in /home/someone and /srv/data\n"))
	assert.Equal(t, strings.Repeat("rejected ***\n", 6)+"in /home/someone and /srv/data", tail.text())

	tail = newStderrTail(map[string]string{"AUTH_HEADER": "Bearer sk-scheme"}, nil, nil)
	_, _ = tail.Write([]byte("sk-scheme or Bearer sk-scheme"))
	assert.Equal(t, "*** or ***", tail.text())
}

// A secret larger than the buffer, or cut by its edge, never matches as a whole.
func TestStderrTail_MasksASecretCutByTheBuffer(t *testing.T) {
	var large strings.Builder
	for i := range 2 * stderrKept / 8 {
		fmt.Fprintf(&large, "%07d\n", i)
	}
	tail := newStderrTail(map[string]string{"PEM": large.String()}, nil, nil)
	_, _ = tail.Write([]byte(large.String() + "bad key\n"))
	assert.Equal(t, "bad key", tail.text())
}
