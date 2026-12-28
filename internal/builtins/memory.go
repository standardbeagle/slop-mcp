package builtins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/standardbeagle/slop-mcp/internal/atomicfile"
	"github.com/standardbeagle/slop-mcp/internal/config"
	"github.com/standardbeagle/slop-mcp/internal/filelock"
	"github.com/standardbeagle/slop-mcp/internal/jsonnum"
	"github.com/standardbeagle/slop-mcp/internal/overrides"
	"github.com/standardbeagle/slop/pkg/slop"
)

// bankNameRegex matches valid bank names (same rules as memory-cli):
// must start with a lowercase letter, then lowercase letters, digits,
// hyphens, or underscores. This prevents path traversal via bank names.
var bankNameRegex = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

// ValidateBankName rejects bank names that are too long, malformed, or
// could escape the memory directory (e.g. "../../etc/passwd").
func ValidateBankName(name string) error {
	if len(name) > 64 {
		return fmt.Errorf("bank name too long (max 64 characters)")
	}
	if !bankNameRegex.MatchString(name) {
		return fmt.Errorf("invalid bank name %q: must start with lowercase letter and contain only lowercase letters, numbers, hyphens, and underscores", name)
	}
	return nil
}

// checkBank validates a bank name for a mem_* entry point: reserved banks
// are rejected first (with a pointer to customize_tools), then the name is
// validated against the bank naming rules.
func checkBank(fn, name string) error {
	if overrides.IsReservedBank(name) {
		return fmt.Errorf("%s: bank %q is reserved; use customize_tools", fn, name)
	}
	if err := ValidateBankName(name); err != nil {
		return fmt.Errorf("%s: %w", fn, err)
	}
	return nil
}

// MemoryStore provides disk-backed persistent memory for SLOP scripts.
// Data is stored as JSON files in the XDG-aware slop-mcp config directory,
// compatible with the memory-cli data format.
type MemoryStore struct {
	mu      sync.Mutex
	baseDir string
}

// memoryBank mirrors the memory-cli Bank struct for JSON compatibility.
type memoryBank struct {
	Meta    memoryBankMeta          `json:"_meta"`
	Entries map[string]*memoryEntry `json:"entries"`
}

