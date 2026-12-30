package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/standardbeagle/slop-mcp/internal/auth"
	"github.com/standardbeagle/slop-mcp/internal/cache"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/jsonnum"
	"github.com/standardbeagle/slop-mcp/internal/logging"
)

// OverrideProvider supplies per-tool description overrides and custom tool
// declarations that are injected into the search index at rebuild time.
// Implementations must be safe for concurrent use.
type OverrideProvider interface {
	// OverrideFor returns an overridden description and parameter hints for the
	// named tool on the named MCP. ok=false means no override is registered.
	OverrideFor(mcpName, toolName string) (description string, params map[string]string, sourceHash string, ok bool)
	// CustomTools returns synthetic tool declarations appended to the index
	// under the reserved "_custom" MCP key.
	CustomTools() []CustomToolDecl
}

// CustomToolDecl describes a synthetic tool injected by an OverrideProvider.
type CustomToolDecl struct {
	Name        string
	Description string
	InputSchema map[string]any
}

// DefaultConnectionTimeout is the default timeout for connecting to an MCP server.
const DefaultConnectionTimeout = 30 * time.Second

// ErrorRetryInterval is the minimum time between lazy reconnect attempts for an
// MCP in StateError. Within the window, EnsureConnected fails fast with the
// stored error instead of re-dialing (each dial can block up to the connection
// timeout, so unthrottled retries on every tool call would be a connect storm).
const ErrorRetryInterval = 30 * time.Second

// ClientVersion is the version reported in the MCP client Implementation info
// when connecting to downstream servers. The server package sets this to the
// slop-mcp server version at init; "dev" is the fallback for bare registry use.
var ClientVersion = "dev"

// TimeoutEnvVar is the environment variable name for global timeout configuration.
const TimeoutEnvVar = "SLOP_MCP_TIMEOUT"

// GetConnectionTimeout returns the connection timeout for an MCP.
// Priority: per-MCP config > SLOP_MCP_TIMEOUT env var > default (30s).
func GetConnectionTimeout(cfg config.MCPConfig) time.Duration {
	// 1. Per-MCP config takes highest priority
	if cfg.Timeout != "" {
		if d, err := time.ParseDuration(cfg.Timeout); err == nil && d > 0 {
			return d
		}
	}

	// 2. Environment variable takes second priority
	if envTimeout := os.Getenv(TimeoutEnvVar); envTimeout != "" {
		if d, err := time.ParseDuration(envTimeout); err == nil && d > 0 {
			return d
		}
	}

	// 3. Default timeout
	return DefaultConnectionTimeout
}

// ToolInfo represents a tool with its source MCP.
type ToolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	MCPName     string         `json:"mcp_name"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
	// Annotations are the hints of the MCP on what a call does, unchanged.
	// Lists leave them out, as they do the schema.
	Annotations *mcp.ToolAnnotations `json:"annotations,omitempty"`
	// Args is the schema as a call's argument list, set in lists that leave
	// the schema out (see Signature).
	Args string `json:"args,omitempty"`
	// SourceDescription holds the original upstream description when an
	// override has been applied to Description (set by buildIndex).
	// Empty when Description is the upstream description. Never serialized.
	SourceDescription string `json:"-"`
	// Override metadata (omitted when no override is active)
	Stale         bool           `json:"stale,omitempty"`
	StaleHint     string         `json:"stale_hint,omitempty"`
	OverrideScope string         `json:"override_scope,omitempty"`
	OverrideHash  string         `json:"override_hash,omitempty"`
	StaleSource   map[string]any `json:"stale_source,omitempty"`
}

// UpstreamDescription returns the original server-provided description:
// SourceDescription when an override has been applied, else Description.
func (t ToolInfo) UpstreamDescription() string {
	if t.SourceDescription != "" {
		return t.SourceDescription
	}
	return t.Description
}

// PromptInfo represents a prompt from an MCP.
type PromptInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Arguments   []ArgumentInfo `json:"arguments,omitempty"`
}

// ArgumentInfo represents a prompt argument.
type ArgumentInfo struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// ResourceInfo represents a resource from an MCP.
type ResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mime_type,omitempty"`
}

