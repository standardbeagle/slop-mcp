package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	kdl "github.com/sblinch/kdl-go"

	"github.com/standardbeagle/slop-mcp/internal/atomicfile"
	"github.com/standardbeagle/slop-mcp/internal/filelock"
)

const (
	ProjectConfigFile = ".slop-mcp.kdl"
	LocalConfigFile   = ".slop-mcp.local.kdl"
	UserConfigDir     = "slop-mcp"
	UserConfigFile    = "config.kdl"
)

// KDLConfig is the raw KDL structure for unmarshaling.
type KDLConfig struct {
	MCPs []KDLMCPConfig `kdl:"mcp,multiple"`
	LLMs []KDLLLMConfig `kdl:"llm,multiple"`
}

// KDLMCPConfig represents an MCP node in KDL.
type KDLMCPConfig struct {
	Name                string            `kdl:",arg"`
	Type                string            `kdl:"type"`
	Command             string            `kdl:"command"`
	Args                []string          `kdl:"args"`
	Env                 map[string]string `kdl:"env"`
	URL                 string            `kdl:"url"`
	Headers             map[string]string `kdl:"headers"`
	Timeout             string            `kdl:"timeout"`
	MaxRetries          int               `kdl:"max_retries"`
	HealthCheckInterval string            `kdl:"health_check_interval"`
	Dynamic             bool              `kdl:"dynamic"`
}

// UserConfigDirPath returns the path to slop-mcp's user config directory.
func UserConfigDirPath() string {
	configDir := os.Getenv("XDG_CONFIG_HOME")
	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		configDir = filepath.Join(home, ".config")
	}
	return filepath.Join(configDir, UserConfigDir)
}

// UserConfigPath returns the path to the user config file.
func UserConfigPath() string {
	configDir := UserConfigDirPath()
	if configDir == "" {
		return ""
	}
	return filepath.Join(configDir, UserConfigFile)
}

// LocalConfigPath returns the path to the local config file (project-specific, not shared).
func LocalConfigPath(dir string) string {
	return filepath.Join(dir, LocalConfigFile)
}

// ProjectConfigPath returns the path to the project config file.
func ProjectConfigPath(dir string) string {
	return filepath.Join(dir, ProjectConfigFile)
}

// ConfigPathForScope returns the config path for a given scope.
func ConfigPathForScope(scope Scope, projectDir string) string {
	switch scope {
	case ScopeLocal:
		return LocalConfigPath(projectDir)
	case ScopeProject:
		return ProjectConfigPath(projectDir)
	case ScopeUser:
		return UserConfigPath()
	default:
		return ProjectConfigPath(projectDir)
	}
}

// ClaudeDesktopConfigPath returns the path to Claude Desktop's config file.
func ClaudeDesktopConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Claude", "claude_desktop_config.json")
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(appData, "Claude", "claude_desktop_config.json")
	default: // linux
		configDir := os.Getenv("XDG_CONFIG_HOME")
		if configDir == "" {
			configDir = filepath.Join(home, ".config")
		}
		return filepath.Join(configDir, "Claude", "claude_desktop_config.json")
	}
}

// ClaudeCodeConfigPath returns the path to Claude Code's main config file.
func ClaudeCodeConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude.json")
}

// ClaudeCodePluginsPath returns the path to Claude Code's plugins directory.
func ClaudeCodePluginsPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude", "plugins")
}

// ClaudeCodeSettings represents the structure of ~/.claude.json.
type ClaudeCodeSettings struct {
	MCPServers map[string]JSONMCPConfig `json:"mcpServers"`
}

// ClaudeCodeInstalledPlugins represents installed_plugins.json structure.
type ClaudeCodeInstalledPlugins struct {
	Version int                                   `json:"version"`
	Plugins map[string][]ClaudeCodePluginInstance `json:"plugins"`
}

// ClaudeCodePluginInstance represents a single plugin installation.
type ClaudeCodePluginInstance struct {
	Scope       string `json:"scope"`
	InstallPath string `json:"installPath"`
	Version     string `json:"version"`
}

