package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// An ID above 2^53 that a script takes from one tool and hands to another must
// arrive with the same digits, however the first tool sent it.
func TestRunSlop_PassesLargeIntegersOnUnchanged(t *testing.T) {
	const answer = `{"id":1234567890123456789,"count":7}`
	for name, result := range map[string]*mcp.CallToolResult{
		"text": {Content: []mcp.Content{&mcp.TextContent{Text: answer}}},
		"structured": {
			Content:           []mcp.Content{&mcp.TextContent{Text: answer}},
			StructuredContent: json.RawMessage(answer),
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // connecting writes the tool cache
			received := make(chan string, 1)
			anything := map[string]any{"type": "object"}
			web := mcp.NewServer(&mcp.Implementation{Name: "web", Version: "1"}, nil)
			web.AddTool(&mcp.Tool{Name: "find", InputSchema: anything},
				func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { return result, nil })
			web.AddTool(&mcp.Tool{Name: "use", InputSchema: anything},
				func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					received <- string(req.Params.Arguments)
					return &mcp.CallToolResult{}, nil
				})
			ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return web }, nil))
			defer ts.Close()

			s := mockServer(nil)
			defer s.registry.Close()
			s.registry.SetConfigured(config.MCPConfig{Name: "web", Type: "http", URL: ts.URL})

			args, err := json.Marshal(RunSlopInput{Script: "found = web.find()\nweb.use(id: found[\"id\"], half: found[\"count\"] / 2)\nfound"})
			require.NoError(t, err)
			out, err := s.wrapRunSlop(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: args}})
			require.NoError(t, err)
			require.False(t, out.IsError, "%+v", out.Content)

			// Small numbers still divide with a fraction.
			require.Equal(t, `{"half":3.5,"id":1234567890123456789}`, <-received)
			shown, err := json.Marshal(out)
			require.NoError(t, err)
			require.Contains(t, string(shown), "1234567890123456789")
		})
	}
}
