package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/standardbeagle/slop/pkg/slop"
)

func TestMain(m *testing.M) {
	// Tests with failing scripts must not leave sessions in the user's config.
	if err := os.Setenv("SLOP_MCP_DEBUG_SESSIONS", "off"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// debugServer is a new server, as after a restart, with the sessions in dir.
func debugServer(dir string) *Server {
	s := mockServer(nil)
	s.debugStore = &debugStore{dir: dir}
	return s
}

// callRunSlop goes the way of a client: JSON in, JSON out.
func callRunSlop(t *testing.T, s *Server, args string) (answer map[string]any, isError bool) {
	t.Helper()
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(args)}}
	result, err := s.wrapRunSlop(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, result.Content, 1)
	text := result.Content[0].(*mcp.TextContent).Text
	if json.Unmarshal([]byte(text), &answer) != nil {
		answer = map[string]any{"message": text}
	}
	return answer, result.IsError
}

func argsJSON(t *testing.T, m map[string]any) string {
	t.Helper()
	data, err := json.Marshal(m)
	require.NoError(t, err)
	return string(data)
}

func stoppedToken(t *testing.T, answer map[string]any) string {
	t.Helper()
	if stopped, ok := answer["stopped"].(map[string]any); ok {
		answer = stopped
	}
	token, _ := answer["debug_token"].(string)
	require.NotEmpty(t, token, "%v", answer)
	return token
}

const nestedScript = `def add(total, x):
    for y in [10, 20]:
        total = total + x * y
    return total
total = 0
for x in [1, 2, 3]:
    total = add(total, x)
    emit(total)
map([total], (t) -> t + 1)
`

func TestDebugSession_StopsInsideLoopsAndFunctions(t *testing.T) {
	want, isError := callRunSlop(t, mockServer(nil), argsJSON(t, map[string]any{"script": nestedScript}))
	require.False(t, isError)

	for line, stops := range map[int]int{1: 1, 2: 3, 3: 6, 4: 3, 5: 1, 7: 3, 8: 3, 9: 1} {
		t.Run(fmt.Sprint("line ", line), func(t *testing.T) {
			dir := t.TempDir()
			got, isError := callRunSlop(t, debugServer(dir),
				argsJSON(t, map[string]any{"script": nestedScript, "breakpoints": []any{map[string]any{"line": line}}}))
			for i := 0; i < stops; i++ {
				require.False(t, isError, "%v", got)
				stopped := got["stopped"].(map[string]any)
				require.EqualValues(t, line, stopped["line"])
				require.Equal(t, "breakpoint", stopped["reason"])
				got, isError = callRunSlop(t, debugServer(dir),
					argsJSON(t, map[string]any{"action": "resume", "debug_token": stoppedToken(t, got)}))
			}
			require.False(t, isError)
			assert.Equal(t, want, got)
			files, err := os.ReadDir(dir)
			require.NoError(t, err)
			assert.Empty(t, files, "a script that ended leaves nothing")
		})
	}
}

func TestDebugSession_ConditionAndChangedBreakpoints(t *testing.T) {
	s := debugServer(t.TempDir())
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": nestedScript,
		"breakpoints": []any{map[string]any{"line": 3, "condition": "x == 2 and y == 20"}}}))
	token := stoppedToken(t, got)
	got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"action": "inspect", "debug_token": token, "variables": []string{"x", "total"}}))
	require.False(t, isError)
	assert.Equal(t, map[string]any{"x": 2.0, "total": 50.0}, got["result"])

	got, _ = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": token, "breakpoints": []any{}}))
	assert.Equal(t, []any{181.0}, got["result"])
}

