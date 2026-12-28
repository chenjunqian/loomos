package renderer_test

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	cordis "github.com/chenjunqian/cordis-go"
	"github.com/egoist/mygo/ui"

	"loomos/internal/agentrt"
	"loomos/internal/host"
	loader "loomos/internal/loader/yaegi"
	"loomos/internal/pluginapi"
	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/sessionstore"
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

func TestDynamicCommandArgsFromForAndSignal(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	scope := h.Scope(root, "test.args")
	_, _, _ = scope.Signal("test.pick", "chosen")
	_, _, _ = scope.Signal("test.list", []any{
		map[string]any{"id": "a", "label": "Alpha"},
		map[string]any{"id": "b", "label": "Beta"},
	})
	var got []any
	done := make(chan struct{}, 1)
	scope.Command("test.click", func(ctx context.Context, args []any) (any, error) {
		got = append([]any(nil), args...)
		select {
		case done <- struct{}{}:
		default:
		}
		return nil, nil
	})
	scope.Page("test", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{
			Type:  uidesc.TypeColumn,
			Props: map[string]any{"fill": true},
			Children: []uidesc.DescNode{{
				Type: uidesc.TypeFor,
				Bind: map[string]string{"items": "signal:test.list"},
				Children: []uidesc.DescNode{{
					Type:  uidesc.TypeButton,
					Props: map[string]any{"text": ""},
					Bind:  map[string]string{"text": "item:label"},
					On: map[string]uidesc.CommandRef{
						"click": {Command: "test.click", Args: []any{"item:id", "index", "signal:test.pick"}},
					},
				}},
			}},
		}, nil
	})
	h.Navigate("test")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 400, 300)
	if !tt.HasText("Alpha") || !tt.HasText("Beta") {
		t.Fatalf("For items not rendered: %q", tt.Texts())
	}
	if err := tt.Click("Beta"); err != nil {
		t.Fatalf("click Beta: %v", err)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("dynamic command did not run")
	}
	if len(got) != 3 || got[0] != "b" || got[1].(int) != 1 && got[1].(float64) != 1 || got[2] != "chosen" {
		t.Fatalf("resolved args = %#v", got)
	}
}

func TestCachedFramesDoNotReinvokeProviders(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	scope := h.Scope(root, "test.cache")
	_, _, _ = scope.Signal("test.value", "x")
	calls := 0
	scope.Page("test", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		calls++
		return uidesc.DescNode{
			Type:  uidesc.TypeColumn,
			Props: map[string]any{"fill": true},
			Children: []uidesc.DescNode{{
				Type:  uidesc.TypeText,
				Props: map[string]any{"text": ""},
				Bind:  map[string]string{"text": "signal:test.value"},
			}},
		}, nil
	})
	h.Navigate("test")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 400, 300)
	for i := 0; i < 50; i++ {
		_ = h.SetSignalValue("test.value", "x")
		tt.Frame()
	}
	if calls != 1 {
		t.Fatalf("page provider called %d times across cached frames, want 1", calls)
	}
}