// LoadClaudeCodeConfig loads MCP servers from Claude Code's user config and plugins.
func LoadClaudeCodeConfig() (*Config, error) {
	cfg := NewConfig()

	// Load from ~/.claude.json mcpServers
	mainPath := ClaudeCodeConfigPath()
	if mainPath != "" {
		if err := loadClaudeCodeMainConfig(mainPath, cfg); err != nil {
			return nil, err
		}
	}

	// Load from user-scoped plugin .mcp.json files (non-fatal)
	pluginsPath := ClaudeCodePluginsPath()
	if pluginsPath != "" {
		_ = loadClaudeCodePluginMCPs(pluginsPath, cfg)
	}

	return cfg, nil
}

func loadClaudeCodeMainConfig(path string, cfg *Config) error {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}

	var settings ClaudeCodeSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return err
	}

	for name, mcp := range settings.MCPServers {
		mcpType := inferMCPType(mcp.Type, mcp.Command, mcp.URL)
		cfg.MCPs[name] = MCPConfig{
			Name:                name,
			Type:                mcpType,
			Command:             mcp.Command,
			Args:                mcp.Args,
			Env:                 mcp.Env,
			URL:                 mcp.URL,
			Headers:             mcp.Headers,
			Timeout:             mcp.Timeout,
			MaxRetries:          mcp.MaxRetries,
			HealthCheckInterval: mcp.HealthCheckInterval,
			Dynamic:             mcp.Dynamic,
		}
	}

	return nil
}

func loadClaudeCodePluginMCPs(pluginsPath string, cfg *Config) error {
	installedPath := filepath.Join(pluginsPath, "installed_plugins.json")
	data, err := os.ReadFile(installedPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}

	var installed ClaudeCodeInstalledPlugins
	if err := json.Unmarshal(data, &installed); err != nil {
		return err
	}

	// Track which install paths we've already processed (plugins can have multiple instances)
	processed := make(map[string]bool)

	for _, instances := range installed.Plugins {
		for _, inst := range instances {
			// Only load user-scoped plugins
			if inst.Scope != "user" {
				continue
			}

			// Skip if we've already processed this path
			if processed[inst.InstallPath] {
				continue
			}
			processed[inst.InstallPath] = true

			// Load .mcp.json from this plugin
			mcpPath := filepath.Join(inst.InstallPath, ".mcp.json")
			mcpData, err := os.ReadFile(mcpPath)
			if err != nil {
				continue // Skip plugins without .mcp.json
			}

			var pluginMCP struct {
				MCPServers map[string]JSONMCPConfig `json:"mcpServers"`
			}
			if err := json.Unmarshal(mcpData, &pluginMCP); err != nil {
				continue
			}

			for name, mcp := range pluginMCP.MCPServers {
				// Don't overwrite MCPs from main config
				if _, exists := cfg.MCPs[name]; exists {
					continue
				}

				mcpType := inferMCPType(mcp.Type, mcp.Command, mcp.URL)
				cfg.MCPs[name] = MCPConfig{
					Name:                name,
					Type:                mcpType,
					Command:             mcp.Command,
					Args:                mcp.Args,
					Env:                 mcp.Env,
					URL:                 mcp.URL,
					Headers:             mcp.Headers,
					Timeout:             mcp.Timeout,
					MaxRetries:          mcp.MaxRetries,
					HealthCheckInterval: mcp.HealthCheckInterval,
					Dynamic:             mcp.Dynamic,
				}
			}
		}
	}

	return nil
}

