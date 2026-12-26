package builtins

import (
	"context"
	"fmt"
	"sync"

	"github.com/standardbeagle/slop/pkg/slop"
)

// slopExecMu lets one script run at a time. slop itself no longer needs that:
// since v0.4.1 runtimes share no unguarded state. Scripts do: store_set and
// mem_save lock only their own call, so two scripts that load a value, change it
// and save it would lose one of the changes. store_update and mem_update do that
// in one step, without this lock; it stays for the scripts that do not use them.
//
// It is a channel rather than a mutex so that waiting for it can be given up: a
// script can hold it for as long as its MCP calls take.
var slopExecMu = make(chan struct{}, 1)

// LockSlopExec acquires the process-wide SLOP construct+execute lock, or gives
// up with ctx. See slopExecMu.
func LockSlopExec(ctx context.Context) error {
	select {
	case slopExecMu <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for another SLOP script to finish: %w", ctx.Err())
	}
}

// UnlockSlopExec releases the process-wide SLOP construct+execute lock.
func UnlockSlopExec() { <-slopExecMu }

// NewRuntime constructs a SLOP runtime. Always use this instead of calling
// slop.NewRuntime directly: it adds what every slop-mcp script can call.
func NewRuntime() *slop.Runtime {
	return registerCommon(slop.NewRuntime())
}

// NewRuntimeWithConfig is NewRuntime with execution limits.
func NewRuntimeWithConfig(cfg slop.Config) *slop.Runtime {
	return registerCommon(slop.NewRuntimeWithConfig(cfg))
}

func registerCommon(rt *slop.Runtime) *slop.Runtime {
	registerEnv(rt)
	return registerMCPCall(rt)
}

// RunScriptContext executes a SLOP script under ctx while holding the
// process-wide exec lock, so it is safe to call even if other SLOP execution is
// happening concurrently. rt.Execute is not context-aware; on ctx cancellation
// this returns promptly while the worker finishes in the background and
// releases the lock. Panics in the evaluator are converted to errors rather
// than crashing the process.
//
// Unlike the server's path, this acquires the exec lock itself (callers here
// construct a single runtime and are not already holding it).
func RunScriptContext(ctx context.Context, rt *slop.Runtime, script string) (slop.Value, error) {
	if err := LockSlopExec(ctx); err != nil {
		return nil, err
	}
	relOnce := sync.OnceFunc(UnlockSlopExec)

	type result struct {
		value slop.Value
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer relOnce()
		defer func() {
			if r := recover(); r != nil {
				done <- result{err: fmt.Errorf("slop execution panicked: %v", r)}
			}
		}()
		value, err := rt.Execute(script)
		done <- result{value: value, err: err}
	}()

	select {
	case res := <-done:
		return res.value, res.err
	case <-ctx.Done():
		return nil, fmt.Errorf("slop execution canceled or timed out: %w", ctx.Err())
	}
}
