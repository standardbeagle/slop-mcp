package builtins

import (
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// updateStores runs a test against both stores. newRuntime gives a runtime of
// its own; for memory each has a store of its own too, on the same directory, as
// two slop-mcp processes have. update, load and save take the rest of the call.
func updateStores(t *testing.T, test func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string)) {
	t.Run("memory", func(t *testing.T) {
		dir := t.TempDir()
		test(t, func() *slop.Runtime {
			rt := NewRuntime()
			RegisterMemory(t.Context(), rt, NewMemoryStoreWithDir(dir))
			return rt
		}, `mem_update("bank", "key", `, `mem_load("bank", "key")`, `mem_save("bank", "key", `)
	})
	t.Run("session", func(t *testing.T) {
		store := NewSessionStore()
		test(t, func() *slop.Runtime {
			rt := NewRuntime()
			RegisterSession(t.Context(), rt, store)
			return rt
		}, `store_update("key", `, `store_get("key")`, `store_set("key", `)
	})
}

func number(t *testing.T, v slop.Value) float64 {
	t.Helper()
	switch n := v.(type) {
	case *slop.IntValue:
		return float64(n.Value)
	case *slop.NumberValue:
		return n.Value
	}
	t.Fatalf("%v is not a number", v)
	return 0
}

func TestUpdate_StoresAndReturnsTheNewValue(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		rt := newRuntime()
		defer rt.Close()
		for i, script := range []string{
			update + `(n) -> n + 1, 0)`,
			update + `(n) -> n + 1, 0)`,
			"def bump(n):\n    return n + 1\n" + update + `bump)`,
			"map = 1\n" + update + `(n) -> n + 1)`,
		} {
			got, err := rt.Execute(script)
			require.NoError(t, err, script)
			assert.Equal(t, float64(i+1), number(t, got), script)
			got, err = rt.Execute(load)
			require.NoError(t, err)
			assert.Equal(t, float64(i+1), number(t, got), script)
		}
	})
}

func TestUpdate_AFailureStoresNothing(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		rt := newRuntime()
		defer rt.Close()
		_, err := rt.Execute(save + `7)`)
		require.NoError(t, err)
		for script, want := range map[string]string{
			update + `8)`:                        "needs a function",
			update + `(n) -> n + undefined_one)`: "undefined_one",
		} {
			_, err := rt.Execute(script)
			require.ErrorContains(t, err, want, script)
			got, err := rt.Execute(load)
			require.NoError(t, err)
			assert.Equal(t, float64(7), number(t, got), script)
		}
	})
}

// The forced order of models/races/stored-value-race.kdl: another script stores
// its change after the first one loaded the value. The function also uses the
// store itself, which must not wait for its own update.
func TestUpdate_KeepsTheChangeMadeWhileItComputes(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		rt, other := newRuntime(), newRuntime()
		defer rt.Close()
		defer other.Close()

		calls := 0
		rt.RegisterBuiltin("meanwhile", func([]slop.Value, map[string]slop.Value) (slop.Value, error) {
			calls++
			if calls > 1 {
				return slop.NewIntValue(0), nil
			}
			_, err := other.Execute(update + `(n) -> n + 10, 0)`)
			return slop.NewIntValue(0), err
		})
		got, err := rt.Execute(update + `(n) -> n + 1 + meanwhile(), 0)`)
		require.NoError(t, err)
		assert.Equal(t, float64(11), number(t, got))
		assert.Equal(t, 2, calls)
		got, err = other.Execute(load)
		require.NoError(t, err)
		assert.Equal(t, float64(11), number(t, got), "stored")
	})
}

