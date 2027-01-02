package renderer_test

import (
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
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

func TestComposerAttachFilesFallback(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	dir := t.TempDir()
	txtPath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("hello attached file"), 0o644); err != nil {
		t.Fatal(err)
	}
	pngPath := filepath.Join(dir, "pic.png")
	if err := os.WriteFile(pngPath, []byte{0x89, 'P', 'N', 'G', 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	pickerCalls := 0
	var gotTitle string
	var gotMultiple bool
	h.SetFilePicker(func(ctx context.Context, title string, multiple bool) ([]string, error) {
		pickerCalls++
		gotTitle = title
		gotMultiple = multiple
		return []string{txtPath, pngPath}, nil
	})
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 720)
	tt.Frame()

	if err := tt.Click("Attach"); err != nil {
		t.Fatalf("click Attach: %v", err)
	}
	waitFor(t, tt, func() bool {
		v, _ := h.SignalValue("agent.attachments")
		list, _ := v.([]any)
		return len(list) == 2 && tt.HasText("notes.txt") && tt.HasText("pic.png")
	})
	if pickerCalls != 1 || gotTitle != "Attach files" || !gotMultiple {
		t.Fatalf("picker call = (%d, %q, %v), want (1, Attach files, true)", pickerCalls, gotTitle, gotMultiple)
	}
	if status, _ := h.SignalValue("agent.status"); status != "Attached 2 file(s)" {
		t.Fatalf("status after attach = %#v", status)
	}

	if err := tt.Click("Remove notes.txt"); err != nil {
		t.Fatalf("click remove attachment: %v", err)
	}
	waitFor(t, tt, func() bool {
		v, _ := h.SignalValue("agent.attachments")
		list, _ := v.([]any)
		return len(list) == 1 && !tt.HasText("notes.txt") && tt.HasText("pic.png")
	})

	// Sending without draft text still delivers the attachment.
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	waitFor(t, tt, func() bool {
		v, _ := h.SignalValue("agent.attachments")
		list, _ := v.([]any)
		tl, _ := h.SignalValue("agent.timeline")
		items, _ := tl.([]any)
		for _, raw := range items {
			m, _ := raw.(map[string]any)
			if m["role"] == "user" {
				text := fmt.Sprint(m["text"])
				return len(list) == 0 && strings.Contains(text, pngPath) && strings.Contains(text, "<file name=")
			}
		}
		return false
	})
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
	dividers := splitterCenters(tt)
	if len(dividers) != 1 || !nearPx(dividers[0], 240, 4) {
		t.Fatalf("expanded sidebar width = %v, want floored default 240", dividers)
	}
	if _, err := h.ExecCommand(context.Background(), "shell.toggle_sidebar", nil); err != nil {
		t.Fatalf("toggle sidebar: %v", err)
	}
	tt.Frame()
	if tt.HasText("New Session") {
		t.Fatalf("collapsed sidebar still shows content; texts=%q", tt.Texts())
	}
	dividers = splitterCenters(tt)
	if len(dividers) != 1 || !nearPx(dividers[0], 56, 4) {
		t.Fatalf("collapsed sidebar width = %v, want fixed 56", dividers)
	}
	if _, err := h.ExecCommand(context.Background(), "shell.toggle_sidebar", nil); err != nil {
		t.Fatalf("toggle sidebar back: %v", err)
	}
	tt.Frame()
	if !tt.HasText("New Session") {
		t.Fatalf("expanded sidebar content missing after expand; texts=%q", tt.Texts())
	}
	dividers = splitterCenters(tt)
	if len(dividers) != 1 || !nearPx(dividers[0], 240, 4) {
		t.Fatalf("expanded sidebar width after toggle = %v, want 240", dividers)
	}
}

func TestSplitPercentPropTracksRoomSize(t *testing.T) {
	tree := uidesc.DescNode{
		Type:  uidesc.TypeSplit,
		ID:    "percent-split-test",
		Props: map[string]any{"fill": true, "percent": true, "size": 25, "firstMin": 100, "secondMin": 100},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeBox, Props: map[string]any{"fill": true}},
			{Type: uidesc.TypeBox, Props: map[string]any{"fill": true}},
		},
	}
	r := renderer.NewStatic(tree)
	tt := ui.NewTester(r.View, 800, 200)
	tt.Frame()
	splitterX := func() float32 {
		t.Helper()
		div, ok := tt.AccessByRole(ui.RoleSplitter, "")
		if !ok {
			t.Fatalf("splitter missing; texts=%q", tt.Texts())
		}
		return div.Bounds.X + div.Bounds.W/2
	}
	if x := splitterX(); !nearPx(x, 800*0.25, 4) {
		t.Fatalf("divider at %.1f, want 25%% of 800 = 200", x)
	}
	tt.SetSize(1600, 200)
	tt.Frame()
	if x := splitterX(); !nearPx(x, 1600*0.25, 4) {
		t.Fatalf("divider at %.1f after widening, want 400", x)
	}
	// The minimum width wins over the percentage on a narrow window.
	tt.SetSize(300, 200)
	tt.Frame()
	if x := splitterX(); !nearPx(x, 100, 4) {
		t.Fatalf("divider at %.1f after narrowing, want firstMin 100", x)
	}
}

