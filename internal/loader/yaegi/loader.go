// Package yaegi loads loomos source plugins with Yaegi and bridges their
// lifecycle to cordis-go fibers.
//
// Core plugins are shipped with loomos (usually from an embedded filesystem)
// and receive IDs in the reserved loomos/<name> namespace. Third-party plugins
// are installed into ~/.loomos/plugins/<host>/<org>/<name>/ (or
// ~/.loomos/plugins/local/<name>/) and use their canonical plugin ID.
// Each plugin directory contains a plugin.json manifest and a main.go entry
// file with:
//
//	func Init(api pluginapi.HostAPI) error
//
// Every plugin gets its own Yaegi interpreter with the standard library and
// the generated loomos symbol tables injected. Init runs with panic recovery
// and a timeout, and every registration made through the scoped HostAPI is
// owned by the plugin's cordis-go fiber.
package yaegi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	pathpkg "path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	cordis "github.com/chenjunqian/cordis-go"
	"github.com/traefik/yaegi/interp"
	"github.com/traefik/yaegi/stdlib"

	"loomos/internal/host"
	"loomos/internal/pluginapi"
	"loomos/internal/pluginapi/symbols"
	"loomos/internal/pluginid"
	"loomos/internal/pluginmanifest"
)

// Manifest is the plugin.json format.
type Manifest = pluginmanifest.Manifest

// LoadedPlugin is one plugin loaded into a cordis-go fiber.
type LoadedPlugin struct {
	ID       pluginid.ID
	Name     string // canonical plugin ID
	Dir      string
	Manifest Manifest
	Fiber    *cordis.Fiber
	Interp   *interp.Interpreter

	sourceLabel string
	source      string
}

// Loader loads and unloads source plugins under a cordis root context.
type Loader struct {
	root    *cordis.Context
	host    *host.Host
	timeout time.Duration

	mu     sync.Mutex
	loaded map[string]*LoadedPlugin
}

// New creates a Loader. The root context owns the loaded plugin fibers; the
// host receives all plugin API registrations.
func New(root *cordis.Context, h *host.Host) *Loader {
	return &Loader{
		root:    root,
		host:    h,
		timeout: 5 * time.Second,
		loaded:  map[string]*LoadedPlugin{},
	}
}

// SetTimeout changes the timeout applied to plugin Init calls.
func (l *Loader) SetTimeout(d time.Duration) {
	if d <= 0 {
		d = 5 * time.Second
	}
	l.timeout = d
}

// ReadManifest reads and validates plugin.json in dir.
func ReadManifest(dir string) (Manifest, error) {
	return pluginmanifest.ReadDir(dir)
}

// LoadCorePlugins loads core plugins from a filesystem whose immediate
// subdirectories each contain plugin.json. Their canonical IDs use the
// reserved loomos/<name> namespace.
func (l *Loader) LoadCorePlugins(fsys fs.FS) ([]*LoadedPlugin, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("read core plugins: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Slice(names, func(i, j int) bool {
		si := names[i] == "shell"
		sj := names[j] == "shell"
		if si != sj {
			return si
		}
		return names[i] < names[j]
	})
	loaded := make([]*LoadedPlugin, 0, len(names))
	for _, dirName := range names {
		manifestData, err := fs.ReadFile(fsys, pathpkg.Join(dirName, "plugin.json"))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return loaded, fmt.Errorf("core plugin %s: read plugin.json: %w", dirName, err)
		}
		manifest, err := pluginmanifest.Parse(manifestData)
		if err != nil {
			return loaded, fmt.Errorf("core plugin %s: %w", dirName, err)
		}
		if err := pluginid.ValidateName(manifest.Name); err != nil {
			return loaded, fmt.Errorf("core plugin %s: %w", dirName, err)
		}
		src, err := fs.ReadFile(fsys, pathpkg.Join(dirName, manifest.Entry))
		if err != nil {
			return loaded, fmt.Errorf("core plugin %s: read entry %s: %w", manifest.Name, manifest.Entry, err)
		}
		id := pluginid.Core(manifest.Name)
		lp, err := l.loadPlugin(id, "core:"+dirName, pathpkg.Join("core", dirName), manifest, string(src))
		if err != nil {
			return loaded, err
		}
		loaded = append(loaded, lp)
	}
	return loaded, nil
}

