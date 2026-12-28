package builtins

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/filelock"
	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Many writers of distinct keys in one bank lose no entry, whether they share a
// store or have one each, as the scripts of two processes do.
func TestMemoryStore_ConcurrentWritesKeepAllEntries(t *testing.T) {
	dir := t.TempDir()
	shared := NewMemoryStoreWithDir(dir)

	const workers = 24
	var wg sync.WaitGroup
	for i := range workers {
		store := shared
		if i%2 == 1 {
			store = NewMemoryStoreWithDir(dir)
		}
		wg.Go(func() {
			_, err := store.put(t.Context(), "bank", fmt.Sprintf("key-%d", i), slop.NewIntValue(int64(i)), nil, nil)
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	bank, err := shared.loadBank("bank")
	require.NoError(t, err)
	require.NotNil(t, bank)
	assert.Len(t, bank.Entries, workers)
}

// memoryWrites are the calls that change a bank.
var memoryWrites = map[string]string{
	"mem_save":   `mem_save("bank", "key", 2)`,
	"mem_update": `mem_update("bank", "key", (n) -> n + 1, 0)`,
	"mem_delete": `mem_delete("bank", "key")`,
}

// savedOne gives a store in which key holds 1, and a check that it still does.
func savedOne(t *testing.T) (store *MemoryStore, unchanged func()) {
	t.Helper()
	store = NewMemoryStoreWithDir(t.TempDir())
	_, err := store.put(t.Context(), "bank", "key", slop.NewIntValue(1), nil, nil)
	require.NoError(t, err)
	before, err := store.loadBank("bank")
	require.NoError(t, err)
	return store, func() {
		t.Helper()
		after, err := store.loadBank("bank")
		require.NoError(t, err)
		assert.Equal(t, before, after, "the bank was changed")
	}
}

// The forced order of models/races/memory-save-timeout-race.kdl: the time of a
// script ends while another process holds the bank, and then the bank is free.
func TestMemoryWrites_EndWithTheScript(t *testing.T) {
	for name, script := range memoryWrites {
		t.Run(name, func(t *testing.T) {
			store, unchanged := savedOne(t)
			release, err := filelock.Lock(store.bankPath("bank"))
			require.NoError(t, err)
			held := true
			free := func() {
				if held {
					held = false
					require.NoError(t, release())
				}
			}
			defer free()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rt := NewRuntime()
			defer rt.Close()
			RegisterMemory(ctx, rt, store)
			ended := make(chan error, 1)
			go func() {
				_, err := rt.Execute(script)
				ended <- err
			}()

			// Reads go on while the write waits.
			reader := NewRuntime()
			defer reader.Close()
			RegisterMemory(t.Context(), reader, store)
			read := make(chan error, 1)
			go func() {
				for range 20 {
					if _, err := reader.Execute(`mem_load("bank", "key")`); err != nil {
						read <- err
						return
					}
					time.Sleep(time.Millisecond)
				}
				read <- nil
			}()
			select {
			case err := <-read:
				assert.NoError(t, err)
			case <-time.After(5 * time.Second):
				t.Error("a read waits behind the write")
			}

			select {
			case err := <-ended:
				t.Fatalf("the write did not wait for the bank: %v", err)
			default:
			}
			cancel()
			select {
			case err := <-ended:
				assert.ErrorContains(t, err, context.Canceled.Error())
			case <-time.After(5 * time.Second):
				t.Error("the write still waits after its script was stopped")
				free()
				<-ended
			}
			free()
			unchanged()
		})
	}
}

// A script can go on for a while after it was stopped, and come to a write only
// then.
func TestMemoryWrites_NotAfterTheScript(t *testing.T) {
	for name, script := range memoryWrites {
		t.Run(name, func(t *testing.T) {
			store, unchanged := savedOne(t)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			rt := NewRuntime()
			defer rt.Close()
			RegisterMemory(ctx, rt, store)
			_, err := rt.Execute(script)
			assert.ErrorContains(t, err, context.Canceled.Error())
			unchanged()
		})
	}
}

// The script can also be stopped after its write got the bank, for example while
// a large one is loaded.
func TestMemoryWrites_NotWhenStoppedWithTheBank(t *testing.T) {
	store, unchanged := savedOne(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := store.changeBank(ctx, "bank", func(b *memoryBank, _ bool) bool {
		delete(b.Entries, "key")
		cancel()
		return true
	})
	assert.ErrorIs(t, err, context.Canceled)
	unchanged()
}
