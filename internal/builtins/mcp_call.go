package builtins

import (
	"fmt"

	"github.com/standardbeagle/slop/pkg/slop"
)

// registerMCPCall adds __mcp_call__(server, tool, params), for a script that
// has the names of the server and the tool in variables. It is the same call as
// server.tool(name: value, ...).
func registerMCPCall(rt *slop.Runtime) *slop.Runtime {
	rt.RegisterBuiltin("__mcp_call__", func(args []slop.Value, _ map[string]slop.Value) (slop.Value, error) {
		if len(args) < 2 || len(args) > 3 {
			return nil, fmt.Errorf("__mcp_call__(server, tool, params) takes 2 or 3 arguments, got %d", len(args))
		}
		server, ok := slop.ValueToGo(args[0]).(string)
		if !ok {
			return nil, fmt.Errorf("__mcp_call__: server must be a string")
		}
		tool, ok := slop.ValueToGo(args[1]).(string)
		if !ok {
			return nil, fmt.Errorf("__mcp_call__: tool must be a string")
		}
		kwargs := map[string]slop.Value{}
		if len(args) == 3 {
			switch params := slop.ValueToGo(args[2]).(type) {
			case nil:
			case map[string]any:
				for name, value := range params {
					kwargs[name] = slop.GoToValue(value)
				}
			default:
				return nil, fmt.Errorf("__mcp_call__: params must be a map")
			}
		}
		service, ok := rt.Services()[server]
		if !ok {
			return nil, fmt.Errorf("__mcp_call__: no MCP server named %q", server)
		}
		return service.Call(tool, nil, kwargs)
	})
	return rt
}
