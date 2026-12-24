package registry

import (
	"context"
	"fmt"
	"regexp"
	"slices"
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

// stderrWait bounds how long a failed call waits for the last of a crashed
// server's stderr.
const stderrWait = 5 * time.Second

// stderrTail is an io.Writer that keeps the end of what a server process wrote
// to stderr. A nil *stderrTail is one that never received anything.
type stderrTail struct {
	mu      sync.Mutex
	buf     []byte
	cut     bool     // the start of the output is no longer in buf
	secrets []string // values never shown, longest first
}

// newStderrTail returns a tail that masks the secrets the server was given: the
// values of its configured environment, and what looks like a secret in the
// environment it inherits ("NAME=value") and in its arguments.
func newStderrTail(env map[string]string, inherited, args []string) *stderrTail {
	t := &stderrTail{}
	for name, value := range env {
		t.hide(value, minSecretLen(name, value))
		t.hideWithin(name + "=" + value)
	}
	for _, entry := range inherited {
		if name, value, _ := strings.Cut(entry, "="); isSecret(name, value) {
			t.hide(value, minSecretLen(name, value))
		}
		t.hideWithin(entry)
	}
	for i, arg := range args {
		if i > 0 && strings.HasPrefix(args[i-1], "-") && isSecret(args[i-1], arg) {
			t.hide(arg, minSecretLen(args[i-1], arg)) // --api-key VALUE
		}
		t.hideWithin(arg)
	}
	slices.SortFunc(t.secrets, func(a, b string) int { return len(b) - len(a) })
	return t
}

var (
	// assignment finds the name in name=value, "Name: value" and {"name":"value"}.
	// The value is not part of the match: it can hold another assignment, as in
	// --header=Authorization:...
	assignment  = regexp.MustCompile(`([\w-]+)[\\"']*\s*[=:]\s*[\\"']*`)
	authScheme  = regexp.MustCompile(`^(?i:bearer|basic|digest|token|apikey|api-key)\s+`)
	urlPassword = regexp.MustCompile(`://[^\s/:@]*:([^\s/@]+)@`)
	number      = regexp.MustCompile(`^[\d.,_]+$`)
	camelCase   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
)

// hide masks a value of at least minLen bytes, and the credential in one like
// "Bearer abc", which a server may print without the scheme.
func (t *stderrTail) hide(value string, minLen int) {
	if len(value) < minLen {
		return
	}
	t.secrets = append(t.secrets, value)
	if scheme := authScheme.FindString(value); scheme != "" {
		t.hide(value[len(scheme):], minLen)
	}
}

// hideWithin masks the secrets in a longer text, such as an argument, a header
// or a script.
func (t *stderrTail) hideWithin(text string) {
	for _, m := range assignment.FindAllStringSubmatchIndex(text, -1) {
		name, value := text[m[2]:m[3]], text[m[1]:]
		value = value[len(authScheme.FindString(value)):]
		value = upTo(value, " \t\r\n\"'")
		if isSecret(name, value) {
			t.hide(value, minSecretLen(name, value))
			t.hide(upTo(value, `&,;}\`), minSecretLen(name, value)) // in a URL, a list or JSON
		}
	}
	for _, m := range urlPassword.FindAllStringSubmatch(text, -1) {
		t.hide(m[1], 4)
	}
}

// upTo returns the part of s before the first of the chars.
func upTo(s, chars string) string {
	if end := strings.IndexAny(s, chars); end >= 0 {
		return s[:end]
	}
	return s
}

// isSecret reports whether a value is one that must not be shown, going by its
// name. Switches, limits and file names are not: masking "true" or "4096"
// wherever a server prints it would garble the output.
func isSecret(name, value string) bool {
	switch strings.ToLower(value) {
	case "true", "false", "none", "null":
		return false
	}
	return isSecretName(name) && !(number.MatchString(value) && strings.HasSuffix(strings.ToUpper(name), "TOKENS"))
}

func isSecretName(name string) bool {
	words := strings.FieldsFunc(strings.ToUpper(camelCase.ReplaceAllString(name, "${1}_$2")),
		func(r rune) bool { return r == '_' || r == '-' })
	if len(words) == 0 {
		return false
	}
	switch words[len(words)-1] {
	case "FILE", "PATH", "DIR", "SOCK", "URL", "URI", "NAME", "TYPE":
		return false
	case "PWD":
		return len(words) > 1 // PWD itself is the working directory
	}
	return slices.ContainsFunc(words, func(word string) bool {
		word = strings.TrimRight(word, "0123456789") // API_KEY2
		switch word {
		case "PASS", "PASSPHRASE", "PIN", "PAT", "AUTH", "AUTHORIZATION", "COOKIE", "CREDENTIAL", "CREDENTIALS":
			return true
		}
		word = strings.TrimSuffix(word, "S")
		// Also written as one word: APIKEY, accesstoken.
		return slices.ContainsFunc([]string{"KEY", "TOKEN", "SECRET", "PASSWORD", "PASSWD"},
			func(end string) bool { return strings.HasSuffix(word, end) })
	})
}

// minSecretLen is the shortest value of an environment variable worth hiding.
// "1", "true" and "debug" are not secrets, and masking them would garble the
// output; a variable named like a secret gets less benefit of the doubt.
func minSecretLen(name, value string) int {
	if isSecret(name, value) {
		return 4
	}
	return 6
}

func (t *stderrTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - stderrKept; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
		t.cut = true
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
	out, cut := string(t.buf), t.cut
	t.mu.Unlock()

	if cut {
		out = t.dropCutSecret(out)
	}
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

// dropCutSecret removes the end of a secret whose start was dropped from the
// buffer: it no longer matches as a whole.
func (t *stderrTail) dropCutSecret(out string) string {
	longest := 0
	for _, secret := range t.secrets {
		for from := 1; len(secret)-from > longest; from++ {
			if strings.HasPrefix(out, secret[from:]) {
				longest = len(secret) - from
			}
		}
	}
	return out[longest:]
}

// awaitStderr waits for the rest of what a server that died printed: another
// call may be the one closing the session, and closing it again waits for the
// process to be gone. It gives up with ctx or after stderrWait, as closing also
// waits for calls that a server which is not dead after all is still answering.
func (c *mcpConnection) awaitStderr(ctx context.Context) {
	if c.stderr == nil {
		return
	}
	closed := make(chan struct{})
	go func() {
		_ = c.session.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-ctx.Done():
	case <-time.After(stderrWait):
	}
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
