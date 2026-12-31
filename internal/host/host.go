// Package host implements the loomos host registry and the cordis-scoped
// pluginapi.HostAPI implementation.
//
// The host stores pages, slot contributions, signals, commands and event
// listeners. Every registration is bound to the plugin's cordis-go context so
// that unloading a plugin removes its resources in reverse registration order.
package host

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"loomos/internal/logging"
	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

// FolderPicker opens the host's native folder chooser. It returns the selected
// folder path and true, or an empty path and false when the user cancels.
type FolderPicker func(ctx context.Context, title, defaultPath string) (string, bool, error)

// FilePicker opens the host's native file chooser. It returns the selected
// file paths, or an empty slice when the user cancels.
type FilePicker func(ctx context.Context, title string, multiple bool) ([]string, error)

// Host is the application-wide registry shared by plugins and the renderer.
type Host struct {
	mu               sync.RWMutex
	pages            map[string]*pageEntry
	slots            map[string][]*slotEntry
	signals          map[string]*signalImpl
	commands         map[string]*commandEntry
	commandMW        []*commandMiddlewareEntry
	listeners        map[string]map[uint64]*listenerEntry
	adapters         map[string]*adapterEntry
	controllers      map[string]*controllerEntry
	middlewares      []*middlewareEntry
	storeProviders   []*storeProviderEntry
	searchProviders  []*searchProviderEntry
	currentPage      string
	structureVersion uint64
	nextSeqID        uint64
	callTimeout      time.Duration
	onChange         func()
	debugDispose     func(string)
	stateRoot        string
	logger           *logging.Logger
	folderPicker     FolderPicker
	filePicker       FilePicker
	clipboardWriter  func(string) error
	windowCtl        WindowController
	windows          map[windowKey]*windowEntry
	secretBackend    SecretBackend
	urlOpener        func(string) error
	pathOpener       func(string) error
}

// New creates an empty Host.
func New() *Host {
	return &Host{
		pages:           map[string]*pageEntry{},
		slots:           map[string][]*slotEntry{},
		signals:         map[string]*signalImpl{},
		commands:        map[string]*commandEntry{},
		listeners:       map[string]map[uint64]*listenerEntry{},
		adapters:        map[string]*adapterEntry{},
		controllers:     map[string]*controllerEntry{},
		storeProviders:  []*storeProviderEntry{},
		searchProviders: []*searchProviderEntry{},
		windows:         map[windowKey]*windowEntry{},
		callTimeout:     5 * time.Second,
	}
}

// SetCallTimeout changes the timeout applied to plugin provider and command
// calls. It must be called before plugins register callbacks.
func (h *Host) SetCallTimeout(d time.Duration) {
	if d <= 0 {
		d = 5 * time.Second
	}
	h.mu.Lock()
	h.callTimeout = d
	h.mu.Unlock()
}

func (h *Host) timeout() time.Duration {
	h.mu.RLock()
	d := h.callTimeout
	h.mu.RUnlock()
	if d <= 0 {
		return 5 * time.Second
	}
	return d
}

// OnChange registers a callback invoked when host state that affects the UI
// changes. The renderer/app uses it to invalidate the native window. The
// callback must be safe to call from any goroutine.
func (h *Host) OnChange(fn func()) {
	h.mu.Lock()
	h.onChange = fn
	h.mu.Unlock()
}

func (h *Host) logDispose(label string) {
	h.mu.RLock()
	fn := h.debugDispose
	h.mu.RUnlock()
	if fn != nil {
		fn(label)
	}
}

func (h *Host) notifyChange() {
	h.mu.RLock()
	fn := h.onChange
	h.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// NotifyChange asks the UI to schedule a redraw. Host-owned services such as
// the agent runtime call it after projecting signals.
func (h *Host) NotifyChange() { h.notifyChange() }

func (h *Host) bumpStructureLocked() {
	h.structureVersion++
}

// StructureVersion increments whenever the resolved page/slot structure may
// change. Value-only signal updates do not increment it, which lets the
// renderer avoid calling interpreted providers on every keystroke.
func (h *Host) StructureVersion() uint64 {
	h.mu.RLock()
	v := h.structureVersion
	h.mu.RUnlock()
	return v
}

// DefaultPageID returns the conventional shell page when registered, or the
// lexicographically first registered page otherwise. It returns "" when no
// page is registered.
func (h *Host) DefaultPageID() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.defaultPageLocked()
}

func (h *Host) defaultPageLocked() string {
	if _, ok := h.pages["shell"]; ok {
		return "shell"
	}
	if len(h.pages) == 0 {
		return ""
	}
	ids := make([]string, 0, len(h.pages))
	for id := range h.pages {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids[0]
}

// CurrentPage returns the active page id, falling back to the default page.
func (h *Host) CurrentPage() string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.currentPage != "" {
		if _, ok := h.pages[h.currentPage]; ok {
			return h.currentPage
		}
	}
	return h.defaultPageLocked()
}

