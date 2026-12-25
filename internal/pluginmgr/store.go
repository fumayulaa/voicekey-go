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
	"github.com/fumayulaa/voicekey-go/internal/wasmhost"
)

var (
	ErrOriginMismatch = errors.New("pluginmgr: cross-origin plugin replacement blocked")
)

// ValidatePluginID enforces safe single-component plugin identifiers and blocks traversal.
func ValidatePluginID(id string) error {
	return wasmhost.ValidatePluginID(id)
}

// NormalizePluginOrigin canonicalizes a plugin's installation source/publisher identity
// so cross-origin replacements with the same manifest ID can be detected reliably.
func NormalizePluginOrigin(source, sourceURL string) string {
	s := strings.TrimSpace(source)
	if strings.HasPrefix(strings.ToLower(s), "github:") {
		return "github:" + strings.ToLower(strings.TrimPrefix(strings.ToLower(s), "github:"))
	}
	if strings.HasPrefix(strings.ToLower(s), "https://github.com/") {
		repo := strings.Trim(strings.TrimPrefix(strings.ToLower(s), "https://github.com/"), "/")
		parts := strings.Split(repo, "/")
		if len(parts) >= 2 {
			return "github:" + parts[0] + "/" + parts[1]
		}
	}
	if s != "" && !filepath.IsAbs(s) && !strings.HasPrefix(s, ".") && strings.Count(s, "/") == 1 && !strings.Contains(s, "\\") {
		if st, err := os.Stat(s); err != nil || !st.IsDir() {
			return "github:" + strings.ToLower(s)
		}
	}
	if s != "" && s != "local" && s != "update" {
		if abs, err := filepath.Abs(filepath.Clean(s)); err == nil {
			return "local:" + abs
		}
		return "source:" + s
	}
	if u := strings.TrimSpace(sourceURL); u != "" {
		return "url:" + strings.ToLower(strings.TrimRight(u, "/"))
	}
	if s != "" {
		return "source:" + s
	}
	return "unknown"
}

// InstallOptions controls permission expansion and cross-origin replacement policies.
type InstallOptions struct {
	AllowPermExpand    bool
	AllowOriginReplace bool
}

