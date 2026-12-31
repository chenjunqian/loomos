package yaegi

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"loomos/internal/agentrt"
	"loomos/internal/pluginapi"
	"loomos/internal/sessionstore"
)

const fakePiRPC = `#!/usr/bin/env python3
import sys, json

session_path = ""
args = sys.argv[1:]
for i, arg in enumerate(args):
    if arg == "--session" and i + 1 < len(args):
        session_path = args[i + 1]
state = {"running": False, "thinking": "medium", "name": "Pi session", "model": {"id": "pi-model", "provider": "test", "name": "Pi Model"}}

def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()

def respond(mid, command, data=None):
    msg = {"type": "response", "command": command, "success": True}
    if mid:
        msg["id"] = mid
    if data is not None:
        msg["data"] = data
    send(msg)

def finish_turn(aborted=False):
    state["running"] = False
    send({"type": "agent_settled", "aborted": aborted})

def emit_assistant_text(seq, text):
    send({"type": "message_start", "message": {"role": "assistant", "content": []}})
    send({"type": "message_update", "usage": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 0},
          "assistantMessageEvent": {"type": "text_delta", "contentIndex": 0, "delta": text}})
    send({"type": "message_update", "usage": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 0},
          "assistantMessageEvent": {"type": "text_end", "contentIndex": 0, "content": text}})
    send({"type": "message_end", "message": {
        "role": "assistant", "model": "pi-model", "provider": "test",
        "content": [{"type": "text", "text": text}],
        "usage": {"input": 7, "output": 2, "cacheRead": 1, "cacheWrite": 0, "totalTokens": 10,
                  "cost": {"input": 0.001, "output": 0.002, "cacheRead": 0, "cacheWrite": 0, "total": 0.01}},
    }})

for raw in sys.stdin:
    raw = raw.strip()
    if not raw:
        continue
    try:
        msg = json.loads(raw)
    except Exception:
        continue
    typ = msg.get("type")
    mid = msg.get("id")
    if typ == "get_state":
        respond(mid, "get_state", {
            "model": state["model"],
            "thinkingLevel": state["thinking"],
            "isStreaming": state["running"],
            "steeringMode": "one-at-a-time",
            "followUpMode": "one-at-a-time",
            "sessionFile": session_path,
            "sessionId": "pi-sess",
            "sessionName": state.get("name", "Pi session"),
            "autoCompactionEnabled": True,
        })
    elif typ == "get_available_models":
        respond(mid, "get_available_models", {"models": [
            state["model"],
            {"id": "other", "provider": "test", "name": "Other Model"},
        ]})
    elif typ == "get_available_thinking_levels":
        respond(mid, "get_available_thinking_levels", {"levels": ["off", "low", "medium", "high"]})
    elif typ == "get_commands":
        respond(mid, "get_commands", {"commands": [
            {"name": "fix-tests", "description": "Fix failing tests", "source": "prompt"},
        ]})
    elif typ == "prompt":
        state["running"] = True
        message = msg.get("message", "")
        respond(mid, "prompt", {"disposition": "started"})
        send({"type": "agent_start"})
        if message.startswith("/fix-tests"):
            emit_assistant_text(1, "extension handled: " + message)
            finish_turn()
        else:
            emit_assistant_text(1, "Pi says hi")
            send({"type": "tool_execution_start", "toolCallId": "call-1", "toolName": "read", "args": {"path": "a.go"}})
            send({"type": "tool_execution_update", "toolCallId": "call-1", "toolName": "read",
                  "partialResult": {"content": [{"type": "text", "text": "partial"}]}})
            send({"type": "tool_execution_end", "toolCallId": "call-1", "toolName": "read",
                  "result": {"content": [{"type": "text", "text": "file contents"}]}, "isError": False})
            send({"type": "extension_ui_request", "id": "ui-1", "method": "select",
                  "title": "Allow shell?", "options": ["Allow", "Block"]})
            send({"type": "queue_update", "steering": ["keep going"], "followUp": []})
    elif typ == "extension_ui_response":
        send({"type": "agent_start"})
        emit_assistant_text(2, "allowed")
        send({"type": "queue_update", "steering": [], "followUp": []})
        finish_turn()
    elif typ == "set_thinking_level":
        state["thinking"] = msg.get("level", "medium")
        respond(mid, "set_thinking_level")
        send({"type": "thinking_level_changed", "level": state["thinking"]})
    elif typ == "set_model":
        state["model"] = {"id": msg.get("modelId", "pi-model"), "provider": msg.get("provider", "test"), "name": "Pi Model"}
        respond(mid, "set_model", state["model"])
    elif typ == "set_steering_mode" or typ == "set_follow_up_mode" or typ == "set_auto_compaction" or typ == "set_auto_retry":
        respond(mid, typ)
    elif typ == "compact":
        summary = msg.get("customInstructions") or "compacted"
        respond(mid, "compact", {"summary": summary, "tokensBefore": 1000, "estimatedTokensAfter": 200})
    elif typ == "set_session_name":
        state["name"] = msg.get("name", "")
        respond(mid, "set_session_name")
    elif typ == "get_fork_messages":
        respond(mid, "get_fork_messages", {"messages": [{"entryId": "e1", "text": "first prompt"}]})
    elif typ == "fork":
        respond(mid, "fork", {"text": "first prompt", "cancelled": False})
    elif typ == "clone":
        respond(mid, "clone", {"cancelled": False})
    elif typ == "export_html":
        respond(mid, "export_html", {"path": msg.get("outputPath", "export.html")})
    elif typ == "get_last_assistant_text":
        respond(mid, "get_last_assistant_text", {"text": "Pi says hi"})
    elif typ == "get_session_stats":
        respond(mid, "get_session_stats", {
            "sessionFile": session_path, "sessionId": "pi-sess",
            "tokens": {"input": 7, "output": 2, "cacheRead": 1, "cacheWrite": 0, "total": 10},
            "cost": 0.01,
            "contextUsage": {"tokens": 10, "contextWindow": 128000, "percent": 0.1},
        })
    elif typ == "abort":
        respond(mid, "abort")
        finish_turn(True)
    else:
        respond(mid, typ if typ else "unknown")
`