// ResourceTemplateInfo represents a resource template from an MCP.
type ResourceTemplateInfo struct {
	URITemplate string `json:"uri_template"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	MIMEType    string `json:"mime_type,omitempty"`
}

// MCPMetadata contains all metadata for an MCP server.
type MCPMetadata struct {
	Name              string                 `json:"name"`
	Type              string                 `json:"type"`
	State             MCPState               `json:"state"`
	Source            string                 `json:"source"`
	Tools             []ToolInfo             `json:"tools,omitempty"`
	Prompts           []PromptInfo           `json:"prompts,omitempty"`
	Resources         []ResourceInfo         `json:"resources,omitempty"`
	ResourceTemplates []ResourceTemplateInfo `json:"resource_templates,omitempty"`
	Error             string                 `json:"error,omitempty"`
}

// MCPStatus represents the status of a registered MCP.
type MCPStatus struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Connected bool   `json:"connected"`
	ToolCount int    `json:"tool_count"`
	Source    string `json:"source"`
	Error     string `json:"error,omitempty"`
}

// MCPState represents the connection state of an MCP.
type MCPState string

const (
	StateConfigured   MCPState = "configured"
	StateConnecting   MCPState = "connecting"
	StateConnected    MCPState = "connected"
	StateDisconnected MCPState = "disconnected"
	StateReconnecting MCPState = "reconnecting"
	StateError        MCPState = "error"
	StateNeedsAuth    MCPState = "needs_auth"
	StateCached       MCPState = "cached" // Tools loaded from cache, not yet connected
)

// Reconnection constants for exponential backoff.
const (
	DefaultMaxRetries = 5 // Default max auto-reconnect retries (0 = disabled)
	InitialBackoff    = 1 * time.Second
	MaxBackoff        = 60 * time.Second
	BackoffMultiplier = 2.0
)

// Health check constants.
const (
	DefaultHealthCheckTimeout  = 5 * time.Second // Timeout for individual health check pings
	DefaultHealthCheckInterval = 0               // Default is disabled (0 = no background health checks)
)

// HealthStatus represents the health check status of an MCP.
type HealthStatus string

const (
	HealthStatusUnknown   HealthStatus = "unknown"   // Never checked
	HealthStatusHealthy   HealthStatus = "healthy"   // Last ping succeeded
	HealthStatusUnhealthy HealthStatus = "unhealthy" // Last ping failed
	HealthStatusBusy      HealthStatus = "busy"      // No answer to the last ping while a call was running
)

// MCPFullStatus includes state and error information for all MCPs.
type MCPFullStatus struct {
	Name              string       `json:"name"`
	Type              string       `json:"type"`
	State             MCPState     `json:"state"`
	ToolCount         int          `json:"tool_count,omitempty"`
	Source            string       `json:"source"`
	Error             string       `json:"error,omitempty"`
	ReconnectAttempts int          `json:"reconnect_attempts,omitempty"`
	HealthStatus      HealthStatus `json:"health_status,omitempty"`
	LastHealthCheck   string       `json:"last_health_check,omitempty"`
	HealthError       string       `json:"health_error,omitempty"`
}

// mcpState tracks the state of a configured MCP.
type mcpState struct {
	config            config.MCPConfig
	state             MCPState
	err               error
	toolsIndexed      bool         // True when the last connect successfully listed tools
	reconnectAttempts int          // Number of reconnection attempts since last successful connect
	lastReconnect     time.Time    // Time of last reconnection attempt
	lastFailure       time.Time    // Time of last failed connect (gates lazy retry from StateError)
	triedLogin        string       // In StateNeedsAuth: the access token the server refused, if any
	healthStatus      HealthStatus // Last health check result
	lastHealthCheck   time.Time    // Time of last health check
	healthError       error        // Error from last health check if unhealthy
}

// mcpConnection holds an MCP client session.
type mcpConnection struct {
	session   *mcp.ClientSession
	transport mcp.Transport
	config    config.MCPConfig
	stamp     string        // the executable as it was when the server was started
	stderr    *stderrTail   // nil unless the server is a subprocess
	ended     chan struct{} // closed once the session is over, whoever ended it
	calls     callSet
}

// errSessionEnded is the error of an MCP whose session ended between calls.
var errSessionEnded = errors.New("the server ended the session")

// watch closes ended when the session is over.
func (c *mcpConnection) watch() {
	c.ended = make(chan struct{})
	go func() {
		_ = c.session.Wait()
		close(c.ended)
	}()
}

func (c *mcpConnection) hasEnded() bool {
	select {
	case <-c.ended:
		return true
	default:
		return false
	}
}

// Registry manages multiple MCP connections.
type Registry struct {
	connections       map[string]*mcpConnection
	states            map[string]*mcpState      // tracks all configured MCPs and their states
	tools             map[string][]ToolInfo     // mutable source of truth for tool lists (guarded by mu)
	indexPtr          atomic.Pointer[ToolIndex] // immutable search snapshot, swapped on rebuild
	overrides         OverrideProvider          // optional; injected via SetOverrideProvider
	indexChanged      func()                    // optional; injected via OnIndexChange
	logger            logging.Logger
	mu                sync.RWMutex
	rebuildMu         sync.Mutex
	healthCheckCancel context.CancelFunc        // cancels background health check goroutine
	cache             *cache.Store              // disk cache for tool metadata
	connectMu         map[string]chan struct{}  // per-MCP semaphore serializing lifecycle ops
	staleCache        map[string]bool           // cached tool lists from a since-replaced binary; refreshed by ConnectFromConfig
	closed            bool                      // set by Close; blocks late connection installs
	reconnecting      map[string]bool           // MCPs with an in-flight auto-reconnect goroutine
	metadataTimeout   time.Duration             // defaultMetadataTimeout, shorter in tests
	closeWait         time.Duration             // defaultCloseWait, shorter in tests
	groupGrace        time.Duration             // defaultGroupGrace, shorter or longer in tests
	closing           map[*mcpConnection]string // connections out of use that are still closing, and their MCP
	dials             map[*dial]struct{}        // attempts to connect that are not over
	pingTimeout       time.Duration             // DefaultHealthCheckTimeout, shorter in tests
	headerWait        time.Duration             // defaultHeaderWait, shorter in tests
	toolSettle        time.Duration             // defaultToolSettle, shorter in tests
	backoff           func(int) time.Duration   // calculateBackoff, controlled by tests
	renewals          map[renewalKey]*renewal   // logins being refreshed
	startupPasses     atomic.Int32              // ConnectFromConfig calls in progress
}

// newRegistry initialises a Registry and seeds the atomic index pointer.
func newRegistry(r *Registry) *Registry {
	r.indexPtr.Store(buildIndex(nil, nil))
	r.metadataTimeout = defaultMetadataTimeout
	r.closeWait = defaultCloseWait
	r.groupGrace = defaultGroupGrace
	r.closing = make(map[*mcpConnection]string)
	r.dials = make(map[*dial]struct{})
	r.pingTimeout = DefaultHealthCheckTimeout
	r.headerWait = defaultHeaderWait
	r.toolSettle = defaultToolSettle
	r.backoff = calculateBackoff
	r.renewals = make(map[renewalKey]*renewal)
	return r
}

// New creates a new Registry.
func New() *Registry {
	return newRegistry(&Registry{
		connections: make(map[string]*mcpConnection),
		states:      make(map[string]*mcpState),
		tools:       make(map[string][]ToolInfo),
		logger:      logging.Default(),
		cache:       cache.NewStore(),
		connectMu:   make(map[string]chan struct{}),
	})
}

// NewWithLogger creates a new Registry with a custom logger.
func NewWithLogger(logger logging.Logger) *Registry {
	return newRegistry(&Registry{
		connections: make(map[string]*mcpConnection),
		states:      make(map[string]*mcpState),
		tools:       make(map[string][]ToolInfo),
		logger:      logger,
		cache:       cache.NewStore(),
		connectMu:   make(map[string]chan struct{}),
	})
}

// NewWithCache creates a new Registry with a custom cache store (for testing).
func NewWithCache(logger logging.Logger, cacheStore *cache.Store) *Registry {
	return newRegistry(&Registry{
		connections: make(map[string]*mcpConnection),
		states:      make(map[string]*mcpState),
		tools:       make(map[string][]ToolInfo),
		logger:      logger,
		cache:       cacheStore,
		connectMu:   make(map[string]chan struct{}),
	})
}

// rebuildIndex snapshots the tool map under RLock, releases the lock, builds a
// new immutable ToolIndex (applying any registered OverrideProvider), and
// atomically stores it. Safe to call from any goroutine while mu is NOT held by
// the caller — it acquires RLock internally.
func (r *Registry) rebuildIndex() {
	if changed := r.swapIndex(); changed != nil {
		changed()
	}
}

// swapIndex does the work of rebuildIndex and returns whom to tell, which is done
// without a lock.
func (r *Registry) swapIndex() (changed func()) {
	r.rebuildMu.Lock()
	defer r.rebuildMu.Unlock()

	r.mu.RLock()
	snapshot := make(map[string][]ToolInfo, len(r.tools))
	for k, v := range r.tools {
		cp := make([]ToolInfo, len(v))
		copy(cp, v)
		snapshot[k] = cp
	}
	provider := r.overrides
	changed = r.indexChanged
	r.mu.RUnlock()

	idx := buildIndex(snapshot, provider)
	r.indexPtr.Store(idx)
	return changed
}

// OnIndexChange registers a function to call after each rebuild of the index. It
// can be called from several goroutines at once, and must not block.
func (r *Registry) OnIndexChange(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.indexChanged = f
}

// SetOverrideProvider registers an OverrideProvider and triggers a rebuild.
// Pass nil to clear the provider.
func (r *Registry) SetOverrideProvider(p OverrideProvider) {
	r.mu.Lock()
	r.overrides = p
	r.mu.Unlock()
	r.rebuildIndex()
}

// loadIndex returns the current immutable search index.
// Callers must not cache the returned pointer across mutations.
func (r *Registry) loadIndex() *ToolIndex {
	return r.indexPtr.Load()
}

// SetConfigured registers an MCP as configured but not yet connected.
func (r *Registry) SetConfigured(cfg config.MCPConfig) {
	r.mu.Lock()
	defer r.mu.Unlock()

	// Only set if not already tracked (don't overwrite existing state)
	if _, exists := r.states[cfg.Name]; !exists {
		r.states[cfg.Name] = &mcpState{
			config: cfg,
			state:  StateConfigured,
		}
	}
}

// GetState returns the current state of an MCP.
func (r *Registry) GetState(name string) MCPState {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if state, ok := r.states[name]; ok {
		return state.state
	}
	return ""
}

// SetCached loads tools from a cache entry into the tool index without connecting.
// Sets the MCP state to StateCached and initializes the per-MCP connect mutex.
// No-op if the MCP is already connected: a live connection must never be
// silently demoted to cached (which would leave the session dangling).
func (r *Registry) SetCached(cfg config.MCPConfig, tools []ToolInfo) {
	r.mu.Lock()
	changed := r.setCachedLocked(cfg, tools)
	r.mu.Unlock()
	if changed {
		r.rebuildIndex()
	}
}

// setCachedLocked installs a cached MCP under r.mu and reports whether anything
// changed (false when the MCP is already connected). The caller rebuilds the
// index once after any batch of calls.
func (r *Registry) setCachedLocked(cfg config.MCPConfig, tools []ToolInfo) bool {
	if st, ok := r.states[cfg.Name]; ok && st.state == StateConnected {
		return false
	}
	r.states[cfg.Name] = &mcpState{
		config: cfg,
		state:  StateCached,
	}
	r.tools[cfg.Name] = tools
	if _, ok := r.connectMu[cfg.Name]; !ok {
		r.connectMu[cfg.Name] = make(chan struct{}, 1)
	}
	return true
}

// LoadCache loads cached tool metadata for all non-dynamic MCPs with valid cache entries.
// Returns the number of MCPs loaded from cache.
func (r *Registry) LoadCache(cfg *config.Config) int {
	// Read and parse the cache file exactly once, then validate every MCP in
	// memory and rebuild the index a single time -- instead of two full disk
	// reads per MCP (IsValid + GetEntry) and one index rebuild per MCP.
	cf, err := r.cache.Load()
	if err != nil {
		r.logger.Debug("failed to load tool cache", "error", err)
		return 0
	}

	now := time.Now()
	r.mu.Lock()
	loaded := 0
	changed := false
	for name, mcpCfg := range cfg.MCPs {
		// Skip dynamic MCPs -- they must always connect fresh. So must one with an
		// invalid setting: the attempt puts its error into the server list.
		if mcpCfg.Dynamic || mcpCfg.Validate() != nil {
			continue
		}

		entry := cf.Entries[name]
		if entry == nil || entry.ConfigHash != cache.ConfigHash(mcpCfg) {
			continue
		}

		// Convert cache.CachedToolInfo to registry.ToolInfo
		tools := make([]ToolInfo, len(entry.Tools))
		for i, ct := range entry.Tools {
			tools[i] = ToolInfo{
				Name:        ct.Name,
				Description: ct.Description,
				MCPName:     ct.MCPName,
				InputSchema: ct.InputSchema,
				Annotations: ct.Annotations,
			}
		}

		if r.setCachedLocked(mcpCfg, tools) {
			changed = true
			loaded++
			// The binary was replaced since the list was made, or the list may not be
			// complete, or is old. Serve it meanwhile -- ConnectFromConfig refreshes it in the background.
			if !entry.Matches(mcpCfg) || entry.Expired(now) {
				if r.staleCache == nil {
					r.staleCache = make(map[string]bool)
				}
				r.staleCache[name] = true
			}
			r.logger.Info("loaded MCP from cache",
				"mcp_name", name,
				"tool_count", len(entry.Tools),
				"server_version", entry.ServerVersion)
		}
	}
	r.mu.Unlock()

	if changed {
		r.rebuildIndex()
	}
	return loaded
}

// getConnectMu returns the per-MCP semaphore (capacity-1 channel) that
// serializes connection lifecycle operations for a single MCP name.
func (r *Registry) getConnectMu(name string) chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	sem, ok := r.connectMu[name]
	if !ok {
		sem = make(chan struct{}, 1)
		r.connectMu[name] = sem
	}
	return sem
}

// acquireConnectMu acquires the per-MCP lifecycle semaphore, honoring ctx
// cancellation while waiting (a reconnect backoff loop can hold it for
// minutes; callers must not hang uncancellably behind it). Returns a release
// function on success.
func (r *Registry) acquireConnectMu(ctx context.Context, name string) (func(), error) {
	sem := r.getConnectMu(name)
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for MCP %s connection lifecycle: %w", name, ctx.Err())
	}
}

// ensureSnapshot copies the state fields EnsureConnected needs while holding
// the read lock -- state structs are mutated in place elsewhere (reconnect,
// health checks), so no field reads may happen after RUnlock.
func (r *Registry) ensureSnapshot(mcpName string) (cur MCPState, cfg config.MCPConfig, lastFailure time.Time, lastErr error, exists bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	state, ok := r.states[mcpName]
	if !ok {
		return "", config.MCPConfig{}, time.Time{}, nil, false
	}
	return state.state, state.config, state.lastFailure, state.err, true
}

// EnsureConnected ensures an MCP is connected, performing lazy connection if needed.
// StateCached and StateConfigured MCPs connect on demand. StateConnecting waits
// on the per-MCP connect mutex for the in-flight attempt and re-checks the
// outcome. StateError retries at most once per ErrorRetryInterval; within the
// window it fails fast with the stored error (no connect storm). So does
// StateReconnecting: the next attempt of the background reconnect may be a minute
// away. StateNeedsAuth connects once there is a login to try (see awaitsLogin).
// StateDisconnected is deliberately excluded: it only arises from an
// explicit disconnect, so auto-connecting would resurrect MCPs the user removed.
func (r *Registry) EnsureConnected(ctx context.Context, mcpName string) error {
	cur, _, lastFailure, lastErr, exists := r.ensureSnapshot(mcpName)
	if !exists {
		return fmt.Errorf("MCP not configured: %s", mcpName)
	}
	switch cur {
	case StateConnected:
		return nil
	case StateCached, StateConfigured, StateConnecting:
		// Proceed to the serialized section.
	case StateError, StateReconnecting:
		if !lastFailure.IsZero() && time.Since(lastFailure) < ErrorRetryInterval {
			return fmt.Errorf("MCP %s is in error state (retry in %s): %w",
				mcpName, (ErrorRetryInterval - time.Since(lastFailure)).Round(time.Second), lastErr)
		}
		// Backoff window elapsed: allow one reconnect attempt below.
	case StateNeedsAuth:
		if err := r.awaitsLogin(mcpName); err != nil {
			return err
		}
	default:
		return fmt.Errorf("MCP %s is in state %s, cannot connect", mcpName, cur)
	}

	// Serialize concurrent lazy-connects for this MCP. If a connect is
	// in flight (StateConnecting), this blocks until it finishes or ctx ends.
	release, err := r.acquireConnectMu(ctx, mcpName)
	if err != nil {
		return err
	}
	defer release()

	// Re-check: another goroutine may have finished (or failed) while we waited.
	cur, cfg, lastFailure, lastErr, exists := r.ensureSnapshot(mcpName)
	if !exists {
		return fmt.Errorf("MCP not configured: %s", mcpName)
	}
	switch cur {
	case StateConnected:
		return nil
	case StateCached, StateConfigured:
		// Proceed to connect.
	case StateError, StateReconnecting:
		// A concurrent attempt just failed; don't pile on within the window.
		if !lastFailure.IsZero() && time.Since(lastFailure) < ErrorRetryInterval {
			return fmt.Errorf("MCP %s is in error state (retry in %s): %w",
				mcpName, (ErrorRetryInterval - time.Since(lastFailure)).Round(time.Second), lastErr)
		}
	case StateNeedsAuth:
		// A concurrent attempt may just have been refused with the same login.
		if err := r.awaitsLogin(mcpName); err != nil {
			return err
		}
	default:
		return fmt.Errorf("MCP %s is in state %s, cannot connect", mcpName, cur)
	}

	// Perform the connection (we already hold the per-MCP connect mutex)
	if err := r.connectLocked(ctx, cfg); err != nil {
		return err
	}

	// After connect, update the cache with fresh data
	r.updateCache(mcpName)

	return nil
}

// updateCache saves the current tool index and server info to the disk cache.
// Called after a successful Connect (outside of the main lock).
func (r *Registry) updateCache(mcpName string) {
	r.mu.RLock()
	conn, ok := r.connections[mcpName]
	if !ok {
		r.mu.RUnlock()
		return
	}

	state, exists := r.states[mcpName]
	if !exists {
		r.mu.RUnlock()
		return
	}
	// If the last connect failed to list tools, do not persist: writing an
	// empty tool list under a valid ConfigHash would make every future
	// startup trust a permanently empty cache entry.
	if !state.toolsIndexed {
		r.mu.RUnlock()
		r.logger.Debug("skipping tool cache update, tools not indexed", "mcp_name", mcpName)
		return
	}
	cfg := state.config
	sourceTools, haveTools := r.tools[mcpName]
	if !haveTools {
		r.mu.RUnlock()
		r.logger.Debug("skipping tool cache update, tools missing from registry", "mcp_name", mcpName)
		return
	}
	tools := make([]ToolInfo, len(sourceTools))
	copy(tools, sourceTools)
	r.mu.RUnlock()

	// Extract server info from the session
	var serverName, serverVersion string
	if conn.session != nil {
		if initResult := conn.session.InitializeResult(); initResult != nil && initResult.ServerInfo != nil {
			serverName = initResult.ServerInfo.Name
			serverVersion = initResult.ServerInfo.Version
		}
	}

	// Convert registry.ToolInfo to cache.CachedToolInfo.
	// Persist the upstream description, never an override description:
	// the cache must reflect what the server reported so that stale
	// detection and future index builds hash against the true source.
	cachedTools := make([]cache.CachedToolInfo, len(tools))
	for i, t := range tools {
		cachedTools[i] = cache.CachedToolInfo{
			Name:        t.Name,
			Description: t.UpstreamDescription(),
			MCPName:     t.MCPName,
			InputSchema: t.InputSchema,
			Annotations: t.Annotations,
		}
	}

	entry := &cache.CacheEntry{
		ConfigHash:    cache.ConfigHash(cfg),
		CommandStamp:  conn.stamp,
		ServerName:    serverName,
		ServerVersion: serverVersion,
		Tools:         cachedTools,
		EveryPage:     true,
		CachedAt:      time.Now(),
	}

	if err := r.cache.SetEntry(mcpName, entry); err != nil {
		r.logger.Debug("failed to update tool cache", "mcp_name", mcpName, "error", err)
	}
}

// Status returns the full status of all configured MCPs.
func (r *Registry) Status() []MCPFullStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()

	result := make([]MCPFullStatus, 0, len(r.states))
	for name, state := range r.states {
		status := MCPFullStatus{
			Name:              name,
			Type:              state.config.Type,
			State:             state.state,
			Source:            state.config.Source.String(),
			ReconnectAttempts: state.reconnectAttempts,
		}

		// Add tool count if connected or cached
		if state.state == StateConnected || state.state == StateCached {
			status.ToolCount = r.loadIndex().CountForMCP(name)
		}

		// Add error message if in error state
		if (state.state == StateError || state.state == StateReconnecting || state.state == StateNeedsAuth) && state.err != nil {
			status.Error = state.err.Error()
		}

		// Add health check info
		if state.healthStatus != "" {
			status.HealthStatus = state.healthStatus
		} else {
			status.HealthStatus = HealthStatusUnknown
		}
		if !state.lastHealthCheck.IsZero() {
			status.LastHealthCheck = state.lastHealthCheck.Format(time.RFC3339)
		}
		if state.healthError != nil {
			status.HealthError = state.healthError.Error()
		}

		result = append(result, status)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})
	return result
}

// Connect connects to an MCP server and registers it.
// Connection lifecycle for a given MCP name is serialized via a per-MCP mutex.
//
// An MCP of that name that is connected, or known from the cache, stays as it is
// until the new one has connected and listed its tools. If it does not, nothing
// changes. Calls go on on a connection; they wait if there is none yet.
func (r *Registry) Connect(ctx context.Context, cfg config.MCPConfig) error {
	release, err := r.acquireConnectMu(ctx, cfg.Name)
	if err != nil {
		return err
	}
	defer release()
	switch r.GetState(cfg.Name) {
	case StateConnected, StateCached:
		if err := r.dialLocked(ctx, cfg, true); err != nil {
			return fmt.Errorf("%w\nMCP %s stays as it was; unregister it first to replace it anyway", err, cfg.Name)
		}
		return nil
	}
	return r.connectLocked(ctx, cfg)
}

// afterCancel returns the state to go back to when a connect attempt that began
// in s was given up by its caller. An MCP that was between connections, or
// waited for a login, becomes configured, so that the next call connects it: no
// call connects from those states, and the caller may just have logged in.
func (s mcpState) afterCancel(cfg config.MCPConfig) *mcpState {
	switch s.state {
	case StateCached, StateError:
	case StateReconnecting: // whose loop may have ended meanwhile
		s.state = StateError
	default:
		s.state, s.err = StateConfigured, nil
	}
	s.config = cfg
	return &s
}

// connectLocked performs the actual connection. Callers must hold the per-MCP
// connect mutex. The registry lock is only held for short, panic-safe state
// and map updates; all network I/O (OAuth refresh, transport connect, tool
// listing) happens outside any registry lock.
func (r *Registry) connectLocked(ctx context.Context, cfg config.MCPConfig) error {
	return r.dialLocked(ctx, cfg, false)
}

// dialLocked is connectLocked. With keep, the MCP's state changes only once
// there is a session to replace its own with, and a failure is not recorded.
func (r *Registry) dialLocked(ctx context.Context, cfg config.MCPConfig, keep bool) error {
	// Track state: set to connecting (short critical section). Preserve the
	// reconnect attempt counter across the state replacement -- it counts
	// attempts since the last successful connect and is reset on success.
	r.mu.Lock()
	ctx, attempt, err := r.beginDial(ctx, cfg)
	if err != nil {
		r.mu.Unlock()
		return err
	}
	defer r.endDial(attempt)
	prevAttempts := 0
	before := mcpState{state: StateConfigured}
	if s, ok := r.states[cfg.Name]; ok {
		prevAttempts = s.reconnectAttempts
		before = *s
	}
	connecting := &mcpState{
		config:            cfg,
		state:             StateConnecting,
		reconnectAttempts: prevAttempts,
	}
	if !keep {
		r.states[cfg.Name] = connecting
	}
	r.mu.Unlock()

	var creds *credentials // nil unless the server is reached over HTTP
	var refused *refusal   // why it wants a login

	// Helper to set error state
	setError := func(err error, state MCPState) error {
		if keep {
			return err
		}
		// The caller gave up, which says nothing about the server. Recording a
		// failure would refuse every other caller for ErrorRetryInterval. A
		// deadline is different: the server had its time and did not answer.
		if errors.Is(ctx.Err(), context.Canceled) {
			r.mu.Lock()
			r.states[cfg.Name] = before.afterCancel(cfg)
			r.mu.Unlock()
			return err
		}
		tried := ""
		if refused != nil {
			tried = refused.tried
		}
		r.mu.Lock()
		r.states[cfg.Name] = &mcpState{
			config:            cfg,
			state:             state,
			err:               err,
			reconnectAttempts: prevAttempts,
			lastFailure:       time.Now(),
			triedLogin:        tried,
		}
		r.mu.Unlock()
		return err
	}

	if err := cfg.Validate(); err != nil {
		return setError(err, StateError)
	}

	// Taken before the start: the server may be upgraded while this one runs, and
	// its tools must not pass for those of the new version.
	stamp := cache.CommandStamp(cfg)

	// Create MCP client
	var watch toolWatch
	client := mcp.NewClient(&mcp.Implementation{
		Name:    "slop-mcp",
		Version: ClientVersion,
	}, &mcp.ClientOptions{
		ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { watch.notify() },
	})

	// Create transport based on type
	var transport mcp.Transport
	var stderr *stderrTail
	switch cfg.Type {
	case "command", "stdio", "":
		cmd := exec.Command(cfg.Command, cfg.Args...)
		if len(cfg.Env) > 0 {
			// Start with current environment, then add custom vars
			cmd.Env = os.Environ()
			for k, v := range cfg.Env {
				cmd.Env = append(cmd.Env, k+"="+v)
			}
		}
		stderr = newStderrTail(cfg.Env, os.Environ(), cfg.Args)
		cmd.Stderr = stderr
		cmd.WaitDelay = stderrWaitDelay
		leadGroup(cmd)
		transport = &mcp.CommandTransport{
			Command: cmd,
		}

	case "sse":
		creds = r.newCredentials(cfg, http.DefaultTransport)
		sseTransport := &mcp.SSEClientTransport{
			Endpoint: cfg.URL,
		}
		sseTransport.HTTPClient = &http.Client{Transport: creds}
		// The SDK ties the event stream to the context it is dialed with, and
		// connectCtx below ends when this function returns.
		transport = sessionTransport{sseTransport}

	case "http", "streamable":
		creds = r.newCredentials(cfg, &headerTimeout{base: http.DefaultTransport, wait: r.headerWaitFor(cfg)})
		streamTransport := &mcp.StreamableClientTransport{
			Endpoint: cfg.URL,
		}
		streamTransport.HTTPClient = &http.Client{Transport: creds}
		transport = streamTransport

	default:
		err := fmt.Errorf("unknown MCP transport type: %s", cfg.Type)
		return setError(err, StateError)
	}

	// Use a timeout for connection to avoid hanging on slow/unresponsive MCPs
	timeout := GetConnectionTimeout(cfg)
	connectCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Connect
	dialed := &dialedTransport{Transport: transport}
	if command, ok := transport.(*mcp.CommandTransport); ok {
		dialed.Transport = groupTransport{command, r.groupGrace, attempt}
	}
	session, err := client.Connect(connectCtx, dialed, nil)
	if err != nil {
		if dialed.conn != nil {
			attempt.discard(dialed.conn.Close)
		}
		// Only a login leads out of StateNeedsAuth, so only a server that asked
		// for one leads there.
		if refused = creds.wantsLogin(err); refused != nil {
			return setError(refused.explain(cfg, err), refused.state())
		}
		// The SDK closed the session of a failed handshake, so a subprocess has
		// exited and its stderr is complete.
		return setError(stderr.explain(fmt.Errorf("failed to connect to MCP %s: %w", cfg.Name, err)), StateError)
	}

	// Fetch the tool list before installing the connection (fresh timeout,
	// no registry lock held during the network round-trip)
	indexCtx, indexCancel := context.WithTimeout(ctx, timeout)
	defer indexCancel()
	watch.listing()
	tools, indexErr := fetchTools(indexCtx, cfg.Name, session)
	if indexErr != nil && (ctx.Err() != nil || keep && offersTools(session)) {
		// Nothing lists the tools again once the MCP is connected, so this session
		// is of no use, or of less than the one it would replace. Closing it can
		// hang as the listing did, and every later call to this MCP waits for us.
		attempt.discard(session.Close)
		return setError(fmt.Errorf("failed to connect to MCP %s: %w", cfg.Name, indexErr), StateError)
	}
	if keep {
		// From here on calls wait for the new session: they are checked against
		// its tools.
		r.mu.Lock()
		if !r.closed {
			r.states[cfg.Name] = connecting
		}
		r.mu.Unlock()
	}
	if indexErr != nil {
		r.logger.Warn("failed to index tools", "mcp_name", cfg.Name, "error", indexErr)
	}
	if indexErr == nil || keep { // the tools of a server it replaces are not its own
		// Index them before the session can be seen: a call that finds it
		// connected is checked against this index, and refused on an older one.
		r.mu.Lock()
		if !r.closed {
			r.tools[cfg.Name] = tools
		}
		r.mu.Unlock()
		r.rebuildIndex()
	}

	// Install connection, state, and tools atomically (short critical
	// section). Capture any prior connection so its session can be closed
	// outside the lock instead of leaking.
	r.mu.Lock()
	// If the registry was closed while this dial was in flight, do not install
	// the fresh session (Close already swept the map) -- close it here instead
	// of leaking a live subprocess/socket past shutdown.
	if r.closed {
		r.mu.Unlock()
		if cerr := session.Close(); cerr != nil {
			r.logger.Debug("closing session after registry shutdown", "mcp_name", cfg.Name, "error", cerr)
		}
		return errRegistryClosed
	}
	old := r.connections[cfg.Name]
	if old != nil {
		r.retire(cfg.Name, old)
	}
	conn := &mcpConnection{
		session:   session,
		transport: transport,
		config:    cfg,
		stamp:     stamp,
		stderr:    stderr,
	}
	conn.watch()
	r.connections[cfg.Name] = conn
	r.states[cfg.Name] = &mcpState{
		config:       cfg,
		state:        StateConnected,
		toolsIndexed: indexErr == nil,
	}
	r.mu.Unlock()
	watch.installed(r.toolSettle, func() { r.refreshTools(cfg.Name, conn) })

	if old != nil {
		r.closeAll(cfg.Name, []*mcpConnection{old})
	}

	toolCount := r.loadIndex().CountForMCP(cfg.Name)
	r.logger.Info("connected to MCP", "mcp_name", cfg.Name, "type", cfg.Type, "tool_count", toolCount)

	return nil
}

// Disconnect disconnects an MCP server. The context bounds the wait for the
// per-MCP lifecycle semaphore, which an in-flight dial (or backoff loop) can
// hold; callers must not hang uncancellably behind it.
func (r *Registry) Disconnect(ctx context.Context, name string) error {
	release, err := r.acquireConnectMu(ctx, name)
	if err != nil {
		return err
	}
	defer release()

	return r.disconnectLocked(name, StateDisconnected, true)
}

// disconnectLocked disconnects an MCP server and leaves it in the given state.
// Callers must either hold the per-MCP connect mutex or be the public Disconnect
// wrapper above. asked: someone wants it gone, so calls on connections that failed
// before end as well.
func (r *Registry) disconnectLocked(name string, next MCPState, asked bool) error {
	r.mu.Lock()

	var closing []*mcpConnection
	if asked {
		closing = r.closingConnections(name)
	}
	conn, ok := r.connections[name]
	if !ok {
		r.mu.Unlock()
		r.closeAll(name, closing)
		return fmt.Errorf("MCP not found: %s", name)
	}
	closing = append(closing, conn)

	// Update state (preserve config for potential reconnect, and the attempt
	// counter so reconnect loops keep an accurate count)
	if state, exists := r.states[name]; exists {
		r.states[name] = &mcpState{
			config:            state.config,
			state:             next,
			reconnectAttempts: state.reconnectAttempts,
		}
	}

	r.retire(name, conn)
	delete(r.tools, name)

	r.mu.Unlock()

	// Close the session outside the registry lock. Subprocess teardown can
	// block, and holding the write lock here stalls unrelated registry calls.
	r.closeAll(name, closing)

	r.rebuildIndex()

	return nil
}

// Unregister disconnects an MCP server (if connected) and removes it from the
// registry entirely, unlike Disconnect which keeps the state for reconnection.
func (r *Registry) Unregister(ctx context.Context, name string) error {
	// Acquire the lifecycle semaphore honoring ctx cancellation: an in-flight
	// dial can hold it for up to the connect timeout (or minutes under backoff
	// reconnect), and a raw blocking send would hang unregister uncancellably.
	release, err := r.acquireConnectMu(ctx, name)
	if err != nil {
		return err
	}
	defer release()

	r.mu.Lock()
	if _, ok := r.states[name]; !ok {
		r.mu.Unlock()
		return fmt.Errorf("MCP not found: %s", name)
	}
	closing := r.closingConnections(name)
	if conn := r.connections[name]; conn != nil {
		closing = append(closing, conn)
		r.retire(name, conn)
	}
	delete(r.tools, name)
	delete(r.states, name)
	r.mu.Unlock()

	r.closeAll(name, closing)
	r.rebuildIndex()

	// The per-MCP connectMu entry is intentionally retained: deleting a channel
	// that a concurrent waiter may already be blocked on would split the lock
	// across old and new channels and lose mutual exclusion. One idle channel
	// per distinct MCP name ever seen is negligible.
	return nil
}

// Reconnect disconnects and reconnects an MCP server.
// This is useful after OAuth authentication to establish a connection with new credentials.
// Serialized against other connection lifecycle operations via the per-MCP mutex.
func (r *Registry) Reconnect(ctx context.Context, name string) error {
	release, err := r.acquireConnectMu(ctx, name)
	if err != nil {
		return err
	}
	defer release()
	if err := r.reconnectLocked(ctx, name, true); err != nil {
		return err
	}
	// Persist the freshly fetched tool list. Reconnect is the OAuth path
	// (auth_mcp login), where the post-auth tool list can differ from the
	// stale pre-auth cache; connectLocked alone does not write the cache.
	r.updateCache(name)
	return nil
}

// reconnectLocked disconnects and reconnects an MCP. Callers must hold the
// per-MCP connect mutex.
func (r *Registry) reconnectLocked(ctx context.Context, name string, asked bool) error {
	// Get the config from state (under read lock first)
	r.mu.RLock()
	state, exists := r.states[name]
	var cfg config.MCPConfig
	if exists {
		cfg = state.config
	}
	r.mu.RUnlock()
	if !exists {
		return fmt.Errorf("MCP not configured: %s", name)
	}

	// Disconnect if currently connected (ignore errors - might not be connected).
	// Closing the old session can take a while; a call that comes in meanwhile
	// waits for the new one instead of being refused.
	_ = r.disconnectLocked(name, StateConnecting, asked)

	// Reconnect with the stored config (will pick up new auth token)
	return r.connectLocked(ctx, cfg)
}

// ReconnectWithBackoff attempts to reconnect an MCP with exponential backoff.
// It will try up to maxRetries times (or cfg.MaxRetries if 0 is passed), with increasing delays.
// Returns nil on successful reconnection, or the last error if all retries failed.
// If maxRetries is 0, uses the config's MaxRetries value (defaults to DefaultMaxRetries=5).
// To disable retries entirely, set cfg.MaxRetries to -1.
//
// The connect lock is held for the attempts, not for the delays between them, so
// a call can connect the MCP meanwhile. The loop ends when someone has done
// that, has unregistered the MCP, or when the server wants a login.
func (r *Registry) ReconnectWithBackoff(ctx context.Context, name string, maxRetries int) error {
	maxRetries, done, err := r.beginReconnecting(ctx, name, maxRetries)
	if done || err != nil {
		return err
	}
	for attempt := 1; ; attempt++ {
		select {
		case <-ctx.Done():
			r.stopReconnecting(name, ctx.Err())
			return ctx.Err()
		case <-time.After(r.backoff(attempt)):
		}
		if ctx.Err() != nil { // both were ready
			r.stopReconnecting(name, ctx.Err())
			return ctx.Err()
		}
		if done, err := r.reconnectAttempt(ctx, name, attempt, maxRetries); done {
			return err
		}
	}
}

// beginReconnecting marks an MCP as reconnecting and returns how many attempts
// it gets. done is true if it is connected already.
func (r *Registry) beginReconnecting(ctx context.Context, name string, maxRetries int) (retries int, done bool, err error) {
	release, err := r.acquireConnectMu(ctx, name)
	if err != nil {
		return 0, false, err
	}
	defer release()
	r.mu.Lock()
	defer r.mu.Unlock()

	state, exists := r.states[name]
	if !exists {
		return 0, false, fmt.Errorf("MCP not configured: %s", name)
	}
	switch state.state { // it may have changed while this waited for its turn
	case StateConnected:
		return 0, true, nil
	case StateNeedsAuth, StateDisconnected:
		return 0, false, fmt.Errorf("not reconnecting MCP %s: it is in state %s", name, state.state)
	}

	// maxRetries==0 defers to config; a negative argument (or config value)
	// means auto-reconnect is disabled.
	if maxRetries == 0 {
		maxRetries = state.config.MaxRetries
		if maxRetries == 0 {
			maxRetries = DefaultMaxRetries
		}
	}
	if maxRetries < 0 {
		return 0, false, fmt.Errorf("auto-reconnect disabled for MCP %s", name)
	}
	state.state = StateReconnecting
	return maxRetries, false, nil
}

// reconnectAttempt connects an MCP that still needs it. done is true when there
// is nothing left to try; err is then the outcome of the whole reconnect.
func (r *Registry) reconnectAttempt(ctx context.Context, name string, attempt, maxRetries int) (done bool, err error) {
	release, err := r.acquireConnectMu(ctx, name)
	if err != nil {
		r.stopReconnecting(name, ctx.Err())
		return true, err
	}
	defer release()

	r.mu.Lock()
	state, exists := r.states[name]
	if !exists {
		r.mu.Unlock()
		return true, fmt.Errorf("MCP not configured: %s", name)
	}
	switch state.state {
	case StateReconnecting, StateError: // a call may have tried and failed
	case StateConnected:
		r.mu.Unlock()
		return true, nil
	default:
		defer r.mu.Unlock()
		return true, fmt.Errorf("reconnecting MCP %s ended: it is in state %s", name, state.state)
	}
	state.reconnectAttempts++
	state.lastReconnect = time.Now()
	r.mu.Unlock()

	err = r.reconnectLocked(ctx, name, false)

	r.mu.Lock()
	defer r.mu.Unlock()
	state, exists = r.states[name]
	if !exists {
		return true, err
	}
	if err == nil {
		state.reconnectAttempts = 0
		return true, nil
	}
	// Debug level: transient failures during reconnection, final state stored for queries
	r.logger.Debug("reconnect attempt failed",
		"mcp_name", name,
		"attempt", attempt,
		"max_retries", maxRetries,
		"error", err)
	if state.state != StateError {
		return true, err // it needs a login, which no further attempt brings
	}
	if attempt < maxRetries {
		state.state = StateReconnecting // keeps the error and its time for calls
		return false, nil
	}
	state.err = fmt.Errorf("reconnection failed after %d attempts: %w", maxRetries, err)
	return true, state.err
}

// stopReconnecting leaves an MCP whose reconnect was given up as a failed one:
// the next call, or the next background check, takes it from there.
func (r *Registry) stopReconnecting(name string, cause error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state, exists := r.states[name]
	if !exists || state.state != StateReconnecting {
		return
	}
	state.state = StateError
	if state.err == nil {
		state.err = cause
	}
}

// calculateBackoff returns the backoff duration for a given retry attempt.
// Uses exponential backoff: 1s, 2s, 4s, 8s, ..., up to MaxBackoff (60s).
func calculateBackoff(attempt int) time.Duration {
	backoff := InitialBackoff
	for i := 1; i < attempt; i++ {
		backoff = time.Duration(float64(backoff) * BackoffMultiplier)
		if backoff > MaxBackoff {
			return MaxBackoff
		}
	}
	return backoff
}

// GetReconnectAttempts returns the number of reconnection attempts for an MCP.
func (r *Registry) GetReconnectAttempts(name string) int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if state, ok := r.states[name]; ok {
		return state.reconnectAttempts
	}
	return 0
}

// HealthCheckResult contains the result of a health check for a single MCP.
type HealthCheckResult struct {
	Name         string       `json:"name"`
	Status       HealthStatus `json:"status"`
	ResponseTime string       `json:"response_time,omitempty"`
	Error        string       `json:"error,omitempty"`
	CheckedAt    time.Time    `json:"checked_at"`
}

// HealthCheck performs a health check on the specified MCP or all connected MCPs.
// If name is empty, all connected MCPs are checked concurrently.
// Health checks use the MCP ping method with a 5-second timeout.
// Results are stored in the MCP state and returned.
func (r *Registry) HealthCheck(ctx context.Context, name string) []HealthCheckResult {
	r.mu.RLock()
	var toCheck []string
	if name != "" {
		// Check specific MCP
		if _, ok := r.connections[name]; ok {
			toCheck = []string{name}
		}
	} else {
		// Check all connected MCPs
		for n := range r.connections {
			toCheck = append(toCheck, n)
		}
	}
	r.mu.RUnlock()
	sort.Strings(toCheck)

	if len(toCheck) == 0 {
		return nil
	}

	// Run health checks concurrently
	results := make([]HealthCheckResult, len(toCheck))
	var wg sync.WaitGroup
	wg.Add(len(toCheck))

	for i, mcpName := range toCheck {
		go func(idx int, n string) {
			defer wg.Done()
			results[idx] = r.healthCheckOne(ctx, n)
		}(i, mcpName)
	}

	wg.Wait()
	return results
}

// healthCheckOne performs a health check on a single MCP.
func (r *Registry) healthCheckOne(ctx context.Context, name string) HealthCheckResult {
	checkTime := time.Now()
	result := HealthCheckResult{
		Name:      name,
		CheckedAt: checkTime,
	}

	// Get the connection
	r.mu.RLock()
	conn, ok := r.connections[name]
	r.mu.RUnlock()

	if !ok {
		result.Status = HealthStatusUnhealthy
		result.Error = "MCP not connected"
		r.updateHealthState(name, nil, HealthStatusUnhealthy, checkTime, fmt.Errorf("MCP not connected"))
		return result
	}

	// Create a context with health check timeout
	pingCtx, cancel := context.WithTimeout(ctx, r.pingTimeout)
	defer cancel()

	// Perform ping
	before := conn.calls.activity()
	start := time.Now()
	err := conn.session.Ping(pingCtx, &mcp.PingParams{})
	elapsed := time.Since(start)
	if serverAnswer(err) != nil {
		err = nil // it may not know the method, but it is there
	}

	result.ResponseTime = elapsed.String()

	switch {
	case err != nil && ctx.Err() != nil:
		// The caller gave up, which says nothing about the server.
		result.Status = HealthStatusUnknown
		result.Error = err.Error()
	case err != nil && pingCtx.Err() != nil && conn.calls.busySince(before):
		// Many servers do one thing at a time, and answer a ping after the call
		// they are working on. Closing the session would lose that call's result.
		result.Status = HealthStatusBusy
		result.Error = fmt.Sprintf("no answer within %s while a tool call was running; the connection is kept", r.pingTimeout)
		r.updateHealthState(name, conn, HealthStatusBusy, checkTime, nil)
		r.logger.Debug("health check: server is busy", "mcp_name", name, "response_time", elapsed)
	case err != nil:
		result.Status = HealthStatusUnhealthy
		result.Error = err.Error()
		r.updateHealthState(name, conn, HealthStatusUnhealthy, checkTime, err)
		// A failed ping means the session is unusable: demote to StateError and
		// drop it so the background loop (or the next lazy call) reconnects,
		// instead of leaving a dead session parked in StateConnected forever.
		r.markConnectionFailed(ctx, name, conn, fmt.Errorf("health check ping failed: %w", err))
		// Debug level: health status stored in state for status queries
		r.logger.Debug("health check failed", "mcp_name", name, "error", err, "response_time", elapsed)
	default:
		conn.calls.gotAnswer()
		result.Status = HealthStatusHealthy
		r.updateHealthState(name, conn, HealthStatusHealthy, checkTime, nil)
		r.logger.Debug("health check passed", "mcp_name", name, "response_time", elapsed)
	}

	return result
}

// updateHealthState updates the health check state for an MCP, unless conn, which
// was checked (nil if there was none), has been replaced.
func (r *Registry) updateHealthState(name string, conn *mcpConnection, status HealthStatus, checkedAt time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if state, ok := r.states[name]; ok && r.connections[name] == conn {
		state.healthStatus = status
		state.lastHealthCheck = checkedAt
		state.healthError = err
	}
}

// GetHealthStatus returns the last known health status for an MCP.
func (r *Registry) GetHealthStatus(name string) (HealthStatus, time.Time, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if state, ok := r.states[name]; ok {
		return state.healthStatus, state.lastHealthCheck, state.healthError
	}
	return HealthStatusUnknown, time.Time{}, nil
}

// StartBackgroundHealthCheck starts a background goroutine that periodically runs health checks.
// The interval is parsed from a duration string (e.g., "30s", "1m").
// Pass an empty string or "0" to disable background health checks.
// Calling this method again will stop any existing background health check and start a new one.
func (r *Registry) StartBackgroundHealthCheck(intervalStr string) error {
	// Stop any existing background health check
	r.StopBackgroundHealthCheck()

	if intervalStr == "" || intervalStr == "0" {
		return nil // Disabled
	}

	interval, err := time.ParseDuration(intervalStr)
	if err != nil {
		return fmt.Errorf("invalid health check interval: %w", err)
	}

	if interval <= 0 {
		return nil // Disabled
	}

	// Create a cancellable context for the background goroutine
	ctx, cancel := context.WithCancel(context.Background())
	r.mu.Lock()
	r.healthCheckCancel = cancel
	r.mu.Unlock()

	go r.backgroundHealthCheckLoop(ctx, interval)
	r.logger.Info("started background health check", "interval", interval)
	return nil
}

// StopBackgroundHealthCheck stops any running background health check goroutine.
func (r *Registry) StopBackgroundHealthCheck() {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.healthCheckCancel != nil {
		r.healthCheckCancel()
		r.healthCheckCancel = nil
	}
}

// backgroundHealthCheckLoop runs health checks on all connected MCPs at the specified interval.
func (r *Registry) backgroundHealthCheckLoop(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			r.logger.Debug("background health check stopped")
			return
		case <-ticker.C:
			// Ping only MCPs whose own configured interval has elapsed, so a
			// long-interval MCP is not probed at another MCP's faster cadence,
			// and MCPs with no configured interval are never probed.
			for _, name := range r.dueForHealthCheck() {
				r.healthCheckOne(ctx, name)
			}
			// A failed health check demotes the MCP to StateError; launch
			// exponential-backoff auto-reconnect for those that have it enabled.
			r.autoReconnectErrored(ctx)
		}
	}
}

// dueForHealthCheck returns the connected MCPs whose per-config health-check
// interval has elapsed since their last check. MCPs with no interval configured
// (empty/"0"/unparseable/non-positive) are excluded entirely.
func (r *Registry) dueForHealthCheck() []string {
	now := time.Now()
	r.mu.RLock()
	defer r.mu.RUnlock()

	var due []string
	for name, st := range r.states {
		if st.state != StateConnected {
			continue
		}
		raw := st.config.HealthCheckInterval
		if raw == "" || raw == "0" {
			continue
		}
		ivl, err := time.ParseDuration(raw)
		if err != nil || ivl <= 0 {
			continue
		}
		if st.lastHealthCheck.IsZero() || now.Sub(st.lastHealthCheck) >= ivl {
			due = append(due, name)
		}
	}
	return due
}

// autoReconnectErrored launches background reconnect-with-backoff for every MCP
// currently in StateError that has auto-reconnect enabled (MaxRetries != -1).
// An in-flight guard (r.reconnecting) ensures at most one auto-reconnect
// goroutine per MCP even if ReconnectWithBackoff has not yet flipped the state
// to StateReconnecting (e.g. it is still blocked acquiring the connect
// semaphore), so repeated health ticks cannot pile up goroutines.
func (r *Registry) autoReconnectErrored(ctx context.Context) {
	r.mu.Lock()
	if r.reconnecting == nil {
		r.reconnecting = make(map[string]bool)
	}
	var targets []string
	for name, st := range r.states {
		if st.state == StateError && st.config.MaxRetries != -1 && !r.reconnecting[name] {
			r.reconnecting[name] = true
			targets = append(targets, name)
		}
	}
	r.mu.Unlock()

	for _, name := range targets {
		go func(n string) {
			defer func() {
				r.mu.Lock()
				delete(r.reconnecting, n)
				r.mu.Unlock()
			}()
			if err := r.ReconnectWithBackoff(ctx, n, 0); err != nil {
				r.logger.Debug("auto-reconnect failed", "mcp_name", n, "error", err)
			}
		}(name)
	}
}

// List returns all configured MCPs (including disconnected ones).
func (r *Registry) List() []MCPStatus {
	r.mu.RLock()
	defer r.mu.RUnlock()

	result := make([]MCPStatus, 0, len(r.states))
	for name, state := range r.states {
		status := MCPStatus{
			Name:      name,
			Type:      state.config.Type,
			Connected: state.state == StateConnected,
			Source:    state.config.Source.String(),
		}

		// Add tool count if connected or cached
		if status.Connected || state.state == StateCached {
			status.ToolCount = r.loadIndex().CountForMCP(name)
		}

		// Add error message if in error state
		if state.err != nil {
			status.Error = state.err.Error()
		} else if state.state == StateNeedsAuth {
			status.Error = "authentication required"
		} else if state.state == StateDisconnected {
			status.Error = "disconnected"
		} else if state.state == StateConfigured {
			status.Error = "not connected (configured but never attempted)"
		} else if state.state == StateConnecting {
			status.Error = "connecting..."
		} else if state.state == StateReconnecting {
			status.Error = fmt.Sprintf("reconnecting (attempt %d)", state.reconnectAttempts)
		} else if state.state == StateCached {
			status.Error = "cached (not yet connected)"
		}

		result = append(result, status)
	}

	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})
	return result
}

// HasMCP checks if an MCP is registered (connected, cached, or configured).
func (r *Registry) HasMCP(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if _, ok := r.connections[name]; ok {
		return true
	}
	if state, ok := r.states[name]; ok {
		return state.state == StateCached || state.state == StateConfigured
	}
	return false
}

// SearchTools searches tools by query and/or MCP name.
// Lock-free: reads from the atomic index snapshot.
func (r *Registry) SearchTools(query, mcpName string) []ToolInfo {
	return r.loadIndex().Search(query, mcpName)
}

// defaultMetadataTimeout bounds how long one server may take to answer the list
// requests behind GetMetadata.
const defaultMetadataTimeout = 10 * time.Second

// GetMetadata returns full metadata for the named MCPs, or for all of them when
// no name is given. Only those servers are asked, all at once and each within
// metadataTimeout, so a server that hangs costs that much and no more. One that
// does not answer is reported with its last known tools and the error.
// The registry lock is only held to snapshot states and sessions.
func (r *Registry) GetMetadata(ctx context.Context, names ...string) []MCPMetadata {
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		wanted[name] = true
	}

	r.mu.RLock()
	result := make([]MCPMetadata, 0, len(r.states))
	sessions := make(map[string]*mcp.ClientSession)
	index := r.loadIndex()
	for name, state := range r.states {
		if len(wanted) > 0 && !wanted[name] {
			continue
		}
		metadata := MCPMetadata{
			Name:   name,
			Type:   state.config.Type,
			State:  state.state,
			Source: state.config.Source.String(),
		}

		// Without a session the index has the tools: from the cache, or from the
		// session that was lost.
		lost := state.state == StateError || state.state == StateReconnecting
		if state.state == StateCached || lost {
			metadata.Tools = index.GetAllForMCP(name)
		}

		// Add error message if in error state
		if lost && state.err != nil {
			metadata.Error = state.err.Error()
		}

		if conn, ok := r.connections[name]; ok && state.state == StateConnected && conn.session != nil {
			sessions[name] = conn.session
		}

		result = append(result, metadata)
	}
	r.mu.RUnlock()

	sort.Slice(result, func(i, j int) bool {
		return result[i].Name < result[j].Name
	})

	var wg sync.WaitGroup
	for i := range result {
		session := sessions[result[i].Name]
		if session == nil {
			continue
		}
		wg.Add(1)
		go func(metadata *MCPMetadata) {
			defer wg.Done()
			*metadata = r.fetchMetadata(ctx, *metadata, session, index.GetAllForMCP(metadata.Name))
		}(&result[i])
	}
	wg.Wait()
	return result
}

// metadataFetch is the metadata of one server while its lists come in.
type metadataFetch struct {
	mu       sync.Mutex
	metadata MCPMetadata
}

func (f *metadataFetch) update(change func(*MCPMetadata)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(&f.metadata)
}

// failed records the first list that could not be fetched.
func (f *metadataFetch) failed(what string, err error) {
	f.update(func(m *MCPMetadata) {
		if m.Error == "" {
			m.Error = fmt.Sprintf("listing %s failed: %v", what, err)
		}
	})
}

// fetchMetadata asks a connected server for everything it offers, within
// metadataTimeout, and returns metadata with it filled in. What did not arrive in
// time is reported as its error; known stands in for a tool list that did not.
//
// It returns when the time is up even if the SDK does not: the SDK first tells
// the server that the request is cancelled, and cannot interrupt a write to a
// process that has stopped reading.
func (r *Registry) fetchMetadata(ctx context.Context, metadata MCPMetadata, session *mcp.ClientSession, known []ToolInfo) MCPMetadata {
	ctx, cancel := context.WithTimeout(ctx, r.metadataTimeout)
	defer cancel()

	metadata.Tools = known
	fetch := &metadataFetch{metadata: metadata}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fetch.run(ctx, metadata.Name, session)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		fetch.update(func(m *MCPMetadata) {
			m.Error = fmt.Sprintf("the server did not answer in time, some of this may be missing or out of date: %v", err)
		})
	}

	fetch.mu.Lock()
	defer fetch.mu.Unlock()
	return fetch.metadata
}

// run fetches the lists one after the other. No registry lock is held; a session
// closed meanwhile just makes the requests fail. A server is only asked for what
// it says it has: some never answer a method they do not know, and the time spent
// waiting would be missing for the rest.
func (f *metadataFetch) run(ctx context.Context, name string, session *mcp.ClientSession) {
	var caps mcp.ServerCapabilities
	if initResult := session.InitializeResult(); initResult != nil && initResult.Capabilities != nil {
		caps = *initResult.Capabilities
	}
	if caps.Tools != nil {
		if tools, err := fetchTools(ctx, name, session); err != nil {
			f.failed("tools (showing the last known ones)", err)
		} else {
			f.update(func(m *MCPMetadata) { m.Tools = tools })
		}
	}
	if caps.Prompts != nil {
		if prompts, err := listPrompts(ctx, session); err != nil {
			f.failed("prompts", err)
		} else {
			f.update(func(m *MCPMetadata) { m.Prompts = promptInfos(prompts) })
		}
	}
	if caps.Resources != nil {
		if resources, err := listResources(ctx, session); err != nil {
			f.failed("resources", err)
		} else {
			f.update(func(m *MCPMetadata) { m.Resources = resourceInfos(resources) })
		}
		// A server may have resources and not know the templates method.
		if templates, err := listResourceTemplates(ctx, session); err == nil {
			f.update(func(m *MCPMetadata) { m.ResourceTemplates = templateInfos(templates) })
		} else if rpcErr := (*jsonrpc.Error)(nil); !errors.As(err, &rpcErr) || rpcErr.Code != jsonrpc.CodeMethodNotFound {
			f.failed("resource templates", err)
		}
	}
}

func promptInfos(prompts []*mcp.Prompt) []PromptInfo {
	infos := make([]PromptInfo, 0, len(prompts))
	for _, prompt := range prompts {
		info := PromptInfo{Name: prompt.Name, Description: prompt.Description}
		for _, arg := range prompt.Arguments {
			if arg == nil { // null in the server's answer
				continue
			}
			info.Arguments = append(info.Arguments, ArgumentInfo{
				Name:        arg.Name,
				Description: arg.Description,
				Required:    arg.Required,
			})
		}
		infos = append(infos, info)
	}
	return infos
}

func resourceInfos(resources []*mcp.Resource) []ResourceInfo {
	infos := make([]ResourceInfo, 0, len(resources))
	for _, resource := range resources {
		infos = append(infos, ResourceInfo{
			URI:         resource.URI,
			Name:        resource.Name,
			Description: resource.Description,
			MIMEType:    resource.MIMEType,
		})
	}
	return infos
}

func templateInfos(templates []*mcp.ResourceTemplate) []ResourceTemplateInfo {
	infos := make([]ResourceTemplateInfo, 0, len(templates))
	for _, template := range templates {
		infos = append(infos, ResourceTemplateInfo{
			URITemplate: template.URITemplate,
			Name:        template.Name,
			Description: template.Description,
			MIMEType:    template.MIMEType,
		})
	}
	return infos
}

// ExecuteTool executes a tool on a specific MCP.
func (r *Registry) ExecuteTool(ctx context.Context, mcpName, toolName string, params map[string]any) (any, error) {
	// Normalize nil params to empty map (MCP protocol requires object, not null)
	if params == nil {
		params = make(map[string]any)
	}

	result, err := r.callRaw(ctx, mcpName, toolName, params)
	if err != nil {
		return nil, err
	}

	if result.IsError {
		var errMsg string
		for _, content := range result.Content {
			if text, ok := content.(*mcp.TextContent); ok {
				errMsg += text.Text
			}
		}
		if errMsg == "" {
			errMsg = "tool returned error"
		}

		// Check if this looks like a parameter error and enhance the message
		if isParameterError(errMsg) {
			return nil, r.createParameterError(mcpName, toolName, errMsg, params)
		}

		return nil, fmt.Errorf("tool error: %s", errMsg)
	}

	// Convert result to Go types
	return contentToAny(result), nil
}

// ExecuteToolRaw calls a tool and returns the raw MCP response without conversion.
// Use this when you need to pass through the underlying MCP's response format directly.
func (r *Registry) ExecuteToolRaw(ctx context.Context, mcpName, toolName string, params map[string]any) (*mcp.CallToolResult, error) {
	// Normalize nil params to empty map (MCP protocol requires object, not null)
	if params == nil {
		params = make(map[string]any)
	}
	return r.callRaw(ctx, mcpName, toolName, params)
}

// ExecuteToolRawJSON calls a tool with parameters supplied as verbatim JSON,
// preserving numeric precision. Decoding parameters into map[string]any first
// coerces every JSON number to float64, silently corrupting integers above 2^53
// (lease tokens, snowflake IDs, nanosecond timestamps). A json.RawMessage is
// marshaled byte-for-byte by the SDK, so the target MCP receives exactly what
// the caller sent. An empty/blank/null payload is forwarded as nil so the SDK
// normalizes it to an empty object.
func (r *Registry) ExecuteToolRawJSON(ctx context.Context, mcpName, toolName string, params json.RawMessage) (*mcp.CallToolResult, error) {
	var args any
	if t := bytes.TrimSpace(params); len(t) > 0 && string(t) != "null" {
		if t[0] != '{' {
			return nil, fmt.Errorf("parameters must be a JSON object")
		}
		if !json.Valid(t) {
			return nil, fmt.Errorf("parameters must be valid JSON")
		}
		args = params
	}
	return r.callRaw(ctx, mcpName, toolName, args)
}

// callRaw connects (lazily if needed) and invokes a tool, returning the raw MCP
// response. args is passed straight to the SDK as CallToolParams.Arguments; a
// nil interface lets the SDK normalize it to an empty object.
//
// A session lost during the call is reported, not retried: the tool may have run.
func (r *Registry) callRaw(ctx context.Context, mcpName, toolName string, args any) (*mcp.CallToolResult, error) {
	conn, err := r.connectionFor(ctx, mcpName, toolName)
	if err != nil {
		return nil, err
	}
	callCtx, done := conn.calls.begin(ctx)
	defer done()
	var watch atomic.Pointer[refusal]
	result, err := conn.session.CallTool(watchRefusal(callCtx, &watch), &mcp.CallToolParams{
		Name:      toolName,
		Arguments: args,
	})
	if err == nil {
		conn.calls.gotAnswer()
		restoreIntegers(result)
		return result, nil
	}
	if answer := serverAnswer(err); answer != nil {
		conn.calls.gotAnswer()
		return nil, r.callError(mcpName, toolName, answer)
	}
	if ctx.Err() == nil && errors.Is(context.Cause(callCtx), errDisconnected) {
		return nil, fmt.Errorf("MCP %s: %w before tool '%s' answered", mcpName, errDisconnected, toolName)
	}
	if refused := watch.Load(); refused != nil {
		return nil, r.loseLogin(ctx, mcpName, toolName, conn, refused, err)
	}
	// Transport death (crashed subprocess, dropped socket, expired session): drop
	// the dead session so the next call reconnects instead of hitting the same
	// corpse.
	if isConnectionError(err) {
		if !r.markConnectionFailed(ctx, mcpName, conn, err) {
			conn.closeFailed(ctx) // another call noticed first; its stderr is wanted here too
		}
		return nil, conn.stderr.explain(fmt.Errorf("MCP %s connection lost calling tool '%s': %w", mcpName, toolName, err))
	}
	return nil, fmt.Errorf("error calling tool '%s' on '%s': %w", toolName, mcpName, err)
}

// connectionFor returns the live connection of an MCP, connecting it if needed.
// A session that ended while idle (the server died or restarted) is replaced
// here, before anything is sent on it.
func (r *Registry) connectionFor(ctx context.Context, mcpName, toolName string) (*mcpConnection, error) {
	// Lazy-connect through EnsureConnected: cached/configured MCPs dial on
	// demand, an in-flight connect (StateConnecting) is awaited instead of
	// racing past it, StateError retries once per ErrorRetryInterval, and
	// StateNeedsAuth once there is a login to try.
	r.HasLiveSession(mcpName)
	state := r.GetState(mcpName)
	switch state {
	case StateCached, StateConfigured, StateConnecting, StateReconnecting, StateError, StateNeedsAuth:
		if err := r.EnsureConnected(ctx, mcpName); err != nil {
			return nil, fmt.Errorf("lazy-connect failed for MCP %s: %w", mcpName, err)
		}
		state = r.GetState(mcpName)
	}

	r.mu.RLock()
	conn, ok := r.connections[mcpName]
	r.mu.RUnlock()

	if !ok {
		if state != "" {
			return nil, fmt.Errorf("MCP %s is in state %s, cannot execute tool %s", mcpName, state, toolName)
		}
		return nil, &MCPNotFoundError{
			Name:          mcpName,
			AvailableMCPs: r.listNames(),
		}
	}
	return conn, nil
}

// HasLiveSession reports whether an MCP is connected to a server that is still
// there. A session that has ended is dropped, so that EnsureConnected dials.
func (r *Registry) HasLiveSession(name string) bool {
	r.mu.RLock()
	conn := r.connections[name]
	r.mu.RUnlock()
	if conn == nil {
		return false
	}
	if conn.hasEnded() {
		r.markConnectionFailed(context.Background(), name, conn, errSessionEnded)
		return false
	}
	return true
}

// callError describes the error a server answered a call with.
func (r *Registry) callError(mcpName, toolName string, answer *jsonrpc.Error) error {
	if availableTools := r.loadIndex().ListForMCP(mcpName); deniesTool(answer, toolName, availableTools) {
		return &ToolNotFoundError{
			MCPName:        mcpName,
			ToolName:       toolName,
			AvailableTools: availableTools,
			SimilarTools:   findSimilarTools(toolName, availableTools),
			ServerError:    answer.Message,
		}
	}
	// Check for protocol/validation errors
	if protocolErr := parseProtocolError(mcpName, toolName, answer); protocolErr != nil {
		return protocolErr
	}
	return fmt.Errorf("error calling tool '%s' on '%s': %w", toolName, mcpName, answer)
}

// deniesTool tells whether a server's error says that it does not have the tool.
// There is no code for that. What a tool did not find is not the tool, so the
// error has to name it, and the server must not have listed it.
func deniesTool(answer *jsonrpc.Error, toolName string, listed []string) bool {
	if len(listed) == 0 || slices.Contains(listed, toolName) {
		return false
	}
	if answer.Code == jsonrpc.CodeMethodNotFound {
		return true
	}
	message := strings.ToLower(answer.Message)
	return strings.Contains(answer.Message, toolName) &&
		(strings.Contains(message, "not found") || strings.Contains(message, "unknown"))
}

// loseLogin drops a connection whose server asked for a login instead of
// answering the call of a tool. The SDK has ended the session.
func (r *Registry) loseLogin(ctx context.Context, name, toolName string, conn *mcpConnection, refused *refusal, err error) error {
	cause := refused.explain(conn.config, err)
	next := refused.state()
	if !refused.stored {
		next = StateError // it connected without a login, and may have tools that need none
	}
	r.dropConnection(ctx, name, conn, next, refused.tried, cause)
	if !refused.isCall { // the server has the call, and wants a login for its answer
		return fmt.Errorf("MCP %s connection lost calling tool '%s': %w", name, toolName, cause)
	}
	return fmt.Errorf("MCP %s refused the call of tool '%s': %w", name, toolName, cause)
}

// markConnectionFailed demotes an MCP to StateError after its connection conn
// failed, and tears the dead session down. The next call dials at once:
// ErrorRetryInterval spaces out failed connects, and this was not one. The tools
// stay searchable, as a cached MCP's do, or nothing would lead a caller back to
// the server.
//
// It is a no-op unless conn is the current connection: a call that fails late
// must not take down the session that has replaced its own.
//
// It waits for the server's last words, not for the session to close, and
// reports whether it was conn that it demoted.
func (r *Registry) markConnectionFailed(ctx context.Context, name string, conn *mcpConnection, cause error) bool {
	return r.dropConnection(ctx, name, conn, StateError, "", cause)
}

// dropConnection is markConnectionFailed with the state to leave the MCP in, and
// the access token the server refused, if it did.
func (r *Registry) dropConnection(ctx context.Context, name string, conn *mcpConnection, next MCPState, tried string, cause error) bool {
	r.mu.Lock()
	st, hasState := r.states[name]
	if !hasState || st.state != StateConnected || r.connections[name] != conn {
		r.mu.Unlock()
		return false
	}
	failed := &mcpState{
		config: st.config,
		state:  next,
		err:    cause,
	}
	if next == StateNeedsAuth {
		failed.lastFailure = time.Now()
		failed.triedLogin = tried
	}
	r.states[name] = failed
	r.retire(name, conn)
	r.mu.Unlock()

	go func() {
		_ = conn.session.Close()
		r.mu.Lock()
		delete(r.closing, conn)
		r.mu.Unlock()
	}()
	conn.closeFailed(ctx)
	cause = conn.stderr.explain(cause)
	r.mu.Lock()
	failed.err = cause
	r.mu.Unlock()
	r.logger.Warn("MCP connection lost", "mcp_name", name, "state", next, "error", cause)
	return true
}

// isParameterError checks if an error message indicates invalid parameters.
// It matches parameter-specific phrases rather than bare words like "type",
// "invalid", or "missing", which also occur in ordinary tool failures (e.g.
// "file not found: config missing") and would otherwise be reframed as a
// parameter error, obscuring the real cause.
func isParameterError(errMsg string) bool {
	errLower := strings.ToLower(errMsg)
	paramIndicators := []string{
		"invalid parameter",
		"invalid argument",
		"missing parameter",
		"missing required",
		"required parameter",
		"required property",
		"unknown parameter",
		"unknown property",
		"unknown field",
		"unexpected field",
		"unexpected parameter",
		"invalid type for",
		"schema validation",
		"failed validation",
		"validation error",
		"invalid_params",
		"invalid params",
	}

	for _, indicator := range paramIndicators {
		if strings.Contains(errLower, indicator) {
			return true
		}
	}
	return false
}

// createParameterError creates an enhanced error with parameter suggestions.
func (r *Registry) createParameterError(mcpName, toolName, originalError string, params map[string]any) error {
	// Get the tool info to access its schema
	toolInfo := r.loadIndex().GetTool(mcpName, toolName)

	// Collect provided parameter names
	providedParams := make([]string, 0, len(params))
	for k := range params {
		providedParams = append(providedParams, k)
	}

	// If we don't have schema info, return a basic error with provided params
	if toolInfo == nil || toolInfo.InputSchema == nil {
		return &InvalidParameterError{
			MCPName:        mcpName,
			ToolName:       toolName,
			OriginalError:  originalError,
			ProvidedParams: providedParams,
		}
	}

	// Extract expected parameters from schema
	expectedParams := extractParamsFromSchema(toolInfo.InputSchema)

	// Build a set of expected param names (normalized for matching)
	expectedNormSet := make(map[string]bool)
	expectedNameSet := make(map[string]bool)
	for _, e := range expectedParams {
		expectedNormSet[normalizeParam(e.Name)] = true
		expectedNameSet[e.Name] = true
	}

	// Find unknown parameters (provided but not in schema)
	var unknownParams []string
	for _, p := range providedParams {
		pNorm := normalizeParam(p)
		if !expectedNormSet[pNorm] {
			unknownParams = append(unknownParams, p)
		}
	}

	// Find missing required parameters
	providedNormSet := make(map[string]bool)
	for _, p := range providedParams {
		providedNormSet[normalizeParam(p)] = true
	}
	var missingRequired []string
	for _, e := range expectedParams {
		if e.Required && !providedNormSet[normalizeParam(e.Name)] {
			missingRequired = append(missingRequired, e.Name)
		}
	}

	// Find similar parameters (suggestions for ALL unknown params)
	similarParams := findSimilarParams(unknownParams, expectedParams)

	return &InvalidParameterError{
		MCPName:         mcpName,
		ToolName:        toolName,
		OriginalError:   originalError,
		ProvidedParams:  providedParams,
		ExpectedParams:  expectedParams,
		SimilarParams:   similarParams,
		MissingRequired: missingRequired,
		UnknownParams:   unknownParams,
	}
}

// Close closes all MCP connections. The client may kill this process a few
// seconds after it closes stdin, and one slow server can take 15 s to close, so
// all sessions close at the same time: a server whose turn never comes would
// stay behind. Attempts to connect are given up, and their servers ended too.
// Nothing holds the registry lock while they do.
func (r *Registry) Close() error {
	return r.closeWithin(20 * time.Second)
}

// closeWithin is Close with a limit: an HTTP server that does not answer the
// end of its session would keep this process alive for good.
func (r *Registry) closeWithin(limit time.Duration) error {
	// Stop background health check first (uses its own lock)
	r.StopBackgroundHealthCheck()

	r.mu.Lock()
	// Mark closed so any connect that is dialing outside the lock right now will
	// refuse to install its session when it reaches the install critical section.
	r.closed = true
	closing := maps.Clone(r.closing)
	dialing := maps.Clone(r.dials)
	// Reflect teardown in state so post-Close Status/List do not report a
	// healthy, connected registry.
	for name, conn := range r.connections {
		closing[conn] = name
		if st, ok := r.states[name]; ok {
			st.state = StateDisconnected
		}
	}
	r.connections = make(map[string]*mcpConnection)
	r.mu.Unlock()

	type result struct {
		conn *mcpConnection
		err  error
	}
	for d := range dialing {
		d.giveUp()
	}
	results := make(chan result, len(closing)) // room for the late ones
	for conn := range closing {
		conn.calls.stop()
		go func() { results <- result{conn, conn.session.Close()} }()
	}

	var errs []error
	late, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	for len(closing) > 0 && late.Err() == nil {
		select {
		case res := <-results:
			name := closing[res.conn]
			delete(closing, res.conn)
			if res.err != nil {
				// Debug level: subprocess exit codes during shutdown are expected
				r.logger.Debug("error closing MCP", "mcp_name", name, "error", res.err)
				errs = append(errs, fmt.Errorf("close MCP %s: %w", name, res.err))
			}
		case <-late.Done():
		}
	}
	// Whoever is left would outlive us.
	for conn := range closing {
		conn.kill()
	}
	names := slices.Collect(maps.Values(closing))
	for d := range dialing {
		if !d.process {
			continue // an HTTP server may take its time to hear that nobody waits
		}
		select {
		case <-d.over:
			continue // also if the limit is over by now
		default:
		}
		select {
		case <-d.over:
		case <-late.Done():
			d.kill()
			names = append(names, d.name)
		}
	}
	if len(names) > 0 {
		slices.Sort(names)
		errs = append(errs, fmt.Errorf("still closing after %s: %s", limit, strings.Join(names, ", ")))
	}
	return errors.Join(errs...)
}

// GetConfigs returns the configs of all currently connected MCPs.
func (r *Registry) GetConfigs() []config.MCPConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()

	configs := make([]config.MCPConfig, 0, len(r.connections))
	for _, conn := range r.connections {
		configs = append(configs, conn.config)
	}
	sort.Slice(configs, func(i, j int) bool {
		return configs[i].Name < configs[j].Name
	})
	return configs
}

// AllConfigs returns the configs of every registered MCP regardless of state
// (connected, cached, configured, error, ...). Use this when lazily addressable
// MCPs must stay reachable, e.g. registering SLOP runtime services.
func (r *Registry) AllConfigs() []config.MCPConfig {
	r.mu.RLock()
	defer r.mu.RUnlock()

	configs := make([]config.MCPConfig, 0, len(r.states))
	for _, state := range r.states {
		configs = append(configs, state.config)
	}
	sort.Slice(configs, func(i, j int) bool {
		return configs[i].Name < configs[j].Name
	})
	return configs
}

// listNames returns the names of connected, cached, and configured MCPs.
// Takes the read lock itself: callers invoke it with no lock held, and an
// unlocked map iteration would race with concurrent connection changes.
func (r *Registry) listNames() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	// Include both connected and cached MCPs
	seen := make(map[string]bool)
	names := make([]string, 0, len(r.states))
	for name := range r.connections {
		names = append(names, name)
		seen[name] = true
	}
	for name, state := range r.states {
		if !seen[name] && (state.state == StateCached || state.state == StateConfigured) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// offersTools tells whether a server says it has tools. One that has none may
// answer the request for the list with an error.
func offersTools(session *mcp.ClientSession) bool {
	init := session.InitializeResult()
	return init != nil && init.Capabilities != nil && init.Capabilities.Tools != nil
}

// fetchTools lists the tools of a session and converts them to ToolInfo.
// Pure network/CPU work: no registry state is touched, so it is safe to call
// without holding any lock.
func fetchTools(ctx context.Context, mcpName string, session *mcp.ClientSession) ([]ToolInfo, error) {
	listed, err := listTools(ctx, session)
	if err != nil {
		return nil, err
	}

	tools := make([]ToolInfo, 0, len(listed))
	for _, tool := range listed {
		var inputSchema map[string]any
		if schema, ok := tool.InputSchema.(map[string]any); ok {
			inputSchema = schema
		}
		tools = append(tools, ToolInfo{
			Name:        tool.Name,
			Description: tool.Description,
			MCPName:     mcpName,
			InputSchema: inputSchema,
			Annotations: tool.Annotations,
		})
	}
	return tools, nil
}

// restoreIntegers puts back the large integers the SDK rounded in the structured
// content, from the text copy of it. Without such a copy they stay rounded.
func restoreIntegers(result *mcp.CallToolResult) {
	if result.StructuredContent == nil {
		return
	}
	var texts []string
	for _, content := range result.Content {
		if text, ok := content.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	result.StructuredContent = jsonnum.Restore(result.StructuredContent, texts...)
}

func contentToAny(result *mcp.CallToolResult) any {
	if result.StructuredContent != nil {
		return result.StructuredContent
	}

	if len(result.Content) == 0 {
		return nil
	}

	if len(result.Content) == 1 {
		return contentItemToAny(result.Content[0])
	}

	items := make([]any, 0, len(result.Content))
	for _, c := range result.Content {
		items = append(items, contentItemToAny(c))
	}
	return items
}

func contentItemToAny(content mcp.Content) any {
	switch c := content.(type) {
	case *mcp.TextContent:
		return c.Text
	case *mcp.ImageContent:
		return map[string]any{
			"type":     "image",
			"mimeType": c.MIMEType,
			"data":     c.Data,
		}
	case *mcp.AudioContent:
		return map[string]any{
			"type":     "audio",
			"mimeType": c.MIMEType,
			"data":     c.Data,
		}
	case *mcp.EmbeddedResource:
		m := map[string]any{"type": "resource"}
		if c.Resource != nil {
			m["uri"] = c.Resource.URI
			if c.Resource.MIMEType != "" {
				m["mimeType"] = c.Resource.MIMEType
			}
			if c.Resource.Text != "" {
				m["text"] = c.Resource.Text
			}
			if len(c.Resource.Blob) > 0 {
				m["blob"] = c.Resource.Blob
			}
		}
		return m
	case *mcp.ResourceLink:
		m := map[string]any{
			"type": "resourceLink",
			"uri":  c.URI,
		}
		if c.Name != "" {
			m["name"] = c.Name
		}
		return m
	default:
		// Unknown content type: marshal through the SDK's wire format so the
		// caller gets structured data instead of a Go pointer rendering.
		if data, err := json.Marshal(content); err == nil {
			var parsed any
			if json.Unmarshal(data, &parsed) == nil {
				return parsed
			}
		}
		return fmt.Sprintf("%v", content)
	}
}

// MCPNotFoundError is returned when an MCP is not found.
type MCPNotFoundError struct {
	Name          string
	AvailableMCPs []string
}

func (e *MCPNotFoundError) Error() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("MCP server not found: %s\n\n", e.Name))

	if len(e.AvailableMCPs) > 0 {
		sb.WriteString("Available MCP servers:\n")
		for _, name := range e.AvailableMCPs {
			sb.WriteString(fmt.Sprintf("  - %s\n", name))
		}
		sb.WriteString("\n")
	}

	sb.WriteString("Fix:\n")
	sb.WriteString("1. Check the MCP name spelling\n")
	sb.WriteString("2. Register the MCP with: register_mcp tool or slop-mcp mcp add\n")
	sb.WriteString("3. Add to config: .slop-mcp.kdl, $XDG_CONFIG_HOME/slop-mcp/config.kdl, or ~/.config/slop-mcp/config.kdl\n")

	return sb.String()
}

// ToolNotFoundError is returned when a tool is not found on an MCP.
type ToolNotFoundError struct {
	MCPName        string
	ToolName       string
	AvailableTools []string
	SimilarTools   []string // tools with similar names
	ServerError    string   // what the server said
}

func (e *ToolNotFoundError) Error() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Tool '%s' not found on MCP '%s'\n\n", e.ToolName, e.MCPName))
	if e.ServerError != "" {
		sb.WriteString(fmt.Sprintf("The server says: %s\n\n", e.ServerError))
	}

	// Show similar tools first (most helpful)
	if len(e.SimilarTools) > 0 {
		sb.WriteString("Did you mean:\n")
		for _, name := range e.SimilarTools {
			sb.WriteString(fmt.Sprintf("  - %s\n", name))
		}
		sb.WriteString("\n")
	}

	// Show all available tools
	if len(e.AvailableTools) > 0 {
		sb.WriteString("Available tools:\n")
		for _, name := range e.AvailableTools {
			sb.WriteString(fmt.Sprintf("  - %s\n", name))
		}
	}

	sb.WriteString("\nUse search_tools to find tools across all MCPs")
	return sb.String()
}

// findSimilarTools finds tools with names similar to the query.
func findSimilarTools(query string, available []string) []string {
	queryNorm := normalizeParam(query)
	type scored struct {
		name  string
		score int
	}
	var matches []scored

	for _, name := range available {
		nameNorm := normalizeParam(name)
		score := similarity(queryNorm, nameNorm)
		if score >= 40 { // 40% threshold for tool suggestions
			matches = append(matches, scored{name: name, score: score})
		}
	}

	// Sort by score descending
	sort.Slice(matches, func(i, j int) bool {
		return matches[i].score > matches[j].score
	})

	// Return top 5 matches
	result := make([]string, 0, 5)
	for i, m := range matches {
		if i >= 5 {
			break
		}
		result = append(result, m.name)
	}
	return result
}

// InvalidParameterError is returned when invalid parameters are passed to a tool.
type InvalidParameterError struct {
	MCPName         string
	ToolName        string
	OriginalError   string
	ProvidedParams  []string
	ExpectedParams  []ParamInfo
	SimilarParams   map[string]string // provided -> suggested
	MissingRequired []string          // required params not provided
	UnknownParams   []string          // provided params not in schema
}

// ParamInfo describes a parameter in a tool's schema.
type ParamInfo struct {
	Name        string
	Type        string
	Description string
	Required    bool
}

func (e *InvalidParameterError) Error() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Invalid parameters for tool '%s' on MCP '%s'\n", e.ToolName, e.MCPName))
	sb.WriteString(fmt.Sprintf("Error: %s\n\n", e.OriginalError))

	// Show missing required parameters first (most critical)
	if len(e.MissingRequired) > 0 {
		sb.WriteString("Missing required parameters:\n")
		for _, name := range e.MissingRequired {
			// Find the param info for description
			for _, param := range e.ExpectedParams {
				if param.Name == name {
					typeStr := ""
					if param.Type != "" {
						typeStr = fmt.Sprintf(" [%s]", param.Type)
					}
					descStr := ""
					if param.Description != "" {
						descStr = fmt.Sprintf(" - %s", param.Description)
					}
					sb.WriteString(fmt.Sprintf("  - %s%s%s\n", name, typeStr, descStr))
					break
				}
			}
		}
		sb.WriteString("\n")
	}

	// Show unknown parameters with suggestions
	if len(e.UnknownParams) > 0 {
		sb.WriteString("Unknown parameters:\n")
		for _, name := range e.UnknownParams {
			if suggestion, ok := e.SimilarParams[name]; ok {
				sb.WriteString(fmt.Sprintf("  - '%s' (did you mean '%s'?)\n", name, suggestion))
			} else {
				sb.WriteString(fmt.Sprintf("  - '%s'\n", name))
			}
		}
		sb.WriteString("\n")
	}

	// Show all expected parameters for reference
	if len(e.ExpectedParams) > 0 {
		sb.WriteString("Expected parameters:\n")
		for _, param := range e.ExpectedParams {
			reqStr := ""
			if param.Required {
				reqStr = " (required)"
			}
			typeStr := ""
			if param.Type != "" {
				typeStr = fmt.Sprintf(" [%s]", param.Type)
			}
			descStr := ""
			if param.Description != "" {
				descStr = fmt.Sprintf(" - %s", param.Description)
			}
			sb.WriteString(fmt.Sprintf("  - %s%s%s%s\n", param.Name, typeStr, reqStr, descStr))
		}
	}

	return sb.String()
}

// MCPProtocolError wraps MCP protocol-level errors with actionable messages.
type MCPProtocolError struct {
	MCPName       string
	ToolName      string
	OriginalError string
	ErrorCode     string // e.g., "invalid_type"
	Path          string // e.g., "params.arguments"
	Suggestion    string // actionable fix
}

func (e *MCPProtocolError) Error() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("MCP protocol error calling '%s' on '%s'\n\n", e.ToolName, e.MCPName))

	// Provide a human-readable interpretation
	if e.ErrorCode == "invalid_type" && strings.Contains(e.Path, "arguments") {
		sb.WriteString("Issue: Tool arguments have incorrect type\n")
	}
	if e.OriginalError != "" {
		sb.WriteString(fmt.Sprintf("Details: %s\n", e.OriginalError))
	}

	if e.Suggestion != "" {
		sb.WriteString(fmt.Sprintf("\nFix: %s\n", e.Suggestion))
	}

	return sb.String()
}

// parseProtocolError attempts to parse common MCP protocol error formats.
// Returns nil if the error doesn't match known patterns.
func parseProtocolError(mcpName, toolName string, err error) *MCPProtocolError {
	errStr := err.Error()
	var code int64 // not part of the text
	if rpcErr := (*jsonrpc.Error)(nil); errors.As(err, &rpcErr) {
		code = rpcErr.Code
	}

	// Detect Zod-style validation errors (common in TypeScript MCPs)
	// Format: [{"expected":"record","code":"invalid_type","path":["params","arguments"],"message":"..."}]
	if strings.Contains(errStr, "invalid_type") && strings.Contains(errStr, "expected") {
		protocolErr := &MCPProtocolError{
			MCPName:       mcpName,
			ToolName:      toolName,
			OriginalError: errStr,
			ErrorCode:     "invalid_type",
		}

		// Extract path
		if strings.Contains(errStr, "arguments") {
			protocolErr.Path = "params.arguments"
			protocolErr.Suggestion = "Pass an empty object {} instead of null for parameters"
		}

		// Extract expected type
		if strings.Contains(errStr, "expected") && strings.Contains(errStr, "record") {
			protocolErr.Suggestion = "The 'parameters' field must be an object {}, not null or undefined"
		}

		return protocolErr
	}

	// Detect JSON-RPC error format
	if code == jsonrpc.CodeInvalidParams || strings.Contains(errStr, "Invalid params") || strings.Contains(errStr, "-32602") {
		return &MCPProtocolError{
			MCPName:       mcpName,
			ToolName:      toolName,
			OriginalError: errStr,
			ErrorCode:     "invalid_params",
			Suggestion:    "Check the tool's expected parameters using get_metadata",
		}
	}

	// Detect method not found
	if code == jsonrpc.CodeMethodNotFound || strings.Contains(errStr, "Method not found") || strings.Contains(errStr, "-32601") {
		return &MCPProtocolError{
			MCPName:       mcpName,
			ToolName:      toolName,
			OriginalError: errStr,
			ErrorCode:     "method_not_found",
			Suggestion:    "This tool may not exist on the MCP server. Use search_tools to find available tools.",
		}
	}

	return nil
}

// findSimilarParams finds expected parameters that are similar to provided ones.
// Uses fuzzy matching with normalized comparison (ignoring case, underscores, hyphens).
func findSimilarParams(provided []string, expected []ParamInfo) map[string]string {
	result := make(map[string]string)

	// Build a set of normalized expected param names for quick lookup
	expectedNormSet := make(map[string]bool)
	for _, e := range expected {
		expectedNormSet[normalizeParam(e.Name)] = true
	}

	for _, p := range provided {
		pNorm := normalizeParam(p)

		// Skip if this provided param matches any expected param exactly (normalized)
		if expectedNormSet[pNorm] {
			continue
		}

		bestMatch := ""
		bestScore := 0

		for _, e := range expected {
			eNorm := normalizeParam(e.Name)

			// Calculate similarity score
			score := similarity(pNorm, eNorm)
			if score > bestScore && score >= 50 { // 50% threshold for suggestions
				bestScore = score
				bestMatch = e.Name
			}
		}

		if bestMatch != "" {
			result[p] = bestMatch
		}
	}

	return result
}

// normalizeParam normalizes a parameter name for comparison.
func normalizeParam(s string) string {
	s = strings.ToLower(s)
	s = strings.ReplaceAll(s, "_", "")
	s = strings.ReplaceAll(s, "-", "")
	s = strings.ReplaceAll(s, " ", "")
	return s
}

// similarity returns a percentage similarity between two normalized strings.
// Uses longest common subsequence for comparison.
func similarity(a, b string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}

	// Check for substring match first
	if strings.Contains(a, b) || strings.Contains(b, a) {
		shorter := len(a)
		if len(b) < shorter {
			shorter = len(b)
		}
		longer := len(a)
		if len(b) > longer {
			longer = len(b)
		}
		return shorter * 100 / longer
	}

	// Use longest common subsequence
	lcs := longestCommonSubsequence(a, b)
	maxLen := len(a)
	if len(b) > maxLen {
		maxLen = len(b)
	}
	return lcs * 100 / maxLen
}

// longestCommonSubsequence returns the length of the LCS of two strings.
func longestCommonSubsequence(a, b string) int {
	m, n := len(a), len(b)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}

	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			if a[i-1] == b[j-1] {
				dp[i][j] = dp[i-1][j-1] + 1
			} else {
				if dp[i-1][j] > dp[i][j-1] {
					dp[i][j] = dp[i-1][j]
				} else {
					dp[i][j] = dp[i][j-1]
				}
			}
		}
	}

	return dp[m][n]
}

// extractParamsFromSchema extracts parameter info from a JSON schema.
func extractParamsFromSchema(schema map[string]any) []ParamInfo {
	if schema == nil {
		return nil
	}

	props, ok := schema["properties"].(map[string]any)
	if !ok {
		return nil
	}

	var required []string
	if reqList, ok := schema["required"].([]any); ok {
		for _, r := range reqList {
			if s, ok := r.(string); ok {
				required = append(required, s)
			}
		}
	}

	reqSet := make(map[string]bool)
	for _, r := range required {
		reqSet[r] = true
	}

	params := make([]ParamInfo, 0, len(props))
	for name, propAny := range props {
		prop, ok := propAny.(map[string]any)
		if !ok {
			continue
		}

		param := ParamInfo{
			Name:     name,
			Required: reqSet[name],
		}

		if t, ok := prop["type"].(string); ok {
			param.Type = t
		}
		if d, ok := prop["description"].(string); ok {
			param.Description = d
		}

		params = append(params, param)
	}

	return params
}

// startupConnects bounds how many MCPs ConnectFromConfig starts at once: enough
// that one slow server does not hold up the rest, few enough not to launch a
// long config's processes all together.
const startupConnects = 4

// ConnectFromConfig connects the MCPs of a config that need it, a few at a time.
// MCPs loaded from cache are skipped (they lazy-connect on demand), except those
// whose cached list is stale: they are connected to refresh it.
//
// The MCPs must be tracked already (SetConfigured or LoadCache). It runs beside
// the first tool calls, so it only asks for a connection: an MCP a call has
// connected meanwhile keeps its session, and one the user has unregistered
// stays away.
func (r *Registry) ConnectFromConfig(ctx context.Context, cfg *config.Config) error {
	r.startupPasses.Add(1)
	defer r.startupPasses.Add(-1)
	var wg sync.WaitGroup
	slots := make(chan struct{}, startupConnects)
	for _, mcpCfg := range cfg.MCPs {
		cached := r.GetState(mcpCfg.Name) == StateCached
		r.mu.Lock()
		stale := r.staleCache[mcpCfg.Name]
		delete(r.staleCache, mcpCfg.Name)
		r.mu.Unlock()
		if cached && !stale {
			continue
		}

		wg.Add(1)
		go func(mcpCfg config.MCPConfig) {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if cached {
				r.refreshCached(ctx, mcpCfg)
				return
			}
			if err := r.EnsureConnected(ctx, mcpCfg.Name); err != nil {
				// Debug level: errors are stored in state for status queries
				r.logger.Debug("failed to connect to MCP", "mcp_name", mcpCfg.Name, "error", err)
			}
		}(mcpCfg)
	}
	wg.Wait()
	return nil
}

// refreshCached connects a cached MCP to renew its tool list. If it cannot start
// here (some servers refuse outside a project), the old list is kept: the MCP
// goes back to cached, and the next call to it reports the real error.
func (r *Registry) refreshCached(ctx context.Context, cfg config.MCPConfig) {
	r.mu.RLock()
	old := r.tools[cfg.Name]
	r.mu.RUnlock()

	err := r.EnsureConnected(ctx, cfg.Name)
	if err == nil {
		return
	}
	r.logger.Debug("failed to refresh cached MCP", "mcp_name", cfg.Name, "error", err)

	// Only undo our own failure: an unregister or a reconnect meanwhile wins.
	r.mu.Lock()
	restored := false
	if st, ok := r.states[cfg.Name]; ok && st.state == StateError && !r.closed {
		restored = r.setCachedLocked(cfg, old)
	}
	r.mu.Unlock()
	if restored {
		r.rebuildIndex()
	}
}

// AddToolsForTesting adds tools to the index for testing purposes.
// This bypasses the normal connection flow and directly populates the index.
func (r *Registry) AddToolsForTesting(mcpName string, tools []ToolInfo) {
	r.mu.Lock()
	r.tools[mcpName] = tools
	r.mu.Unlock()
	r.rebuildIndex()
}

// MarkCachedForTesting sets an MCP's state to StateCached so GetMetadata
// returns its tools from the index without a live connection. Testing only.
func (r *Registry) MarkCachedForTesting(mcpName string) {
	r.mu.Lock()
	r.states[mcpName] = &mcpState{
		config: config.MCPConfig{Name: mcpName, Type: "stdio"},
		state:  StateCached,
	}
	r.mu.Unlock()
}

// getValidToken retrieves the token stored for an MCP and refreshes it if expired.
// It returns nil if there is none for the server at serverURL, or if the refresh
// failed.
func (r *Registry) getValidToken(ctx context.Context, serverName, serverURL string) *auth.MCPToken {
	store := auth.NewTokenStore()
	token, err := store.GetToken(serverName)
	if err != nil || token == nil || !token.IsFor(serverURL) {
		return nil
	}

	// Token is valid, use it
	if !token.IsExpired() {
		return token
	}

	// Token expired - try to refresh
	if token.RefreshToken == "" || token.TokenEndpoint == "" {
		// Can't refresh without refresh token or endpoint
		return nil
	}

	return r.shareRefresh(ctx, store, token, serverURL, "")
}

// refreshStoredToken renews an expired token that was just read from store and
// saves the result. It returns nil if there is no usable token any more. A token
// the server has refused is renewed too, unless someone has done that already.
func (r *Registry) refreshStoredToken(ctx context.Context, store *auth.TokenStore, token *auth.MCPToken, serverURL, refused string) *auth.MCPToken {
	serverName := token.ServerName

	// Take a cross-process lock around the re-check + refresh + save so two
	// slop-mcp processes cannot both spend the same rotating refresh token.
	if unlock, lerr := store.Lock(); lerr == nil {
		defer func() { _ = unlock() }()
		// Re-read under the lock: another process may have just refreshed.
		if fresh, ferr := store.GetToken(serverName); ferr == nil {
			if fresh == nil {
				return nil // logged out while we waited: a refresh would undo that
			}
			if !fresh.IsFor(serverURL) {
				return nil // someone logged in to another server of that name
			}
			if !fresh.IsExpired() && fresh.AccessToken != refused {
				return fresh
			}
			token = fresh // refresh from the newest stored token
		}
	} else {
		r.logger.Debug("token file lock unavailable, refreshing without cross-process lock", "mcp_name", serverName, "error", lerr)
	}

	// Attempt refresh with a timeout
	refreshCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	newToken, err := auth.RefreshToken(refreshCtx, token, token.TokenEndpoint)
	if err != nil {
		// Refresh failed - token is unusable. Warn (not silent) so a revoked or
		// expired refresh token surfaces as a diagnosable cause rather than a
		// bare downstream 401.
		r.logger.Warn("OAuth token refresh failed", "mcp_name", serverName, "error", err)
		return nil
	}

	// Save the refreshed token
	if err := store.SetTokenLocked(newToken); err != nil {
		// Still valid for this request, but the stored refresh token may be spent.
		r.logger.Warn("refreshed OAuth token was not saved", "mcp_name", serverName, "error", err)
		return newToken
	}

	return newToken
}
