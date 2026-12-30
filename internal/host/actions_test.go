package host

import (
	"strings"
	"sync"
	"testing"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

type fakeWindowController struct {
	mu        sync.Mutex
	opened    map[string]pluginapi.WindowSpec
	closed    []string
	focus     []string
	closedFns map[string]func()
}

func (f *fakeWindowController) Open(key string, spec pluginapi.WindowSpec, onClosed func()) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.opened == nil {
		f.opened = map[string]pluginapi.WindowSpec{}
	}
	if f.closedFns == nil {
		f.closedFns = map[string]func(){}
	}
	f.opened[key] = spec
	f.closedFns[key] = onClosed
	return nil
}

func (f *fakeWindowController) Close(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, key)
	if fn := f.closedFns[key]; fn != nil {
		delete(f.closedFns, key)
		fn()
	}
	return true
}

func (f *fakeWindowController) Focus(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.focus = append(f.focus, key)
	return true
}

func (f *fakeWindowController) snapshot() (map[string]pluginapi.WindowSpec, []string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	opened := map[string]pluginapi.WindowSpec{}
	for k, v := range f.opened {
		opened[k] = v
	}
	return opened, append([]string(nil), f.closed...), append([]string(nil), f.focus...)
}

type fakeSecretBackend struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (f *fakeSecretBackend) Get(key string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.data[key]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), v...), true, nil
}

func (f *fakeSecretBackend) Set(key string, value []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data == nil {
		f.data = map[string][]byte{}
	}
	f.data[key] = append([]byte(nil), value...)
	return nil
}

func (f *fakeSecretBackend) Delete(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.data, key)
	return nil
}

func TestScopePluginWindowsAndURLBoundary(t *testing.T) {
	root := cordis.New()
	h := New()
	h.SetStateRoot(t.TempDir())
	ctl := &fakeWindowController{}
	h.SetWindowController(ctl)
	var openedURL string
	h.SetURLOpener(func(raw string) error {
		openedURL = raw
		return nil
	})
	scope := h.Scope(root, "loomos/test")
	scope.Page("test.page", func(pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{Type: uidesc.TypeText, Props: map[string]any{"text": "window"}}, nil
	})

	if err := scope.OpenWindow(pluginapi.WindowSpec{ID: "missing", Page: "nope"}); err == nil {
		t.Fatal("OpenWindow with unregistered page succeeded")
	}
	otherScopeForPage := h.Scope(root, "third.party")
	if err := otherScopeForPage.OpenWindow(pluginapi.WindowSpec{ID: "steal", Page: "test.page"}); err == nil {
		t.Fatal("another plugin opened a page it does not own")
	}
	if err := scope.OpenWindow(pluginapi.WindowSpec{ID: "bad/id", Page: "test.page"}); err == nil {
		t.Fatal("OpenWindow with invalid id succeeded")
	}
	if err := scope.OpenWindow(pluginapi.WindowSpec{ID: "badbg", Page: "test.page", Background: "url(x)"}); err == nil {
		t.Fatal("OpenWindow with invalid background succeeded")
	}

	if err := scope.OpenWindow(pluginapi.WindowSpec{
		ID: "settings", Title: "Settings", Page: "test.page",
		Width: 64, Height: 64, Modal: true, Background: "#112233",
	}); err != nil {
		t.Fatalf("OpenWindow() = %v", err)
	}
	opened, closed, focus := ctl.snapshot()
	spec, ok := opened["loomos/test/settings"]
	if !ok {
		t.Fatalf("window not opened: %#v", opened)
	}
	if spec.Width != 320 || spec.Height != 240 || !spec.Modal || spec.Background != "#112233" {
		t.Fatalf("normalized spec = %#v", spec)
	}
	// Opening the same window again focuses the existing instance.
	if err := scope.OpenWindow(pluginapi.WindowSpec{ID: "settings", Page: "test.page"}); err != nil {
		t.Fatalf("second OpenWindow() = %v", err)
	}
	_, _, focus = ctl.snapshot()
	if len(focus) != 1 || focus[0] != "loomos/test/settings" {
		t.Fatalf("focus = %v", focus)
	}

	// Another plugin cannot close this plugin's window.
	other := h.Scope(root, "third.party")
	if err := other.CloseWindow("settings"); err != nil {
		t.Fatalf("other CloseWindow() = %v", err)
	}
	_, closed, _ = ctl.snapshot()
	if len(closed) != 0 {
		t.Fatalf("other plugin closed window: %v", closed)
	}

	if err := scope.CloseWindow("settings"); err != nil {
		t.Fatalf("CloseWindow() = %v", err)
	}
	_, closed, _ = ctl.snapshot()
	if len(closed) != 1 || closed[0] != "loomos/test/settings" {
		t.Fatalf("closed = %v", closed)
	}

	for _, bad := range []string{"file:///etc/passwd", "javascript:alert(1)", "not a url", ""} {
		if err := scope.OpenExternalURL(bad); err == nil {
			t.Fatalf("OpenExternalURL(%q) succeeded", bad)
		}
	}
	if err := scope.OpenExternalURL("https://example.com/login?x=1"); err != nil {
		t.Fatalf("OpenExternalURL(https) = %v", err)
	}
	if openedURL != "https://example.com/login?x=1" {
		t.Fatalf("openedURL = %q", openedURL)
	}

	// Reopen and verify plugin unload closes the window.
	if err := scope.OpenWindow(pluginapi.WindowSpec{ID: "settings", Page: "test.page"}); err != nil {
		t.Fatalf("reopen OpenWindow() = %v", err)
	}
	root.Fiber().Dispose()
	_, closed, _ = ctl.snapshot()
	if len(closed) != 2 {
		t.Fatalf("window not closed on plugin dispose: %v", closed)
	}
	if err := scope.OpenWindow(pluginapi.WindowSpec{ID: "settings", Page: "test.page"}); err == nil {
		t.Fatal("OpenWindow on disposed scope succeeded")
	}
}

