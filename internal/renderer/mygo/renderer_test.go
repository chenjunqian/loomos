package renderer_test

import (
	"path/filepath"
	"testing"

	cordis "github.com/chenjunqian/cordis-go"
	"github.com/egoist/mygo/ui"

	"loomos/internal/host"
	loader "loomos/internal/loader/yaegi"
	"loomos/internal/pluginapi"
	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/uidesc"
)

func setup(t *testing.T, pluginNames ...string) (*host.Host, *loader.Loader) {
	t.Helper()
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range pluginNames {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}
	return h, l
}

func TestAgentChatAndPluginUnload(t *testing.T) {
	h, l := setup(t, "shell", "model-echo", "agent")
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)

	tt.Frame()
	if !tt.HasText("AI Agent - Hello World") {
		t.Fatalf("agent page not rendered; texts=%q", tt.Texts())
	}
	if !tt.HasText("loomos AI Agent") {
		t.Fatalf("agent header slot not rendered; texts=%q", tt.Texts())
	}
	if !tt.HasText("Plugin agent ready") {
		t.Fatalf("agent status not rendered; texts=%q", tt.Texts())
	}

	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("click Agent input: %v", err)
	}
	for _, ch := range []string{"l", "o", "o", "m", "o", "s"} {
		tt.Type(ch)
		if !tt.Focused("Agent input") {
			t.Fatalf("agent input lost focus after %q", ch)
		}
	}
	if got, _ := h.SignalValue("agent.draft"); got != "loomos" {
		t.Fatalf("agent.draft = %#v, want loomos", got)
	}
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	wantReply := "Hello, loomos! I am a plugin AI agent using the echo model."
	if !tt.HasText(wantReply) {
		t.Fatalf("agent reply not rendered; texts=%q", tt.Texts())
	}
	if got, _ := h.SignalValue("agent.draft"); got != "" {
		t.Fatalf("agent.draft after send = %#v, want empty", got)
	}
	messages, _ := h.SignalValue("agent.messages")
	list, ok := messages.([]any)
	if !ok || len(list) != 2 {
		t.Fatalf("agent.messages = %#v, want 2 messages", messages)
	}

	if _, err := h.ExecCommand(nil, "agent.clear", nil); err != nil {
		t.Fatalf("agent.clear: %v", err)
	}
	tt.Frame()
	if tt.HasText(wantReply) {
		t.Fatalf("transcript not cleared; texts=%q", tt.Texts())
	}

	// The model is a plugin too: unloading it must degrade the agent, not crash it.
	if err := l.Unload("model-echo"); err != nil {
		t.Fatalf("Unload(model-echo) = %v", err)
	}
	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("click Agent input after model unload: %v", err)
	}
	tt.Type("again")
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send after model unload: %v", err)
	}
	if !tt.HasText("Model plugin unavailable") {
		t.Fatalf("missing model-unavailable status; texts=%q", tt.Texts())
	}

	// Unloading the agent plugin restores the shell's defaults.
	if err := l.Unload("agent"); err != nil {
		t.Fatalf("Unload(agent) = %v", err)
	}
	tt.Frame()
	if tt.HasText("loomos AI Agent") {
		t.Fatal("agent header still rendered after unload")
	}
	if !tt.HasText("loomos") || !tt.HasText("Welcome to loomos") {
		t.Fatalf("shell defaults not restored after agent unload; texts=%q", tt.Texts())
	}
}

func TestInternalPluginUISlotsAreExtendable(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shell", "agent"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}
	scope := h.Scope(root, "third.party")
	scope.Slot("sidebar.brand", pluginapi.SlotReplace, 50, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{{Type: uidesc.TypeText, Props: map[string]any{"text": "Third-party brand"}}}, nil
	})
	scope.Slot("sidebar.sessions", pluginapi.SlotAppend, 50, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{{Type: uidesc.TypeText, Props: map[string]any{"text": "Third-party session"}}}, nil
	})
	scope.Slot("chat.composer.actions", pluginapi.SlotAppend, 50, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{{Type: uidesc.TypeText, Props: map[string]any{"text": "Third-party action"}}}, nil
	})
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	for _, want := range []string{"Third-party brand", "Third-party session", "Third-party action"} {
		if !tt.HasText(want) {
			t.Fatalf("third-party slot contribution %q missing; texts=%q", want, tt.Texts())
		}
	}
	if !tt.HasText("Meet loomos Harness") || !tt.HasText("New Session") {
		t.Fatalf("default internal UI missing; texts=%q", tt.Texts())
	}
}

func TestStaticRendererRendersTree(t *testing.T) {
	tree := uidescTree()
	r := renderer.NewStatic(tree)
	tt := ui.NewTester(r.View, 400, 300)
	if !tt.HasText("Static title") {
		t.Fatalf("static tree not rendered; texts=%q", tt.Texts())
	}
}

func uidescTree() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		Props: map[string]any{"padding": 12, "gap": 8, "fill": true},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeText, Props: map[string]any{"text": "Static title"}},
		},
	}
}

func TestShowAndSlotWrap(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	scope := h.Scope(root, "test")
	if _, _, err := scope.Signal("test.show", false); err != nil {
		t.Fatal(err)
	}
	scope.Page("main", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{
			Type:  uidesc.TypeColumn,
			Props: map[string]any{"fill": true},
			Children: []uidesc.DescNode{
				{Type: uidesc.TypeText, Props: map[string]any{"text": "Always"}},
				{
					Type: uidesc.TypeShow,
					Bind: map[string]string{"when": "signal:test.show"},
					Children: []uidesc.DescNode{
						{Type: uidesc.TypeText, Props: map[string]any{"text": "Visible"}},
					},
				},
				{
					Type:  uidesc.TypeSlot,
					Props: map[string]any{"name": "box"},
					Children: []uidesc.DescNode{
						{Type: uidesc.TypeText, Props: map[string]any{"text": "default"}},
					},
				},
			},
		}, nil
	})
	scope.Slot("box", pluginapi.SlotWrap, 1, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		children := []uidesc.DescNode{{Type: uidesc.TypeText, Props: map[string]any{"text": "wrapped-before"}}}
		children = append(children, ctx.Children...)
		return []uidesc.DescNode{{Type: uidesc.TypeColumn, Props: map[string]any{"gap": 4}, Children: children}}, nil
	})
	h.Navigate("main")
	if !h.HasPage("main") {
		t.Fatal("page not registered")
	}
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 400, 300)
	if !tt.HasText("Always") || !tt.HasText("default") || !tt.HasText("wrapped-before") {
		t.Fatalf("initial render missing expected texts: %q", tt.Texts())
	}
	if tt.HasText("Visible") {
		t.Fatal("Show rendered while signal is false")
	}
	if err := h.SetSignalValue("test.show", true); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Visible") {
		t.Fatalf("Show did not render after signal flip: %q", tt.Texts())
	}
}
