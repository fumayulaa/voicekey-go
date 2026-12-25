package pluginmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
)

// PluginRecord stores lifecycle metadata for an installed plugin in <dataDir>/plugins.json.
type PluginRecord struct {
	ID          string                 `json:"id"`
	Enabled     bool                   `json:"enabled"`
	Source      string                 `json:"source,omitempty"`
	Ref         string                 `json:"ref,omitempty"`
	SHA256      string                 `json:"sha256"`
	Manifest    vktypes.PluginManifest `json:"manifest"`
	Config      map[string]any         `json:"config,omitempty"`
	Auth        string                 `json:"auth,omitempty"`
	InstalledAt time.Time              `json:"installed_at"`
	UpdatedAt   time.Time              `json:"updated_at"`
}

// RegistryFile is persisted atomically at <dataDir>/plugins.json (mode 0600).
type RegistryFile struct {
	Plugins map[string]PluginRecord `json:"plugins"`
}

// PermissionDiff describes expanded permissions between old and new plugin manifests.
type PermissionDiff struct {
	AddedHosts      []string `json:"added_hosts,omitempty"`
	AuthTypeChanged bool     `json:"auth_type_changed,omitempty"`
	OldAuthType     string   `json:"old_auth_type,omitempty"`
	NewAuthType     string   `json:"new_auth_type,omitempty"`
	AddedCookies    []string `json:"added_cookies,omitempty"`
}

// Expanded returns true if the new manifest requests any host or auth capability not in old.
func (d PermissionDiff) Expanded() bool {
	return len(d.AddedHosts) > 0 || d.AuthTypeChanged || len(d.AddedCookies) > 0
}

// DiffPermissions compares old and new PluginManifests and reports any permission expansion.
func DiffPermissions(oldM, newM vktypes.PluginManifest) PermissionDiff {
	var diff PermissionDiff
	oldHosts := make(map[string]bool, len(oldM.Net.AllowedHosts))
	for _, h := range oldM.Net.AllowedHosts {
		oldHosts[strings.ToLower(strings.TrimSpace(h))] = true
	}
	for _, h := range newM.Net.AllowedHosts {
		nh := strings.ToLower(strings.TrimSpace(h))
		if nh != "" && !oldHosts[nh] {
			diff.AddedHosts = append(diff.AddedHosts, nh)
		}
	}
	sort.Strings(diff.AddedHosts)

	if !strings.EqualFold(oldM.Auth.Type, newM.Auth.Type) {
		diff.AuthTypeChanged = true
		diff.OldAuthType = oldM.Auth.Type
		diff.NewAuthType = newM.Auth.Type
	}
	oldCookies := make(map[string]bool, len(oldM.Auth.RequiredCookies))
	for _, c := range oldM.Auth.RequiredCookies {
		oldCookies[c] = true
	}
	for _, c := range newM.Auth.RequiredCookies {
		if c != "" && !oldCookies[c] {
			diff.AddedCookies = append(diff.AddedCookies, c)
		}
	}
	sort.Strings(diff.AddedCookies)
	return diff
}

// ComputeSHA256 returns the lowercase hex SHA-256 digest of b.
func ComputeSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// VerifySHA256 checks that wasmBytes matches expectedHex.
func VerifySHA256(wasmBytes []byte, expectedHex string) error {
	expected := strings.ToLower(strings.TrimSpace(expectedHex))
	if expected == "" {
		return errors.New("pluginmgr: missing mandatory sha256 digest")
	}
	actual := ComputeSHA256(wasmBytes)
	if actual != expected {
		return fmt.Errorf("pluginmgr: sha256 mismatch: expected %s, got %s", expected, actual)
	}
	return nil
}

// Store manages <dataDir>/plugins.json, .prev/ atomic backups, and WASM integrity checks.
type Store struct {
	DataDir string
}

// NewStore creates a Store rooted at dataDir.
func NewStore(dataDir string) *Store {
	return &Store{DataDir: dataDir}
}

func (s *Store) registryPath() string {
	return filepath.Join(s.DataDir, "plugins.json")
}

