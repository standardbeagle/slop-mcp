package registry

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"sync/atomic"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

var errRegistryClosed = errors.New("registry is closed")

// dial is an attempt to connect a server. A server that is still starting is in
// no connection yet, but its process runs in a group of its own: Close has to
// end it, or it stays behind.
type dial struct {
	name    string
	process bool // the server is a process of ours; else there is nothing to end but the attempt
	giveUp  context.CancelFunc
	command atomic.Pointer[exec.Cmd] // the server's process while its group is there
	closing sync.WaitGroup           // what the attempt left to the background
	over    chan struct{}            // closed when nothing of a failed attempt runs any more
}

// beginDial registers an attempt, which ends with ctx or when the registry is
// closed. Callers hold r.mu.
func (r *Registry) beginDial(ctx context.Context, cfg config.MCPConfig) (context.Context, *dial, error) {
	if r.closed {
		return nil, nil, errRegistryClosed
	}
	ctx, giveUp := context.WithCancel(ctx)
	d := &dial{name: cfg.Name, process: isCommand(cfg), giveUp: giveUp, over: make(chan struct{})}
	r.dials[d] = struct{}{}
	return ctx, d, nil
}

// isCommand tells whether slop-mcp starts the server itself.
func isCommand(cfg config.MCPConfig) bool {
	return cfg.Type == "" || cfg.Type == "command" || cfg.Type == "stdio"
}

// endDial does not wait for what the attempt left to the background.
func (r *Registry) endDial(d *dial) {
	d.giveUp()
	go func() {
		d.closing.Wait()
		r.mu.Lock()
		delete(r.dials, d)
		r.mu.Unlock()
		close(d.over)
	}()
}

// discard closes a session of no use in the background. Only a process counts
// as part of the attempt: an HTTP server may never answer the end of its
// session, and nothing of it runs here.
func (d *dial) discard(closeSession func() error) {
	if !d.process {
		go func() { _ = closeSession() }()
		return
	}
	d.closing.Add(1)
	go func() {
		defer d.closing.Done()
		_ = closeSession()
	}()
}

func (d *dial) kill() {
	if cmd := d.command.Load(); cmd != nil {
		killServer(cmd)
	}
}

// killServer ends a started server and what it started.
func killServer(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	killGroup(cmd)
}