func TestDebugSession_Inspect(t *testing.T) {
	s := debugServer(t.TempDir())
	got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"script": `big = "x" * 1
long = [i for i in range(500)]
emit("one")
def f(n):
    return n + missing
f(3)`}))
	require.True(t, isError)
	token := stoppedToken(t, got)
	assert.Contains(t, got["message"], "missing")
	detail := got["errors"].([]any)[0].(map[string]any)
	assert.EqualValues(t, 5, detail["line"])
	assert.Equal(t, "return n + missing", detail["source_line"])

	got, isError = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "inspect", "debug_token": token}))
	require.False(t, isError)
	stopped := got["stopped"].(map[string]any)
	assert.Equal(t, []any{"one"}, stopped["emitted"])
	stack := stopped["stack"].([]any)
	require.Len(t, stack, 2)
	inner, outer := stack[0].(map[string]any), stack[1].(map[string]any)
	assert.Equal(t, "f", inner["function"])
	assert.Equal(t, map[string]any{"n": "3"}, inner["variables"])
	assert.NotEqual(t, 0.0, outer["line"], "an unknown line is left out")
	variables := outer["variables"].(map[string]any)
	assert.NotContains(t, variables, "f", "functions are in the script already")
	assert.Less(t, len(variables["long"].(string)), 100)

	got, _ = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "inspect", "debug_token": token, "variables": []string{"long"}}))
	assert.Len(t, got["result"].(map[string]any)["long"], 500)
	got, isError = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "inspect", "debug_token": token, "variables": []string{"nope"}}))
	assert.True(t, isError)
	assert.Contains(t, got["message"], "nope")

	got, isError = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": token, "set": map[string]any{"missing": 4}}))
	require.False(t, isError, "%v", got)
	assert.EqualValues(t, 7, got["result"])
	assert.Equal(t, []any{"one"}, got["emitted"])
}

// A small value can have a text without end, which must not use up the memory.
func TestValueText_IsBounded(t *testing.T) {
	list := slop.NewListValue([]slop.Value{slop.NewIntValue(1)})
	for range 100 {
		list = slop.NewListValue([]slop.Value{list, list})
	}
	text, whole := valueText(list, 1000)
	assert.False(t, whole)
	assert.Less(t, len(text), 1100)

	itself := slop.NewListValue(nil)
	itself.Elements = append(itself.Elements, itself)
	_, whole = valueText(itself, 1000)
	assert.False(t, whole)

	m := slop.GoToValue(map[string]any{"a": []any{1, 2.5, nil, true, "é\""}})
	text, whole = valueText(m, 1000)
	assert.True(t, whole)
	assert.JSONEq(t, `{"a":[1,2.5,null,true,"é\""]}`, text)
}

// flaky is a service that records its calls and fails while broken.
type flaky struct {
	broken atomic.Bool
	mu     sync.Mutex
	calls  []string
}

func (f *flaky) Call(method string, args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprint(method, slop.ValueToGo(slop.NewListValue(args)), kwargs["n"]))
	if f.broken.Load() {
		return nil, errors.New("server is down")
	}
	return slop.NewIntValue(int64(len(f.calls))), nil
}

// runWith runs or resumes a script with a service that the registry does not know.
func runWith(t *testing.T, s *Server, svc slop.Service, script string, token string, opts slop.ResumeOptions) (RunSlopOutput, error) {
	t.Helper()
	if token == "" {
		return s.runResumable(t.Context(), script, script, nil, func(ctx context.Context, rt *slop.Runtime) (*slop.ExecutionResult, error) {
			rt.RegisterExternalService("svc", svc)
			return rt.ExecuteResumable(ctx, script, slop.ExecuteOptions{})
		})
	}
	session, err := s.debugStore.open(token)
	require.NoError(t, err)
	checkpoint, err := session.checkpoint()
	require.NoError(t, err)
	return s.runResumable(t.Context(), script, script, &session, func(ctx context.Context, rt *slop.Runtime) (*slop.ExecutionResult, error) {
		rt.RegisterExternalService("svc", svc)
		return rt.Resume(ctx, checkpoint, opts)
	})
}

func errorToken(t *testing.T, err error) string {
	t.Helper()
	var stopped *slopError
	require.ErrorAs(t, err, &stopped)
	require.NotEmpty(t, stopped.DebugToken, stopped.DebugError)
	return stopped.DebugToken
}