func TestFullUIFlowApprovalSwitchingThemeAndBlockSlots(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shell", "agent", "model-echo"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s): %v", name, err)
		}
	}
	dir := t.TempDir()
	h.SetStateRoot(dir)
	h.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		return dir, true, nil
	})
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()

	// New session via shell sidebar.
	if err := tt.Click("New Session"); err != nil {
		t.Fatalf("click new session: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(rt.ListSessions()) == 0 && time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	recs := rt.ListSessions()
	if len(recs) != 1 {
		t.Fatalf("sessions after new = %d, want 1", len(recs))
	}
	activeID := recs[0].ID
	tt.Frame()

	// Theme token updates are host-projected without structure bumps.
	version := h.StructureVersion()
	if err := h.SetSignalValue("theme.accent", "#ff0000"); err != nil {
		t.Fatalf("theme signal: %v", err)
	}
	tt.Frame()
	if h.StructureVersion() != version {
		t.Fatal("theme signal update bumped structure version")
	}
	slash, ok := h.SignalValue("agent.slash_commands")
	if !ok {
		t.Fatal("agent.slash_commands signal missing")
	}
	if list, _ := slash.([]any); len(list) == 0 {
		t.Fatalf("slash commands empty: %#v", slash)
	}

	// Send a message through the composer and observe streaming reply.
	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("click input: %v", err)
	}
	tt.Type("loomos")
	if !tt.Focused("Agent input") {
		t.Fatal("input lost focus while typing")
	}
	tt.Key(0, ui.KeyEnter)
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("Hello, loomos!") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !tt.HasText("Hello, loomos!") {
		t.Fatalf("assistant reply not rendered; texts=%q", tt.Texts())
	}
	if !tt.Focused("Agent input") {
		t.Fatal("input lost focus during streaming")
	}

	// Live session switching from the sidebar TypeFor button.
	recB, err := rt.NewSession("Beta session", dir, "loomos/model-echo")
	if err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	tt.Frame()
	if !tt.HasText("Beta session") {
		t.Fatalf("new session row not rendered; texts=%q", tt.Texts())
	}
	if err := tt.Click("Beta session"); err != nil {
		t.Fatalf("click session row: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for rt.ActiveSessionID() != recB.ID && time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if rt.ActiveSessionID() != recB.ID {
		t.Fatalf("active session = %q, want %q", rt.ActiveSessionID(), recB.ID)
	}
	_ = activeID
}

func TestBlockSlotOverridesAndApprovalUI(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shell", "agent", "model-echo"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s): %v", name, err)
		}
	}
	// Third-party block slot replacements.
	scope := h.Scope(root, "third.party.blocks")
	scope.Slot("chat.block.tool", pluginapi.SlotReplace, 50, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{{Type: uidesc.TypeText, Props: map[string]any{"text": "Custom tool card"}}}, nil
	})
	scope.Slot("chat.block.ext", pluginapi.SlotReplace, 50, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{{Type: uidesc.TypeText, Props: map[string]any{"text": "Custom ext card"}}}, nil
	})
	// Test adapter emitting a tool call, ext block and an approval interaction.
	var mu sync.Mutex
	var replies []pluginapi.AgentInteractionReply
	adapter := &testUIAdapter{
		onSend: func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
			sink.Emit([]pluginapi.AgentEvent{
				{Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "c1", Payload: map[string]any{"call_id": "c1", "name": "bash", "status": "done", "output": "ok"}},
				{Type: "ext", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "e1", Payload: map[string]any{"ext_type": "ext.test.card", "payload": map[string]any{"x": 1}}},
				{Type: "interaction", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "i1", Payload: map[string]any{
					"request_id": "i1", "kind": "permission", "title": "Allow shell?",
					"options": []any{map[string]any{"option_id": "allow", "label": "Allow"}},
				}},
			})
		},
		onReply: func(reply pluginapi.AgentInteractionReply) {
			mu.Lock()
			replies = append(replies, reply)
			mu.Unlock()
		},
	}
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "test.ui", DisplayName: "Test UI"}, adapter)
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	rec, err := rt.NewSession("Approval", dir, "test.ui")
	if err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "go", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if tt.HasText("Allow shell?") && tt.HasText("Allow") {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, want := range []string{"Custom tool card", "Custom ext card", "Allow shell?", "Allow"} {
		if !tt.HasText(want) {
			t.Fatalf("missing %q after rendering; texts=%q", want, tt.Texts())
		}
	}
	if err := tt.Click("Allow"); err != nil {
		t.Fatalf("click Allow: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(replies)
		mu.Unlock()
		if n > 0 {
			break
		}
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(replies) != 1 || replies[0].RequestID != "i1" || replies[0].OptionID != "allow" {
		t.Fatalf("interaction replies = %+v", replies)
	}
}

type testUIAdapter struct {
	mu      sync.Mutex
	sink    pluginapi.AgentStreamSink
	onSend  func(pluginapi.AgentStreamSink, pluginapi.AgentPromptRequest)
	onReply func(pluginapi.AgentInteractionReply)
}

func (a *testUIAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true}, nil
}
func (a *testUIAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	a.mu.Lock()
	a.sink = req.Sink
	a.mu.Unlock()
	return pluginapi.AgentOpenResult{BackendRef: map[string]any{}}, nil
}
func (a *testUIAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	a.mu.Lock()
	send := a.onSend
	sink := a.sink
	a.mu.Unlock()
	if send != nil {
		send(sink, req)
	}
	return nil
}
func (a *testUIAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	return nil
}
func (a *testUIAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	a.mu.Lock()
	replyFn := a.onReply
	a.mu.Unlock()
	if replyFn != nil {
		replyFn(reply)
	}
	return nil
}
func (a *testUIAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	return nil
}
func (a *testUIAdapter) CloseSession(ctx context.Context, sessionID string) error { return nil }

func TestSidebarCollapseAndHomeRemoved(t *testing.T) {
	h, _ := setup(t, "shell")
	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if tt.HasText("Home") || tt.HasText("⌂  Home") {
		t.Fatalf("Home button still rendered; texts=%q", tt.Texts())
	}
	if !tt.HasText("New Session") {
		t.Fatalf("expanded sidebar missing New Session; texts=%q", tt.Texts())
	}
	if _, err := h.ExecCommand(context.Background(), "shell.toggle_sidebar", nil); err != nil {
		t.Fatalf("toggle sidebar: %v", err)
	}
	tt.Frame()
	if tt.HasText("New Session") {
		t.Fatalf("collapsed sidebar still shows content; texts=%q", tt.Texts())
	}
	if _, err := h.ExecCommand(context.Background(), "shell.toggle_sidebar", nil); err != nil {
		t.Fatalf("toggle sidebar back: %v", err)
	}
	tt.Frame()
	if !tt.HasText("New Session") {
		t.Fatalf("expanded sidebar content missing after expand; texts=%q", tt.Texts())
	}
}

func TestSidebarWorkspaceControls(t *testing.T) {
	h, _ := setup(t, "shell")
	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()

	if !tt.HasText("Workspace") {
		t.Fatalf("workspace header missing; texts=%q", tt.Texts())
	}
	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("click search button: %v", err)
	}
	tt.Frame()
	if open, _ := h.SignalValue("shell.search_open"); open != true {
		t.Fatalf("shell.search_open = %#v, want true", open)
	}

	if err := tt.Click("Order workspaces and sessions"); err != nil {
		t.Fatalf("click order button: %v", err)
	}
	tt.Frame()
	if open, _ := h.SignalValue("shell.order_menu_open"); open != true {
		t.Fatalf("shell.order_menu_open = %#v, want true", open)
	}
	if !tt.HasText("By workspace") || !tt.HasText("Folder tree") || !tt.HasText("Recent sessions") {
		t.Fatalf("order menu missing choices; texts=%q", tt.Texts())
	}
	if err := tt.Click("Folder tree"); err != nil {
		t.Fatalf("click folder tree: %v", err)
	}
	tt.Frame()
	if mode, _ := h.SignalValue("shell.order_mode"); mode != "tree" {
		t.Fatalf("shell.order_mode = %#v, want tree", mode)
	}
	if selected, _ := h.SignalValue("shell.order_tree_selected"); selected != true {
		t.Fatalf("shell.order_tree_selected = %#v, want true", selected)
	}
}

