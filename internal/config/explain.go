package config

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	kdl "github.com/sblinch/kdl-go"
	"github.com/sblinch/kdl-go/document"
)

// The entries a block may have.
var (
	mcpProperties   = kdlNames[KDLMCPConfig]()
	llmEntries      = kdlNames[KDLLLMConfig]()
	llmPropertiesOf = map[string][]string{
		"provider": kdlNames[KDLLLMProvider](),
		"agent":    kdlNames[KDLLLMAgent](),
	}
)

// kdlNames returns the names in the kdl tags of T.
func kdlNames[T any]() []string {
	var names []string
	t := reflect.TypeFor[T]()
	for i := range t.NumField() {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("kdl"), ","); name != "" {
			names = append(names, name)
		}
	}
	return names
}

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
		return syntaxError(parseErr)
	}
	for _, node := range doc.Nodes {
		name := nodeName(node)
		if name == "import" {
			return fmt.Errorf("import is not a config entry; run `slop-mcp mcp add-from-claude-desktop` or `slop-mcp mcp add-from-claude-code` once instead")
		}
		if name == "llm" {
			if err := explainLLM(node); err != nil {
				return err
			}
			continue
		}
		if name != "mcp" {
			return fmt.Errorf("unknown entry %q: only mcp and llm blocks are allowed here", name)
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

var syntaxErrorLine = regexp.MustCompile(`(?s)^(parse|scan) failed: .*? at line (\d+), column \d+`)

// syntaxError reduces a parser error to its line number. The error also quotes
// the source, and in this file that can be a key.
func syntaxError(err error) error {
	m := syntaxErrorLine.FindStringSubmatch(err.Error())
	if m == nil {
		return errors.New("not valid KDL")
	}
	line, _ := strconv.Atoi(m[2])
	if m[1] == "parse" {
		line++ // the parser counts lines from 0, the scanner from 1
	}
	return fmt.Errorf("not valid KDL: syntax error near line %d", line)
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

func explainLLM(llm *document.Node) error {
	for _, block := range llm.Children {
		name := nodeName(block)
		known, ok := llmPropertiesOf[name]
		if !ok {
			return fmt.Errorf("llm: unknown entry %q (known: %s)", name, strings.Join(llmEntries, ", "))
		}
		label := "llm " + name
		if len(block.Arguments) > 0 {
			label = fmt.Sprintf("%s %q", label, block.Arguments[0].ValueString())
		}
		properties := make([]string, 0, len(block.Children)+block.Properties.Len())
		for _, child := range block.Children {
			properties = append(properties, nodeName(child))
		}
		for property := range block.Properties.Unordered() {
			properties = append(properties, matchName(property))
		}
		sort.Strings(properties)
		for _, property := range properties {
			if property == "api_key" {
				return fmt.Errorf("%s: a key does not belong in this file; name the environment variable that holds it: api_key_env \"...\"", label)
			}
			if property != "name" && !slices.Contains(known, property) {
				return fmt.Errorf("%s: unknown property %q (known: %s)", label, property, strings.Join(known, ", "))
			}
		}
	}
	return nil
}

func mcpLabel(node *document.Node) string {
	// The parser also takes the name as an entry of the block or a property, and
	// lets those win over the usual place.
	for _, child := range slices.Backward(node.Children) {
		if nodeName(child) == "name" && len(child.Arguments) > 0 {
			return fmt.Sprintf("mcp %q", child.Arguments[0].ValueString())
		}
	}
	for property, value := range node.Properties.Unordered() {
		if matchName(property) == "name" {
			return fmt.Sprintf("mcp %q", value.ValueString())
		}
	}
	if len(node.Arguments) > 0 {
		return fmt.Sprintf("mcp %q", node.Arguments[0].ValueString())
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