// LoadClaudeDesktopConfig loads MCP servers from Claude Desktop config.
func LoadClaudeDesktopConfig() (*Config, error) {
	path := ClaudeDesktopConfigPath()
	if path == "" {
		return NewConfig(), nil
	}

	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return NewConfig(), nil
	}
	if err != nil {
		return nil, err
	}

	var jsonCfg JSONConfig
	if err := json.Unmarshal(data, &jsonCfg); err != nil {
		return nil, err
	}

	cfg := NewConfig()
	for name, mcp := range jsonCfg.MCPServers {
		mcpType := inferMCPType(mcp.Type, mcp.Command, mcp.URL)
		cfg.MCPs[name] = MCPConfig{
			Name:                name,
			Type:                mcpType,
			Command:             mcp.Command,
			Args:                mcp.Args,
			Env:                 mcp.Env,
			URL:                 mcp.URL,
			Headers:             mcp.Headers,
			Timeout:             mcp.Timeout,
			MaxRetries:          mcp.MaxRetries,
			HealthCheckInterval: mcp.HealthCheckInterval,
			Dynamic:             mcp.Dynamic,
		}
	}

	return cfg, nil
}

// LoadUserConfig loads configuration from the user config file.
func LoadUserConfig() (*Config, error) {
	path := UserConfigPath()
	if path == "" {
		return NewConfig(), nil
	}
	return loadConfigFile(path, SourceUser)
}

// LoadProjectConfig loads configuration from the project config file.
func LoadProjectConfig(dir string) (*Config, error) {
	path := filepath.Join(dir, ProjectConfigFile)
	return loadConfigFile(path, SourceProject)
}

// LoadLocalConfig loads configuration from the local config file.
func LoadLocalConfig(dir string) (*Config, error) {
	path := filepath.Join(dir, LocalConfigFile)
	return loadConfigFile(path, SourceLocal)
}

// GetMCP returns a specific MCP config from a file.
// Handles both KDL and JSON (Claude Desktop) configs.
// A missing file or missing MCP name returns (nil, nil); read and parse
// errors are returned as errors.
func GetMCP(path, name string) (*MCPConfig, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	// Try parsing as KDL first
	cfg, kdlErr := ParseKDLConfig(string(data), SourceProject)
	if kdlErr == nil {
		if mcp, ok := cfg.MCPs[name]; ok {
			mcp.Name = name
			return &mcp, nil
		}
		return nil, nil
	}

	// Fall back to JSON (Claude Desktop format)
	var jsonCfg JSONConfig
	if jsonErr := json.Unmarshal(data, &jsonCfg); jsonErr != nil {
		return nil, fmt.Errorf("%s is neither a KDL config (%v) nor a JSON one (%v)", path, kdlErr, jsonErr)
	}

	if jmcp, ok := jsonCfg.MCPServers[name]; ok {
		mcpType := inferMCPType(jmcp.Type, jmcp.Command, jmcp.URL)
		return &MCPConfig{
			Name:                name,
			Type:                mcpType,
			Command:             jmcp.Command,
			Args:                jmcp.Args,
			Env:                 jmcp.Env,
			URL:                 jmcp.URL,
			Headers:             jmcp.Headers,
			Timeout:             jmcp.Timeout,
			MaxRetries:          jmcp.MaxRetries,
			HealthCheckInterval: jmcp.HealthCheckInterval,
			Dynamic:             jmcp.Dynamic,
		}, nil
	}

	return nil, nil
}

// ConfigPaths returns all relevant config file paths.
func ConfigPaths(projectDir string) map[string]string {
	return map[string]string{
		"user":                UserConfigPath(),
		"project":             ProjectConfigPath(projectDir),
		"local":               LocalConfigPath(projectDir),
		"claude_desktop":      ClaudeDesktopConfigPath(),
		"claude_code":         ClaudeCodeConfigPath(),
		"claude_code_plugins": ClaudeCodePluginsPath(),
	}
}

func loadConfigFile(path string, source Source) (*Config, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return NewConfig(), nil
	}
	if err != nil {
		return nil, err
	}

	cfg, err := ParseKDLConfig(string(data), source)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// ParseKDLConfig parses KDL configuration data.
