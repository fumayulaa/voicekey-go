package wasmhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	MaxKVValueBytes = 64 * 1024   // 64 KiB per value
	MaxKVTotalBytes = 1024 * 1024 // 1 MiB total per plugin
)

var (
	ErrKVValueTooLarge = errors.New("kv value exceeds 64 KiB limit")
	ErrKVTotalTooLarge = errors.New("kv store exceeds 1 MiB per-plugin limit")
	ErrInvalidPluginID = errors.New("wasmhost: invalid plugin id")

	windowsReservedNames = map[string]bool{
		"con": true, "prn": true, "aux": true, "nul": true,
		"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
		"com6": true, "com7": true, "com8": true, "com9": true,
		"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
		"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
	}
)

// ValidatePluginID enforces a canonical lowercase single-component plugin slug
// (^[a-z0-9][a-z0-9._-]{0,63}$, no trailing dot, no "..", and no Windows reserved device names)
// so case-insensitive filesystems (macOS APFS, Windows NTFS) can never collide two distinct IDs.
func ValidatePluginID(id string) error {
	if len(id) == 0 || len(id) > 64 {
		return fmt.Errorf("%w: %q (length must be 1..64)", ErrInvalidPluginID, id)
	}
	if id == "." || id == ".." || strings.Contains(id, "..") || strings.HasSuffix(id, ".") {
		return fmt.Errorf("%w: %q", ErrInvalidPluginID, id)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isLowerNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !isLowerNum {
				return fmt.Errorf("%w: %q (must start with lowercase ASCII letter or digit)", ErrInvalidPluginID, id)
			}
			continue
		}
		if !isLowerNum && c != '-' && c != '_' && c != '.' {
			return fmt.Errorf("%w: %q (uppercase or special character %q not allowed)", ErrInvalidPluginID, id, c)
		}
	}
	stem := id
	if dot := strings.IndexByte(stem, '.'); dot >= 0 {
		stem = stem[:dot]
	}
	if windowsReservedNames[stem] {
		return fmt.Errorf("%w: %q is a reserved device name", ErrInvalidPluginID, id)
	}
	return nil
}

// ContainedJoin joins elems onto rootDir and verifies the resolved path stays strictly beneath rootDir.
func ContainedJoin(rootDir string, elems ...string) (string, error) {
	if rootDir == "" {
		return "", errors.New("wasmhost: empty root directory")
	}
	absRoot, err := filepath.Abs(filepath.Clean(rootDir))
	if err != nil {
		return "", err
	}
	parts := make([]string, 0, 1+len(elems))
	parts = append(parts, absRoot)
	parts = append(parts, elems...)
	target := filepath.Clean(filepath.Join(parts...))
	rel, err := filepath.Rel(absRoot, target)
	if err != nil {
		return "", err
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: path %q escapes root %q", ErrInvalidPluginID, target, absRoot)
	}
	return target, nil
}

// KVStore provides atomic per-plugin key-value persistence at <dataDir>/plugins/<id>/kv.json (0600).
type KVStore struct {
	mu   sync.RWMutex
	path string
	data map[string]string
}

// NewKVStore loads or initializes a KV store for pluginID, strictly contained under <dataDir>/plugins/<id>/.
func NewKVStore(dataDir, pluginID string) (*KVStore, error) {
	if dataDir == "" || pluginID == "" {
		return nil, errors.New("dataDir and pluginID are required")
	}
	if err := ValidatePluginID(pluginID); err != nil {
		return nil, err
	}
	pluginsRoot := filepath.Join(dataDir, "plugins")
	path, err := ContainedJoin(pluginsRoot, pluginID, "kv.json")
	if err != nil {
		return nil, err
	}
	s := &KVStore{
		path: path,
		data: make(map[string]string),
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read kv store: %w", err)
	}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &s.data); err != nil {
			return nil, fmt.Errorf("parse kv store: %w", err)
		}
	}
	if s.data == nil {
		s.data = make(map[string]string)
	}
	return s, nil
}

// Get retrieves a value by key.
func (s *KVStore) Get(key string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[key]
	return v, ok
}

// Set stores a value atomically after enforcing per-value and total size limits.
func (s *KVStore) Set(key, val string) error {
	if len(val) > MaxKVValueBytes {
		return ErrKVValueTooLarge
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	old, existed := s.data[key]
	if val == "" {
		delete(s.data, key)
	} else {
		s.data[key] = val
	}

	raw, err := json.Marshal(s.data)
	if err != nil {
		s.restore(key, old, existed)
		return err
	}
	if len(raw) > MaxKVTotalBytes {
		s.restore(key, old, existed)
		return ErrKVTotalTooLarge
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		s.restore(key, old, existed)
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		s.restore(key, old, existed)
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		s.restore(key, old, existed)
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		_ = os.Remove(tmp)
		s.restore(key, old, existed)
		return err
	}
	return nil
}

func (s *KVStore) restore(key, old string, existed bool) {
	if existed {
		s.data[key] = old
	} else {
		delete(s.data, key)
	}
}
