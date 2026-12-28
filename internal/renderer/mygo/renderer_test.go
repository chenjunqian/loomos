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

func TestHelloInteractiveBindingFocusAndUnload(t *testing.T) {
	h, l := setup(t, "shell", "hello")
	h.Navigate("hello")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)

	if !tt.HasText("Hello plugin") {
		t.Fatalf("hello page not rendered; texts=%q", tt.Texts())
	}
	if !tt.HasText("loomos + hello plugin") {
		t.Fatalf("hello header slot replace not rendered; texts=%q", tt.Texts())
	}
	if !tt.HasText("Hello") {
		t.Fatalf("hello sidebar append not rendered; texts=%q", tt.Texts())
	}

	if err := tt.Click("Task input"); err != nil {
		t.Fatalf("click Task input: %v", err)
	}
	if !tt.Focused("Task input") {
		t.Fatal("Task input did not take focus")
	}
	for _, ch := range []string{"a", "b", "c"} {
		tt.Type(ch)
		if !tt.Focused("Task input") {
			t.Fatalf("focus lost after typing %q", ch)
		}
	}
	if got, _ := h.SignalValue("hello.draft"); got != "abc" {
		t.Fatalf("hello.draft = %#v, want abc", got)
	}

	if err := tt.Click("Add"); err != nil {
		t.Fatalf("click Add: %v", err)
	}
	if got, _ := h.SignalValue("hello.draft"); got != "" {
		t.Fatalf("hello.draft after Add = %#v, want empty", got)
	}
	items, _ := h.SignalValue("hello.items")
	list, ok := items.([]any)
	if !ok || len(list) != 1 || list[0] != "abc" {
		t.Fatalf("hello.items = %#v, want [abc]", items)
	}
	if !tt.HasText("abc") {
		t.Fatalf("list item not rendered; texts=%q", tt.Texts())
	}
	if !tt.HasText("Added: abc") {
		t.Fatalf("status binding not updated; texts=%q", tt.Texts())
	}

	if err := l.Unload("hello"); err != nil {
		t.Fatalf("Unload(hello) = %v", err)
	}
	tt.Frame()
	if tt.HasText("loomos + hello plugin") {
		t.Fatal("hello header still rendered after unload")
	}
	if tt.HasText("Hello") {
		t.Fatal("hello sidebar entry still rendered after unload")
	}
	if !tt.HasText("loomos") {
		t.Fatalf("default shell header not restored; texts=%q", tt.Texts())
	}
	if !tt.HasText("Welcome to loomos") {
		t.Fatalf("default shell content not restored; texts=%q", tt.Texts())
	}
}

func TestAgentHelloWorldAndPluginUnload(t *testing.T) {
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

	if err := tt.Click("Clear chat"); err != nil {
		t.Fatalf("click Clear chat: %v", err)
	}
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
