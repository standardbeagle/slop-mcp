package builtins

import (
	"testing"

	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type kwargsService struct{}

func (kwargsService) Call(tool string, _ []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
	return slop.GoToValue(map[string]any{"tool": tool, "id": slop.ValueToGo(kwargs["id"])}), nil
}

func TestMCPCall(t *testing.T) {
	rt := NewRuntime()
	defer rt.Close()
	rt.RegisterExternalService("my-server", kwargsService{})

	got, err := rt.Execute(`__mcp_call__("my-server", "get", {id: 9007199254740993})`)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"tool": "get", "id": int64(9007199254740993)}, slop.ValueToGo(got))

	for script, message := range map[string]string{
		`__mcp_call__("other", "get", {})`:      `no MCP server named "other"`,
		`__mcp_call__("my-server", "get", [1])`: "params must be a map",
		`__mcp_call__("my-server", none, {})`:   "tool must be a string",
		`__mcp_call__("my-server")`:             "takes 2 or 3 arguments",
	} {
		_, err := rt.Execute(script)
		assert.ErrorContains(t, err, message)
	}
	assert.True(t, IsReservedBuiltin("__mcp_call__"))
}