// PluginDir returns <dataDir>/plugins/<id>.
func (s *Store) PluginDir(id string) string {
	return filepath.Join(s.DataDir, "plugins", id)
}

func (s *Store) prevDir(id string) string {
	return filepath.Join(s.DataDir, "plugins", ".prev", id)
}

// Load reads <dataDir>/plugins.json under the cross-process lock.
func (s *Store) Load() (RegistryFile, error) {
	var rf RegistryFile
	err := withFileLock(s.DataDir, func() error {
		var lerr error
		rf, lerr = s.loadUnlocked()
		return lerr
	})
	return rf, err
}

func (s *Store) loadUnlocked() (RegistryFile, error) {
	rf := RegistryFile{Plugins: make(map[string]PluginRecord)}
	b, err := os.ReadFile(s.registryPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rf, nil
		}
		return rf, err
	}
	if len(b) == 0 {
		return rf, nil
	}
	if err := json.Unmarshal(b, &rf); err != nil {
		return rf, fmt.Errorf("parse plugins.json: %w", err)
	}
	if rf.Plugins == nil {
		rf.Plugins = make(map[string]PluginRecord)
	}
	return rf, nil
}

func (s *Store) saveUnlocked(rf RegistryFile) error {
	if err := os.MkdirAll(s.DataDir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.registryPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, s.registryPath())
}

// InstallOrUpdate verifies SHA-256, checks DiffPermissions on updates, backs up to .prev/, and atomically saves.
func (s *Store) InstallOrUpdate(manifest vktypes.PluginManifest, wasmBytes []byte, source, ref string, expectedSHA string, allowPermExpand bool) (PluginRecord, error) {
	if manifest.ID == "" {
		return PluginRecord{}, errors.New("pluginmgr: manifest id is empty")
	}
	if err := VerifySHA256(wasmBytes, expectedSHA); err != nil {
		return PluginRecord{}, err
	}
	manifest.SHA256 = strings.ToLower(strings.TrimSpace(expectedSHA))

	var rec PluginRecord
	err := withFileLock(s.DataDir, func() error {
		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		if old, exists := rf.Plugins[manifest.ID]; exists {
			diff := DiffPermissions(old.Manifest, manifest)
			if diff.Expanded() && !allowPermExpand {
				return fmt.Errorf("pluginmgr: permission expansion blocked (added_hosts=%v, auth_changed=%v, added_cookies=%v)",
					diff.AddedHosts, diff.AuthTypeChanged, diff.AddedCookies)
			}
			// Backup previous generation into .prev/<id>/.
			if err := s.backupPrev(manifest.ID); err != nil {
				return fmt.Errorf("backup previous plugin: %w", err)
			}
		}

		dir := s.PluginDir(manifest.ID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		wasmTmp := filepath.Join(dir, "plugin.wasm.tmp")
		if err := os.WriteFile(wasmTmp, wasmBytes, 0o600); err != nil {
			return err
		}
		if err := os.Rename(wasmTmp, filepath.Join(dir, "plugin.wasm")); err != nil {
			_ = os.Remove(wasmTmp)
			return err
		}
		mb, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return err
		}
		manTmp := filepath.Join(dir, "manifest.json.tmp")
		if err := os.WriteFile(manTmp, mb, 0o600); err != nil {
			return err
		}
		if err := os.Rename(manTmp, filepath.Join(dir, "manifest.json")); err != nil {
			_ = os.Remove(manTmp)
			return err
		}

		now := time.Now().UTC()
		prev, existed := rf.Plugins[manifest.ID]
		rec = PluginRecord{
			ID:          manifest.ID,
			Enabled:     true,
			Source:      source,
			Ref:         ref,
			SHA256:      manifest.SHA256,
			Manifest:    manifest,
			Config:      prev.Config,
			Auth:        prev.Auth,
			InstalledAt: now,
			UpdatedAt:   now,
		}
		if existed && !prev.InstalledAt.IsZero() {
			rec.InstalledAt = prev.InstalledAt
			rec.Enabled = prev.Enabled
		}
		rf.Plugins[manifest.ID] = rec
		return s.saveUnlocked(rf)
	})
	return rec, err
}

