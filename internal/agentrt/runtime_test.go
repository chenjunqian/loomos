package agentrt_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/agentrt"
	"loomos/internal/host"
	"loomos/internal/pluginapi"
	"loomos/internal/sessionstore"
)

type mockAdapter struct {
	mu         sync.Mutex
	opens      int
	lastOpen   pluginapi.AgentOpenRequest
	replies    []pluginapi.AgentInteractionReply
	closes     int
	onSend     func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest)
	lastPrompt pluginapi.AgentPromptRequest
	probeAvail bool
}

func (m *mockAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true}, nil
}
func (m *mockAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	m.mu.Lock()
	m.opens++
	m.lastOpen = req
	m.mu.Unlock()
	return pluginapi.AgentOpenResult{BackendRef: map[string]any{"anchor": "a1"}, Title: "Mock session"}, nil
}
func (m *mockAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	m.mu.Lock()
	m.lastPrompt = req
	onSend := m.onSend
	m.mu.Unlock()
	if onSend != nil {
		// emit through the sink captured at OpenSession
		m.mu.Lock()
		sink := m.lastOpen.Sink
		m.mu.Unlock()
		onSend(sink, req)
	}
	return nil
}
func (m *mockAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error { return nil }
func (m *mockAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	m.mu.Lock()
	m.replies = append(m.replies, reply)
	m.mu.Unlock()
	return nil
}
func (m *mockAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	return nil
}
func (m *mockAdapter) CloseSession(ctx context.Context, sessionID string) error {
	m.mu.Lock()
	m.closes++
	m.mu.Unlock()
	return nil
}

func setupRuntime(t *testing.T, adapter pluginapi.AgentAdapter, opts ...agentrt.Options) (*agentrt.Runtime, *host.Host, *sessionstore.Store, func()) {
	t.Helper()
	root := cordis.New()
	h := host.New()
	dir := t.TempDir()
	h.SetStateRoot(dir)
	scope := h.Scope(root, "test.adapter")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:           "mock",
		DisplayName:  "Mock",
		Capabilities: pluginapi.AgentCapabilities{Streaming: true, Resume: true, Cancel: true, Interactions: true},
	}, adapter)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, opts...)
	h.EnsureSignal("agent.messages", []any{})
	h.EnsureSignal("agent.status", "Plugin agent ready")
	cleanup := func() {
		rt.Close()
		root.Fiber().Dispose()
	}
	t.Cleanup(cleanup)
	return rt, h, store, cleanup
}

func TestSessionNewPromptsForWorkspaceOnce(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dir := t.TempDir()
	var mu sync.Mutex
	calls := 0
	h.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			return "", false, nil
		}
		return dir, true, nil
	})

	result, err := h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new canceled: %v", err)
	}
	if result != nil {
		t.Fatalf("session.new canceled returned %#v, want nil", result)
	}
	if len(rt.ListSessions()) != 0 {
		t.Fatalf("canceled folder chooser created sessions: %d", len(rt.ListSessions()))
	}

	result, err = h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new: %v", err)
	}
	id, _ := result.(string)
	if id == "" {
		t.Fatal("session.new returned no session id")
	}
	records := rt.ListSessions()
	if len(records) != 1 {
		t.Fatalf("sessions after new = %d, want 1", len(records))
	}
	if records[0].CWD != dir {
		t.Fatalf("session cwd = %q, want %q", records[0].CWD, dir)
	}
	if records[0].Workspace != filepath.Base(dir) {
		t.Fatalf("session workspace = %q, want %q", records[0].Workspace, filepath.Base(dir))
	}
	if got, _ := h.SignalValue("workspace.active_name"); got != filepath.Base(dir) {
		t.Fatalf("workspace.active_name = %#v, want %q", got, filepath.Base(dir))
	}

	if _, err := h.ExecCommand(context.Background(), "session.new", nil); err != nil {
		t.Fatalf("second session.new: %v", err)
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 2 {
		t.Fatalf("folder picker calls = %d, want 2", gotCalls)
	}
	for _, rec := range rt.ListSessions() {
		if rec.CWD != dir {
			t.Fatalf("reused workspace session cwd = %q, want %q", rec.CWD, dir)
		}
	}
}

