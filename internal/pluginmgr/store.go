package pluginmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/fumayulaa/voicekey-go/internal/vktypes"
	"github.com/fumayulaa/voicekey-go/internal/wasmhost"
)

var (
	ErrOriginMismatch      = errors.New("pluginmgr: cross-origin plugin replacement blocked")
	ErrUnverifiedRollback  = errors.New("pluginmgr: rollback refused due to missing verified backup origin metadata")
)

// ValidatePluginID enforces canonical lowercase single-component plugin identifiers,
// preventing path traversal and case-insensitive filesystem collisions on macOS/Windows.
func ValidatePluginID(id string) error {
	return wasmhost.ValidatePluginID(id)
}

// PluginOrigin is a strongly-typed publisher/source identity constructed at the actual
// acquisition branch (GitHub release downloader vs verified local directory), never guessed
// from ambiguous strings that could collide with local folder names.
type PluginOrigin struct {
	Kind    string `json:"kind"`    // "github" | "local" | "url" | "test"
	Locator string `json:"locator"` // normalized "owner/repo", canonical slash path, or URL
}

func (o PluginOrigin) IsZero() bool {
	return o.Kind == "" || o.Locator == ""
}

func (o PluginOrigin) String() string {
	if o.IsZero() {
		return ""
	}
	return o.Kind + ":" + o.Locator
}

func (o PluginOrigin) Equal(other PluginOrigin) bool {
	return !o.IsZero() && o.Kind == other.Kind && o.Locator == other.Locator
}

// NewGitHubOrigin constructs a verified GitHub repository origin ("owner/repo").
func NewGitHubOrigin(repo string) (PluginOrigin, error) {
	r := strings.ToLower(strings.Trim(strings.TrimSpace(repo), "/"))
	parts := strings.Split(r, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" ||
		parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." ||
		strings.Contains(r, "\\") {
		return PluginOrigin{}, fmt.Errorf("pluginmgr: invalid github owner/repo %q", repo)
	}
	return PluginOrigin{Kind: "github", Locator: parts[0] + "/" + parts[1]}, nil
}

// NewLocalDirOrigin constructs a verified local filesystem directory origin.
func NewLocalDirOrigin(dir string) (PluginOrigin, error) {
	d := strings.TrimSpace(dir)
	if d == "" {
		return PluginOrigin{}, errors.New("pluginmgr: empty local plugin directory")
	}
	abs, err := filepath.Abs(filepath.Clean(d))
	if err != nil {
		return PluginOrigin{}, err
	}
	loc := filepath.ToSlash(abs)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		loc = strings.ToLower(loc)
	}
	return PluginOrigin{Kind: "local", Locator: loc}, nil
}

// ParsePluginOrigin is used only by legacy single-string callers (e.g. unit tests passing
// "local" or "github:owner/repo" when ExplicitOrigin is unset). If source exists as a real
// local directory on disk, it ALWAYS resolves to Kind="local" before checking any URL/prefix.
func ParsePluginOrigin(source, sourceURL string) PluginOrigin {
	s := strings.TrimSpace(source)
	if s == "local" {
		return PluginOrigin{Kind: "test", Locator: "local"}
	}
	if s != "" {
		if st, err := os.Stat(s); err == nil && st.IsDir() {
			if orig, err := NewLocalDirOrigin(s); err == nil {
				return orig
			}
		}
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "github:") {
		if orig, err := NewGitHubOrigin(strings.TrimPrefix(lower, "github:")); err == nil {
			return orig
		}
	}
	if strings.HasPrefix(lower, "https://github.com/") {
		repo := strings.Trim(strings.TrimPrefix(lower, "https://github.com/"), "/")
		parts := strings.Split(repo, "/")
		if len(parts) >= 2 {
			if orig, err := NewGitHubOrigin(parts[0] + "/" + parts[1]); err == nil {
				return orig
			}
		}
	}
	if s != "" {
		if orig, err := NewLocalDirOrigin(s); err == nil {
			return orig
		}
	}
	if u := strings.TrimSpace(sourceURL); u != "" {
		return PluginOrigin{Kind: "url", Locator: strings.ToLower(strings.TrimRight(u, "/"))}
	}
	return PluginOrigin{}
}

// InstallOptions controls permission expansion, cross-origin replacement, and explicit typed origin.
type InstallOptions struct {
	ExplicitOrigin     PluginOrigin
	AllowPermExpand    bool
	AllowOriginReplace bool
}

// PluginRecord stores lifecycle metadata for an installed plugin in <dataDir>/plugins.json.
type PluginRecord struct {
	ID          string                 `json:"id"`
	Enabled     bool                   `json:"enabled"`
	Source      string                 `json:"source,omitempty"`
	OriginInfo  PluginOrigin           `json:"origin_info"`
	Origin      string                 `json:"origin,omitempty"`
	Ref         string                 `json:"ref,omitempty"`
	SHA256      string                 `json:"sha256"`
	Manifest    vktypes.PluginManifest `json:"manifest"`
	Config      map[string]any         `json:"config,omitempty"`
	Auth        string                 `json:"auth,omitempty"`
	InstalledAt time.Time              `json:"installed_at"`
	UpdatedAt   time.Time              `json:"updated_at"`
}

