// Package logging writes loomos host and plugin logs into ~/.loomos/logs/.
//
// Host code and third-party plugins share one logger. Records are appended as
// JSON lines to a daily file (loomos-YYYY-MM-DD.log) and optionally mirrored
// to the console. Files rotate daily; size caps and old-file cleanup are left
// to operators. Plugin loggers obtained from HostAPI.Logger are tagged with
// the plugin ID. The Go standard library log package can be routed into the
// same file with RedirectStandard, so interpreted plugins that import "log"
// are captured too.
package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"loomos/internal/pluginapi"
)

const (
	defaultLevel    = pluginapi.LogInfo
	filePrefix      = "loomos-"
	fileDateFmt     = "2006-01-02"
	fileSuffix      = ".log"
	maxLineBytes    = 1 << 20
	maxMessageBytes = 64 << 10
)

// Options configures a Logger.
type Options struct {
	// Dir is the log directory (for example ~/.loomos/logs). An empty Dir
	// disables file output.
	Dir string
	// Console optionally mirrors every record to this writer. Nil disables
	// console output.
	Console io.Writer
	// MinLevel is the lowest severity that is emitted. Empty defaults to info.
	MinLevel pluginapi.LogLevel
	// Now overrides the clock for tests. Nil defaults to time.Now.
	Now func() time.Time
}

// Logger appends structured records to a daily log file and optionally mirrors
// them to a console writer. It is safe for concurrent use.
type Logger struct {
	mu       sync.Mutex
	dir      string
	console  io.Writer
	minLevel pluginapi.LogLevel
	now      func() time.Time
	file     *os.File
	fileDate string
	closed   bool
	fileErr  string
}

// DefaultRoot returns the log directory for a LOOMOS_HOME root.
func DefaultRoot(home string) string {
	return filepath.Join(home, "logs")
}

// New creates a Logger. When opts.Dir is non-empty the directory is created.
func New(opts Options) (*Logger, error) {
	l := &Logger{
		console:  opts.Console,
		minLevel: ParseLevel(string(opts.MinLevel)),
		now:      opts.Now,
		dir:      strings.TrimSpace(opts.Dir),
	}
	if l.now == nil {
		l.now = time.Now
	}
	if l.dir != "" {
		abs, err := filepath.Abs(l.dir)
		if err != nil {
			return nil, fmt.Errorf("resolve log directory: %w", err)
		}
		if err := os.MkdirAll(abs, 0o700); err != nil {
			return nil, fmt.Errorf("create log directory: %w", err)
		}
		_ = os.Chmod(abs, 0o700) // Best-effort tightening for pre-existing directories.
		l.dir = abs
	}
	return l, nil
}

// NewConsole creates a logger that only mirrors to w and never touches disk.
func NewConsole(w io.Writer) *Logger {
	l, err := New(Options{Console: w})
	if err != nil || l == nil {
		return &Logger{minLevel: defaultLevel, now: time.Now}
	}
	return l
}

// Discard creates a logger that drops every record.
func Discard() *Logger {
	return NewConsole(nil)
}

// ParseLevel normalizes a level name, defaulting to info for unknown values.
func ParseLevel(s string) pluginapi.LogLevel {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return pluginapi.LogDebug
	case "info", "":
		return pluginapi.LogInfo
	case "warn", "warning":
		return pluginapi.LogWarn
	case "error":
		return pluginapi.LogError
	default:
		return pluginapi.LogInfo
	}
}

// LevelFromEnv reads LOOMOS_LOG_LEVEL, defaulting to info.
func LevelFromEnv() pluginapi.LogLevel {
	return ParseLevel(os.Getenv("LOOMOS_LOG_LEVEL"))
}

func normalizeLevel(level pluginapi.LogLevel) pluginapi.LogLevel {
	return ParseLevel(string(level))
}

func levelRank(level pluginapi.LogLevel) int {
	switch level {
	case pluginapi.LogDebug:
		return 0
	case pluginapi.LogInfo:
		return 1
	case pluginapi.LogWarn:
		return 2
	case pluginapi.LogError:
		return 3
	default:
		return 1
	}
}

type logRecord struct {
	Time      string         `json:"time"`
	Level     string         `json:"level"`
	Component string         `json:"component,omitempty"`
	Plugin    string         `json:"plugin,omitempty"`
	Message   string         `json:"msg"`
	Fields    map[string]any `json:"fields,omitempty"`
}

// Log writes a host log record under component.
func (l *Logger) Log(level pluginapi.LogLevel, component, message string, fields map[string]any) {
	l.write(level, component, "", message, fields)
}

