// Package pluginmgr installs, updates, uninstalls and lists third-party
// loomos plugins in the user plugin store (~/.loomos/plugins by default).
package pluginmgr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"loomos/internal/pluginid"
	"loomos/internal/pluginmanifest"
)

const registryFileName = "installed.json"

// Record describes one installed third-party plugin.
type Record struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Version     string    `json:"version,omitempty"`
	Host        string    `json:"host,omitempty"`
	Org         string    `json:"org,omitempty"`
	Source      string    `json:"source"`
	Ref         string    `json:"ref,omitempty"`
	Commit      string    `json:"commit,omitempty"`
	Local       bool      `json:"local,omitempty"`
	InstalledAt time.Time `json:"installed_at"`
}

type registryFile struct {
	Plugins map[string]Record `json:"plugins"`
}

// Manager manages the user plugin store rooted at Root (~/.loomos).
type Manager struct {
	Root         string
	PluginsDir   string
	RegistryPath string
}

// DefaultRoot returns LOOMOS_HOME when set, otherwise ~/.loomos.
func DefaultRoot() (string, error) {
	if env := strings.TrimSpace(os.Getenv("LOOMOS_HOME")); env != "" {
		return filepath.Abs(env)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home: %w", err)
	}
	return filepath.Join(home, ".loomos"), nil
}

// New creates a Manager rooted at root.
func New(root string) *Manager {
	abs, err := filepath.Abs(root)
	if err == nil {
		root = abs
	}
	return &Manager{
		Root:         root,
		PluginsDir:   filepath.Join(root, "plugins"),
		RegistryPath: filepath.Join(root, registryFileName),
	}
}

// PluginDir returns the install directory for id.
func (m *Manager) PluginDir(id pluginid.ID) (string, error) {
	if id.Kind == pluginid.KindCore {
		return "", fmt.Errorf("plugin %s is a core plugin and has no user install directory", id.String())
	}
	if err := pluginid.ValidateInstallID(id); err != nil {
		return "", err
	}
	target := filepath.Join(m.PluginsDir, id.RelPath())
	rel, err := filepath.Rel(m.PluginsDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("plugin path for %s escapes the plugin store", id.String())
	}
	return target, nil
}

