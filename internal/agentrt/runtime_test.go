package agentrt_test

import (
	"context"
	"fmt"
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

func TestSessionNewReusesActiveSessionWorkspaceAfterRestart(t *testing.T) {
	rt, _, store, _ := setupRuntime(t, &mockAdapter{})
	dir := t.TempDir()
	rec, err := rt.NewSession("Existing", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	rt.Close()

	h2 := host.New()
	pickerCalls := 0
	h2.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		pickerCalls++
		return "", false, nil
	})
	rt2 := agentrt.New(h2, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt2.Close)

	if got := rt2.ActiveSessionID(); got != rec.ID {
		t.Fatalf("restored active session = %q, want %q", got, rec.ID)
	}
	if got := rt2.ActiveWorkspace(); got != dir {
		t.Fatalf("restored active workspace = %q, want %q", got, dir)
	}
	result, err := h2.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new: %v", err)
	}
	id, _ := result.(string)
	if id == "" {
		t.Fatal("session.new returned no session id")
	}
	if pickerCalls != 0 {
		t.Fatalf("folder picker calls = %d, want 0", pickerCalls)
	}
	found := false
	for _, r := range rt2.ListSessions() {
		if r.ID == id {
			found = true
			if r.CWD != dir {
				t.Fatalf("new session cwd = %q, want %q", r.CWD, dir)
			}
		}
	}
	if !found {
		t.Fatalf("new session %q missing from list", id)
	}
}

func TestSessionNewPrefersActiveSessionWorkspace(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dirA := t.TempDir()
	dirB := t.TempDir()
	if _, err := rt.NewSession("In A", dirA, "mock"); err != nil {
		t.Fatal(err)
	}
	h.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		t.Fatalf("folder picker should not be called")
		return "", false, nil
	})
	if _, err := h.ExecCommand(context.Background(), "workspace.select", []any{dirB}); err != nil {
		t.Fatalf("workspace.select: %v", err)
	}
	result, err := h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new: %v", err)
	}
	id, _ := result.(string)
	if id == "" {
		t.Fatal("session.new returned no session id")
	}
	for _, r := range rt.ListSessions() {
		if r.ID == id && r.CWD != dirA {
			t.Fatalf("new session cwd = %q, want active session workspace %q", r.CWD, dirA)
		}
	}
	if got := rt.ActiveWorkspace(); got != dirA {
		t.Fatalf("active workspace = %q, want %q", got, dirA)
	}
}

func TestWorkspaceNewSessionCreatesSessionInWorkspace(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dirA := t.TempDir()
	dirB := t.TempDir()
	if _, err := rt.NewSession("A task", dirA, "mock"); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession("B task", dirB, "mock"); err != nil {
		t.Fatal(err)
	}
	h.SetFolderPicker(func(ctx context.Context, title, defaultPath string) (string, bool, error) {
		t.Fatalf("folder picker should not be called")
		return "", false, nil
	})
	result, err := h.ExecCommand(context.Background(), "workspace.new_session", []any{dirA})
	if err != nil {
		t.Fatalf("workspace.new_session: %v", err)
	}
	id, _ := result.(string)
	if id == "" {
		t.Fatal("workspace.new_session returned no session id")
	}
	if got := rt.ActiveSessionID(); got != id {
		t.Fatalf("active session = %q, want %q", got, id)
	}
	if got := rt.ActiveWorkspace(); got != dirA {
		t.Fatalf("active workspace = %q, want %q", got, dirA)
	}
	if _, err := rt.SendPrompt(context.Background(), id, "keep this session", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	before := len(rt.ListSessions())
	fallbackResult, err := h.ExecCommand(context.Background(), "workspace.new_session", nil)
	if err != nil {
		t.Fatalf("workspace.new_session without path: %v", err)
	}
	fallbackID, _ := fallbackResult.(string)
	if fallbackID == "" {
		t.Fatal("workspace.new_session without path returned no session id")
	}
	after := len(rt.ListSessions())
	if after != before+1 {
		t.Fatalf("sessions after workspace.new_session = %d, want %d", after, before+1)
	}
	foundID, foundFallback := false, false
	for _, r := range rt.ListSessions() {
		if r.ID == id {
			foundID = true
			if r.CWD != dirA {
				t.Fatalf("workspace session cwd = %q, want %q", r.CWD, dirA)
			}
		}
		if r.ID == fallbackID {
			foundFallback = true
			if r.CWD != dirA {
				t.Fatalf("fallback session cwd = %q, want %q", r.CWD, dirA)
			}
		}
	}
	if !foundID || !foundFallback {
		t.Fatalf("created sessions missing: id=%v fallback=%v", foundID, foundFallback)
	}
}

func TestUnusedNewSessionDiscardedWhenSwitchingAway(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dir := t.TempDir()
	existing, err := rt.NewSession("Existing task", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	result, err := h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new: %v", err)
	}
	newID, _ := result.(string)
	if newID == "" {
		t.Fatal("session.new returned no session id")
	}
	if len(rt.ListSessions()) != 2 {
		t.Fatalf("sessions after new = %d, want 2", len(rt.ListSessions()))
	}
	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{existing.ID}); err != nil {
		t.Fatalf("session.switch: %v", err)
	}
	records := rt.ListSessions()
	if len(records) != 1 || records[0].ID != existing.ID {
		t.Fatalf("sessions after switching away from unused new session = %+v, want only %s", records, existing.ID)
	}
	if got := rt.ActiveSessionID(); got != existing.ID {
		t.Fatalf("active session = %q, want %q", got, existing.ID)
	}
	v, _ := h.SignalValue("sessions.view")
	rows, ok := v.([]any)
	if !ok {
		t.Fatalf("sessions.view = %#v, want []any", v)
	}
	for _, row := range rows {
		m, _ := row.(map[string]any)
		if m["id"] == newID {
			t.Fatalf("unused new session still in sidebar view: %#v", row)
		}
	}

	// Replacing an unused new session with another new session also discards
	// the first one instead of accumulating empty sessions.
	firstResult, err := h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new: %v", err)
	}
	firstID, _ := firstResult.(string)
	secondResult, err := h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("second session.new: %v", err)
	}
	secondID, _ := secondResult.(string)
	if firstID == secondID || secondID == "" {
		t.Fatalf("new session ids = %q, %q", firstID, secondID)
	}
	if got := len(rt.ListSessions()); got != 2 {
		t.Fatalf("sessions after replacing unused new session = %d, want 2", got)
	}
	for _, r := range rt.ListSessions() {
		if r.ID == firstID {
			t.Fatalf("previous unused new session %q was not discarded", firstID)
		}
	}

	// A new session with user input is kept when switching away.
	if _, err := rt.SendPrompt(context.Background(), secondID, "hello", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{existing.ID}); err != nil {
		t.Fatalf("session.switch after input: %v", err)
	}
	foundUsed := false
	for _, r := range rt.ListSessions() {
		if r.ID == secondID {
			foundUsed = true
		}
	}
	if !foundUsed {
		t.Fatalf("session with user input %q was discarded", secondID)
	}
}

