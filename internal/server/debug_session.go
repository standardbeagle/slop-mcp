package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/jsonnum"
	"github.com/standardbeagle/slop/pkg/slop"
)

const (
	// stopGrace is how long a script whose time is up may take to stop where it
	// can be resumed. Most calls end with the script's context.
	stopGrace = 2 * time.Second

	maxPreview  = 80    // bytes shown of a variable
	maxPreviews = 4000  // bytes shown of all variables
	maxValue    = 16000 // bytes of a value that was asked for
	maxFrames   = 10
)

// SlopCall is a call of a script, to an MCP or (without a service) a builtin.
type SlopCall struct {
	Service string                     `json:"service,omitempty"`
	Method  string                     `json:"method,omitempty"`
	Args    []json.RawMessage          `json:"args,omitempty"`
	Kwargs  map[string]json.RawMessage `json:"kwargs,omitempty"`
}

// StoppedRun tells where a script stopped and how to go on.
type StoppedRun struct {
	Reason     slop.StopReason `json:"reason"`
	Message    string          `json:"message,omitempty"`
	Line       int             `json:"line,omitempty"`
	SourceLine string          `json:"source_line,omitempty"`
	slopDebugInfo

	EmittedCount int            `json:"emitted_count,omitempty"`
	Emitted      []any          `json:"emitted,omitempty"`
	Stack        []StoppedFrame `json:"stack,omitempty"`
	Call         *SlopCall      `json:"call,omitempty"`
	Variables    map[string]any `json:"variables,omitempty"`
}

// StoppedFrame is a running function; Function is empty for the top level.
type StoppedFrame struct {
	Function  string            `json:"function,omitempty"`
	Line      int               `json:"line,omitempty"` // SLOP 0.5.0 does not know that of every caller
	Variables map[string]string `json:"variables,omitempty"`
	Hidden    int               `json:"hidden,omitempty"` // variables left out
}

// slopDebugInfo is what is needed to go on with a script.
type slopDebugInfo struct {
	DebugToken  string            `json:"debug_token,omitempty"`
	ResumeModes []slop.ResumeMode `json:"resume_modes,omitempty"`
	DebugError  string            `json:"debug_error,omitempty"` // why there is no token
}

// resumeModes are those that can work after a stop.
func resumeModes(c *slop.Checkpoint) []slop.ResumeMode {
	switch {
	case c.Failure == nil:
		return nil // just resume
	case c.Failure.Kind == slop.FailureCall:
		return []slop.ResumeMode{slop.ResumeRetryCall, slop.ResumeAcceptResult}
	case c.Failure.Kind == slop.FailureEvaluation:
		return []slop.ResumeMode{slop.ResumeContinue, slop.ResumeAcceptResult}
	}
	return []slop.ResumeMode{slop.ResumeContinue}
}

func (s *Server) handleDebugAction(ctx context.Context, input RunSlopInput) (RunSlopOutput, error) {
	if input.DebugToken == "" {
		return RunSlopOutput{}, fmt.Errorf("action %q needs a debug_token", input.Action)
	}
	if input.Script != "" || input.FilePath != "" || input.Recipe != "" {
		return RunSlopOutput{}, fmt.Errorf("action %q goes with the script of the debug_token, which cannot be changed", input.Action)
	}
	if input.Action != "resume" && input.changesResume() {
		return RunSlopOutput{}, errors.New("mode, result, call, set and breakpoints need action \"resume\"")
	}
	if input.Action != "inspect" && input.Variables != nil {
		return RunSlopOutput{}, errors.New("variables needs action \"inspect\"")
	}
	session, err := s.debugStore.open(input.DebugToken)
	if err != nil {
		return RunSlopOutput{}, err
	}
	switch input.Action {
	case "inspect":
		return s.inspectScript(ctx, session, input.Variables)
	case "resume":
		return s.resumeScript(ctx, session, input)
	case "abort":
		taken, err := session.move(debugRunning) // so that nobody resumes it now
		if err != nil {
			return RunSlopOutput{}, err
		}
		if err := taken.remove(); err != nil {
			return RunSlopOutput{}, err
		}
		return RunSlopOutput{Result: "aborted"}, nil
	}
	return RunSlopOutput{}, fmt.Errorf("unknown action %q: use run, inspect, resume or abort", input.Action)
}