func TestDebugSession_FailedCallIsMadeAgainOnlyWhenAsked(t *testing.T) {
	const script = "a = svc.first(1)\nb = svc.second(a)\n[a, b]"
	s, svc := debugServer(t.TempDir()), &flaky{}
	calls := 0
	failing := serviceFunc(func(method string, args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		calls++
		svc.broken.Store(calls == 2)
		return svc.Call(method, args, kwargs)
	})
	_, err := runWith(t, s, failing, script, "", slop.ResumeOptions{})
	token := errorToken(t, err)
	assert.ErrorContains(t, err, "server is down")
	assert.ErrorContains(t, err, `"resume_modes":["retry_call","accept_result"]`)

	_, err = runWith(t, s, failing, script, token, slop.ResumeOptions{})
	require.ErrorContains(t, err, "retry_call")
	require.Len(t, svc.calls, 2, "nothing may run")

	out, err := runWith(t, s, failing, script, token, slop.ResumeOptions{Mode: slop.ResumeRetryCall})
	require.NoError(t, err, "a refused resume must not use up the token")
	assert.Equal(t, []any{int64(1), int64(3)}, out.Result)
	assert.Len(t, svc.calls, 3, "the first call is not made again")
}

type serviceFunc func(string, []slop.Value, map[string]slop.Value) (slop.Value, error)

func (f serviceFunc) Call(m string, a []slop.Value, k map[string]slop.Value) (slop.Value, error) {
	return f(m, a, k)
}

func TestDebugSession_ChangedCallAndAcceptedResult(t *testing.T) {
	s := debugServer(t.TempDir())
	script := argsJSON(t, map[string]any{"script": "x = json_parse(\"{oops\")\nx[\"a\"]"})

	got, isError := callRunSlop(t, s, script)
	require.True(t, isError)
	token := stoppedToken(t, got)
	got, _ = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "inspect", "debug_token": token}))
	call := got["stopped"].(map[string]any)["call"].(map[string]any)
	assert.Equal(t, map[string]any{"method": "json_parse", "args": []any{"{oops"}}, call)
	got, isError = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": token,
		"mode": "retry_call", "call": map[string]any{"args": []any{`{"a": 5}`}}}))
	require.False(t, isError, "%v", got)
	assert.EqualValues(t, 5, got["result"])

	big := argsJSON(t, map[string]any{"script": "x = json_parse(\"{oops\")\nx[\"a\"] == 9007199254740993"})
	got, _ = callRunSlop(t, s, big)
	got, isError = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": stoppedToken(t, got),
		"mode": "accept_result", "result": map[string]any{"a": 9007199254740993}}))
	require.False(t, isError, "%v", got)
	assert.Equal(t, true, got["result"], "large numbers keep their digits")

	got, _ = callRunSlop(t, s, argsJSON(t, map[string]any{"script": "json_parse(\"{oops\")"}))
	got, isError = callRunSlop(t, s, `{"action":"resume","mode":"accept_result","result":null,"debug_token":"`+stoppedToken(t, got)+`"}`)
	require.False(t, isError, "null is a result, too: %v", got)
}

// Of several resumes of one stop, one runs.
func TestDebugSession_ResumedOnce(t *testing.T) {
	const script = "try:\n    svc.first(0)\ncatch e:\n    0\npause\nsvc.second(1)"
	dir := t.TempDir()
	svc := &flaky{}
	out, err := runWith(t, debugServer(dir), svc, script, "", slop.ResumeOptions{})
	require.NoError(t, err)
	require.Equal(t, slop.ReasonPause, out.Stopped.Reason)
	token := out.Stopped.DebugToken

	s := debugServer(dir)
	session, err := s.debugStore.open(token)
	require.NoError(t, err)
	checkpoint, err := session.checkpoint()
	require.NoError(t, err)
	var ran, refused atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := debugServer(dir).runResumable(t.Context(), script, script, &session, func(ctx context.Context, rt *slop.Runtime) (*slop.ExecutionResult, error) {
				rt.RegisterExternalService("svc", svc)
				return rt.Resume(ctx, checkpoint, slop.ResumeOptions{})
			})
			if err == nil {
				ran.Add(1)
			} else if errors.Is(err, errDebugBusy) {
				refused.Add(1)
			}
		})
	}
	wg.Wait()
	assert.EqualValues(t, 1, ran.Load())
	assert.EqualValues(t, 7, refused.Load())
	assert.Len(t, svc.calls, 2)
}

