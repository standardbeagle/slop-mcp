package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/cache"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/registry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// directServer makes a server that lists the tools of its MCPs as its own.
func directServer(t *testing.T) *Server {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Chdir(t.TempDir()) // no tools or overrides of this repository
	s, err := NewWithDirectTools(config.NewConfig())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

// openSession connects a client. changed gets a value for each notification that
// the tools changed.
func openSession(t *testing.T, s *Server, changed chan struct{}) *mcp.ClientSession {
	t.Helper()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	_, err := s.mcpServer.Connect(t.Context(), serverSide, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { changed <- struct{}{} },
	})
	session, err := client.Connect(t.Context(), clientSide, nil)
	require.NoError(t, err)
	t.Cleanup(func() { session.Close() })
	return session
}

func listedTools(t *testing.T, session *mcp.ClientSession) map[string]*mcp.Tool {
	t.Helper()
	answer, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	tools := make(map[string]*mcp.Tool)
	for _, tool := range answer.Tools {
		tools[tool.Name] = tool
	}
	return tools
}

func callDirect(t *testing.T, session *mcp.ClientSession, name, args string) (text string, isError bool) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: json.RawMessage(args)})
	require.NoError(t, err)
	require.NotEmpty(t, result.Content)
	return result.Content[0].(*mcp.TextContent).Text, result.IsError
}

var ticketTool = registry.ToolInfo{
	Name:        "ticket_get",
	Description: "Read a ticket.",
	InputSchema: map[string]any{
		"type":       "object",
		"properties": map[string]any{"id": map[string]any{"type": "integer", "description": "its number"}},
		"required":   []any{"id"},
	},
}

func TestDirectTools_AreOffByDefault(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s, err := NewFromConfig(config.NewConfig())
	require.NoError(t, err)
	defer s.Close()
	s.registry.AddToolsForTesting("helpdesk", []registry.ToolInfo{ticketTool})

	tools := listedTools(t, openSession(t, s, make(chan struct{}, 100)))
	assert.Len(t, tools, 10)
	assert.Contains(t, tools, "search_tools")
	assert.NotContains(t, tools, "helpdesk__ticket_get")
}

// A client may call a tool with the hint without asking its user, so a tool that
// can change anything with some arguments must not have it.
func TestOwnTools_OnlyThoseThatChangeNothingAreReadOnly(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	s, err := NewFromConfig(config.NewConfig())
	require.NoError(t, err)
	defer s.Close()

	var readOnly []string
	for name, tool := range listedTools(t, openSession(t, s, make(chan struct{}, 100))) {
		if tool.Annotations != nil && tool.Annotations.ReadOnlyHint {
			readOnly = append(readOnly, name)
		}
	}
	// Not get_metadata: with file_path it writes a file.
	assert.ElementsMatch(t, []string{"search_tools", "slop_reference", "slop_help", "agnt_watch"}, readOnly)
}

func TestDirectTools_ListedWithSchemaInPlaceOfTheSearch(t *testing.T) {
	s := directServer(t)
	s.registry.AddToolsForTesting("helpdesk", []registry.ToolInfo{ticketTool,
		{Name: "ping"}, // no schema: the protocol wants one
		{Name: "loose", InputSchema: map[string]any{"properties": map[string]any{}}},
	})

	tools := listedTools(t, openSession(t, s, make(chan struct{}, 100)))
	for _, name := range []string{"search_tools", "get_metadata", "execute_tool"} {
		assert.NotContains(t, tools, name)
	}
	for _, name := range []string{"run_slop", "manage_mcps", "auth_mcp", "slop_reference", "slop_help", "agnt_watch", "customize_tools", "helpdesk__ping", "helpdesk__loose"} {
		assert.Contains(t, tools, name)
	}
	require.Contains(t, tools, "helpdesk__ticket_get")
	assert.Equal(t, "Read a ticket.", tools["helpdesk__ticket_get"].Description)
	assert.Equal(t, ticketTool.InputSchema, tools["helpdesk__ticket_get"].InputSchema)
}

func TestDirectTools_FollowEachChange(t *testing.T) {
	s := directServer(t)
	changed := make(chan struct{}, 100)
	session := openSession(t, s, changed)
	assert.True(t, session.InitializeResult().Capabilities.Tools.ListChanged)
	wait := func(why string) map[string]*mcp.Tool {
		t.Helper()
		select {
		case <-changed:
		case <-time.After(5 * time.Second):
			t.Fatal("no notification: " + why)
		}
		return listedTools(t, session)
	}

	s.registry.AddToolsForTesting("helpdesk", []registry.ToolInfo{ticketTool, {Name: "ping"}})
	assert.Contains(t, wait("tools came"), "helpdesk__ticket_get")

	s.registry.AddToolsForTesting("helpdesk", []registry.ToolInfo{ticketTool})
	assert.NotContains(t, wait("a tool went"), "helpdesk__ping")

	_, _, err := s.handleCustomizeTools(t.Context(), nil, CustomizeToolsInput{
		Action: "set_override", MCP: "helpdesk", Tool: "ticket_get",
		Description: "Find out about a ticket.", Params: map[string]string{"id": "as in H-17"},
	})
	require.NoError(t, err)
	tool := wait("an override")["helpdesk__ticket_get"]
	assert.Equal(t, "Find out about a ticket.", tool.Description)
	schema, _ := json.Marshal(tool.InputSchema)
	assert.Contains(t, string(schema), "as in H-17")

	// A rebuild that changes nothing must not make every client list again.
	s.registry.AddToolsForTesting("helpdesk", []registry.ToolInfo{ticketTool})
	select {
	case <-changed:
		t.Error("notified without a change")
	case <-time.After(100 * time.Millisecond):
	}
}