// HasPage reports whether a page id is registered.
func (h *Host) HasPage(id string) bool {
	h.mu.RLock()
	_, ok := h.pages[id]
	h.mu.RUnlock()
	return ok
}

// Navigate changes the active page id if it is registered.
func (h *Host) Navigate(pageID string) {
	h.mu.Lock()
	if _, ok := h.pages[pageID]; !ok {
		h.mu.Unlock()
		return
	}
	if h.currentPage == pageID {
		h.mu.Unlock()
		return
	}
	h.currentPage = pageID
	h.bumpStructureLocked()
	h.mu.Unlock()
	h.notifyChange()
}

// PageNode invokes the registered page provider and returns its description
// tree. The provider is wrapped with panic recovery and timeout protection at
// registration time.
func (h *Host) PageNode(id string) (uidesc.DescNode, error) {
	h.mu.RLock()
	entry, ok := h.pages[id]
	h.mu.RUnlock()
	if !ok {
		return uidesc.DescNode{}, fmt.Errorf("page %q is not registered", id)
	}
	node, err := entry.provider(pluginapi.PageContext{PageID: id})
	if err != nil {
		return uidesc.DescNode{}, err
	}
	return node, nil
}

// SlotContribution is one registered slot provider snapshot.
type SlotContribution struct {
	Mode     pluginapi.SlotMode
	Priority int
	Plugin   string
	Seq      uint64
	Provider pluginapi.SlotProvider
}

// SlotContributions returns a snapshot of the slot providers registered for
// name.
func (h *Host) SlotContributions(name string) []SlotContribution {
	h.mu.RLock()
	entries := h.slots[name]
	out := make([]SlotContribution, 0, len(entries))
	for _, e := range entries {
		out = append(out, SlotContribution{
			Mode:     e.mode,
			Priority: e.priority,
			Plugin:   e.plugin,
			Seq:      e.seq,
			Provider: e.provider,
		})
	}
	h.mu.RUnlock()
	return out
}

// SignalValue returns the current value of a signal.
func (h *Host) SignalValue(name string) (any, bool) {
	h.mu.RLock()
	sig, ok := h.signals[name]
	h.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return sig.Get(), true
}

// SetSignalValue stores a value into an existing signal. The renderer uses it
// for host-side two-way bindings.
func (h *Host) SetSignalValue(name string, v any) error {
	h.mu.RLock()
	sig, ok := h.signals[name]
	h.mu.RUnlock()
	if !ok {
		return fmt.Errorf("signal %q is not registered", name)
	}
	sig.Set(v)
	return nil
}

// ExecCommand invokes a registered command. Command handlers are wrapped with
// panic recovery and context timeout protection at registration time. Command
// middleware registered through WrapCommand runs in priority order around the
// handler and is unwound when its plugin unloads.
func (h *Host) ExecCommand(ctx context.Context, name string, args []any) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	call := pluginapi.CommandCall{Name: name, Args: args}
	chain := h.commandMiddlewareFor(name)
	for _, mw := range chain {
		if mw.before == nil {
			continue
		}
		next, err := mw.before(ctx, call)
		if err != nil {
			return nil, err
		}
		call = next
	}
	h.mu.RLock()
	entry, ok := h.commands[call.Name]
	h.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("command %q is not registered", call.Name)
	}
	result, err := entry.handler(ctx, call.Args)
	for i := len(chain) - 1; i >= 0; i-- {
		mw := chain[i]
		if mw.after == nil {
			continue
		}
		result, err = mw.after(ctx, call, result, err)
	}
	return result, err
}

func matchCommandPattern(pattern, name string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return false
	}
	if pattern == "*" || pattern == name {
		return true
	}
	if strings.HasSuffix(pattern, ".*") {
		prefix := strings.TrimSuffix(pattern, ".*")
		return name == prefix || strings.HasPrefix(name, prefix+".")
	}
	if strings.HasSuffix(pattern, "*") {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	return false
}

// Emit delivers an event payload to every listener registered for event.
func (h *Host) Emit(event string, payload any) {
	h.mu.RLock()
	set := h.listeners[event]
	snapshot := make([]*listenerEntry, 0, len(set))
	for _, l := range set {
		snapshot = append(snapshot, l)
	}
	h.mu.RUnlock()
	sort.Slice(snapshot, func(i, j int) bool { return snapshot[i].seq < snapshot[j].seq })
	for _, l := range snapshot {
		l.invoke(payload)
	}
}

// OnListener registers a host-level event listener outside any plugin scope.
// It is used by the application entry point for internal test hooks.
func (h *Host) OnListener(event string, handler func(payload any)) pluginapi.Disposer {
	entry := &listenerEntry{seq: h.allocSeq(), invoke: safeListener(handler)}
	h.addListener(event, entry)
	var once sync.Once
	return func() {
		once.Do(func() { h.removeListener(event, entry) })
	}
}

func safeListener(handler func(payload any)) func(any) {
	return func(payload any) {
		defer func() { _ = recover() }()
		handler(payload)
	}
}

func (h *Host) allocSeq() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.nextSeqID++
	return h.nextSeqID
}

