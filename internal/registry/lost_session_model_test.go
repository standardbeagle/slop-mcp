package registry

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/cache"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/logging"
)

// TestModel_LostSession takes the real registry through every transition of
// models/races/lost-session-race.kdl, with this binary as the driver.
func TestModel_LostSession(t *testing.T) {
	walkModel(t, "lost-session-race", "drive-lost-session")
}

// walkModel generates the scenarios of a model in models/races and runs them
// against this binary, started with SLOP_TEST_MCP=mode as the driver.
func walkModel(t *testing.T, name, mode string) {
	t.Helper()
	statewalk, err := exec.LookPath("statewalk")
	if err != nil {
		t.Skip("statewalk is not installed")
	}
	exe, err := os.Executable()
	require.NoError(t, err)
	model := filepath.Join("..", "..", "models", "races", name+".kdl")
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, statewalk, args...).CombinedOutput()
		require.NoError(t, err, "statewalk %s:\n%s", args[0], out)
		t.Logf("%s", out)
	}
	run("gen", model, "--out", dir)
	t.Setenv("SLOP_TEST_MCP", mode)
	run("run", model, dir, "--driver", "'"+exe+"'")
}

// lostSession is the registry of one scenario, and the points it is stopped at:
// before the tools of the new session get into the index (indexing), and before
// the session can be seen (held).
type lostSession struct {
	r        *Registry
	dir      string
	old      *mcpConnection
	indexing chan struct{} // a rebuild of the index has begun
	goOn     chan struct{} // closed to let it finish
	armed    bool
	held     bool // we hold r.mu for reading, so no session can be installed
	calls    map[string]*modelCall
}

type modelCall struct {
	done    chan struct{}
	err     error         // once done is closed
	waiting chan struct{} // closed when it waits for another call's connect
}

// waitingContext tells when it is first waited on.
type waitingContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *waitingContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func newLostSession() (modelScenario, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "lost-session")
	if err != nil {
		return nil, err
	}
	s := &lostSession{
		r:        NewWithCache(logging.Default(), cache.NewStoreWithPath(filepath.Join(dir, "tools.json"))),
		dir:      dir,
		indexing: make(chan struct{}, 1),
		goOn:     make(chan struct{}),
		calls:    map[string]*modelCall{},
	}
	err = s.r.Connect(context.Background(), config.MCPConfig{Name: "m", Type: "command", Command: exe,
		Env: map[string]string{"SLOP_TEST_MCP": "serve"}})
	if err != nil {
		return s, err
	}
	s.old = s.r.connections["m"]
	// The server as it was wanted a parameter that it no longer has.
	s.r.AddToolsForTesting("m", []ToolInfo{{Name: "new_tool", MCPName: "m", InputSchema: map[string]any{
		"properties": map[string]any{"version": map[string]any{"type": "integer"}},
		"required":   []any{"version"},
	}}})
	s.r.SetOverrideProvider(s)
	return s, nil
}

func (s *lostSession) close() {
	s.letGo()
	s.r.Close()
	_ = os.RemoveAll(s.dir)
}

// letGo ends whatever stop the scenario is at.
func (s *lostSession) letGo() {
	select {
	case <-s.goOn:
	default:
		close(s.goOn)
	}
	if s.held {
		s.held = false
		s.r.mu.RUnlock()
	}
}

// OverrideFor is called for each tool while the index is built.
func (s *lostSession) OverrideFor(string, string) (string, map[string]string, string, bool) {
	if s.armed {
		select {
		case s.indexing <- struct{}{}:
		default:
		}
		<-s.goOn
	}
	return "", nil, "", false
}

func (*lostSession) CustomTools() []CustomToolDecl { return nil }

// call does what the execute_tool handler does.
func (s *lostSession) call(name string) *modelCall {
	c := &modelCall{done: make(chan struct{}), waiting: make(chan struct{})}
	s.calls[name] = c
	go func() {
		defer close(c.done)
		ctx := &waitingContext{Context: context.Background(), waiting: c.waiting}
		params := json.RawMessage(`{}`)
		if s.r.PreflightParameters("m", "new_tool", params) != nil {
			s.r.HasLiveSession("m")
			if c.err = s.r.EnsureConnected(ctx, "m"); c.err != nil {
				return
			}
			if c.err = s.r.PreflightParameters("m", "new_tool", params); c.err != nil {
				return
			}
		}
		_, c.err = s.r.ExecuteToolRawJSON(ctx, "m", "new_tool", params)
	}()
	return c
}