func TestSessionViewModesSearchAndWorkspaceAdd(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dirA := t.TempDir()
	dirB := t.TempDir()
	if _, err := rt.NewSession("Alpha task", dirA, "mock"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession("Beta task", dirB, "mock"); err != nil {
		t.Fatal(err)
	}
	h.EnsureSignal("shell.order_mode", "workspace")
	h.EnsureSignal("shell.search_query", "")
	refresh := func() {
		t.Helper()
		if _, err := h.ExecCommand(context.Background(), "session.view.refresh", nil); err != nil {
			t.Fatalf("session.view.refresh: %v", err)
		}
	}
	view := func() []any {
		t.Helper()
		v, ok := h.SignalValue("sessions.view")
		if !ok {
			t.Fatal("sessions.view signal missing")
		}
		rows, _ := v.([]any)
		return rows
	}
	countRows := func(rows []any) (workspaces, sessions int) {
		for _, row := range rows {
			m, _ := row.(map[string]any)
			if m["is_workspace"] == true {
				workspaces++
			}
			if m["is_session"] == true {
				sessions++
			}
		}
		return
	}

	refresh()
	rows := view()
	workspaces, sessions := countRows(rows)
	if workspaces != 2 || sessions != 2 {
		t.Fatalf("workspace view rows = (%d workspaces, %d sessions), want (2, 2)", workspaces, sessions)
	}

	if err := h.SetSignalValue("shell.order_mode", "recent"); err != nil {
		t.Fatal(err)
	}
	refresh()
	workspaces, sessions = countRows(view())
	if workspaces != 0 || sessions != 2 {
		t.Fatalf("recent view rows = (%d workspaces, %d sessions), want (0, 2)", workspaces, sessions)
	}

	if err := h.SetSignalValue("shell.order_mode", "tree"); err != nil {
		t.Fatal(err)
	}
	refresh()
	workspaces, sessions = countRows(view())
	if workspaces == 0 || sessions != 2 {
		t.Fatalf("tree view rows = (%d workspaces, %d sessions), want >0 workspaces and 2 sessions", workspaces, sessions)
	}

	if err := h.SetSignalValue("shell.order_mode", "workspace"); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("shell.search_query", "alpha"); err != nil {
		t.Fatal(err)
	}
	refresh()
	rows = view()
	_, sessions = countRows(rows)
	if sessions != 1 {
		t.Fatalf("filtered view sessions = %d, want 1", sessions)
	}
	foundAlpha := false
	for _, row := range rows {
		m, _ := row.(map[string]any)
		if m["title"] == "Alpha task" {
			foundAlpha = true
		}
	}
	if !foundAlpha {
		t.Fatalf("filtered view missing Alpha task: %#v", rows)
	}

	if err := h.SetSignalValue("shell.search_query", "no-such-session"); err != nil {
		t.Fatal(err)
	}
	refresh()
	if rows = view(); len(rows) != 0 {
		t.Fatalf("no-match view rows = %d, want 0", len(rows))
	}
	if empty, _ := h.SignalValue("sessions.view_empty"); empty != true {
		t.Fatalf("sessions.view_empty = %#v, want true", empty)
	}

	dirC := t.TempDir()
	h.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		return dirC, true, nil
	})
	added, err := h.ExecCommand(context.Background(), "workspace.add", nil)
	if err != nil {
		t.Fatalf("workspace.add: %v", err)
	}
	if added != dirC {
		t.Fatalf("workspace.add = %#v, want %q", added, dirC)
	}
	if got := rt.ActiveWorkspace(); got != dirC {
		t.Fatalf("active workspace = %q, want %q", got, dirC)
	}
	foundWorkspace := false
	for _, ws := range rt.Workspaces() {
		if ws == dirC {
			foundWorkspace = true
		}
	}
	if !foundWorkspace {
		t.Fatalf("workspaces = %v, missing %q", rt.Workspaces(), dirC)
	}
}

