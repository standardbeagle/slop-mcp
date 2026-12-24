package main

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/standardbeagle/slop-mcp/internal/filelock"
)

// maxMessagesFile is the size at which the messages file is replaced by an
// empty one. A variable so that tests can lower it.
var maxMessagesFile int64 = 1 << 20

// appendMessage adds a line to a project's messages file. Several monitors can
// read that file, each from its own position, so it is never cut: once it is
// full, a new file takes its place, and a reader finishes the old one first.
func appendMessage(path, msg string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	// Without the lock a sender could write to a file that another has just
	// replaced and that every reader has finished with.
	unlock, err := filelock.Lock(path)
	if err != nil {
		return err
	}
	defer func() { _ = unlock() }()

	if info, err := os.Stat(path); err == nil && info.Size() >= maxMessagesFile {
		// Windows refuses this while a monitor has the file open. The file then
		// grows until a message comes when none has.
		_ = os.Remove(path)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintln(f, msg); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// messageReader reads the messages added to a file after the reader was made.
type messageReader struct {
	path   string
	file   *os.File // nil until the file exists
	offset int64
}

func newMessageReader(path string) *messageReader {
	r := &messageReader{path: path}
	if f, err := os.Open(path); err == nil {
		r.file = f
		// Earlier messages are not for this reader. Another one may still have
		// to read them, so they are skipped, not removed.
		if info, err := f.Stat(); err == nil {
			r.offset = info.Size()
		}
	}
	return r
}

// poll returns the lines added since the last poll.
func (r *messageReader) poll() []string {
	current, err := os.Open(r.path)
	if err != nil {
		return r.read()
	}
	if r.file != nil && sameFile(r.file, current) {
		_ = current.Close()
		return r.read()
	}
	// The file is new, or was replaced: nothing is added to the old one any
	// more, so what is left there comes first.
	lines := r.read()
	r.close()
	r.file, r.offset = current, 0
	return append(lines, r.read()...)
}

// read returns the complete lines after offset and moves offset past them. A
// line still being written is left for the next poll.
func (r *messageReader) read() []string {
	if r.file == nil {
		return nil
	}
	// Someone emptied the file: a user, or a monitor of an older slop-mcp.
	if info, err := r.file.Stat(); err == nil && info.Size() < r.offset {
		r.offset = 0
	}
	data, _ := io.ReadAll(io.NewSectionReader(r.file, r.offset, math.MaxInt64-r.offset))
	data = data[:bytes.LastIndexByte(data, '\n')+1]
	r.offset += int64(len(data))
	var lines []string
	for line := range strings.Lines(string(data)) {
		if line = strings.TrimRight(line, "\r\n"); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func (r *messageReader) close() {
	if r.file != nil {
		_ = r.file.Close()
		r.file = nil
	}
}

func sameFile(a, b *os.File) bool {
	ai, aerr := a.Stat()
	bi, berr := b.Stat()
	return aerr == nil && berr == nil && os.SameFile(ai, bi)
}
