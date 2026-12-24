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

// The client may kill slop-mcp while the first server is still closing, so the
// others must be closing by then too, and Status must answer meanwhile.
func TestClose_SlowServerHoldsNothingUp(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	names := []string{"a", "b", "c"}
	closing := make(chan struct{}, 10*len(names)) // the SDK may close one connection twice
	release := make(chan struct{})
	for _, name := range names {
		cfg := config.MCPConfig{Name: name, Command: name}
		serverSide, clientSide := mcp.NewInMemoryTransports()
		server := mcp.NewServer(&mcp.Implementation{Name: name, Version: "1"}, nil)
		_, err := server.Connect(context.Background(), serverSide, nil)
		require.NoError(t, err)
		own := make(chan struct{}, 10)
		client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(context.Background(), slowTransport{clientSide, own, release}, nil)
		require.NoError(t, err)
		go func() {
			<-own
			closing <- struct{}{}
		}()
		r.SetConfigured(cfg)
		r.mu.Lock()
		r.connections[name] = &mcpConnection{session: session, config: cfg}
		r.states[name].state = StateConnected
		r.mu.Unlock()
	}

	closed := make(chan error, 1)
	go func() { closed <- r.Close() }()

	timeout := time.After(20 * time.Second)
	for i := range names {
		select {
		case <-closing:
		case <-timeout:
			close(release)
			t.Fatalf("only %d of %d servers are closing while the first one takes its time", i, len(names))
		}
	}
	status := make(chan []MCPFullStatus, 1)
	go func() { status <- r.Status() }()
	select {
	case s := <-status:
		assert.Len(t, s, len(names))
	case <-timeout:
		t.Error("Status waits for the servers to close")
	}

	close(release)
	require.NoError(t, <-closed)
}