func TestSessionRenameCopyArchive(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dir := t.TempDir()
	rec, err := rt.NewSession("Original title", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	var copied string
	h.SetClipboardWriter(func(text string) error {
		copied = text
		return nil
	})

	if _, err := h.ExecCommand(context.Background(), "session.rename", []any{rec.ID, "Renamed title"}); err != nil {
		t.Fatalf("session.rename: %v", err)
	}
	found := false
	for _, r := range rt.ListSessions() {
		if r.ID == rec.ID && r.Title == "Renamed title" {
			found = true
		}
	}
	if !found {
		t.Fatalf("renamed session not found: %+v", rt.ListSessions())
	}

	if _, err := h.ExecCommand(context.Background(), "session.copy_id", []any{rec.ID}); err != nil {
		t.Fatalf("session.copy_id: %v", err)
	}
	if copied != rec.ID {
		t.Fatalf("clipboard = %q, want %q", copied, rec.ID)
	}

	if _, err := h.ExecCommand(context.Background(), "session.archive", []any{rec.ID}); err != nil {
		t.Fatalf("session.archive: %v", err)
	}
	if view, _ := h.SignalValue("sessions.view"); view != nil {
		if rows, ok := view.([]any); ok && len(rows) != 0 {
			t.Fatalf("archived session still in sidebar view: %#v", rows)
		}
	}
	if empty, _ := h.SignalValue("sessions.view_empty"); empty != true {
		t.Fatalf("sessions.view_empty = %#v, want true", empty)
	}
	for _, r := range rt.ListSessions() {
		if r.ID == rec.ID && r.Meta["archived"] != true {
			t.Fatalf("archived flag missing: %#v", r.Meta)
		}
	}
}

func TestStreamingSegmentationToolSpillAndResume(t *testing.T) {
	mock := &mockAdapter{}
	var sinkRef pluginapi.AgentStreamSink
	mock.onSend = func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
		sinkRef = sink
		sink.EmitThoughtDelta(req.SessionID, req.TurnID, "thought-1", "thinking...")
		chunk := strings.Repeat("a", 200)
		for i := 0; i < 60; i++ { // 12 KiB -> must segment
			sink.EmitTextDelta(req.SessionID, req.TurnID, "text-1", "assistant", chunk)
		}
		lines := strings.Repeat("tool output line\n", 120) // > 4KiB and > 40 lines
		sink.Emit([]pluginapi.AgentEvent{
			{Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "call-1", Payload: map[string]any{
				"call_id": "call-1", "name": "bash", "category": "shell", "status": "done", "output": lines,
			}},
			{Type: "plan", SessionID: req.SessionID, TurnID: req.TurnID, Payload: map[string]any{
				"steps": []any{map[string]any{"title": "step one", "status": "done"}},
			}},
			{Type: "metrics", SessionID: req.SessionID, TurnID: req.TurnID, Payload: map[string]any{
				"model": "m", "input_tokens": 10, "output_tokens": 20, "cached_tokens": 5,
			}},
			{Type: "turn_done", SessionID: req.SessionID, TurnID: req.TurnID},
		})
	}
	rt, h, store, _ := setupRuntime(t, mock, agentrt.Options{ProjectorInterval: 5 * time.Millisecond, WindowBlocks: 50})
	versionBefore := h.StructureVersion()
	rec, err := rt.NewSession("", t.TempDir(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hello", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	if h.StructureVersion() != versionBefore {
		t.Fatalf("StructureVersion changed during streaming: %d -> %d", versionBefore, h.StructureVersion())
	}
	timeline, _ := h.SignalValue("agent.timeline")
	items, _ := timeline.([]any)
	if len(items) == 0 {
		t.Fatal("empty timeline")
	}
	textTotal := 0
	segments := 0
	var toolItem map[string]any
	for _, raw := range items {
		m, _ := raw.(map[string]any)
		if m["kind"] == "text" && m["role"] == "assistant" {
			segments++
			text, _ := m["text"].(string)
			textTotal += len(text)
			if len(text) > 8192 {
				t.Fatalf("text segment length %d exceeds cap", len(text))
			}
		}
		if m["kind"] == "tool_call" {
			toolItem = m
		}
	}
	if textTotal != 60*200 {
		t.Fatalf("assistant text total = %d, want %d", textTotal, 60*200)
	}
	if segments < 2 {
		t.Fatalf("expected segmented text, got %d item(s)", segments)
	}
	if toolItem == nil || toolItem["truncated"] != true {
		t.Fatalf("tool output not folded/spilled: %#v", toolItem)
	}
	if toolItem["output_blob_ref"] == "" || toolItem["output_blob_ref"] == nil {
		t.Fatalf("missing blob ref: %#v", toolItem)
	}
	expanded, err := h.ExecCommand(context.Background(), "tool.expand", []any{"call-1", 0, 10, rec.ID})
	if err != nil {
		t.Fatalf("tool.expand: %v", err)
	}
	expMap := expanded.(map[string]any)
	if got := strings.Count(expMap["content"].(string), "\n") + 1; got != 10 {
		t.Fatalf("expanded lines = %d, want 10", got)
	}
	if expMap["truncated"] != true {
		t.Fatalf("expand result not truncated: %#v", expMap)
	}
	if got, _ := h.SignalValue("agent.active.status"); got != "idle" {
		t.Fatalf("active status after turn_done = %v, want idle", got)
	}
	messages, _ := h.SignalValue("agent.messages")
	if list, ok := messages.([]any); !ok || len(list) != 2 {
		t.Fatalf("legacy agent.messages = %#v, want user + assistant messages", messages)
	}
	// Use the captured sink to update backend_ref as an adapter would.
	sinkRef.UpdateBackendRef(rec.ID, map[string]any{"anchor": "resume-1"})
	rt.Close()

	// Resume in a fresh runtime: history loads without spawning a backend,
	// then the follow-up prompt passes the original backend_ref to OpenSession.
	mock2 := &mockAdapter{}
	root2 := cordis.New()
	t.Cleanup(func() { root2.Fiber().Dispose() })
	h2 := host.New()
	scope2 := h2.Scope(root2, "test.adapter2")
	scope2.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "mock", DisplayName: "Mock"}, mock2)
	store2, err := sessionstore.New(sessionstore.DefaultRoot(scopeTempRoot(t, h)))
	if err != nil {
		t.Fatal(err)
	}
	rt2 := agentrt.New(h2, store2)
	defer rt2.Close()
	recs := rt2.ListSessions()
	if len(recs) != 1 || recs[0].ID != rec.ID {
		t.Fatalf("loaded records = %+v, want %s", recs, rec.ID)
	}
	if _, err := rt2.SwitchSession(rec.ID); err != nil {
		t.Fatalf("SwitchSession: %v", err)
	}
	if mock2.opens != 0 {
		t.Fatalf("OpenSession called %d times while loading history, want 0", mock2.opens)
	}
	items2, _ := h2.SignalValue("agent.timeline")
	if list, ok := items2.([]any); !ok || len(list) == 0 {
		t.Fatalf("history not projected after resume: %#v", items2)
	}
	if _, err := rt2.SendPrompt(context.Background(), rec.ID, "follow up", nil); err != nil {
		t.Fatalf("follow-up SendPrompt: %v", err)
	}
	if mock2.opens != 1 {
		t.Fatalf("OpenSession calls = %d, want 1", mock2.opens)
	}
	if mock2.lastOpen.BackendRef["anchor"] != "resume-1" {
		t.Fatalf("backend_ref passed to OpenSession = %#v", mock2.lastOpen.BackendRef)
	}
	_ = store
}

