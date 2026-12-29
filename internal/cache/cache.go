package cache

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/atomicfile"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/filelock"
)

// CacheSchemaVersion is the current cache file schema version.
const CacheSchemaVersion = 1

// CachedToolInfo mirrors registry.ToolInfo for storage without import cycles.
type CachedToolInfo struct {
	Name        string               `json:"name"`
	Description string               `json:"description"`
	MCPName     string               `json:"mcp_name"`
	InputSchema map[string]any       `json:"input_schema,omitempty"`
	Annotations *mcp.ToolAnnotations `json:"annotations,omitempty"`
}

// CacheEntry holds cached tool metadata for a single MCP server.
type CacheEntry struct {
	ConfigHash    string           `json:"config_hash"`    // SHA-256 of identity fields
	CommandStamp  string           `json:"command_stamp"`  // Binary the tools were listed from; see CommandStamp
	ServerName    string           `json:"server_name"`    // From InitializeResult.ServerInfo.Name
	ServerVersion string           `json:"server_version"` // From InitializeResult.ServerInfo.Version
	Tools         []CachedToolInfo `json:"tools"`          // Full tool list with schemas
	EveryPage     bool             `json:"every_page"`     // Older versions kept the first page of the list only
	CachedAt      time.Time        `json:"cached_at"`
}

// CacheFile is the on-disk structure for the tool cache.
type CacheFile struct {
	Version int                    `json:"version"` // Schema version
	Entries map[string]*CacheEntry `json:"entries"` // Keyed by MCP name
}

// Store provides thread-safe access to the disk-based tool metadata cache.
type Store struct {
	path string
	mu   sync.RWMutex
}

// NewStore creates a Store at the default location (~/.config/slop-mcp/cache/tools.json).
func NewStore() *Store {
	return &Store{path: defaultCachePath()}
}

// NewStoreWithPath creates a Store at the given path (for testing).
func NewStoreWithPath(path string) *Store {
	return &Store{path: path}
}

// defaultCachePath returns ~/.config/slop-mcp/cache/tools.json.
func defaultCachePath() string {
	configDir := os.Getenv("XDG_CONFIG_HOME")
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		configDir = filepath.Join(home, ".config")
	}
	return filepath.Join(configDir, "slop-mcp", "cache", "tools.json")
}

// ConfigHash computes a deterministic hash of the identity fields of an MCPConfig.
// Only fields that affect which server we connect to are included:
// Type, Command, Args, URL, Headers, Env.
// Volatile fields (Name, Timeout, MaxRetries, etc.) are excluded.
func ConfigHash(cfg config.MCPConfig) string {
	h := sha256.New()

	// Type
	h.Write([]byte("type:"))
	h.Write([]byte(cfg.Type))
	h.Write([]byte("\n"))

	// Command
	h.Write([]byte("command:"))
	h.Write([]byte(cfg.Command))
	h.Write([]byte("\n"))

	// Args (order-sensitive)
	h.Write([]byte("args:"))
	h.Write([]byte(strings.Join(cfg.Args, "\x00")))
	h.Write([]byte("\n"))

	// URL
	h.Write([]byte("url:"))
	h.Write([]byte(cfg.URL))
	h.Write([]byte("\n"))

	// Headers (sorted keys for determinism)
	h.Write([]byte("headers:"))
	h.Write([]byte(sortedMapString(cfg.Headers)))
	h.Write([]byte("\n"))

	// Env (sorted keys for determinism)
	h.Write([]byte("env:"))
	h.Write([]byte(sortedMapString(cfg.Env)))
	h.Write([]byte("\n"))

	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

// CommandStamp identifies the executable a command-transport MCP runs: its
// resolved path, size and modification time. ConfigHash alone cannot tell that a
// server was upgraded in place, so its old tool list would be served until
// something happened to connect. Empty for URL transports and for a command that
// does not resolve. A wrapper (npx, uv, a shell script) is stamped as itself:
// what it launches is not visible from here.
func CommandStamp(cfg config.MCPConfig) string {
	if cfg.Command == "" {
		return ""
	}
	path, err := exec.LookPath(cfg.Command)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d", path, info.Size(), info.ModTime().UnixNano())
}

// Matches reports whether the entry still describes the server cfg launches:
// same configuration, same executable. An entry written before stamps existed
// does not match a command that resolves, so it is refreshed once, and so is one
// that may hold only the first page of the tools.
func (e *CacheEntry) Matches(cfg config.MCPConfig) bool {
	return e != nil && e.EveryPage && e.ConfigHash == ConfigHash(cfg) && e.CommandStamp == CommandStamp(cfg)
}

// MaxAge is how long a tool list counts as current without asking the server.
// CommandStamp sees an upgrade in place of a local binary only: a server behind a
// URL, npx, uvx or an interpreter changes without a trace here.
const MaxAge = 24 * time.Hour

// Expired reports whether the list is older than MaxAge at now. One dated in the
// future counts too: after the clock was set back it would stay current for as
// long as the clock had been ahead.
func (e *CacheEntry) Expired(now time.Time) bool {
	age := now.Sub(e.CachedAt)
	return age < 0 || age >= MaxAge
}

// sortedMapString returns a deterministic string representation of a map.
func sortedMapString(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(m[k])
		b.WriteByte('\x00')
	}
	return b.String()
}