func TestSplitPercentFloorKeepsDefaultWidthOnSmallWindow(t *testing.T) {
	tree := uidesc.DescNode{
		Type: uidesc.TypeSplit,
		ID:   "percent-floor-test",
		Props: map[string]any{
			"fill": true, "percent": true, "size": 20, "reset": 20,
			"percentFloor": 240, "firstMin": 120, "secondMin": 120,
		},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeBox, Props: map[string]any{"fill": true}},
			{Type: uidesc.TypeBox, Props: map[string]any{"fill": true}},
		},
	}
	r := renderer.NewStatic(tree)
	tt := ui.NewTester(r.View, 960, 200)
	tt.Frame()
	splitterX := func() float32 {
		t.Helper()
		div, ok := tt.AccessByRole(ui.RoleSplitter, "")
		if !ok {
			t.Fatalf("splitter missing; texts=%q", tt.Texts())
		}
		return div.Bounds.X + div.Bounds.W/2
	}
	if x := splitterX(); !nearPx(x, 240, 4) {
		t.Fatalf("divider at %.1f on 960 window, want floored default 240", x)
	}
	tt.SetSize(1280, 200)
	tt.Frame()
	if x := splitterX(); !nearPx(x, 256, 4) {
		t.Fatalf("divider at %.1f on 1280 window, want 20%% = 256", x)
	}
	tt.SetSize(560, 200)
	tt.Frame()
	if x := splitterX(); !nearPx(x, 140, 4) {
		t.Fatalf("divider at %.1f on 560 window, want 25%% cap = 140", x)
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
	rowBefore, ok := tt.Find("Meet loomos Harness")
	if !ok {
		t.Fatalf("sample session row missing; texts=%q", tt.Texts())
	}

	// Search popup floats without shifting session rows, auto-focuses input,
	// keeps focus while typing, and closes on outside click.
	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("click search button: %v", err)
	}
	tt.Frame()
	if open, _ := h.SignalValue("shell.search_open"); open != true {
		t.Fatalf("shell.search_open = %#v, want true", open)
	}
	if !tt.HasText("Session search input") {
		t.Fatalf("search input popup missing; texts=%q", tt.Texts())
	}
	rowAfterSearch, ok := tt.Find("Meet loomos Harness")
	if !ok {
		t.Fatalf("sample session row vanished after search opened; texts=%q", tt.Texts())
	}
	if delta := rowAfterSearch.Y - rowBefore.Y; delta > 0.5 || delta < -0.5 {
		t.Fatalf("session row shifted by %v when search popup opened; before=%+v after=%+v", delta, rowBefore, rowAfterSearch)
	}
	if !tt.Focused("Session search input") {
		t.Fatal("search input did not receive auto-focus")
	}
	tt.Type("Q3")
	tt.Frame()
	if got, _ := h.SignalValue("shell.search_query"); got != "Q3" {
		t.Fatalf("shell.search_query = %#v, want Q3", got)
	}
	if open, _ := h.SignalValue("shell.search_open"); open != true {
		t.Fatalf("search popup closed while typing; open=%#v", open)
	}
	if !tt.Focused("Session search input") {
		t.Fatal("search input lost focus while typing")
	}
	tt.ClickAt(600, 300)
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("shell.search_open")
		return open == false && !tt.HasText("Session search input")
	})

	// Order popup floats without shifting rows, switches cleanly with search,
	// toggles closed on its anchor, closes on outside click and Escape, and
	// still selects a sort mode.
	if err := tt.Click("Search sessions"); err != nil {
		t.Fatalf("reopen search button: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Order workspaces and sessions"); err != nil {
		t.Fatalf("click order button while search open: %v", err)
	}
	waitFor(t, tt, func() bool {
		sOpen, _ := h.SignalValue("shell.search_open")
		oOpen, _ := h.SignalValue("shell.order_menu_open")
		return sOpen == false && oOpen == true && tt.HasText("By workspace") && tt.HasText("Folder tree") && tt.HasText("Recent sessions")
	})
	rowAfterOrder, ok := tt.Find("Meet loomos Harness")
	if !ok {
		t.Fatalf("sample session row vanished after order menu opened; texts=%q", tt.Texts())
	}
	if delta := rowAfterOrder.Y - rowBefore.Y; delta > 0.5 || delta < -0.5 {
		t.Fatalf("session row shifted by %v when order popup opened; before=%+v after=%+v", delta, rowBefore, rowAfterOrder)
	}

	// Clicking outside closes the order popup.
	tt.ClickAt(600, 300)
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("shell.order_menu_open")
		return open == false && !tt.HasText("Folder tree")
	})

	// Clicking the order button toggles open and closed without racing dismiss.
	if err := tt.Click("Order workspaces and sessions"); err != nil {
		t.Fatalf("reopen order menu: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("shell.order_menu_open")
		return open == true && tt.HasText("Folder tree")
	})
	if err := tt.Click("Order workspaces and sessions"); err != nil {
		t.Fatalf("toggle order menu closed: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("shell.order_menu_open")
		return open == false && !tt.HasText("Folder tree")
	})

	// Pressing Escape closes the order popup.
	if err := tt.Click("Order workspaces and sessions"); err != nil {
		t.Fatalf("open order menu for Escape: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Folder tree") })
	tt.Key(0, ui.KeyEscape)
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("shell.order_menu_open")
		return open == false && !tt.HasText("Folder tree")
	})

	// Selecting an option updates order mode and closes the popup.
	if err := tt.Click("Order workspaces and sessions"); err != nil {
		t.Fatalf("open order menu for selection: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Folder tree") })
	if err := tt.Click("Folder tree"); err != nil {
		t.Fatalf("click folder tree: %v", err)
	}
	waitFor(t, tt, func() bool {
		mode, _ := h.SignalValue("shell.order_mode")
		selected, _ := h.SignalValue("shell.order_tree_selected")
		open, _ := h.SignalValue("shell.order_menu_open")
		return mode == "tree" && selected == true && open == false
	})
}

func TestSidebarSessionTitleSingleLineAndHoverScroll(t *testing.T) {
	h, _ := setup(t, "shell")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	longTitle := "Very long session title that exceeds the sidebar width and should truncate then scroll"
	shortTitle := "Short"
	if _, err := rt.NewSession(shortTitle, dir, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession(longTitle, dir, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	rt.Flush()

	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()

	shortRect, ok := tt.Find(shortTitle)
	if !ok {
		t.Fatalf("short session title missing; texts=%q", tt.Texts())
	}
	longRect, ok := tt.Find(longTitle)
	if !ok {
		t.Fatalf("long session title missing; texts=%q", tt.Texts())
	}
	if diff := longRect.H - shortRect.H; diff > 1 || diff < -1 {
		t.Fatalf("long session title wrapped at rest: short=%+v long=%+v", shortRect, longRect)
	}
	shortBelow := shortRect.Y > longRect.Y
	var neighborBefore ui.Rect
	if shortBelow {
		neighborBefore = shortRect
	}

	// Hover long session: options button shows, text stays single-line, and
	// marquee scrolling changes pixels inside the title box over time.
	tt.Move(longRect.X+min(longRect.W/2, 40), longRect.Y+longRect.H/2)
	tt.Frame()
	if !tt.HasText("Session options") {
		t.Fatalf("options button not shown on hover; texts=%q", tt.Texts())
	}
	longHovered, ok := tt.Find(longTitle)
	if !ok {
		t.Fatalf("long session title missing while hovered; texts=%q", tt.Texts())
	}
	if diff := longHovered.H - shortRect.H; diff > 1 || diff < -1 {
		t.Fatalf("long session title wrapped on hover: short=%+v longHovered=%+v", shortRect, longHovered)
	}
	if shortBelow {
		neighborAfter, ok := tt.Find(shortTitle)
		if !ok {
			t.Fatalf("neighbor row missing while hovered; texts=%q", tt.Texts())
		}
		if delta := neighborAfter.Y - neighborBefore.Y; delta > 0.5 || delta < -0.5 {
			t.Fatalf("neighbor row shifted by %v when options button appeared", delta)
		}
	}

	beforeImg := snapshotRect(tt.Image(), longHovered)
	tt.Advance(1200 * time.Millisecond)
	if !tt.FramePending() {
		t.Fatal("expected FramePending() while hovering overflowing session title")
	}
	afterImg := snapshotRect(tt.Image(), longHovered)
	if !pixelsDiffer(beforeImg, afterImg) {
		t.Fatalf("expected pixels in hovered overflowing title rect %+v to change after scrolling", longHovered)
	}

	// Moving away hides options button and stops animation frames.
	tt.Move(600, 300)
	tt.Frame()
	if tt.HasText("Session options") {
		t.Fatalf("options button still visible after moving away; texts=%q", tt.Texts())
	}
	if tt.FramePending() {
		t.Fatal("expected FramePending() to be false after leaving session row")
	}

	// Hovering a short session does not keep requesting animation frames.
	tt.Move(shortRect.X+shortRect.W/2, shortRect.Y+shortRect.H/2)
	tt.Frame()
	tt.Advance(500 * time.Millisecond)
	if tt.FramePending() {
		t.Fatal("expected FramePending() to be false when hovering short non-overflowing title")
	}
}

func snapshotRect(img *image.RGBA, r ui.Rect) []uint8 {
	b := img.Bounds()
	x0 := max(b.Min.X, int(r.X))
	y0 := max(b.Min.Y, int(r.Y))
	x1 := min(b.Max.X, int(r.X+r.W))
	y1 := min(b.Max.Y, int(r.Y+r.H))
	out := make([]uint8, 0, max(0, (x1-x0)*(y1-y0)*4))
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			off := img.PixOffset(x, y)
			out = append(out, img.Pix[off:off+4]...)
		}
	}
	return out
}