func TestInvalidSwitchKeepsUnusedNewSession(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dir := t.TempDir()
	if _, err := rt.NewSession("Existing task", dir, "mock"); err != nil {
		t.Fatal(err)
	}
	result, err := h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new: %v", err)
	}
	newID, _ := result.(string)
	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{"missing-session"}); err == nil {
		t.Fatal("session.switch with missing id succeeded")
	}
	found := false
	for _, rec := range rt.ListSessions() {
		if rec.ID == newID {
			found = true
		}
	}
	if !found || rt.ActiveSessionID() != newID {
		t.Fatalf("invalid switch changed unused new session: sessions=%+v active=%q", rt.ListSessions(), rt.ActiveSessionID())
	}
}

func TestDiscardedUnusedNewSessionStaysDeletedAcrossRestart(t *testing.T) {
	rt, h, store, _ := setupRuntime(t, &mockAdapter{})
	dir := t.TempDir()
	existing, err := rt.NewSession("Existing task", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	result, err := h.ExecCommand(context.Background(), "session.new", nil)
	if err != nil {
		t.Fatalf("session.new: %v", err)
	}
	newID, _ := result.(string)
	if newID == "" {
		t.Fatal("session.new returned no session id")
	}
	rt.Close()

	h2 := host.New()
	rt2 := agentrt.New(h2, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt2.Close)
	if got := rt2.ActiveSessionID(); got != newID {
		t.Fatalf("restored active session = %q, want pristine %q", got, newID)
	}
	if _, err := h2.ExecCommand(context.Background(), "session.switch", []any{existing.ID}); err != nil {
		t.Fatalf("session.switch: %v", err)
	}
	rt2.Close()

	h3 := host.New()
	rt3 := agentrt.New(h3, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt3.Close)
	records := rt3.ListSessions()
	if len(records) != 1 || records[0].ID != existing.ID {
		t.Fatalf("sessions after restart = %+v, want only %s", records, existing.ID)
	}
}

func TestSwitchSessionFocusesItsWorkspace(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	h.EnsureSignal("shell.order_mode", "workspace")
	h.EnsureSignal("shell.search_query", "")

	dirA := t.TempDir()
	dirB := t.TempDir()
	recA, err := rt.NewSession("Alpha task", dirA, "mock")
	if err != nil {
		t.Fatal(err)
	}
	recB, err := rt.NewSession("Beta task", dirB, "mock")
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.ActiveWorkspace(); got != dirB {
		t.Fatalf("active workspace after NewSession B = %q, want %q", got, dirB)
	}

	// Manually focusing workspace A then selecting a session in B must move
	// workspace focus back to B.
	if _, err := h.ExecCommand(context.Background(), "workspace.select", []any{dirA}); err != nil {
		t.Fatalf("workspace.select: %v", err)
	}
	if got := rt.ActiveWorkspace(); got != dirA {
		t.Fatalf("active workspace after workspace.select = %q, want %q", got, dirA)
	}
	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{recB.ID}); err != nil {
		t.Fatalf("session.switch to B: %v", err)
	}
	if got := rt.ActiveWorkspace(); got != dirB {
		t.Fatalf("active workspace after switching to B = %q, want %q", got, dirB)
	}
	if got, _ := h.SignalValue("workspace.active"); got != dirB {
		t.Fatalf("workspace.active = %#v, want %q", got, dirB)
	}
	view, _ := h.SignalValue("sessions.view")
	rows, _ := view.([]any)
	activeRows := 0
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if row["is_workspace"] != true {
			continue
		}
		active, _ := row["active"].(bool)
		if row["path"] == dirB {
			if !active || row["bg"] != "#303030" {
				t.Fatalf("workspace B row not highlighted: %#v", row)
			}
			activeRows++
		} else if active {
			t.Fatalf("unexpected active workspace row: %#v", row)
		}
	}
	if activeRows != 1 {
		t.Fatalf("active workspace rows = %d, want 1", activeRows)
	}

	// Switching back to session A highlights workspace A.
	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{recA.ID}); err != nil {
		t.Fatalf("session.switch to A: %v", err)
	}
	if got := rt.ActiveWorkspace(); got != dirA {
		t.Fatalf("active workspace after switching to A = %q, want %q", got, dirA)
	}

	// Selecting a session with no workspace clears the focused workspace.
	loose, err := rt.NewSession("Loose task", "", "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{loose.ID}); err != nil {
		t.Fatalf("session.switch to loose: %v", err)
	}
	if got := rt.ActiveWorkspace(); got != "" {
		t.Fatalf("active workspace after loose session = %q, want empty", got)
	}
	if got, _ := h.SignalValue("workspace.active"); got != "" {
		t.Fatalf("workspace.active after loose session = %#v, want empty", got)
	}
	if view, _ := h.SignalValue("sessions.view"); view != nil {
		rows, _ := view.([]any)
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			if row["is_workspace"] == true && row["active"] == true {
				t.Fatalf("stale active workspace row after loose session: %#v", row)
			}
		}
	}
}