func TestDebugSession_OldTokenNamesTheNewOne(t *testing.T) {
	s := debugServer(t.TempDir())
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": "pause\npause \"two\"\n1"}))
	first := stoppedToken(t, got)
	got, _ = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": first}))
	assert.Equal(t, "two", got["stopped"].(map[string]any)["message"])
	second := stoppedToken(t, got)
	require.NotEqual(t, first, second)

	got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": first}))
	require.True(t, isError)
	assert.Contains(t, got["message"], second)

	got, _ = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "abort", "debug_token": second}))
	assert.Equal(t, "aborted", got["result"])
	_, isError = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "inspect", "debug_token": second}))
	assert.True(t, isError)
}

// The process ended while it ran the script: what the calls did is unknown.
func TestDebugSession_InterruptedResumeIsNotRepeated(t *testing.T) {
	s := debugServer(t.TempDir())
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": "pause\n1"}))
	token := stoppedToken(t, got)
	session, err := s.debugStore.open(token)
	require.NoError(t, err)
	_, err = session.move(debugRunning)
	require.NoError(t, err)

	for _, action := range []string{"resume", "abort"} {
		got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"action": action, "debug_token": token}))
		assert.True(t, isError, action)
		assert.Contains(t, got["message"], "being resumed", action)
	}
}

func TestDebugSession_TimeIsUp(t *testing.T) {
	s := debugServer(t.TempDir())
	const script = "n = 0\nfor i in range(3):\n    n = n + 1\n    sleep(0.05)\nn"
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Millisecond)
	defer cancel()
	_, err := s.runScript(ctx, script, nil)
	token := errorToken(t, err)

	got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"action": "inspect", "debug_token": token}))
	require.False(t, isError)
	resume := map[string]any{"action": "resume", "debug_token": token}
	if got["stopped"].(map[string]any)["call"] != nil { // it was in sleep()
		resume["mode"] = "retry_call"
	}
	got, isError = callRunSlop(t, s, argsJSON(t, resume))
	require.False(t, isError, "%v", got)
	assert.EqualValues(t, 3, got["result"])
}

func TestDebugSession_CanceledRunLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	s := debugServer(dir)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	_, err := s.runScript(ctx, "sleep(3600)", nil)
	require.ErrorContains(t, err, "canceled")
	release, err := builtins.LockScript(t.Context(), runsAlone) // it has really ended
	require.NoError(t, err)
	release()
	files, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, files)
}

// A resumed script waits its turn like any other, also when only the changed call
// or a condition writes to the store.
func TestDebugSession_ResumeTakesTheScriptLock(t *testing.T) {
	s := debugServer(t.TempDir())
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": "json_parse(\"{oops\")"}))
	token := stoppedToken(t, got)
	unlock := holdSlopLock(t, runsBeside)
	done := make(chan error, 1)
	go func() {
		_, _, err := s.handleRunSlop(context.Background(), &mcp.CallToolRequest{}, RunSlopInput{Action: "resume", DebugToken: token,
			Mode: slop.ResumeRetryCall, Call: &SlopCall{Method: "store_set", Args: []json.RawMessage{[]byte(`"k"`), []byte("1")}}})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("did not wait for the other script: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	require.NoError(t, <-done)
	assert.NotEqual(t, lockText("1", nil, nil), lockText("1", []slop.Breakpoint{{Line: 1, Condition: "store_set(1, 2)"}}, nil))
}

func TestDebugSession_WrongUse(t *testing.T) {
	s := debugServer(t.TempDir())
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": "pause\n1"}))
	token := stoppedToken(t, got)
	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"no token":             {map[string]any{"action": "resume"}, "needs a debug_token"},
		"token without action": {map[string]any{"script": "1", "debug_token": token}, "needs action"},
		"unknown token":        {map[string]any{"action": "inspect", "debug_token": "AAAA-1"}, "no such debug session"},
		"a path":               {map[string]any{"action": "inspect", "debug_token": "../../x-1"}, "no such debug session"},
		"no token at all":      {map[string]any{"action": "inspect", "debug_token": "x"}, "not a debug_token"},
		"other script":         {map[string]any{"action": "resume", "debug_token": token, "script": "2"}, "cannot be changed"},
		"mode when it paused":  {map[string]any{"action": "resume", "debug_token": token, "mode": "retry_call"}, "did not stop at a failed call"},
		"call when it paused":  {map[string]any{"action": "resume", "debug_token": token, "mode": "retry_call", "call": map[string]any{"method": "x"}}, "did not stop at a failed call"},
		"set with inspect":     {map[string]any{"action": "inspect", "debug_token": token, "set": map[string]any{"a": 1}}, "need action"},
		"mode with run":        {map[string]any{"script": "1", "mode": "continue"}, "script that stopped"},
		"unknown action":       {map[string]any{"action": "patch", "debug_token": token}, "unknown action"},
		"bad condition":        {map[string]any{"script": "1", "breakpoints": []any{map[string]any{"line": 1, "condition": "1 +"}}}, "condition of the breakpoint"},
	} {
		t.Run(name, func(t *testing.T) {
			got, isError := callRunSlop(t, s, argsJSON(t, c.args))
			assert.True(t, isError)
			assert.Contains(t, got["message"], c.want)
		})
	}
	got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": token}))
	require.False(t, isError, "%v", got)
	assert.EqualValues(t, 1, got["result"])
}

