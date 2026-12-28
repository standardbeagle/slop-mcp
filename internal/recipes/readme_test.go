package recipes

import (
	"os"
	"regexp"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/builtins"
	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// canned is an MCP server with one fixed answer per tool.
type canned struct {
	echo
	answers map[string]any
}

func (c *canned) Call(tool string, args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
	if _, err := c.echo.Call(tool, args, kwargs); err != nil {
		return nil, err
	}
	return slop.GoToValue(c.answers[tool]), nil
}

// People and agents copy the scripts of the package pages, so they must run.
func TestReadmes_ScriptsRun(t *testing.T) {
	script := regexp.MustCompile("(?s)```python\n(.*?)```")

	for _, readme := range []string{"../../npm/README.md", "../../PYPI_README.md"} {
		t.Run(readme, func(t *testing.T) {
			text, err := os.ReadFile(readme)
			require.NoError(t, err)

			gmail := &canned{answers: map[string]any{"search_messages": []any{
				map[string]any{"id": "m1", "subject": "Renew", "from": "ann", "snippet": "by Friday"},
			}}}
			lci := &canned{answers: map[string]any{"search": []any{
				map[string]any{"file": "web/a.go", "symbol": "Serve", "kind": "function"},
				map[string]any{"file": "core/b.go", "symbol": "Store", "kind": "struct"},
				map[string]any{"file": "web/c.go", "symbol": "Page", "kind": "struct"},
			}}}
			jira, banana := &canned{}, &canned{}
			memory := builtins.NewMemoryStoreWithDir(t.TempDir())

			scripts := script.FindAllSubmatch(text, -1)
			require.Len(t, scripts, 3, "say below what a new script must do")
			var emitted []any
			run := func(source string) {
				rt := builtins.NewRuntime()
				defer rt.Close()
				builtins.RegisterMemory(t.Context(), rt, memory)
				for name, server := range map[string]*canned{"gmail": gmail, "lci": lci, "jira": jira, "banana": banana} {
					rt.RegisterExternalService(name, server)
				}
				_, err := builtins.RunScriptContext(t.Context(), rt, source)
				require.NoError(t, err, source)
				for _, value := range rt.Emitted() {
					emitted = append(emitted, slop.ValueToGo(value))
				}
			}
			for _, s := range scripts {
				run(string(s[1]))
			}
			run(`emit(saved: mem_load("project", "api_endpoints"))`)

			assert.Equal(t, []call{{"create_issue", map[string]any{
				"project": "OPS", "summary": "Renew", "description": "From: ann\n\nby Friday", "issue_type": "Task",
			}}}, jira.calls)
			require.Len(t, gmail.calls, 2)
			assert.Equal(t, call{"modify_message", map[string]any{"id": "m1", "remove_labels": []any{"UNREAD"}}}, gmail.calls[1])
			assert.Equal(t, []call{{"create_chart", map[string]any{
				"type": "bar", "title": "Structs by Package",
				"data": []any{
					map[string]any{"label": "core", "value": int64(1)},
					map[string]any{"label": "web", "value": int64(2)},
				},
			}}}, banana.calls)
			assert.Equal(t, []any{
				map[string]any{"created": int64(1)},
				map[string]any{"indexed": int64(1)},
				map[string]any{"saved": []any{map[string]any{"path": "web/a.go", "name": "Serve"}}},
			}, emitted)
		})
	}
}