func (input RunSlopInput) changesResume() bool {
	return input.Mode != "" || input.Result != nil || input.Call != nil || input.Set != nil || input.Breakpoints != nil
}

func (session debugSession) checkpoint() (*slop.Checkpoint, error) {
	data, err := session.read()
	if err != nil {
		return nil, err
	}
	return slop.UnmarshalCheckpoint(data)
}

// lockText is everything of a run that may name a function, for LockScript.
func lockText(script string, breakpoints []slop.Breakpoint, call *slop.ServiceCall) string {
	text := []string{script}
	for _, b := range breakpoints {
		text = append(text, b.Condition)
	}
	if call != nil {
		text = append(text, call.Method)
	}
	return strings.Join(text, "\n")
}

func (s *Server) runScript(ctx context.Context, script string, breakpoints []slop.Breakpoint) (RunSlopOutput, error) {
	return s.runResumable(ctx, script, lockText(script, breakpoints, nil), nil,
		func(ctx context.Context, rt *slop.Runtime) (*slop.ExecutionResult, error) {
			if _, err := rt.Parse(script); err != nil {
				return nil, parseSlopError(script, err)
			}
			r, err := rt.ExecuteResumable(ctx, script, slop.ExecuteOptions{Breakpoints: breakpoints})
			if !errors.Is(err, slop.ErrModulesNotResumable) || len(breakpoints) > 0 {
				return r, err
			}
			value, err := rt.Execute(script)
			if err != nil {
				return nil, parseSlopError(script, err)
			}
			return &slop.ExecutionResult{Status: slop.StatusCompleted, Result: value, Emitted: rt.Emitted()}, nil
		})
}

func (s *Server) resumeScript(ctx context.Context, session debugSession, input RunSlopInput) (RunSlopOutput, error) {
	checkpoint, err := session.checkpoint()
	if err != nil {
		return RunSlopOutput{}, err
	}
	opts := slop.ResumeOptions{Mode: input.Mode, Breakpoints: input.Breakpoints}
	if input.Result != nil {
		if opts.Result, err = jsonToSlop(input.Result); err != nil {
			return RunSlopOutput{}, fmt.Errorf("result: %w", err)
		}
	}
	if opts.Set, err = jsonMapToSlop(input.Set); err != nil {
		return RunSlopOutput{}, fmt.Errorf("set: %w", err)
	}
	var call *slop.ServiceCall
	if input.Call != nil || input.Mode == slop.ResumeRetryCall {
		if call, err = s.failedCall(ctx, checkpoint); err != nil {
			return RunSlopOutput{}, err
		}
	}
	if input.Call != nil {
		if err := input.Call.change(call); err != nil {
			return RunSlopOutput{}, err
		}
		opts.Call = call
	}
	breakpoints := slices.Concat(checkpoint.Breakpoints, input.Breakpoints)
	return s.runResumable(ctx, checkpoint.Script, lockText(checkpoint.Script, breakpoints, call), &session,
		func(ctx context.Context, rt *slop.Runtime) (*slop.ExecutionResult, error) {
			// The runtime counts the time of all runs together; each has the whole of it.
			rt.Context().Limits.MaxDuration += max(0, checkpoint.Snapshot.Used.Seconds)
			return rt.Resume(ctx, checkpoint, opts)
		})
}

// failedCall is the call a script stopped at. Its values are not those of the
// script when it is resumed, but copies.
func (s *Server) failedCall(ctx context.Context, c *slop.Checkpoint) (*slop.ServiceCall, error) {
	rt := s.newSlopRuntime(ctx)
	defer rt.Close()
	state, err := rt.Inspect(c)
	if err != nil {
		return nil, err
	}
	if state.Call == nil {
		return nil, errors.New("the script did not stop at a failed call")
	}
	return state.Call, nil
}