func TestSessionViewWithoutWorkspaceHasNoDefaultGroup(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	h.EnsureSignal("shell.order_mode", "workspace")
	if _, err := rt.NewSession("Loose task", "", "mock"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "session.view.refresh", nil); err != nil {
		t.Fatalf("session.view.refresh: %v", err)
	}
	view, _ := h.SignalValue("sessions.view")
	rows, _ := view.([]any)
	if len(rows) != 1 {
		t.Fatalf("view rows = %d, want 1 loose session row: %#v", len(rows), rows)
	}
	row, _ := rows[0].(map[string]any)
	if row["is_workspace"] == true {
		t.Fatalf("unexpected workspace row for session without folder: %#v", row)
	}
	if row["title"] != "Loose task" || row["indent"] != 0 {
		t.Fatalf("loose session row = %#v, want title and indent 0", row)
	}
	if ws := row["workspace"]; ws != "" {
		t.Fatalf("loose session workspace = %#v, want empty", ws)
	}
	for _, raw := range rows {
		m, _ := raw.(map[string]any)
		if fmt.Sprint(m["title"]) == "Default workspace" {
			t.Fatalf("default workspace row still present: %#v", rows)
		}
	}

	if err := h.SetSignalValue("shell.order_mode", "tree"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "session.view.refresh", nil); err != nil {
		t.Fatalf("session.view.refresh tree: %v", err)
	}
	view, _ = h.SignalValue("sessions.view")
	rows, _ = view.([]any)
	if len(rows) != 1 {
		t.Fatalf("tree view rows = %d, want 1 loose session row: %#v", len(rows), rows)
	}
	if row, _ = rows[0].(map[string]any); row["is_workspace"] == true {
		t.Fatalf("unexpected workspace row in tree view: %#v", row)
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

func TestWorkspaceOrderByCreationTimeNewestFirst(t *testing.T) {
	rt, h, store, _ := setupRuntime(t, &mockAdapter{})
	h.EnsureSignal("shell.order_mode", "workspace")
	h.EnsureSignal("shell.search_query", "")

	workspacePaths := func(hostRef *host.Host) []string {
		t.Helper()
		if _, err := hostRef.ExecCommand(context.Background(), "session.view.refresh", nil); err != nil {
			t.Fatalf("session.view.refresh: %v", err)
		}
		v, ok := hostRef.SignalValue("sessions.view")
		if !ok {
			t.Fatal("sessions.view signal missing")
		}
		rows, _ := v.([]any)
		var out []string
		for _, row := range rows {
			m, _ := row.(map[string]any)
			if m["is_workspace"] == true {
				p, _ := m["path"].(string)
				out = append(out, p)
			}
		}
		return out
	}
	assertOrder := func(label string, got, want []string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: workspace order = %v, want %v", label, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s: workspace order = %v, want %v", label, got, want)
			}
		}
	}

	dirA := t.TempDir()
	dirB := t.TempDir()
	dirC := t.TempDir()

	recA, err := rt.NewSession("A1", dirA, "mock")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, err := rt.NewSession("B1", dirB, "mock"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	rt.AddWorkspace(dirC)

	want := []string{dirC, dirB, dirA}
	assertOrder("initial", workspacePaths(h), want)

	// Selecting workspace A, switching to session A1, sending a prompt, and
	// creating a new session in A must not move workspace A ahead of B or C.
	if _, err := h.ExecCommand(context.Background(), "workspace.select", []any{dirA}); err != nil {
		t.Fatalf("workspace.select: %v", err)
	}
	assertOrder("after workspace.select A", workspacePaths(h), want)

	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{recA.ID}); err != nil {
		t.Fatalf("session.switch: %v", err)
	}
	assertOrder("after session.switch A1", workspacePaths(h), want)

	if _, err := rt.SendPrompt(context.Background(), recA.ID, "hello A", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	assertOrder("after SendPrompt A1", workspacePaths(h), want)

	if _, err := rt.NewSession("A2", dirA, "mock"); err != nil {
		t.Fatal(err)
	}
	assertOrder("after NewSession A2", workspacePaths(h), want)

	// Reloading from disk preserves newest-created-first order across
	// persisted workspaces even though dirA has the newest session/update.
	h2 := host.New()
	h2.EnsureSignal("shell.order_mode", "workspace")
	h2.EnsureSignal("shell.search_query", "")
	rt2 := agentrt.New(h2, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt2.Close)
	assertOrder("after reload", workspacePaths(h2), []string{dirB, dirA})
}