// LoadUserPluginsDir recursively scans a user plugin store for plugin roots.
// Each plugin root is a directory containing plugin.json; its relative slash
// path (for example github.com/acme/weather or local/weather) is its canonical
// plugin ID and must match the manifest name at the last segment.
func (l *Loader) LoadUserPluginsDir(root string) ([]*LoadedPlugin, error) {
	info, err := os.Stat(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat user plugins dir: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("user plugins path %s is not a directory", root)
	}
	if _, err := os.Stat(filepath.Join(root, "plugin.json")); err == nil {
		return nil, fmt.Errorf("user plugin %s: plugin.json must be inside a namespaced directory, e.g. github.com/<org>/<name>/", root)
	}

	var loaded []*LoadedPlugin
	err = filepath.WalkDir(root, func(dir string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() {
			return nil
		}
		if dir == root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		manifestPath := filepath.Join(dir, "plugin.json")
		if st, statErr := os.Stat(manifestPath); statErr != nil || st.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil {
			return err
		}
		idString := filepath.ToSlash(rel)
		id, err := pluginid.Parse(idString)
		if err != nil {
			return fmt.Errorf("user plugin at %s: %w", dir, err)
		}
		if id.Kind == pluginid.KindCore {
			return fmt.Errorf("user plugin at %s: the %q namespace is reserved for core plugins", dir, pluginid.CoreNamespace)
		}
		if err := pluginid.ValidateInstallID(id); err != nil {
			return fmt.Errorf("user plugin at %s: %w", dir, err)
		}
		manifest, err := ReadManifest(dir)
		if err != nil {
			return fmt.Errorf("user plugin %s: %w", idString, err)
		}
		if manifest.Name != id.Name {
			return fmt.Errorf("user plugin at %s: manifest name %q must match directory name %q", dir, manifest.Name, id.Name)
		}
		entryPath := filepath.Join(dir, manifest.Entry)
		src, err := os.ReadFile(entryPath)
		if err != nil {
			return fmt.Errorf("user plugin %s: read entry %s: %w", idString, manifest.Entry, err)
		}
		lp, err := l.loadPlugin(id, "user:"+idString, dir, manifest, string(src))
		if err != nil {
			return err
		}
		loaded = append(loaded, lp)
		return filepath.SkipDir
	})
	if err != nil {
		return loaded, err
	}
	return loaded, nil
}

// LoadDir loads a plugin from an arbitrary local source directory for
// development and tests. It receives the local/<manifest-name> ID.
func (l *Loader) LoadDir(dir string) (*LoadedPlugin, error) {
	cleanDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	manifest, err := ReadManifest(cleanDir)
	if err != nil {
		return nil, err
	}
	if err := pluginid.ValidateName(manifest.Name); err != nil {
		return nil, fmt.Errorf("plugin %s: %w", cleanDir, err)
	}
	src, err := os.ReadFile(filepath.Join(cleanDir, manifest.Entry))
	if err != nil {
		return nil, fmt.Errorf("read plugin %s entry %s: %w", manifest.Name, manifest.Entry, err)
	}
	id := pluginid.Local(manifest.Name)
	return l.loadPlugin(id, "local:"+cleanDir, cleanDir, manifest, string(src))
}

type pluginConfig struct{}

// safeEval isolates Yaegi compile/eval panics so malformed plugin source is
// reported as an error instead of crashing the host.
func safeEval(i *interp.Interpreter, src string) (value reflect.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("interpreter panic: %v", r)
		}
	}()
	return i.Eval(src)
}