// change replaces the parts of call that c has.
func (c *SlopCall) change(call *slop.ServiceCall) (err error) {
	if c.Service != "" {
		call.Service = c.Service
	}
	if c.Method != "" {
		call.Method = c.Method
	}
	if c.Args != nil {
		call.Args = make([]slop.Value, len(c.Args))
		for i, arg := range c.Args {
			if call.Args[i], err = jsonToSlop(arg); err != nil {
				return fmt.Errorf("call.args[%d]: %w", i, err)
			}
		}
	}
	if c.Kwargs != nil {
		if call.Kwargs, err = jsonMapToSlop(c.Kwargs); err != nil {
			return fmt.Errorf("call.kwargs: %w", err)
		}
	}
	// A copy of a function would work with copies of the script's variables.
	if holdsFunction(slop.NewListValue(call.Args), nil) || holdsFunction(&slop.MapValue{Pairs: call.Kwargs}, nil) {
		return errors.New("this call is given a function of the script, so it cannot be changed: retry it as it is, or use accept_result")
	}
	return nil
}

// holdsFunction looks into lists and maps, each once.
func holdsFunction(v slop.Value, seen map[slop.Value]bool) bool {
	if seen == nil {
		seen = map[slop.Value]bool{}
	}
	if seen[v] {
		return false
	}
	seen[v] = true
	switch v := v.(type) {
	case *slop.ListValue:
		return slices.ContainsFunc(v.Elements, func(item slop.Value) bool { return holdsFunction(item, seen) })
	case *slop.MapValue:
		for _, item := range v.Pairs {
			if holdsFunction(item, seen) {
				return true
			}
		}
	case *slop.StringValue, *slop.IntValue, *slop.NumberValue, *slop.BoolValue, *slop.NullValue:
		return false
	}
	return slices.Contains([]string{"function", "lambda", "builtin", "service"}, v.Type())
}

func jsonToSlop(data json.RawMessage) (slop.Value, error) {
	v, err := jsonnum.Decode(data)
	if err != nil {
		return nil, err
	}
	return slop.GoToValue(v), nil
}