func pixelsDiffer(a, b []uint8) bool {
	if len(a) != len(b) {
		return true
	}
	for i := range a {
		if a[i] != b[i] {
			return true
		}
	}
	return false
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

func TestSidebarWorkspaceAddSessionButton(t *testing.T) {
	h, _ := setup(t, "shell")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	dirA := t.TempDir()
	dirB := t.TempDir()
	recA, err := rt.NewSession("Alpha task", dirA, "loomos/model-echo")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	recB, err := rt.NewSession("Beta task", dirB, "loomos/model-echo")
	if err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if tt.HasText("New session in workspace") {
		t.Fatalf("workspace add button visible before hover; texts=%q", tt.Texts())
	}
	titleA := filepath.Base(dirA)
	rect, ok := tt.Find(titleA)
	if !ok {
		t.Fatalf("workspace title %q missing; texts=%q", titleA, tt.Texts())
	}
	tt.Move(rect.X+min(rect.W/2, 40), rect.Y+rect.H/2)
	tt.Frame()
	if !tt.HasText("New session in workspace") {
		t.Fatalf("workspace add button not shown on hover; texts=%q", tt.Texts())
	}
	beforeCount := len(rt.ListSessions())
	if err := tt.Click("New session in workspace"); err != nil {
		t.Fatalf("click workspace add session: %v", err)
	}
	var created string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		for _, rec := range rt.ListSessions() {
			if rec.ID != recA.ID && rec.ID != recB.ID {
				created = rec.ID
			}
		}
		if created != "" && rt.ActiveSessionID() == created {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if created == "" {
		t.Fatalf("workspace add button created no session; sessions=%+v", rt.ListSessions())
	}
	if got := len(rt.ListSessions()); got != beforeCount+1 {
		t.Fatalf("session count after workspace add click = %d, want %d", got, beforeCount+1)
	}
	if rt.ActiveSessionID() != created {
		t.Fatalf("active session = %q, want new session %q", rt.ActiveSessionID(), created)
	}
	for _, rec := range rt.ListSessions() {
		if rec.ID == created && rec.CWD != dirA {
			t.Fatalf("new session cwd = %q, want workspace %q", rec.CWD, dirA)
		}
	}
	if got := rt.ActiveWorkspace(); got != dirA {
		t.Fatalf("active workspace = %q, want %q", got, dirA)
	}
}

func TestAgentHeaderTitleTracksActiveSession(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	rec, err := rt.NewSession("Alpha session", dir, "loomos/model-echo")
	if err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if got := countText(tt.Texts(), "Alpha session"); got != 2 {
		t.Fatalf("active session title rendered %d times, want header and sidebar; texts=%q", got, tt.Texts())
	}
	if tt.HasText("Meet loomos Harness") {
		t.Fatalf("static header title still rendered; texts=%q", tt.Texts())
	}
	if _, err := h.ExecCommand(context.Background(), "session.rename", []any{rec.ID, "Renamed session"}); err != nil {
		t.Fatalf("session.rename: %v", err)
	}
	tt.Frame()
	if got := countText(tt.Texts(), "Renamed session"); got != 2 {
		t.Fatalf("renamed session title rendered %d times, want header and sidebar; texts=%q", got, tt.Texts())
	}
	if tt.HasText("Alpha session") {
		t.Fatalf("stale session title still rendered; texts=%q", tt.Texts())
	}
}

func countText(texts []string, want string) int {
	n := 0
	for _, text := range texts {
		if text == want {
			n++
		}
	}
	return n
}

func TestSidebarUnusedNewSessionRemovedWhenClickingOtherSession(t *testing.T) {
	h, _ := setup(t, "shell")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	existing, err := rt.NewSession("Existing task", dir, "loomos/model-echo")
	if err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if err := tt.Click("New Session"); err != nil {
		t.Fatalf("click New Session: %v", err)
	}
	var newID string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		for _, rec := range rt.ListSessions() {
			if rec.ID != existing.ID {
				newID = rec.ID
			}
		}
		if newID != "" && rt.ActiveSessionID() == newID {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if newID == "" || rt.ActiveSessionID() != newID {
		t.Fatalf("new session not active; sessions=%+v active=%q", rt.ListSessions(), rt.ActiveSessionID())
	}
	if err := tt.Click("Existing task"); err != nil {
		t.Fatalf("click existing session: %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if rt.ActiveSessionID() == existing.ID && len(rt.ListSessions()) == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if rt.ActiveSessionID() != existing.ID {
		t.Fatalf("active session = %q, want %q", rt.ActiveSessionID(), existing.ID)
	}
	if got := rt.ListSessions(); len(got) != 1 || got[0].ID != existing.ID {
		t.Fatalf("sessions after clicking existing = %+v, want only %s", got, existing.ID)
	}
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

func TestDeepSeekStyleComposerModelMenuAndStats(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	if _, err := rt.NewSession("Composer test", dir, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 695)
	tt.Frame()

	// Workspace permission/git controls are intentionally not part of the
	// default composer; adapters and plugins add their own via slots.
	if tt.HasText("Workspace Write ⌄") {
		t.Fatalf("workspace permission control still rendered; texts=%q", tt.Texts())
	}
	if !tt.HasText("echo ^") {
		t.Fatalf("model selector summary missing; texts=%q", tt.Texts())
	}
	if !tt.HasText("◔ 0 turns") {
		t.Fatalf("stats bar missing; texts=%q", tt.Texts())
	}

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click model selector: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Select model") || !tt.HasText("Reasoning level") {
		t.Fatalf("model popup not rendered; texts=%q", tt.Texts())
	}
	if err := tt.Click("Model value"); err != nil {
		t.Fatalf("open model list: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("✓ echo") })
	if err := tt.Click("✓ echo"); err != nil {
		t.Fatalf("click model choice: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("agent.model_menu_open")
		return open == false && !tt.HasText("Select model")
	})
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("reopen model menu: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Reasoning level value") })
	if err := tt.Click("Reasoning level value"); err != nil {
		t.Fatalf("click reasoning level: %v", err)
	}
	waitFor(t, tt, func() bool {
		submenu, _ := h.SignalValue("agent.model_submenu")
		return submenu == "thinking"
	})
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("close model menu: %v", err)
	}

	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("focus input for slash commands: %v", err)
	}
	tt.Type("/")
	tt.Frame()
	if !tt.HasText("/clear") {
		t.Fatalf("slash command menu missing after typing '/'; texts=%q", tt.Texts())
	}
	tt.Type("cl")
	tt.Frame()
	if !tt.HasText("/clear") || tt.HasText("/new") {
		t.Fatalf("slash command list not filtered by prefix; texts=%q", tt.Texts())
	}
}

type composerTestAdapter struct {
	mu       sync.Mutex
	options  []pluginapi.AgentOption
	setCalls []string
}

func (a *composerTestAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true}, nil
}
func (a *composerTestAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	return pluginapi.AgentOpenResult{BackendRef: map[string]any{}, Options: a.options}, nil
}
func (a *composerTestAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	return nil
}
func (a *composerTestAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	return nil
}
func (a *composerTestAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	return nil
}
func (a *composerTestAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	a.mu.Lock()
	a.setCalls = append(a.setCalls, optionID+"="+value)
	a.mu.Unlock()
	return nil
}
func (a *composerTestAdapter) CloseSession(ctx context.Context, sessionID string) error { return nil }

func TestComposerButtonHoverEffects(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 720)
	tt.Frame()

	hoverChanges := func(label string) bool {
		t.Helper()
		tt.Move(600, 300)
		tt.Frame()
		rect, ok := tt.Find(label)
		if !ok {
			t.Fatalf("%s button not found; texts=%q", label, tt.Texts())
		}
		before := snapshotRect(tt.Image(), rect)
		tt.Move(rect.X+rect.W/2, rect.Y+rect.H/2)
		tt.Frame()
		after := snapshotRect(tt.Image(), rect)
		return pixelsDiffer(before, after)
	}

	for _, label := range []string{"Attach", "Agent backend selector", "Model selector", "Send"} {
		if !hoverChanges(label) {
			t.Fatalf("%s button did not change on hover", label)
		}
	}

	// Buttons inside the model selector popup also react on hover.
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("click Model selector: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Select model") })
	if !hoverChanges("Model value") {
		t.Fatal("Model value menu button did not change on hover")
	}
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("close Model selector: %v", err)
	}
	waitFor(t, tt, func() bool { return !tt.HasText("Select model") })

	// Backend menu options are buttons of the composer too.
	if err := h.SetSignalValue("agent.adapters", []any{map[string]any{
		"id": "echo", "display_name": "Echo Model", "description": "Echo",
		"selected": false, "bg": "#2a2a2a", "color": "#e5e5e5",
	}}); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Agent backend selector"); err != nil {
		t.Fatalf("click Agent backend selector: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Echo Model") })
	if !hoverChanges("Echo Model") {
		t.Fatal("backend option button did not change on hover")
	}
}

