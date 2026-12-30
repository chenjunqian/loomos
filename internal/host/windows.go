package host

import (
	"fmt"
	"net/url"
	"strings"
	"sync"
	"unicode/utf8"

	"loomos/internal/pluginapi"
)

// WindowController is implemented by the application window layer (MyGo in
// cmd/loomos). Plugins never talk to it directly: they pass a declarative
// WindowSpec to HostAPI.OpenWindow and the host validates, namespaces and
// tracks the resulting window.
type WindowController interface {
	Open(key string, spec pluginapi.WindowSpec, onClosed func()) error
	Close(key string) bool
	Focus(key string) bool
}

type windowKey struct {
	plugin string
	id     string
}

type windowEntry struct {
	plugin string
	id     string
	key    string
	spec   pluginapi.WindowSpec
}

// SetWindowController installs the native window controller used by
// HostAPI.OpenWindow. Passing nil disables plugin windows.
func (h *Host) SetWindowController(ctl WindowController) {
	h.mu.Lock()
	h.windowCtl = ctl
	h.mu.Unlock()
}

// SetURLOpener installs the external URL opener used by HostAPI.OpenExternalURL.
func (h *Host) SetURLOpener(fn func(string) error) {
	h.mu.Lock()
	h.urlOpener = fn
	h.mu.Unlock()
}

// OpenExternalURL opens an http(s) URL through the configured host opener.
// Other schemes (file, javascript, custom) are rejected so plugins cannot use
// the host to launch arbitrary local handlers.
func (h *Host) OpenExternalURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("url must not be empty")
	}
	if len(raw) > 4096 {
		return fmt.Errorf("url is too long")
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return fmt.Errorf("url contains invalid control characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("url scheme %q is not allowed", u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("url must include a host")
	}
	h.mu.RLock()
	opener := h.urlOpener
	h.mu.RUnlock()
	if opener == nil {
		return fmt.Errorf("external URL opener is not available")
	}
	return opener(u.String())
}

func normalizeWindowSpec(spec pluginapi.WindowSpec) (pluginapi.WindowSpec, error) {
	spec.ID = strings.TrimSpace(spec.ID)
	spec.Title = strings.TrimSpace(spec.Title)
	spec.Page = strings.TrimSpace(spec.Page)
	spec.Background = strings.TrimSpace(spec.Background)
	if spec.Page == "" {
		return spec, fmt.Errorf("window page must not be empty")
	}
	if spec.ID == "" {
		spec.ID = spec.Page
	}
	if !validWindowID(spec.ID) {
		return spec, fmt.Errorf("window id %q is invalid", spec.ID)
	}
	if spec.Title == "" {
		spec.Title = "loomos"
	}
	if utf8.RuneCountInString(spec.Title) > 120 {
		runes := []rune(spec.Title)
		spec.Title = string(runes[:120])
	}
	if spec.Width <= 0 {
		spec.Width = 720
	}
	if spec.Height <= 0 {
		spec.Height = 640
	}
	if spec.Width < 320 {
		spec.Width = 320
	}
	if spec.Width > 4096 {
		spec.Width = 4096
	}
	if spec.Height < 240 {
		spec.Height = 240
	}
	if spec.Height > 4096 {
		spec.Height = 4096
	}
	if spec.MinWidth < 0 {
		spec.MinWidth = 0
	}
	if spec.MinHeight < 0 {
		spec.MinHeight = 0
	}
	if spec.MinWidth > spec.Width {
		spec.MinWidth = spec.Width
	}
	if spec.MinHeight > spec.Height {
		spec.MinHeight = spec.Height
	}
	if spec.Background != "" && !validHexColor(spec.Background) {
		return spec, fmt.Errorf("window background must be a #rrggbb or #rrggbbaa color")
	}
	return spec, nil
}

func validWindowID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func validHexColor(s string) bool {
	if len(s) != 7 && len(s) != 9 {
		return false
	}
	if s[0] != '#' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') || (c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

func windowControllerKey(plugin, id string) string {
	return plugin + "/" + id
}

func (h *Host) openPluginWindow(plugin string, spec pluginapi.WindowSpec) (pluginapi.Disposer, error) {
	normalized, err := normalizeWindowSpec(spec)
	if err != nil {
		return nil, err
	}
	key := windowControllerKey(plugin, normalized.ID)

	h.mu.Lock()
	ctl := h.windowCtl
	if ctl == nil {
		h.mu.Unlock()
		return nil, fmt.Errorf("window support is not available")
	}
	pageEntry, ok := h.pages[normalized.Page]
	if !ok {
		h.mu.Unlock()
		return nil, fmt.Errorf("window page %q is not registered", normalized.Page)
	}
	if pageEntry.plugin != plugin {
		h.mu.Unlock()
		return nil, fmt.Errorf("page %q is owned by another plugin", normalized.Page)
	}
	if existing, ok := h.windows[windowKey{plugin: plugin, id: normalized.ID}]; ok {
		_ = existing
		h.mu.Unlock()
		ctl.Focus(key)
		return h.windowDisposer(plugin, normalized.ID), nil
	}
	entry := &windowEntry{plugin: plugin, id: normalized.ID, key: key, spec: normalized}
	h.windows[windowKey{plugin: plugin, id: normalized.ID}] = entry
	h.mu.Unlock()

	if err := ctl.Open(key, normalized, func() {
		h.removeWindowEntry(plugin, normalized.ID, entry)
	}); err != nil {
		h.mu.Lock()
		if cur, ok := h.windows[windowKey{plugin: plugin, id: normalized.ID}]; ok && cur == entry {
			delete(h.windows, windowKey{plugin: plugin, id: normalized.ID})
		}
		h.mu.Unlock()
		return nil, err
	}
	return h.windowDisposer(plugin, normalized.ID), nil
}

func (h *Host) windowDisposer(plugin, id string) pluginapi.Disposer {
	var once sync.Once
	return func() {
		once.Do(func() {
			// Unload cleanup is best-effort; the controller may already be
			// gone and closing a missing window is a no-op.
			_ = h.closePluginWindow(plugin, id)
		})
	}
}

func (h *Host) removeWindowEntry(plugin, id string, entry *windowEntry) {
	h.mu.Lock()
	key := windowKey{plugin: plugin, id: id}
	if cur, ok := h.windows[key]; ok && cur == entry {
		delete(h.windows, key)
	}
	h.mu.Unlock()
}

func (h *Host) closePluginWindow(plugin, id string) error {
	key := windowKey{plugin: plugin, id: id}
	h.mu.Lock()
	entry, ok := h.windows[key]
	if !ok {
		h.mu.Unlock()
		return nil
	}
	delete(h.windows, key)
	ctl := h.windowCtl
	h.mu.Unlock()
	if ctl != nil {
		ctl.Close(entry.key)
	}
	return nil
}