func TestScopeSecretsArePluginScoped(t *testing.T) {
	root := cordis.New()
	h := New()
	backend := &fakeSecretBackend{}
	h.SetSecretBackend(backend)
	a := h.Scope(root, "plugin.a")
	b := h.Scope(root, "plugin.b")

	sa, err := a.Secrets()
	if err != nil {
		t.Fatalf("Secrets(a) = %v", err)
	}
	sb, err := b.Secrets()
	if err != nil {
		t.Fatalf("Secrets(b) = %v", err)
	}
	if err := sa.Set("provider-key", "secret-a"); err != nil {
		t.Fatalf("Set() = %v", err)
	}
	got, ok, err := sa.Get("provider-key")
	if err != nil || !ok || got != "secret-a" {
		t.Fatalf("Get() = %q, %v, %v", got, ok, err)
	}
	if _, ok, err := sb.Get("provider-key"); err != nil || ok {
		t.Fatalf("other plugin read secret: ok=%v err=%v", ok, err)
	}
	if err := sb.Set("provider-key", "secret-b"); err != nil {
		t.Fatalf("Set(b) = %v", err)
	}
	if _, _, err := sa.Get("bad key"); err == nil {
		t.Fatal("invalid secret key accepted")
	}
	if err := sa.Set("", "x"); err == nil {
		t.Fatal("empty secret key accepted")
	}
	if err := sa.Set("x", ""); err == nil {
		t.Fatal("empty secret value accepted")
	}
	if err := sa.Set("big", strings.Repeat("x", maxSecretValueBytes+1)); err == nil {
		t.Fatal("oversized secret accepted")
	}
	if err := sa.Delete("provider-key"); err != nil {
		t.Fatalf("Delete() = %v", err)
	}
	if _, ok, err := sa.Get("provider-key"); err != nil || ok {
		t.Fatalf("secret still present: ok=%v err=%v", ok, err)
	}
	if got, ok, err := sb.Get("provider-key"); err != nil || !ok || got != "secret-b" {
		t.Fatalf("plugin b secret affected: %q, %v, %v", got, ok, err)
	}

	noBackendRoot := cordis.New()
	defer noBackendRoot.Fiber().Dispose()
	h2 := New()
	sc := h2.Scope(noBackendRoot, "plugin.c")
	store, err := sc.Secrets()
	if err != nil {
		t.Fatalf("Secrets without backend = %v", err)
	}
	if err := store.Set("k", "v"); err == nil {
		t.Fatal("Set without backend succeeded")
	}
}
