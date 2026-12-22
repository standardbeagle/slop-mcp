package config

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	kdl "github.com/sblinch/kdl-go"
	"github.com/sblinch/kdl-go/document"
)

// mcpProperties are the properties an mcp block may have, from KDLMCPConfig.
var mcpProperties = func() []string {
	var names []string
	t := reflect.TypeFor[KDLMCPConfig]()
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("kdl"), ","); name != "" {
			names = append(names, name)
		}
	}
	return names
}()

// propertyHints says what to write instead of a property that slop-mcp once had
// or that its documentation once showed.
var propertyHints = map[string]string{
	"devkey": `it was removed; start the server through your secret store's runner instead, ` +
		`e.g. command "beaglectl" with args "secret" "run" "NAME" "--" "<server>" "<its args>"`,
	"transport": `the property is called "type"`,
}

// explainConfigError rewrites the parser's error about data in terms of the
// config: which MCP it is about and what to change. The parser only knows its own
// structs ("no struct field into which to unmarshal node"). An error it cannot
// place is returned as it is.
func explainConfigError(data string, err error) error {
	doc, parseErr := kdl.Parse(strings.NewReader(data))
	if parseErr != nil {
		// A syntax error. The parser gives the position, then quotes the source,
		// which in this file can be a key.
		position, _, _ := strings.Cut(parseErr.Error(), "\n")
		return errors.New(strings.TrimSuffix(position, ":"))
	}
	for _, node := range doc.Nodes {
		name := nodeName(node)
		if name == "import" {
			return fmt.Errorf("import is not a config entry; run `slop-mcp mcp add-from-claude-desktop` or `slop-mcp mcp add-from-claude-code` once instead")
		}
		if name != "mcp" {
			return fmt.Errorf("unknown entry %q: only mcp blocks are allowed here", name)
		}
		mcp := mcpLabel(node)
		// The parser also takes properties on the mcp line: mcp "a" command="b".
		inline := make([]string, 0, node.Properties.Len())
		for property := range node.Properties.Unordered() {
			inline = append(inline, matchName(property))
		}
		sort.Strings(inline)
		for _, property := range inline {
			if err := explainProperty(mcp, property, 1); err != nil {
				return err
			}
		}
		for _, child := range node.Children {
			if err := explainProperty(mcp, nodeName(child), len(child.Arguments)); err != nil {
				return err
			}
		}
	}
	return err
}

func explainProperty(mcp, name string, args int) error {
	if hint, ok := propertyHints[name]; ok {
		return fmt.Errorf("%s: unknown property %q: %s", mcp, name, hint)
	}
	// "name" is not listed as known: it belongs on the mcp line. See mcpLabel.
	if name != "name" && !slices.Contains(mcpProperties, name) {
		return fmt.Errorf("%s: unknown property %q (known: %s)", mcp, name, strings.Join(mcpProperties, ", "))
	}
	if name == "command" && args > 1 {
		return fmt.Errorf(`%s: command takes the program only; put its arguments in args "..." "..."`, mcp)
	}
	return nil
}

func mcpLabel(node *document.Node) string {
	if len(node.Arguments) > 0 {
		return fmt.Sprintf("mcp %q", node.Arguments[0].ValueString())
	}
	// The parser also takes the name as a property or an entry of the block.
	for property, value := range node.Properties.Unordered() {
		if matchName(property) == "name" {
			return fmt.Sprintf("mcp %q", value.ValueString())
		}
	}
	for _, child := range node.Children {
		if nodeName(child) == "name" && len(child.Arguments) > 0 {
			return fmt.Sprintf("mcp %q", child.Arguments[0].ValueString())
		}
	}
	return "mcp block without a name"
}

func nodeName(node *document.Node) string {
	return matchName(node.Name.ValueString())
}

// matchName returns a name as the parser matches it, ignoring case.
func matchName(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
