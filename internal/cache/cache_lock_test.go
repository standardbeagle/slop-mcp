package cache

import (
	"path/filepath"
	"testing"

	"github.com/standardbeagle/slop-mcp/internal/filelock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Two processes that start together each cache what they connected. A second
// store stands in for the second process, which acts as early as it can: after
// the first has loaded the file and before it saves it.
func TestSetEntry_KeepsEntryOfOtherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.json")
	first, second := NewStoreWithPath(path), NewStoreWithPath(path)
	saveSecond := func() { require.NoError(t, second.SetEntry("second", &CacheEntry{})) }

	wait := false
	require.NoError(t, first.update(func(cf *CacheFile) {
		unlock, err := filelock.TryLock(path)
		if err == nil {
			require.NoError(t, unlock())
			saveSecond()
		} else {
			require.ErrorIs(t, err, filelock.ErrLocked)
			wait = true
		}
		cf.Entries["first"] = &CacheEntry{}
	}))
	if wait {
		saveSecond()
	}

	cf, err := first.Load()
	require.NoError(t, err)
	assert.Contains(t, cf.Entries, "first")
	assert.Contains(t, cf.Entries, "second")
}
