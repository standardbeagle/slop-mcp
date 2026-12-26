package builtins

import (
	"fmt"

	"github.com/standardbeagle/slop/pkg/slop"
)

// registerEnv makes a call to env_get, env_mode or env_debug say what to do
// instead. Without it a script would only learn that the name is undefined.
func registerEnv(rt *slop.Runtime) {
	for _, name := range []string{"env_get", "env_mode", "env_debug"} {
		rt.RegisterBuiltin(name, func([]slop.Value, map[string]slop.Value) (slop.Value, error) {
			return nil, fmt.Errorf("%s() was removed: scripts no longer see the environment of slop-mcp. Pass the value to the script or custom tool as an argument; a key for an MCP server belongs in that server's configuration", name)
		})
	}
}