func scopeTempRoot(t *testing.T, h *host.Host) string {
	t.Helper()
	// h.StateRoot is the temp dir created in setupRuntime.
	return h.StateRoot()
}

func TestInteractionReplyAndMiddlewarePolicy(t *testing.T) {
	mock := &mockAdapter{}
	mock.onSend = func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
		sink.Emit([]pluginapi.AgentEvent{{
			Type: "interaction", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "req-1",
			Payload: map[string]any{
				"request_id": "req-1",
				"kind":       "permission",
				"title":      "Allow shell?",
				"options": []any{
					map[string]any{"option_id": "allow", "label": "Allow"},
					map[string]any{"option_id": "deny", "label": "Deny"},
				},
			},
		}})
	}
	rt, h, _, _ := setupRuntime(t, mock, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	rec, _ := rt.NewSession("", t.TempDir(), "mock")
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "run", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	if got, _ := h.SignalValue("agent.active.status"); got != "waiting_interaction" {
		t.Fatalf("status = %v, want waiting_interaction", got)
	}
	ints, _ := h.SignalValue("agent.interactions")
	if list, ok := ints.([]any); !ok || len(list) != 1 {
		t.Fatalf("agent.interactions = %#v", ints)
	}
	if _, err := h.ExecCommand(context.Background(), "interaction.reply", []any{"req-1", "allow", rec.ID}); err != nil {
		t.Fatalf("interaction.reply: %v", err)
	}
	rt.Flush()
	mock.mu.Lock()
	if len(mock.replies) != 1 || mock.replies[0].OptionID != "allow" {
		t.Fatalf("adapter replies = %+v", mock.replies)
	}
	mock.mu.Unlock()
	if got, _ := h.SignalValue("agent.active.status"); got != "running" {
		t.Fatalf("status after reply = %v, want running", got)
	}
	ints, _ = h.SignalValue("agent.interactions")
	if list, ok := ints.([]any); !ok || len(list) != 0 {
		t.Fatalf("pending interactions after reply = %#v", ints)
	}
}

