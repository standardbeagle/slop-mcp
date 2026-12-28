package server

import (
	"context"
	"os"
	"path/filepath"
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

// The two kinds of scripts, see builtins.LockScript.
const (
	runsBeside = "1"
	runsAlone  = `store_set("slop_lock_test", 1)`
)

// scriptRunners are the ways a script gets to run in the server.
func scriptRunners(t *testing.T) map[string]func(ctx context.Context, script string) error {
	s, _ := newCustomTestServer(t)
	return map[string]func(context.Context, string) error{
		"run_slop": func(ctx context.Context, script string) error {
			_, _, err := s.handleRunSlop(ctx, &mcp.CallToolRequest{}, RunSlopInput{Script: script})
			return err
		},
		"run_slop with a file": func(ctx context.Context, script string) error {
			path := filepath.Join(t.TempDir(), "script.slop")
			if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
				return err
			}
			_, _, err := s.handleRunSlop(ctx, &mcp.CallToolRequest{}, RunSlopInput{FilePath: path})
			return err
		},
		"custom tool": func(ctx context.Context, script string) error {
			_, err := s.executeCustomTool(ctx, overrides.CustomTool{Body: script}, map[string]any{})
			return err
		},
	}
}

// A script can run for as long as its MCP calls take. Whoever waits for it must
// be able to give up.
func TestSlopLock_WaitingCanBeGivenUp(t *testing.T) {
	for name, run := range scriptRunners(t) {
		for _, order := range []struct{ name, running, waiting string }{
			{"for one that runs alone", runsAlone, runsBeside},
			{"to run alone", runsBeside, runsAlone},
		} {
			t.Run(name+" waits "+order.name, func(t *testing.T) {
				unlock := holdSlopLock(t, order.running)
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- run(ctx, order.waiting) }()
				select {
				case err := <-done:
					t.Fatalf("did not wait for the other script: %v", err)
				case <-time.After(50 * time.Millisecond):
				}
				cancel()
				select {
				case err := <-done:
					require.ErrorIs(t, err, context.Canceled)
				case <-time.After(20 * time.Second):
					t.Fatal("still waits for the other script")
				}
				unlock()
				require.NoError(t, run(context.Background(), order.waiting), "whoever gave up must not keep the lock")
			})
		}
	}
}

// A script that waits for a slow MCP does not hold up the others.
func TestSlopLock_ScriptsRunSideBySide(t *testing.T) {
	for name, run := range scriptRunners(t) {
		t.Run(name, func(t *testing.T) {
			holdSlopLock(t, runsBeside)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			require.NoError(t, run(ctx, runsBeside))
		})
	}
}

// Defining a custom tool runs nothing, so it waits for nobody.
func TestSlopLock_DefiningAToolDoesNotWait(t *testing.T) {
	s, _ := newCustomTestServer(t)
	holdSlopLock(t, runsAlone)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _, err := s.customizeDefineCustom(ctx, CustomizeToolsInput{Name: "t", Description: "d", Body: runsAlone,
		Scope: "user", InputSchema: map[string]any{"type": "object"}})
	require.NoError(t, err)
}

// holdSlopLock takes the lock as script would while it runs.
func holdSlopLock(t *testing.T, script string) (unlock func()) {
	t.Helper()
	unlock, err := builtins.LockScript(context.Background(), script)
	require.NoError(t, err)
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
	unlock := holdSlopLock(t, runsAlone)
	caller := &usedContext{Context: context.Background(), used: make(chan struct{})}
	type start struct {
		ctx     context.Context
		cancel  context.CancelFunc
		release func()
		err     error
	}
	started := make(chan start, 1)
	go func() {
		ctx, cancel, release, err := beginSlopExec(caller, runsBeside, defaultSlopExecutionTimeout)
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

// A stopped script goes on for a while. It must not change the session's values then.
func TestSlopRuntime_AStoppedScriptChangesNoSessionValue(t *testing.T) {
	s := mockServer(nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rt := s.newSlopRuntime(ctx)
	defer rt.Close()
	_, err := rt.Execute(`store_set("key", 1)`)
	require.ErrorContains(t, err, context.Canceled.Error())
}
