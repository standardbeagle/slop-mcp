package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const handWritten = `// My servers. Keep "docs" first; mcp "x" {
/* a block comment
   /* nested */ mcp "not-a-server" { } */

mcp "docs" {   // the team's
    command "npx"   // not yarn
    args "-y" "docs-mcp" \
        "--quote=\"}" r#"C:\docs\"{"#
}

/-mcp "off" {
    command "off"
}

// needs a login
mcp "remote" { url "https://example.com/mcp"; type "sse"; } // slow
mcp "last" command="run" {
    env { "A" "1"; }
}
// the end
`

func editFile(t *testing.T, src string, change func(path string) error) string {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.kdl")
	require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
	require.NoError(t, change(path))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(got)
}

func add(mcp MCPConfig) func(string) error {
	return func(path string) error { return AddMCPConfigToFile(path, mcp) }
}

func remove(name string) func(string) error {
	return func(path string) error { return RemoveMCPFromFile(path, name) }
}

const newBlock = `mcp "new" {
    type "stdio"
    command "n"
}
`

func TestEditConfig_KeepsTheRestOfTheFile(t *testing.T) {
	newMCP := MCPConfig{Name: "new", Command: "n"}
	lastLine := `mcp "last" command="run" {
    env { "A" "1"; }
}
`
	remoteLine := `mcp "remote" { url "https://example.com/mcp"; type "sse"; } // slow
`
	docs := handWritten[strings.Index(handWritten, `mcp "docs"`):strings.Index(handWritten, "/-mcp")]

	for name, tt := range map[string]struct {
		src    string
		change func(string) error
		want   string
	}{
		"add":                     {handWritten, add(newMCP), handWritten + "\n" + newBlock},
		"add one commented out":   {handWritten, add(MCPConfig{Name: "off", Command: "n"}), handWritten + "\n" + strings.Replace(newBlock, "new", "off", 1)},
		"add the same again":      {handWritten, add(MCPConfig{Name: "last", Command: "run", Env: map[string]string{"A": "1"}}), handWritten},
		"add the same as command": {handWritten, add(MCPConfig{Name: "last", Type: "command", Command: "run", Env: map[string]string{"A": "1"}}), handWritten},
		"add to an empty file":    {"", add(newMCP), newBlock},
		"add after no newline":    {`mcp "a" { command "a"; } // why`, add(newMCP), `mcp "a" { command "a"; } // why` + "\n\n" + newBlock},
		"replace": {handWritten, add(MCPConfig{Name: "remote", URL: "https://example.org"}), strings.Replace(handWritten,
			`mcp "remote" { url "https://example.com/mcp"; type "sse"; }`,
			"mcp \"remote\" {\n    type \"http\"\n    url \"https://example.org\"\n}", 1)},
		"remove with its line's comment": {handWritten, remove("remote"), strings.Replace(handWritten, remoteLine, "", 1)},
		"remove the last":                {handWritten, remove("last"), strings.Replace(handWritten, lastLine, "", 1)},
		"remove with a blank line":       {handWritten, remove("docs"), strings.Replace(handWritten, docs, "", 1)},
		"remove the only one":            {newBlock, remove("new"), ""},
		"remove from a shared line":      {`mcp "a" { command "a"; }; mcp "b" { command "b"; }` + "\n", remove("a"), `mcp "b" { command "b"; }` + "\n"},
		"Windows line ends": {"// c\r\nmcp \"a\" {\r\n    command \"a\"\r\n}\r\n", add(newMCP),
			"// c\r\nmcp \"a\" {\r\n    command \"a\"\r\n}\r\n\r\n" + strings.ReplaceAll(newBlock, "\n", "\r\n")},
		"remove with Windows line ends": {"mcp \"a\" {\r\n command \"a\"\r\n}\r\n\r\nmcp \"b\" {\r\n command \"b\"\r\n}\r\n", remove("a"),
			"mcp \"b\" {\r\n command \"b\"\r\n}\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, editFile(t, tt.src, tt.change))
		})
	}
}

