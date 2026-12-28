package registry

import (
	"context"
	"time"
)

// awaitToolsPoll is how often AwaitTools looks again. A look reads the index
// snapshot and the states, so it costs next to nothing.
const awaitToolsPoll = 20 * time.Millisecond

// AwaitTools calls found until it reports true, no MCP that it could be waiting
// for is connecting any more, or ctx ends. With a name it waits for that MCP only.
func (r *Registry) AwaitTools(ctx context.Context, mcpName string, found func() bool) {
	tick := time.NewTicker(awaitToolsPoll)
	defer tick.Stop()
	for {
		// Asked before the look: tools that come in between are seen by the look.
		connecting := r.Connecting(mcpName)
		if found() || !connecting {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

// Connecting reports whether the named MCP, or any if the name is empty, is being
// connected or waits for its turn at startup.
func (r *Registry) Connecting(mcpName string) bool {
	starting := r.startupPasses.Load() > 0
	r.mu.RLock()
	defer r.mu.RUnlock()
	for name, state := range r.states {
		if mcpName != "" && name != mcpName {
			continue
		}
		if state.state == StateConnecting || starting && state.state == StateConfigured {
			return true
		}
	}
	return false
}

// KnownTools returns how many tools of an MCP a search looks through, and whether
// its tools were ever listed. An MCP that lost its connection keeps them.
func (r *Registry) KnownTools(mcpName string) (count int, known bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tools, known := r.tools[mcpName]
	return len(tools), known
}
