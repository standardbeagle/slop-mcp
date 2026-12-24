package server

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/standardbeagle/slop-mcp/internal/overrides"
	"github.com/standardbeagle/slop/pkg/slop"
)

// A script holds the lock for as long as its MCP calls take. Whoever waits for
// it must be able to give up.
func TestSlopLock_WaitingCanBeGivenUp(t *testing.T) {
	s, _ := newCustomTestServer(t)
	for name, run := range map[string]func(context.Context) error{
		"run_slop": func(ctx context.Context) error {
			_, _, err := s.handleRunSlop(ctx, &mcp.CallToolRequest{}, RunSlopInput{Script: "1"})
			return err
		},
		"custom tool": func(ctx context.Context) error {
			_, err := s.executeCustomTool(ctx, overrides.CustomTool{Body: "1"}, map[string]any{})
			return err
		},
		"define_custom": func(ctx context.Context) error {
			_, _, err := s.customizeDefineCustom(ctx, CustomizeToolsInput{Name: "t", Description: "d", Body: "1",
				Scope: "user", InputSchema: map[string]any{"type": "object"}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			unlock := holdSlopLock(t)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- run(ctx) }()
			cancel()
			select {
			case err := <-done:
				require.ErrorIs(t, err, context.Canceled)
			case <-time.After(20 * time.Second):
				t.Fatal("still waits for the other script")
			}
			unlock()
			require.NoError(t, run(context.Background()), "whoever gave up must not keep the lock")
		})
	}
}

// holdSlopLock takes the lock as a running script would.
func holdSlopLock(t *testing.T) (unlock func()) {
	t.Helper()
	require.NoError(t, builtins.LockSlopExec(context.Background()))
	unlock = sync.OnceFunc(builtins.UnlockSlopExec)
	t.Cleanup(unlock)
	return unlock
}

// A script that sleeps past its time must not keep the others waiting.
func TestSlopLock_ASleepingScriptLetsGo(t *testing.T) {
	s := mockServer(nil)
	ctx, cancel := context.WithCancel(context.Background())
	rt := s.newSlopRuntime(ctx)
	defer rt.Close()
	ended := make(chan struct{})
	cancel()
	_, err := executeSlopWithContext(ctx, rt, "sleep(3600)", func() { close(ended) })
	require.Error(t, err)
	select {
	case <-ended:
	case <-time.After(20 * time.Second):
		t.Fatal("the script sleeps on and keeps the lock")
	}
}

func TestSlopSleep_TakesSeconds(t *testing.T) {
	s := mockServer(nil)
	run := func(script string) error {
		_, _, err := s.handleRunSlop(context.Background(), &mcp.CallToolRequest{}, RunSlopInput{Script: script})
		return err
	}
	require.NoError(t, run("sleep(0)"))
	require.NoError(t, run("sleep(0.001)"))
	d, ok := sleepDuration([]slop.Value{slop.GoToValue(1e12)})
	assert.True(t, ok)
	assert.Greater(t, d, 24*time.Hour, "a large number must not wrap around")
	require.ErrorContains(t, run("sleep(-1)"), "must not be negative")
	require.ErrorContains(t, run(`sleep("1")`), "number of seconds")
}

// usedContext tells when it is first used: to wait on, or to derive another from.
type usedContext struct {
	context.Context
	once sync.Once
	used chan struct{}
}

func (c *usedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.used) })
	return c.Context.Done()
}

func (c *usedContext) Deadline() (time.Time, bool) {
	c.once.Do(func() { close(c.used) })
	return c.Context.Deadline()
}

// Its time starts with the script, not with the wait for another one.
func TestSlopLock_WaitingDoesNotUseUpTheTime(t *testing.T) {
	unlock := holdSlopLock(t)
	caller := &usedContext{Context: context.Background(), used: make(chan struct{})}
	type start struct {
		ctx     context.Context
		cancel  context.CancelFunc
		release func()
		err     error
	}
	started := make(chan start, 1)
	go func() {
		ctx, cancel, release, err := beginSlopExec(caller)
		started <- start{ctx, cancel, release, err}
	}()
	<-caller.used // it waits, or has set a deadline
	unlocked := time.Now()
	unlock()
	got := <-started
	require.NoError(t, got.err)
	defer got.release()
	defer got.cancel()
	deadline, ok := got.ctx.Deadline()
	require.True(t, ok)
	assert.False(t, deadline.Before(unlocked.Add(defaultSlopExecutionTimeout)))
}
