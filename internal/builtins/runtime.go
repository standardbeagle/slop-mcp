package builtins

import (
	"context"
	"fmt"

	"github.com/standardbeagle/slop/pkg/slop"
)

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

// RunScriptContext executes a SLOP script under ctx and its lock (see
// LockScript), which it takes itself, unlike the server's path. rt must not have
// run another script that may save, for the reason given there. rt.Execute is
// not context-aware; on ctx cancellation this returns promptly while the worker
// finishes in the background and releases the lock. Panics in the evaluator are
// converted to errors rather than crashing the process.
func RunScriptContext(ctx context.Context, rt *slop.Runtime, script string) (slop.Value, error) {
	unlock, err := LockScript(ctx, script)
	if err != nil {
		return nil, err
	}

	type result struct {
		value slop.Value
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer unlock()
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
