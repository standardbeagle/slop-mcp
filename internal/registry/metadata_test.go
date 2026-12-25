package registry

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// connectInMemory installs a live session to server under name. While hang is
// open, the server does not answer tools/list; closing it lets it answer. A call
// of the tool "broken" fails on the way, like one on a dead connection.
func connectInMemory(t *testing.T, r *Registry, name string, server *mcp.Server, hang <-chan struct{}) {
	t.Helper()
	if hang != nil {
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/list" {
					<-hang
				}
				return next(ctx, method, req)
			}
		})
	}
	clientEnd, serverEnd := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(context.Background(), serverEnd, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = serverSession.Close() })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	client.AddSendingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.GetParams().(*mcp.CallToolParams); ok && call.Name == "broken" {
				return nil, io.ErrUnexpectedEOF
			}
			return next(ctx, method, req)
		}
	})
	session, err := client.Connect(context.Background(), clientEnd, nil)
	require.NoError(t, err)

	cfg := config.MCPConfig{Name: name, Type: "stdio", Command: "x"}
	installFakeConnection(r, cfg, true)
	r.mu.Lock()
	r.connections[name].session = session
	r.mu.Unlock()
}

func TestGetMetadata_HungServerDoesNotStallTheOthers(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.metadataTimeout = 2 * time.Second // the healthy server must make it even on a busy machine
	hang := make(chan struct{})
	connectInMemory(t, r, "hung", pingServer(), hang)
	connectInMemory(t, r, "ok", pingServer(), nil)
	r.AddToolsForTesting("hung", []ToolInfo{{Name: "known_tool", MCPName: "hung"}})
	// Let the server answer before the sessions are closed: closing waits for it.
	t.Cleanup(func() { _ = r.Close() })
	t.Cleanup(func() { close(hang) })

	done := make(chan []MCPMetadata, 1)
	go func() { done <- r.GetMetadata(context.Background()) }()
	var all []MCPMetadata
	select {
	case all = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("GetMetadata waited for a server that does not answer")
	}

	require.Len(t, all, 2)
	require.Equal(t, "hung", all[0].Name)
	require.Len(t, all[0].Tools, 1, "the last known list stands in")
	assert.Equal(t, "known_tool", all[0].Tools[0].Name)
	assert.Contains(t, all[0].Error, "did not answer in time")

	require.Equal(t, "ok", all[1].Name)
	require.Len(t, all[1].Tools, 1)
	assert.Equal(t, "ping", all[1].Tools[0].Name)
	assert.Empty(t, all[1].Error)
}

func TestGetMetadata_AsksOnlyTheNamedServer(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	hang := make(chan struct{})
	connectInMemory(t, r, "hung", pingServer(), hang)
	connectInMemory(t, r, "ok", pingServer(), nil)
	t.Cleanup(func() { _ = r.Close() })
	t.Cleanup(func() { close(hang) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	one := r.GetMetadata(ctx, "ok")
	require.NoError(t, ctx.Err(), "the hung server was asked too")
	require.Len(t, one, 1)
	assert.Equal(t, "ok", one[0].Name)

	assert.Empty(t, r.GetMetadata(ctx, "no-such-mcp"))
}

// Two servers that each answer only once the other has been asked: asking them
// one after the other would run into the timeout.
func TestGetMetadata_AsksAllAtOnce(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.metadataTimeout = 5 * time.Second
	asked := map[string]chan struct{}{"a": make(chan struct{}), "b": make(chan struct{})}
	for name, other := range map[string]string{"a": "b", "b": "a"} {
		server := pingServer()
		server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
			return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
				if method == "tools/list" {
					close(asked[name])
					select {
					case <-asked[other]:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return next(ctx, method, req)
			}
		})
		connectInMemory(t, r, name, server, nil)
	}
	t.Cleanup(func() { _ = r.Close() })

	all := r.GetMetadata(context.Background())
	require.Len(t, all, 2)
	for _, metadata := range all {
		assert.Empty(t, metadata.Error)
		assert.Len(t, metadata.Tools, 1)
	}
}
