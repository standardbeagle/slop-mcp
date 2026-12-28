package registry

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

func setState(r *Registry, name string, state MCPState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.states[name] = &mcpState{config: config.MCPConfig{Name: name}, state: state}
}

// The connect ends while a look is under way that came too early to see its tools.
func TestAwaitTools_LooksOnceMoreAfterTheConnectEnds(t *testing.T) {
	r := New()
	setState(r, "srv", StateConnecting)
	listed, seen := false, false
	r.AwaitTools(context.Background(), "", func() bool {
		seen = listed
		listed = true
		setState(r, "srv", StateConnected)
		return seen
	})
	assert.True(t, seen, "the tools were listed, but nothing looked again")
}

func TestAwaitTools_EndsWithTheContext(t *testing.T) {
	r := New()
	setState(r, "hung", StateConnecting)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	r.AwaitTools(ctx, "", func() bool { return false })
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Error(t, ctx.Err(), "it gave up while the MCP was still connecting")
}

func TestConnecting_OnlyWhatTheSearchCouldBeWaitingFor(t *testing.T) {
	r := New()
	setState(r, "slow", StateConnecting)
	for _, state := range []MCPState{StateConfigured, StateConnected, StateCached, StateDisconnected,
		StateReconnecting, StateError, StateNeedsAuth} {
		setState(r, "other", state)
		assert.False(t, r.Connecting("other"), state)
	}
	assert.True(t, r.Connecting("slow"))
	assert.True(t, r.Connecting(""))
	assert.False(t, r.Connecting("unknown"))
}

// Startup connects a few MCPs at a time; the others still count as on their way.
func TestConnecting_CountsWhoWaitsForItsTurnAtStartup(t *testing.T) {
	r, _ := newTestRegistryWithCache(t)
	defer r.Close()
	conf := &config.Config{MCPs: map[string]config.MCPConfig{}}
	for i := range startupConnects + 1 {
		cfg := fakeMCP(t, fmt.Sprintf("srv%d", i), "serve", "500ms")
		conf.MCPs[cfg.Name] = cfg
		r.SetConfigured(cfg)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = r.ConnectFromConfig(context.Background(), conf) }()

	waiting := func() (n int) {
		for name := range conf.MCPs {
			if r.GetState(name) == StateConfigured {
				n++
			}
		}
		return n
	}
	require.Eventually(t, func() bool { return waiting() == 1 }, 5*time.Second, time.Millisecond)
	for name := range conf.MCPs {
		assert.True(t, r.Connecting(name), name)
	}
	<-done
	assert.False(t, r.Connecting(""))
}