type memoryBankMeta struct {
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type memoryEntry struct {
	// Value and Schema hold json.Number after loadBank, so that saving the bank
	// writes the numbers of all its entries unchanged. scriptValue converts them.
	Value       any       `json:"value"`
	Description string    `json:"description,omitempty"`
	Schema      any       `json:"schema,omitempty"`
	Size        int       `json:"size,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// TTL is seconds-to-live (nil = no expiry). Kept for round-trip
	// compatibility with memory-cli, which writes it; a server-side re-save
	// must not silently drop it.
	TTL *int64 `json:"ttl,omitempty"`
}

// isExpired reports whether the entry's TTL has elapsed relative to UpdatedAt.
func (e *memoryEntry) isExpired() bool {
	if e == nil || e.TTL == nil {
		return false
	}
	return time.Now().After(e.UpdatedAt.Add(time.Duration(*e.TTL) * time.Second))
}

// NewMemoryStore creates a MemoryStore using the default directory.
func NewMemoryStore() *MemoryStore {
	configDir := config.UserConfigDirPath()
	if configDir == "" {
		return &MemoryStore{}
	}
	return &MemoryStore{
		baseDir: filepath.Join(configDir, "memory"),
	}
}

// NewMemoryStoreWithDir creates a MemoryStore using a custom directory.
func NewMemoryStoreWithDir(dir string) *MemoryStore {
	return &MemoryStore{
		baseDir: dir,
	}
}

func (m *MemoryStore) bankPath(bank string) string {
	return filepath.Join(m.baseDir, bank+".json")
}

// lockBank acquires a cross-process exclusive lock for a bank file so a
// load-modify-write sequence is not clobbered by another slop-mcp process or
// memory-cli writing the same bank concurrently. The wait for it ends with ctx.
func (m *MemoryStore) lockBank(ctx context.Context, bank string) (filelock.Unlocker, error) {
	if m.baseDir == "" {
		return nil, fmt.Errorf("memory store base directory not configured")
	}
	if err := os.MkdirAll(m.baseDir, 0o755); err != nil {
		return nil, err
	}
	unlock, err := filelock.LockContext(ctx, m.bankPath(bank))
	if err != nil {
		return nil, fmt.Errorf("lock bank %s: %w", bank, err)
	}
	return unlock, nil
}

func (m *MemoryStore) loadBank(bank string) (*memoryBank, error) {
	if m.baseDir == "" {
		return nil, fmt.Errorf("memory store base directory not configured")
	}
	path := m.bankPath(bank)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var b memoryBank
	if err := jsonnum.Unmarshal(data, &b); err != nil {
		return nil, fmt.Errorf("corrupt bank file %s: %w", bank, err)
	}
	// A bank file with `"entries": null` (hand-edited, older writer, partial
	// migration) unmarshals to a nil map; guarantee a usable map so the write
	// path (b.Entries[key] = ...) cannot panic.
	if b.Entries == nil {
		b.Entries = make(map[string]*memoryEntry)
	}
	return &b, nil
}

// scriptValue converts a value or schema of a loaded bank for a script.
func scriptValue(stored any) (slop.Value, error) {
	v, err := jsonnum.Convert(stored)
	if err != nil {
		return nil, err
	}
	return slop.GoToValue(v), nil
}

// throughJSON gives v as mem_load returns it after a save: JSON does not keep
// apart the integer 1 and the float 1.0.
func throughJSON(v slop.Value) (slop.Value, error) {
	data, err := json.Marshal(slop.ValueToGo(v))
	if err != nil {
		return nil, fmt.Errorf("the new value is not serializable: %w", err)
	}
	loaded, err := jsonnum.Decode(data)
	if err != nil {
		return nil, err
	}
	return slop.GoToValue(loaded), nil
}

func (m *MemoryStore) saveBank(bank string, b *memoryBank) error {
	if m.baseDir == "" {
		return fmt.Errorf("memory store base directory not configured")
	}
	if err := os.MkdirAll(m.baseDir, 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	// Atomic write (unique temp file + rename)
	return atomicfile.WriteFile(m.bankPath(bank), data, 0644)
}

// changeBank loads a bank, lets change work on it and saves it if change says so,
// all under the bank's lock. exists is false for a new bank, which change gets
// empty.
//
// Nothing is saved once ctx is done: its script has then been reported as
// stopped, and a caller that tries again must not find the change made twice.
func (m *MemoryStore) changeBank(ctx context.Context, bank string, change func(b *memoryBank, exists bool) (save bool)) error {
	// Not under m.mu, or every reader would wait as well while another process
	// holds the bank.
	unlock, err := m.lockBank(ctx, bank)
	if err != nil {
		return err
	}
	defer func() { _ = unlock() }()

	m.mu.Lock()
	defer m.mu.Unlock()

	b, err := m.loadBank(bank)
	if err != nil {
		return err
	}
	now := time.Now()
	exists := b != nil
	if !exists {
		b = &memoryBank{
			Meta:    memoryBankMeta{Version: 1, CreatedAt: now},
			Entries: make(map[string]*memoryEntry),
		}
	}
	if !change(b, exists) {
		return nil
	}
	b.Meta.UpdatedAt = now
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.saveBank(bank, b)
}

// put stores a value under a key and keeps the entry's other metadata, except
// what kwargs set (description, schema). If unchanged is given, it is asked under
// the bank's lock whether the entry, nil if there is none, may be replaced; put
// reports whether it stored the value.
func (m *MemoryStore) put(ctx context.Context, bank, key string, v slop.Value, kwargs map[string]slop.Value, unchanged func(*memoryEntry) bool) (bool, error) {
	// Reject error values: ValueToGo turns a SLOP error into a Go error,
	// which json.Marshal renders as "{}", silently persisting garbage.
	if _, isErr := v.(*slop.ErrorValue); isErr {
		return false, fmt.Errorf("cannot store an error value")
	}
	value := slop.ValueToGo(v)
	// Fail fast if the value cannot be serialized, rather than persisting a
	// partial/empty representation (saveBank would also fail later, but the
	// error there does not name the offending value).
	valBytes, err := json.Marshal(value)
	if err != nil {
		return false, fmt.Errorf("value for key %q is not serializable: %w", key, err)
	}

	stored := false
	err = m.changeBank(ctx, bank, func(b *memoryBank, _ bool) bool {
		existing := b.Entries[key]
		if unchanged != nil && !unchanged(existing) {
			return false
		}
		now := time.Now()
		entry := &memoryEntry{
			Value:     value,
			CreatedAt: now,
			UpdatedAt: now,
			Size:      len(valBytes),
		}
		if existing != nil {
			// Keep what kwargs do not set.
			entry.CreatedAt = existing.CreatedAt
			entry.Description = existing.Description
			entry.Schema = existing.Schema
			entry.TTL = existing.TTL // preserve memory-cli TTLs across re-save
		}
		if description, ok := kwargs["description"].(*slop.StringValue); ok {
			entry.Description = description.Value
		}
		if schema, ok := kwargs["schema"]; ok {
			entry.Schema = slop.ValueToGo(schema)
		}
		b.Entries[key] = entry
		stored = true
		return true
	})
	return stored && err == nil, err
}

// memorySeen is what an update found: whether there was a value, and its JSON.
type memorySeen struct {
	exists bool
	json   string
}

func seeEntry(e *memoryEntry) (memorySeen, error) {
	if e == nil || e.isExpired() {
		return memorySeen{}, nil
	}
	data, err := json.Marshal(e.Value)
	return memorySeen{exists: true, json: string(data)}, err
}

// update changes the value under a key with compute, see updateValue. A missing
// or expired value counts as absent.
func (m *MemoryStore) update(ctx context.Context, bank, key string, absent slop.Value, kwargs map[string]slop.Value, compute func(slop.Value) (slop.Value, error)) (slop.Value, error) {
	load := func() (memorySeen, slop.Value, error) {
		m.mu.Lock()
		b, err := m.loadBank(bank)
		m.mu.Unlock()
		if err != nil {
			return memorySeen{}, nil, err
		}
		var entry *memoryEntry
		if b != nil {
			entry = b.Entries[key]
		}
		seen, err := seeEntry(entry)
		if err != nil {
			return memorySeen{}, nil, err
		}
		if !seen.exists {
			return seen, copyValue(absent), nil
		}
		value, err := scriptValue(entry.Value)
		return seen, value, err
	}
	asLoaded := func(current slop.Value) (slop.Value, error) {
		value, err := compute(current)
		if err != nil {
			return nil, err
		}
		return throughJSON(value)
	}
	return updateValue(load, asLoaded, func(seen memorySeen, value slop.Value) (bool, error) {
		return m.put(ctx, bank, key, value, kwargs, func(e *memoryEntry) bool {
			now, err := seeEntry(e)
			return err == nil && now == seen
		})
	})
}

// RegisterMemory registers persistent memory functions with the SLOP runtime.
// They save nothing once ctx, the context of the script, is done.
func RegisterMemory(ctx context.Context, rt *slop.Runtime, store *MemoryStore) {
	rt.RegisterBuiltin("mem_save", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 3 {
			return nil, fmt.Errorf("mem_save: requires bank, key, value arguments")
		}
		bankName, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_save: bank must be a string")
		}
		if err := checkBank("mem_save", bankName.Value); err != nil {
			return nil, err
		}
		key, ok := args[1].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_save: key must be a string")
		}
		if _, err := store.put(ctx, bankName.Value, key.Value, args[2], kwargs, nil); err != nil {
			return nil, fmt.Errorf("mem_save: %w", err)
		}
		return slop.NewNullValue(), nil
	})

	call := functionCaller(rt)
	rt.RegisterBuiltin("mem_update", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 3 {
			return nil, fmt.Errorf("mem_update: requires bank, key, function arguments")
		}
		bankName, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_update: bank must be a string")
		}
		if err := checkBank("mem_update", bankName.Value); err != nil {
			return nil, err
		}
		key, ok := args[1].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_update: key must be a string")
		}
		if err := requireFunction(args[2]); err != nil {
			return nil, fmt.Errorf("mem_update: %w", err)
		}
		var absent slop.Value = slop.NewNullValue()
		if len(args) > 3 {
			absent = args[3]
		}
		value, err := store.update(ctx, bankName.Value, key.Value, absent, kwargs, func(current slop.Value) (slop.Value, error) {
			return call(args[2], current)
		})
		if err != nil {
			return nil, fmt.Errorf("mem_update: %w", err)
		}
		return value, nil
	})

	rt.RegisterBuiltin("mem_load", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("mem_load: requires bank, key arguments")
		}
		bankName, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_load: bank must be a string")
		}
		if err := checkBank("mem_load", bankName.Value); err != nil {
			return nil, err
		}
		key, ok := args[1].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_load: key must be a string")
		}

		store.mu.Lock()
		b, err := store.loadBank(bankName.Value)
		store.mu.Unlock()

		if err != nil {
			return nil, fmt.Errorf("mem_load: %w", err)
		}
		if b == nil {
			if len(args) > 2 {
				return args[2], nil
			}
			return slop.NewNullValue(), nil
		}

		entry, exists := b.Entries[key.Value]
		if !exists || entry.isExpired() {
			// Treat an expired entry as absent, consistent with memory-cli.
			if len(args) > 2 {
				return args[2], nil
			}
			return slop.NewNullValue(), nil
		}

		value, err := scriptValue(entry.Value)
		if err != nil {
			return nil, fmt.Errorf("mem_load: %w", err)
		}
		return value, nil
	})

	rt.RegisterBuiltin("mem_delete", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("mem_delete: requires bank, key arguments")
		}
		bankName, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_delete: bank must be a string")
		}
		if err := checkBank("mem_delete", bankName.Value); err != nil {
			return nil, err
		}
		key, ok := args[1].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_delete: key must be a string")
		}

		err := store.changeBank(ctx, bankName.Value, func(b *memoryBank, exists bool) bool {
			delete(b.Entries, key.Value)
			return exists
		})
		if err != nil {
			return nil, fmt.Errorf("mem_delete: %w", err)
		}
		return slop.NewNullValue(), nil
	})

	rt.RegisterBuiltin("mem_keys", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("mem_keys: requires bank argument")
		}
		bankName, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_keys: bank must be a string")
		}
		if err := checkBank("mem_keys", bankName.Value); err != nil {
			return nil, err
		}

		store.mu.Lock()
		b, err := store.loadBank(bankName.Value)
		store.mu.Unlock()

		if err != nil {
			return nil, fmt.Errorf("mem_keys: %w", err)
		}
		if b == nil {
			return slop.GoToValue([]any{}), nil
		}

		keys := make([]any, 0, len(b.Entries))
		for k := range b.Entries {
			keys = append(keys, k)
		}
		return slop.GoToValue(keys), nil
	})

	rt.RegisterBuiltin("mem_banks", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		store.mu.Lock()
		defer store.mu.Unlock()

		entries, err := os.ReadDir(store.baseDir)
		if err != nil {
			if os.IsNotExist(err) {
				return slop.GoToValue([]any{}), nil
			}
			return nil, fmt.Errorf("mem_banks: %w", err)
		}

		banks := make([]any, 0)
		for _, entry := range entries {
			if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
				continue
			}
			name := entry.Name()[:len(entry.Name())-5] // strip .json
			if overrides.IsReservedBank(name) {
				continue
			}
			banks = append(banks, name)
		}
		return slop.GoToValue(banks), nil
	})

	rt.RegisterBuiltin("mem_info", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 2 {
			return nil, fmt.Errorf("mem_info: requires bank, key arguments")
		}
		bankName, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_info: bank must be a string")
		}
		if err := checkBank("mem_info", bankName.Value); err != nil {
			return nil, err
		}
		key, ok := args[1].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_info: key must be a string")
		}

		store.mu.Lock()
		b, err := store.loadBank(bankName.Value)
		store.mu.Unlock()

		if err != nil {
			return nil, fmt.Errorf("mem_info: %w", err)
		}
		if b == nil {
			return slop.NewNullValue(), nil
		}

		entry, exists := b.Entries[key.Value]
		if !exists {
			return slop.NewNullValue(), nil
		}

		result := map[string]any{
			"key":         key.Value,
			"description": entry.Description,
			"size":        entry.Size,
			"created_at":  entry.CreatedAt.Format(time.RFC3339),
			"updated_at":  entry.UpdatedAt.Format(time.RFC3339),
		}
		if entry.Schema != nil {
			schema, err := scriptValue(entry.Schema)
			if err != nil {
				return nil, fmt.Errorf("mem_info: %w", err)
			}
			result["schema"] = schema
		}
		return slop.GoToValue(result), nil
	})

	rt.RegisterBuiltin("mem_list", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("mem_list: requires bank argument")
		}
		bankName, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_list: bank must be a string")
		}
		if err := checkBank("mem_list", bankName.Value); err != nil {
			return nil, err
		}

		pattern := ""
		if v, ok := kwargs["pattern"]; ok {
			if sv, ok := v.(*slop.StringValue); ok {
				pattern = sv.Value
			}
		}

		store.mu.Lock()
		b, err := store.loadBank(bankName.Value)
		store.mu.Unlock()

		if err != nil {
			return nil, fmt.Errorf("mem_list: %w", err)
		}
		if b == nil {
			return slop.GoToValue([]any{}), nil
		}

		// Collect and sort keys for stable output
		keys := make([]string, 0, len(b.Entries))
		for k := range b.Entries {
			if pattern != "" {
				matched, err := filepath.Match(pattern, k)
				if err != nil {
					return nil, fmt.Errorf("mem_list: invalid pattern %q: %w", pattern, err)
				}
				if !matched {
					continue
				}
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)

		results := make([]any, 0, len(keys))
		for _, k := range keys {
			e := b.Entries[k]
			results = append(results, map[string]any{
				"key":         k,
				"description": e.Description,
				"size":        e.Size,
				"updated_at":  e.UpdatedAt.Format(time.RFC3339),
			})
		}
		return slop.GoToValue(results), nil
	})

	rt.RegisterBuiltin("mem_search", func(args []slop.Value, kwargs map[string]slop.Value) (slop.Value, error) {
		if len(args) < 1 {
			return nil, fmt.Errorf("mem_search: requires query argument")
		}
		querySV, ok := args[0].(*slop.StringValue)
		if !ok {
			return nil, fmt.Errorf("mem_search: query must be a string")
		}
		query := strings.ToLower(querySV.Value)

		bankFilter := ""
		if v, ok := kwargs["bank"]; ok {
			if sv, ok := v.(*slop.StringValue); ok {
				bankFilter = sv.Value
			}
		}
		if bankFilter != "" {
			if err := checkBank("mem_search", bankFilter); err != nil {
				return nil, err
			}
		}

		includeValues := false
		if v, ok := kwargs["include_values"]; ok {
			if bv, ok := v.(*slop.BoolValue); ok {
				includeValues = bv.Value
			}
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		// Determine which banks to search
		var bankNames []string
		if bankFilter != "" {
			bankNames = []string{bankFilter}
		} else {
			entries, err := os.ReadDir(store.baseDir)
			if err != nil {
				if os.IsNotExist(err) {
					return slop.GoToValue([]any{}), nil
				}
				return nil, fmt.Errorf("mem_search: %w", err)
			}
			for _, entry := range entries {
				if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
					continue
				}
				name := entry.Name()[:len(entry.Name())-5]
				if overrides.IsReservedBank(name) {
					continue
				}
				bankNames = append(bankNames, name)
			}
		}
		sort.Strings(bankNames)

		var results []any
		for _, bn := range bankNames {
			b, err := store.loadBank(bn)
			if err != nil || b == nil {
				continue
			}

			for key, entry := range b.Entries {
				matched := false

				// Match key name
				if strings.Contains(strings.ToLower(key), query) {
					matched = true
				}

				// Match description
				if !matched && strings.Contains(strings.ToLower(entry.Description), query) {
					matched = true
				}

				// Match serialized value if include_values
				if !matched && includeValues {
					if valBytes, err := json.Marshal(entry.Value); err == nil {
						if strings.Contains(strings.ToLower(string(valBytes)), query) {
							matched = true
						}
					}
				}

				if matched {
					m := map[string]any{
						"bank":        bn,
						"key":         key,
						"description": entry.Description,
						"size":        entry.Size,
					}
					if includeValues {
						value, err := scriptValue(entry.Value)
						if err != nil {
							return nil, fmt.Errorf("mem_search: %s/%s: %w", bn, key, err)
						}
						m["value"] = value
					}
					results = append(results, m)
				}
			}
		}
		return slop.GoToValue(results), nil
	})
}
