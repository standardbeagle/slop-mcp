package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The error is all a user gets when a config is refused: the MCP client only
// shows that slop-mcp did not start. It has to name the MCP and the change.
func TestParseKDLConfig_ErrorsSayWhatToChange(t *testing.T) {
	tests := []struct {
		name, config string
		want         []string
	}{
		{"devkey", "mcp \"ok\" {\n command \"a\"\n}\nmcp \"figma\" {\n command \"figma-query\"\n devkey \"figma\"\n}\n",
			[]string{`mcp "figma"`, `"devkey"`, "removed", "secret store"}},
		{"devkey on the mcp line", "mcp \"figma\" devkey=\"figma\" {\n command \"a\"\n}\n",
			[]string{`mcp "figma"`, `"devkey"`, "removed"}},
		{"devkey after name", "mcp \"figma\" {\n name \"figma\"\n devkey \"figma\"\n}\n",
			[]string{`mcp "figma"`, `"devkey"`, "removed"}},
		{"name as a property", "mcp name=\"figma\" devkey=\"figma\"\n",
			[]string{`mcp "figma"`, `"devkey"`, "removed"}},
		{"transport", "mcp \"github\" {\n transport \"sse\"\n url \"https://example.com\"\n}\n",
			[]string{`mcp "github"`, `"transport"`, `"type"`}},
		{"unknown", "mcp \"a\" {\n command \"b\"\n timout \"5s\"\n}\n",
			[]string{`mcp "a"`, `"timout"`, "timeout"}},
		{"command with arguments", "mcp \"fs\" {\n command \"npx\" \"-y\" \"pkg\"\n}\n",
			[]string{`mcp "fs"`, "args"}},
		{"import", "import \"claude-code\"\n", []string{"import", "add-from-claude-code"}},
		{"unknown entry", "server \"a\" {\n}\n", []string{`"server"`, "mcp"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseKDLConfig(tt.config, SourceUser)
			require.Error(t, err)
			for _, want := range tt.want {
				assert.ErrorContains(t, err, want)
			}
		})
	}
}

func TestParseKDLConfig_KnownPropertiesAreNotUnknown(t *testing.T) {
	assert.ElementsMatch(t, []string{"type", "command", "args", "env", "url", "headers", "timeout",
		"max_retries", "health_check_interval", "dynamic"}, mcpProperties)
	// Names match without regard to case, so the explanation must agree and leave
	// this error, which is about a value, to the parser.
	_, err := ParseKDLConfig("mcp \"a\" {\n Command \"b\"\n Timeout \"1s\" \"2s\"\n}\n", SourceUser)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "unknown property")
}

// The parser's own error quotes the source, which here can be a key.
func TestParseKDLConfig_SyntaxErrorGivesTheLineNotTheSource(t *testing.T) {
	for name, config := range map[string]string{
		"parser":  "mcp \"a\" {\n env {\n  KEY \"sk-very-secret\" }}}\n}\n",
		"scanner": "mcp \"a\" {\n env {\n  KEY \"sk-very-secret\" ]\n }\n}\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseKDLConfig(config, SourceUser)
			require.ErrorContains(t, err, "near line 3")
			assert.NotContains(t, err.Error(), "sk-very-secret")
		})
	}
	assert.EqualError(t, syntaxError(assert.AnError), "not valid KDL", "an error of another form is not passed on")
}

func TestLoad_ErrorNamesTheFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, ProjectConfigFile)
	require.NoError(t, os.WriteFile(path, []byte("mcp \"figma\" {\n devkey \"figma\"\n}\n"), 0o600))

	_, err := Load(dir)
	require.ErrorContains(t, err, path)
	require.ErrorContains(t, err, `mcp "figma"`)
}