func TestDebugSession_WithoutAStoreTheErrorIsTheSame(t *testing.T) {
	require.Nil(t, newDebugStore(), "TestMain switched it off")
	got, isError := callRunSlop(t, mockServer(nil), argsJSON(t, map[string]any{"script": "missing"}))
	require.True(t, isError)
	assert.Contains(t, got["message"], "missing")
	assert.NotContains(t, got, "debug_token")
	assert.Contains(t, got["debug_error"], "switched off")
	_, isError = callRunSlop(t, mockServer(nil), argsJSON(t, map[string]any{"action": "inspect", "debug_token": "x-1"}))
	assert.True(t, isError)
}

func TestDebugStore_BoundsAndPermissions(t *testing.T) {
	d := &debugStore{dir: filepath.Join(t.TempDir(), "sessions")}
	old, err := d.create([]byte("old"))
	require.NoError(t, err)
	info, err := os.Stat(old.path())
	require.NoError(t, err)
	if os.PathSeparator == '/' {
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		dir, err := os.Stat(d.dir)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), dir.Mode().Perm())
	}
	assert.NotContains(t, old.path(), old.secret)

	past := time.Now().Add(-debugSessionTTL - time.Minute)
	require.NoError(t, os.Chtimes(old.path(), past, past))
	_, err = d.open(old.token())
	require.ErrorContains(t, err, "older than 24 hours")

	first, err := d.create([]byte("first"))
	require.NoError(t, err)
	assert.NoFileExists(t, old.path())
	hourAgo := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(first.path(), hourAgo, hourAgo))
	for range maxDebugSessions {
		_, err := d.create([]byte("more"))
		require.NoError(t, err)
	}
	files, err := d.files()
	require.NoError(t, err)
	assert.Len(t, files, maxDebugSessions)
	assert.NoFileExists(t, first.path(), "the oldest goes first")

	_, err = d.create([]byte(strings.Repeat("x", maxDebugSessionBytes+1)))
	require.ErrorContains(t, err, "8 MB")
}

// store_update and mem_update save what a function of the script returns. While the
// script is stopped in there nothing is saved or locked, and then it is saved once.
func TestDebugSession_StopsInsideAnUpdate(t *testing.T) {
	stores := map[string]struct{ update, save, load, other string }{
		"store": {`store_update("k", next)`, `store_set("k", %s)`, `store_get("k")`, `store_set("other", 1)`},
		"mem":   {`mem_update("b", "k", next)`, `mem_save("b", "k", %s)`, `mem_load("b", "k")`, `mem_save("b", "other", 1)`},
	}
	values := map[string]struct{ before, next, after string }{
		"number": {`1`, `v + 1`, `2`},
		"list":   {`[1, {"n": 2}]`, `v + [3]`, `[1, {"n": 2}, 3]`},
		"map":    {`{"a": [1]}`, `merge(v, {"b": 2})`, `{"a": [1], "b": 2}`},
	}
	for store, c := range stores {
		for kind, v := range values {
			t.Run(store+"/"+kind, func(t *testing.T) {
				s := debugServer(t.TempDir())
				s.memoryStore = builtins.NewMemoryStoreWithDir(t.TempDir())
				result := func(args map[string]any) string {
					t.Helper()
					got, isError := callRunSlop(t, s, argsJSON(t, args))
					require.False(t, isError, "%v", got)
					data, err := json.Marshal(got["result"])
					require.NoError(t, err)
					return string(data)
				}
				result(map[string]any{"script": fmt.Sprintf(c.save, v.before)})

				got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{
					"script": "def next(v):\n    pause\n    return " + v.next + "\n" + c.update + "\n" + c.load}))
				token := stoppedToken(t, got)
				assert.JSONEq(t, v.before, result(map[string]any{"script": c.other + "\n" + c.load}), "nothing is saved yet")

				assert.JSONEq(t, v.after, result(map[string]any{"action": "resume", "debug_token": token}))
				assert.JSONEq(t, v.after, result(map[string]any{"script": c.load}), "the new value is saved")
			})
		}
	}
}

