package builtins

import (
	"context"
	"fmt"
	"regexp"
	"sync"
)

// scripts is the lock every script of this process runs under.
var scripts = newScriptLock()

// LockScript waits until script may run, or gives up with ctx. Call unlock when
// its execution has really ended; calling it again does nothing.
//
// Scripts run side by side, except those that may change a stored value in two
// steps, see runsAlone: such a script runs while no other one does. store_set and
// mem_save lock only their own call, so a change made by another script between
// this one's load and its save would be lost. That goes for changes made with
// store_update and mem_update too: the save that follows does not look at them.
//
// Only script is looked at, so its runtime must be a fresh one: an earlier script
// could have left another name for store_set in it.
func LockScript(ctx context.Context, script string) (unlock func(), err error) {
	if runsAlone(script) {
		unlock, err = scripts.alone(ctx)
	} else {
		unlock, err = scripts.shared(ctx)
	}
	if err == nil && ctx.Err() != nil {
		// Both were ready. A script that was given up must not start.
		unlock()
		err = ctx.Err()
	}
	if err != nil {
		return nil, fmt.Errorf("waiting for another SLOP script to finish: %w", err)
	}
	return sync.OnceFunc(unlock), nil
}

// storeName finds what may be the name of a store or memory function, also as a
// part of a longer word: SLOP reads "x-store_set" as a subtraction if it must.
var storeName = regexp.MustCompile(`(?:store|mem)_[a-z_]+|template_render`)

// readers only read, updaters change a value in one step.
var (
	readers = map[string]bool{
		"store_get":    true,
		"store_exists": true,
		"store_keys":   true,
		"mem_load":     true,
		"mem_keys":     true,
		"mem_banks":    true,
		"mem_info":     true,
		"mem_list":     true,
		"mem_search":   true,
	}
	updaters = map[string]bool{
		"store_update": true,
		"mem_update":   true,
	}
)

// runsAlone reports whether a script may change a stored value in two steps: load
// it, then set, save or delete it.
//
// It looks at the text. SLOP finds a function only by its name as written, and
// has no call that takes the name as a string, so a script that calls store_set
// contains that word, whatever it calls it afterwards. Templates are the one
// exception: {{ slop "..." }} runs a text that may come from a file or a tool's
// answer. A script that renders one runs alone, and so does one with a store or
// memory function unknown here. A word in a comment or a string counts as well;
// that costs time, not data.
//
// A custom tool called by a script, through slop-mcp as an MCP server, is an
// execution of its own with a decision of its own.
//
// An update is one step only if its function computes from the value it is given.
// It can also use one the script read before, n = store_get("key") and then
// store_update("key", (_) -> n + 1), which is two steps again. So a script with
// an update runs side by side with others only if that is all it does with the
// stores. What an update returned, used in a later round of the same call, is not
// seen here; store_update and mem_update are documented to compute from their
// argument.
func runsAlone(script string) bool {
	names := storeName.FindAllString(script, -1)
	for _, name := range names {
		if updaters[name] && len(names) > 1 || !updaters[name] && !readers[name] {
			return true
		}
	}
	return false
}

// scriptLock lets scripts run side by side or one alone, in the order they came:
// a script waiting to run alone holds up those that come after it, or it might
// wait forever. sync.RWMutex does the same, but waiting for it cannot be given
// up, and a script can hold the lock for as long as its MCP calls take.
type scriptLock struct {
	turn chan struct{} // held while waiting to run alone, and while running alone

	mu      sync.Mutex
	running int           // scripts running side by side
	idle    chan struct{} // if someone waits for that: closed when running gets 0
}

func newScriptLock() *scriptLock {
	return &scriptLock{turn: make(chan struct{}, 1)}
}

func (l *scriptLock) takeTurn(ctx context.Context) error {
	select {
	case l.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *scriptLock) endTurn() { <-l.turn }

func (l *scriptLock) shared(ctx context.Context) (unlock func(), err error) {
	if err := l.takeTurn(ctx); err != nil {
		return nil, err
	}
	defer l.endTurn()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running++
	return l.endShared, nil
}

func (l *scriptLock) endShared() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.running--
	if l.running == 0 && l.idle != nil {
		close(l.idle)
		l.idle = nil
	}
}

func (l *scriptLock) alone(ctx context.Context) (unlock func(), err error) {
	if err := l.takeTurn(ctx); err != nil {
		return nil, err
	}
	l.mu.Lock()
	if l.running == 0 {
		l.mu.Unlock()
		return l.endTurn, nil
	}
	idle := make(chan struct{})
	l.idle = idle
	l.mu.Unlock()

	select {
	case <-idle:
		return l.endTurn, nil
	case <-ctx.Done():
		l.mu.Lock()
		l.idle = nil
		l.mu.Unlock()
		l.endTurn()
		return nil, ctx.Err()
	}
}