func ParseKDLConfig(data string, source Source) (*Config, error) {
	var kdlCfg KDLConfig
	if err := kdl.Unmarshal([]byte(data), &kdlCfg); err != nil {
		return nil, explainConfigError(data, err)
	}

	cfg := NewConfig()
	for _, m := range kdlCfg.MCPs {
		if m.Name == "" {
			return nil, fmt.Errorf("mcp block is missing a name")
		}
		if _, dup := cfg.MCPs[m.Name]; dup {
			return nil, fmt.Errorf("duplicate mcp block %q: each MCP name must be unique within a config file", m.Name)
		}
		mcpType := inferMCPType(m.Type, m.Command, m.URL)
		cfg.MCPs[m.Name] = MCPConfig{
			Name:                m.Name,
			Type:                mcpType,
			Command:             m.Command,
			Args:                m.Args,
			Env:                 m.Env,
			URL:                 m.URL,
			Headers:             m.Headers,
			Timeout:             m.Timeout,
			MaxRetries:          m.MaxRetries,
			HealthCheckInterval: m.HealthCheckInterval,
			Dynamic:             m.Dynamic,
			Source:              source,
		}
	}

	for _, block := range kdlCfg.LLMs {
		llm, err := block.toLLMConfig()
		if err != nil {
			return nil, err
		}
		cfg.LLM = mergeLLM(cfg.LLM, llm)
	}

	return cfg, nil
}

// AddMCPToFile adds an MCP configuration to a KDL file.
func AddMCPToFile(path, name, command string, args []string) error {
	return AddMCPConfigToFile(path, MCPConfig{
		Name:    name,
		Type:    "stdio",
		Command: command,
		Args:    args,
	})
}

// AddMCPConfigToFile adds a full MCP configuration to a KDL file.
func AddMCPConfigToFile(path string, mcp MCPConfig) error {
	return AddMCPConfigsToFile(path, map[string]MCPConfig{mcp.Name: mcp})
}

// AddMCPConfigsToFile adds multiple MCP configurations to a KDL file with one
// atomic write. Each MCP name is taken from the map key.
func AddMCPConfigsToFile(path string, mcps map[string]MCPConfig) error {
	return updateConfigFile(path, func(cfg *Config) error {
		for name, mcp := range mcps {
			mcp.Name = name
			mcp.Type = inferMCPType(mcp.Type, mcp.Command, mcp.URL)
			cfg.MCPs[name] = mcp
		}
		return nil
	})
}

// RemoveMCPFromFile removes an MCP configuration from a KDL file.
func RemoveMCPFromFile(path, name string) error {
	return updateConfigFile(path, func(cfg *Config) error {
		if _, ok := cfg.MCPs[name]; !ok {
			return fmt.Errorf("MCP %q not found in %s", name, path)
		}
		delete(cfg.MCPs, name)
		return nil
	})
}

// updateConfigFile applies change to a config file. The lock is held from the
// load to the write, so two processes that add servers at the same time both
// keep theirs.
func updateConfigFile(path string, change func(*Config) error) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0755); err != nil {
		return err
	}
	// The file behind a link is the one to lock and to replace: a rename onto the
	// link would cut it off from, say, the user's dotfiles.
	file, err := followLinks(abs)
	if err != nil {
		return err
	}
	unlock, err := lockConfigFile(file)
	if err != nil {
		return err
	}
	defer func() { _ = unlock() }()

	if info, err := os.Stat(file); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("%s: %s is not a regular file", path, file)
	}
	src, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	before, err := ParseKDLConfig(string(src), SourceProject)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	after := NewConfig()
	maps.Copy(after.MCPs, before.MCPs)
	if err := change(after); err != nil {
		return err
	}
	text, err := editConfig(string(src), before, after)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	// 0600: MCP config blocks routinely embed secrets (env API keys,
	// Authorization headers), so the file must not be world-readable.
	return atomicfile.WriteFile(file, []byte(text), 0600)
}