// List returns installed plugin records sorted by canonical ID.
func (m *Manager) List() ([]Record, error) {
	reg, err := m.readRegistry()
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(reg.Plugins))
	for _, rec := range reg.Plugins {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Uninstall removes a plugin directory and its registry record.
func (m *Manager) Uninstall(idString string) error {
	id, err := pluginid.Parse(idString)
	if err != nil {
		return err
	}
	if id.Kind == pluginid.KindCore {
		return fmt.Errorf("plugin %s is a core plugin and cannot be uninstalled", id.String())
	}
	target, err := m.PluginDir(id)
	if err != nil {
		return err
	}
	reg, err := m.readRegistry()
	if err != nil {
		return err
	}
	_, inRegistry := reg.Plugins[id.String()]
	_, statErr := os.Stat(target)
	dirExists := statErr == nil
	if !inRegistry && !dirExists {
		return fmt.Errorf("plugin %s is not installed", id.String())
	}
	if dirExists {
		if err := os.RemoveAll(target); err != nil {
			return fmt.Errorf("remove plugin directory: %w", err)
		}
		m.pruneEmptyParents(filepath.Dir(target))
	}
	if inRegistry {
		delete(reg.Plugins, id.String())
		if err := m.writeRegistry(reg); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) pruneEmptyParents(dir string) {
	for dir != m.PluginsDir && dir != m.Root && dir != "." && dir != string(filepath.Separator) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func (m *Manager) readRegistry() (registryFile, error) {
	reg := registryFile{Plugins: map[string]Record{}}
	data, err := os.ReadFile(m.RegistryPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return reg, nil
		}
		return registryFile{}, fmt.Errorf("read %s: %w", m.RegistryPath, err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return reg, nil
	}
	if err := json.Unmarshal(data, &reg); err != nil {
		return registryFile{}, fmt.Errorf("parse %s: %w", m.RegistryPath, err)
	}
	if reg.Plugins == nil {
		reg.Plugins = map[string]Record{}
	}
	return reg, nil
}

func (m *Manager) writeRegistry(reg registryFile) error {
	if err := os.MkdirAll(m.Root, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", m.Root, err)
	}
	data, err := json.MarshalIndent(reg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(m.Root, ".installed-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, m.RegistryPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (m *Manager) readManifest(dir string) (pluginmanifest.Manifest, error) {
	manifest, err := pluginmanifest.ReadDir(dir)
	if err != nil {
		return pluginmanifest.Manifest{}, err
	}
	if err := pluginid.ValidateName(manifest.Name); err != nil {
		return pluginmanifest.Manifest{}, err
	}
	entry := filepath.Join(dir, manifest.Entry)
	st, err := os.Stat(entry)
	if err != nil || st.IsDir() {
		if err == nil {
			err = fmt.Errorf("%s is a directory", manifest.Entry)
		}
		return pluginmanifest.Manifest{}, fmt.Errorf("plugin entry %s: %w", manifest.Entry, err)
	}
	return manifest, nil
}

func (m *Manager) checkAvailable(id pluginid.ID, reg registryFile, replace bool) error {
	if _, exists := reg.Plugins[id.String()]; exists && !replace {
		return fmt.Errorf("plugin %s is already installed", id.String())
	}
	target, err := m.PluginDir(id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(target); err == nil && !replace {
		return fmt.Errorf("plugin directory %s already exists", target)
	}
	return nil
}

// installStaged copies src into a staging directory in the plugin store,
// moves it into the plugin's final directory, and records metadata.
func (m *Manager) installStaged(id pluginid.ID, srcDir string, record Record, reg registryFile, replace bool) (Record, error) {
	target, err := m.PluginDir(id)
	if err != nil {
		return Record{}, err
	}
	if err := os.MkdirAll(m.PluginsDir, 0o755); err != nil {
		return Record{}, fmt.Errorf("create plugin store: %w", err)
	}
	staging, err := os.MkdirTemp(m.PluginsDir, ".install-*")
	if err != nil {
		return Record{}, err
	}
	stagingInUse := true
	defer func() {
		if stagingInUse {
			_ = os.RemoveAll(staging)
		}
	}()
	if err := copyTree(staging, srcDir); err != nil {
		return Record{}, err
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return Record{}, err
	}

	var backup string
	if _, err := os.Stat(target); err == nil {
		if !replace {
			return Record{}, fmt.Errorf("plugin directory %s already exists", target)
		}
		backup = target + ".backup-" + fmt.Sprintf("%d", time.Now().UnixNano())
		if err := os.Rename(target, backup); err != nil {
			return Record{}, fmt.Errorf("backup existing plugin: %w", err)
		}
	}
	if err := os.Rename(staging, target); err != nil {
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		return Record{}, fmt.Errorf("move plugin into place: %w", err)
	}
	stagingInUse = false

	record.ID = id.String()
	record.Name = id.Name
	if record.InstalledAt.IsZero() {
		record.InstalledAt = time.Now().UTC()
	}
	reg.Plugins[id.String()] = record
	if err := m.writeRegistry(reg); err != nil {
		// Roll back the installed directory so the store stays consistent.
		_ = os.RemoveAll(target)
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		return Record{}, err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return record, nil
}

func copyTree(dst, src string) error {
	src = filepath.Clean(src)
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == ".hg" || d.Name() == ".svn") {
			return filepath.SkipDir
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			return fmt.Errorf("plugin contains unsupported symlink: %s", rel)
		case d.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		case info.Mode().IsRegular():
			return copyFile(target, path, info.Mode().Perm())
		default:
			return fmt.Errorf("plugin contains unsupported file type: %s", rel)
		}
	})
}

func copyFile(dst, src string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := out.ReadFrom(in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