func TestCorePiAdapterRPCProtocol(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-pi.py")
	if err := os.WriteFile(script, []byte(fakePiRPC), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOMOS_PI_COMMAND", script)
	t.Setenv("LOOMOS_HOME", dir)

	l, h := newTestLoader(t)
	h.SetStateRoot(dir)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}
	reg, ok := h.AgentAdapterByID("pi")
	if !ok {
		t.Fatalf("pi adapter not registered; available=%+v", h.AgentAdapters())
	}
	if !reg.Desc.Capabilities.Streaming || !reg.Desc.Capabilities.Steering || !reg.Desc.Capabilities.Fork {
		t.Fatalf("capabilities = %+v", reg.Desc.Capabilities)
	}
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()

	session, err := rt.NewSession("Pi test", dir, "pi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), session.ID, "hello", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}

	waitFor(t, 5*time.Second, func() bool {
		v, _ := h.SignalValue("agent.interactions")
		list, _ := v.([]any)
		return len(list) == 1
	}, "pi extension interaction")
	ints, _ := h.SignalValue("agent.interactions")
	req := ints.([]any)[0].(map[string]any)
	if req["request_id"] != "ui-1" || req["title"] != "Allow shell?" {
		t.Fatalf("interaction = %#v", req)
	}
	if _, err := h.ExecCommand(context.Background(), "interaction.reply", []any{"ui-1", "Allow", session.ID}); err != nil {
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
		return strings.Contains(text.String(), "Pi says hi") && strings.Contains(text.String(), "allowed") && status == "idle"
	}, "streamed pi response and settled turn")

	waitFor(t, 5*time.Second, func() bool {
		opts, _ := h.SignalValue("agent.options")
		list, _ := opts.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["id"] == "model" && m["value"] == "test/pi-model" {
				return true
			}
		}
		return false
	}, "pi options sync from get_state/get_available_models")

	rt.Flush()
	timeline, _ := h.SignalValue("agent.timeline")
	var toolItem map[string]any
	var compactExt bool
	var slashSeen bool
	for _, raw := range timeline.([]any) {
		m, _ := raw.(map[string]any)
		if m["kind"] == "tool_call" && m["call_id"] == "call-1" {
			toolItem = m
		}
		if m["kind"] == "ext" && m["ext_type"] == "ext.pi.compact" {
			compactExt = true
		}
	}
	if toolItem == nil || toolItem["name"] != "read" || toolItem["output_preview"] != "file contents" || toolItem["status"] != "done" {
		t.Fatalf("tool block = %#v", toolItem)
	}
	slash, _ := h.SignalValue("agent.slash_commands")
	for _, raw := range slash.([]any) {
		m, _ := raw.(map[string]any)
		if m["trigger"] == "/fix-tests" {
			slashSeen = true
		}
	}
	if !slashSeen {
		t.Fatalf("pi commands not merged into slash commands: %#v", slash)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		metrics, _ := h.SignalValue("agent.metrics")
		mm, _ := metrics.(map[string]any)
		if mm["model"] == "pi-model" && mm["context_max"] != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	metrics, _ := h.SignalValue("agent.metrics")
	mm, _ := metrics.(map[string]any)
	if mm["context_max"] == nil {
		tl, _ := h.SignalValue("agent.timeline")
		t.Fatalf("metrics = %#v timeline=%#v", metrics, tl)
	}

	// Option updates flow through set_option with the real pi command.
	if _, err := h.ExecCommand(context.Background(), "session.set_option", []any{"thinking", "high", session.ID}); err != nil {
		t.Fatalf("session.set_option: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		opts, _ := h.SignalValue("agent.options")
		for _, raw := range opts.([]any) {
			m, _ := raw.(map[string]any)
			if m["id"] == "thinking" && m["value"] == "high" {
				return true
			}
		}
		return false
	}, "thinking level update")

	// Optional control actions surface pi-native capabilities as ext events.
	if _, err := h.ExecCommand(context.Background(), "session.compact", []any{session.ID}); err != nil {
		t.Fatalf("session.compact: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		for _, raw := range tl.([]any) {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && m["ext_type"] == "ext.pi.compact" {
				return true
			}
		}
		return false
	}, "compact ext event")

	rt.Flush()
	recs := rt.ListSessions()
	var stored *pluginapi.SessionRecord
	for i := range recs {
		if recs[i].ID == session.ID {
			stored = &recs[i]
		}
	}
	if stored == nil {
		t.Fatal("session not stored")
	}
	path, _ := stored.BackendRef["session_path"].(string)
	if !strings.Contains(filepath.ToSlash(path), "/sessions/"+session.ID+"/backend/pi.jsonl") {
		data, _ := json.Marshal(stored.BackendRef)
		t.Fatalf("backend_ref session_path = %q (%s)", path, data)
	}
	if stored.AdapterID != "pi" {
		t.Fatalf("adapter_id = %q, want pi", stored.AdapterID)
	}
	_ = compactExt

	if err := l.Unload("adapter-pi"); err != nil {
		t.Fatalf("Unload(adapter-pi) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter still registered after unload")
	}
}

