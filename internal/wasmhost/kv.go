package wasmhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const (
	MaxKVValueBytes = 64 * 1024        // 64 KiB per value
	MaxKVTotalBytes = 1024 * 1024      // 1 MiB total per plugin
)

var (
	ErrKVValueTooLarge = errors.New("kv value exceeds 64 KiB limit")
	ErrKVTotalTooLarge = errors.New("kv store exceeds 1 MiB per-plugin limit")
)

// KVStore provides atomic per-plugin key-value persistence at <dataDir>/plugins/<id>/kv.json (0600).
type KVStore struct {
	mu   sync.RWMutex
	path string
	data map[string]string
}

// NewKVStore loads or initializes a KV store for pluginID.
func NewKVStore(dataDir, pluginID string) (*KVStore, error) {
	if dataDir == "" || pluginID == "" {
		return nil, errors.New("dataDir and pluginID are required")
	}
	path := filepath.Join(dataDir, "plugins", pluginID, "kv.json")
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
