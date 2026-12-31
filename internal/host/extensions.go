package host

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"loomos/internal/pluginapi"
)

// RegisteredAdapter is a snapshot of one adapter registered by a plugin.
type RegisteredAdapter struct {
	Desc    pluginapi.AgentAdapterDescriptor
	Adapter pluginapi.AgentAdapter
	Plugin  string
}

type adapterEntry struct {
	desc    pluginapi.AgentAdapterDescriptor
	adapter pluginapi.AgentAdapter
	plugin  string
}

func (h *Host) addAdapter(entry *adapterEntry) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if entry.desc.ID == "" {
		return false
	}
	if _, exists := h.adapters[entry.desc.ID]; exists {
		return false
	}
	h.adapters[entry.desc.ID] = entry
	return true
}

func (h *Host) removeAdapter(id string, entry *adapterEntry) bool {
	h.mu.Lock()
	current, exists := h.adapters[id]
	if !exists || current != entry {
		h.mu.Unlock()
		return false
	}
	delete(h.adapters, id)
	h.mu.Unlock()
	h.logDispose("adapter:" + id)
	return true
}

// AgentAdapters returns a deterministic snapshot of registered adapters.
func (h *Host) AgentAdapters() []RegisteredAdapter {
	h.mu.RLock()
	out := make([]RegisteredAdapter, 0, len(h.adapters))
	for _, e := range h.adapters {
		out = append(out, RegisteredAdapter{Desc: e.desc, Adapter: e.adapter, Plugin: e.plugin})
	}
	h.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Desc.ID < out[j].Desc.ID })
	return out
}

// AgentAdapterByID returns a registered adapter by descriptor ID.
func (h *Host) AgentAdapterByID(id string) (RegisteredAdapter, bool) {
	h.mu.RLock()
	e, ok := h.adapters[id]
	h.mu.RUnlock()
	if !ok {
		return RegisteredAdapter{}, false
	}
	return RegisteredAdapter{Desc: e.desc, Adapter: e.adapter, Plugin: e.plugin}, true
}

type controllerEntry struct {
	adapterID  string
	controller pluginapi.AgentController
	plugin     string
}

func (h *Host) addController(entry *controllerEntry) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if entry.adapterID == "" || entry.controller == nil {
		return false
	}
	if _, exists := h.controllers[entry.adapterID]; exists {
		return false
	}
	h.controllers[entry.adapterID] = entry
	return true
}

func (h *Host) removeController(adapterID string, entry *controllerEntry) bool {
	h.mu.Lock()
	current, exists := h.controllers[adapterID]
	if !exists || current != entry {
		h.mu.Unlock()
		return false
	}
	delete(h.controllers, adapterID)
	h.mu.Unlock()
	h.logDispose("controller:" + adapterID)
	return true
}

// AgentControllerByID returns the optional controller registered for adapterID.
func (h *Host) AgentControllerByID(adapterID string) (pluginapi.AgentController, bool) {
	h.mu.RLock()
	entry, ok := h.controllers[adapterID]
	h.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return entry.controller, true
}

type middlewareEntry struct {
	priority int
	seq      uint64
	plugin   string
	hooks    pluginapi.AgentMiddleware
}

func (h *Host) addAgentMiddleware(entry *middlewareEntry) {
	h.mu.Lock()
	entry.seq = h.nextSeqID
	h.nextSeqID++
	h.middlewares = append(h.middlewares, entry)
	h.mu.Unlock()
}

func (h *Host) removeAgentMiddleware(entry *middlewareEntry) bool {
	h.mu.Lock()
	idx := -1
	for i, e := range h.middlewares {
		if e == entry {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return false
	}
	h.middlewares = append(h.middlewares[:idx], h.middlewares[idx+1:]...)
	h.mu.Unlock()
	h.logDispose("middleware")
	return true
}

// AgentMiddlewares returns middleware hooks sorted by ascending priority.
func (h *Host) AgentMiddlewares() []pluginapi.AgentMiddleware {
	h.mu.RLock()
	entries := append([]*middlewareEntry(nil), h.middlewares...)
	h.mu.RUnlock()
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].priority != entries[j].priority {
			return entries[i].priority < entries[j].priority
		}
		return entries[i].seq < entries[j].seq
	})
	out := make([]pluginapi.AgentMiddleware, len(entries))
	for i, e := range entries {
		out[i] = e.hooks
	}
	return out
}

