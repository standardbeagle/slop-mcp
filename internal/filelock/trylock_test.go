package filelock

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestTryLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	unlock, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("TryLock on a held lock = %v, want ErrLocked", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	unlock, err = TryLock(path)
	if err != nil {
		t.Fatalf("TryLock on a free lock: %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
}

func TestLockContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	unlock, err := Lock(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*retryLock)
	defer cancel()
	if _, err := LockContext(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LockContext on a held lock = %v, want the end of its context", err)
	}

	release := unlock
	time.AfterFunc(3*retryLock, func() { _ = release() })
	unlock, err = LockContext(t.Context(), path)
	if err != nil {
		t.Fatalf("LockContext on a lock that gets free: %v", err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}

	if _, err := LockContext(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("LockContext on a free lock after its context = %v, want no lock", err)
	}
	if unlock, err = TryLock(path); err != nil {
		t.Fatalf("a wait that ended left the lock held: %v", err)
	}
	_ = unlock()
}
