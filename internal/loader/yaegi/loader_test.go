package yaegi

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/host"
	"loomos/internal/logging"
)

func newTestLoader(t *testing.T) (*Loader, *host.Host) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(func() {
		root.Fiber().Dispose()
	})
	h := host.New()
	return New(root, h), h
}

func pluginDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func writePlugin(t *testing.T, name, source string) string {
	t.Helper()
	dir := t.TempDir()
	manifest := fmt.Sprintf(`{"name":%q,"version":"0.1.0","entry":"main.go"}`, name)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readLogRecords(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	var records []map[string]any
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("parse log line %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

func TestThirdPartyPluginLoggingWritesToHostLogFile(t *testing.T) {
	l, h := newTestLoader(t)
	logDir := t.TempDir()
	logger, err := logging.New(logging.Options{Dir: logDir})
	if err != nil {
		t.Fatalf("logging.New() = %v", err)
	}
	h.SetLogger(logger)
	restore := logger.RedirectStandard()
	defer restore()
	defer func() { _ = logger.Close() }()

	const pluginID = "github.com/acme/loggerdemo"
	root := t.TempDir()
	dir := filepath.Join(root, "github.com", "acme", "loggerdemo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"loggerdemo","version":"0.1.0","entry":"main.go"}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	source := `package main

import (
	"log"

	"loomos/internal/pluginapi"
)

func Init(api pluginapi.HostAPI) error {
	logger := api.Logger()
	logger.Info("plugin info", map[string]any{"k": "v"})
	logger.Error("plugin error", nil)
	log.Printf("plugin stdlib log")
	log.Default().Printf("plugin default log")
	return nil
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := l.LoadUserPluginsDir(root); err != nil {
		t.Fatalf("LoadUserPluginsDir() = %v", err)
	}

	path := filepath.Join(logDir, "loomos-"+time.Now().Format("2006-01-02")+".log")
	records := readLogRecords(t, path)
	find := func(substr string) map[string]any {
		for _, rec := range records {
			if msg, _ := rec["msg"].(string); strings.Contains(msg, substr) {
				return rec
			}
		}
		t.Fatalf("log file missing record containing %q: %#v", substr, records)
		return nil
	}
	info := find("plugin info")
	if info["plugin"] != pluginID || info["level"] != "info" {
		t.Fatalf("plugin info record = %#v", info)
	}
	fields, _ := info["fields"].(map[string]any)
	if fields["k"] != "v" {
		t.Fatalf("plugin info fields = %#v", info["fields"])
	}
	if rec := find("plugin error"); rec["plugin"] != pluginID || rec["level"] != "error" {
		t.Fatalf("plugin error record = %#v", rec)
	}
	for _, substr := range []string{"plugin stdlib log", "plugin default log"} {
		rec := find(substr)
		if rec["plugin"] != pluginID || rec["component"] != "stdlib" {
			t.Fatalf("%s record = %#v", substr, rec)
		}
	}
}

func TestLoadBuiltinPluginsAndUnloadAgent(t *testing.T) {
	l, h := newTestLoader(t)
	loaded, err := l.LoadCorePlugins(os.DirFS(pluginDir(t)))
	if err != nil {
		t.Fatalf("LoadCorePlugins() = %v", err)
	}
	if len(loaded) != 7 {
		t.Fatalf("loaded %d plugins, want 7", len(loaded))
	}
	if !h.HasPage("shell") || !h.HasPage("agent") || !h.HasPage("settings") {
		t.Fatalf("expected shell, agent and settings pages, got shell=%v agent=%v settings=%v",
			h.HasPage("shell"), h.HasPage("agent"), h.HasPage("settings"))
	}
	if len(h.SlotContributions("sidebar.footer")) != 1 {
		t.Fatalf("settings footer slot contribution missing")
	}
	if len(h.SlotContributions("agent.right.panel")) != 1 {
		t.Fatal("explorer right panel slot contribution missing")
	}
	if _, ok := h.SignalValue("explorer.rows"); !ok {
		t.Fatal("explorer.rows signal was not registered")
	}
	if _, ok := h.SignalValue("agent.draft"); !ok {
		t.Fatal("agent.draft signal was not registered")
	}
	h.Navigate("agent")
	if h.CurrentPage() != "agent" {
		t.Fatalf("CurrentPage() = %q, want agent", h.CurrentPage())
	}

	if err := h.SetSignalValue("agent.draft", "write tests"); err != nil {
		t.Fatal(err)
	}
	if got, _ := h.SignalValue("agent.draft"); got != "write tests" {
		t.Fatalf("agent.draft = %#v, want write tests", got)
	}
	reply, err := h.ExecCommand(nil, "model.complete", []any{"loomos"})
	if err != nil || !strings.Contains(fmt.Sprint(reply), "Hello, loomos!") {
		t.Fatalf("model.complete = %v, %v", reply, err)
	}

	if len(h.SlotContributions("header")) != 1 {
		t.Fatalf("header contributions = %d, want 1", len(h.SlotContributions("header")))
	}
	if len(h.SlotContributions("sidebar")) != 0 {
		t.Fatalf("sidebar contributions = %d, want 0", len(h.SlotContributions("sidebar")))
	}

	if err := l.Unload("loomos/agent"); err != nil {
		t.Fatalf("Unload(agent) = %v", err)
	}
	if h.HasPage("agent") {
		t.Fatal("agent page still registered after unload")
	}
	if !h.HasPage("shell") {
		t.Fatal("shell page disappeared after unloading agent")
	}
	if _, ok := h.SignalValue("agent.draft"); ok {
		t.Fatal("agent.draft still registered after unload")
	}
	if _, err := h.ExecCommand(nil, "agent.send", nil); err == nil {
		t.Fatal("agent.send command still registered after unload")
	}
	if len(h.SlotContributions("header")) != 0 {
		t.Fatal("agent header contribution still registered after unload")
	}
	if h.CurrentPage() != "shell" {
		t.Fatalf("CurrentPage() = %q after unload, want fallback shell", h.CurrentPage())
	}
}

func TestInitPanicIsContained(t *testing.T) {
	l, h := newTestLoader(t)
	dir := writePlugin(t, "panics", `package main

import "loomos/internal/pluginapi"

func Init(api pluginapi.HostAPI) error {
	api.Signal("panic.signal", 1)
	panic("boom")
}
`)
	_, err := l.LoadDir(dir)
	if err == nil {
		t.Fatal("LoadDir() = nil, want Init panic error")
	}
	if !strings.Contains(err.Error(), "panic") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("LoadDir() = %v, want panic boom", err)
	}
	if l.Get("panics") != nil {
		t.Fatal("failed plugin still present in loader")
	}
	if _, ok := h.SignalValue("panic.signal"); ok {
		t.Fatal("signal registered before panic leaked after failed load")
	}
}

func TestPluginResourcesUnwindOnUnload(t *testing.T) {
	l, h := newTestLoader(t)
	dir := writePlugin(t, "lifecycle", `package main

import (
	"context"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

func Init(api pluginapi.HostAPI) error {
	api.Signal("life.sig", "x")
	api.Command("life.cmd", func(ctx context.Context, args []any) (any, error) { return "ok", nil })
	api.Page("life.page", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{Type: uidesc.TypeText, Props: map[string]any{"text": "life"}}, nil
	})
	api.Slot("header", pluginapi.SlotAppend, 1, func(s pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{{Type: uidesc.TypeText, Props: map[string]any{"text": "slot"}}}, nil
	})
	api.On("life.event", func(payload any) {})
	return nil
}
`)
	if _, err := l.LoadDir(dir); err != nil {
		t.Fatalf("LoadDir() = %v", err)
	}
	if !h.HasPage("life.page") || len(h.SlotContributions("header")) != 1 {
		t.Fatal("plugin resources not registered")
	}
	if err := l.Unload("lifecycle"); err != nil {
		t.Fatalf("Unload() = %v", err)
	}
	if h.HasPage("life.page") || len(h.SlotContributions("header")) != 0 {
		t.Fatal("plugin resources still registered after unload")
	}
	if _, ok := h.SignalValue("life.sig"); ok {
		t.Fatal("signal still registered after unload")
	}
	if _, err := h.ExecCommand(nil, "life.cmd", nil); err == nil {
		t.Fatal("command still registered after unload")
	}
}

func TestInitTimeoutIsContained(t *testing.T) {
	l, h := newTestLoader(t)
	l.SetTimeout(30 * time.Millisecond)
	dir := writePlugin(t, "slow", `package main

import (
	"time"
	"loomos/internal/pluginapi"
)

func Init(api pluginapi.HostAPI) error {
	time.Sleep(250 * time.Millisecond)
	return nil
}
`)
	_, err := l.LoadDir(dir)
	if err == nil {
		t.Fatal("LoadDir() = nil, want timeout error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("LoadDir() = %v, want timeout", err)
	}
	if l.Get("slow") != nil {
		t.Fatal("timed out plugin still present")
	}
	_ = h
}

func TestLoadUserPluginsDir(t *testing.T) {
	l, h := newTestLoader(t)
	userRoot := t.TempDir()
	dir := filepath.Join(userRoot, "github.com", "acme", "notes")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"name":"notes","version":"1.0.0","entry":"main.go"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	source := `package main

import (
	"context"
	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

func Init(api pluginapi.HostAPI) error {
	api.Command("notes.ping", func(ctx context.Context, args []any) (any, error) { return "pong", nil })
	api.Page("notes.page", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{Type: uidesc.TypeText, Props: map[string]any{"text": "notes"}}, nil
	})
	return nil
}
`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := l.LoadUserPluginsDir(userRoot)
	if err != nil {
		t.Fatalf("LoadUserPluginsDir() = %v", err)
	}
	if len(loaded) != 1 || loaded[0].Name != "github.com/acme/notes" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if !h.HasPage("notes.page") {
		t.Fatal("user plugin page not registered")
	}
	reply, err := h.ExecCommand(nil, "notes.ping", nil)
	if err != nil || reply != "pong" {
		t.Fatalf("notes.ping = %v, %v", reply, err)
	}
	if err := l.Unload("github.com/acme/notes"); err != nil {
		t.Fatalf("Unload() = %v", err)
	}
	if h.HasPage("notes.page") {
		t.Fatal("user plugin page still registered after unload")
	}
}

func TestLoadUserPluginsRejectsReservedCoreNamespace(t *testing.T) {
	l, _ := newTestLoader(t)
	userRoot := t.TempDir()
	dir := filepath.Join(userRoot, "loomos", "shell")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(`{"name":"shell","entry":"main.go"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc Init(api pluginapi.HostAPI) error { return nil }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := l.LoadUserPluginsDir(userRoot); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("LoadUserPluginsDir() = %v, want reserved namespace error", err)
	}
}

func TestYaegiPluginExtensionsAndManagedProcessUnload(t *testing.T) {
	t.Helper()
	l, h := newTestLoader(t)

	// 1. Adapter, middleware, provider, command wrap and KV registered from Yaegi.
	dir := writePlugin(t, "extensions", `package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"loomos/internal/pluginapi"
)

type mockAdapter struct {
	mu sync.Mutex
}

func (m *mockAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true, Version: "1"}, nil
}
func (m *mockAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	return pluginapi.AgentOpenResult{BackendRef: req.BackendRef, Title: "mock"}, nil
}
func (m *mockAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error { return nil }
func (m *mockAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error { return nil }
func (m *mockAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error { return nil }
func (m *mockAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error { return nil }
func (m *mockAdapter) CloseSession(ctx context.Context, sessionID string) error { return nil }

type memStore struct{}
func (m *memStore) SaveIndex(ctx context.Context, records []pluginapi.SessionRecord) error { return nil }
func (m *memStore) AppendEvents(ctx context.Context, sessionID string, events []pluginapi.AgentEvent) error { return nil }
func (m *memStore) LoadEvents(ctx context.Context, sessionID string, offset int, limit int) ([]pluginapi.AgentEvent, error) { return nil, nil }
func (m *memStore) PutBlob(ctx context.Context, sessionID string, blobID string, data []byte) error { return nil }
func (m *memStore) ReadBlob(ctx context.Context, sessionID string, blobID string, offset int64, limit int64) ([]byte, error) { return nil, nil }
func (m *memStore) DeleteSession(ctx context.Context, sessionID string) error { return nil }

func Init(api pluginapi.HostAPI) error {
	api.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "yaegi.mock", DisplayName: "Yaegi Mock"}, &mockAdapter{})
	api.SessionStoreProvider(5, &memStore{})
	api.AgentMiddleware(5, pluginapi.AgentMiddleware{
		BeforePrompt: func(ctx context.Context, req pluginapi.PromptRequest) (pluginapi.PromptRequest, string, error) {
			req.Text = "mw:" + req.Text
			return req, "", nil
		},
	})
	api.Command("ext.echo", func(ctx context.Context, args []any) (any, error) {
		return fmt.Sprint(args[0]), nil
	})
	api.WrapCommand("ext.echo", 5, pluginapi.CommandMiddleware{
		Before: func(ctx context.Context, call pluginapi.CommandCall) (pluginapi.CommandCall, error) {
			call.Args = []any{"wrapped:" + fmt.Sprint(call.Args[0])}
			return call, nil
		},
	})
	kv, err := api.KV()
	if err != nil { return err }
	if err := kv.Set("k", "v"); err != nil { return err }
	return nil
}
`)
	if _, err := l.LoadDir(dir); err != nil {
		t.Fatalf("LoadDir(extensions) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("yaegi.mock"); !ok {
		t.Fatal("Yaegi adapter not registered")
	}
	if h.SessionStoreProvider() == nil {
		t.Fatal("Yaegi session store provider not registered")
	}
	if len(h.AgentMiddlewares()) != 1 {
		t.Fatal("Yaegi middleware not registered")
	}
	got, err := h.ExecCommand(context.Background(), "ext.echo", []any{"x"})
	if err != nil || got != "wrapped:x" {
		t.Fatalf("ext.echo = %v, %v", got, err)
	}
	if err := l.Unload("extensions"); err != nil {
		t.Fatalf("Unload(extensions) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("yaegi.mock"); ok {
		t.Fatal("adapter leaked after unload")
	}
	if h.SessionStoreProvider() != nil {
		t.Fatal("store provider leaked after unload")
	}
	if len(h.AgentMiddlewares()) != 0 {
		t.Fatal("middleware leaked after unload")
	}
	if _, err := h.ExecCommand(context.Background(), "ext.echo", nil); err == nil {
		t.Fatal("command leaked after unload")
	}

	// 2. Managed subprocess from Yaegi is terminated on unload.
	procDir := writePlugin(t, "proctest", `package main

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"loomos/internal/pluginapi"
)

var (
	mu sync.Mutex
	childPID string
)

func Init(api pluginapi.HostAPI) error {
	api.Command("proc.child", func(ctx context.Context, args []any) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return childPID, nil
	})
	_, err := api.SpawnProcess(pluginapi.ProcessSpec{
		Command: "sh",
		Args: []string{"-c", "sleep 30 & echo $!; wait"},
		OnLines: func(lines []string) {
			for _, line := range lines {
				if _, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
					mu.Lock()
					childPID = strings.TrimSpace(line)
					mu.Unlock()
				}
			}
		},
	})
	return err
}
`)
	if _, err := l.LoadDir(procDir); err != nil {
		t.Fatalf("LoadDir(proctest) = %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	var pidStr string
	for time.Now().Before(deadline) {
		v, err := h.ExecCommand(context.Background(), "proc.child", nil)
		if err == nil {
			pidStr, _ = v.(string)
			if pidStr != "" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pidStr == "" {
		t.Fatal("did not observe managed process child pid")
	}
	pid, _ := strconv.Atoi(pidStr)
	if err := l.Unload("proctest"); err != nil {
		t.Fatalf("Unload(proctest) = %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("managed process child %d still alive after plugin unload", pid)
}

func TestPluginStdlibLogIsolationInCallbacks(t *testing.T) {
	l, h := newTestLoader(t)
	logDir := t.TempDir()
	logger, err := logging.New(logging.Options{Dir: logDir})
	if err != nil {
		t.Fatalf("logging.New() = %v", err)
	}
	h.SetLogger(logger)
	restore := logger.RedirectStandard()
	defer restore()
	defer func() { _ = logger.Close() }()

	srcA := `package main

import (
	"context"
	"io"
	"log"

	"loomos/internal/pluginapi"
)

func Init(api pluginapi.HostAPI) error {
	api.Command("a.log", func(ctx context.Context, args []any) (any, error) {
		log.SetPrefix("A:")
		log.SetFlags(0)
		log.Printf("a pkg callback")
		log.Default().Printf("a default callback")
		return nil, nil
	})
	api.Command("a.mute", func(ctx context.Context, args []any) (any, error) {
		log.SetOutput(io.Discard)
		log.Printf("a muted")
		return nil, nil
	})
	api.Command("a.fatal", func(ctx context.Context, args []any) (any, error) {
		log.Fatalf("a fatal boom")
		return nil, nil
	})
	return nil
}
`
	srcB := `package main

import (
	"context"
	"log"

	"loomos/internal/pluginapi"
)

func Init(api pluginapi.HostAPI) error {
	api.Command("b.log", func(ctx context.Context, args []any) (any, error) {
		log.SetPrefix("B:")
		log.SetFlags(0)
		log.Printf("b pkg callback")
		log.Default().Printf("b default callback")
		return nil, nil
	})
	return nil
}
`
	if _, err := l.LoadDir(writePlugin(t, "plugina", srcA)); err != nil {
		t.Fatalf("LoadDir(plugina) = %v", err)
	}
	if _, err := l.LoadDir(writePlugin(t, "pluginb", srcB)); err != nil {
		t.Fatalf("LoadDir(pluginb) = %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		for _, cmd := range []string{"a.log", "b.log"} {
			wg.Add(1)
			go func(cmd string) {
				defer wg.Done()
				if _, err := h.ExecCommand(context.Background(), cmd, nil); err != nil {
					t.Errorf("ExecCommand(%s) = %v", cmd, err)
				}
			}(cmd)
		}
	}
	wg.Wait()

	if _, err := h.ExecCommand(context.Background(), "a.fatal", nil); err == nil {
		t.Fatal("a.fatal should panic and be recovered")
	}
	if _, err := h.ExecCommand(context.Background(), "b.log", nil); err != nil {
		t.Fatalf("b.log after a.fatal = %v", err)
	}
	if _, err := h.ExecCommand(context.Background(), "a.mute", nil); err != nil {
		t.Fatalf("a.mute = %v", err)
	}
	log.Printf("host stdlib log")

	path := filepath.Join(logDir, "loomos-"+time.Now().Format("2006-01-02")+".log")
	records := readLogRecords(t, path)
	var aCount, bCount int
	var sawHost bool
	for _, rec := range records {
		msg, _ := rec["msg"].(string)
		plugin, _ := rec["plugin"].(string)
		component, _ := rec["component"].(string)
		if strings.Contains(msg, "a muted") {
			t.Fatalf("muted plugin log was written: %#v", rec)
		}
		switch plugin {
		case "local/plugina":
			if strings.Contains(msg, "b ") {
				t.Fatalf("plugin A record contains plugin B message: %#v", rec)
			}
			if strings.Contains(msg, "a pkg callback") {
				if !strings.Contains(msg, "A:") {
					t.Fatalf("A prefix missing: %#v", rec)
				}
				aCount++
			}
			if strings.Contains(msg, "a default callback") {
				aCount++
			}
		case "local/pluginb":
			if strings.Contains(msg, "a ") {
				t.Fatalf("plugin B record contains plugin A message: %#v", rec)
			}
			if strings.Contains(msg, "b pkg callback") {
				if !strings.Contains(msg, "B:") {
					t.Fatalf("B prefix missing: %#v", rec)
				}
				bCount++
			}
			if strings.Contains(msg, "b default callback") {
				bCount++
			}
		case "":
			if component == "stdlib" && strings.Contains(msg, "host stdlib log") {
				sawHost = true
			}
		}
	}
	if aCount < 10 {
		t.Fatalf("plugin A callback records = %d, want >= 10", aCount)
	}
	if bCount < 12 {
		t.Fatalf("plugin B callback records = %d, want >= 12", bCount)
	}
	if !sawHost {
		t.Fatal("host stdlib log record not found")
	}
}