func TestBeforePromptRewriteAbortAndDiscreteObserver(t *testing.T) {
	mock := &mockAdapter{}
	mock.onSend = func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
		sink.Emit([]pluginapi.AgentEvent{{
			Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "c1",
			Payload: map[string]any{"call_id": "c1", "name": "read", "status": "done"},
		}, {Type: "turn_done", SessionID: req.SessionID, TurnID: req.TurnID}})
	}
	var observed []string
	var mu sync.Mutex
	rt, h, _, _ := setupRuntime(t, mock)
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	scope := h.Scope(root, "mw.plugin")
	scope.AgentMiddleware(10, pluginapi.AgentMiddleware{
		BeforePrompt: func(ctx context.Context, req pluginapi.PromptRequest) (pluginapi.PromptRequest, string, error) {
			if strings.Contains(req.Text, "block") {
				return req, "blocked by policy", nil
			}
			req.Text = "rewritten:" + req.Text
			return req, "", nil
		},
		OnDiscreteEvent: func(ctx context.Context, ev pluginapi.AgentEvent) {
			mu.Lock()
			observed = append(observed, ev.Type)
			mu.Unlock()
		},
	})
	rec, _ := rt.NewSession("", t.TempDir(), "mock")
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hello", nil); err != nil {
		t.Fatal(err)
	}
	mock.mu.Lock()
	if got := mock.lastPrompt.Text; got != "rewritten:hello" {
		t.Fatalf("prompt text = %q, want rewritten:hello", got)
	}
	mock.mu.Unlock()
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "block this", nil); err == nil {
		t.Fatal("expected aborted prompt error")
	}
	if got, _ := h.SignalValue("agent.status"); got != "blocked by policy" {
		t.Fatalf("agent.status = %v, want blocked by policy", got)
	}
	rt.Flush()
	mu.Lock()
	defer mu.Unlock()
	seen := map[string]bool{}
	for _, typ := range observed {
		seen[typ] = true
	}
	if !seen["tool_call"] || !seen["turn_done"] {
		t.Fatalf("discrete observer saw %v, want tool_call and turn_done", observed)
	}
}