func (s *Store) backupPrev(id string) error {
	src := s.PluginDir(id)
	dst := s.prevDir(id)
	if _, err := os.Stat(src); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	_ = os.RemoveAll(dst)
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	for _, name := range []string{"plugin.wasm", "manifest.json"} {
		b, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return err
		}
		if err := os.WriteFile(filepath.Join(dst, name), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// Rollback restores the single-generation .prev/<id>/ backup into plugins/<id>/.
func (s *Store) Rollback(id string) error {
	return withFileLock(s.DataDir, func() error {
		prev := s.prevDir(id)
		cur := s.PluginDir(id)
		wasmB, err := os.ReadFile(filepath.Join(prev, "plugin.wasm"))
		if err != nil {
			return fmt.Errorf("no previous backup for %s: %w", id, err)
		}
		manB, err := os.ReadFile(filepath.Join(prev, "manifest.json"))
		if err != nil {
			return fmt.Errorf("no previous manifest backup for %s: %w", id, err)
		}
		var man vktypes.PluginManifest
		if err := json.Unmarshal(manB, &man); err != nil {
			return err
		}
		if err := os.MkdirAll(cur, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(cur, "plugin.wasm"), wasmB, 0o600); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(cur, "manifest.json"), manB, 0o600); err != nil {
			return err
		}
		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		if rec, ok := rf.Plugins[id]; ok {
			rec.Manifest = man
			rec.SHA256 = ComputeSHA256(wasmB)
			rec.UpdatedAt = time.Now().UTC()
			rf.Plugins[id] = rec
			return s.saveUnlocked(rf)
		}
		return nil
	})
}

// ReadVerifiedWASM reads plugin.wasm and verifies its SHA-256 matches plugins.json before loading.
func (s *Store) ReadVerifiedWASM(id string) ([]byte, vktypes.PluginManifest, error) {
	rf, err := s.Load()
	if err != nil {
		return nil, vktypes.PluginManifest{}, err
	}
	rec, ok := rf.Plugins[id]
	if !ok {
		return nil, vktypes.PluginManifest{}, fmt.Errorf("plugin %q not found", id)
	}
	b, err := os.ReadFile(filepath.Join(s.PluginDir(id), "plugin.wasm"))
	if err != nil {
		return nil, vktypes.PluginManifest{}, err
	}
	if err := VerifySHA256(b, rec.SHA256); err != nil {
		return nil, vktypes.PluginManifest{}, err
	}
	return b, rec.Manifest, nil
}

// SetEnabled toggles a plugin's enabled flag.
func (s *Store) SetEnabled(id string, enabled bool) error {
	return withFileLock(s.DataDir, func() error {
		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		rec, ok := rf.Plugins[id]
		if !ok {
			return fmt.Errorf("plugin %q not found", id)
		}
		rec.Enabled = enabled
		rec.UpdatedAt = time.Now().UTC()
		rf.Plugins[id] = rec
		return s.saveUnlocked(rf)
	})
}

// SetAuth updates stored auth token/cookie string for a plugin.
func (s *Store) SetAuth(id, auth string) error {
	return withFileLock(s.DataDir, func() error {
		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		rec, ok := rf.Plugins[id]
		if !ok {
			return fmt.Errorf("plugin %q not found", id)
		}
		rec.Auth = auth
		rec.UpdatedAt = time.Now().UTC()
		rf.Plugins[id] = rec
		return s.saveUnlocked(rf)
	})
}

// Remove deletes a plugin record and directory.
func (s *Store) Remove(id string) error {
	return withFileLock(s.DataDir, func() error {
		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		if _, ok := rf.Plugins[id]; !ok {
			return fmt.Errorf("plugin %q not found", id)
		}
		delete(rf.Plugins, id)
		if err := os.RemoveAll(s.PluginDir(id)); err != nil {
			return err
		}
		_ = os.RemoveAll(s.prevDir(id))
		return s.saveUnlocked(rf)
	})
}