func TestPiSlashCommandsIntegration(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-pi.py")
	if err := os.WriteFile(script, []byte(fakePiRPC), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOMOS_PI_COMMAND", script)
	t.Setenv("LOOMOS_HOME", dir)

	l, h := newTestLoader(t)
	h.SetStateRoot(dir)
	for _, name := range []string{"agent", "adapter-pi"} {
		if _, err := l.LoadDir(filepath.Join(pluginDir(t), name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	session, err := rt.NewSession("Pi slash", dir, "pi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "options.refresh", nil); err != nil {
		t.Fatalf("options.refresh: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		raw, _ := h.SignalValue("agent.slash_commands")
		list, _ := raw.([]any)
		hasModel, hasExt := false, false
		for _, item := range list {
			m, _ := item.(map[string]any)
			switch m["trigger"] {
			case "/model":
				hasModel = true
			case "/fix-tests":
				hasExt = true
			}
		}
		return hasModel && hasExt
	}, "pi slash commands discovery")
	raw, _ := h.SignalValue("agent.slash_commands")
	list, _ := raw.([]any)
	triggers := map[string]bool{}
	for _, item := range list {
		m, _ := item.(map[string]any)
		if tr, _ := m["trigger"].(string); tr != "" {
			triggers[tr] = true
		}
	}
	for _, want := range []string{"/model", "/thinking", "/export", "/copy", "/name", "/session", "/fork", "/clone", "/new", "/compact", "/resume", "/fix-tests"} {
		if !triggers[want] {
			t.Fatalf("slash commands missing %s: %#v", want, triggers)
		}
	}
	for _, hidden := range []string{"/settings", "/tree", "/scoped-models", "/import", "/share", "/bug", "/changelog", "/hotkeys", "/trust", "/login", "/logout", "/reload", "/quit"} {
		if triggers[hidden] {
			t.Fatalf("unsupported pi builtin %s should not be shown: %#v", hidden, triggers)
		}
	}

	runSlash := func(text string) {
		t.Helper()
		if err := h.SetSignalValue("agent.draft", text); err != nil {
			t.Fatalf("set draft %q: %v", text, err)
		}
		if _, err := h.ExecCommand(context.Background(), "agent.send", nil); err != nil {
			t.Fatalf("agent.send %q: %v", text, err)
		}
	}
	optionValue := func(id string) string {
		raw, _ := h.SignalValue("agent.options")
		list, _ := raw.([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			if m["id"] == id {
				v, _ := m["value"].(string)
				return v
			}
		}
		return ""
	}

	waitFor(t, 5*time.Second, func() bool {
		raw, _ := h.SignalValue("agent.options")
		list, _ := raw.([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			if m["id"] == "model" {
				choices, _ := m["choices"].([]any)
				for _, c := range choices {
					if c == "test/other" {
						return true
					}
				}
			}
		}
		return false
	}, "pi available models loaded")

	runSlash("/model test/other")
	waitFor(t, 5*time.Second, func() bool { return optionValue("model") == "test/other" }, "/model direct select")

	runSlash("/thinking high")
	waitFor(t, 5*time.Second, func() bool { return optionValue("thinking") == "high" }, "/thinking direct select")

	runSlash("/name Custom Name")
	waitFor(t, 5*time.Second, func() bool {
		for _, rec := range rt.ListSessions() {
			if rec.ID == session.ID && rec.Title == "Custom Name" {
				return true
			}
		}
		return false
	}, "/name rename active session")

	runSlash("/compact focus on tests")
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && m["ext_type"] == "ext.pi.compact" && strings.Contains(fmt.Sprint(m["ext_detail"]), "focus on tests") {
				return true
			}
		}
		return false
	}, "/compact custom instructions")

	// /copy copies the last assistant message.
	if _, err := rt.SendPrompt(context.Background(), session.ID, "hello", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		v, _ := h.SignalValue("agent.interactions")
		list, _ := v.([]any)
		return len(list) == 1
	}, "pi interaction")
	if _, err := h.ExecCommand(context.Background(), "interaction.reply", []any{"ui-1", "Allow", session.ID}); err != nil {
		t.Fatalf("interaction.reply: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		status, _ := h.SignalValue("agent.active.status")
		return status == "idle"
	}, "pi turn settled")
	clipboard := ""
	h.SetClipboardWriter(func(text string) error {
		clipboard = text
		return nil
	})
	runSlash("/copy")
	waitFor(t, 5*time.Second, func() bool {
		return strings.Contains(clipboard, "allowed") || strings.Contains(clipboard, "Pi says hi")
	}, "/copy clipboard")
	if clipboard == "" {
		t.Fatal("clipboard empty after /copy")
	}

	runSlash("/clear")
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		return len(list) == 0
	}, "/clear transcript")

	runSlash("/session")
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && m["ext_type"] == "ext.pi.command" && fmt.Sprint(m["ext_title"]) == "Session Info" {
				return strings.Contains(fmt.Sprint(m["ext_detail"]), "ID: "+session.ID)
			}
		}
		return false
	}, "/session info output")

	htmlPath := filepath.Join(dir, "export.html")
	runSlash("/export \"" + htmlPath + "\"")
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && m["ext_type"] == "ext.pi.export_html" && fmt.Sprint(m["ext_detail"]) == htmlPath {
				return true
			}
		}
		return false
	}, "/export html")
	// Selecting the slash entry and pressing Enter should execute /export.
	if err := h.SetSignalValue("agent.draft", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "agent.slash_insert", []any{"/export"}); err != nil {
		t.Fatalf("slash_insert /export: %v", err)
	}
	if _, err := h.ExecCommand(context.Background(), "agent.send", nil); err != nil {
		t.Fatalf("agent.send selected /export: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && m["ext_type"] == "ext.pi.export_html" && fmt.Sprint(m["ext_detail"]) == filepath.Join(dir, "export.html") {
				return true
			}
		}
		return false
	}, "selected /export via chip")

	jsonlPath := filepath.Join(dir, "export.jsonl")
	runSlash("/export " + jsonlPath)
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(jsonlPath)
		return err == nil
	}, "/export jsonl")

	runSlash("/fork")
	waitFor(t, 5*time.Second, func() bool {
		open, _ := h.SignalValue("agent.command_menu_open")
		kind, _ := h.SignalValue("agent.command_menu_kind")
		items, _ := h.SignalValue("agent.command_menu_items")
		list, _ := items.([]any)
		return open == true && kind == "fork" && len(list) == 1
	}, "/fork menu")
	if _, err := h.ExecCommand(context.Background(), "agent.command_menu_select", []any{"fork", "e1", "e1"}); err != nil {
		t.Fatalf("fork select: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && m["ext_type"] == "ext.pi.fork" {
				return true
			}
		}
		return false
	}, "/fork rpc")

	runSlash("/clone")
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && m["ext_type"] == "ext.pi.clone" {
				return true
			}
		}
		return false
	}, "/clone rpc")

	// Extension commands still flow to pi prompt with arguments.
	runSlash("/fix-tests extra")
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "text" && strings.Contains(fmt.Sprint(m["text"]), "extension handled: /fix-tests extra") {
				return true
			}
		}
		return false
	}, "pi extension command prompt")
	waitFor(t, 5*time.Second, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "text" {
				text := fmt.Sprint(m["text"])
				if strings.Contains(text, "Pi says hi") || strings.Contains(text, "allowed") {
					return false
				}
			}
		}
		return true
	}, "cleared history did not return after new message")

	// /resume lists sessions and switches to the selected one.
	recB, err := rt.NewSession("Second", dir, "pi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SwitchSession(session.ID); err != nil {
		t.Fatal(err)
	}
	runSlash("/resume")
	waitFor(t, 5*time.Second, func() bool {
		open, _ := h.SignalValue("agent.command_menu_open")
		kind, _ := h.SignalValue("agent.command_menu_kind")
		items, _ := h.SignalValue("agent.command_menu_items")
		list, _ := items.([]any)
		return open == true && kind == "resume" && len(list) >= 2
	}, "/resume menu")
	if _, err := h.ExecCommand(context.Background(), "agent.command_menu_select", []any{"resume", recB.ID, ""}); err != nil {
		t.Fatalf("resume select: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool { return rt.ActiveSessionID() == recB.ID }, "/resume switch")
}

func TestPiAdapterHiddenWhenPiMissing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("PI_MANAGED_INSTALL_ROOT", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("LOOMOS_PI_COMMAND", "")
	l, h := newTestLoader(t)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter registered although pi is not installed")
	}
	assertSignal(t, h, "pi.install.active", true)
	assertSignal(t, h, "pi.install.busy", false)
	assertSignal(t, h, "pi.install.can_install", true)
	if msg, _ := h.SignalValue("pi.install.message"); !strings.Contains(msgString(msg), "not installed") {
		t.Fatalf("install message = %#v", msg)
	}
	if _, err := h.ExecCommand(context.Background(), "pi.install", nil); err != nil {
		t.Fatalf("pi.install: %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter registered without prerequisites")
	}
	if msg, _ := h.SignalValue("pi.install.message"); !strings.Contains(msgString(msg), "Cannot install") {
		t.Fatalf("install message without prerequisites = %#v", msg)
	}
	// A failed prerequisite check must leave a safe retry state.
	assertSignal(t, h, "pi.install.active", true)
	assertSignal(t, h, "pi.install.busy", false)
	assertSignal(t, h, "pi.install.can_install", true)
}

