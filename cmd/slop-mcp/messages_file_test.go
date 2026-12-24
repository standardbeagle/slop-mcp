package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func send(t *testing.T, path string, msgs ...string) {
	t.Helper()
	for _, msg := range msgs {
		if err := appendMessage(path, msg); err != nil {
			t.Fatal(err)
		}
	}
}

func wantLines(t *testing.T, who string, r *messageReader, want ...string) {
	t.Helper()
	if got := r.poll(); !slices.Equal(got, want) {
		t.Errorf("%s got %q, want %q", who, got, want)
	}
}

// A second monitor starts in the same project between a message and the first
// monitor's next look at the file.
func TestMonitor_SecondMonitorTakesNothingFromTheFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slop-mcp", "messages")
	send(t, path, "before both")
	first := newMessageReader(path)
	defer first.close()
	send(t, path, "for the first")

	second := newMessageReader(path)
	defer second.close()
	// More than the first had read, so that a file cut short does not look it.
	send(t, path, "for both, and longer than everything before it")

	wantLines(t, "the first", first, "for the first", "for both, and longer than everything before it")
	wantLines(t, "the second", second, "for both, and longer than everything before it")
	wantLines(t, "the first, again", first)
}

func TestMonitor_FileMadeAfterStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages")
	r := newMessageReader(path)
	defer r.close()
	wantLines(t, "a monitor without a file", r)
	send(t, path, "one")
	wantLines(t, "the monitor", r, "one")
}

func TestMonitor_EmptiedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "messages")
	send(t, path, "a long message from before")
	r := newMessageReader(path)
	defer r.close()
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	send(t, path, "after")
	wantLines(t, "the monitor", r, "after")
}

// The file fills up and is replaced between two looks at it.
func TestMonitor_ReplacedFileLosesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a file that is open is not replaced there")
	}
	old := maxMessagesFile
	maxMessagesFile = 10
	t.Cleanup(func() { maxMessagesFile = old })

	path := filepath.Join(t.TempDir(), "messages")
	send(t, path, "x")
	r := newMessageReader(path)
	defer r.close()
	send(t, path, "last of old", "new")

	wantLines(t, "the monitor", r, "last of old", "new")
	fresh := newMessageReader(path)
	defer fresh.close()
	if fresh.offset != int64(len("new\n")) {
		t.Errorf("the file was not replaced: %d bytes", fresh.offset)
	}
}
