package builtins

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	onlyComputes = "1 + 1"
	savesInTwo   = `store_set("key", store_get("key") + 1)`
)

func TestRunsAlone(t *testing.T) {
	for script, want := range map[string]bool{
		onlyComputes:                              false,
		`store_get("key")`:                        false,
		`store_update("key", (n) -> n + 1, 0)`:    false,
		`mem_update("bank", "key", (n) -> n)`:     false,
		`x = mem_load("a", "b")` + "\nmem_keys()": false,
		savesInTwo:                   true,
		`mem_save("bank", "key", 1)`: true,
		`store_delete("key")`:        true,
		`mem_delete("bank", "key")`:  true,
		// The function of an update can use a value that was read before.
		"n = store_get(\"k\")\nstore_update(\"k\", (_) -> n + 1)":              true,
		"n = mem_load(\"b\", \"k\")\nmem_update(\"b\", \"k\", (_) -> n + 1)":   true,
		"n = store_update(\"k\", (v) -> v)\nstore_update(\"k\", (_) -> n + 1)": true,
		"store_get(\"a\") + mem_load(\"b\", \"k\")":                            false,
		// Another name for it still names it once.
		"f = store_set\nf(\"key\", 1)":                   true,
		"[store_set] | map((f) -> f(\"key\", 1))":        true,
		"def save(v):\n    mem_save(\"b\", \"k\", v)\n1": true,
		"x-store_set": true,
		// A template can run what the script does not show.
		`template_render(text, {})`:           true,
		`template_render_file("a.tmpl", {})`:  true,
		`store_replace("key", 1)`:             true, // unknown here
		`mem_load("a", "b") # or a store_set`: true, // costs time only
	} {
		assert.Equal(t, want, runsAlone(script), script)
	}
}

// A store or memory function that is added later must be decided on here.
func TestRunsAlone_EveryStoreFunction(t *testing.T) {
	var alone []string
	known := 0
	for _, f := range SlopReference {
		if !strings.HasPrefix(f.Name, "store_") && !strings.HasPrefix(f.Name, "mem_") {
			continue
		}
		if runsAlone(f.Name + "()") {
			alone = append(alone, f.Name)
		} else {
			known++
		}
	}
	assert.ElementsMatch(t, []string{"store_set", "store_delete", "mem_save", "mem_delete"}, alone)
	assert.Equal(t, len(readers)+len(updaters), known, "a listed name that is no function")
}

// refused checks that script cannot start now.
func refused(t *testing.T, script, why string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	unlock, err := LockScript(ctx, script)
	if !assert.ErrorIs(t, err, context.DeadlineExceeded, why) {
		unlock()
	}
}

func lock(t *testing.T, script string) (unlock func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	unlock, err := LockScript(ctx, script)
	require.NoError(t, err)
	t.Cleanup(unlock)
	return unlock
}

func TestLockScript(t *testing.T) {
	t.Run("a script that was given up does not start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for range 50 { // a free lock and a cancelled context are both ready
			for _, script := range []string{onlyComputes, savesInTwo} {
				unlock, err := LockScript(ctx, script)
				if err == nil {
					unlock() // or every later test waits for it
				}
				require.ErrorIs(t, err, context.Canceled)
			}
		}
		lock(t, savesInTwo)() // and holds up nobody
	})
	t.Run("side by side", func(t *testing.T) {
		first, second := lock(t, onlyComputes), lock(t, onlyComputes)
		refused(t, savesInTwo, "two others run")
		first()
		first() // counts once
		refused(t, savesInTwo, "one other runs")
		second()
		lock(t, savesInTwo)
	})
	t.Run("alone", func(t *testing.T) {
		unlock := lock(t, savesInTwo)
		refused(t, savesInTwo, "another one saves in two steps")
		refused(t, onlyComputes, "one that must be alone runs")
		unlock()
		lock(t, onlyComputes)
	})
	t.Run("whoever waits to run alone gets its turn", func(t *testing.T) {
		running := lock(t, onlyComputes)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		got := make(chan error, 1)
		wait := func(ctx context.Context) {
			unlock, err := LockScript(ctx, savesInTwo)
			if err == nil {
				defer unlock()
			}
			got <- err
		}
		go wait(ctx)
		untilSomeoneWaitsAlone(t)
		refused(t, onlyComputes, "it came later")
		cancel()
		require.ErrorIs(t, <-got, context.Canceled)
		lock(t, onlyComputes)() // whoever gave up holds up nobody

		go wait(context.Background())
		untilSomeoneWaitsAlone(t)
		running()
		require.NoError(t, <-got)
	})
}

func untilSomeoneWaitsAlone(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool {
		scripts.mu.Lock()
		defer scripts.mu.Unlock()
		return scripts.idle != nil
	}, 20*time.Second, time.Millisecond)
}

// The forced order of models/races/script-lock-race.kdl: a script loads a value,
// and before it saves the new one, others want to change the same value. The save
// is hidden in a template, whose text the script puts together.
func TestRunScript_KeepsTheChangesOfOthers(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		name, rest, _ := strings.Cut(save, "_")
		hidden := `n = ` + load + "\nothers()\n" +
			`template_render("{{ slop .save }}", {save: "` + name + `" + "_` + strings.ReplaceAll(rest, `"`, `\"`) + `" + str(n + 1) + ")"})`
		inStep := update + `(n) -> n + 1, 0)`

		rt := newRuntime()
		defer rt.Close()
		RegisterTemplate(rt)
		_, err := RunScriptContext(context.Background(), rt, save+`0)`)
		require.NoError(t, err)

		var others sync.WaitGroup
		rt.RegisterBuiltin("others", func([]slop.Value, map[string]slop.Value) (slop.Value, error) {
			refused(t, inStep, "a script that changes the value in one step")
			refused(t, hidden, "another one like this")
			others.Go(func() {
				other := newRuntime()
				defer other.Close()
				_, err := RunScriptContext(context.Background(), other, inStep)
				assert.NoError(t, err)
			})
			return slop.NewNullValue(), nil
		})
		_, err = RunScriptContext(context.Background(), rt, hidden)
		require.NoError(t, err)
		others.Wait()
		got, err := rt.Execute(load)
		require.NoError(t, err)
		assert.Equal(t, float64(2), number(t, got))
	})
}

func TestRunScript_ManyScriptsLoseNothing(t *testing.T) {
	updateStores(t, func(t *testing.T, newRuntime func() *slop.Runtime, update, load, save string) {
		rt := newRuntime()
		defer rt.Close()
		_, err := rt.Execute(save + `0)`)
		require.NoError(t, err)
		const each = 12
		var all sync.WaitGroup
		for range each {
			for _, script := range []string{update + `(n) -> n + 1)`, save + load + ` + 1)`, load} {
				all.Go(func() {
					rt := newRuntime()
					defer rt.Close()
					_, err := RunScriptContext(context.Background(), rt, script)
					assert.NoError(t, err)
				})
			}
		}
		all.Wait()
		got, err := rt.Execute(load)
		require.NoError(t, err)
		assert.Equal(t, float64(2*each), number(t, got))
	})
}