func (r PluginRecord) resolvedOrigin() PluginOrigin {
	if !r.OriginInfo.IsZero() {
		return r.OriginInfo
	}
	if strings.Contains(r.Origin, ":") {
		parts := strings.SplitN(r.Origin, ":", 2)
		if parts[0] != "" && parts[1] != "" {
			return PluginOrigin{Kind: parts[0], Locator: parts[1]}
		}
	}
	return ParsePluginOrigin(r.Source, r.Manifest.SourceURL)
}

type backupMeta struct {
	ID         string       `json:"id"`
	OriginInfo PluginOrigin `json:"origin_info"`
	Source     string       `json:"source,omitempty"`
	Ref        string       `json:"ref,omitempty"`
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

func removeFileFailClosed(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("pluginmgr: failed wiping sensitive state %q: %w", path, err)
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

func (s *Store) PluginDir(id string) string {
	if dir, err := s.pluginDirChecked(id); err == nil {
		return dir
	}
	return filepath.Join(s.DataDir, "plugins", ".invalid")
}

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
	seenFolded := make(map[string]string, len(rf.Plugins))
	for k, rec := range rf.Plugins {
		if err := ValidatePluginID(k); err != nil {
			return RegistryFile{}, fmt.Errorf("unsafe plugin key %q in plugins.json: %w", k, err)
		}
		folded := strings.ToLower(k)
		if prevKey, dup := seenFolded[folded]; dup && prevKey != k {
			return RegistryFile{}, fmt.Errorf("case-colliding plugin keys %q and %q in plugins.json", prevKey, k)
		}
		seenFolded[folded] = k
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

// InstallOrUpdate verifies SHA-256, checks DiffPermissions and typed publisher origin on updates,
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
	newOrigin := opts.ExplicitOrigin
	if newOrigin.IsZero() {
		newOrigin = ParsePluginOrigin(source, manifest.SourceURL)
	}
	if newOrigin.IsZero() {
		return PluginRecord{}, errors.New("pluginmgr: non-empty verifiable plugin source origin is required")
	}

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
			oldOrigin := old.resolvedOrigin()
			// Fail-closed if existing record has unknown/missing origin unless explicit replacement is forced.
			originChanged := oldOrigin.IsZero() || !oldOrigin.Equal(newOrigin)
			if originChanged && !opts.AllowOriginReplace {
				return fmt.Errorf("%w: plugin %q already installed from %s (new source %s); remove first or pass --force-replace-origin",
					ErrOriginMismatch, manifest.ID, oldOrigin.String(), newOrigin.String())
			}

			diff := DiffPermissions(old.Manifest, manifest)
			if diff.Expanded() && !opts.AllowPermExpand {
				return fmt.Errorf("pluginmgr: permission expansion blocked (added_hosts=%v, auth_changed=%v, added_cookies=%v)",
					diff.AddedHosts, diff.AuthTypeChanged, diff.AddedCookies)
			}
			if err := s.backupPrev(manifest.ID, old); err != nil {
				return fmt.Errorf("backup previous plugin: %w", err)
			}

			if originChanged || diff.AuthTypeChanged {
				if err := removeFileFailClosed(filepath.Join(dir, "kv.json")); err != nil {
					return err
				}
				inheritedConfig = nil
				inheritedAuth = ""
			} else {
				inheritedConfig = old.Config
				inheritedAuth = old.Auth
			}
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
			Source:      newOrigin.String(),
			OriginInfo:  newOrigin,
			Origin:      newOrigin.String(),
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

func (s *Store) backupPrev(id string, oldRec PluginRecord) error {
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
	meta := backupMeta{
		ID:         id,
		OriginInfo: oldRec.resolvedOrigin(),
		Source:     oldRec.Source,
		Ref:        oldRec.Ref,
	}
	mb, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dst, "origin.json"), mb, 0o600)
}

// Rollback restores the single-generation .prev/<id>/ backup into plugins/<id>/.
// Fail-closed: if .prev/<id>/origin.json is missing or lacks a verified OriginInfo, Rollback
// refuses to restore so legacy unverified backups never inherit the current publisher identity.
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

		metaB, err := os.ReadFile(filepath.Join(prev, "origin.json"))
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUnverifiedRollback, err)
		}
		var meta backupMeta
		if err := json.Unmarshal(metaB, &meta); err != nil || meta.OriginInfo.IsZero() || meta.ID != id {
			return ErrUnverifiedRollback
		}

		rf, err := s.loadUnlocked()
		if err != nil {
			return err
		}
		curRec, hasRec := rf.Plugins[id]
		if hasRec {
			curOrigin := curRec.resolvedOrigin()
			crossOrigin := !meta.OriginInfo.Equal(curOrigin)
			authChanged := !strings.EqualFold(man.Auth.Type, curRec.Manifest.Auth.Type)
			if crossOrigin || authChanged {
				if err := removeFileFailClosed(filepath.Join(cur, "kv.json")); err != nil {
					return err
				}
				curRec.Auth = ""
				curRec.Config = nil
			}
			curRec.OriginInfo = meta.OriginInfo
			curRec.Origin = meta.OriginInfo.String()
			curRec.Source = meta.OriginInfo.String()
			if meta.Ref != "" {
				curRec.Ref = meta.Ref
			}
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
		if hasRec {
			curRec.Manifest = man
			curRec.SHA256 = ComputeSHA256(wasmB)
			curRec.UpdatedAt = time.Now().UTC()
			rf.Plugins[id] = curRec
			return s.saveUnlocked(rf)
		}
		return nil
	})
}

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