// Conditions are evaluated without a look at the context, so the runtime must
// have a clock of its own, after a resume as well.
func TestDebugSession_EndlessConditionLetsGoOfTheLock(t *testing.T) {
	s := debugServer(t.TempDir())
	const fib = "def fib(n):\n    if n < 2:\n        return n\n    return fib(n - 1) + fib(n - 2)\npause\n1"
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": fib}))
	session, err := s.debugStore.open(stoppedToken(t, got))
	require.NoError(t, err)
	checkpoint, err := session.checkpoint()
	require.NoError(t, err)
	checkpoint.Snapshot.Used.Seconds = 1000
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = s.runResumable(ctx, fib, fib, &session, func(ctx context.Context, rt *slop.Runtime) (*slop.ExecutionResult, error) {
		rt.Context().Limits.MaxDuration = 1 + checkpoint.Snapshot.Used.Seconds
		return rt.Resume(ctx, checkpoint, slop.ResumeOptions{Breakpoints: []slop.Breakpoint{{Line: 6, Condition: "fib(60) > 1"}}})
	})
	require.Error(t, err)
	holdSlopLock(t, runsAlone)()
	assert.Less(t, time.Since(start), 20*time.Second)
}

func TestDebugSession_PauseGivesWhatWasEmitted(t *testing.T) {
	got, isError := callRunSlop(t, mockServer(nil), argsJSON(t, map[string]any{"script": "emit(\"report\")\npause\n1"}))
	require.False(t, isError)
	assert.Equal(t, []any{"report"}, got["emitted"])
}

func TestDebugSession_CallWithAFunctionIsNotChanged(t *testing.T) {
	s := debugServer(t.TempDir())
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": "n = 0\ndef f(x):\n    return x\nmap(5, f)"}))
	token := stoppedToken(t, got)
	got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": token,
		"mode": "retry_call", "call": map[string]any{"kwargs": map[string]any{"a": 1}}}))
	require.True(t, isError)
	assert.Contains(t, got["message"], "function of the script")
	got, isError = callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": token, "mode": "accept_result", "result": 3}))
	require.False(t, isError, "%v", got)
}

func TestDebugSession_TimeoutInACallSaysSo(t *testing.T) {
	s := debugServer(t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err := s.runScript(ctx, "sleep(3600)", nil)
	require.ErrorContains(t, err, "SLOP execution canceled or timed out")
	errorToken(t, err)
}

// A retry of a call that an earlier resume changed takes the lock for that call.
func TestDebugSession_RetryOfAChangedCallTakesTheScriptLock(t *testing.T) {
	s := debugServer(t.TempDir())
	s.memoryStore = builtins.NewMemoryStoreWithDir(t.TempDir())
	got, _ := callRunSlop(t, s, argsJSON(t, map[string]any{"script": "json_parse(\"{oops\")"}))
	got, isError := callRunSlop(t, s, argsJSON(t, map[string]any{"action": "resume", "debug_token": stoppedToken(t, got),
		"mode": "retry_call", "call": map[string]any{"method": "mem_save", "args": []any{1}}}))
	require.True(t, isError)
	token := stoppedToken(t, got)
	unlock := holdSlopLock(t, runsBeside)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _, err := s.handleRunSlop(ctx, &mcp.CallToolRequest{}, RunSlopInput{Action: "resume", DebugToken: token, Mode: slop.ResumeRetryCall})
	require.ErrorContains(t, err, "waiting for another SLOP script")
	unlock()
}
