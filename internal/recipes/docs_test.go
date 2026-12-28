package recipes

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/standardbeagle/slop/pkg/slop"
	"github.com/stretchr/testify/require"
)

type docBlock struct {
	line int
	code string
}

func extractSLOPBlocks(src string) []docBlock {
	var blocks []docBlock
	var buf strings.Builder
	inFence := false
	isSLOP := false
	startLine := 0

	for i, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inFence {
				inFence = true
				startLine = i + 1
				lang := ""
				if fields := strings.Fields(strings.TrimPrefix(trimmed, "```")); len(fields) > 0 {
					lang = fields[0]
				}
				isSLOP = lang == "python" || lang == "slop"
				buf.Reset()
			} else {
				if isSLOP {
					blocks = append(blocks, docBlock{line: startLine, code: buf.String()})
				}
				inFence = false
				isSLOP = false
			}
			continue
		}
		if inFence && isSLOP {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	return blocks
}

func TestDocs_SLOPBlocksParse(t *testing.T) {
	const root = "../../docs/docs"
	rt := slop.NewRuntime()
	defer rt.Close()

	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, block := range extractSLOPBlocks(string(data)) {
			checked++
			name := fmt.Sprintf("%s:%d", filepath.ToSlash(rel), block.line)
			t.Run(name, func(t *testing.T) {
				_, err := rt.Parse(block.code)
				require.NoError(t, err, "SLOP parse failed for %s:\n%s", name, block.code)
			})
		}
		return nil
	})
	require.NoError(t, err)
	require.Positive(t, checked, "expected at least one SLOP code block in docs/docs")
}
