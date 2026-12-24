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
