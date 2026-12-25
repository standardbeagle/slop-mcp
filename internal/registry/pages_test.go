package registry

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/standardbeagle/slop-mcp/internal/config"
)

// A server may give its lists in pages. What stands on the last one can be found
// and described like the rest.
func TestLists_ReadToTheLastPage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := mcp.NewServer(&mcp.Implementation{Name: "paged", Version: "1"}, &mcp.ServerOptions{PageSize: 2})
	for i := range 5 {
		mcp.AddTool(server, &mcp.Tool{Name: fmt.Sprintf("tool_%d", i), Description: "one of many"},
			func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
				return &mcp.CallToolResult{}, nil, nil
			})
		server.AddPrompt(&mcp.Prompt{Name: fmt.Sprintf("prompt_%d", i)}, nil)
		server.AddResource(&mcp.Resource{Name: "r", URI: fmt.Sprintf("test://resource/%d", i)}, nil)
		server.AddResourceTemplate(&mcp.ResourceTemplate{Name: "t", URITemplate: fmt.Sprintf("test://template%d/{id}", i)}, nil)
	}
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(srv.Close)
	r, _ := newTestRegistryWithCache(t)
	t.Cleanup(func() { _ = r.Close() })
	require.NoError(t, r.Connect(context.Background(), config.MCPConfig{Name: "paged", Type: "http", URL: srv.URL}))

	assert.ElementsMatch(t, []string{"tool_0", "tool_1", "tool_2", "tool_3", "tool_4"}, toolNames(r, "paged"))
	all := r.GetMetadata(context.Background())
	require.Len(t, all, 1)
	assert.Empty(t, all[0].Error)
	assert.Len(t, all[0].Tools, 5)
	assert.Len(t, all[0].Prompts, 5)
	assert.Len(t, all[0].Resources, 5)
	assert.Len(t, all[0].ResourceTemplates, 5)
}

func TestPromptInfos_SkipsANullArgument(t *testing.T) {
	infos := promptInfos([]*mcp.Prompt{{Name: "p", Arguments: []*mcp.PromptArgument{nil, {Name: "a"}}}})
	require.Len(t, infos, 1)
	assert.Equal(t, []ArgumentInfo{{Name: "a"}}, infos[0].Arguments)
}

func TestEveryPage(t *testing.T) {
	read := func(next map[string]string) (cursors []string) {
		all, err := everyPage(func(cursor string) ([]*string, string, error) {
			if len(cursors) == 10 {
				t.Fatal("it goes round for good")
			}
			cursors = append(cursors, cursor)
			return []*string{&cursor, nil}, next[cursor], nil
		})
		require.NoError(t, err)
		require.Len(t, all, len(cursors))
		for i, item := range all {
			assert.Equal(t, cursors[i], *item)
		}
		return cursors
	}
	assert.Equal(t, []string{""}, read(nil))
	assert.Equal(t, []string{"", "a", "b"}, read(map[string]string{"": "a", "a": "b"}))
	assert.Equal(t, []string{"", "a", "b"}, read(map[string]string{"": "a", "a": "b", "b": "a"}), "back to a page it had")

	all, err := everyPage(func(cursor string) ([]*string, string, error) {
		if cursor == "" {
			return []*string{&cursor}, "a", nil
		}
		return nil, "", assert.AnError
	})
	assert.ErrorIs(t, err, assert.AnError)
	assert.Nil(t, all, "part of a list does not pass for all of it")
}