type storeProviderEntry struct {
	priority int
	seq      uint64
	plugin   string
	provider pluginapi.SessionStoreProvider
}

type searchProviderEntry struct {
	priority int
	seq      uint64
	plugin   string
	provider pluginapi.SessionSearchProvider
}

func (h *Host) addStoreProvider(entry *storeProviderEntry) {
	h.mu.Lock()
	entry.seq = h.nextSeqID
	h.nextSeqID++
	h.storeProviders = append(h.storeProviders, entry)
	h.mu.Unlock()
}

func (h *Host) removeStoreProvider(entry *storeProviderEntry) bool {
	h.mu.Lock()
	idx := -1
	for i, e := range h.storeProviders {
		if e == entry {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return false
	}
	h.storeProviders = append(h.storeProviders[:idx], h.storeProviders[idx+1:]...)
	h.mu.Unlock()
	h.logDispose("sessionstore")
	return true
}

// SessionStoreProvider returns the highest-priority registered provider, or
// nil when the host default local store should be used.
func (h *Host) SessionStoreProvider() pluginapi.SessionStoreProvider {
	h.mu.RLock()
	entries := append([]*storeProviderEntry(nil), h.storeProviders...)
	h.mu.RUnlock()
	if len(entries) == 0 {
		return nil
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].priority != entries[j].priority {
			return entries[i].priority > entries[j].priority
		}
		return entries[i].seq > entries[j].seq
	})
	return entries[0].provider
}

func (h *Host) addSearchProvider(entry *searchProviderEntry) {
	h.mu.Lock()
	entry.seq = h.nextSeqID
	h.nextSeqID++
	h.searchProviders = append(h.searchProviders, entry)
	h.mu.Unlock()
}

func (h *Host) removeSearchProvider(entry *searchProviderEntry) bool {
	h.mu.Lock()
	idx := -1
	for i, e := range h.searchProviders {
		if e == entry {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return false
	}
	h.searchProviders = append(h.searchProviders[:idx], h.searchProviders[idx+1:]...)
	h.mu.Unlock()
	h.logDispose("sessionsearch")
	return true
}

// SessionSearchProvider returns the highest-priority registered search
// provider, or nil for the default substring search.
func (h *Host) SessionSearchProvider() pluginapi.SessionSearchProvider {
	h.mu.RLock()
	entries := append([]*searchProviderEntry(nil), h.searchProviders...)
	h.mu.RUnlock()
	if len(entries) == 0 {
		return nil
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].priority != entries[j].priority {
			return entries[i].priority > entries[j].priority
		}
		return entries[i].seq > entries[j].seq
	})
	return entries[0].provider
}

type commandMiddlewareEntry struct {
	pattern  string
	priority int
	seq      uint64
	plugin   string
	before   pluginapi.CommandBeforeFunc
	after    pluginapi.CommandAfterFunc
}

func (h *Host) addCommandMiddleware(entry *commandMiddlewareEntry) {
	h.mu.Lock()
	entry.seq = h.nextSeqID
	h.nextSeqID++
	h.commandMW = append(h.commandMW, entry)
	h.mu.Unlock()
}

func (h *Host) removeCommandMiddleware(entry *commandMiddlewareEntry) bool {
	h.mu.Lock()
	idx := -1
	for i, e := range h.commandMW {
		if e == entry {
			idx = i
			break
		}
	}
	if idx < 0 {
		h.mu.Unlock()
		return false
	}
	h.commandMW = append(h.commandMW[:idx], h.commandMW[idx+1:]...)
	h.mu.Unlock()
	h.logDispose("commandmw:" + entry.pattern)
	return true
}

// EnsureSignal returns the named signal, creating it as a host-owned signal if
// it does not exist yet.
func (h *Host) EnsureSignal(name string, initial any) pluginapi.Signal {
	h.mu.Lock()
	if sig, ok := h.signals[name]; ok {
		h.mu.Unlock()
		return sig
	}
	sig := &signalImpl{host: h, name: name, value: initial}
	h.signals[name] = sig
	h.bumpStructureLocked()
	h.mu.Unlock()
	return sig
}

