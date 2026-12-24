//go:build unix

package cli

import (
	"bufio"
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func fifo(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func within(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("%s did not happen", what)
	}
}

// The tool's shell starts a child that keeps the output open, and the call ends
// while the child runs. The call must return and the child must be gone. The
// child holds the fifo open, so end of file there is its death.
func TestExecute_CancelEndsTheToolsChildren(t *testing.T) {
	path := fifo(t)
	tool := &ToolConfig{Name: "t", Shell: true, Timeout: 600_000,
		Command: "sh -c 'echo up >&9; exec sleep 600' 9>'" + path + "' & wait"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	returned := make(chan struct{})
	go func() {
		defer close(returned)
		_, _ = NewExecutor(t.TempDir()).Execute(ctx, tool, nil)
	}()

	f, err := os.Open(path) // opens when the child does
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	child := bufio.NewReader(f)
	if _, err := child.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	within(t, "the call's return", returned)

	gone := make(chan struct{})
	go func() { defer close(gone); _, _ = io.Copy(io.Discard, child) }()
	within(t, "the child's end", gone)
}

// A tool may start a background process and exit. That is a success, and the
// call does not wait for the process.
func TestExecute_BackgroundProcessDoesNotHoldTheCall(t *testing.T) {
	old := outputGrace
	outputGrace = 50 * time.Millisecond
	t.Cleanup(func() { outputGrace = old })
	path := fifo(t)
	tool := &ToolConfig{Name: "t", Shell: true, Timeout: 600_000,
		Command: "cat '" + path + "' & echo started"}

	var result *ToolResult
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		result, _ = NewExecutor(t.TempDir()).Execute(context.Background(), tool, nil)
	}()
	within(t, "the call's return", returned)

	if result == nil || result.Stdout != "started" || result.ExitCode != 0 || result.Error != "" {
		t.Errorf("result = %+v, want a success with the tool's output", result)
	}
	// The process is still there: a writer can open the fifo only while cat
	// reads it. Closing it ends cat.
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("the background process was stopped: %v", err)
	}
	_ = f.Close()
}