func (h *Host) addListener(event string, entry *listenerEntry) {
	h.mu.Lock()
	set := h.listeners[event]
	if set == nil {
		set = map[uint64]*listenerEntry{}
		h.listeners[event] = set
	}
	set[entry.seq] = entry
	h.mu.Unlock()
}

func (h *Host) removeListener(event string, entry *listenerEntry) {
	h.mu.Lock()
	if set := h.listeners[event]; set != nil {
		delete(set, entry.seq)
		if len(set) == 0 {
			delete(h.listeners, event)
		}
	}
	h.mu.Unlock()
}

type pageEntry struct {
	id       string
	plugin   string
	provider pluginapi.PageProvider
}

func (h *Host) addPage(entry *pageEntry) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.pages[entry.id]; exists {
		return false
	}
	h.pages[entry.id] = entry
	if h.currentPage == "" {
		h.currentPage = h.defaultPageLocked()
	}
	h.bumpStructureLocked()
	return true
}

func (h *Host) removePage(id string, entry *pageEntry) bool {
	h.mu.Lock()
	current, exists := h.pages[id]
	if !exists || current != entry {
		h.mu.Unlock()
		return false
	}
	delete(h.pages, id)
	if h.currentPage == id {
		h.currentPage = h.defaultPageLocked()
	}
	h.bumpStructureLocked()
	h.mu.Unlock()
	h.logDispose("page:" + id)
	return true
}

type slotEntry struct {
	name     string
	mode     pluginapi.SlotMode
	priority int
	plugin   string
	seq      uint64
	provider pluginapi.SlotProvider
}

func (h *Host) addSlot(entry *slotEntry) {
	h.mu.Lock()
	entry.seq = h.nextSeqID
	h.nextSeqID++
	h.slots[entry.name] = append(h.slots[entry.name], entry)
	h.bumpStructureLocked()
	h.mu.Unlock()
}

func (h *Host) removeSlot(entry *slotEntry) bool {
	h.mu.Lock()
	entries := h.slots[entry.name]
	removed := false
	for i, e := range entries {
		if e != entry {
			continue
		}
		h.slots[entry.name] = append(entries[:i], entries[i+1:]...)
		if len(h.slots[entry.name]) == 0 {
			delete(h.slots, entry.name)
		}
		h.bumpStructureLocked()
		removed = true
		break
	}
	h.mu.Unlock()
	if removed {
		h.logDispose("slot:" + entry.name)
	}
	return removed
}

type signalImpl struct {
	host    *Host
	name    string
	mu      sync.RWMutex
	value   any
	removed atomic.Bool
}

// Name returns the signal name.
func (s *signalImpl) Name() string { return s.name }

// Get returns the current signal value.
func (s *signalImpl) Get() any {
	s.mu.RLock()
	v := s.value
	s.mu.RUnlock()
	return v
}

// Set updates the value and asks the host UI to redraw. Setting a value equal
// to the current one (compared with == where possible) does not notify.
func (s *signalImpl) Set(v any) {
	s.mu.Lock()
	old := s.value
	changed := !sameValue(old, v)
	s.value = v
	s.mu.Unlock()
	if changed && !s.removed.Load() {
		s.host.notifyChange()
	}
}

func sameValue(a, b any) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	defer func() { _ = recover() }()
	return a == b
}

func (h *Host) addSignal(name, plugin string, initial any) (*signalImpl, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.signals[name]; exists {
		return nil, false
	}
	sig := &signalImpl{host: h, name: name, value: initial}
	h.signals[name] = sig
	h.bumpStructureLocked()
	return sig, true
}

func (h *Host) removeSignal(name string, sig *signalImpl) bool {
	h.mu.Lock()
	current, exists := h.signals[name]
	if !exists || current != sig {
		h.mu.Unlock()
		return false
	}
	delete(h.signals, name)
	sig.removed.Store(true)
	h.bumpStructureLocked()
	h.mu.Unlock()
	h.logDispose("signal:" + name)
	return true
}

type commandEntry struct {
	name    string
	plugin  string
	handler pluginapi.CommandHandler
}

func (h *Host) addCommand(entry *commandEntry) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.commands[entry.name]; exists {
		return false
	}
	h.commands[entry.name] = entry
	return true
}

func (h *Host) removeCommand(name string, entry *commandEntry) bool {
	h.mu.Lock()
	current, exists := h.commands[name]
	if !exists || current != entry {
		h.mu.Unlock()
		return false
	}
	delete(h.commands, name)
	h.mu.Unlock()
	h.logDispose("command:" + name)
	return true
}

type listenerEntry struct {
	seq    uint64
	invoke func(any)
}

func (h *Host) commandMiddlewareFor(name string) []*commandMiddlewareEntry {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var out []*commandMiddlewareEntry
	for _, mw := range h.commandMW {
		if matchCommandPattern(mw.pattern, name) {
			out = append(out, mw)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].priority != out[j].priority {
			return out[i].priority < out[j].priority
		}
		return out[i].seq < out[j].seq
	})
	return out
}
