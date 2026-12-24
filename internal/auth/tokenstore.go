// Package auth handles OAuth authentication for MCP servers.
// This file contains the token store shared by both the OAuth and stub builds.
package auth

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/atomicfile"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/filelock"
)

// TokenStore manages OAuth tokens for MCP servers.
type TokenStore struct {
	path string
}

// storeMu serializes all token file access. It is package-level (not
// per-instance) because callers construct a fresh TokenStore per operation,
// which would make a per-instance mutex ineffective.
var storeMu sync.Mutex

// MCPToken represents stored OAuth tokens for an MCP server.
type MCPToken struct {
	ServerName    string    `json:"server_name"`
	ServerURL     string    `json:"server_url"`
	ClientID      string    `json:"client_id"`
	ClientSecret  string    `json:"client_secret,omitempty"`
	AccessToken   string    `json:"access_token"`
	RefreshToken  string    `json:"refresh_token,omitempty"`
	TokenType     string    `json:"token_type"`
	IssuedAt      time.Time `json:"issued_at,omitzero"` // zero for a token stored before this was recorded
	ExpiresAt     time.Time `json:"expires_at,omitempty"`
	Scope         string    `json:"scope,omitempty"`
	TokenEndpoint string    `json:"token_endpoint,omitempty"` // For refresh token flow
	Resource      string    `json:"resource,omitempty"`       // What the token is for, when that is not ServerURL
}

// resource returns the resource the token was issued for.
func (t *MCPToken) resource() string {
	if t.Resource != "" {
		return t.Resource
	}
	return t.ServerURL
}

// TokenFile is the structure of the auth token file.
type TokenFile struct {
	Version int                  `json:"version"`
	Tokens  map[string]*MCPToken `json:"tokens"` // keyed by server name
}

// NewTokenStore creates a new token store.
func NewTokenStore() *TokenStore {
	configDir := config.UserConfigDirPath()
	if configDir == "" {
		return &TokenStore{}
	}
	return &TokenStore{
		path: filepath.Join(configDir, "auth.json"),
	}
}

// NewTokenStoreWithPath creates a token store with a custom path.
func NewTokenStoreWithPath(path string) *TokenStore {
	return &TokenStore{path: path}
}

// Path returns the token store file path.
func (s *TokenStore) Path() string {
	return s.path
}

// Lock acquires a cross-process exclusive lock on the token file so a
// read-refresh-save cycle across processes cannot both spend the same rotating
// refresh token (which some authorization servers revoke the whole family for).
// The caller must release the returned Unlocker.
func (s *TokenStore) Lock() (filelock.Unlocker, error) {
	if s.path == "" {
		return nil, fmt.Errorf("token store path not configured")
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return nil, err
	}
	return filelock.Lock(s.path)
}

// Load reads tokens from disk.
func (s *TokenStore) Load() (*TokenFile, error) {
	storeMu.Lock()
	defer storeMu.Unlock()

	return s.loadUnlocked()
}

func (s *TokenStore) loadUnlocked() (*TokenFile, error) {
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return &TokenFile{Version: 1, Tokens: make(map[string]*MCPToken)}, nil
	}
	if err != nil {
		return nil, err
	}

	var tf TokenFile
	if err := json.Unmarshal(data, &tf); err != nil {
		return nil, err
	}
	if tf.Tokens == nil {
		tf.Tokens = make(map[string]*MCPToken)
	}
	return &tf, nil
}

// Save writes tokens to disk atomically (temp file + rename).
func (s *TokenStore) Save(tf *TokenFile) error {
	storeMu.Lock()
	defer storeMu.Unlock()

	return s.saveUnlocked(tf)
}

func (s *TokenStore) saveUnlocked(tf *TokenFile) error {
	// Ensure directory exists
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}

	data, err := json.MarshalIndent(tf, "", "  ")
	if err != nil {
		return err
	}

	// Atomic write with restricted permissions (unique temp file + rename).
	return atomicfile.WriteFile(s.path, data, 0600)
}

// GetToken retrieves a token for an MCP server.
func (s *TokenStore) GetToken(serverName string) (*MCPToken, error) {
	tf, err := s.Load()
	if err != nil {
		return nil, err
	}
	return tf.Tokens[serverName], nil
}

// SetToken stores a token for an MCP server.
func (s *TokenStore) SetToken(token *MCPToken) error {
	return s.update(func(tf *TokenFile) { tf.Tokens[token.ServerName] = token })
}

// SetTokenLocked is SetToken for a caller that already holds Lock. SetToken
// would wait for that lock forever.
func (s *TokenStore) SetTokenLocked(token *MCPToken) error {
	return s.updateLocked(func(tf *TokenFile) { tf.Tokens[token.ServerName] = token })
}

// DeleteToken removes a token for an MCP server.
func (s *TokenStore) DeleteToken(serverName string) error {
	return s.update(func(tf *TokenFile) { delete(tf.Tokens, serverName) })
}

// update applies change to the token file under the cross-process lock, so a
// login or logout neither drops a token another process is saving nor is undone
// by a refresh that is still running there.
//
// Lock order: the file lock, then storeMu. A refresh holds the file lock while
// it reads the store, so taking storeMu first would deadlock with it.
func (s *TokenStore) update(change func(*TokenFile)) error {
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer func() { _ = unlock() }()
	return s.updateLocked(change)
}

func (s *TokenStore) updateLocked(change func(*TokenFile)) error {
	storeMu.Lock()
	defer storeMu.Unlock()

	tf, err := s.loadUnlocked()
	if err != nil {
		return err
	}
	change(tf)
	return s.saveUnlocked(tf)
}

// ListTokens returns all stored tokens.
func (s *TokenStore) ListTokens() ([]*MCPToken, error) {
	tf, err := s.Load()
	if err != nil {
		return nil, err
	}
	tokens := make([]*MCPToken, 0, len(tf.Tokens))
	for _, t := range tf.Tokens {
		tokens = append(tokens, t)
	}
	return tokens, nil
}

// maxExpiryMargin is how long before its end a token is treated as expired, so
// that it is renewed before a request can fail on it.
const maxExpiryMargin = 5 * time.Minute

// expiryMargin is maxExpiryMargin, but no more than a tenth of the token's life.
// A fixed margin makes a token that lives five minutes, the default of some
// identity providers, expired from the start.
func (t *MCPToken) expiryMargin() time.Duration {
	if t.IssuedAt.IsZero() {
		return maxExpiryMargin
	}
	return max(0, min(maxExpiryMargin, t.ExpiresAt.Sub(t.IssuedAt)/10))
}

// IsExpired reports whether a token has expired or is about to.
func (t *MCPToken) IsExpired() bool {
	if t.ExpiresAt.IsZero() {
		return false // No expiry set
	}
	return time.Now().Add(t.expiryMargin()).After(t.ExpiresAt)
}

// OAuthFlow handles the OAuth authorization flow for an MCP server.
type OAuthFlow struct {
	ServerName string
	ServerURL  string
	Store      *TokenStore
}

// AuthResult contains the result of an OAuth flow.
type AuthResult struct {
	Token *MCPToken
}
