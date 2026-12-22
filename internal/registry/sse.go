package registry

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// sessionTransport connects a transport whose connection keeps using the context
// it was dialed with. The SDK's SSE client opens its event stream with that
// context, so ending the dial's context would end the session with it. Here the
// dial's context bounds the dial only: once connected, the stream lives until
// the connection is closed.
type sessionTransport struct {
	mcp.Transport
}

func (t sessionTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	sessionCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, cancel)

	conn, err := t.Transport.Connect(sessionCtx)
	if !stop() {
		// The dial's context ended first; sessionCtx is cancelled, so whatever
		// was connected is already dead.
		if conn != nil {
			_ = conn.Close()
		}
		return nil, context.Cause(ctx)
	}
	if err != nil {
		cancel()
		return nil, err
	}
	return &sessionConnection{Connection: conn, cancel: cancel}, nil
}

// sessionConnection ends the session's context when the connection is closed.
type sessionConnection struct {
	mcp.Connection
	cancel context.CancelFunc
}

func (c *sessionConnection) Close() error {
	defer c.cancel()
	return c.Connection.Close()
}

// dialedTransport remembers the connection it made. Client.Connect returns
// without closing it when the server answers with a protocol version the SDK
// does not know, which would leave the stream or the process running.
type dialedTransport struct {
	mcp.Transport
	conn mcp.Connection
}

func (t *dialedTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	t.conn = conn
	return conn, err
}

// abandon closes the connection of a session that could not be established. It
// does not wait: closing an HTTP session sends a request the server may never
// answer, and the caller holds the MCP's connect lock.
func (t *dialedTransport) abandon() {
	if t.conn != nil {
		go func() { _ = t.conn.Close() }()
	}
}