// Load reads the cache file from disk.
// Returns an empty CacheFile if the file doesn't exist.
func (s *Store) Load() (*CacheFile, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return s.loadUnlocked()
}

func (s *Store) loadUnlocked() (*CacheFile, error) {
	if s.path == "" {
		return emptyCacheFile(), nil
	}

	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return emptyCacheFile(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read cache file: %w", err)
	}

	var cf CacheFile
	if err := json.Unmarshal(data, &cf); err != nil {
		// Corrupt cache: return empty rather than error
		return emptyCacheFile(), nil
	}

	// Version mismatch: discard
	if cf.Version != CacheSchemaVersion {
		return emptyCacheFile(), nil
	}

	if cf.Entries == nil {
		cf.Entries = make(map[string]*CacheEntry)
	}

	return &cf, nil
}

// Save atomically writes the cache file to disk (temp file + rename).
func (s *Store) Save(cf *CacheFile) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.saveUnlocked(cf)
}

func (s *Store) saveUnlocked(cf *CacheFile) error {
	if s.path == "" {
		return fmt.Errorf("cache path not configured")
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create cache dir: %w", err)
	}

	data, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal cache: %w", err)
	}

	// Atomic write (unique temp file + rename)
	if err := atomicfile.WriteFile(s.path, data, 0644); err != nil {
		return fmt.Errorf("write cache file: %w", err)
	}

	return nil
}

// GetEntry loads the cache and returns the entry for the given MCP name.
// Returns nil if not found.
func (s *Store) GetEntry(name string) (*CacheEntry, error) {
	cf, err := s.Load()
	if err != nil {
		return nil, err
	}
	return cf.Entries[name], nil
}

// SetEntry loads the cache, sets the entry, and saves.
func (s *Store) SetEntry(name string, entry *CacheEntry) error {
	return s.update(func(cf *CacheFile) { cf.Entries[name] = entry })
}

// update applies change to the cache file. Every slop-mcp on the machine shares
// that file and each agent session runs one, so the file lock is held from the
// load to the save: without it two processes that start together each write
// back their own copy and drop the other's entries.
func (s *Store) update(change func(*CacheFile)) error {
	if s.path == "" {
		return fmt.Errorf("cache path not configured")
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0755); err != nil {
		return fmt.Errorf("create cache dir: %w", err)
	}
	unlock, err := filelock.Lock(s.path)
	if err != nil {
		return err
	}
	defer func() { _ = unlock() }()

	s.mu.Lock()
	defer s.mu.Unlock()

	cf, err := s.loadUnlocked()
	if err != nil {
		return err
	}
	change(cf)
	return s.saveUnlocked(cf)
}

// IsValid checks if a cached entry exists and still describes the configured server.
func (s *Store) IsValid(name string, cfg config.MCPConfig) bool {
	entry, err := s.GetEntry(name)
	return err == nil && entry.Matches(cfg)
}

func emptyCacheFile() *CacheFile {
	return &CacheFile{
		Version: CacheSchemaVersion,
		Entries: make(map[string]*CacheEntry),
	}
}
