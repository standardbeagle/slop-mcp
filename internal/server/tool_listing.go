package server

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/standardbeagle/slop-mcp/internal/registry"
)

// maxListedDescription bounds a tool's description in a list, in characters. Some
// servers put a whole manual there; get_metadata for the one tool gives it in full.
const maxListedDescription = 200

// listTools turns tools into list entries: the first line of the description, and
// the arguments as a signature instead of the schema, so that execute_tool can
// follow at once. Tools that get_metadata cannot show in full keep their whole
// description. The entries are changed in place, the schema maps are not.
func listTools(tools []registry.ToolInfo) {
	for i := range tools {
		tools[i].Args = registry.Signature(tools[i].InputSchema)
		tools[i].InputSchema = nil
		tools[i].Annotations = nil
		if inMetadata(tools[i].MCPName) {
			tools[i].Description = firstLine(tools[i].Description)
		}
	}
}

// inMetadata reports whether get_metadata covers the tools under this name: it
// asks the MCPs, not the local command-line and custom tools.
func inMetadata(mcpName string) bool {
	return mcpName != "cli" && mcpName != "_custom"
}

func firstLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	line = strings.TrimSpace(line)
	if utf8.RuneCountInString(line) <= maxListedDescription {
		return line
	}
	return string([]rune(line)[:maxListedDescription-1]) + "…"
}

// nothingFoundHint says what a search without a hit could have looked through: the
// MCPs with their tool counts, and the state of those whose tools are not known
// (yet), as "nothing matched" and "not connected" need different next steps.
func (s *Server) nothingFoundHint() string {
	mcps := s.registry.List()
	if len(mcps) == 0 {
		return "No MCP is configured. Add one with manage_mcps, action register."
	}
	sort.Slice(mcps, func(i, j int) bool { return mcps[i].Name < mcps[j].Name })

	parts := make([]string, len(mcps))
	for i, status := range mcps {
		if count, known := s.registry.KnownTools(status.Name); known {
			parts[i] = fmt.Sprintf("%s (%d tools)", status.Name, count)
			continue
		}
		reason := firstLine(status.Error)
		if reason == "" { // connected, but it did not list them
			reason = "listing them failed"
		}
		parts[i] = fmt.Sprintf("%s (tools not known: %s)", status.Name, reason)
	}
	hint := "Nothing matched. MCPs: " + strings.Join(parts, ", ") +
		". Search with other words, or list one MCP with mcp_name and no query."
	if s.registry.Connecting("") {
		hint += " One that is still connecting can be searched in a moment."
	}
	return hint
}
