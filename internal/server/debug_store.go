package server

import (
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/atomicfile"
	"github.com/standardbeagle/slop-mcp/internal/config"
)

const (
	debugSessionTTL      = 24 * time.Hour
	maxDebugSessions     = 100
	maxDebugSessionBytes = 8 << 20
	maxDebugStoreBytes   = 256 << 20
)

// debugStore keeps stopped scripts as files that only the user can read, for they
// hold the values of the script's variables.
//
// The name of a file is all there is to know about its session:
//
//	<hash of the secret>.<revision>.stopped.json   can be resumed
//	<hash of the secret>.<revision>.running.json   was taken to be resumed
//
// A session moves on by a rename, which only one of several processes can do, so a
// stop is resumed once at most. If the process ends while the script runs, the
// session stays "running": its calls may have had effects, so they are not made again.
type debugStore struct{ dir string }

type debugState string

const (
	debugStopped debugState = "stopped"
	debugRunning debugState = "running"
)

// debugSession is one revision of a session, for someone who has its secret.
type debugSession struct {
	store    *debugStore
	secret   string
	revision int
	state    debugState
}

// newDebugStore returns nil if sessions are switched off or have no place.
func newDebugStore() *debugStore {
	dir := config.UserConfigDirPath()
	if dir == "" {
		return nil
	}
	d := &debugStore{dir: filepath.Join(dir, "debug", "sessions")}
	d.sweep(0) // also when they are off now: old ones must not stay
	if strings.EqualFold(os.Getenv("SLOP_MCP_DEBUG_SESSIONS"), "off") {
		return nil
	}
	return d
}

// create keeps a script that stopped for the first time.
func (d *debugStore) create(data []byte) (debugSession, error) {
	secret := make([]byte, 16)
	if _, err := rand.Read(secret); err != nil {
		return debugSession{}, err
	}
	s := debugSession{d, base64.RawURLEncoding.EncodeToString(secret), 1, debugStopped}
	return s, s.write(data)
}

// open finds the session of a token.
func (d *debugStore) open(token string) (debugSession, error) {
	if d == nil {
		return debugSession{}, errors.New("debug sessions are switched off here")
	}
	cut := strings.LastIndexByte(token, '-')
	if cut < 0 {
		return debugSession{}, errors.New("this is not a debug_token")
	}
	revision, err := strconv.Atoi(token[cut+1:])
	if err != nil {
		return debugSession{}, errors.New("this is not a debug_token")
	}

	d.sweep(0)
	found := debugSession{store: d, secret: token[:cut]}
	files, err := d.files()
	if err != nil {
		return debugSession{}, err
	}
	for _, f := range files {
		hash, rev, state, ok := parseDebugFile(f.Name())
		if ok && hash == found.hash() && rev > found.revision && time.Since(f.ModTime()) < debugSessionTTL {
			found.revision, found.state = rev, state
		}
	}
	switch {
	case found.revision == 0:
		return debugSession{}, fmt.Errorf("there is no such debug session; it ended, or is older than %d hours", int(debugSessionTTL.Hours()))
	case found.revision != revision:
		return debugSession{}, fmt.Errorf("the script has been resumed since; its debug_token is now %s", found.token())
	}
	return found, nil
}

func (s debugSession) token() string { return s.secret + "-" + strconv.Itoa(s.revision) }

func (s debugSession) hash() string {
	sum := sha256.Sum256([]byte(s.secret))
	return hex.EncodeToString(sum[:])
}

func (s debugSession) path() string {
	return filepath.Join(s.store.dir, fmt.Sprintf("%s.%d.%s.json", s.hash(), s.revision, s.state))
}

func parseDebugFile(name string) (hash string, revision int, state debugState, ok bool) {
	parts := strings.Split(name, ".")
	if len(parts) != 4 || parts[3] != "json" {
		return "", 0, "", false
	}
	revision, err := strconv.Atoi(parts[1])
	return parts[0], revision, debugState(parts[2]), err == nil
}

func (s debugSession) read() ([]byte, error) {
	data, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errDebugBusy
	}
	return data, err
}

var errDebugBusy = errors.New("the script is being resumed; if the process that did it has ended, run the script again: calls it made may have had effects")

// move changes the state and fails if another process was faster.
func (s debugSession) move(to debugState) (debugSession, error) {
	moved := s
	moved.state = to
	if s.state == to {
		return s, errDebugBusy
	}
	err := os.Rename(s.path(), moved.path())
	if errors.Is(err, fs.ErrNotExist) {
		return s, errDebugBusy
	}
	return moved, err
}

// next keeps the script of a running session, which has stopped again.
func (s debugSession) next(data []byte) (debugSession, error) {
	n := s
	n.revision, n.state = s.revision+1, debugStopped
	if err := n.write(data); err != nil {
		return n, err
	}
	_ = s.remove() // if it stays, the higher revision counts until both are too old
	return n, nil
}

func (s debugSession) remove() error {
	if err := os.Remove(s.path()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (s debugSession) write(data []byte) error {
	if len(data) > maxDebugSessionBytes {
		return fmt.Errorf("what the script holds and its calls returned takes %d MB, more than the %d MB a session may have", len(data)>>20, maxDebugSessionBytes>>20)
	}
	if err := os.MkdirAll(s.store.dir, 0o700); err != nil {
		return err
	}
	s.store.sweep(len(data))
	return atomicfile.WriteFile(s.path(), data, 0o600)
}

// sweep removes what is too old, and the oldest sessions until one with size bytes
// fits (0: none is to come). What it cannot remove, it tries again next time.
func (d *debugStore) sweep(size int) {
	files, err := d.files()
	if err != nil {
		return
	}
	slices.SortFunc(files, func(a, b fs.FileInfo) int { return cmp.Compare(b.ModTime().UnixNano(), a.ModTime().UnixNano()) })
	total, most := int64(size), maxDebugSessions
	if size > 0 {
		most--
	}
	for i, f := range files { // the newest first
		total += f.Size()
		if i >= most || total > maxDebugStoreBytes || time.Since(f.ModTime()) >= debugSessionTTL {
			_ = os.Remove(filepath.Join(d.dir, f.Name()))
		}
	}
}

func (d *debugStore) files() ([]fs.FileInfo, error) {
	entries, err := os.ReadDir(d.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var files []fs.FileInfo
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() { // else it was removed just now
			files = append(files, info)
		}
	}
	return files, nil
}
