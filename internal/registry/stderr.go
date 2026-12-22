package registry

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// stderrShown is how much of a server's stderr goes into an error message:
// enough for the last lines of a stack trace, little enough for an agent's
// context. stderrKept is larger so that a secret is masked whole before the
// output is cut to size.
const (
	stderrShown = 2048
	stderrKept  = 4 * stderrShown
)

// stderrWaitDelay bounds how long closing a server waits for its stderr after
// the process itself has exited. A process it left behind can hold the pipe
// open for good.
const stderrWaitDelay = 2 * time.Second

// stderrTail is an io.Writer that keeps the end of what a server process wrote
// to stderr. A nil *stderrTail is one that never received anything.
type stderrTail struct {
	mu      sync.Mutex
	buf     []byte
	secrets []string // values never shown, longest first
}

// newStderrTail returns a tail that masks the values of the server's configured
// environment, where its API keys are.
func newStderrTail(env map[string]string) *stderrTail {
	t := &stderrTail{}
	for name, value := range env {
		if len(value) >= minSecretLen(name) {
			t.secrets = append(t.secrets, value)
		}
	}
	sort.Slice(t.secrets, func(i, j int) bool { return len(t.secrets[i]) > len(t.secrets[j]) })
	return t
}

// minSecretLen is the shortest value of an environment variable worth hiding.
// "1", "true" and "debug" are not secrets, and masking them would garble the
// output; a variable named like a secret gets less benefit of the doubt.
func minSecretLen(name string) int {
	name = strings.ToUpper(name)
	for _, word := range []string{"KEY", "TOKEN", "SECRET", "PASS", "PIN", "CREDENTIAL"} {
		if strings.Contains(name, word) {
			return 4
		}
	}
	return 6
}

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - stderrKept; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	return len(p), nil
}

// text returns the last stderrShown bytes of the output with secrets masked,
// from a line's start where it can.
func (t *stderrTail) text() string {
	if t == nil {
		return ""
	}
	t.mu.Lock()
	out := string(t.buf)
	t.mu.Unlock()

	for _, secret := range t.secrets {
		out = strings.ReplaceAll(out, secret, "***")
	}
	out = strings.TrimSpace(out)
	if cut := len(out) - stderrShown; cut > 0 {
		atLineStart := out[cut-1] == '\n'
		out = out[cut:]
		if _, rest, ok := strings.Cut(out, "\n"); ok && !atLineStart {
			out = rest
		}
		out = "...\n" + out
	}
	return strings.ToValidUTF8(out, "")
}

// explain adds what the server printed before it failed to err, which on its
// own only says that the pipe closed ("EOF") or that time ran out.
func (t *stderrTail) explain(err error) error {
	text := t.text()
	if err == nil || text == "" {
		return err
	}
	return fmt.Errorf("%w\nThe server's last output on stderr:\n%s", err, text)
}