func TestSessionRenameCopyArchive(t *testing.T) {
	rt, h, _, _ := setupRuntime(t, &mockAdapter{})
	dir := t.TempDir()
	rec, err := rt.NewSession("Original title", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	if title, _ := h.SignalValue("agent.active.title"); title != "Original title" {
		t.Fatalf("agent.active.title after new session = %#v, want %q", title, "Original title")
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
	if title, _ := h.SignalValue("agent.active.title"); title != "Renamed title" {
		t.Fatalf("agent.active.title after rename = %#v, want %q", title, "Renamed title")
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

func TestClearSessionRemovesHistoryPersistently(t *testing.T) {
	mock := &mockAdapter{}
	var mu sync.Mutex
	calls := 0
	mock.onSend = func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		reply := "old reply"
		if n > 1 {
			reply = "new reply"
		}
		sink.Emit([]pluginapi.AgentEvent{
			{Type: "text", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: fmt.Sprintf("reply-%d", n), Payload: map[string]any{
				"role": "assistant", "text": reply, "done": true,
			}},
			{Type: "turn_done", SessionID: req.SessionID, TurnID: req.TurnID},
		})
	}
	rt, h, store, _ := setupRuntime(t, mock, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	h.EnsureSignal("agent.empty", false)
	h.EnsureSignal("agent.has_earlier", false)
	rec, err := rt.NewSession("Clear test", t.TempDir(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "first prompt", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	timelineText := func(h *host.Host) string {
		raw, _ := h.SignalValue("agent.timeline")
		var b strings.Builder
		list, _ := raw.([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			if m["kind"] == "text" {
				b.WriteString(fmt.Sprint(m["text"]))
			}
		}
		return b.String()
	}
	if !strings.Contains(timelineText(h), "old reply") {
		t.Fatalf("timeline missing initial reply: %q", timelineText(h))
	}
	if _, err := h.ExecCommand(context.Background(), "session.clear", nil); err != nil {
		t.Fatalf("session.clear: %v", err)
	}
	if text := timelineText(h); text != "" {
		t.Fatalf("timeline after clear = %q, want empty", text)
	}
	if empty, _ := h.SignalValue("agent.empty"); empty != true {
		t.Fatalf("agent.empty after clear = %#v", empty)
	}
	if hasEarlier, _ := h.SignalValue("agent.has_earlier"); hasEarlier != false {
		t.Fatalf("agent.has_earlier after clear = %#v", hasEarlier)
	}
	events, err := store.LoadEvents(context.Background(), rec.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 0 {
		t.Fatalf("stored events after clear = %d, want 0", len(events))
	}

	if _, err := rt.SendPrompt(context.Background(), rec.ID, "second prompt", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()
	text := timelineText(h)
	if strings.Contains(text, "old reply") || strings.Contains(text, "first prompt") {
		t.Fatalf("old history returned after new message: %q", text)
	}
	if !strings.Contains(text, "new reply") || !strings.Contains(text, "second prompt") {
		t.Fatalf("timeline missing new message: %q", text)
	}

	// Switching to another session and back must keep the cleared history gone.
	other, err := rt.NewSession("Other", t.TempDir(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SwitchSession(other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SwitchSession(rec.ID); err != nil {
		t.Fatal(err)
	}
	switchedBack := timelineText(h)
	if strings.Contains(switchedBack, "old reply") || strings.Contains(switchedBack, "first prompt") {
		t.Fatalf("old history returned after session switch: %q", switchedBack)
	}
	if !strings.Contains(switchedBack, "new reply") {
		t.Fatalf("timeline missing new message after switch: %q", switchedBack)
	}

	// Reloading from the store must not bring the cleared history back.
	h2 := host.New()
	rt2 := agentrt.New(h2, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt2.Close)
	if _, err := rt2.SwitchSession(rec.ID); err != nil {
		t.Fatalf("SwitchSession after reload: %v", err)
	}
	reloaded := timelineText(h2)
	if strings.Contains(reloaded, "old reply") || strings.Contains(reloaded, "first prompt") {
		t.Fatalf("old history returned after reload: %q", reloaded)
	}
	if !strings.Contains(reloaded, "new reply") {
		t.Fatalf("reloaded timeline missing new message: %q", reloaded)
	}
}

func TestQueueRichEventsFreeTextInteractionAndToggles(t *testing.T) {
	mock := &mockAdapter{}
	mock.onSend = func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
		lines := strings.Repeat("tool output line\n", 300)
		sink.Emit([]pluginapi.AgentEvent{
			{Type: "session_info", SessionID: req.SessionID, Payload: map[string]any{"title": "Named by backend"}},
			{Type: "queue", SessionID: req.SessionID, Payload: map[string]any{"steering": []any{"keep going"}, "followUp": []any{}}},
			{Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "call-x", Payload: map[string]any{
				"call_id": "call-x", "name": "bash", "status": "done", "output": lines,
			}},
			{Type: "interaction", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "i-text", Payload: map[string]any{
				"request_id": "i-text", "kind": "input", "title": "Enter a value",
			}},
			{Type: "ext", SessionID: req.SessionID, Payload: map[string]any{
				"ext_type": "ext.pi.notify", "payload": map[string]any{"message": "hello from extension"},
			}},
		})
	}
	rt, h, _, _ := setupRuntime(t, mock, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	rec, err := rt.NewSession("Original", t.TempDir(), "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hello", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()

	// session_info renamed the session record.
	for _, r := range rt.ListSessions() {
		if r.ID == rec.ID && r.Title != "Named by backend" {
			t.Fatalf("title = %q, want Named by backend", r.Title)
		}
	}
	if q, _ := h.SignalValue("agent.queue"); len(q.([]any)) != 1 {
		t.Fatalf("agent.queue = %#v", q)
	}
	if has, _ := h.SignalValue("agent.has_queue"); has != true {
		t.Fatalf("agent.has_queue = %#v", has)
	}
	timeline, _ := h.SignalValue("agent.timeline")
	var toolItem map[string]any
	var interaction map[string]any
	var extItem map[string]any
	for _, raw := range timeline.([]any) {
		m, _ := raw.(map[string]any)
		switch m["kind"] {
		case "tool_call":
			toolItem = m
		case "interaction":
			interaction = m
		case "ext":
			extItem = m
		}
	}
	if toolItem == nil || toolItem["truncated"] != true {
		t.Fatalf("tool item = %#v", toolItem)
	}
	if interaction == nil || interaction["free_text"] != true || interaction["has_options"] != false {
		t.Fatalf("interaction = %#v", interaction)
	}
	if extItem == nil || extItem["ext_message"] != "hello from extension" {
		t.Fatalf("ext item = %#v", extItem)
	}
	if _, err := h.ExecCommand(context.Background(), "tool.toggle", []any{rec.ID, "call-x"}); err != nil {
		t.Fatalf("tool.toggle: %v", err)
	}
	timeline, _ = h.SignalValue("agent.timeline")
	for _, raw := range timeline.([]any) {
		m, _ := raw.(map[string]any)
		if m["kind"] == "tool_call" && m["call_id"] == "call-x" {
			text, _ := m["output_text"].(string)
			if m["expanded"] != true || strings.Count(text, "\n") < 100 {
				t.Fatalf("expanded tool item = %#v", m)
			}
		}
	}
	if _, err := h.ExecCommand(context.Background(), "interaction.reply", []any{map[string]any{
		"request_id": "i-text", "session_id": rec.ID, "text": "typed answer",
	}}); err != nil {
		t.Fatalf("interaction.reply: %v", err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if len(mock.replies) != 1 || mock.replies[0].Text != "typed answer" {
		t.Fatalf("interaction replies = %+v", mock.replies)
	}
}

func TestDefaultAdapterPrefersPi(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	dir := t.TempDir()
	h.SetStateRoot(dir)
	scope := h.Scope(root, "adapter.registry")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "loomos/model-echo", DisplayName: "Echo"}, &mockAdapter{})
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "pi", DisplayName: "Pi"}, &mockAdapter{})
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store)
	defer rt.Close()
	rec, err := rt.NewSession("Default", dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec.AdapterID != "pi" {
		t.Fatalf("default adapter id = %q, want pi", rec.AdapterID)
	}
}

func TestSessionOptionsPersistAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	options := []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: "acme/alpha", Choices: []string{"acme/alpha", "acme/beta"}, ChoiceLabels: []string{"Alpha Model", "Beta Model"}, Category: "model"},
		{ID: "thinking", Label: "Thinking", Value: "low", Choices: []string{"low", "high"}, Category: "thinking"},
	}
	newRuntime := func() (*agentrt.Runtime, *host.Host) {
		root := cordis.New()
		t.Cleanup(func() { root.Fiber().Dispose() })
		h := host.New()
		h.SetStateRoot(dir)
		scope := h.Scope(root, "persist.adapter")
		scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "mock", DisplayName: "Mock", Options: options}, &mockAdapter{})
		rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
		t.Cleanup(rt.Close)
		return rt, h
	}

	rt1, _ := newRuntime()
	rec, err := rt1.NewSession("Persist options", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	if err := rt1.SetOption(context.Background(), rec.ID, "model", "acme/beta"); err != nil {
		t.Fatalf("SetOption model: %v", err)
	}
	if err := rt1.SetOption(context.Background(), rec.ID, "thinking", "high"); err != nil {
		t.Fatalf("SetOption thinking: %v", err)
	}
	rt1.Close()

	rt2, h2 := newRuntime()
	if _, err := rt2.SwitchSession(rec.ID); err != nil {
		t.Fatalf("SwitchSession after restart: %v", err)
	}
	summary, _ := h2.SignalValue("agent.model_summary")
	if summary != "Beta Model High ^" {
		t.Fatalf("model summary after restart = %#v, want %q", summary, "Beta Model High ^")
	}
	thinkingSummary, _ := h2.SignalValue("agent.thinking_summary")
	if thinkingSummary != "High ›" {
		t.Fatalf("thinking summary after restart = %#v", thinkingSummary)
	}
	opts, _ := h2.SignalValue("agent.options")
	foundModel, foundThinking := false, false
	for _, raw := range opts.([]any) {
		m, _ := raw.(map[string]any)
		if m["id"] == "model" && m["value"] == "acme/beta" {
			foundModel = true
		}
		if m["id"] == "thinking" && m["value"] == "high" {
			foundThinking = true
		}
	}
	if !foundModel || !foundThinking {
		t.Fatalf("options after restart = %#v", opts)
	}
	choices, _ := h2.SignalValue("agent.model_choices")
	hasBetaLabel := false
	for _, raw := range choices.([]any) {
		m, _ := raw.(map[string]any)
		if m["value"] == "acme/beta" && m["label"] == "Beta Model" && m["selected"] == true {
			hasBetaLabel = true
		}
	}
	if !hasBetaLabel {
		t.Fatalf("model choices after restart = %#v", choices)
	}
}

func TestActiveSessionRestoresAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	newRuntime := func() (*agentrt.Runtime, *host.Host) {
		root := cordis.New()
		t.Cleanup(func() { root.Fiber().Dispose() })
		h := host.New()
		h.SetStateRoot(dir)
		scope := h.Scope(root, "active.adapter")
		scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "mock", DisplayName: "Mock"}, &mockAdapter{})
		rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
		t.Cleanup(rt.Close)
		return rt, h
	}

	rt1, _ := newRuntime()
	recA, err := rt1.NewSession("Focus A", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt1.SendPrompt(context.Background(), recA.ID, "remember me", nil); err != nil {
		t.Fatal(err)
	}
	rt1.Flush()
	recB, err := rt1.NewSession("Focus B", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	_ = recB
	// Switch back to A so A is the session open on exit.
	if _, err := rt1.SwitchSession(recA.ID); err != nil {
		t.Fatal(err)
	}
	if rt1.ActiveSessionID() != recA.ID {
		t.Fatalf("active before restart = %q, want %q", rt1.ActiveSessionID(), recA.ID)
	}
	rt1.Close()

	rt2, h2 := newRuntime()
	if got := rt2.ActiveSessionID(); got != recA.ID {
		t.Fatalf("active after restart = %q, want %q", got, recA.ID)
	}
	if got, _ := h2.SignalValue("agent.active.session"); got != recA.ID {
		t.Fatalf("agent.active.session = %#v, want %q", got, recA.ID)
	}
	timeline, _ := h2.SignalValue("agent.timeline")
	items, _ := timeline.([]any)
	hasUserText := false
	for _, raw := range items {
		m, _ := raw.(map[string]any)
		if m["kind"] == "text" && m["role"] == "user" && strings.Contains(fmt.Sprint(m["text"]), "remember me") {
			hasUserText = true
		}
	}
	if !hasUserText {
		t.Fatalf("restored timeline missing user text: %#v", items)
	}
	view, _ := h2.SignalValue("sessions.view")
	selectedA := false
	for _, raw := range view.([]any) {
		m, _ := raw.(map[string]any)
		if m["id"] == recA.ID && m["selected"] == true {
			selectedA = true
		}
		if m["id"] == recB.ID && m["selected"] == true {
			t.Fatalf("session B still selected after restore")
		}
	}
	if !selectedA {
		t.Fatalf("restored session not selected in sidebar view: %#v", view)
	}
}

func TestHistoryStructuredParsingAndTurnFolding(t *testing.T) {
	mock := &mockAdapter{}
	mock.onSend = func(sink pluginapi.AgentStreamSink, req pluginapi.AgentPromptRequest) {
		sink.Emit([]pluginapi.AgentEvent{
			{Type: "ext", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "ext.hidden:1", Payload: map[string]any{
				"ext_type": "ext.internal.entry",
				"hidden":   true,
				"payload":  map[string]any{"entry": map[string]any{"raw_secret": "SHOULD_NOT_APPEAR"}},
			}},
			{Type: "commands", SessionID: req.SessionID, TurnID: req.TurnID, Payload: map[string]any{
				"commands": []any{map[string]any{"trigger": "/demo-cmd", "name": "demo-cmd", "description": "Demo"}},
			}},
			{Type: "session_tree", SessionID: req.SessionID, TurnID: req.TurnID, Payload: map[string]any{
				"tree": map[string]any{"root": "n1"},
			}},
			{Type: "ext", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "ext.hidden:2", Payload: map[string]any{
				"ext_type": "ext.internal.status",
				"payload":  map[string]any{"hidden": true, "statusKey": "k", "statusText": "v"},
			}},
			{Type: "thought", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "thought-1", Payload: map[string]any{
				"text": "Let me inspect the repository first.", "done": true, "duration_ms": int64(1200),
			}},
			{Type: "text", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "note-1", Payload: map[string]any{
				"role": "assistant", "text": "Checking main.go now.", "done": true,
			}},
			{Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "call-read", Payload: map[string]any{
				"call_id": "call-read", "name": "read", "status": "done",
				"args":   map[string]any{"path": "main.go"},
				"output": "package main\nfunc main() {}",
			}},
			{Type: "tool_call", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "call-bash", Payload: map[string]any{
				"call_id": "call-bash", "name": "bash", "status": "done",
				"args":   map[string]any{"command": "go test ./..."},
				"output": "ok loomos",
			}},
			{Type: "text", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "final-1", Payload: map[string]any{
				"role": "assistant", "text": "All checks passed!", "done": true,
			}},
			{Type: "ext", SessionID: req.SessionID, TurnID: req.TurnID, BlockID: "ext-post", Payload: map[string]any{
				"ext_type": "ext.custom.notice",
				"title":    "Post-answer notice",
				"detail":   "completed",
			}},
			{Type: "metrics", SessionID: req.SessionID, TurnID: req.TurnID, Payload: map[string]any{
				"model": "pi-model", "input_tokens": 10, "output_tokens": 5,
			}},
			{Type: "turn_done", SessionID: req.SessionID, TurnID: req.TurnID},
		})
	}
	rt, h, _, _ := setupRuntime(t, mock, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	dir := h.StateRoot()
	rec, err := rt.NewSession("Folding test", dir, "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "run checks", nil); err != nil {
		t.Fatal(err)
	}
	rt.Flush()

	checkTimeline := func(label string, hostRef *host.Host, wantTurnExpanded bool) string {
		t.Helper()
		tl, _ := hostRef.SignalValue("agent.timeline")
		items, _ := tl.([]any)
		var turnKey string
		var sawSummary, sawFinal, sawThought, sawReadTool, sawNote, sawPostExt bool
		summaryIdx, maxDetailIdx, finalIdx := -1, -1, -1
		for i, raw := range items {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" {
				et, _ := m["ext_type"].(string)
				if et == "ext.internal.entry" || et == "ext.internal.status" {
					t.Fatalf("%s: hidden ext event %q leaked into timeline: %#v", label, et, m)
				}
				if i > maxDetailIdx {
					maxDetailIdx = i
				}
				if m["block_id"] == "ext-post" {
					sawPostExt = true
					if m["turn_folded"] != !wantTurnExpanded {
						t.Fatalf("%s: ext-post turn_folded=%v, want %v", label, m["turn_folded"], !wantTurnExpanded)
					}
				}
			}
			switch m["kind"] {
			case "turn_summary":
				sawSummary = true
				summaryIdx = i
				turnKey, _ = m["turn_key"].(string)
				if m["is_collapsed"] != !wantTurnExpanded {
					t.Fatalf("%s: turn_summary is_collapsed=%v, want %v", label, m["is_collapsed"], !wantTurnExpanded)
				}
			case "thought":
				sawThought = true
				if i > maxDetailIdx {
					maxDetailIdx = i
				}
				if m["turn_folded"] != !wantTurnExpanded {
					t.Fatalf("%s: thought turn_folded=%v, want %v", label, m["turn_folded"], !wantTurnExpanded)
				}
				if m["session_id"] != rec.ID {
					t.Fatalf("%s: thought session_id=%v, want %q", label, m["session_id"], rec.ID)
				}
			case "tool_call":
				if i > maxDetailIdx {
					maxDetailIdx = i
				}
				if m["call_id"] == "call-read" {
					sawReadTool = true
					if m["turn_folded"] != !wantTurnExpanded {
						t.Fatalf("%s: tool_call turn_folded=%v, want %v", label, m["turn_folded"], !wantTurnExpanded)
					}
					if hdr, _ := m["header_text"].(string); !strings.Contains(hdr, "read") || !strings.Contains(hdr, "main.go") {
						t.Fatalf("%s: unexpected tool header_text=%q", label, hdr)
					}
				}
			case "text":
				if m["logical_id"] == "note-1" {
					sawNote = true
					if i > maxDetailIdx {
						maxDetailIdx = i
					}
					if m["is_intermediate"] != true || m["turn_folded"] != !wantTurnExpanded {
						t.Fatalf("%s: intermediate note = %#v", label, m)
					}
				}
				if m["logical_id"] == "final-1" {
					sawFinal = true
					finalIdx = i
					if m["is_intermediate"] != false || m["turn_folded"] != false {
						t.Fatalf("%s: final text = %#v", label, m)
					}
				}
			case "metrics":
				if m["hide_inline"] != true {
					t.Fatalf("%s: metrics block missing hide_inline=true: %#v", label, m)
				}
			}
		}
		if !sawSummary || !sawFinal || !sawThought || !sawReadTool || !sawNote || !sawPostExt {
			t.Fatalf("%s: missing expected blocks (summary=%v final=%v thought=%v read=%v note=%v postExt=%v); items=%#v",
				label, sawSummary, sawFinal, sawThought, sawReadTool, sawNote, sawPostExt, items)
		}
		if !(summaryIdx >= 0 && maxDetailIdx > summaryIdx && finalIdx > maxDetailIdx) {
			t.Fatalf("%s: invalid turn item order (summaryIdx=%d maxDetailIdx=%d finalIdx=%d); items=%#v",
				label, summaryIdx, maxDetailIdx, finalIdx, items)
		}
		return turnKey
	}

	turnKey := checkTimeline("live-collapsed", h, false)
	cmds, _ := h.SignalValue("agent.slash_commands")
	foundDemo := false
	for _, raw := range cmds.([]any) {
		if m, ok := raw.(map[string]any); ok && m["trigger"] == "/demo-cmd" {
			foundDemo = true
		}
	}
	if !foundDemo {
		t.Fatalf("generic commands event did not populate agent.slash_commands: %#v", cmds)
	}

	// Toggle the completed turn open and verify intermediate steps unfold.
	if _, err := h.ExecCommand(context.Background(), "block.toggle", []any{rec.ID, turnKey}); err != nil {
		t.Fatalf("block.toggle turn: %v", err)
	}
	checkTimeline("live-expanded", h, true)

	// Toggle individual tool_call and thought blocks.
	if collapsed, err := h.ExecCommand(context.Background(), "block.toggle", []any{rec.ID, "call-read"}); err != nil || collapsed != false {
		t.Fatalf("block.toggle call-read = (%v, %v), want (false, nil)", collapsed, err)
	}
	if collapsed, err := h.ExecCommand(context.Background(), "block.toggle", []any{rec.ID, "thought-1"}); err != nil || collapsed != false {
		t.Fatalf("block.toggle thought-1 = (%v, %v), want (false, nil)", collapsed, err)
	}
	rt.Close()

	// Replay from disk: internal ext events stay filtered out and completed turn folds by default.
	h2 := host.New()
	h2.SetStateRoot(dir)
	store2, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt2 := agentrt.New(h2, store2, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt2.Close()
	if _, err := rt2.SwitchSession(rec.ID); err != nil {
		t.Fatalf("SwitchSession replay: %v", err)
	}
	checkTimeline("replayed-collapsed", h2, false)
}

func TestAdapterRegistrationRefreshesProjection(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	dir := t.TempDir()
	h.SetStateRoot(dir)
	scope := h.Scope(root, "adapter.registry")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "loomos/model-echo", DisplayName: "Echo"}, &mockAdapter{})
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store)
	defer rt.Close()
	adapterIDs := func() []string {
		raw, _ := h.SignalValue("agent.adapters")
		var out []string
		for _, item := range raw.([]any) {
			m, _ := item.(map[string]any)
			id, _ := m["id"].(string)
			out = append(out, id)
		}
		return out
	}
	if got := adapterIDs(); len(got) != 1 || got[0] != "loomos/model-echo" {
		t.Fatalf("initial adapters = %v", got)
	}
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "pi", DisplayName: "Pi"}, &mockAdapter{})
	if got := adapterIDs(); len(got) != 2 || got[1] != "pi" {
		t.Fatalf("adapters after registration = %v", got)
	}
}

func TestGenericCrossAdapterModelAndThinkingSelection(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	dir := t.TempDir()
	h.SetStateRoot(dir)

	scopeA := h.Scope(root, "local/agent-a")
	scopeA.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          "local/agent-a",
		DisplayName: "Agent Alpha",
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: "alpha/m1", Choices: []string{"alpha/m1"}, ChoiceLabels: []string{"Alpha One"}, Category: "model"},
			{ID: "thinking", Label: "Thinking", Value: "low", Choices: []string{"off", "low"}, Category: "thinking"},
		},
	}, &mockAdapter{})

	scopeB := h.Scope(root, "local/provider-b")
	scopeB.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          "local/provider-b",
		DisplayName: "Provider Beta",
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: "beta/m2", Choices: []string{"beta/m2"}, ChoiceLabels: []string{"Beta Two"}, Category: "model"},
			{ID: "thinking", Label: "Thinking", Value: "medium", Choices: []string{"off", "low", "medium", "high", "xhigh"}, Category: "thinking"},
		},
	}, &mockAdapter{})

	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()

	rec, err := rt.NewSession("Generic switch", dir, "local/agent-a")
	if err != nil {
		t.Fatal(err)
	}

	groupsRaw, _ := h.SignalValue("agent.model_groups")
	groupsStr := fmt.Sprint(groupsRaw)
	if !strings.Contains(groupsStr, "Alpha One") || !strings.Contains(groupsStr, "Beta Two") || !strings.Contains(groupsStr, "beta (Provider Beta)") {
		t.Fatalf("model_groups missing third-party adapters: %s", groupsStr)
	}

	// Switch to Provider Beta's model and verify thinking choices update to Beta's levels.
	if err := rt.SetOptionForAdapter(context.Background(), rec.ID, "local/provider-b", "model", "beta/m2"); err != nil {
		t.Fatalf("switch to provider-b: %v", err)
	}
	if adapter, _ := h.SignalValue("agent.active.adapter"); adapter != "local/provider-b" {
		t.Fatalf("active adapter = %#v, want local/provider-b", adapter)
	}
	thinkRaw, _ := h.SignalValue("agent.thinking_choices")
	thinkStr := fmt.Sprint(thinkRaw)
	if !strings.Contains(thinkStr, "xhigh") || !strings.Contains(thinkStr, "medium") {
		t.Fatalf("thinking_choices did not switch to provider-b levels: %s", thinkStr)
	}

	// Switch back to Agent Alpha's model and verify thinking choices revert.
	if err := rt.SetOptionForAdapter(context.Background(), rec.ID, "local/agent-a", "model", "alpha/m1"); err != nil {
		t.Fatalf("switch back to agent-a: %v", err)
	}
	if adapter, _ := h.SignalValue("agent.active.adapter"); adapter != "local/agent-a" {
		t.Fatalf("active adapter after switch back = %#v, want local/agent-a", adapter)
	}
	thinkRaw, _ = h.SignalValue("agent.thinking_choices")
	thinkStr = fmt.Sprint(thinkRaw)
	if strings.Contains(thinkStr, "xhigh") {
		t.Fatalf("thinking_choices kept stale provider-b levels: %s", thinkStr)
	}
}