func TestSidebarSessionOptionsHoverAndActions(t *testing.T) {
	h, _ := setup(t, "shell")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	rec, err := rt.NewSession("Options target", dir, "loomos/model-echo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession("Second row", dir, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	var copied string
	h.SetClipboardWriter(func(text string) error {
		copied = text
		return nil
	})
	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if tt.HasText("Session options") {
		t.Fatalf("options button visible before hover; texts=%q", tt.Texts())
	}
	secondBefore, ok := tt.Find("Second row")
	if !ok {
		t.Fatalf("second session row missing; texts=%q", tt.Texts())
	}
	rect, ok := tt.Find("Options target")
	if !ok {
		t.Fatalf("session title missing; texts=%q", tt.Texts())
	}
	tt.Move(rect.X+rect.W/2, rect.Y+rect.H/2)
	tt.Frame()
	if !tt.HasText("Session options") {
		t.Fatalf("options button not shown on hover; texts=%q", tt.Texts())
	}
	if err := tt.Click("Session options"); err != nil {
		t.Fatalf("click session options: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("Rename session") && tt.HasText("Copy session ID") && tt.HasText("Archive session")
	})
	secondAfter, ok := tt.Find("Second row")
	if !ok {
		t.Fatalf("second session row vanished after menu opened; texts=%q", tt.Texts())
	}
	if delta := secondAfter.Y - secondBefore.Y; delta > 0.5 || delta < -0.5 {
		t.Fatalf("session rows shifted by %v when options menu opened; before=%+v after=%+v", delta, secondBefore, secondAfter)
	}
	if open, _ := h.SignalValue("shell.session_options_id"); open != rec.ID {
		t.Fatalf("shell.session_options_id = %#v, want %q", open, rec.ID)
	}

	if err := tt.Click("Copy session ID"); err != nil {
		t.Fatalf("click copy session id: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for copied != rec.ID && time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if copied != rec.ID {
		t.Fatalf("clipboard = %q, want %q", copied, rec.ID)
	}

	hoverSession(t, tt, "Options target")
	if err := tt.Click("Session options"); err != nil {
		t.Fatalf("open session options for rename: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Rename session") })
	if err := tt.Click("Rename session"); err != nil {
		t.Fatalf("click rename session: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Rename session input") })
	if err := tt.Click("Rename session input"); err != nil {
		t.Fatalf("focus rename input: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Renamed inline")
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool { return tt.HasText("Renamed inline") })
	renamed := false
	for _, r := range rt.ListSessions() {
		if r.ID == rec.ID && r.Title == "Renamed inline" {
			renamed = true
		}
	}
	if !renamed {
		t.Fatalf("session not renamed: %+v", rt.ListSessions())
	}

	hoverSession(t, tt, "Renamed inline")
	if err := tt.Click("Session options"); err != nil {
		t.Fatalf("open session options for archive: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Archive session") })
	if err := tt.Click("Archive session"); err != nil {
		t.Fatalf("click archive session: %v", err)
	}
	waitFor(t, tt, func() bool { return !tt.HasText("Renamed inline") && tt.HasText("Second row") })
}