const modelStep = 30 * time.Second

func await(what string, ch <-chan struct{}) error {
	select {
	case <-ch:
		return nil
	case <-time.After(modelStep):
		return errors.New("timed out waiting for " + what)
	}
}

func (s *lostSession) perform(action, instance string) error {
	switch action {
	case "end":
		s.armed = true // no index is being built: nothing else runs yet
		if err := s.old.transport.(*mcp.CommandTransport).Command.Process.Kill(); err != nil {
			return err
		}
		return await("the session to end", s.old.ended)
	case "dial":
		s.call(instance)
		return await("the new tool list", s.indexing)
	case "join":
		c := s.call(instance)
		if s.held { // it cannot get past r.mu, wherever it is, and that cannot be seen
			return nil
		}
		return await("the call to wait for the connect", c.waiting)
	case "refresh":
		before := s.r.loadIndex()
		s.r.mu.RLock()
		s.held = true
		close(s.goOn)
		for end := time.Now().Add(modelStep); s.r.loadIndex() == before; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				return errors.New("timed out waiting for the index")
			}
		}
		return nil
	case "install":
		s.letGo()
		for name, c := range s.calls {
			if err := await(name, c.done); err != nil {
				return err
			}
		}
		return nil
	case "call", "refused":
		return await(instance, s.call(instance).done)
	}
	return fmt.Errorf("unknown action %q", action)
}

func (s *lostSession) observe(machine, instance string) (string, error) {
	switch machine {
	case "Session":
		if !s.held { // a second read lock would wait behind the install
			s.r.mu.RLock()
			defer s.r.mu.RUnlock()
		}
		conn := s.r.connections["m"]
		switch {
		case conn == s.old && !conn.hasEnded():
			return "Old", nil
		case conn != nil && conn != s.old:
			return "New", nil
		case s.r.states["m"].state == StateConnecting:
			return "Dialing", nil
		}
		return "Ended", nil
	case "Index":
		if len(extractParamsFromSchema(s.r.loadIndex().GetTool("m", "new_tool").InputSchema)) > 0 {
			return "OldTools", nil
		}
		return "NewTools", nil
	case "Call":
		c := s.calls[instance]
		if c == nil {
			return "Idle", nil
		}
		select {
		case <-c.done:
		default:
			return "Waiting", nil
		}
		if c.err != nil {
			fmt.Fprintln(os.Stderr, instance, "failed:", c.err)
			return "Refused", nil
		}
		return "Served", nil
	}
	return "", fmt.Errorf("unknown machine %q", machine)
}

// modelScenario is the real thing that a model describes, in one scenario.
type modelScenario interface {
	perform(action, instance string) error
	observe(machine, instance string) (string, error)
	close()
}

// driveModel speaks statewalk's driver protocol on stdin and stdout.
func driveModel(start func() (modelScenario, error)) {
	var s modelScenario
	end := func() {
		if s != nil {
			s.close()
			s = nil
		}
	}
	defer end()
	out := json.NewEncoder(os.Stdout)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		var req struct {
			ID                            int
			Op, Machine, Action, Instance string
		}
		reply := map[string]any{"result": "ok"}
		err := json.Unmarshal(in.Bytes(), &req)
		if err == nil {
			switch req.Op {
			case "hello":
				reply["driver"], reply["adapters"] = "slop-mcp-registry", []string{"registry"}
			case "reset":
				end()
				s, err = start()
			case "perform":
				reply["result"], err = "done", s.perform(req.Action, req.Instance)
			case "observe":
				reply["state"], err = s.observe(req.Machine, req.Instance)
			case "bye":
			default:
				reply["result"] = "unsupported"
			}
		}
		if err != nil {
			reply = map[string]any{"result": "fault", "message": err.Error()}
		}
		reply["id"] = req.ID
		if out.Encode(reply) != nil || req.Op == "bye" {
			return
		}
	}
}