func TestPiAdapterConfiguredCommandMissingIsAuthoritative(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("LOOMOS_PI_COMMAND", filepath.Join(dir, "missing-pi"))
	l, h := newTestLoader(t)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter registered although configured command is missing")
	}
	assertSignal(t, h, "pi.install.active", true)
	assertSignal(t, h, "pi.install.can_install", false)
	if _, err := h.ExecCommand(context.Background(), "pi.install", nil); err != nil {
		t.Fatalf("pi.install: %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter registered despite missing override")
	}
}

func TestPiAdapterInstallOnDemand(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	countFile := filepath.Join(dir, "curl-count")
	fakeCurl := fmt.Sprintf(`#!/bin/sh
printf 'run\n' >> '%s'
out=""
prev=""
for a in "$@"; do
  if [ "$prev" = "-o" ]; then out="$a"; fi
  prev="$a"
done
cat > "$out" <<'INSTALLER'
#!/bin/sh
printf 'Installing fake pi\n'
mkdir -p "$HOME/.pi/agent/bin"
printf '#!/bin/sh\necho fake\n' > "$HOME/.pi/agent/bin/pi"
chmod +x "$HOME/.pi/agent/bin/pi"
INSTALLER
`, countFile)
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte(fakeCurl), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"node", "npm"} {
		if err := os.WriteFile(filepath.Join(fakeBin, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", fakeBin+":/usr/bin:/bin")
	t.Setenv("PI_MANAGED_INSTALL_ROOT", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("LOOMOS_PI_COMMAND", "")
	t.Setenv("LOOMOS_HOME", dir)
	l, h := newTestLoader(t)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter registered before install")
	}
	assertSignal(t, h, "pi.install.active", true)
	assertSignal(t, h, "pi.install.can_install", true)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()

	// Double-clicking install must single-flight the installer process.
	if _, err := h.ExecCommand(context.Background(), "pi.install", nil); err != nil {
		t.Fatalf("pi.install: %v", err)
	}
	if _, err := h.ExecCommand(context.Background(), "pi.install", nil); err != nil {
		t.Fatalf("second pi.install: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		_, ok := h.AgentAdapterByID("pi")
		return ok
	}, "pi adapter registration after install")
	assertSignal(t, h, "pi.install.active", false)
	assertSignal(t, h, "pi.install.busy", false)
	// The running app must expose the newly installed adapter without a restart,
	// even though ~/.pi/agent/bin is not on the inherited PATH.
	waitFor(t, 5*time.Second, func() bool {
		v, _ := h.SignalValue("agent.adapters")
		list, _ := v.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["id"] == "pi" {
				return true
			}
		}
		return false
	}, "agent.adapters refreshed after install")
	data, err := os.ReadFile(countFile)
	if err != nil {
		t.Fatalf("read installer count: %v", err)
	}
	if got := strings.Count(string(data), "run"); got != 1 {
		t.Fatalf("installer ran %d times, want 1", got)
	}
	if err := l.Unload("adapter-pi"); err != nil {
		t.Fatalf("Unload(adapter-pi) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter still registered after unload")
	}
}

func assertSignal(t *testing.T, h interface {
	SignalValue(string) (any, bool)
}, name string, want any) {
	t.Helper()
	got, ok := h.SignalValue(name)
	if !ok {
		t.Fatalf("signal %s is not registered", name)
	}
	if got != want {
		t.Fatalf("signal %s = %#v, want %#v", name, got, want)
	}
}

func msgString(v any) string {
	s, _ := v.(string)
	return s
}

func TestPiAdapterUnloadCancelsInstall(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "curl-pid")
	fakeCurl := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$$\" > '%s'\nsleep 30\n", pidFile)
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte(fakeCurl), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"node", "npm"} {
		if err := os.WriteFile(filepath.Join(fakeBin, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", fakeBin+":/usr/bin:/bin")
	t.Setenv("PI_MANAGED_INSTALL_ROOT", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("LOOMOS_PI_COMMAND", "")
	l, h := newTestLoader(t)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}
	if _, err := h.ExecCommand(context.Background(), "pi.install", nil); err != nil {
		t.Fatalf("pi.install: %v", err)
	}
	waitFor(t, 3*time.Second, func() bool {
		_, err := os.Stat(pidFile)
		return err == nil
	}, "fake installer start")
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse installer pid %q: %v", data, err)
	}
	if err := l.Unload("adapter-pi"); err != nil {
		t.Fatalf("Unload(adapter-pi) = %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := syscall.Kill(pid, 0); err == nil {
		t.Fatalf("installer pid %d still alive after plugin unload", pid)
	}
	if _, ok := h.AgentAdapterByID("pi"); ok {
		t.Fatal("pi adapter registered after unload cancelled install")
	}
	if _, ok := h.SignalValue("pi.install.active"); ok {
		t.Fatal("pi install signals left behind after unload")
	}
}

func TestPiAdapterFindsManagedInstallMarker(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	installRoot := filepath.Join(home, ".pi", "agent", "install")
	if err := os.MkdirAll(installRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := filepath.Join(dir, "custom-bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	piPath := filepath.Join(binDir, "pi")
	if err := os.WriteFile(piPath, []byte("#!/bin/sh\necho fake\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf(`{"kind":"pi-managed-install","schemaVersion":1,"layout":"releases-v1","entrypoint":{"type":"script","path":%q}}`, piPath)
	if err := os.WriteFile(filepath.Join(installRoot, "managed-install.json"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", dir)
	t.Setenv("PI_MANAGED_INSTALL_ROOT", "")
	t.Setenv("PI_CODING_AGENT_DIR", "")
	t.Setenv("LOOMOS_PI_COMMAND", "")
	l, h := newTestLoader(t)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}
	if _, ok := h.AgentAdapterByID("pi"); !ok {
		t.Fatal("pi adapter not registered from managed-install marker")
	}
	assertSignal(t, h, "pi.install.active", false)
}

type stubSwitchAdapter struct{}

func (stubSwitchAdapter) Probe(context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true}, nil
}
func (stubSwitchAdapter) OpenSession(_ context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	return pluginapi.AgentOpenResult{
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: "stub/m1", Choices: []string{"stub/m1"}, ChoiceLabels: []string{"m1"}, Category: "model"},
		},
	}, nil
}
func (stubSwitchAdapter) SendPrompt(context.Context, pluginapi.AgentPromptRequest) error { return nil }
func (stubSwitchAdapter) Cancel(context.Context, string, string) error                   { return nil }
func (stubSwitchAdapter) ReplyInteraction(context.Context, pluginapi.AgentInteractionReply) error {
	return nil
}
func (stubSwitchAdapter) SetOption(context.Context, string, string, string) error { return nil }
func (stubSwitchAdapter) CloseSession(context.Context, string) error              { return nil }

func TestPiAdapterSwitchAwayDoesNotEmitExitError(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-pi.py")
	if err := os.WriteFile(script, []byte(fakePiRPC), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOMOS_PI_COMMAND", script)
	t.Setenv("LOOMOS_HOME", dir)

	l, h := newTestLoader(t)
	h.SetStateRoot(dir)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}
	scope := h.Scope(l.root, "test.stub")
	scope.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          "loomos/model-provider",
		DisplayName: "Model Provider",
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: "stub/m1", Choices: []string{"stub/m1"}, ChoiceLabels: []string{"m1"}, Category: "model"},
		},
	}, stubSwitchAdapter{})

	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()

	session, err := rt.NewSession("Switch test", dir, "pi")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "options.refresh", nil); err != nil {
		t.Fatalf("options.refresh: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		opts, _ := h.SignalValue("agent.options")
		for _, raw := range opts.([]any) {
			m, _ := raw.(map[string]any)
			if m["id"] == "model" && m["value"] == "test/pi-model" {
				return true
			}
		}
		return false
	}, "initial pi model sync")

	if err := rt.SetOptionForAdapter(context.Background(), session.ID, "loomos/model-provider", "model", "stub/m1"); err != nil {
		t.Fatalf("SetOptionForAdapter: %v", err)
	}
	// Give any async subprocess exit notification time to arrive.
	time.Sleep(300 * time.Millisecond)
	rt.Flush()

	tl, _ := h.SignalValue("agent.timeline")
	if strings.Contains(fmt.Sprint(tl), "pi process exited") {
		t.Fatalf("spurious pi exit error emitted on adapter switch: %#v", tl)
	}
	status, _ := h.SignalValue("agent.active.status")
	if status != "idle" {
		t.Fatalf("session status after adapter switch = %#v, want idle", status)
	}
}