func TestDirectTools_CallGoesTheWayOfExecuteTool(t *testing.T) {
	upstream := mcp.NewServer(&mcp.Implementation{Name: "helpdesk", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "ticket_get", InputSchema: ticketTool.InputSchema},
		func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(req.Params.Arguments)}}}, nil
		})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(ts.Close) // after the server below, which holds connections to it
	s := directServer(t)
	// Known from the cache only: the call connects.
	s.registry.SetCached(config.MCPConfig{Name: "helpdesk", Type: "http", URL: ts.URL}, []registry.ToolInfo{ticketTool})
	// Not known yet: it connects in the background after the start.
	s.config.MCPs = map[string]config.MCPConfig{"archive": {Name: "archive", Type: "http", URL: ts.URL}}
	require.NoError(t, s.Start(t.Context()))
	session := openSession(t, s, make(chan struct{}, 100))
	assert.Eventually(t, func() bool { return listedTools(t, session)["archive__ticket_get"] != nil }, 5*time.Second, 10*time.Millisecond)

	text, isError := callDirect(t, session, "helpdesk__ticket_get", `{"id":9007199254740993}`)
	assert.False(t, isError, text)
	assert.JSONEq(t, `{"id":9007199254740993}`, text)
	assert.Contains(t, text, "9007199254740993", "large integers keep their digits")

	text, isError = callDirect(t, session, "helpdesk__ticket_get", `{"ticketId":1}`)
	assert.True(t, isError)
	assert.Contains(t, text, "did you mean 'id'")
}

func TestDirectTools_PassOnTheAnnotations(t *testing.T) {
	no := false
	want := map[string]*mcp.ToolAnnotations{
		"helpdesk__ticket_get":  {Title: "Read a ticket", ReadOnlyHint: true, OpenWorldHint: &no},
		"helpdesk__ticket_edit": {IdempotentHint: true, DestructiveHint: &no},
		"helpdesk__ping":        nil,
	}
	upstream := mcp.NewServer(&mcp.Implementation{Name: "helpdesk", Version: "1"}, nil)
	for name, annotations := range want {
		upstream.AddTool(&mcp.Tool{Name: strings.TrimPrefix(name, "helpdesk__"), InputSchema: ticketTool.InputSchema, Annotations: annotations},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				return &mcp.CallToolResult{}, nil
			})
	}
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(ts.Close)
	check := func(tools map[string]*mcp.Tool) {
		t.Helper()
		for name, annotations := range want {
			require.Contains(t, tools, name)
			assert.Equal(t, annotations, tools[name].Annotations, name)
		}
	}

	first := directServer(t)
	first.config.MCPs = map[string]config.MCPConfig{"helpdesk": {Name: "helpdesk", Type: "http", URL: ts.URL}}
	require.NoError(t, first.Start(t.Context()))
	session := openSession(t, first, make(chan struct{}, 100))
	require.Eventually(t, func() bool {
		entry, err := cache.NewStore().GetEntry("helpdesk")
		return err == nil && entry != nil && listedTools(t, session)["helpdesk__ping"] != nil
	}, 5*time.Second, 10*time.Millisecond)
	check(listedTools(t, session))

	// The next start knows the tools from the cache, without a connection.
	second, err := NewWithDirectTools(first.config)
	require.NoError(t, err)
	t.Cleanup(func() { second.Close() })
	require.NoError(t, second.Start(t.Context()))
	require.Equal(t, registry.StateCached, second.registry.GetState("helpdesk"))
	check(listedTools(t, openSession(t, second, make(chan struct{}, 100))))
}

func TestDirectTools_LocalToolsToo(t *testing.T) {
	s := directServer(t)
	dir := filepath.Join(config.UserConfigDirPath(), "cli")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "say.kdl"),
		[]byte("cli \"say\" {\n    description \"Say it\"\n    command \"echo\"\n}\n"), 0o600))
	require.NoError(t, s.Start(t.Context()))
	_, _, err := s.handleCustomizeTools(t.Context(), nil, CustomizeToolsInput{
		Action: "define_custom", Name: "answer", Description: "The answer", Body: "42",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
	})
	require.NoError(t, err)
	session := openSession(t, s, make(chan struct{}, 100))

	tools := listedTools(t, session)
	names := make([]string, 0, len(tools))
	for name := range tools {
		if strings.Contains(name, "__") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	require.Equal(t, []string{"_custom__answer", "cli__cli_say"}, names)

	text, isError := callDirect(t, session, "_custom__answer", `{}`)
	assert.False(t, isError, text)
	assert.Equal(t, "42", text)
	text, isError = callDirect(t, session, "cli__cli_say", `{}`)
	assert.False(t, isError, text)
}

func TestDirectTools_InstructionsNameNoHiddenTool(t *testing.T) {
	s := directServer(t)
	s.registry.SetConfigured(config.MCPConfig{Name: "helpdesk", Type: "command", Command: "x"})
	s.registry.AddToolsForTesting("helpdesk", []registry.ToolInfo{ticketTool})

	got := openSession(t, s, make(chan struct{}, 100)).InitializeResult().Instructions
	assert.Contains(t, got, "helpdesk (ticket_get)")
	assert.Contains(t, got, "server__tool")
	assert.NotContains(t, got, "search_tools")
	assert.NotContains(t, got, "execute_tool")
}