func TestWorkspaceRenameOpenAndDelete(t *testing.T) {
	rt, h, store, _ := setupRuntime(t, &mockAdapter{})
	h.EnsureSignal("shell.order_mode", "workspace")
	h.EnsureSignal("shell.search_query", "")
	h.EnsureSignal("shell.workspace_options_id", "")
	h.EnsureSignal("shell.workspace_rename_id", "")

	dirA := t.TempDir()
	dirB := t.TempDir()
	recA, err := rt.NewSession("Alpha task", dirA, "mock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.NewSession("Beta task", dirB, "mock"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "workspace.select", []any{dirA}); err != nil {
		t.Fatalf("workspace.select: %v", err)
	}

	// Rename updates the workspace row title and active workspace name.
	if _, err := h.ExecCommand(context.Background(), "workspace.rename", []any{dirA, "Custom Alpha"}); err != nil {
		t.Fatalf("workspace.rename: %v", err)
	}
	if got, _ := h.SignalValue("workspace.active_name"); got != "Custom Alpha" {
		t.Fatalf("workspace.active_name = %#v, want Custom Alpha", got)
	}
	hasRenamed := false
	view, _ := h.SignalValue("sessions.view")
	for _, raw := range view.([]any) {
		row, _ := raw.(map[string]any)
		if row["is_workspace"] == true && row["path"] == dirA {
			if row["title"] != "Custom Alpha" {
				t.Fatalf("renamed workspace row title = %#v", row["title"])
			}
			hasRenamed = true
		}
	}
	if !hasRenamed {
		t.Fatalf("renamed workspace row missing: %#v", view)
	}

	// Open in file manager delegates to the host path opener.
	var opened string
	h.SetPathOpener(func(path string) error {
		opened = path
		return nil
	})
	if _, err := h.ExecCommand(context.Background(), "workspace.open_folder", []any{dirA}); err != nil {
		t.Fatalf("workspace.open_folder: %v", err)
	}
	if opened != dirA {
		t.Fatalf("opened path = %q, want %q", opened, dirA)
	}

	// The renamed workspace and its session survive restart.
	rt.Close()
	h2 := host.New()
	h2.EnsureSignal("shell.order_mode", "workspace")
	h2.EnsureSignal("shell.search_query", "")
	h2.EnsureSignal("shell.workspace_options_id", "")
	h2.EnsureSignal("shell.workspace_rename_id", "")
	rt2 := agentrt.New(h2, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt2.Close)
	view, _ = h2.SignalValue("sessions.view")
	foundRenamed := false
	for _, raw := range view.([]any) {
		row, _ := raw.(map[string]any)
		if row["is_workspace"] == true && row["path"] == dirA && row["title"] == "Custom Alpha" {
			foundRenamed = true
		}
	}
	if !foundRenamed {
		t.Fatalf("renamed workspace not restored after restart: %#v", view)
	}

	// Delete removes the workspace from loomos and hides its sessions, while
	// leaving the other workspace intact.
	if _, err := h2.ExecCommand(context.Background(), "workspace.delete", []any{dirA}); err != nil {
		t.Fatalf("workspace.delete: %v", err)
	}
	for _, ws := range rt2.Workspaces() {
		if ws == dirA {
			t.Fatalf("deleted workspace %q still listed", dirA)
		}
	}
	if got := rt2.ActiveWorkspace(); got == dirA {
		t.Fatalf("deleted workspace still active")
	}
	view, _ = h2.SignalValue("sessions.view")
	for _, raw := range view.([]any) {
		row, _ := raw.(map[string]any)
		if row["path"] == dirA || row["id"] == recA.ID {
			t.Fatalf("deleted workspace row/session still visible: %#v", row)
		}
	}
	rt2.Close()

	// Deletion persists across restart.
	h3 := host.New()
	h3.EnsureSignal("shell.order_mode", "workspace")
	h3.EnsureSignal("shell.search_query", "")
	h3.EnsureSignal("shell.workspace_options_id", "")
	h3.EnsureSignal("shell.workspace_rename_id", "")
	rt3 := agentrt.New(h3, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt3.Close)
	for _, ws := range rt3.Workspaces() {
		if ws == dirA {
			t.Fatalf("deleted workspace %q reappeared after restart", dirA)
		}
	}
	view, _ = h3.SignalValue("sessions.view")
	for _, raw := range view.([]any) {
		row, _ := raw.(map[string]any)
		if row["path"] == dirA || row["id"] == recA.ID {
			t.Fatalf("deleted workspace reappeared in sidebar after restart: %#v", row)
		}
	}
}