// Debug writes a debug-level host record.
func (l *Logger) Debug(component, message string, fields map[string]any) {
	l.write(pluginapi.LogDebug, component, "", message, fields)
}

// Info writes an info-level host record.
func (l *Logger) Info(component, message string, fields map[string]any) {
	l.write(pluginapi.LogInfo, component, "", message, fields)
}

// Warn writes a warn-level host record.
func (l *Logger) Warn(component, message string, fields map[string]any) {
	l.write(pluginapi.LogWarn, component, "", message, fields)
}

// Error writes an error-level host record.
func (l *Logger) Error(component, message string, fields map[string]any) {
	l.write(pluginapi.LogError, component, "", message, fields)
}

// Plugin returns a logger tagged with pluginID for third-party plugins.
func (l *Logger) Plugin(pluginID string) pluginapi.Logger {
	return &scopedLogger{base: l, plugin: pluginID}
}

type scopedLogger struct {
	base   *Logger
	plugin string
}

var _ pluginapi.Logger = (*scopedLogger)(nil)

func (p *scopedLogger) Log(level pluginapi.LogLevel, message string, fields map[string]any) {
	if p == nil {
		return
	}
	p.base.write(level, "", p.plugin, message, fields)
}

func (p *scopedLogger) Debug(message string, fields map[string]any) {
	p.Log(pluginapi.LogDebug, message, fields)
}

func (p *scopedLogger) Info(message string, fields map[string]any) {
	p.Log(pluginapi.LogInfo, message, fields)
}

func (p *scopedLogger) Warn(message string, fields map[string]any) {
	p.Log(pluginapi.LogWarn, message, fields)
}

func (p *scopedLogger) Error(message string, fields map[string]any) {
	p.Log(pluginapi.LogError, message, fields)
}

func (l *Logger) write(level pluginapi.LogLevel, component, plugin, message string, fields map[string]any) {
	if l == nil {
		return
	}
	level = normalizeLevel(level)
	component = strings.TrimSpace(component)
	plugin = strings.TrimSpace(plugin)
	message = truncateMessage(message, maxMessageBytes)
	if message == "" && len(fields) == 0 {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return
	}
	if levelRank(level) < levelRank(l.minLevel) {
		return
	}
	now := l.now()
	rec := &logRecord{
		Time:      now.Format("2006-01-02T15:04:05.000Z07:00"),
		Level:     string(level),
		Component: component,
		Plugin:    plugin,
		Message:   message,
		Fields:    fields,
	}
	l.writeFileLocked(now, rec)
	l.writeConsoleLocked(rec)
}

func (l *Logger) writeFileLocked(now time.Time, rec *logRecord) {
	if l.dir == "" {
		return
	}
	f, err := l.fileForLocked(now)
	if err != nil {
		l.reportFileErrorLocked(err)
		return
	}
	encoded := *rec
	line, err := json.Marshal(&encoded)
	if err != nil {
		encoded.Fields = map[string]any{
			"log_fields_error": err.Error(),
			"log_fields_count": len(rec.Fields),
		}
		line, err = json.Marshal(&encoded)
		if err != nil {
			line = fallbackRecord(&encoded)
		}
	}
	if len(line) > maxLineBytes {
		encoded.Fields = map[string]any{
			"log_fields_truncated": true,
			"log_record_bytes":     len(line),
		}
		if capped, capErr := json.Marshal(&encoded); capErr == nil {
			line = capped
		} else {
			line = fallbackRecord(&encoded)
		}
	}
	line = append(line, '\n')
	if _, err := f.Write(line); err != nil {
		l.reportFileErrorLocked(err)
		_ = f.Close()
		l.file = nil
		l.fileDate = ""
		return
	}
	l.fileErr = ""
}

func truncateMessage(message string, limit int) string {
	if limit <= 0 || len(message) <= limit {
		return message
	}
	const suffix = " [truncated]"
	if limit <= len(suffix) {
		return suffix[:limit]
	}
	cut := limit - len(suffix)
	// Avoid splitting a multi-byte UTF-8 rune.
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut] + suffix
}

func fallbackRecord(rec *logRecord) []byte {
	data, err := json.Marshal(map[string]any{
		"time":  rec.Time,
		"level": rec.Level,
		"msg":   rec.Message,
	})
	if err != nil {
		return []byte(`{"level":"error","msg":"log record encoding failed"}`)
	}
	return data
}

func (l *Logger) fileForLocked(now time.Time) (*os.File, error) {
	date := now.Format(fileDateFmt)
	if l.file != nil && l.fileDate == date {
		return l.file, nil
	}
	if l.file != nil {
		// Closing the previous day's file is a secondary cleanup step; the
		// new file is opened regardless.
		_ = l.file.Close()
		l.file = nil
		l.fileDate = ""
	}
	path := filepath.Join(l.dir, filePrefix+date+fileSuffix)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	_ = f.Chmod(0o600) // Best-effort tightening for pre-existing log files.
	l.file = f
	l.fileDate = date
	return f, nil
}

