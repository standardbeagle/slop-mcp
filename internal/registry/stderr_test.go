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

// A server's key does not have to be a whole value of its env block: it can
// inherit it, get it as an argument, or as a part of either.
func TestStderrTail_MasksSecretsWhereverTheyWereGiven(t *testing.T) {
	const secret = "sk-0123"
	for _, text := range []string{
		"API_KEY=" + secret, "OPENAI_APIKEY=" + secret, "accessToken=" + secret, "DB_PWD=" + secret, "API_KEY2=" + secret,
		"DATABASE_URL=postgres://app:" + secret + "@db.example/app",
		"X_HEADERS=Authorization: Bearer " + secret,
		"--token=" + secret,
		"--header=Authorization: Bearer " + secret,
		"Authorization: token " + secret,
		"--header=X-API-Key:" + secret,
		"--env=API_KEY=" + secret,
		"https://host.example/mcp?api_key=" + secret + "&mode=x",
		`{"api_key":"` + secret + `","mode":"x"}`,
		`{\"apiKey\": \"` + secret + `\"}`,
		`CLIENT_SECRET="` + secret + `" exec server`,
	} {
		name, value, ok := strings.Cut(text, "=")
		if !ok {
			name, value = "SETTING", text
		}
		for from, tail := range map[string]*stderrTail{
			"env":       newStderrTail(map[string]string{name: value}, nil, nil),
			"inherited": newStderrTail(nil, []string{text}, nil),
			"argument":  newStderrTail(nil, nil, []string{"-c", text}),
		} {
			_, _ = tail.Write([]byte("rejected " + secret))
			assert.Equal(t, "rejected ***", tail.text(), "%s %s", from, text)
		}
	}
	tail := newStderrTail(nil, nil, []string{"--api-key", secret})
	_, _ = tail.Write([]byte("rejected " + secret))
	assert.Equal(t, "rejected ***", tail.text())
}

func TestStderrTail_KeepsWhatIsNoSecret(t *testing.T) {
	const out = "4096 true someone cannot open /srv/key.pem in /srv/data"
	tail := newStderrTail(map[string]string{"MAX_TOKENS": "4096", "USE_AUTH": "true"},
		[]string{"MAX_TOKENS=4096", "DISABLE_AUTH=true", "GIT_AUTHOR_NAME=someone", "PWD=/srv/data", "SHIPPING=open"},
		[]string{"--key-file", "/srv/key.pem", "--dir", "/srv/data"})
	_, _ = tail.Write([]byte(out))
	assert.Equal(t, out, tail.text())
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
