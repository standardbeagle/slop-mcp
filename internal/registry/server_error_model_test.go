package registry

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/standardbeagle/slop-mcp/internal/cache"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/logging"
)

// TestModel_ServerError takes the real registry through every transition of
// models/races/server-error-race.kdl, with this binary as the driver.
func TestModel_ServerError(t *testing.T) {
	walkModel(t, "server-error-race", "drive-server-error")
}

type serverErrorScenario struct {
	r       *Registry
	dir     string
	server  *httptest.Server
	gone    bool
	arrived chan struct{}       // a call has reached the server
	answers chan *jsonrpc.Error // what the server answers it with
	call    chan struct{}       // closed when the last call is over
	err     error               // of that call, once call is closed
}

func newServerErrorScenario() (modelScenario, error) {
	dir, err := os.MkdirTemp("", "server-error")
	if err != nil {
		return nil, err
	}
	if err := os.Setenv("XDG_CONFIG_HOME", dir); err != nil { // no stored login
		return nil, err
	}
	s := &serverErrorScenario{
		r:       NewWithCache(logging.Default(), cache.NewStoreWithPath(filepath.Join(dir, "tools.json"))),
		dir:     dir,
		arrived: make(chan struct{}, 1),
		answers: make(chan *jsonrpc.Error, 1),
	}
	s.server = httptest.NewServer(scriptedServer(func(ctx context.Context, method string) *jsonrpc.Error {
		if method != "tools/call" {
			return nil
		}
		s.arrived <- struct{}{}
		select {
		case answer := <-s.answers:
			return answer
		case <-ctx.Done():
			return nil
		}
	}))
	return s, s.r.Connect(context.Background(), config.MCPConfig{Name: "m", Type: "http", URL: s.server.URL})
}

func (s *serverErrorScenario) close() {
	s.stop()
	_ = s.r.Close()
	_ = os.RemoveAll(s.dir)
}

func (s *serverErrorScenario) stop() {
	if !s.gone {
		s.gone = true
		_ = s.server.Listener.Close()
		s.server.CloseClientConnections()
		s.server.Close()
	}
}

func (s *serverErrorScenario) begin() {
	done := make(chan struct{})
	s.call = done
	go func() {
		defer close(done)
		_, s.err = s.r.ExecuteTool(context.Background(), "m", "do", nil)
	}()
}

func (s *serverErrorScenario) perform(action, _ string) error {
	switch action {
	case "send", "again":
		s.begin()
		return await("the call to reach the server", s.arrived)
	case "error":
		s.answers <- &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "backend: connection refused"}
		return await("the answer", s.call)
	case "stop":
		s.stop()
		return nil
	case "crash":
		s.stop()
		return await("the call to end", s.call)
	case "refused", "refused-again":
		s.begin()
		return await("the call to end", s.call)
	}
	return fmt.Errorf("unknown action %q", action)
}

func (s *serverErrorScenario) observe(machine, _ string) (string, error) {
	switch machine {
	case "Server":
		if s.gone {
			return "Gone", nil
		}
		return "Up", nil
	case "Session":
		if s.r.GetState("m") == StateConnected {
			return "Connected", nil
		}
		return "Dropped", nil
	case "Call":
		if s.call == nil {
			return "Idle", nil
		}
		select {
		case <-s.call:
		default:
			return "Sent", nil
		}
		if s.err == nil {
			return "", errors.New("the call succeeded")
		}
		if serverAnswer(s.err) != nil {
			return "Answered", nil
		}
		return "Lost", nil
	}
	return "", fmt.Errorf("unknown machine %q", machine)
}
