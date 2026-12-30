package host

import (
	"io"

	"loomos/internal/logging"
	"loomos/internal/pluginapi"
)

// SetLogger installs the host logger used by compiled host code and plugins.
// A nil logger disables output.
func (h *Host) SetLogger(l *logging.Logger) {
	if l == nil {
		l = logging.Discard()
	}
	h.mu.Lock()
	h.logger = l
	h.mu.Unlock()
}

// Logger returns the configured host logger. It never returns nil.
func (h *Host) Logger() *logging.Logger {
	h.mu.RLock()
	l := h.logger
	h.mu.RUnlock()
	if l == nil {
		return logging.Discard()
	}
	return l
}

// Log writes a structured host record under component.
func (h *Host) Log(level pluginapi.LogLevel, component, message string, fields map[string]any) {
	h.Logger().Log(level, component, message, fields)
}

// PluginLogger returns a logger tagged with pluginID for HostAPI.Logger.
func (h *Host) PluginLogger(pluginID string) pluginapi.Logger {
	return h.Logger().Plugin(pluginID)
}

// PluginStandardWriter returns a writer for a plugin interpreter's standard
// library log package so its output lands in the shared host log.
func (h *Host) PluginStandardWriter(pluginID string) io.Writer {
	return h.Logger().PluginStandardWriter(pluginID)
}