type attachCaptureAdapter struct {
	mu       sync.Mutex
	sessions map[string]pluginapi.AgentStreamSink
	prompts  chan pluginapi.AgentPromptRequest
}

func newAttachCaptureAdapter() *attachCaptureAdapter {
	return &attachCaptureAdapter{
		sessions: map[string]pluginapi.AgentStreamSink{},
		prompts:  make(chan pluginapi.AgentPromptRequest, 4),
	}
}

func (a *attachCaptureAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true}, nil
}
func (a *attachCaptureAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	a.mu.Lock()
	a.sessions[req.SessionID] = req.Sink
	a.mu.Unlock()
	return pluginapi.AgentOpenResult{BackendRef: map[string]any{}, Options: []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: "capture", Choices: []string{"capture"}, Category: "model"},
	}}, nil
}
func (a *attachCaptureAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	a.prompts <- req
	return nil
}
func (a *attachCaptureAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	return nil
}
func (a *attachCaptureAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	return nil
}
func (a *attachCaptureAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	return nil
}
func (a *attachCaptureAdapter) CloseSession(ctx context.Context, sessionID string) error { return nil }

func TestComposerAttachFilesSendsContentAndImageMeta(t *testing.T) {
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
			t.Fatalf("LoadDir(%s): %v", name, err)
		}
	}
	adapter := newAttachCaptureAdapter()
	scope := h.Scope(root, "attach.test.plugin")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID: "attach.capture", DisplayName: "Capture Agent",
		Options:      []pluginapi.AgentOption{{ID: "model", Label: "Model", Value: "capture", Choices: []string{"capture"}, Category: "model"}},
		Capabilities: pluginapi.AgentCapabilities{Streaming: true, Options: true},
	}, adapter)
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	if _, err := rt.NewSession("Upload test", dir, "attach.capture"); err != nil {
		t.Fatal(err)
	}

	txtPath := filepath.Join(dir, "brief.md")
	if err := os.WriteFile(txtPath, []byte("# Brief\nShip the upload button."), 0o644); err != nil {
		t.Fatal(err)
	}
	pngPath := filepath.Join(dir, "shot.png")
	pngBytes := []byte{0x89, 'P', 'N', 'G', 9, 8, 7}
	if err := os.WriteFile(pngPath, pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	h.SetFilePicker(func(ctx context.Context, title string, multiple bool) ([]string, error) {
		return []string{txtPath, pngPath}, nil
	})

	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 720)
	tt.Frame()
	if err := tt.Click("Attach"); err != nil {
		t.Fatalf("click Attach: %v", err)
	}
	waitFor(t, tt, func() bool {
		v, _ := h.SignalValue("agent.attachments")
		list, _ := v.([]any)
		return len(list) == 2 && tt.HasText("brief.md") && tt.HasText("shot.png")
	})
	if err := tt.Click("Send"); err != nil {
		t.Fatalf("click Send: %v", err)
	}
	var req pluginapi.AgentPromptRequest
	select {
	case req = <-adapter.prompts:
	case <-time.After(3 * time.Second):
		t.Fatal("adapter did not receive prompt")
	}
	if !strings.Contains(req.Text, "Ship the upload button.") || !strings.Contains(req.Text, pngPath) {
		t.Fatalf("prompt text missing attachment content: %q", req.Text)
	}
	rawImages, _ := req.Meta["images"].([]any)
	if len(rawImages) != 1 {
		t.Fatalf("prompt images = %#v, want 1 image", req.Meta["images"])
	}
	img, _ := rawImages[0].(map[string]any)
	if img["mimeType"] != "image/png" || fmt.Sprint(img["data"]) == "" {
		t.Fatalf("image meta = %#v", img)
	}
	rawAttachments, _ := req.Meta["attachments"].([]any)
	if len(rawAttachments) != 2 {
		t.Fatalf("prompt attachments = %#v, want 2", req.Meta["attachments"])
	}
	waitFor(t, tt, func() bool {
		v, _ := h.SignalValue("agent.attachments")
		list, _ := v.([]any)
		return len(list) == 0
	})
	tt.Frame()
	if tt.HasText("7 B") {
		t.Fatalf("attachment size chip still rendered after send; texts=%q", tt.Texts())
	}
}

func TestComposerModelAndThinkingSelection(t *testing.T) {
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
			t.Fatalf("LoadDir(%s): %v", name, err)
		}
	}
	adapter := &composerTestAdapter{options: []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: "acme/alpha", Choices: []string{"acme/alpha", "acme/beta", "vendor/gamma"}, ChoiceLabels: []string{"Alpha Model", "Beta Model", "Gamma Model"}, Category: "model"},
		{ID: "thinking", Label: "Thinking", Value: "low", Choices: []string{"off", "low", "high"}, Category: "thinking"},
		{ID: "steering_mode", Label: "Steering mode", Value: "one-at-a-time", Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
	}}
	scope := h.Scope(root, "composer.test.plugin")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID: "composer.test", DisplayName: "Composer Agent", Options: adapter.options,
		Capabilities: pluginapi.AgentCapabilities{Streaming: true, Options: true},
	}, adapter)
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	// Before any session exists, selecting an agent updates the visible label.
	h.EnsureSignal("agent.active.adapter_label", "Select agent ▾")
	if _, err := h.ExecCommand(context.Background(), "session.set_adapter", []any{"composer.test"}); err != nil {
		t.Fatalf("session.set_adapter without session: %v", err)
	}
	if label, _ := h.SignalValue("agent.active.adapter_label"); label != "Composer Agent ▾" {
		t.Fatalf("adapter label before session = %#v", label)
	}
	rec, err := rt.NewSession("Composer", dir, "composer.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hello", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 695)
	tt.Frame()

	if !tt.HasText("Composer Agent ▾") {
		t.Fatalf("selected agent name not shown; texts=%q", tt.Texts())
	}
	if !tt.HasText("Alpha Model Low ^") {
		t.Fatalf("model button summary missing; texts=%q", tt.Texts())
	}
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open model menu: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Select model") && tt.HasText("Model value") })
	if tt.HasText("Steering mode") || tt.HasText("Follow-up mode") || tt.HasText("Auto compact") {
		t.Fatalf("composer popup must only keep model and thinking options; texts=%q", tt.Texts())
	}
	if err := tt.Click("Model"); err != nil {
		t.Fatalf("click model row label: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("Beta Model") && tt.HasText("Gamma Model") && tt.HasText("acme") && tt.HasText("vendor")
	})
	if rect, ok := tt.Find("Model menu"); ok && rect.W > 240 {
		t.Fatalf("model submenu too wide for short model names: %+v", rect)
	}
	if err := tt.Click("Model search"); err != nil {
		t.Fatalf("focus model search: %v", err)
	}
	tt.Type("gam")
	waitFor(t, tt, func() bool {
		return tt.HasText("Gamma Model") && !tt.HasText("Beta Model")
	})
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("beta")
	waitFor(t, tt, func() bool {
		return tt.HasText("Beta Model") && !tt.HasText("Gamma Model")
	})
	if err := tt.Click("Beta Model"); err != nil {
		t.Fatalf("select model: %v", err)
	}
	waitFor(t, tt, func() bool {
		summary, _ := h.SignalValue("agent.model_summary")
		return summary == "Beta Model Low ^"
	})

	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open model menu again: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Reasoning level value") })
	if err := tt.Click("Reasoning level"); err != nil {
		t.Fatalf("click reasoning row label: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("✓ Low") && tt.HasText("High") })
	if err := tt.Click("High"); err != nil {
		t.Fatalf("select thinking level: %v", err)
	}
	waitFor(t, tt, func() bool {
		summary, _ := h.SignalValue("agent.model_summary")
		return summary == "Beta Model High ^"
	})
	adapter.mu.Lock()
	calls := append([]string(nil), adapter.setCalls...)
	adapter.mu.Unlock()
	if len(calls) != 2 || calls[0] != "model=acme/beta" || calls[1] != "thinking=high" {
		t.Fatalf("adapter SetOption calls = %v", calls)
	}
}

func TestComposerPopupsDismissOnOutsideClick(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	if _, err := rt.NewSession("Popup dismiss test", dir, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 695)
	tt.Frame()

	// 1. Backend selector popup opens, closes on outside click, and toggles
	// closed cleanly on its anchor button without racing dismiss.
	if err := tt.Click("Agent backend selector"); err != nil {
		t.Fatalf("open backend menu: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("agent.backend_menu_open")
		return open == true && tt.HasText("Select agent backend")
	})
	tt.ClickAt(500, 120)
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("agent.backend_menu_open")
		return open == false && !tt.HasText("Select agent backend")
	})
	if err := tt.Click("Agent backend selector"); err != nil {
		t.Fatalf("reopen backend menu: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Select agent backend") })
	if err := tt.Click("Agent backend selector"); err != nil {
		t.Fatalf("toggle backend menu closed: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("agent.backend_menu_open")
		return open == false && !tt.HasText("Select agent backend")
	})

	// 2. Model selector popup (including model submenu) closes on outside click
	// and is mutually exclusive with backend selector.
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open model menu: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("agent.model_menu_open")
		return open == true && tt.HasText("Select model")
	})
	if err := tt.Click("Model value"); err != nil {
		t.Fatalf("open model submenu: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Model search") })
	tt.ClickAt(500, 120)
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("agent.model_menu_open")
		sub, _ := h.SignalValue("agent.model_submenu")
		return open == false && sub == "" && !tt.HasText("Select model") && !tt.HasText("Model search")
	})

	if err := tt.Click("Agent backend selector"); err != nil {
		t.Fatalf("open backend menu for mutual exclusion: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Select agent backend") })
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open model menu while backend open: %v", err)
	}
	waitFor(t, tt, func() bool {
		bOpen, _ := h.SignalValue("agent.backend_menu_open")
		mOpen, _ := h.SignalValue("agent.model_menu_open")
		return bOpen == false && mOpen == true && tt.HasText("Select model")
	})
	tt.Key(0, ui.KeyEscape)
	waitFor(t, tt, func() bool {
		mOpen, _ := h.SignalValue("agent.model_menu_open")
		return mOpen == false && !tt.HasText("Select model")
	})

	// 3. Slash command popup closes on outside click without clearing draft,
	// and re-opens automatically when the user edits the draft again.
	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("focus agent input: %v", err)
	}
	tt.Type("/cl")
	waitFor(t, tt, func() bool { return tt.HasText("/clear") })
	tt.ClickAt(500, 120)
	waitFor(t, tt, func() bool { return !tt.HasText("/clear") })
	if got, _ := h.SignalValue("agent.draft"); got != "/cl" {
		t.Fatalf("agent.draft after slash dismiss = %#v, want /cl", got)
	}
	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("refocus agent input: %v", err)
	}
	tt.Type("e")
	waitFor(t, tt, func() bool {
		got, _ := h.SignalValue("agent.draft")
		return got == "/cle" && tt.HasText("/clear")
	})
}