// PluginRecord stores lifecycle metadata for an installed plugin in <dataDir>/plugins.json.
type PluginRecord struct {
	ID          string                 `json:"id"`
	Enabled     bool                   `json:"enabled"`
	Source      string                 `json:"source,omitempty"`
	Origin      string                 `json:"origin,omitempty"`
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

func (s *Store) pluginsRoot() string {
	return filepath.Join(s.DataDir, "plugins")
}

func (s *Store) prevRoot() string {
	return filepath.Join(s.DataDir, "plugins", ".prev")
}

func (s *Store) pluginDirChecked(id string) (string, error) {
	if err := ValidatePluginID(id); err != nil {
		return "", err
	}
	return wasmhost.ContainedJoin(s.pluginsRoot(), id)
}

func (s *Store) prevDirChecked(id string) (string, error) {
	if err := ValidatePluginID(id); err != nil {
		return "", err
	}
	return wasmhost.ContainedJoin(s.prevRoot(), id)
}

// PluginDir returns <dataDir>/plugins/<id> when id is valid; if id is unsafe, returns an
// unresolvable quarantined path under <dataDir>/plugins/.invalid to prevent misuse.
func (s *Store) PluginDir(id string) string {
	if dir, err := s.pluginDirChecked(id); err == nil {
		return dir
	}
	return filepath.Join(s.DataDir, "plugins", ".invalid")
}

// Load reads <dataDir>/plugins.json under the cross-process lock and rejects unsafe records.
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
	for k, rec := range rf.Plugins {
		if err := ValidatePluginID(k); err != nil {
			return RegistryFile{}, fmt.Errorf("unsafe plugin key %q in plugins.json: %w", k, err)
		}
		if rec.ID != "" && rec.ID != k {
			return RegistryFile{}, fmt.Errorf("mismatched plugin record id %q for key %q", rec.ID, k)
		}
		if rec.Manifest.ID != "" && rec.Manifest.ID != k {
			return RegistryFile{}, fmt.Errorf("mismatched manifest id %q for key %q", rec.Manifest.ID, k)
		}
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

// InstallOrUpdate verifies SHA-256, checks DiffPermissions and publisher origin on updates,
// backs up to .prev/, and atomically saves. Cross-origin replacements are rejected by default.
func (s *Store) InstallOrUpdate(manifest vktypes.PluginManifest, wasmBytes []byte, source, ref string, expectedSHA string, allowPermExpand bool) (PluginRecord, error) {
	return s.InstallOrUpdateWithOptions(manifest, wasmBytes, source, ref, expectedSHA, InstallOptions{
		AllowPermExpand:    allowPermExpand,
		AllowOriginReplace: false,
	})
}

// InstallOrUpdateWithOptions installs or updates a plugin with explicit permission and origin controls.
func (s *Store) InstallOrUpdateWithOptions(manifest vktypes.PluginManifest, wasmBytes []byte, source, ref string, expectedSHA string, opts InstallOptions) (PluginRecord, error) {
	if err := ValidatePluginID(manifest.ID); err != nil {
		return PluginRecord{}, err
	}
	dir, err := s.pluginDirChecked(manifest.ID)
	if err != nil {
		return PluginRecord{}, err
	}
	if err := VerifySHA256(wasmBytes, expectedSHA); err != nil {
		return PluginRecord{}, err
	}
	manifest.SHA256 = strings.ToLower(strings.TrimSpace(expectedSHA))
	newOrigin := NormalizePluginOrigin(source, manifest.SourceURL)

	var rec PluginRecord
	err = withFileLock(s.DataDir, func() error {
		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		var inheritedConfig map[string]any
		var inheritedAuth string
		installedAt := time.Now().UTC()
		enabled := true

		if old, exists := rf.Plugins[manifest.ID]; exists {
			oldOrigin := old.Origin
			if oldOrigin == "" {
				oldOrigin = NormalizePluginOrigin(old.Source, old.Manifest.SourceURL)
			}
			// An explicit "update" invocation from the same workspace keeps the existing origin
			// only when source is "update"; otherwise cross-origin replacements are rejected unless forced.
			effectiveNewOrigin := newOrigin
			if source == "update" && oldOrigin != "" {
				effectiveNewOrigin = oldOrigin
			}
			originChanged := oldOrigin != "" && oldOrigin != "unknown" && effectiveNewOrigin != oldOrigin
			if originChanged && !opts.AllowOriginReplace {
				return fmt.Errorf("%w: plugin %q already installed from %s (new source %s); remove first or pass --force-replace-origin",
					ErrOriginMismatch, manifest.ID, oldOrigin, effectiveNewOrigin)
			}

			diff := DiffPermissions(old.Manifest, manifest)
			if diff.Expanded() && !opts.AllowPermExpand {
				return fmt.Errorf("pluginmgr: permission expansion blocked (added_hosts=%v, auth_changed=%v, added_cookies=%v)",
					diff.AddedHosts, diff.AuthTypeChanged, diff.AddedCookies)
			}
			if err := s.backupPrev(manifest.ID); err != nil {
				return fmt.Errorf("backup previous plugin: %w", err)
			}

			if originChanged || diff.AuthTypeChanged {
				// Never let a new publisher or changed auth scheme inherit old credentials, config, or KV data.
				inheritedConfig = nil
				inheritedAuth = ""
				_ = os.Remove(filepath.Join(dir, "kv.json"))
			} else {
				inheritedConfig = old.Config
				inheritedAuth = old.Auth
			}
			newOrigin = effectiveNewOrigin
			if !old.InstalledAt.IsZero() {
				installedAt = old.InstalledAt
			}
			enabled = old.Enabled
		}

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
		rec = PluginRecord{
			ID:          manifest.ID,
			Enabled:     enabled,
			Source:      source,
			Origin:      newOrigin,
			Ref:         ref,
			SHA256:      manifest.SHA256,
			Manifest:    manifest,
			Config:      inheritedConfig,
			Auth:        inheritedAuth,
			InstalledAt: installedAt,
			UpdatedAt:   now,
		}
		rf.Plugins[manifest.ID] = rec
		return s.saveUnlocked(rf)
	})
	return rec, err
}

func (s *Store) backupPrev(id string) error {
	src, err := s.pluginDirChecked(id)
	if err != nil {
		return err
	}
	dst, err := s.prevDirChecked(id)
	if err != nil {
		return err
	}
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
	prev, err := s.prevDirChecked(id)
	if err != nil {
		return err
	}
	cur, err := s.pluginDirChecked(id)
	if err != nil {
		return err
	}
	return withFileLock(s.DataDir, func() error {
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
		if man.ID != id {
			return fmt.Errorf("backup manifest id %q does not match %q", man.ID, id)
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
	dir, err := s.pluginDirChecked(id)
	if err != nil {
		return nil, vktypes.PluginManifest{}, err
	}
	rf, err := s.Load()
	if err != nil {
		return nil, vktypes.PluginManifest{}, err
	}
	rec, ok := rf.Plugins[id]
	if !ok {
		return nil, vktypes.PluginManifest{}, fmt.Errorf("plugin %q not found", id)
	}
	b, err := os.ReadFile(filepath.Join(dir, "plugin.wasm"))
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
	if err := ValidatePluginID(id); err != nil {
		return err
	}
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
	if err := ValidatePluginID(id); err != nil {
		return err
	}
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

// Remove deletes a plugin record and directory strictly under <dataDir>/plugins/.
func (s *Store) Remove(id string) error {
	dir, err := s.pluginDirChecked(id)
	if err != nil {
		return err
	}
	prev, err := s.prevDirChecked(id)
	if err != nil {
		return err
	}
	return withFileLock(s.DataDir, func() error {
		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		if _, ok := rf.Plugins[id]; !ok {
			return fmt.Errorf("plugin %q not found", id)
		}
		delete(rf.Plugins, id)
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
		_ = os.RemoveAll(prev)
		return s.saveUnlocked(rf)
	})
}