// SetSignalValueIfExists updates a signal when it is registered. It returns
// true when the signal existed.
func (h *Host) SetSignalValueIfExists(name string, v any) bool {
	h.mu.RLock()
	sig, ok := h.signals[name]
	h.mu.RUnlock()
	if !ok {
		return false
	}
	sig.Set(v)
	return true
}

// RegisterCommand registers a host-owned command outside any plugin scope.
// The returned disposer removes it.
func (h *Host) RegisterCommand(name string, handler pluginapi.CommandHandler) pluginapi.Disposer {
	if name == "" || handler == nil {
		return func() {}
	}
	entry := &commandEntry{name: name, plugin: "host", handler: handler}
	if !h.addCommand(entry) {
		return func() {}
	}
	var once sync.Once
	return func() {
		once.Do(func() { h.removeCommand(name, entry) })
	}
}

// SetFolderPicker installs the native folder chooser used by PickFolder.
func (h *Host) SetFolderPicker(picker FolderPicker) {
	h.mu.Lock()
	h.folderPicker = picker
	h.mu.Unlock()
}

// PickFolder opens the configured native folder chooser. It returns
// ("", false, err) when no picker is installed or the picker fails.
func (h *Host) PickFolder(ctx context.Context, title, defaultPath string) (string, bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.RLock()
	picker := h.folderPicker
	h.mu.RUnlock()
	if picker == nil {
		return "", false, fmt.Errorf("native folder picker is not available")
	}
	return picker(ctx, title, defaultPath)
}

// SetFilePicker installs the native file chooser used by PickFiles.
func (h *Host) SetFilePicker(picker FilePicker) {
	h.mu.Lock()
	h.filePicker = picker
	h.mu.Unlock()
}

// PickFiles opens the configured native file chooser. It returns an error
// when no picker is installed or the picker fails.
func (h *Host) PickFiles(ctx context.Context, title string, multiple bool) ([]string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.RLock()
	picker := h.filePicker
	h.mu.RUnlock()
	if picker == nil {
		return nil, fmt.Errorf("native file picker is not available")
	}
	paths, err := picker(ctx, title, multiple)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(paths))
	for _, path := range paths {
		if strings.TrimSpace(path) != "" {
			out = append(out, path)
		}
	}
	return out, nil
}

// PathOpener opens a local file or folder with the system default handler.
type PathOpener func(path string) error

// SetPathOpener installs the native path opener used by HostAPI.OpenPath.
func (h *Host) SetPathOpener(opener PathOpener) {
	h.mu.Lock()
	h.pathOpener = opener
	h.mu.Unlock()
}

// OpenPath opens a local file or folder with the configured native opener.
func (h *Host) OpenPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return fmt.Errorf("path must not be empty")
	}
	if strings.ContainsAny(path, "\r\n\x00") {
		return fmt.Errorf("path contains invalid control characters")
	}
	h.mu.RLock()
	opener := h.pathOpener
	h.mu.RUnlock()
	if opener == nil {
		return fmt.Errorf("path opener is not available")
	}
	return opener(path)
}

// SetClipboardWriter installs the host clipboard writer used by WriteClipboard.
func (h *Host) SetClipboardWriter(writer func(string) error) {
	h.mu.Lock()
	h.clipboardWriter = writer
	h.mu.Unlock()
}

// WriteClipboard copies text to the host system clipboard.
func (h *Host) WriteClipboard(text string) error {
	h.mu.RLock()
	writer := h.clipboardWriter
	h.mu.RUnlock()
	if writer == nil {
		return fmt.Errorf("clipboard is not available")
	}
	return writer(text)
}

// SetStateRoot configures the root directory used by scoped KV stores.
func (h *Host) SetStateRoot(root string) {
	h.mu.Lock()
	h.stateRoot = root
	h.mu.Unlock()
}

// StateRoot returns the configured root directory used for plugin state.
func (h *Host) StateRoot() string {
	h.mu.RLock()
	root := h.stateRoot
	h.mu.RUnlock()
	return root
}
