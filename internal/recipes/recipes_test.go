package recipes

import (
	"errors"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestList(t *testing.T) {
	recipes := List()
	require.NotEmpty(t, recipes, "should have embedded recipes")

	names := make([]string, len(recipes))
	for i, r := range recipes {
		names[i] = r.Name
		assert.NotEmpty(t, r.Description, "recipe %q should have description", r.Name)
	}

	assert.Contains(t, names, "batch_collect")
	assert.Contains(t, names, "search_and_inspect")
	assert.Contains(t, names, "transform_pipeline")
}

func TestLoad_Exists(t *testing.T) {
	content, err := Load("batch_collect")
	require.NoError(t, err)
	assert.Contains(t, content, "batch_collect")
	assert.NotEmpty(t, content)
}

func TestLoad_NotFound(t *testing.T) {
	_, err := Load("nonexistent_recipe")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
	assert.Contains(t, err.Error(), "batch_collect") // should list available
}

func TestExtractDescription(t *testing.T) {
	desc := extractDescription("batch_collect")
	assert.NotEmpty(t, desc)
	assert.Contains(t, desc, "Run a tool")
}

type call struct {
	tool   string
	params map[string]any
}

// echo is an MCP server that answers a call with its parameters.
type echo struct{ calls []call }

func (e *echo) Call(tool string, _ []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
	params := map[string]any{}
	for name, value := range kwargs {
		params[name] = slop.ValueToGo(value)
	}
	e.calls = append(e.calls, call{tool, params})
	return slop.GoToValue(params), nil
}

// Every recipe runs as shipped, with parameters written as in its own example.
// A new recipe fails here until it has an entry.
func TestRecipes_Run(t *testing.T) {
	const github = `store_set("mcp_name", "my-server")` + "\n" + `store_set("tool_name", "get")` + "\n"
	stop := errors.New("one poll is enough")

	tests := map[string]struct {
		params string
		calls  []call
		slept  any // the monitor recipes: seconds between polls
		emits  map[string]any
	}{
		"batch_collect": {
			params: github + `store_set("inputs", [{"a": 1}, {"a": 2}])`,
			calls:  []call{{"get", map[string]any{"a": int64(1)}}, {"get", map[string]any{"a": int64(2)}}},
			emits: map[string]any{
				"results": []any{map[string]any{"a": int64(1)}, map[string]any{"a": int64(2)}},
				"total":   int64(2),
			},
		},
		"monitor_multi_check": {
			params: `store_set("checks", [{mcp: "my-server", tool: "get", params: {state: "open"}, label: "open issues"}])`,
			calls:  []call{{"get", map[string]any{"state": "open"}}},
			slept:  int64(60),
		},
		"monitor_poll_delta": {
			params: github + `store_set("params", {state: "open", per_page: 5})`,
			calls:  []call{{"get", map[string]any{"state": "open", "per_page": int64(5)}}},
			slept:  int64(30),
		},
		"search_and_inspect": {params: `store_set("query", "json_parse")`, emits: map[string]any{"count": int64(1)}},
		"transform_pipeline": {
			params: `store_set("data", [3, "x", 1, 2])`,
			emits:  map[string]any{"output": []any{int64(1), int64(2), int64(3)}, "count": int64(3)},
		},
	}

	for _, recipe := range List() {
		t.Run(recipe.Name, func(t *testing.T) {
			tt, ok := tests[recipe.Name]
			require.True(t, ok, "add the recipe to this test")
			script, err := Load(recipe.Name)
			require.NoError(t, err)

			rt := builtins.NewRuntime()
			defer rt.Close()
			builtins.RegisterSlopSearch(rt)
			builtins.RegisterSession(t.Context(), rt, builtins.NewSessionStore())
			server := &echo{}
			rt.RegisterExternalService("my-server", server)

			var slept any
			if NeedsMonitor(recipe.Name) {
				builtins.RegisterMemory(t.Context(), rt, builtins.NewMemoryStoreWithDir(t.TempDir()))
				rt.RegisterBuiltin("changed", func([]slop.Value, map[string]slop.Value) (slop.Value, error) {
					return slop.NewBoolValue(true), nil
				})
				rt.RegisterBuiltin("sleep", func(args []slop.Value, _ map[string]slop.Value) (slop.Value, error) {
					slept = slop.ValueToGo(args[0])
					return nil, stop
				})
			}

			_, err = builtins.RunScriptContext(t.Context(), rt, tt.params+"\n"+script)
			if NeedsMonitor(recipe.Name) {
				require.ErrorContains(t, err, stop.Error())
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.slept, slept)
			assert.Equal(t, tt.calls, server.calls)

			emitted := map[string]any{}
			for _, value := range rt.Emitted() {
				if m, ok := slop.ValueToGo(value).(map[string]any); ok {
					for name, v := range m {
						emitted[name] = v
					}
				}
			}
			for name, want := range tt.emits {
				assert.Equal(t, want, emitted[name], name)
			}
		})
	}
}

func TestTransformPipeline_DefaultData(t *testing.T) {
	script, err := Load("transform_pipeline")
	require.NoError(t, err)
	rt := builtins.NewRuntime()
	defer rt.Close()
	builtins.RegisterSession(t.Context(), rt, builtins.NewSessionStore())
	_, err = builtins.RunScriptContext(t.Context(), rt, script)
	require.NoError(t, err)
}

// The answer's keys come in another order each time; that is not a change.
func TestMonitorMultiCheck_PrintsOnlyChanges(t *testing.T) {
	script, err := Load("monitor_multi_check")
	require.NoError(t, err)
	rt := builtins.NewRuntime()
	defer rt.Close()
	builtins.RegisterSession(t.Context(), rt, builtins.NewSessionStore())
	builtins.RegisterMemory(t.Context(), rt, builtins.NewMemoryStoreWithDir(t.TempDir()))
	rt.RegisterExternalService("my-server", &echo{})

	var printed []any
	rt.RegisterBuiltin("print", func(args []slop.Value, _ map[string]slop.Value) (slop.Value, error) {
		printed = append(printed, slop.ValueToGo(args[0]))
		return slop.NewNullValue(), nil
	})
	polls := 0
	rt.RegisterBuiltin("sleep", func([]slop.Value, map[string]slop.Value) (slop.Value, error) {
		if polls++; polls == 10 {
			return nil, errors.New("enough polls")
		}
		return slop.NewNullValue(), nil
	})

	_, err = builtins.RunScriptContext(t.Context(), rt, `store_set("checks", [{mcp: "my-server", tool: "get", params: {a: 1, b: 2, c: 3, d: 4, e: 5, f: 6}, label: "status"}])`+"\n"+script)
	require.ErrorContains(t, err, "enough polls")
	assert.Equal(t, []any{`status: {"a":1,"b":2,"c":3,"d":4,"e":5,"f":6}`}, printed)
}