type memSecrets struct {
	data map[string][]byte
}

func (s *memSecrets) Get(key string) ([]byte, bool, error) {
	v, ok := s.data[key]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), v...), true, nil
}
func (s *memSecrets) Set(key string, value []byte) error {
	if s.data == nil {
		s.data = map[string][]byte{}
	}
	s.data[key] = append([]byte(nil), value...)
	return nil
}
func (s *memSecrets) Delete(key string) error {
	delete(s.data, key)
	return nil
}

func TestPiAdapterCommonSettingsLoadPersistAndApply(t *testing.T) {
	dir := t.TempDir()
	agentDir := filepath.Join(dir, "pi-agent")
	if err := os.MkdirAll(agentDir, 0o755); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(agentDir, "settings.json")
	initial := `{
  "theme": "gruvbox",
  "steeringMode": "all",
  "followUpMode": "one-at-a-time",
  "compaction": {"enabled": false, "reserveTokens": 12345},
  "retry": {"enabled": true, "maxRetries": 5},
  "unknown": {"keep": true}
}`
	if err := os.WriteFile(settingsPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "fake-pi.py")
	if err := os.WriteFile(script, []byte(fakePiRPC), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("LOOMOS_PI_COMMAND", script)
	t.Setenv("LOOMOS_HOME", dir)

	l, h := newTestLoader(t)
	h.SetStateRoot(dir)
	if _, err := l.LoadDir(filepath.Join(pluginDir(t), "adapter-pi")); err != nil {
		t.Fatalf("LoadDir(adapter-pi) = %v", err)
	}

	raw, err := h.ExecCommand(context.Background(), "pi.settings.get", nil)
	if err != nil {
		t.Fatalf("pi.settings.get = %v", err)
	}
	values, ok := raw.(map[string]any)
	if !ok {
		t.Fatalf("pi.settings.get = %#v", raw)
	}
	if values["steering_mode"] != "all" || values["follow_up_mode"] != "one-at-a-time" ||
		values["auto_compaction"] != "false" || values["auto_retry"] != "true" {
		t.Fatalf("loaded settings = %#v", values)
	}
	if values["settings_path"] != settingsPath {
		t.Fatalf("settings_path = %#v, want %s", values["settings_path"], settingsPath)
	}

	rowsRaw, _ := h.SignalValue("pi.settings.rows")
	rowsText := fmt.Sprint(rowsRaw)
	for _, want := range []string{"Steering mode", "Follow-up mode", "Auto compact", "Auto retry", "One at a time", "All", "Enabled", "Disabled"} {
		if !strings.Contains(rowsText, want) {
			t.Fatalf("pi.settings.rows missing %q: %s", want, rowsText)
		}
	}
	schemaRaw, err := h.ExecCommand(context.Background(), "pi.settings.schema", nil)
	if err != nil {
		t.Fatalf("pi.settings.schema = %v", err)
	}
	if schema, _ := schemaRaw.([]any); len(schema) != 4 {
		t.Fatalf("pi.settings.schema = %#v", schemaRaw)
	}

	changed := make(chan any, 4)
	h.OnListener("pi.settings.changed", func(payload any) {
		select {
		case changed <- payload:
		default:
		}
	})

	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	if _, err := rt.NewSession("Pi settings test", dir, "pi"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "options.refresh", nil); err != nil {
		t.Fatalf("options.refresh = %v", err)
	}
	optionValue := func(id string) string {
		raw, _ := h.SignalValue("agent.options")
		list, _ := raw.([]any)
		for _, item := range list {
			row, _ := item.(map[string]any)
			if row["id"] == id {
				value, _ := row["value"].(string)
				return value
			}
		}
		return ""
	}
	waitFor(t, 3*time.Second, func() bool {
		return optionValue("steering_mode") == "all" && optionValue("auto_compaction") == "false"
	}, "initial Pi settings reflected in session options")

	if _, err := h.ExecCommand(context.Background(), "pi.settings.set", []any{"follow_up_mode", "all"}); err != nil {
		t.Fatalf("pi.settings.set follow_up_mode = %v", err)
	}
	if _, err := h.ExecCommand(context.Background(), "pi.settings.set", []any{map[string]any{"key": "auto_compaction", "value": true}}); err != nil {
		t.Fatalf("pi.settings.set auto_compaction = %v", err)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-changed:
		case <-time.After(2 * time.Second):
			t.Fatalf("pi.settings.changed event %d not emitted", i+1)
		}
	}
	waitFor(t, 3*time.Second, func() bool {
		return optionValue("follow_up_mode") == "all" && optionValue("auto_compaction") == "true"
	}, "Pi settings applied to running session")

	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	if root["steeringMode"] != "all" || root["followUpMode"] != "all" || root["theme"] != "gruvbox" {
		t.Fatalf("persisted settings = %#v", root)
	}
	compaction, _ := root["compaction"].(map[string]any)
	if compaction["enabled"] != true || compaction["reserveTokens"] != float64(12345) {
		t.Fatalf("persisted compaction = %#v", root["compaction"])
	}
	retry, _ := root["retry"].(map[string]any)
	if retry["enabled"] != true || retry["maxRetries"] != float64(5) {
		t.Fatalf("persisted retry = %#v", root["retry"])
	}
	if unknown, _ := root["unknown"].(map[string]any); unknown["keep"] != true {
		t.Fatalf("unknown setting was not preserved: %#v", root["unknown"])
	}

	if _, err := h.ExecCommand(context.Background(), "pi.settings.set", []any{"steering_mode", "bogus"}); err == nil {
		t.Fatal("invalid steering_mode value was accepted")
	}
	select {
	case <-changed:
		t.Fatal("pi.settings.changed emitted for failed write")
	case <-time.After(50 * time.Millisecond):
	}
	rowsAfter, _ := h.SignalValue("pi.settings.rows")
	if !strings.Contains(fmt.Sprint(rowsAfter), "follow_up_mode") || !strings.Contains(fmt.Sprint(rowsAfter), "auto_compaction") {
		t.Fatalf("pi.settings.rows after update = %#v", rowsAfter)
	}
}

