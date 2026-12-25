package registry

import (
	"context"
	"errors"
	"sync"
	"time"
)

// defaultToolSettle is how long a server that says its tools changed gets to
// change more of them before they are listed again.
const defaultToolSettle = 100 * time.Millisecond

// toolWatch lists the tools of a connection again after the server has said that
// they changed. Any number of notifications while a listing is due or under way
// lead to one more. The zero value is ready for use.
type toolWatch struct {
	mu      sync.Mutex
	changed bool
	settle  time.Duration
	refresh func() // nil until the session is installed: the connect lists the tools itself
	running bool
}

// notify is called for each notification. It does not block: the SDK handles the
// messages of a session one after the other.
func (w *toolWatch) notify() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changed = true
	w.startLocked()
}

// listing tells that the tools are about to be listed, which covers what changed
// before.
func (w *toolWatch) listing() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.changed = false
}

// installed begins to act on notifications, on one that came during the connect
// as well.
func (w *toolWatch) installed(settle time.Duration, refresh func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.settle, w.refresh = settle, refresh
	w.startLocked()
}

func (w *toolWatch) startLocked() {
	if !w.changed || w.running || w.refresh == nil {
		return
	}
	w.running = true
	go func() {
		for w.due() {
			time.Sleep(w.settle)
			w.listing()
			w.refresh()
		}
	}()
}

// due tells whether there is something to list, and ends the run if not.
func (w *toolWatch) due() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running = w.changed
	return w.running
}

// refreshTools lists the tools of a connection again, unless it is replaced or
// closed meanwhile. The old list stays if the server does not give a new one.
func (r *Registry) refreshTools(name string, conn *mcpConnection) {
	tools, err := r.listAgain(name, conn)
	if err != nil {
		if serverAnswer(err) == nil && isConnectionError(err) {
			r.markConnectionFailed(context.Background(), name, conn, err)
		}
		if !errors.Is(err, errDisconnected) {
			r.logger.Warn("the server says its tools changed, but does not list them", "mcp_name", name, "error", err)
		}
		return
	}

	// A connect that replaces this session indexes the new tools before it
	// installs the new session. Without its lock they could be overwritten here.
	// It may fail and leave this session in use, so its end is waited for.
	release, err := r.acquireConnectMu(context.Background(), name)
	if err != nil {
		return
	}
	defer release()
	r.mu.Lock()
	state := r.states[name]
	if r.closed || state == nil || r.connections[name] != conn {
		r.mu.Unlock()
		return
	}
	r.tools[name] = tools
	state.toolsIndexed = true
	r.mu.Unlock()
	r.rebuildIndex()
	r.updateCache(name)
	r.logger.Info("tools changed", "mcp_name", name, "tool_count", len(tools))
}

// listAgain lists the tools as a call, which ends when the connection is closed.
func (r *Registry) listAgain(name string, conn *mcpConnection) ([]ToolInfo, error) {
	ctx, done := conn.calls.begin(context.Background())
	defer done()
	ctx, cancel := context.WithTimeout(ctx, GetConnectionTimeout(conn.config))
	defer cancel()
	tools, err := fetchTools(ctx, name, conn.session)
	if err == nil || serverAnswer(err) != nil {
		conn.calls.gotAnswer()
	} else if errors.Is(context.Cause(ctx), errDisconnected) {
		return nil, errDisconnected
	}
	return tools, err
}
