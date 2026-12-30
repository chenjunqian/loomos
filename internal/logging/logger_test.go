package logging

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"loomos/internal/pluginapi"
)

func readRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open log file: %v", err)
	}
	defer func() { _ = f.Close() }()
	var records []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), maxLineBytes+1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse log line %q: %v", line, err)
		}
		records = append(records, rec)
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan log file: %v", err)
	}
	return records
}

func TestLoggerWritesStructuredRecordsAndRotates(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	var console bytes.Buffer
	l, err := New(Options{
		Dir:      dir,
		Console:  &console,
		MinLevel: pluginapi.LogDebug,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Debug("host", "debug message", map[string]any{"a": 1})
	l.Info("host", "info message", map[string]any{"b": "two"})
	pluginLog := l.Plugin("github.com/acme/demo")
	pluginLog.Warn("plugin warning", map[string]any{"count": 2})
	pluginLog.Error("plugin error", nil)

	firstPath := filepath.Join(dir, "loomos-2026-01-01.log")
	records := readRecords(t, firstPath)
	if len(records) != 4 {
		t.Fatalf("got %d records, want 4", len(records))
	}
	if records[0]["level"] != "debug" || records[0]["msg"] != "debug message" {
		t.Fatalf("record 0 = %#v", records[0])
	}
	if records[2]["plugin"] != "github.com/acme/demo" || records[2]["level"] != "warn" {
		t.Fatalf("plugin record = %#v", records[2])
	}
	fields, _ := records[2]["fields"].(map[string]any)
	if fields["count"] != float64(2) {
		t.Fatalf("fields = %#v", records[2]["fields"])
	}
	if _, ok := records[2]["component"]; ok {
		t.Fatalf("plugin record unexpectedly set component: %#v", records[2])
	}

	if !strings.Contains(console.String(), "[plugin github.com/acme/demo]") {
		t.Fatalf("console output missing plugin scope: %q", console.String())
	}
	if !strings.Contains(console.String(), "plugin warning") {
		t.Fatalf("console output missing message: %q", console.String())
	}

	now = now.AddDate(0, 0, 1)
	l.Info("host", "next day", nil)
	secondPath := filepath.Join(dir, "loomos-2026-01-02.log")
	if _, err := os.Stat(secondPath); err != nil {
		t.Fatalf("rotated log file missing: %v", err)
	}
	if len(readRecords(t, secondPath)) != 1 {
		t.Fatal("rotated log file should contain one record")
	}
}

func TestLoggerMinLevelAndStdlibRedirect(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	l, err := New(Options{
		Dir:      dir,
		MinLevel: pluginapi.LogInfo,
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	defer func() { _ = l.Close() }()

	l.Debug("host", "dropped debug", nil)
	l.Info("host", "kept info", nil)
	l.Warn("host", "kept warn", nil)

	restore := l.RedirectStandard()
	log.Printf("stdlib message %d", 42)
	restore()

	records := readRecords(t, filepath.Join(dir, "loomos-2026-02-03.log"))
	if len(records) != 3 {
		t.Fatalf("got %d records, want 3: %#v", len(records), records)
	}
	if records[0]["msg"] != "kept info" || records[1]["msg"] != "kept warn" {
		t.Fatalf("filtered records = %#v", records)
	}
	if records[2]["component"] != "stdlib" || records[2]["msg"] != "stdlib message 42" {
		t.Fatalf("stdlib record = %#v", records[2])
	}
}

func TestLoggerCloseIsIdempotentAndStopsWrites(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	l, err := New(Options{Dir: dir, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	l.Info("host", "before close", nil)
	if err := l.Close(); err != nil {
		t.Fatalf("Close() = %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("second Close() = %v", err)
	}
	l.Info("host", "after close", nil)

	records := readRecords(t, filepath.Join(dir, "loomos-2026-03-04.log"))
	if len(records) != 1 || records[0]["msg"] != "before close" {
		t.Fatalf("records after close = %#v", records)
	}
}

func TestDefaultRootAndParseLevel(t *testing.T) {
	if got := DefaultRoot("/tmp/home"); got != filepath.Join("/tmp/home", "logs") {
		t.Fatalf("DefaultRoot() = %q", got)
	}
	cases := map[string]pluginapi.LogLevel{
		"":        pluginapi.LogInfo,
		"DEBUG":   pluginapi.LogDebug,
		"warning": pluginapi.LogWarn,
		"error":   pluginapi.LogError,
		"bogus":   pluginapi.LogInfo,
	}
	for input, want := range cases {
		if got := ParseLevel(input); got != want {
			t.Fatalf("ParseLevel(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestLoggerBoundsLongLinesAndPermissions(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "logs")
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	l, err := New(Options{Dir: dir, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	defer func() { _ = l.Close() }()

	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := di.Mode().Perm(); got != 0o700 {
		t.Fatalf("log dir mode = %o, want 700", got)
	}

	w := l.PluginStandardWriter("github.com/acme/noisy")
	long := bytes.Repeat([]byte("a"), maxLineBytes+4096)
	if n, err := w.Write(long); err != nil || n != len(long) {
		t.Fatalf("Write(long) = %d, %v", n, err)
	}
	if _, err := w.Write([]byte("tail\nnext\n")); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "loomos-2026-04-05.log")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("log file mode = %o, want 600", got)
	}
	records := readRecords(t, path)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	msg, _ := records[0]["msg"].(string)
	if len(msg) > maxLineBytes+len(" [truncated]") {
		t.Fatalf("truncated message length = %d", len(msg))
	}
	if !strings.HasSuffix(msg, " [truncated]") {
		t.Fatalf("long message not marked truncated: len=%d suffix=%q", len(msg), msg[max(0, len(msg)-20):])
	}
	if records[0]["plugin"] != "github.com/acme/noisy" {
		t.Fatalf("truncated record = %#v", records[0])
	}
	if records[1]["msg"] != "next" {
		t.Fatalf("record after truncated line = %#v", records[1])
	}
}

func TestLoggerConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	l, err := New(Options{Dir: dir, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	defer func() { _ = l.Close() }()
	lg := l.Plugin("github.com/acme/concurrent")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 25; j++ {
				lg.Info("concurrent", map[string]any{"worker": i, "seq": j})
			}
		}(i)
	}
	wg.Wait()
	records := readRecords(t, filepath.Join(dir, "loomos-2026-05-06.log"))
	if len(records) != 200 {
		t.Fatalf("got %d records, want 200", len(records))
	}
	for i, rec := range records {
		if rec["plugin"] != "github.com/acme/concurrent" {
			t.Fatalf("record %d = %#v", i, rec)
		}
	}
}

func TestLoggerCapsHugePluginMessagesAndFields(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	l, err := New(Options{Dir: dir, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("New() = %v", err)
	}
	defer func() { _ = l.Close() }()
	lg := l.Plugin("github.com/acme/huge")
	lg.Info(strings.Repeat("m", maxMessageBytes+1024), map[string]any{
		"big": strings.Repeat("f", maxLineBytes+4096),
	})
	lg.Info("small follow-up", nil)

	path := filepath.Join(dir, "loomos-2026-06-07.log")
	records := readRecords(t, path)
	if len(records) != 2 {
		t.Fatalf("got %d records, want 2", len(records))
	}
	msg, _ := records[0]["msg"].(string)
	if len(msg) > maxMessageBytes {
		t.Fatalf("message length = %d, want <= %d", len(msg), maxMessageBytes)
	}
	if !strings.HasSuffix(msg, " [truncated]") {
		t.Fatalf("message not marked truncated")
	}
	fields, _ := records[0]["fields"].(map[string]any)
	if fields["log_fields_truncated"] != true {
		t.Fatalf("huge fields not truncated: %#v", records[0]["fields"])
	}
	if records[1]["msg"] != "small follow-up" {
		t.Fatalf("follow-up record = %#v", records[1])
	}
}
