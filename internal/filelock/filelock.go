// Package filelock provides a cross-process advisory file lock used to make
// load-modify-write sequences on shared files (memory banks, OAuth tokens, the
// tool cache, configs) safe when multiple slop-mcp processes run concurrently. In-process mutexes do
// not help there: two processes each read, modify, and atomically rename,
// silently clobbering each other's changes.
//
// The lock is held on a sidecar "<path>.lock" file. The OS releases the lock
// automatically when the holding fd is closed or the process exits, so a
// crashed process cannot leave a stale lock wedged.
package filelock

import (
	"context"
	"errors"
	"time"
)

// ErrLocked is returned by TryLock when another holder has the lock.
var ErrLocked = errors.New("file is locked")

// Unlocker releases a held file lock.
type Unlocker func() error

// retryLock is how often LockContext looks whether the lock is free.
const retryLock = 10 * time.Millisecond

// LockContext is Lock with a wait that ends with ctx. It does not try for
// the lock once ctx is done, also when the lock is free; ctx can still end while
// it gets the lock, so look again before a write that must not come late. It asks again and again instead
// of waiting in the system call, which cannot be stopped and would take the lock
// later for a caller that is gone.
func LockContext(ctx context.Context, path string) (Unlocker, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		unlock, err := TryLock(path)
		if !errors.Is(err, ErrLocked) {
			return unlock, err
		}
		select {
		case <-ctx.Done():
		case <-time.After(retryLock):
		}
	}
}