func TestLoadedSessionPreservesUpdatedAt(t *testing.T) {
	dir := t.TempDir()
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-48 * time.Hour).Truncate(time.Second)
	rec := pluginapi.SessionRecord{
		ID:        "ls_old_session",
		Title:     "Old session",
		Workspace: filepath.Base(dir),
		CWD:       dir,
		AdapterID: "mock",
		Status:    "idle",
		CreatedAt: old.Add(-time.Hour),
		UpdatedAt: old,
		Meta:      map[string]any{"active": false},
	}
	if err := store.SaveIndex(context.Background(), []pluginapi.SessionRecord{rec}); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendEvents(context.Background(), rec.ID, []pluginapi.AgentEvent{
		{Type: "text", TurnID: "t1", BlockID: "b1", Payload: map[string]any{"role": "assistant", "text": "hello", "done": true}},
	}); err != nil {
		t.Fatal(err)
	}

	h := host.New()
	h.SetStateRoot(dir)
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	scope := h.Scope(root, "test.adapter")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{ID: "mock", DisplayName: "Mock"}, &mockAdapter{})
	h.EnsureSignal("shell.order_mode", "workspace")
	h.EnsureSignal("shell.search_query", "")
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)

	if _, err := h.ExecCommand(context.Background(), "session.switch", []any{rec.ID}); err != nil {
		t.Fatalf("session.switch: %v", err)
	}
	found := false
	for _, got := range rt.ListSessions() {
		if got.ID != rec.ID {
			continue
		}
		found = true
		if !got.UpdatedAt.Equal(old) {
			t.Fatalf("loaded UpdatedAt = %v, want %v", got.UpdatedAt, old)
		}
	}
	if !found {
		t.Fatal("loaded session missing from list")
	}
	view, _ := h.SignalValue("sessions.view")
	for _, raw := range view.([]any) {
		row, _ := raw.(map[string]any)
		if row["id"] == rec.ID {
			if row["updated_label"] == "now" {
				t.Fatalf("loaded session shown as updated now: %#v", row)
			}
			if row["updated_label"] != "2d" {
				t.Fatalf("loaded session updated_label = %#v, want 2d", row["updated_label"])
			}
		}
	}
}

