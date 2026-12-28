package yaegi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/host"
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

func TestLoadBuiltinPluginsAndUnloadHello(t *testing.T) {
	l, h := newTestLoader(t)
	loaded, err := l.LoadCorePlugins(os.DirFS(pluginDir(t)))
	if err != nil {
		t.Fatalf("LoadCorePlugins() = %v", err)
	}
	if len(loaded) != 4 {
		t.Fatalf("loaded %d plugins, want 4", len(loaded))
	}
	if !h.HasPage("shell") || !h.HasPage("hello") || !h.HasPage("agent") {
		t.Fatalf("expected shell, hello and agent pages, got shell=%v hello=%v agent=%v",
			h.HasPage("shell"), h.HasPage("hello"), h.HasPage("agent"))
	}
	if _, ok := h.SignalValue("hello.draft"); !ok {
		t.Fatal("hello.draft signal was not registered")
	}
	h.Navigate("hello")
	if h.CurrentPage() != "hello" {
		t.Fatalf("CurrentPage() = %q, want hello", h.CurrentPage())
	}

	if err := h.SetSignalValue("hello.draft", "write tests"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(nil, "hello.add", nil); err != nil {
		t.Fatalf("hello.add command failed: %v", err)
	}
	items, ok := h.SignalValue("hello.items")
	if !ok {
		t.Fatal("hello.items missing")
	}
	list, ok := items.([]any)
	if !ok || len(list) != 1 || list[0] != "write tests" {
		t.Fatalf("hello.items = %#v, want [write tests]", items)
	}

	if len(h.SlotContributions("header")) != 2 {
		t.Fatalf("header contributions = %d, want 2", len(h.SlotContributions("header")))
	}
	if len(h.SlotContributions("sidebar")) != 2 {
		t.Fatalf("sidebar contributions = %d, want 2", len(h.SlotContributions("sidebar")))
	}
	reply, err := h.ExecCommand(nil, "model.complete", []any{"loomos"})
	if err != nil || !strings.Contains(fmt.Sprint(reply), "Hello, loomos!") {
		t.Fatalf("model.complete = %v, %v", reply, err)
	}

	if err := l.Unload("loomos/hello"); err != nil {
		t.Fatalf("Unload(hello) = %v", err)
	}
	if h.HasPage("hello") {
		t.Fatal("hello page still registered after unload")
	}
	if h.HasPage("shell") == false {
		t.Fatal("shell page disappeared after unloading hello")
	}
	if _, ok := h.SignalValue("hello.draft"); ok {
		t.Fatal("hello.draft still registered after unload")
	}
	if _, err := h.ExecCommand(nil, "hello.add", nil); err == nil {
		t.Fatal("hello.add command still registered after unload")
	}
	if len(h.SlotContributions("header")) != 1 || len(h.SlotContributions("sidebar")) != 1 {
		t.Fatal("hello slot contributions still registered after unload")
	}
	if !h.HasPage("agent") {
		t.Fatal("agent page disappeared after unloading hello")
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