func (l *Loader) loadPlugin(id pluginid.ID, sourceLabel, dir string, manifest Manifest, src string) (*LoadedPlugin, error) {
	canonical := id.String()
	if err := l.checkNotLoaded(canonical); err != nil {
		return nil, err
	}

	interpOpts := interp.Options{Env: os.Environ()}
	var pluginLogWriter io.Writer
	if l.host != nil {
		pluginLogWriter = l.host.PluginStandardWriter(canonical)
		interpOpts.Stderr = pluginLogWriter
	}
	interpreter := interp.New(interpOpts)
	if err := interpreter.Use(stdlib.Symbols); err != nil {
		return nil, fmt.Errorf("plugin %s: inject stdlib symbols: %w", canonical, err)
	}
	if pluginLogWriter != nil {
		// Yaegi gives each interpreter a dedicated log.Logger for package-level
		// calls, but leaves log.Default pointing at the host logger. Override
		// Default so log.Default() records are tagged with this plugin too.
		pluginDefault := log.New(pluginLogWriter, "", log.LstdFlags)
		if err := interpreter.Use(map[string]map[string]reflect.Value{
			"log/log": {"Default": reflect.ValueOf(func() *log.Logger { return pluginDefault })},
		}); err != nil {
			return nil, fmt.Errorf("plugin %s: inject log symbols: %w", canonical, err)
		}
	}
	if err := interpreter.Use(symbols.Symbols); err != nil {
		return nil, fmt.Errorf("plugin %s: inject loomos symbols: %w", canonical, err)
	}
	if _, err := safeEval(interpreter, src); err != nil {
		return nil, fmt.Errorf("plugin %s: evaluate %s: %w", canonical, manifest.Entry, err)
	}
	initValue, err := safeEval(interpreter, "Init")
	if err != nil {
		return nil, fmt.Errorf("plugin %s: find Init: %w", canonical, err)
	}
	initFn, ok := initValue.Interface().(func(pluginapi.HostAPI) error)
	if !ok {
		return nil, fmt.Errorf("plugin %s: Init must have signature func(pluginapi.HostAPI) error, got %T",
			canonical, initValue.Interface())
	}

	h := l.host
	loader := l
	var fiber *cordis.Fiber
	definition := cordis.Define[pluginConfig](canonical, func(ctx *cordis.Context, _ pluginConfig) error {
		api := h.Scope(ctx, canonical)
		return loader.invokeInit(ctx, canonical, initFn, api)
	})
	fiber, err = l.root.Load(definition, pluginConfig{})
	if err != nil {
		if fiber != nil {
			fiber.Dispose()
			waitDisposed(fiber, time.Second)
		}
		return nil, fmt.Errorf("plugin %s: init failed: %w", canonical, err)
	}

	lp := &LoadedPlugin{
		ID:          id,
		Name:        canonical,
		Dir:         dir,
		Manifest:    manifest,
		Fiber:       fiber,
		Interp:      interpreter,
		sourceLabel: sourceLabel,
		source:      src,
	}
	l.mu.Lock()
	if _, exists := l.loaded[canonical]; exists {
		l.mu.Unlock()
		fiber.Dispose()
		waitDisposed(fiber, time.Second)
		return nil, fmt.Errorf("plugin %s is already loaded", canonical)
	}
	l.loaded[canonical] = lp
	l.mu.Unlock()
	if l.host != nil {
		l.host.Emit("loomos:plugin.loaded", map[string]any{
			"id":           canonical,
			"name":         manifest.Name,
			"version":      manifest.Version,
			"description":  manifest.Description,
			"display_name": manifest.DisplayName,
		})
	}
	l.log(pluginapi.LogInfo, "plugin loaded", map[string]any{
		"plugin":  canonical,
		"version": manifest.Version,
		"source":  sourceLabel,
	})
	return lp, nil
}

func (l *Loader) checkNotLoaded(canonical string) error {
	l.mu.Lock()
	_, exists := l.loaded[canonical]
	l.mu.Unlock()
	if exists {
		return fmt.Errorf("plugin %s is already loaded", canonical)
	}
	return nil
}