func TestWorkspaceCollapseToggleAndPersistence(t *testing.T) {
	rt, h, store, _ := setupRuntime(t, &mockAdapter{})
	h.EnsureSignal("shell.order_mode", "workspace")
	h.EnsureSignal("shell.search_query", "")

	dirA := t.TempDir()
	dirB := t.TempDir()
	recA, err := rt.NewSession("Alpha task", dirA, "mock")
	if err != nil {
		t.Fatal(err)
	}
	recB, err := rt.NewSession("Beta task", dirB, "mock")
	if err != nil {
		t.Fatal(err)
	}
	rt.Flush()

	viewRows := func(hostRef *host.Host) []map[string]any {
		t.Helper()
		if _, err := hostRef.ExecCommand(context.Background(), "session.view.refresh", nil); err != nil {
			t.Fatalf("session.view.refresh: %v", err)
		}
		v, _ := hostRef.SignalValue("sessions.view")
		rows, _ := v.([]any)
		out := make([]map[string]any, 0, len(rows))
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			out = append(out, row)
		}
		return out
	}
	findRow := func(rows []map[string]any, id string) map[string]any {
		for _, row := range rows {
			if row["id"] == id {
				return row
			}
		}
		return nil
	}

	if _, err := h.ExecCommand(context.Background(), "workspace.toggle", []any{dirA}); err != nil {
		t.Fatalf("workspace.toggle collapse: %v", err)
	}
	if got := rt.ActiveWorkspace(); got != dirA {
		t.Fatalf("active workspace after toggle = %q, want %q", got, dirA)
	}
	rows := viewRows(h)
	if findRow(rows, recA.ID) != nil {
		t.Fatalf("collapsed workspace session still visible: %#v", rows)
	}
	if findRow(rows, recB.ID) == nil {
		t.Fatalf("other workspace session hidden: %#v", rows)
	}
	wsA := findRow(rows, "ws:"+dirA)
	if wsA == nil || wsA["collapsed"] != true || wsA["chevron_icon"] != "chevron-right" {
		t.Fatalf("collapsed workspace row = %#v", wsA)
	}

	if _, err := h.ExecCommand(context.Background(), "workspace.toggle", []any{dirA}); err != nil {
		t.Fatalf("workspace.toggle expand: %v", err)
	}
	rows = viewRows(h)
	if findRow(rows, recA.ID) == nil {
		t.Fatalf("expanded workspace session hidden: %#v", rows)
	}
	wsA = findRow(rows, "ws:"+dirA)
	if wsA == nil || wsA["collapsed"] != false || wsA["chevron_icon"] != "chevron-down" {
		t.Fatalf("expanded workspace row = %#v", wsA)
	}

	if _, err := h.ExecCommand(context.Background(), "workspace.toggle", []any{dirA}); err != nil {
		t.Fatalf("workspace.toggle collapse again: %v", err)
	}
	rt.Close()

	h2 := host.New()
	h2.EnsureSignal("shell.order_mode", "workspace")
	h2.EnsureSignal("shell.search_query", "")
	rt2 := agentrt.New(h2, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt2.Close)
	rows = viewRows(h2)
	if findRow(rows, recA.ID) != nil {
		t.Fatalf("persisted collapsed workspace session visible: %#v", rows)
	}
	wsA = findRow(rows, "ws:"+dirA)
	if wsA == nil || wsA["collapsed"] != true {
		t.Fatalf("persisted collapsed workspace row = %#v", wsA)
	}
}