func TestChatHistoryPiStyleFoldingAndExpand(t *testing.T) {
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
			t.Fatalf("LoadDir(%s): %v", name, err)
		}
	}
	var capturedSink pluginapi.AgentStreamSink
	var capturedTurn string
	adapter := &testUIAdapter{
		onSend: func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
			capturedSink = sink
			capturedTurn = req.TurnID
			sink.Emit([]pluginapi.AgentEvent{
				{Type: "ext", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "ext.hidden:raw", Payload: map[string]any{
					"ext_type": "ext.internal.entry",
					"hidden":   true,
					"payload":  map[string]any{"entry": map[string]any{"raw_json_leak": "RAW_SESSION_JSON"}},
				}},
				{Type: "commands", SessionID: req.SessionID, TurnID: req.TurnID, Payload: map[string]any{
					"commands": []any{map[string]any{"trigger": "/demo", "name": "demo", "description": "Demo"}},
				}},
				{Type: "thought", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "thought-1", Payload: map[string]any{
					"text": "Need to inspect main.go carefully.", "done": true, "duration_ms": int64(1500),
				}},
				{Type: "text", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "note-1", Payload: map[string]any{
					"role": "assistant", "text": "Inspecting main.go first.", "done": true,
				}},
				{Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "call-read", Payload: map[string]any{
					"call_id": "call-read", "name": "read", "status": "done",
					"args":   map[string]any{"path": "main.go"},
					"output": "package main\nfunc main() {}",
				}},
				{Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "call-bash", Payload: map[string]any{
					"call_id": "call-bash", "name": "bash", "status": "done",
					"args":   map[string]any{"command": "go test ./..."},
					"output": "PASS",
				}},
			})
		},
	}
	scope := h.Scope(root, "test.pi.folding")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "test.pi", DisplayName: "Test Pi"}, adapter)

	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	rec, err := rt.NewSession("History fold test", dir, "test.pi")
	if err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "check repo", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()

	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 695)
	waitFor(t, tt, func() bool {
		return tt.HasText("▸ ✓ read main.go (2 lines)") && tt.HasText("▸ ✓ bash go test ./... (1 lines)")
	})

	// While in progress: no raw JSON leaks, thinking body and tool outputs are hidden by default.
	hasExactText := func(want string) bool {
		for _, txt := range tt.Texts() {
			if txt == want {
				return true
			}
		}
		return false
	}
	if tt.HasText("RAW_SESSION_JSON") || tt.HasText("ext.internal.entry") {
		t.Fatalf("raw hidden ext JSON leaked into chat UI; texts=%q", tt.Texts())
	}
	if hasExactText("Need to inspect main.go carefully.") {
		t.Fatalf("thought body visible before click; texts=%q", tt.Texts())
	}
	if tt.HasText("package main") {
		t.Fatalf("tool output visible before click; texts=%q", tt.Texts())
	}

	// Clicking the read tool header expands and collapses its details.
	if err := tt.Click("▸ ✓ read main.go (2 lines)"); err != nil {
		t.Fatalf("expand read tool: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("▾ ✓ read main.go (2 lines)") && tt.HasText("package main")
	})
	if err := tt.Click("▾ ✓ read main.go (2 lines)"); err != nil {
		t.Fatalf("collapse read tool: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("▸ ✓ read main.go (2 lines)") && !tt.HasText("package main")
	})

	// Complete the task: only final answer + compact summary bar remain visible.
	capturedSink.Emit([]pluginapi.AgentEvent{
		{Type: "text", SessionID: rec.ID, TurnID: capturedTurn, BlockID: "final-1", Payload: map[string]any{
			"role": "assistant", "text": "All checks passed!", "done": true,
		}},
		{Type: "ext", SessionID: rec.ID, TurnID: capturedTurn, BlockID: "ext-post", Payload: map[string]any{
			"ext_type": "ext.custom.notice",
			"title":    "Post-answer event",
			"detail":   "done",
		}},
		{Type: "turn_done", SessionID: rec.ID, TurnID: capturedTurn},
	})
	rt.Flush()

	const summaryHeader = "▸ 1 thought · 2 tools · 1 note · 1 event"
	waitFor(t, tt, func() bool {
		return tt.HasText("All checks passed!") && tt.HasText(summaryHeader)
	})
	if tt.HasText("Inspecting main.go first.") || tt.HasText("▸ ✓ read main.go (2 lines)") || tt.HasText("▸ ✓ bash go test ./... (1 lines)") || tt.HasText("▸ Post-answer event") {
		t.Fatalf("intermediate steps still visible after turn completed; texts=%q", tt.Texts())
	}

	// Click the turn summary toggle to expand intermediate steps.
	if err := tt.Click(summaryHeader); err != nil {
		t.Fatalf("expand turn summary: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("▾ Hide details · 1 thought · 2 tools · 1 note · 1 event") &&
			tt.HasText("Inspecting main.go first.") &&
			tt.HasText("▸ ✓ read main.go (2 lines)") &&
			tt.HasText("▸ Post-answer event")
	})

	// Click the thought header to expand full thinking text.
	const thoughtHeader = "▸ Thought (1.5s) · Need to inspect main.go carefully."
	if err := tt.Click(thoughtHeader); err != nil {
		t.Fatalf("expand thought block: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("▾ Thought (1.5s)") && hasExactText("Need to inspect main.go carefully.")
	})

	// Also expand the read tool call and verify all expanded blocks stack
	// strictly top-to-bottom without overlapping each other or the final output.
	if err := tt.Click("▸ ✓ read main.go (2 lines)"); err != nil {
		t.Fatalf("expand read tool after turn expand: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("▾ ✓ read main.go (2 lines)") && tt.HasText("package main") && tt.HasText("All checks passed!")
	})

	findRect := func(text string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(text)
		if !ok {
			t.Fatalf("expected rect for %q; texts=%q", text, tt.Texts())
		}
		return r
	}
	summaryRect := findRect("▾ Hide details · 1 thought · 2 tools · 1 note · 1 event")
	thoughtHeaderRect := findRect("▾ Thought (1.5s)")
	thoughtBodyRect := findRect("Need to inspect main.go carefully.")
	noteRect := findRect("Inspecting main.go first.")
	readHeaderRect := findRect("▾ ✓ read main.go (2 lines)")
	readOutputRect := findRect("package main\nfunc main() {}")
	postExtRect := findRect("▸ Post-answer event")
	finalRect := findRect("All checks passed!")

	ordered := []struct {
		name string
		rect ui.Rect
	}{
		{"summary", summaryRect},
		{"thoughtHeader", thoughtHeaderRect},
		{"thoughtBody", thoughtBodyRect},
		{"note", noteRect},
		{"readHeader", readHeaderRect},
		{"readOutput", readOutputRect},
		{"postExt", postExtRect},
		{"final", finalRect},
	}
	for i := 0; i+1 < len(ordered); i++ {
		cur, next := ordered[i], ordered[i+1]
		if cur.rect.Y+cur.rect.H > next.rect.Y+0.5 {
			t.Fatalf("timeline overlap: %s (%+v) overlaps %s (%+v)", cur.name, cur.rect, next.name, next.rect)
		}
	}
	if summaryRect.X > finalRect.X+16 {
		t.Fatalf("turn summary button not left-aligned: summary=%+v final=%+v", summaryRect, finalRect)
	}
	if thoughtHeaderRect.X > finalRect.X+16 {
		t.Fatalf("thought toggle button not left-aligned: thought=%+v final=%+v", thoughtHeaderRect, finalRect)
	}
}