func jsonMapToSlop(m map[string]json.RawMessage) (map[string]slop.Value, error) {
	if m == nil {
		return nil, nil
	}
	values := make(map[string]slop.Value, len(m))
	for name, data := range m {
		v, err := jsonToSlop(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		values[name] = v
	}
	return values, nil
}

// runResumable runs a script, or goes on with the one of session, and keeps it if
// it stops. run gets a new runtime. Each run has the whole time of a script.
func (s *Server) runResumable(ctx context.Context, script, lockText string, session *debugSession,
	run func(context.Context, *slop.Runtime) (*slop.ExecutionResult, error),
) (RunSlopOutput, error) {
	// Some scripts must run alone (see builtins.LockScript). The lock is released
	// when execution truly ends, which on timeout may be after this has returned.
	execCtx, cancel, release, err := beginSlopExec(ctx, lockText, s.scriptTimeout())
	if err != nil {
		return RunSlopOutput{}, err
	}
	defer cancel()
	// Until awaitSlop has the lock, a panic must still release it, or it would
	// hold up other scripts forever.
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()

	// No MCP is connected unless the script calls one of its tools.
	rt := s.newSlopRuntime(execCtx)
	defer rt.Close()

	var running *debugSession
	if session != nil {
		taken, err := session.move(debugRunning)
		if err != nil {
			return RunSlopOutput{}, err
		}
		running = &taken
	}

	type outcome struct {
		*slop.ExecutionResult
		debug   slopDebugInfo
		refused error // nothing of the script ran
	}
	var left atomic.Bool // the caller has its answer already
	handedOff = true
	result, err := awaitSlop(execCtx, stopGrace, release, func() (outcome, error) {
		r, err := run(execCtx, rt)
		release()
		if err != nil {
			if running != nil {
				_, moveErr := running.move(debugStopped)
				err = errors.Join(err, moveErr)
			}
			return outcome{refused: err}, nil
		}
		if running == nil && left.Load() {
			return outcome{ExecutionResult: r}, nil // nobody would have the token
		}
		return outcome{r, s.keepStopped(execCtx, r, running), nil}, nil
	})
	if err != nil { // it panicked, or did not stop in time
		left.Store(true)
		return RunSlopOutput{}, parseSlopError(script, err)
	}
	if result.refused != nil {
		return RunSlopOutput{}, result.refused
	}
	return runOutput(script, result.ExecutionResult, result.debug, execCtx.Err() != nil)
}

// keepStopped saves a script that stopped, and ends the session of one that did
// not. That it could not be saved must not hide why it stopped.
func (s *Server) keepStopped(ctx context.Context, r *slop.ExecutionResult, running *debugSession) slopDebugInfo {
	end := func(err error) slopDebugInfo {
		if running != nil {
			if removeErr := running.remove(); removeErr != nil && s.logger != nil {
				s.logger.Warn("cannot remove a debug session", "error", removeErr)
			}
		}
		if err == nil {
			return slopDebugInfo{}
		}
		return slopDebugInfo{DebugError: "cannot be resumed: " + err.Error()}
	}
	if r.Status == slop.StatusCompleted {
		return end(nil)
	}
	if r.CheckpointErr != nil {
		return end(r.CheckpointErr)
	}
	if s.debugStore == nil {
		return end(errors.New("debug sessions are switched off here"))
	}
	if running == nil && errors.Is(ctx.Err(), context.Canceled) {
		return end(nil) // the caller is gone and will never have the token
	}
	data, err := slop.MarshalCheckpoint(r.Checkpoint)
	if err != nil {
		return end(err)
	}
	var kept debugSession
	if running == nil {
		kept, err = s.debugStore.create(data)
	} else {
		kept, err = running.next(data)
	}
	if err != nil {
		return end(err)
	}
	return slopDebugInfo{DebugToken: kept.token(), ResumeModes: resumeModes(r.Checkpoint)}
}

func runOutput(script string, r *slop.ExecutionResult, debug slopDebugInfo, timeUp bool) (RunSlopOutput, error) {
	// ValueToGo first: valueToAny alone would show the evaluator's structs.
	emitted := make([]any, 0, len(r.Emitted))
	for _, v := range r.Emitted {
		emitted = append(emitted, valueToAny(slop.ValueToGo(v)))
	}
	if r.Status == slop.StatusCompleted {
		return RunSlopOutput{Result: valueToAny(slop.ValueToGo(r.Result)), Emitted: emitted}, nil
	}
	stopped := describeStop(script, r.Checkpoint)
	if r.Status == slop.StatusPaused {
		stopped.slopDebugInfo = debug
		return RunSlopOutput{Emitted: emitted, Stopped: &stopped}, nil
	}
	if timeUp {
		stopped.Message = "SLOP execution canceled or timed out: " + stopped.Message
	}
	return RunSlopOutput{}, &slopError{
		Type:    "runtime",
		Message: stopped.Message,
		Errors: []slopErrorDetail{{
			Line: stopped.Line, Column: r.Checkpoint.Location.Column, Message: stopped.Message, SourceLine: stopped.SourceLine,
		}},
		slopDebugInfo: debug,
	}
}

func describeStop(script string, c *slop.Checkpoint) StoppedRun {
	stopped := StoppedRun{Reason: c.Reason, Message: c.Message, Line: c.Location.Line}
	if c.Failure != nil {
		stopped.Message = c.Failure.Message
	}
	if lines := strings.Split(script, "\n"); stopped.Line > 0 && stopped.Line <= len(lines) {
		stopped.SourceLine = strings.TrimSpace(lines[stopped.Line-1])
	}
	return stopped
}

// inspectScript shows a stopped script in short, and the variables in names in full.
func (s *Server) inspectScript(ctx context.Context, session debugSession, names []string) (RunSlopOutput, error) {
	checkpoint, err := session.checkpoint()
	if err != nil {
		return RunSlopOutput{}, err
	}
	rt := s.newSlopRuntime(ctx)
	defer rt.Close()
	state, err := rt.Inspect(checkpoint)
	if err != nil {
		return RunSlopOutput{}, err
	}
	if len(names) > 0 {
		values, err := findVariables(state.Stack, names)
		return RunSlopOutput{Result: values}, err
	}

	stopped := describeStop(checkpoint.Script, checkpoint)
	stopped.ResumeModes = resumeModes(checkpoint)
	stopped.EmittedCount = len(state.Emitted)
	for _, v := range state.Emitted[max(0, len(state.Emitted)-3):] {
		stopped.Emitted = append(stopped.Emitted, showValue(v, maxPreview))
	}
	if state.Call != nil {
		stopped.Call = showCall(state.Call)
	}
	left := maxPreviews
	for i, frame := range state.Stack {
		if i == maxFrames-1 && len(state.Stack) > maxFrames {
			i = len(state.Stack) - 1 // the top level is always of interest
			frame = state.Stack[i]
		}
		f := StoppedFrame{Function: frame.Function, Line: frame.Location.Line, Variables: map[string]string{}}
		for _, name := range frame.Names() {
			if isScriptFunction(frame.Variables[name]) {
				continue
			}
			if left <= 0 {
				f.Hidden++
				continue
			}
			text, _ := valueText(frame.Variables[name], maxPreview)
			f.Variables[name] = text
			left -= len(name) + len(text)
		}
		stopped.Stack = append(stopped.Stack, f)
		if i == len(state.Stack)-1 {
			break
		}
	}
	return RunSlopOutput{Stopped: &stopped}, nil
}

func isScriptFunction(v slop.Value) bool { return v.Type() == "function" || v.Type() == "lambda" }

// findVariables gives each name the value the innermost function sees.
func findVariables(stack []slop.StackFrame, names []string) (map[string]any, error) {
	values := map[string]any{}
	for _, name := range names {
		i := slices.IndexFunc(stack, func(f slop.StackFrame) bool { return f.Variables[name] != nil })
		if i < 0 {
			return nil, fmt.Errorf("the script has no variable %q where it stopped", name)
		}
		values[name] = showValue(stack[i].Variables[name], maxValue)
	}
	return values, nil
}

func showCall(c *slop.ServiceCall) *SlopCall {
	show := func(v slop.Value) json.RawMessage {
		data, _ := json.Marshal(showValue(v, maxValue/4))
		return data
	}
	call := &SlopCall{Service: c.Service, Method: c.Method}
	for _, arg := range c.Args {
		call.Args = append(call.Args, show(arg))
	}
	for name, v := range c.Kwargs {
		if call.Kwargs == nil {
			call.Kwargs = map[string]json.RawMessage{}
		}
		call.Kwargs[name] = show(v)
	}
	return call
}

// showValue is the value, or the start of its text if that has more than most bytes.
func showValue(v slop.Value, most int) any {
	text, whole := valueText(v, most)
	if whole {
		return json.RawMessage(text)
	}
	return text
}

// valueText writes a value as JSON and stops after most bytes. It looks at no more
// of the value than that: a small list that holds others many times, or itself, can
// have a text without end.
func valueText(v slop.Value, most int) (text string, whole bool) {
	var b strings.Builder
	writeValue(&b, v, most)
	if b.Len() <= most {
		return b.String(), true
	}
	return strings.ToValidUTF8(b.String()[:most], "") + "... (cut)", false
}

func writeValue(b *strings.Builder, v slop.Value, most int) {
	if b.Len() > most {
		return
	}
	plain := func(v any) {
		data, err := json.Marshal(v)
		if err != nil { // NaN and infinity
			data, _ = json.Marshal(fmt.Sprint(v))
		}
		b.Write(data)
	}
	switch v := v.(type) {
	case *slop.ListValue:
		b.WriteByte('[')
		for i, item := range v.Elements {
			if b.Len() > most {
				return
			}
			if i > 0 {
				b.WriteByte(',')
			}
			writeValue(b, item, most)
		}
		b.WriteByte(']')
	case *slop.MapValue:
		b.WriteByte('{')
		for i, name := range v.Keys() {
			if b.Len() > most {
				return
			}
			if i > 0 {
				b.WriteByte(',')
			}
			plain(name)
			b.WriteByte(':')
			writeValue(b, v.Pairs[name], most)
		}
		b.WriteByte('}')
	case *slop.StringValue, *slop.IntValue, *slop.NumberValue, *slop.BoolValue, *slop.NullValue, nil:
		plain(slop.ValueToGo(v))
	default:
		plain(v.String())
	}
}
