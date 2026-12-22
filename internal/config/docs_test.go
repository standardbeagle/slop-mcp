package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	kdlBlock = regexp.MustCompile("(?s)```kdl\n(.*?)```")
	// configEntry tells a config from the KDL of CLI tools and skills.
	configEntry = regexp.MustCompile(`(?m)^(mcp|import) "`)
)

// Every config the documentation shows must load: a refused one stops slop-mcp,
// and all its servers with it.
func TestDocumentedConfigsLoad(t *testing.T) {
	root := filepath.Join("..", "..")
	files := []string{
		filepath.Join(root, "README.md"),
		filepath.Join(root, "PYPI_README.md"),
		filepath.Join(root, "npm", "README.md"),
		filepath.Join(root, "AGENTS.md"),
		filepath.Join(root, "docs", "configuration.md"),
	}
	require.NoError(t, filepath.WalkDir(filepath.Join(root, "docs", "docs"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".md") {
			files = append(files, path)
		}
		return err
	}))

	checked := 0
	for _, file := range files {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		text := strings.ReplaceAll(string(data), "\r\n", "\n")
		for _, m := range kdlBlock.FindAllStringSubmatchIndex(text, -1) {
			block := text[m[2]:m[3]]
			// Only configs, and only whole ones: "..." marks an outline.
			if !configEntry.MatchString(block) || strings.Contains(block, "...") {
				continue
			}
			checked++
			_, err := ParseKDLConfig(block, SourceProject)
			assert.NoError(t, err, "%s:%d", file, 1+strings.Count(text[:m[2]], "\n"))
		}
	}
	assert.Greater(t, checked, 15, "the documented configs were not found")
}