// followLinks returns the file that path stands for. Unlike
// filepath.EvalSymlinks it also follows a link to a file that does not exist
// yet.
func followLinks(path string) (string, error) {
	for range 40 {
		// Split, unlike Dir, keeps a ".." behind a linked directory for EvalSymlinks.
		dir, base := filepath.Split(path)
		if dir, err := filepath.EvalSymlinks(dir); err == nil {
			path = filepath.Join(dir, base)
		}
		target, err := os.Readlink(path)
		if err != nil {
			return path, nil // not a link; reading or writing it reports any other trouble
		}
		if !filepath.IsAbs(target) {
			target = filepath.Dir(path) + string(filepath.Separator) + target
		}
		path = target
	}
	return "", fmt.Errorf("%s: too many levels of symbolic links", path)
}

// lockConfigFile takes the lock for a config file, given as followLinks returns
// it. Where the user has no slop-mcp directory to write to (no HOME, or a
// read-only one), the lock is beside the config, which must be writable anyway.
// Processes with different user directories take different locks and can still
// drop each other's change; refusing the write would be worse.
func lockConfigFile(file string) (filelock.Unlocker, error) {
	if userDir := UserConfigDirPath(); userDir != "" {
		lockPath := configLockPath(userDir, file)
		if os.MkdirAll(filepath.Dir(lockPath), 0o700) == nil {
			if unlock, err := filelock.Lock(lockPath); err == nil {
				return unlock, nil
			}
		}
	}
	return filelock.Lock(file)
}

// configLockPath names the lock for a config file in the user's slop-mcp
// directory, so that a project does not get a stray file to commit or ignore.
func configLockPath(userDir, abs string) string {
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(userDir, "locks", hex.EncodeToString(sum[:8]))
}

// kdlEscaper escapes characters that are significant inside KDL quoted
// strings so written values round-trip through the KDL parser.
var kdlEscaper = strings.NewReplacer(
	"\\", "\\\\",
	"\"", "\\\"",
	"\n", "\\n",
	"\t", "\\t",
	"\r", "\\r",
)

// kdlQuote returns s as a KDL quoted string literal.
func kdlQuote(s string) string {
	return "\"" + kdlEscaper.Replace(s) + "\""
}

func formatMCPBlock(mcp MCPConfig) string {
	result := "mcp " + kdlQuote(mcp.Name) + " {\n"

	if mcp.Type != "" {
		result += "    type " + kdlQuote(mcp.Type) + "\n"
	} else {
		result += "    type \"command\"\n"
	}

	if mcp.Command != "" {
		result += "    command " + kdlQuote(mcp.Command) + "\n"
	}

	if len(mcp.Args) > 0 {
		result += "    args"
		for _, arg := range mcp.Args {
			result += " " + kdlQuote(arg)
		}
		result += "\n"
	}

	if mcp.URL != "" {
		result += "    url " + kdlQuote(mcp.URL) + "\n"
	}

	if mcp.Timeout != "" {
		result += "    timeout " + kdlQuote(mcp.Timeout) + "\n"
	}

	if mcp.MaxRetries != 0 {
		result += fmt.Sprintf("    max_retries %d\n", mcp.MaxRetries)
	}

	if mcp.HealthCheckInterval != "" {
		result += "    health_check_interval " + kdlQuote(mcp.HealthCheckInterval) + "\n"
	}

	if mcp.Dynamic {
		result += "    dynamic true\n"
	}

	if len(mcp.Env) > 0 {
		result += "    env {\n"
		for _, k := range sortedKeys(mcp.Env) {
			result += "        " + kdlQuote(k) + " " + kdlQuote(mcp.Env[k]) + "\n"
		}
		result += "    }\n"
	}

	if len(mcp.Headers) > 0 {
		result += "    headers {\n"
		for _, k := range sortedKeys(mcp.Headers) {
			result += "        " + kdlQuote(k) + " " + kdlQuote(mcp.Headers[k]) + "\n"
		}
		result += "    }\n"
	}

	result += "}\n\n"
	return result
}

// sortedKeys returns the map's keys in sorted order for deterministic output.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