func TestSlashCommandPopupAboveComposerMatchesWidthAndScrolls(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	h.Navigate("agent")
	longDesc := "Comprehensive Cloudflare platform skill covering Workers, Pages, storage (KV, D1, R2),\nAI (Workers AI, Vectorize, Agents SDK), networking, security, and infrastructure-as-code."
	cmds := []any{
		map[string]any{"trigger": "/clear", "label": "/clear", "description": "Clear the current transcript"},
		map[string]any{"trigger": "/search", "label": "/search", "description": "Browse stored web search results"},
		map[string]any{"trigger": "/skill:agents-sdk", "label": "/skill:agents-sdk", "description": longDesc},
		map[string]any{"trigger": "/skill:cloudflare", "label": "/skill:cloudflare", "description": longDesc},
		map[string]any{"trigger": "/skill:cloudflare-email", "label": "/skill:cloudflare-email", "description": longDesc},
	}
	for i := 1; i <= 15; i++ {
		name := fmt.Sprintf("/skill:extra-%02d", i)
		cmds = append(cmds, map[string]any{"trigger": name, "label": name, "description": longDesc})
	}
	if err := h.SetSignalValue("agent.slash_commands", cmds); err != nil {
		t.Fatal(err)
	}

	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1100, 720)
	tt.Frame()

	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("focus agent input: %v", err)
	}
	tt.Type("/")
	waitFor(t, tt, func() bool {
		return tt.HasText("/skill:agents-sdk") && tt.HasText("Slash commands")
	})

	composerRect, ok := tt.Find("Agent composer")
	if !ok {
		t.Fatalf("Agent composer not found; texts=%q", tt.Texts())
	}
	popupRect, ok := tt.Find("Slash commands")
	if !ok {
		t.Fatalf("Slash commands popup not found; texts=%q", tt.Texts())
	}
	if diff := math.Abs(float64(popupRect.W - composerRect.W)); diff > 1.0 {
		t.Fatalf("slash popup width %v != composer width %v (popup=%+v composer=%+v)", popupRect.W, composerRect.W, popupRect, composerRect)
	}
	if diff := math.Abs(float64(popupRect.X - composerRect.X)); diff > 1.0 {
		t.Fatalf("slash popup X %v != composer X %v (popup=%+v composer=%+v)", popupRect.X, composerRect.X, popupRect, composerRect)
	}
	if popupRect.Y+popupRect.H > composerRect.Y {
		t.Fatalf("slash popup overlaps composer: popup=%+v composer=%+v", popupRect, composerRect)
	}
	if popupRect.H > 280 {
		t.Fatalf("slash popup height %v exceeds cap 280 (popup=%+v)", popupRect.H, popupRect)
	}
	descRect, ok := tt.Find("/skill:agents-sdk")
	if !ok {
		t.Fatalf("skill trigger not found; texts=%q", tt.Texts())
	}
	if descRect.H > 24 {
		t.Fatalf("skill row wrapped vertically: rect=%+v", descRect)
	}

	// Narrowing filter shrinks popup height while staying strictly above composer.
	tt.Type("skill:cl")
	waitFor(t, tt, func() bool {
		return tt.HasText("/skill:cloudflare") && !tt.HasText("/skill:agents-sdk")
	})
	narrowRect, ok := tt.Find("Slash commands")
	if !ok {
		t.Fatalf("narrowed Slash commands popup not found")
	}
	if narrowRect.H >= popupRect.H {
		t.Fatalf("expected narrowed popup height %v < full popup height %v", narrowRect.H, popupRect.H)
	}
	if narrowRect.Y+narrowRect.H > composerRect.Y {
		t.Fatalf("narrowed slash popup overlaps composer: popup=%+v composer=%+v", narrowRect, composerRect)
	}

	// Clicking a command attaches a chip, clears draft, closes popup, and keeps focus.
	if err := tt.Click("/skill:cloudflare"); err != nil {
		t.Fatalf("click /skill:cloudflare: %v", err)
	}
	waitFor(t, tt, func() bool {
		draft, _ := h.SignalValue("agent.draft")
		cmd, _ := h.SignalValue("agent.selected_command")
		label, _ := h.SignalValue("agent.selected_command_label")
		return draft == "" && cmd == "/skill:cloudflare" && label == "/cloudflare" &&
			tt.HasText("/cloudflare") && !tt.HasText("Slash commands")
	})
	if !tt.Focused("Agent input") {
		t.Fatalf("expected Agent input to keep focus after clicking slash command")
	}
}

