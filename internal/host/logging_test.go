package host

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/logging"
	"loomos/internal/pluginapi"
)

func TestScopeLoggerWritesPluginScopeToHostLog(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := New()
	dir := t.TempDir()
	logger, err := logging.New(logging.Options{Dir: dir})
	if err != nil {
		t.Fatalf("logging.New() = %v", err)
	}
	h.SetLogger(logger)
	t.Cleanup(func() { _ = logger.Close() })

	scope := h.Scope(root, "github.com/acme/logger-demo")
	scope.Logger().Info("hello from scope", map[string]any{"k": "v"})

	path := filepath.Join(dir, "loomos-"+time.Now().Format("2006-01-02")+".log")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open log file: %v", err)
	}
	defer func() { _ = f.Close() }()
	var found bool
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.Contains(line, "github.com/acme/logger-demo") {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse log line: %v", err)
		}
		if rec["plugin"] != "github.com/acme/logger-demo" || rec["msg"] != "hello from scope" {
			t.Fatalf("record = %#v", rec)
		}
		found = true
	}
	if err := sc.Err(); err != nil {
		t.Fatalf("scan log file: %v", err)
	}
	if !found {
		t.Fatal("plugin log record not written to host log file")
	}

	// Host-level logs share the same file with the component field.
	h.Log(pluginapi.LogWarn, "host", "host warning", nil)
	f2, err := os.Open(path)
	if err != nil {
		t.Fatalf("reopen log file: %v", err)
	}
	defer func() { _ = f2.Close() }()
	var sawHost bool
	sc2 := bufio.NewScanner(f2)
	for sc2.Scan() {
		if strings.Contains(sc2.Text(), `"component":"host"`) {
			sawHost = true
		}
	}
	if err := sc2.Err(); err != nil {
		t.Fatalf("scan log file: %v", err)
	}
	if !sawHost {
		t.Fatal("host log record not written to host log file")
	}
}
