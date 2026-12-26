package registry

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"sync/atomic"
)

var errRegistryClosed = errors.New("registry is closed")

// dial is an attempt to connect a server. A server that is still starting is in
// no connection yet, but its process runs in a group of its own: Close has to
// end it, or it stays behind.
type dial struct {
	name    string
	giveUp  context.CancelFunc
	command atomic.Pointer[exec.Cmd] // the server's process, once it was started
	closing sync.WaitGroup           // what the attempt left to the background
	over    chan struct{}            // closed when nothing of a failed attempt runs any more
}

// beginDial registers an attempt, which ends with ctx or when the registry is
// closed. Callers hold r.mu.
func (r *Registry) beginDial(ctx context.Context, name string) (context.Context, *dial, error) {
	if r.closed {
		return nil, nil, errRegistryClosed
	}
	ctx, giveUp := context.WithCancel(ctx)
	d := &dial{name: name, giveUp: giveUp, over: make(chan struct{})}
	r.dials[d] = struct{}{}
	return ctx, d, nil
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
	if d.command.Load() == nil {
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
