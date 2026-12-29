package yaegi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"loomos/internal/agentrt"
	"loomos/internal/pluginapi"
	"loomos/internal/sessionstore"
)

const fakeACP = `#!/usr/bin/env python3
import sys, json

prompt_id = None
def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    try:
        msg = json.loads(raw)
    except Exception:
        continue
    method = msg.get("method")
    mid = msg.get("id")
    if method == "initialize":
        send({"jsonrpc": "2.0", "id": mid, "result": {"protocolVersion": 1, "agentCapabilities": {"loadSession": True}}})
    elif method == "session/new":
        send({"jsonrpc": "2.0", "id": mid, "result": {"sessionId": "acp-s1"}})
    elif method == "session/load":
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
    elif method == "session/prompt":
        prompt_id = mid
        sid = msg["params"]["sessionId"]
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "Hello "}}}})
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": sid, "update": {"sessionUpdate": "tool_call", "toolCallId": "tc-1", "title": "bash", "kind": "execute", "status": "pending", "rawInput": {"cmd": "ls"}}}})
        send({"jsonrpc": "2.0", "id": 100, "method": "session/request_permission", "params": {"sessionId": sid, "toolCall": {"title": "bash", "kind": "execute"}, "options": [{"optionId": "allow", "name": "Allow", "kind": "allow_once"}, {"optionId": "deny", "name": "Deny", "kind": "reject_once"}]}})
    elif method is None and mid == 100:
        send({"jsonrpc": "2.0", "method": "session/update", "params": {"sessionId": "acp-s1", "update": {"sessionUpdate": "agent_message_chunk", "content": {"type": "text", "text": "allowed"}}}})
        if prompt_id is not None:
            send({"jsonrpc": "2.0", "id": prompt_id, "result": {"stopReason": "end_turn", "usage": {"inputTokens": 12, "outputTokens": 3}}})
    elif method == "session/cancel":
        pass
`

func TestACPAdapterEndToEnd(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-acp.py")
	if err := os.WriteFile(script, []byte(fakeACP), 0o755); err != nil {
		t.Fatal(err)
	}
	profiles, _ := json.Marshal([]map[string]any{{
		"id":           "acp.test",
		"display_name": "Fake ACP",
		"command":      script,
	}})
	t.Setenv("LOOMOS_ACP_PROFILES", string(profiles))
	t.Setenv("LOOMOS_HOME", dir)

	l, h := newTestLoader(t)
	h.SetStateRoot(dir)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-acp")); err != nil {
		t.Fatalf("LoadDir(adapter-acp) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("acp.test"); !ok {
		t.Fatalf("acp.test adapter not registered; available=%+v", h.AgentAdapters())
	}
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("ACP test", dir, "acp.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	waitFor(t, 5*time.Second, func() bool {
		v, _ := h.SignalValue("agent.interactions")
		list, _ := v.([]any)
		return len(list) == 1
	}, "interaction request")
	ints, _ := h.SignalValue("agent.interactions")
	reqID := ints.([]any)[0].(map[string]any)["request_id"].(string)
	if _, err := h.ExecCommand(context.Background(), "interaction.reply", []any{reqID, "allow", rec.ID}); err != nil {
		t.Fatalf("interaction.reply: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		var text strings.Builder
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "text" {
				s, _ := m["text"].(string)
				text.WriteString(s)
			}
		}
		status, _ := h.SignalValue("agent.active.status")
		return strings.Contains(text.String(), "Hello ") && strings.Contains(text.String(), "allowed") && status == "idle"
	}, "streamed ACP response and turn completion")
	rt.Flush()
	recs := rt.ListSessions()
	var stored *pluginapi.SessionRecord
	for i := range recs {
		if recs[i].ID == rec.ID {
			stored = &recs[i]
		}
	}
	if stored == nil || stored.BackendRef["session_id"] != "acp-s1" {
		t.Fatalf("backend_ref = %#v", stored)
	}
	if err := l.Unload("adapter-acp"); err != nil {
		t.Fatalf("Unload(adapter-acp) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("acp.test"); ok {
		t.Fatal("adapter still registered after unload")
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestACPProfilesHideUninstalledBridges(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("LOOMOS_ACP_PROFILES", "")
	l, h := newTestLoader(t)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-acp")); err != nil {
		t.Fatalf("LoadDir(adapter-acp) = %v", err)
	}
	if adapters := h.AgentAdapters(); len(adapters) != 0 {
		t.Fatalf("uninstalled ACP adapters registered: %+v", adapters)
	}
}
