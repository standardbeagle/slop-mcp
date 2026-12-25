package registry

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// everyPage puts a list together that a server gives in pages: page returns the
// items behind a cursor and the next cursor, empty after the last page. A server
// that comes back to a cursor would do so for good, and has given all its pages by
// then, so the list ends there. A null among the items is left out.
func everyPage[T any](page func(cursor string) ([]*T, string, error)) ([]*T, error) {
	var all []*T
	seen := map[string]bool{"": true}
	for cursor := ""; ; {
		items, next, err := page(cursor)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if item != nil {
				all = append(all, item)
			}
		}
		if seen[next] {
			return all, nil
		}
		seen[next] = true
		cursor = next
	}
}

func listTools(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Tool, error) {
	return everyPage(func(cursor string) ([]*mcp.Tool, string, error) {
		result, err := session.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return result.Tools, result.NextCursor, nil
	})
}

func listPrompts(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Prompt, error) {
	return everyPage(func(cursor string) ([]*mcp.Prompt, string, error) {
		result, err := session.ListPrompts(ctx, &mcp.ListPromptsParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return result.Prompts, result.NextCursor, nil
	})
}

func listResources(ctx context.Context, session *mcp.ClientSession) ([]*mcp.Resource, error) {
	return everyPage(func(cursor string) ([]*mcp.Resource, string, error) {
		result, err := session.ListResources(ctx, &mcp.ListResourcesParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return result.Resources, result.NextCursor, nil
	})
}

func listResourceTemplates(ctx context.Context, session *mcp.ClientSession) ([]*mcp.ResourceTemplate, error) {
	return everyPage(func(cursor string) ([]*mcp.ResourceTemplate, string, error) {
		result, err := session.ListResourceTemplates(ctx, &mcp.ListResourceTemplatesParams{Cursor: cursor})
		if err != nil {
			return nil, "", err
		}
		return result.ResourceTemplates, result.NextCursor, nil
	})
}