func TestSlashCommandFuzzyMatchingLikePi(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	h.Navigate("agent")
	cmds := []any{
		map[string]any{"trigger": "/clear", "label": "/clear", "description": "Clear transcript"},
		map[string]any{"trigger": "/skill:agents-sdk", "search_name": "agents-sdk", "label": "/skill:agents-sdk", "description": "Agents SDK"},
		map[string]any{"trigger": "/skill:cloudflare", "search_name": "cloudflare", "label": "/skill:cloudflare", "description": "Cloudflare platform"},
		map[string]any{"trigger": "/skill:cloudflare-email", "search_name": "cloudflare-email", "label": "/skill:cloudflare-email", "description": "Cloudflare email"},
		map[string]any{"trigger": "/skill:cf-cli", "search_name": "cf-cli", "label": "/skill:cf-cli", "description": "Cloudflare CLI"},
		map[string]any{"trigger": "/workflow:deploy", "search_name": "deploy", "label": "/workflow:deploy", "description": "Deploy workflow"},
	}
	if err := h.SetSignalValue("agent.slash_commands", cmds); err != nil {
		t.Fatal(err)
	}

	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1100, 720)
	tt.Frame()

	// 1. Typing /cf matches /skill:cf-cli and /skill:cloudflare without typing "skill:",
	// ranking /skill:cf-cli above /skill:cloudflare.
	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("focus agent input: %v", err)
	}
	tt.Type("/cf")
	waitFor(t, tt, func() bool {
		return tt.HasText("/skill:cf-cli") && tt.HasText("/skill:cloudflare") && !tt.HasText("/clear")
	})
	cfRect, ok := tt.Find("/skill:cf-cli")
	if !ok {
		t.Fatalf("/skill:cf-cli missing; texts=%q", tt.Texts())
	}
	cloudflareRect, ok := tt.Find("/skill:cloudflare")
	if !ok {
		t.Fatalf("/skill:cloudflare missing; texts=%q", tt.Texts())
	}
	if cfRect.Y >= cloudflareRect.Y {
		t.Fatalf("expected /skill:cf-cli (Y=%v) ranked above /skill:cloudflare (Y=%v)", cfRect.Y, cloudflareRect.Y)
	}

	// 2. Non-consecutive fuzzy query /asdk matches /skill:agents-sdk.
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/asdk")
	waitFor(t, tt, func() bool {
		return tt.HasText("/skill:agents-sdk") && !tt.HasText("/skill:cf-cli")
	})

	// 3. Explicit skill: prefix still works via full-name fallback pass.
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/skill:cl")
	waitFor(t, tt, func() bool {
		return tt.HasText("/skill:cloudflare") && tt.HasText("/skill:cloudflare-email") && !tt.HasText("/skill:agents-sdk")
	})

	// 4. Generic search_name alias works for any non-skill adapter command.
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/dep")
	waitFor(t, tt, func() bool {
		return tt.HasText("/workflow:deploy") && !tt.HasText("/skill:cloudflare")
	})

	// 5. Query with zero matches hides the popup completely.
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("/zzzznomatch")
	waitFor(t, tt, func() bool {
		return !tt.HasText("Slash commands")
	})
}

func TestSlashCommandKeyboardNavigationAndCommandChip(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	h.Navigate("agent")
	cmds := []any{
		map[string]any{"trigger": "/clear", "label": "/clear", "description": "Clear transcript"},
		map[string]any{"trigger": "/mcp", "label": "/mcp", "description": "Manage MCP servers"},
		map[string]any{"trigger": "/skill:movtrak-marketing", "search_name": "movtrak-marketing", "label": "/skill:movtrak-marketing", "description": "MovTrak marketing"},
		map[string]any{"trigger": "/skill:cloudflare", "search_name": "cloudflare", "label": "/skill:cloudflare", "description": "Cloudflare platform"},
	}
	if err := h.SetSignalValue("agent.slash_commands", cmds); err != nil {
		t.Fatal(err)
	}

	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1100, 720)
	tt.Frame()

	// 1. Focus input, type "/", navigate with Down/Up (including wrap-around),
	// confirm with Enter -> attaches chip inline without submitting.
	if err := tt.Click("Agent input"); err != nil {
		t.Fatalf("focus agent input: %v", err)
	}
	tt.Type("/")
	waitFor(t, tt, func() bool {
		return tt.HasText("Slash commands") && tt.HasText("/skill:cloudflare")
	})
	// Active starts at 0 (/clear); Up wraps to last item (/skill:cloudflare).
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		label, _ := h.SignalValue("agent.selected_command_label")
		draft, _ := h.SignalValue("agent.draft")
		return cmd == "/skill:cloudflare" && label == "/cloudflare" && draft == "" &&
			tt.HasText("/cloudflare") && !tt.HasText("Slash commands")
	})
	if !tt.Focused("Agent input") {
		t.Fatalf("expected Agent input to retain focus after Enter selects slash command")
	}
	chipRect, ok := tt.Find("Selected command")
	if !ok {
		t.Fatalf("Selected command chip not found; texts=%q", tt.Texts())
	}
	inputRect, ok := tt.Find("Agent input")
	if !ok {
		t.Fatalf("Agent input not found; texts=%q", tt.Texts())
	}
	if chipRect.X >= inputRect.X {
		t.Fatalf("expected chip left of input: chip=%+v input=%+v", chipRect, inputRect)
	}
	if inputRect.H >= 48 {
		t.Fatalf("expected compact single-line input height < 48, got %v (input=%+v)", inputRect.H, inputRect)
	}
	if math.Abs(float64(chipRect.Y-inputRect.Y)) > 4 {
		t.Fatalf("expected chip aligned on same top line as input within 4 DIPs: chip=%+v input=%+v", chipRect, inputRect)
	}
	if ph, _ := h.SignalValue("agent.draft_placeholder"); ph != "Add instructions..." {
		t.Fatalf("agent.draft_placeholder with chip = %#v, want %q", ph, "Add instructions...")
	}

	// Verify Down/Up movement: Backspace clears chip first.
	tt.Key(0, ui.KeyBackspace)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		ph, _ := h.SignalValue("agent.draft_placeholder")
		return cmd == "" && ph == "Message or create a task, / commands, @ files or conversations" && !tt.HasText("Selected command")
	})
	if !tt.Focused("Agent input") {
		t.Fatalf("expected Agent input to retain focus after Backspace clears chip")
	}

	// Down moves from /clear (0) -> /mcp (1); Up returns to /clear (0); Down goes back to /mcp (1).
	tt.Type("/")
	waitFor(t, tt, func() bool { return tt.HasText("Slash commands") })
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyUp)
	tt.Key(0, ui.KeyDown)
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		label, _ := h.SignalValue("agent.selected_command_label")
		return cmd == "/mcp" && label == "/mcp" && !tt.HasText("Slash commands")
	})

	// 2. Clicking the chip clears it and keeps focus in Agent input.
	if err := tt.Click("Selected command"); err != nil {
		t.Fatalf("click selected command chip: %v", err)
	}
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		return cmd == "" && !tt.HasText("Selected command")
	})
	if !tt.Focused("Agent input") {
		t.Fatalf("expected Agent input to retain focus after clicking chip")
	}

	// 3. Fuzzy filter /mov resets active index to 0 (/skill:movtrak-marketing);
	// Enter selects chip, typing text and pressing Enter sends combined prompt.
	tt.Type("/mov")
	waitFor(t, tt, func() bool {
		return tt.HasText("Slash commands") && tt.HasText("/skill:movtrak-marketing")
	})
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		label, _ := h.SignalValue("agent.selected_command_label")
		draft, _ := h.SignalValue("agent.draft")
		return cmd == "/skill:movtrak-marketing" && label == "/movtrak-marketing" && draft == "" &&
			!tt.HasText("Slash commands")
	})
	tt.Type("this is a skill showing case")
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		draft, _ := h.SignalValue("agent.draft")
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["is_user"] == true && m["text"] == "/skill:movtrak-marketing this is a skill showing case" {
				return cmd == "" && draft == ""
			}
		}
		return false
	})

	// 4. Selecting /mcp via keyboard and immediately pressing Enter with empty draft sends "/mcp".
	tt.Type("/mcp")
	waitFor(t, tt, func() bool { return tt.HasText("Slash commands") && tt.HasText("/mcp") })
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		return cmd == "/mcp" && !tt.HasText("Slash commands")
	})
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["is_user"] == true && m["text"] == "/mcp" {
				return cmd == ""
			}
		}
		return false
	})

	// 5. Selecting /clear via keyboard executes immediately without attaching a chip.
	tt.Type("/clear")
	waitFor(t, tt, func() bool { return tt.HasText("Slash commands") && tt.HasText("/clear") })
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		draft, _ := h.SignalValue("agent.draft")
		empty, _ := h.SignalValue("agent.empty")
		return cmd == "" && draft == "" && empty == true && !tt.HasText("Selected command")
	})

	// 6. Escape dismisses the popup without selecting a chip.
	tt.Type("/mov")
	waitFor(t, tt, func() bool { return tt.HasText("Slash commands") && tt.HasText("/skill:movtrak-marketing") })
	tt.Key(0, ui.KeyEscape)
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		draft, _ := h.SignalValue("agent.draft")
		return cmd == "" && draft == "/mov" && !tt.HasText("Slash commands")
	})
}

