package registry

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Whoever mirrors the index hears of each change after it can be read.
func TestOnIndexChange(t *testing.T) {
	r := New()
	var seen []int
	r.OnIndexChange(func() { seen = append(seen, len(r.SearchTools("", ""))) })

	r.AddToolsForTesting("a", []ToolInfo{{Name: "one"}, {Name: "two"}})
	r.SetOverrideProvider(nil)
	r.AddToolsForTesting("a", nil)

	assert.Equal(t, []int{2, 2, 0}, seen)
}