func (l *Loader) invokeInit(ctx *cordis.Context, name string, fn func(pluginapi.HostAPI) error, api pluginapi.HostAPI) error {
	parent := context.Background()
	if ctx != nil {
		parent = ctx.Context()
	}
	callCtx, cancel := context.WithTimeout(parent, l.timeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		var err error
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("panic in plugin %s Init: %v", name, r)
				}
			}()
			err = fn(api)
		}()
		done <- err
	}()
	select {
	case <-callCtx.Done():
		return fmt.Errorf("plugin %s Init timed out: %w", name, callCtx.Err())
	case err := <-done:
		return err
	}
}

// Unload disposes a plugin fiber by canonical ID, or by an unambiguous
// unqualified manifest name. Cordis runs disposers in reverse registration
// order, removing pages, slots, signals, commands and listeners.
func (l *Loader) Unload(name string) error {
	canonical, err := l.resolveLoadedID(name)
	if err != nil {
		return err
	}
	l.mu.Lock()
	lp, ok := l.loaded[canonical]
	if ok {
		delete(l.loaded, canonical)
	}
	l.mu.Unlock()
	if !ok {
		return fmt.Errorf("plugin %s is not loaded", name)
	}
	lp.Fiber.Dispose()
	waitDisposed(lp.Fiber, 2*time.Second)
	if l.host != nil {
		l.host.Emit("loomos:plugin.unloaded", map[string]any{
			"id":   canonical,
			"name": lp.Manifest.Name,
		})
	}
	l.log(pluginapi.LogInfo, "plugin unloaded", map[string]any{"plugin": canonical})
	return nil
}

// Reload disposes and reloads a loaded plugin from its original source.
func (l *Loader) Reload(name string) error {
	canonical, err := l.resolveLoadedID(name)
	if err != nil {
		return err
	}
	l.mu.Lock()
	lp := l.loaded[canonical]
	if lp != nil {
		delete(l.loaded, canonical)
	}
	l.mu.Unlock()
	if lp == nil {
		return fmt.Errorf("plugin %s is not loaded", name)
	}
	lp.Fiber.Dispose()
	waitDisposed(lp.Fiber, 2*time.Second)
	if l.host != nil {
		l.host.Emit("loomos:plugin.unloaded", map[string]any{"id": canonical, "name": lp.Manifest.Name})
	}
	_, err = l.loadPlugin(lp.ID, lp.sourceLabel, lp.Dir, lp.Manifest, lp.source)
	if err != nil {
		l.log(pluginapi.LogError, "plugin reload failed", map[string]any{
			"plugin": canonical,
			"error":  err.Error(),
		})
		return err
	}
	return nil
}

func (l *Loader) log(level pluginapi.LogLevel, message string, fields map[string]any) {
	if l == nil || l.host == nil {
		return
	}
	l.host.Log(level, "loader", message, fields)
}

func (l *Loader) resolveLoadedID(name string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.loaded[name]; ok {
		return name, nil
	}
	var matches []string
	for id, lp := range l.loaded {
		if lp.Manifest.Name == name {
			matches = append(matches, id)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("plugin %s is not loaded", name)
	case 1:
		return matches[0], nil
	default:
		sort.Strings(matches)
		return "", fmt.Errorf("plugin name %q is ambiguous; use one of: %s", name, strings.Join(matches, ", "))
	}
}

func waitDisposed(fiber *cordis.Fiber, timeout time.Duration) {
	if fiber == nil {
		return
	}
	deadline := time.Now().Add(timeout)
	for fiber.State() != cordis.StateDisposed && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
}

// Get returns a loaded plugin by canonical ID or unambiguous manifest name.
func (l *Loader) Get(name string) *LoadedPlugin {
	canonical, err := l.resolveLoadedID(name)
	if err != nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loaded[canonical]
}

// Names returns the canonical IDs of loaded plugins in sorted order.
func (l *Loader) Names() []string {
	l.mu.Lock()
	names := make([]string, 0, len(l.loaded))
	for name := range l.loaded {
		names = append(names, name)
	}
	l.mu.Unlock()
	sort.Strings(names)
	return names
}