func TestPiInstallBannerAppearsWhenPiMissing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("PI_MANAGED_INSTALL_ROOT", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("LOOMOS_PI_COMMAND", "")
	h, _ := setup(t, "shell", "agent", "adapter-pi")
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if !tt.HasText("Pi Coding Agent is not installed.") {
		t.Fatalf("install banner not rendered; texts=%q", tt.Texts())
	}
	if err := tt.Click("Install Pi Coding Agent"); err != nil {
		t.Fatalf("install button not rendered: %v", err)
	}
	// The click started the installer (which fails here because sh is not in
	// PATH); the banner detail should update without re-running providers.
	deadline := time.Now().Add(3 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("installation failed") || tt.HasText("was not found") || tt.HasText("start sh") || tt.HasText("Cannot install") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("install failure not rendered; texts=%q", tt.Texts())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestSidebarWorkspaceOptionsMenuActions(t *testing.T) {
	h, _ := setup(t, "shell")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	dirA := t.TempDir()
	dirB := t.TempDir()
	recA, err := rt.NewSession("Alpha task", dirA, "loomos/model-echo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession("Beta task", dirB, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if tt.HasText("Workspace options") {
		t.Fatalf("workspace options button visible before hover; texts=%q", tt.Texts())
	}
	titleA := filepath.Base(dirA)
	rect, ok := tt.Find(titleA)
	if !ok {
		t.Fatalf("workspace title %q missing; texts=%q", titleA, tt.Texts())
	}
	tt.Move(rect.X+min(rect.W/2, 40), rect.Y+rect.H/2)
	tt.Frame()
	if !tt.HasText("Workspace options") {
		t.Fatalf("workspace options button not shown on hover; texts=%q", tt.Texts())
	}
	optionsBefore, ok := tt.Find("Workspace options")
	if !ok {
		t.Fatalf("workspace options button missing before click; texts=%q", tt.Texts())
	}
	if err := tt.Click("Workspace options"); err != nil {
		t.Fatalf("click workspace options: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("Rename workspace") && tt.HasText("Open in file manager") && tt.HasText("Delete workspace")
	})
	if !tt.HasText("New session in workspace") {
		t.Fatalf("add session button hidden while options menu open; texts=%q", tt.Texts())
	}
	optionsOpen, ok := tt.Find("Workspace options")
	if !ok {
		t.Fatalf("workspace options button missing while menu open; texts=%q", tt.Texts())
	}
	addSessionOpen, ok := tt.Find("New session in workspace")
	if !ok {
		t.Fatalf("add session button missing while menu open; texts=%q", tt.Texts())
	}
	if optionsOpen.X != optionsBefore.X || optionsOpen.X >= addSessionOpen.X {
		t.Fatalf("workspace action buttons shifted while menu open: options before=%+v open=%+v add=%+v", optionsBefore, optionsOpen, addSessionOpen)
	}

	// Open in file manager passes the workspace path to the host opener.
	var opened string
	h.SetPathOpener(func(path string) error {
		opened = path
		return nil
	})
	if err := tt.Click("Open in file manager"); err != nil {
		t.Fatalf("click open in file manager: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for opened != dirA && time.Now().Before(deadline) {
		tt.Frame()
		time.Sleep(5 * time.Millisecond)
	}
	if opened != dirA {
		t.Fatalf("opened path = %q, want %q", opened, dirA)
	}
	waitFor(t, tt, func() bool { return !tt.HasText("Open in file manager") })

	// Rename inline edits the workspace title.
	hoverWorkspace := func(title string) {
		t.Helper()
		rect, ok := tt.Find(title)
		if !ok {
			t.Fatalf("workspace title %q missing; texts=%q", title, tt.Texts())
		}
		tt.Move(rect.X+min(rect.W/2, 40), rect.Y+rect.H/2)
		tt.Frame()
	}
	hoverWorkspace(titleA)
	if err := tt.Click("Workspace options"); err != nil {
		t.Fatalf("reopen workspace options: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Rename workspace") })
	if err := tt.Click("Rename workspace"); err != nil {
		t.Fatalf("click rename workspace: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Rename workspace input") })
	if err := tt.Click("Rename workspace input"); err != nil {
		t.Fatalf("focus workspace rename input: %v", err)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Type("Renamed Alpha")
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool { return !tt.HasText("Rename workspace input") && tt.HasText("Renamed Alpha") })

	// Delete removes the workspace row and its session from the sidebar.
	hoverWorkspace("Renamed Alpha")
	if err := tt.Click("Workspace options"); err != nil {
		t.Fatalf("reopen workspace options for delete: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Delete workspace") })
	if err := tt.Click("Delete workspace"); err != nil {
		t.Fatalf("click delete workspace: %v", err)
	}
	waitFor(t, tt, func() bool {
		return !tt.HasText("Renamed Alpha") && !tt.HasText("Alpha task") && tt.HasText("Beta task")
	})
	for _, ws := range rt.Workspaces() {
		if ws == dirA {
			t.Fatalf("deleted workspace %q still listed", dirA)
		}
	}
	for _, rec := range rt.ListSessions() {
		if rec.ID == recA.ID && rec.Meta["archived"] != true {
			t.Fatalf("deleted workspace session not archived: %#v", rec)
		}
	}
}

func TestSidebarWorkspaceCollapseClick(t *testing.T) {
	h, _ := setup(t, "shell")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	dirA := t.TempDir()
	dirB := t.TempDir()
	if _, err := rt.NewSession("Alpha task", dirA, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession("Beta task", dirB, "loomos/model-echo"); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	h.Navigate("shell")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	titleA := filepath.Base(dirA)
	if !tt.HasText("Alpha task") || !tt.HasText("Beta task") {
		t.Fatalf("sessions missing before collapse; texts=%q", tt.Texts())
	}
	if err := tt.Click(titleA); err != nil {
		t.Fatalf("click workspace to collapse: %v", err)
	}
	waitFor(t, tt, func() bool { return !tt.HasText("Alpha task") && tt.HasText("Beta task") })
	if err := tt.Click(titleA); err != nil {
		t.Fatalf("click workspace to expand: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Alpha task") && tt.HasText("Beta task") })
}

func TestAgentCommandMenuOverlayFiltersAndDismisses(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "model-echo")
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1100, 720)
	tt.Frame()

	if err := h.SetSignalValue("agent.command_menu_kind", "resume"); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("agent.command_menu_title", "Resume session"); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("agent.command_menu_items", []any{
		map[string]any{"kind": "resume", "id": "s1", "label": "Alpha", "description": "/work", "search_text": "alpha /work"},
		map[string]any{"kind": "resume", "id": "s2", "label": "Beta", "description": "/other", "search_text": "beta /other"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("agent.command_menu_open", true); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Resume session") || !tt.HasText("Alpha") || !tt.HasText("Beta") {
		t.Fatalf("command menu not rendered; texts=%q", tt.Texts())
	}
	if !tt.Focused("Command menu search") {
		t.Fatal("command menu search not focused")
	}
	version := h.StructureVersion()
	tt.Type("alp")
	waitFor(t, tt, func() bool {
		return tt.HasText("Alpha") && !tt.HasText("Beta") && tt.HasText("Command options")
	})
	if h.StructureVersion() != version {
		t.Fatal("command menu filtering bumped structure version")
	}
	if !tt.Focused("Command menu search") {
		t.Fatal("command menu search lost focus while filtering")
	}
	tt.Key(0, ui.KeyEscape)
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("agent.command_menu_open")
		return open == false && !tt.HasText("Resume session")
	})
}
