package builtins

import (
	"fmt"
	"os"

	"github.com/standardbeagle/slop/pkg/slop"
)

// registerEnv keeps env_get, env_mode and env_debug, which slop dropped in
// v0.4.0, for the scripts and custom tools that use them.
func registerEnv(rt *slop.Runtime) {
	rt.RegisterBuiltin("env_get", func(args []slop.Value, _ map[string]slop.Value) (slop.Value, error) {
		if len(args) < 1 || len(args) > 2 {
			return nil, fmt.Errorf("env_get(name, default) takes 1 or 2 arguments, got %d", len(args))
		}
		name, ok := slop.ValueToGo(args[0]).(string)
		if !ok {
			return nil, fmt.Errorf("env_get: name must be a string")
		}
		if val := os.Getenv(name); val != "" {
			return slop.NewStringValue(val), nil
		}
		if len(args) == 2 {
			return args[1], nil
		}
		return slop.NewNullValue(), nil
	})
	rt.RegisterBuiltin("env_mode", func(args []slop.Value, _ map[string]slop.Value) (slop.Value, error) {
		if len(args) != 0 {
			return nil, fmt.Errorf("env_mode() takes no arguments, got %d", len(args))
		}
		for _, name := range []string{"SLOP_ENV", "ENV", "NODE_ENV"} {
			if mode := os.Getenv(name); mode != "" {
				return slop.NewStringValue(mode), nil
			}
		}
		return slop.NewStringValue("development"), nil
	})
	rt.RegisterBuiltin("env_debug", func(args []slop.Value, _ map[string]slop.Value) (slop.Value, error) {
		if len(args) != 0 {
			return nil, fmt.Errorf("env_debug() takes no arguments, got %d", len(args))
		}
		debug := os.Getenv("SLOP_DEBUG")
		return slop.NewBoolValue(debug == "1" || debug == "true"), nil
	})
}