// A function may change the value it is given in place. Neither the default nor
// what is stored may change with it, or a second attempt would start from the
// result of the first.
func TestUpdate_GivesTheFunctionACopy(t *testing.T) {
	add := func(v slop.Value) (slop.Value, error) {
		list := v.(*slop.ListValue)
		list.Elements = append(list.Elements, slop.NewIntValue(1))
		return list, nil
	}
	absent := slop.NewListValue(nil)
	session, memory := NewSessionStore(), NewMemoryStoreWithDir(t.TempDir())
	for name, update := range map[string]func() (slop.Value, error){
		"session": func() (slop.Value, error) { return session.update(t.Context(), "key", absent, add) },
		"memory":  func() (slop.Value, error) { return memory.update(t.Context(), "bank", "key", absent, nil, add) },
	} {
		for want := 1; want <= 2; want++ {
			got, err := update()
			require.NoError(t, err, name)
			assert.Len(t, got.(*slop.ListValue).Elements, want, name)
			assert.Empty(t, absent.Elements, name)
			// Nor may a change to what the update returned reach the store.
			_, err = add(got)
			require.NoError(t, err)
		}
	}
	// A function that fails after it changed its value has changed nothing.
	_, err := session.update(t.Context(), "key", absent, func(v slop.Value) (slop.Value, error) {
		_, _ = add(v)
		return nil, errors.New("no")
	})
	require.Error(t, err)
	assert.Len(t, session.data["key"].(*slop.ListValue).Elements, 2)
}

func TestUpdate_CountsOnFrom2To53(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		rt := newRuntime()
		defer rt.Close()
		_, err := rt.Execute(save + "9007199254740991)\nfor i in range(3):\n    " + update + `(n) -> n + 1)`)
		require.NoError(t, err)
		got, err := rt.Execute(load)
		require.NoError(t, err)
		assert.Equal(t, int64(9007199254740994), slop.ValueToGo(got))
	})
}

func TestUpdate_ReturnsWhatItStored(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		rt := newRuntime()
		defer rt.Close()
		// A set, an integer, and a float that is loaded as an integer.
		for _, result := range []string{"set([1])", "3", "9007199254740991.0 + 1", `{"n": [1, 2.5]}`} {
			returned, err := rt.Execute(update + `(n) -> ` + result + `)`)
			require.NoError(t, err, result)
			stored, err := rt.Execute(load)
			require.NoError(t, err, result)
			assert.Equal(t, stored, returned, result)
		}
	})
}

func TestUpdate_GivesUpWhenOthersNeverStop(t *testing.T) {
	store := NewSessionStore()
	n := int64(0)
	_, err := store.update(t.Context(), "key", slop.NewNullValue(), func(slop.Value) (slop.Value, error) {
		n++
		store.mu.Lock()
		store.data["key"] = slop.NewIntValue(n)
		store.mu.Unlock()
		return slop.NewStringValue("mine"), nil
	})
	require.ErrorContains(t, err, "nothing was stored")
	assert.Equal(t, n, store.data["key"].(*slop.IntValue).Value)
}

func TestUpdate_ScriptsSideBySideLoseNothing(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		const scripts, rounds = 4, 10
		var wg sync.WaitGroup
		errs := make(chan error, scripts)
		for range scripts {
			wg.Go(func() {
				rt := newRuntime()
				defer rt.Close()
				_, err := rt.Execute(fmt.Sprintf("for i in range(%d):\n    %s(n) -> n + 1, 0)", rounds, update))
				errs <- err
			})
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		rt := newRuntime()
		defer rt.Close()
		got, err := rt.Execute(load)
		require.NoError(t, err)
		assert.Equal(t, float64(scripts*rounds), number(t, got))
	})
}

func TestMemUpdate_KeepsTheMetadata(t *testing.T) {
	rt, _ := newMemoryRuntime(t)
	defer rt.Close()
	got, err := rt.Execute(`mem_save("notes", "n", 1, description: "a count")
mem_update("notes", "n", (n) -> n + 1)
mem_info("notes", "n")["description"]`)
	require.NoError(t, err)
	assert.Equal(t, "a count", slop.ValueToGo(got))

	_, err = rt.Execute(`mem_update("_slop.tools", "n", (n) -> n)`)
	require.ErrorContains(t, err, "reserved")
}
