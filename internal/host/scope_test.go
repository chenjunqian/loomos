package host

import (
	"context"
	"sync"
	"testing"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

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