func (l *Logger) reportFileErrorLocked(err error) {
	msg := err.Error()
	if l.console == nil || l.fileErr == msg {
		return
	}
	l.fileErr = msg
	// Console mirroring is best-effort; avoid recursing into the logger.
	_, _ = fmt.Fprintf(l.console, "loomos logging: %s\n", msg)
}

func (l *Logger) writeConsoleLocked(rec *logRecord) {
	if l.console == nil {
		return
	}
	scope := ""
	switch {
	case rec.Plugin != "":
		scope = " [plugin " + rec.Plugin + "]"
	case rec.Component != "":
		scope = " [" + rec.Component + "]"
	}
	msg := strings.ReplaceAll(rec.Message, "\r", " ")
	msg = strings.ReplaceAll(msg, "\n", `\n`)
	fieldsPart := ""
	if len(rec.Fields) > 0 {
		if data, err := json.Marshal(rec.Fields); err == nil {
			if len(data) > maxMessageBytes {
				data = data[:maxMessageBytes]
				fieldsPart = " " + string(data) + " ...(truncated)"
			} else {
				fieldsPart = " " + string(data)
			}
		} else {
			fieldsPart = " <fields unencodable>"
		}
	}
	// Console mirroring is best-effort; the file remains authoritative.
	_, _ = fmt.Fprintf(l.console, "%s %-5s%s %s%s\n",
		rec.Time, strings.ToUpper(rec.Level), scope, msg, fieldsPart)
}

// Close flushes and closes the active log file. It is safe to call more than
// once.
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.file != nil {
		err := l.file.Close()
		l.file = nil
		l.fileDate = ""
		return err
	}
	return nil
}

// StandardWriter returns a writer that splits lines written by the Go standard
// library logger into info-level records under the "stdlib" component.
func (l *Logger) StandardWriter() io.Writer {
	return &lineWriter{logger: l, component: "stdlib"}
}

// PluginStandardWriter returns a writer that records lines from a plugin
// interpreter's standard library log package, tagged with pluginID.
func (l *Logger) PluginStandardWriter(pluginID string) io.Writer {
	return &lineWriter{logger: l, component: "stdlib", plugin: pluginID}
}

type lineWriter struct {
	logger    *Logger
	component string
	plugin    string
	mu        sync.Mutex
	buf       []byte
	truncated bool
	dropping  bool
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	total := len(p)
	for len(p) > 0 {
		if w.dropping {
			idx := bytes.IndexByte(p, '\n')
			if idx < 0 {
				return total, nil
			}
			p = p[idx+1:]
			w.dropping = false
			w.flushLocked()
			continue
		}
		idx := bytes.IndexByte(p, '\n')
		if idx < 0 {
			w.appendLocked(p)
			return total, nil
		}
		w.appendLocked(p[:idx])
		p = p[idx+1:]
		w.flushLocked()
	}
	return total, nil
}

func (w *lineWriter) appendLocked(chunk []byte) {
	if len(chunk) == 0 || w.truncated {
		return
	}
	remain := maxLineBytes - len(w.buf)
	if remain <= 0 {
		w.truncated = true
		w.dropping = true
		return
	}
	if len(chunk) > remain {
		w.buf = append(w.buf, chunk[:remain]...)
		w.truncated = true
		w.dropping = true
		return
	}
	w.buf = append(w.buf, chunk...)
}

func (w *lineWriter) flushLocked() {
	line := strings.TrimSuffix(string(w.buf), "\r")
	truncated := w.truncated
	w.buf = w.buf[:0]
	w.truncated = false
	w.dropping = false
	if truncated {
		line += " [truncated]"
	}
	if line == "" {
		return
	}
	w.logger.write(pluginapi.LogInfo, w.component, w.plugin, line, nil)
}

// RedirectStandard routes the Go standard library default logger (including
// plugins that import "log") into this logger. It returns a function that
// restores the previous standard logger settings.
func (l *Logger) RedirectStandard() func() {
	prevWriter := log.Writer()
	prevFlags := log.Flags()
	prevPrefix := log.Prefix()
	writer := l.StandardWriter()
	log.SetOutput(writer)
	log.SetFlags(0)
	log.SetPrefix("")
	var once sync.Once
	return func() {
		once.Do(func() {
			log.SetOutput(prevWriter)
			log.SetFlags(prevFlags)
			log.SetPrefix(prevPrefix)
		})
	}
}