func hoverSession(t *testing.T, tt *ui.Tester, title string) {
	t.Helper()
	rect, ok := tt.Find(title)
	if !ok {
		t.Fatalf("session title %q missing; texts=%q", title, tt.Texts())
	}
	tt.Move(rect.X+rect.W/2, rect.Y+rect.H/2)
	tt.Frame()
}

func waitFor(t *testing.T, tt *ui.Tester, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	tt.Frame()
	if !cond() {
		t.Fatalf("condition not met; texts=%q", tt.Texts())
	}
}

func TestBackendSelectorPopupAboveComposer(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	dir := t.TempDir()
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store)
	t.Cleanup(rt.Close)
	if _, err := rt.NewSession("Popup test", dir, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 695)
	tt.Frame()
	if tt.HasText("Select agent backend") {
		t.Fatalf("backend menu should be closed initially; texts=%q", tt.Texts())
	}
	if !tt.HasText("Echo Model ▾") {
		t.Fatalf("selected backend label missing; texts=%q", tt.Texts())
	}
	if _, err := h.ExecCommand(context.Background(), "agent.toggle_backend_menu", nil); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Select agent backend") || !tt.HasText("Deterministic in-process echo adapter") {
		t.Fatalf("backend popup not rendered; texts=%q", tt.Texts())
	}
	if _, err := h.ExecCommand(context.Background(), "agent.select_backend", []any{"loomos/model-echo"}); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if open, _ := h.SignalValue("agent.backend_menu_open"); open != false {
		t.Fatalf("menu still open after select: %v", open)
	}
}
