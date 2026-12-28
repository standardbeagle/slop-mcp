package registry

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// slowTransport is a server that takes until release to close.
type slowTransport struct {
	mcp.Transport
	closing chan<- struct{}
	release <-chan struct{}
}

type slowConnection struct {
	mcp.Connection
	t slowTransport
}

func (t slowTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	return &slowConnection{Connection: conn, t: t}, err
}

func (c *slowConnection) Close() error {
	c.t.closing <- struct{}{}
	<-c.t.release
	return c.Connection.Close()
}

// connectSlowServer adds a connected MCP and returns a channel that hears when
// its session starts to close.
func connectSlowServer(t *testing.T, r *Registry, name string, release <-chan struct{}) <-chan struct{} {
	t.Helper()
	cfg := config.MCPConfig{Name: name, Command: name}
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, nil)
	_, err := server.Connect(context.Background(), serverSide, nil)
	require.NoError(t, err)
	closing := make(chan struct{}, 10) // the SDK may close one connection twice
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(context.Background(), slowTransport{clientSide, closing, release}, nil)
	require.NoError(t, err)
	r.SetConfigured(cfg)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.connections[name] = &mcpConnection{session: session, config: cfg}
	r.states[name].state = StateConnected
	return closing
}

// The client may kill slop-mcp while the first server is still closing, so the
// others must be closing by then too, and Status must answer meanwhile.
func TestClose_SlowServerHoldsNothingUp(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	release := make(chan struct{})
	var closing []<-chan struct{}
	for _, name := range []string{"a", "b", "c"} {
		closing = append(closing, connectSlowServer(t, r, name, release))
	}

	closed := make(chan error, 1)
	go func() { closed <- r.Close() }()

	timeout := time.After(20 * time.Second)
	for _, c := range closing {
		select {
		case <-c:
		case <-timeout:
			close(release)
			t.Fatal("a server waits for another one to close first")
		}
	}
	status := make(chan []MCPFullStatus, 1)
	go func() { status <- r.Status() }()
	select {
	case s := <-status:
		assert.Len(t, s, len(closing))
	case <-timeout:
		t.Error("Status waits for the servers to close")
	}

	close(release)
	require.NoError(t, <-closed)
}

// A server that never finishes closing must not keep slop-mcp alive.
func TestClose_GivesUpOnAServerThatNeverCloses(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	release := make(chan struct{})
	defer close(release)
	connectSlowServer(t, r, "stuck", release)

	closed := make(chan error, 1)
	go func() { closed <- r.closeWithin(time.Millisecond) }()
	select {
	case err := <-closed:
		assert.ErrorContains(t, err, "stuck")
	case <-time.After(20 * time.Second):
		t.Fatal("Close waits for good")
	}
}

// slop-mcp may end while a server that nobody uses any more is still closing.
// Close has to wait for it, and to end it at the limit, or it stays behind.
func TestClose_KnowsOfAServerThatIsBeingClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		end  func(*testing.T, *Registry) error
		left string
	}{
		"disconnect": {func(_ *testing.T, r *Registry) error { return r.Disconnect(context.Background(), "srv") }, "srv"},
		"unregister": {func(_ *testing.T, r *Registry) error { return r.Unregister(context.Background(), "srv") }, "srv"},
		"reconnect":  {func(_ *testing.T, r *Registry) error { return reconnectToNothing(r) }, "srv"},
		// The attempt to connect the new server is not over either.
		"replace": {func(t *testing.T, r *Registry) error {
			return r.Connect(context.Background(), fakeMCP(t, "srv", "serve", "0s"))
		}, "srv, srv"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newTestRegistryWithCache(t)
			release := make(chan struct{})
			closing := connectSlowServer(t, r, "srv", release)
			ended := make(chan error, 1)
			go func() { ended <- tc.end(t, r) }()
			receive(t, closing, "the server is not closed")

			// Long enough for the server that replaces it to close.
			err := r.closeWithin(200 * time.Millisecond)
			close(release)
			require.NoError(t, receive(t, ended, "waits for good"))
			assert.ErrorContains(t, err, "still closing after 200ms: "+tc.left)
		})
	}
}
