package registry

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// connectHangingServer connects a server whose tool "hang" answers when the test
// says so, or at its end, and whose tool "broken" fails like a dead connection.
func connectHangingServer(t *testing.T, r *Registry, name string, more ...mcp.Middleware) (running <-chan struct{}, answer func()) {
	t.Helper()
	started, release := make(chan struct{}, 10), make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	answer = func() { cancel() }
	go func() { <-ctx.Done(); close(release) }()

	server := pingServer()
	mcp.AddTool(server, &mcp.Tool{Name: "hang", Description: "takes its time"},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			started <- struct{}{}
			<-release
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "done"}}}, nil, nil
		})
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.CallToolRequest); ok && call.Params.Name == "broken" {
				return nil, errors.New("unexpected EOF")
			}
			return next(ctx, method, req)
		}
	})
	server.AddReceivingMiddleware(more...)
	connectInMemory(t, r, name, server, nil)
	t.Cleanup(answer) // runs before the server is closed, which waits for the tool
	return started, answer
}

type toolAnswer struct {
	value any
	err   error
}

func callInBackground(r *Registry, name, tool string) <-chan toolAnswer {
	done := make(chan toolAnswer, 1)
	go func() {
		value, err := r.ExecuteTool(context.Background(), name, tool, nil)
		done <- toolAnswer{value, err}
	}()
	return done
}

// receive fails the test if nothing comes: the time is no expectation, it only
// keeps a test that failed from running for good.
func receive[T any](t *testing.T, c <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(20 * time.Second):
		t.Fatal(what)
		panic("unreachable")
	}
}

// Disconnecting is how a user gets rid of a server that hangs, so it must not
// wait for the call that hangs.
func TestDisconnect_DoesNotWaitForAHungCall(t *testing.T) {
	for name, disconnect := range map[string]func(*Registry) error{
		"disconnect": func(r *Registry) error { return r.Disconnect(context.Background(), "srv") },
		"unregister": func(r *Registry) error { return r.Unregister(context.Background(), "srv") },
		"shutdown":   func(r *Registry) error { return r.Close() },
		"reconnect":  reconnectToNothing,
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newTestRegistryWithCache(t)
			running, _ := connectHangingServer(t, r, "srv")
			call := callInBackground(r, "srv", "hang")
			<-running

			done := make(chan error, 1)
			go func() { done <- disconnect(r) }()
			require.NoError(t, receive(t, done, "waits for the hung call"))
			got := receive(t, call, "the call goes on without its server")
			assert.ErrorContains(t, got.err, "disconnected before tool 'hang' answered")
		})
	}
}

// reconnectToNothing reconnects a fake server. Its command does not exist, so
// the dial fails.
func reconnectToNothing(r *Registry) error {
	if err := r.Reconnect(context.Background(), "srv"); err == nil {
		return errors.New("reconnected to nothing")
	}
	return nil
}

// One call that fails is not proof that the server is dead. The call must
// return without waiting for the others, and leave them their answers.
func TestConnectionLost_OtherCallsGoOn(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	running, answer := connectHangingServer(t, r, "srv")
	other := callInBackground(r, "srv", "hang")
	<-running

	failed := callInBackground(r, "srv", "broken")
	got := receive(t, failed, "a failed call waits for another call on the connection")
	assert.ErrorContains(t, got.err, "connection lost calling tool 'broken'")
	assert.Equal(t, StateError, r.GetState("srv"))
	r.backoff = func(int) time.Duration { return 0 }
	require.Error(t, r.ReconnectWithBackoff(context.Background(), "srv", 1), "reconnected to nothing")

	answer()
	got = receive(t, other, "the other call got no answer")
	require.NoError(t, got.err)
	assert.Equal(t, "done", got.value)
}

// A connection that failed is out of the registry's reach, but what still runs
// on it ends when the user removes or reconnects the MCP, or slop-mcp exits.
func TestConnectionLost_OtherCallsEndWithTheMCP(t *testing.T) {
	for name, end := range map[string]func(*Registry) error{
		"unregister": func(r *Registry) error { return r.Unregister(context.Background(), "srv") },
		"shutdown":   func(r *Registry) error { return r.Close() },
		"reconnect":  reconnectToNothing,
		"disconnect": func(r *Registry) error {
			if err := r.Disconnect(context.Background(), "srv"); err == nil {
				return errors.New("it was connected")
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := newTestRegistryWithCache(t)
			running, _ := connectHangingServer(t, r, "srv")
			other := callInBackground(r, "srv", "hang")
			<-running
			receive(t, callInBackground(r, "srv", "broken"), "a failed call waits for another call on the connection")

			require.NoError(t, end(r))
			got := receive(t, other, "the call goes on without its server")
			assert.ErrorContains(t, got.err, "disconnected before tool 'hang' answered")
		})
	}
}

func TestDisconnect_GivesUpOnAServerThatNeverCloses(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	r.closeWait = time.Millisecond
	release := make(chan struct{})
	defer close(release)
	connectSlowServer(t, r, "stuck", release)

	done := make(chan error, 1)
	go func() { done <- r.Disconnect(context.Background(), "stuck") }()
	require.NoError(t, receive(t, done, "waits for good"))
	assert.Equal(t, StateDisconnected, r.GetState("stuck"))
}

// The SDK kills a process only after the session's calls are over, and it cannot
// end a call while the server does not read its input.
func TestClose_KillsAProcessTheSDKCannotClose(t *testing.T) {
	for name, closeIt := range map[string]func(*Registry, *mcpConnection) error{
		"disconnect": func(_ *Registry, conn *mcpConnection) error { return conn.close(time.Millisecond) },
		"shutdown":   func(r *Registry, _ *mcpConnection) error { return r.closeWithin(time.Millisecond) },
	} {
		t.Run(name, func(t *testing.T) { killsADeafProcess(t, closeIt) })
	}
}

func killsADeafProcess(t *testing.T, closeIt func(*Registry, *mcpConnection) error) {
	r, _ := newTestRegistryWithCache(t)
	release := make(chan struct{})
	defer close(release)
	connectSlowServer(t, r, "deaf", release)
	cfg := fakeMCP(t, "deaf", "serve", "10m") // reads nothing in that time
	cmd := exec.Command(cfg.Command)
	cmd.Env = os.Environ()
	for name, value := range cfg.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	require.NoError(t, cmd.Start())
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	r.mu.Lock()
	conn := r.connections["deaf"]
	conn.transport = &mcp.CommandTransport{Command: cmd}
	r.mu.Unlock()

	require.ErrorContains(t, closeIt(r, conn), "still closing")
	assert.Error(t, receive(t, exited, "the process is still there"))
}