func TestOnInteractionPolicyAutoReply(t *testing.T) {
	mock := &mockAdapter{}
	mock.onSend = func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
		sink.Emit([]pluginapi.AgentEvent{{
			Type: "interaction", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "i1",
			Payload: map[string]any{
				"request_id": "i1", "kind": "permission", "title": "Allow?",
				"options": []any{map[string]any{"option_id": "allow", "label": "Allow"}},
			},
		}})
	}
	rt, h, _, _ := setupRuntime(t, mock)
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	scope := h.Scope(root, "policy")
	scope.AgentMiddleware(1, pluginapi.AgentMiddleware{
		OnInteraction: func(ctx context.Context, req pluginapi.InteractionRequest) (string, pluginapi.AgentInteractionReply, error) {
			return "auto_reply", pluginapi.AgentInteractionReply{OptionID: "allow"}, nil
		},
	})
	rec, _ := rt.NewSession("", t.TempDir(), "mock")
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "go", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	mock.mu.Lock()
	replies := append([]pluginapi.AgentInteractionReply(nil), mock.replies...)
	mock.mu.Unlock()
	if len(replies) != 1 || replies[0].RequestID != "i1" || replies[0].OptionID != "allow" {
		t.Fatalf("auto policy replies = %+v", replies)
	}
	ints, _ := h.SignalValue("agent.interactions")
	if list, _ := ints.([]any); len(list) != 0 {
		t.Fatalf("pending interactions = %#v, want none", ints)
	}
}

func TestHandoffAndWarmPoolEviction(t *testing.T) {
	mock := &mockAdapter{}
	rt, h, _, _ := setupRuntime(t, mock, agentrt.Options{MaxWarmSessions: 1, ProjectorInterval: 5 * time.Millisecond})
	a, _ := rt.NewSession("A", t.TempDir(), "mock")
	if _, err := rt.SendPrompt(context.Background(), a.ID, "first", nil); err != nil {
		t.Fatal(err)
	}
	// Emit a discrete event so turn done persists.
	mock.mu.Lock()
	sink := mock.lastOpen.Sink
	mock.mu.Unlock()
	sink.Emit([]pluginapi.AgentEvent{{Type: "turn_done", SessionID: a.ID}})
	rt.Flush()
	b, _ := rt.NewSession("B", t.TempDir(), "mock")
	if _, err := rt.SendPrompt(context.Background(), b.ID, "second", nil); err != nil {
		t.Fatal(err)
	}
	sink.Emit([]pluginapi.AgentEvent{{Type: "turn_done", SessionID: b.ID}})
	rt.Flush()
	// Pool cap 1 means an idle non-active session should have been closed.
	mock.mu.Lock()
	closes := mock.closes
	mock.mu.Unlock()
	if closes == 0 {
		t.Fatal("expected warm pool eviction to close an idle backend session")
	}
	handoffIDRaw, err := h.ExecCommand(context.Background(), "session.handoff", []any{a.ID, "mock"})
	if err != nil {
		t.Fatalf("session.handoff: %v", err)
	}
	handoffID, _ := handoffIDRaw.(string)
	if handoffID == "" {
		t.Fatal("empty handoff session id")
	}
	rt.Flush()
	recs := rt.ListSessions()
	var found *pluginapi.SessionRecord
	for i := range recs {
		if recs[i].ID == handoffID {
			found = &recs[i]
		}
	}
	if found == nil || found.ParentSessionID != a.ID {
		t.Fatalf("handoff record = %+v", found)
	}
}
