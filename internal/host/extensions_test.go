package host_test

import (
	"context"
	"testing"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/host"
	"loomos/internal/pluginapi"
)

type fakeStore struct{ id string }

func (f *fakeStore) SaveIndex(ctx context.Context, records []pluginapi.SessionRecord) error {
	return nil
}
func (f *fakeStore) AppendEvents(ctx context.Context, sessionID string, events []pluginapi.AgentEvent) error {
	return nil
}
func (f *fakeStore) LoadEvents(ctx context.Context, sessionID string, offset int, limit int) ([]pluginapi.AgentEvent, error) {
	return []pluginapi.AgentEvent{{Type: f.id}}, nil
}
func (f *fakeStore) PutBlob(ctx context.Context, sessionID string, blobID string, data []byte) error {
	return nil
}
func (f *fakeStore) ReadBlob(ctx context.Context, sessionID string, blobID string, offset int64, limit int64) ([]byte, error) {
	return nil, nil
}
func (f *fakeStore) DeleteSession(ctx context.Context, sessionID string) error { return nil }

func TestProviderPriorityAndFallback(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	low := h.Scope(root, "low")
	high := h.Scope(root, "high")
	pLow := &fakeStore{id: "low"}
	pHigh := &fakeStore{id: "high"}
	disposeLow := low.SessionStoreProvider(10, pLow)
	disposeHigh := high.SessionStoreProvider(20, pHigh)
	providerID := func() string {
		events, err := h.SessionStoreProvider().LoadEvents(context.Background(), "s", 0, 0)
		if err != nil || len(events) == 0 {
			return ""
		}
		return events[0].Type
	}
	if got := providerID(); got != "high" {
		t.Fatalf("highest priority provider = %q, want high", got)
	}
	disposeHigh()
	if got := providerID(); got != "low" {
		t.Fatalf("fallback provider = %q, want low", got)
	}
	disposeLow()
	if got := h.SessionStoreProvider(); got != nil {
		t.Fatalf("provider after dispose = %#v, want nil", got)
	}
}

func TestCommandMiddlewarePriorityAliasAndRestore(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	scope := h.Scope(root, "p")
	scope.Command("orig", func(ctx context.Context, args []any) (any, error) {
		return "handler:" + args[0].(string), nil
	})
	var order []string
	mw10 := scope.WrapCommand("orig", 10, pluginapi.CommandMiddleware{
		Before: func(ctx context.Context, call pluginapi.CommandCall) (pluginapi.CommandCall, error) {
			order = append(order, "before10")
			call.Args[0] = call.Args[0].(string) + "+10"
			return call, nil
		},
		After: func(ctx context.Context, call pluginapi.CommandCall, result any, err error) (any, error) {
			order = append(order, "after10")
			return result.(string) + "|10", nil
		},
	})
	mw20 := scope.WrapCommand("orig*", 20, pluginapi.CommandMiddleware{
		Before: func(ctx context.Context, call pluginapi.CommandCall) (pluginapi.CommandCall, error) {
			order = append(order, "before20")
			call.Args[0] = call.Args[0].(string) + "+20"
			return call, nil
		},
		After: func(ctx context.Context, call pluginapi.CommandCall, result any, err error) (any, error) {
			order = append(order, "after20")
			return result.(string) + "|20", nil
		},
	})
	got, err := h.ExecCommand(context.Background(), "orig", []any{"x"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "handler:x+10+20|20|10" {
		t.Fatalf("result = %v", got)
	}
	wantOrder := []string{"before10", "before20", "after20", "after10"}
	if len(order) != len(wantOrder) {
		t.Fatalf("order = %v, want %v", order, wantOrder)
	}
	for i := range wantOrder {
		if order[i] != wantOrder[i] {
			t.Fatalf("order = %v, want %v", order, wantOrder)
		}
	}
	mw20()
	mw10()
	got, err = h.ExecCommand(context.Background(), "orig", []any{"y"})
	if err != nil || got != "handler:y" {
		t.Fatalf("after middleware dispose = %v, %v", got, err)
	}
}

func TestScopedKVIsolationAndPersistence(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	h.SetStateRoot(t.TempDir())
	a := h.Scope(root, "github.com/acme/a")
	b := h.Scope(root, "github.com/acme/b")
	ka, err := a.KV()
	if err != nil {
		t.Fatal(err)
	}
	kb, err := b.KV()
	if err != nil {
		t.Fatal(err)
	}
	if err := ka.Set("token", "abc"); err != nil {
		t.Fatal(err)
	}
	if err := ka.Set("n", 3); err != nil {
		t.Fatal(err)
	}
	if v, ok := ka.Get("token"); !ok || v != "abc" {
		t.Fatalf("ka.Get token = %v, %v", v, ok)
	}
	if _, ok := kb.Get("token"); ok {
		t.Fatal("KV leaked across plugins")
	}
	ka2, _ := h.Scope(root, "github.com/acme/a").KV()
	if v, ok := ka2.Get("n"); !ok || v.(float64) != 3 {
		t.Fatalf("KV not persisted: %v, %v", v, ok)
	}
	m := ka2.List()
	if len(m) != 2 {
		t.Fatalf("KV List = %#v", m)
	}
	if err := ka2.Delete("token"); err != nil {
		t.Fatal(err)
	}
	if _, ok := ka2.Get("token"); ok {
		t.Fatal("KV key not deleted")
	}
}

func TestAgentMiddlewarePriorityOrder(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	scope := h.Scope(root, "mw")
	var order []string
	scope.AgentMiddleware(10, pluginapi.AgentMiddleware{
		BeforePrompt: func(ctx context.Context, req pluginapi.PromptRequest) (pluginapi.PromptRequest, string, error) {
			order = append(order, "10")
			return req, "", nil
		},
	})
	scope.AgentMiddleware(5, pluginapi.AgentMiddleware{
		BeforePrompt: func(ctx context.Context, req pluginapi.PromptRequest) (pluginapi.PromptRequest, string, error) {
			order = append(order, "5")
			return req, "", nil
		},
	})
	for _, mw := range h.AgentMiddlewares() {
		if mw.BeforePrompt != nil {
			_, _, _ = mw.BeforePrompt(context.Background(), pluginapi.PromptRequest{})
		}
	}
	if len(order) != 2 || order[0] != "5" || order[1] != "10" {
		t.Fatalf("middleware order = %v, want [5 10]", order)
	}
}

type stubAdapter struct{}

func (s *stubAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true}, nil
}
func (s *stubAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	return pluginapi.AgentOpenResult{}, nil
}
func (s *stubAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	return nil
}
func (s *stubAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	return nil
}
func (s *stubAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	return nil
}
func (s *stubAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	return nil
}
func (s *stubAdapter) CloseSession(ctx context.Context, sessionID string) error { return nil }

func TestAgentAdapterChangeEvents(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	var events []string
	disposeListener := h.OnListener("loomos:adapters.changed", func(payload any) {
		id, _ := payload.(string)
		events = append(events, id)
	})
	defer disposeListener()
	scope := h.Scope(root, "adapters")
	dispose := scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "pi", DisplayName: "Pi"}, &stubAdapter{})
	if len(events) != 1 || events[0] != "pi" {
		t.Fatalf("events after register = %v, want [pi]", events)
	}
	if _, ok := h.AgentAdapterByID("pi"); !ok {
		t.Fatal("adapter not registered")
	}
	dispose()
	if len(events) != 2 || events[1] != "pi" {
		t.Fatalf("events after dispose = %v, want [pi pi]", events)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("adapter still registered after dispose")
	}
}
