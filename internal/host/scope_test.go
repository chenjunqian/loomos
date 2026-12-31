package host

import (
	"context"
	"sync"
	"testing"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

func TestScopePickFolder(t *testing.T) {
	root := cordis.New()
	h := New()
	scope := h.Scope(root, "test-plugin")

	if _, _, err := scope.PickFolder(context.Background(), "Choose", ""); err == nil {
		t.Fatal("PickFolder without installed picker succeeded")
	}

	var gotTitle, gotDefault string
	h.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		gotTitle = title
		gotDefault = defaultPath
		return "/tmp/workspace", true, nil
	})
	path, ok, err := scope.PickFolder(context.Background(), "Choose workspace", "/tmp")
	if err != nil {
		t.Fatalf("PickFolder() = %v", err)
	}
	if !ok || path != "/tmp/workspace" {
		t.Fatalf("PickFolder() = (%q, %v), want (/tmp/workspace, true)", path, ok)
	}
	if gotTitle != "Choose workspace" || gotDefault != "/tmp" {
		t.Fatalf("picker args = (%q, %q)", gotTitle, gotDefault)
	}

	root.Fiber().Dispose()
	if _, _, err := scope.PickFolder(context.Background(), "Choose", ""); err == nil {
		t.Fatal("PickFolder on disposed scope succeeded")
	}
}

func TestScopePickFiles(t *testing.T) {
	root := cordis.New()
	h := New()
	scope := h.Scope(root, "test-plugin")

	if _, err := scope.PickFiles(context.Background(), "Attach", true); err == nil {
		t.Fatal("PickFiles without installed picker succeeded")
	}

	var gotTitle string
	var gotMultiple bool
	h.SetFilePicker(func(ctx context.Context, title string, multiple bool) ([]string, error) {
		gotTitle = title
		gotMultiple = multiple
		return []string{"/tmp/a.txt", " ", "/tmp/b.png"}, nil
	})
	paths, err := scope.PickFiles(context.Background(), "Attach files", true)
	if err != nil {
		t.Fatalf("PickFiles() = %v", err)
	}
	if len(paths) != 2 || paths[0] != "/tmp/a.txt" || paths[1] != "/tmp/b.png" {
		t.Fatalf("PickFiles() = %v, want [/tmp/a.txt /tmp/b.png]", paths)
	}
	if gotTitle != "Attach files" || !gotMultiple {
		t.Fatalf("picker args = (%q, %v)", gotTitle, gotMultiple)
	}

	root.Fiber().Dispose()
	if _, err := scope.PickFiles(context.Background(), "Attach", true); err == nil {
		t.Fatal("PickFiles on disposed scope succeeded")
	}
}

func TestScopeResourcesUnwindInReverseOrder(t *testing.T) {
	root := cordis.New()
	h := New()
	var mu sync.Mutex
	var order []string
	h.debugDispose = func(label string) {
		mu.Lock()
		order = append(order, label)
		mu.Unlock()
	}

	scope := h.Scope(root, "test-plugin")
	if _, _, err := scope.Signal("test.signal", 1); err != nil {
		t.Fatalf("Signal() = %v", err)
	}
	scope.Command("test.command", func(ctx context.Context, args []any) (any, error) { return nil, nil })
	scope.Page("test.page", func(ctx pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{Type: uidesc.TypeText, Props: map[string]any{"text": "x"}}, nil
	})
	scope.Slot("test.slot", pluginapi.SlotAppend, 1, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return nil, nil
	})

	root.Fiber().Dispose()

	want := []string{"slot:test.slot", "page:test.page", "command:test.command", "signal:test.signal"}
	if len(order) != len(want) {
		t.Fatalf("dispose order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("dispose order = %v, want %v", order, want)
		}
	}
	if h.HasPage("test.page") {
		t.Fatal("page still registered after dispose")
	}
	if _, ok := h.SignalValue("test.signal"); ok {
		t.Fatal("signal still registered after dispose")
	}
}

func TestScopeOpenPath(t *testing.T) {
	root := cordis.New()
	h := New()
	scope := h.Scope(root, "test-plugin")

	if err := scope.OpenPath("/tmp/workspace"); err == nil {
		t.Fatal("OpenPath without installed opener succeeded")
	}
	var opened string
	h.SetPathOpener(func(path string) error {
		opened = path
		return nil
	})
	if err := scope.OpenPath("/tmp/workspace"); err != nil {
		t.Fatalf("OpenPath() = %v", err)
	}
	if opened != "/tmp/workspace" {
		t.Fatalf("opened path = %q", opened)
	}
	if err := scope.OpenPath(""); err == nil {
		t.Fatal("OpenPath with empty path succeeded")
	}
	root.Fiber().Dispose()
	if err := scope.OpenPath("/tmp/workspace"); err == nil {
		t.Fatal("OpenPath on disposed scope succeeded")
	}
}
