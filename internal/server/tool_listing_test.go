package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/logging"
	"github.com/standardbeagle/slop-mcp/internal/registry"
)

const manual = "Render a page to an image.\n\nActions:\n  start: begins\n  stop: ends"

func listingServer(t *testing.T) *Server {
	t.Helper()
	s := mockServer(nil)
	s.logger = logging.Default()
	s.registry.AddToolsForTesting("studio", []registry.ToolInfo{{
		Name: "capture", Description: manual,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":   map[string]any{"type": "string"},
				"device": map[string]any{"type": "string", "enum": []any{"desktop", "mobile"}},
			},
			"required": []any{"path"},
		},
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}})
	s.registry.MarkCachedForTesting("studio")
	return s
}

func TestSearchTools_HitShowsItsArguments(t *testing.T) {
	s := listingServer(t)
	_, out, err := s.handleSearchTools(context.Background(), nil, SearchToolsInput{Query: "capture"})
	if err != nil || len(out.Tools) != 1 {
		t.Fatalf("got %d tools, err %v", len(out.Tools), err)
	}
	hit := out.Tools[0]
	if want := `(path: string, device?: "desktop"|"mobile")`; hit.Args != want {
		t.Errorf("args = %s, want %s", hit.Args, want)
	}
	if hit.Description != "Render a page to an image." || hit.InputSchema != nil {
		t.Errorf("want one line and no schema, got %q, schema %v", hit.Description, hit.InputSchema)
	}
	if hit.Annotations != nil {
		t.Errorf("a hit wants no annotations, got %+v", hit.Annotations)
	}
	if out.Hint != "" {
		t.Errorf("a search with a hit needs no hint, got %q", out.Hint)
	}
}

func TestGetMetadata_ListIsShortAndOneToolIsWhole(t *testing.T) {
	s := listingServer(t)
	tool := func(input GetMetadataInput) registry.ToolInfo {
		t.Helper()
		_, out, err := s.handleGetMetadata(context.Background(), nil, input)
		if err != nil || len(out.Metadata) != 1 || len(out.Metadata[0].Tools) != 1 {
			t.Fatalf("metadata %+v, err %v", out.Metadata, err)
		}
		return out.Metadata[0].Tools[0]
	}

	listed := tool(GetMetadataInput{MCPName: "studio"})
	if listed.Description != "Render a page to an image." || !strings.HasPrefix(listed.Args, "(path: string") || listed.InputSchema != nil || listed.Annotations != nil {
		t.Errorf("a list wants one line and the arguments, got %+v", listed)
	}
	for _, input := range []GetMetadataInput{{MCPName: "studio", ToolName: "capture"}, {MCPName: "studio", Verbose: true}} {
		if whole := tool(input); whole.Description != manual || whole.InputSchema == nil || whole.Annotations == nil {
			t.Errorf("%+v: want the whole description, the schema and the annotations, got %+v", input, whole)
		}
	}
}

func TestSearchTools_NothingFoundNamesTheMCPs(t *testing.T) {
	s := listingServer(t)
	s.registry.SetConfigured(config.MCPConfig{Name: "helpdesk", Type: "command", Command: "x"})
	_, out, err := s.handleSearchTools(context.Background(), nil, SearchToolsInput{Query: "zzz"})
	if err != nil || out.Total != 0 {
		t.Fatalf("total %d, err %v", out.Total, err)
	}
	for _, want := range []string{"helpdesk (tools not known: not connected", "studio (1 tools)"} {
		if !strings.Contains(out.Hint, want) {
			t.Errorf("hint %q lacks %q", out.Hint, want)
		}
	}
	if strings.Contains(out.Hint, "in a moment") {
		t.Errorf("nothing is connecting, but the hint says to wait: %q", out.Hint)
	}
	data, _ := json.Marshal(out)
	if !strings.Contains(string(data), `"hint"`) {
		t.Errorf("hint is not in the answer: %s", data)
	}
}

func TestFirstLine_CutsAtACharacter(t *testing.T) {
	got := firstLine(strings.Repeat("ü", 300))
	if n := len([]rune(got)); n != maxListedDescription || !strings.HasSuffix(got, "ü…") {
		t.Errorf("got %d characters ending %q", n, got[len(got)-5:])
	}
}

// get_metadata does not know these two, so a list is the only place to read them.
func TestListTools_KeepsWhatGetMetadataCannotGive(t *testing.T) {
	tools := []registry.ToolInfo{
		{MCPName: "cli", Name: "deploy", Description: manual},
		{MCPName: "_custom", Name: "capture_all", Description: manual},
		{MCPName: "studio", Name: "capture", Description: manual},
	}
	listTools(tools)
	for _, tool := range tools[:2] {
		if tool.Description != manual || tool.Args != "()" {
			t.Errorf("%s: want the whole description and the arguments, got %+v", tool.MCPName, tool)
		}
	}
	if tools[2].Description == manual {
		t.Error("the description of an MCP's tool was not shortened")
	}
}