func TestPiAdapterReceivesSettingsEnvAndRefreshesOnChange(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "pi-launches.jsonl")
	script := filepath.Join(dir, "env-pi.py")
	fake := fmt.Sprintf(`#!/usr/bin/env python3
import sys, json, os

rec = {
    "args": sys.argv[1:],
    "MINIMAX_CN_API_KEY": os.environ.get("MINIMAX_CN_API_KEY", ""),
    "CUSTOM_KEYS": {k: v for k, v in os.environ.items() if k.startswith("LOOMOS_PROVIDER_KEY_")},
}
with open(%q, "a") as f:
    f.write(json.dumps(rec) + "\n")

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
    mid = msg.get("id")
    typ = msg.get("type")
    if typ == "get_state":
        send({"id": mid, "type": "response", "command": "get_state", "success": True, "data": {
            "model": {"id": "MiniMax-M4", "provider": "minimax-cn", "name": "MiniMax-M4"},
            "thinkingLevel": "medium",
            "isStreaming": False,
        }})
    elif typ == "get_available_models":
        send({"id": mid, "type": "response", "command": "get_available_models", "success": True, "data": {"models": [
            {"id": "MiniMax-M4", "provider": "minimax-cn", "name": "MiniMax-M4"}
        ]}})
    elif typ == "get_available_thinking_levels":
        send({"id": mid, "type": "response", "command": "get_available_thinking_levels", "success": True, "data": {
            "levels": ["low", "medium", "high", "xhigh", "max"]
        }})
    else:
        send({"id": mid, "type": "response", "command": typ or "unknown", "success": True, "data": {}})
`, logFile)
	if err := os.WriteFile(script, []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOMOS_PI_COMMAND", script)
	t.Setenv("LOOMOS_HOME", dir)

	l, h := newTestLoader(t)
	h.SetStateRoot(dir)
	h.SetSecretBackend(&memSecrets{})
	for _, name := range []string{"settings", "adapter-pi"} {
		if _, err := l.LoadDir(filepath.Join(pluginDir(t), name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	// Configure MiniMax CN (built-in host) and a custom endpoint in Settings.
	addProvider := func(name, protocol, baseURL, model, key string) {
		if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.ExecCommand(context.Background(), "settings.form.protocol.set", []any{protocol}); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"settings.form.name":     name,
			"settings.form.base_url": baseURL,
			"settings.form.model":    model,
			"settings.form.key":      key,
		} {
			if err := h.SetSignalValue(k, v); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
			t.Fatal(err)
		}
	}
	addProvider("MiniMax CN", "anthropic", "https://api.minimaxi.com/anthropic", "MiniMax-M4", "mm-key-initial")
	addProvider("Local Proxy", "openai", "http://127.0.0.1:9999/v1", "proxy-model", "proxy-secret-xyz")

	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	if _, err := rt.NewSession("Pi env test", dir, "pi"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "options.refresh", nil); err != nil {
		t.Fatal(err)
	}

	readLaunches := func() []map[string]any {
		data, err := os.ReadFile(logFile)
		if err != nil {
			return nil
		}
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var m map[string]any
			if json.Unmarshal([]byte(line), &m) == nil {
				out = append(out, m)
			}
		}
		return out
	}

	waitFor(t, 5*time.Second, func() bool {
		return len(readLaunches()) >= 1
	}, "initial pi launch")

	launches := readLaunches()
	first := launches[0]
	if first["MINIMAX_CN_API_KEY"] != "mm-key-initial" {
		t.Fatalf("first launch MINIMAX_CN_API_KEY = %#v", first)
	}
	customKeys, _ := first["CUSTOM_KEYS"].(map[string]any)
	foundProxySecret := false
	for _, v := range customKeys {
		if v == "proxy-secret-xyz" {
			foundProxySecret = true
		}
	}
	if !foundProxySecret {
		t.Fatalf("first launch missing custom provider key: %#v", first)
	}
	argsStr := fmt.Sprint(first["args"])
	if !strings.Contains(argsStr, "settings-providers.mjs") {
		t.Fatalf("first launch missing -e settings-providers.mjs: %s", argsStr)
	}

	// Verify the generated extension file contains ONLY "$ENV_VAR", never raw secrets.
	extPath := filepath.Join(dir, "state", "loomos", "adapter-pi", "settings-providers.mjs")
	extData, err := os.ReadFile(extPath)
	if err != nil {
		t.Fatalf("read extension file: %v", err)
	}
	extStr := string(extData)
	if !strings.Contains(extStr, "$LOOMOS_PROVIDER_KEY_") {
		t.Fatalf("extension missing $LOOMOS_PROVIDER_KEY_ reference: %s", extStr)
	}
	if strings.Contains(extStr, "proxy-secret-xyz") || strings.Contains(extStr, "mm-key-initial") {
		t.Fatalf("extension leaked raw secret: %s", extStr)
	}

	// Update a provider in Settings while pi is idle -> should respawn cleanly with new env and zero error events.
	addProvider("MiniMax CN Updated", "anthropic", "https://api.minimax.cn/anthropic", "MiniMax-M4", "mm-key-updated")
	// Activate the updated MiniMax CN provider so its key wins MINIMAX_CN_API_KEY.
	listRaw, _ := h.ExecCommand(context.Background(), "settings.providers.list", nil)
	for _, item := range listRaw.([]any) {
		row, _ := item.(map[string]any)
		if row["name"] == "MiniMax CN Updated" {
			_, _ = h.ExecCommand(context.Background(), "settings.provider.activate", []any{row["id"]})
			break
		}
	}

	waitFor(t, 5*time.Second, func() bool {
		for _, rec := range readLaunches() {
			if rec["MINIMAX_CN_API_KEY"] == "mm-key-updated" {
				return true
			}
		}
		return false
	}, "pi respawn with updated MINIMAX_CN_API_KEY")

	// Give any stray exit event time to arrive.
	time.Sleep(200 * time.Millisecond)
	rt.Flush()
	tl, _ := h.SignalValue("agent.timeline")
	if strings.Contains(fmt.Sprint(tl), "pi process exited") {
		t.Fatalf("spurious pi exit error after settings refresh: %#v", tl)
	}
}