// The scanner has to see the end of a server's block where the parser sees it:
// everything else in the file stays, byte for byte.
func TestEditConfig_KeepsWhatStandsAround(t *testing.T) {
	servers := map[string]string{
		"raw string behind =":       `mcp "a" command=r"C:\data\"`,
		"raw string with quotes":    `mcp "a" command=r#"say "hi""#`,
		"raw string in a block":     `mcp "a" { command r"C:\data\"; }`,
		"continued behind comments": "mcp \"a\" \\\n// why\n\n    command=\"x\"",
		"number at its end":         `mcp "a" command="x" max_retries=0`,
		"continued in its line":     `mcp "a" { command "x"; args "x" \ "y"; }`,
	}
	around := map[string]string{
		"nothing":                   "",
		"server":                    "mcp \"c\" { command \"c\"; }\n",
		"notes and commented out":   "// notes, r\" and {\n/-mcp \"b\" { command \"y\"; }\n",
		"old version, line above":   "/-\nmcp \"a\" { command \"old\"; }\n",
		"old version, comment, too": "/- // old\nmcp \"a\" { command \"old\"; }\n",
	}
	for serverName, server := range servers {
		for aboveName, above := range around {
			for belowName, below := range around {
				if above == below && above != "" {
					continue
				}
				t.Run(serverName+"/"+aboveName+"/"+belowName, func(t *testing.T) {
					src := above + server + "\n" + below
					assert.Equal(t, above+below, editFile(t, src, remove("a")))
					assert.Equal(t, above+strings.Replace(newBlock, "new", "a", 1)+below,
						editFile(t, src, add(MCPConfig{Name: "a", Command: "n"})))
				})
			}
		}
	}
}

// An edit that would not read back as intended is not written.
func TestEditConfig_RefusesWhatItCannotPlace(t *testing.T) {
	src := `mcp "a" { command "a"; }`
	before, err := ParseKDLConfig(src, SourceProject)
	require.NoError(t, err)
	before.MCPs["ghost"] = MCPConfig{Name: "ghost", Type: "stdio", Command: "g"}

	_, err = editConfig(src, before, before)
	require.ErrorContains(t, err, "nothing was written")

	// The parser lets a /- at the end of a block count for the next server.
	path := filepath.Join(t.TempDir(), "config.kdl")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	src = "mcp \"x\" { command \"c\"; /- }\nmcp \"a\" { command \"old\"; }\nmcp \"a\" { command \"new\"; }\n"
	require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
	require.ErrorContains(t, RemoveMCPFromFile(path, "a"), "nothing was written")
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, src, string(got))
}

func TestUpdateConfigFile_WritesThroughLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs a privilege on Windows")
	}
	for name, exists := range map[string]bool{"existing file": true, "file not there yet": false} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			root := t.TempDir()
			dotfiles, home := filepath.Join(root, "dotfiles"), filepath.Join(root, "home")
			require.NoError(t, os.Mkdir(dotfiles, 0o755))
			require.NoError(t, os.Mkdir(home, 0o755))
			file, link := filepath.Join(dotfiles, "slop.kdl"), filepath.Join(home, "config.kdl")
			want := newBlock
			if exists {
				require.NoError(t, os.WriteFile(file, []byte("// mine\n"), 0o600))
				want = "// mine\n\n" + newBlock
			}
			// Two links, one behind the other, the second one relative and through a
			// linked directory, whose parent is not the one the text suggests.
			require.NoError(t, os.Mkdir(filepath.Join(dotfiles, "sub"), 0o755))
			require.NoError(t, os.Symlink(filepath.Join(dotfiles, "sub"), filepath.Join(home, "via")))
			between := filepath.Join(home, "between.kdl")
			require.NoError(t, os.Symlink("via/../slop.kdl", between))
			require.NoError(t, os.Symlink(between, link))

			require.NoError(t, AddMCPConfigToFile(link, MCPConfig{Name: "new", Command: "n"}))

			target, err := os.Readlink(link)
			require.NoError(t, err, "the link was replaced")
			assert.Equal(t, between, target)
			got, err := os.ReadFile(file)
			require.NoError(t, err)
			assert.Equal(t, want, string(got))
		})
	}
}

func TestUpdateConfigFile_LinkToADevice(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no /dev/null")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	link := filepath.Join(t.TempDir(), "config.kdl")
	require.NoError(t, os.Symlink(os.DevNull, link))
	require.ErrorContains(t, AddMCPConfigToFile(link, MCPConfig{Name: "new", Command: "n"}), "not a regular file")
}

func TestUpdateConfigFile_LinkInACircle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs a privilege on Windows")
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	link := filepath.Join(t.TempDir(), "config.kdl")
	require.NoError(t, os.Symlink(link, link))
	require.ErrorContains(t, AddMCPConfigToFile(link, MCPConfig{Name: "new", Command: "n"}), "too many levels")
}
