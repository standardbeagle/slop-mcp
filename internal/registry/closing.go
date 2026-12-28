package registry

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// defaultCloseWait bounds how long disconnecting waits for a server to be gone.
// A subprocess that ignores the end of its input takes 15 s until the SDK has
// killed it, and its successor may need the port or lock it holds until then.
const defaultCloseWait = 20 * time.Second

// errDisconnected is why a call ended before its server answered.
var errDisconnected = errors.New("the server was disconnected")

// callSet is the tool calls running on a connection. The SDK closes a session
// only when all of them are over, which with a server that hangs is as long as
// their callers wait. The zero value is ready for use.
type callSet struct {
	mu      sync.Mutex
	stops   map[*context.CancelCauseFunc]struct{}
	begun   int       // calls so far
	owing   bool      // a call began since the last answer to a call or ping
	since   time.Time // the last answer, or the first call after it if none was running
	idle    time.Time // when the last call ended
	stopped bool
}

// maxBusy is how long calls excuse a server that answers nothing at all.
const maxBusy = 30 * time.Minute

// callActivity tells whether a server had work between two looks at it.
type callActivity struct{ running, begun int }

func (s *callSet) activity() callActivity {
	s.mu.Lock()
	defer s.mu.Unlock()
	return callActivity{running: len(s.stops), begun: s.begun}
}

// busySince tells whether the server has had work since the given look at it
// and has not gone without an answer for maxBusy since it was asked.
func (s *callSet) busySince(before callActivity) bool {
	now := s.activity()
	s.mu.Lock()
	defer s.mu.Unlock()
	return (before.running > 0 || now != before) && time.Since(s.since) < maxBusy
}

func (s *callSet) gotAnswer() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owing, s.since = false, time.Now()
}

// begin returns the context for a new call and the function to end it with. The
// context's cause is errDisconnected if stop ends the call.
func (s *callSet) begin(ctx context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	key := &cancel
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		cancel(errDisconnected)
	}
	if s.stops == nil {
		s.stops = make(map[*context.CancelCauseFunc]struct{})
	}
	if len(s.stops) == 0 { // a pause is not time without an answer
		if s.owing {
			s.since = s.since.Add(time.Since(s.idle))
		} else {
			s.since = time.Now()
		}
	}
	s.owing = true
	s.stops[key] = struct{}{}
	s.begun++
	return ctx, func() {
		s.mu.Lock()
		delete(s.stops, key)
		s.idle = time.Now()
		s.mu.Unlock()
		cancel(nil)
	}
}

// stop ends every running call, and those that begin later.
func (s *callSet) stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	for cancel := range s.stops {
		(*cancel)(errDisconnected)
	}
}

// close disconnects a server that someone wants gone: calls it is still working
// on end with errDisconnected. After limit it kills a subprocess and leaves the
// rest to the background; an HTTP server may never answer the end of its session.
func (c *mcpConnection) close(limit time.Duration) error {
	c.calls.stop()
	closed := make(chan error, 1)
	go func() { closed <- c.session.Close() }()
	timeout := time.NewTimer(limit)
	defer timeout.Stop()
	select {
	case err := <-closed:
		return err
	case <-timeout.C:
	}
	c.kill()
	return fmt.Errorf("still closing after %s", limit)
}

// retire takes a connection out of use. Until it is closed, Close has to know of
// it, or its server stays behind when slop-mcp ends meanwhile. Callers hold r.mu.
func (r *Registry) retire(name string, conn *mcpConnection) {
	delete(r.connections, name)
	r.closing[conn] = name
}

// closeAll closes retired connections of one MCP, which takes no longer than
// one. Afterwards nothing of them is left to end, also of one it gave up on.
func (r *Registry) closeAll(name string, conns []*mcpConnection) {
	var wg sync.WaitGroup
	for _, conn := range conns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := conn.close(r.closeWait); err != nil {
				// Debug level: expected during shutdown, errors stored in state for status queries
				r.logger.Debug("error closing MCP session", "mcp_name", name, "error", err)
			}
			r.mu.Lock()
			delete(r.closing, conn)
			r.mu.Unlock()
		}()
	}
	wg.Wait()
}

// closingConnections lists the connections of an MCP that are out of use and
// still closing. Callers hold r.mu.
func (r *Registry) closingConnections(name string) []*mcpConnection {
	var conns []*mcpConnection
	for conn, owner := range r.closing {
		if owner == name {
			conns = append(conns, conn)
		}
	}
	return conns
}

// kill ends a subprocess that the SDK has not come to killing, and what it
// started: the SDK cannot cancel a call while the server does not read its input.
func (c *mcpConnection) kill() {
	if command, ok := c.transport.(*mcp.CommandTransport); ok && command.Command.Process != nil {
		killServer(command.Command)
	}
}

// closeFailed closes the session of a connection that failed, without ending
// the other calls on it: a server that is not dead after all may still answer
// them. It waits for the rest of what a crashed subprocess printed, but gives up
// with ctx or after stderrWait.
func (c *mcpConnection) closeFailed(ctx context.Context) {
	closed := make(chan struct{})
	go func() {
		_ = c.session.Close()
		close(closed)
	}()
	if c.stderr == nil {
		return
	}
	select {
	case <-closed:
	case <-ctx.Done():
	case <-time.After(stderrWait):
	}
}
