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
state = {"running": False, "thinking": "medium", "model": {"id": "pi-model", "provider": "test", "name": "Pi Model"}}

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
            "sessionName": "Pi session",
            "autoCompactionEnabled": True,
        })
    elif typ == "get_available_models":
        respond(mid, "get_available_models", {"models": [state["model"]]})
    elif typ == "get_available_thinking_levels":
        respond(mid, "get_available_thinking_levels", {"levels": ["off", "low", "medium", "high"]})
    elif typ == "get_commands":
        respond(mid, "get_commands", {"commands": [
            {"name": "fix-tests", "description": "Fix failing tests", "source": "prompt"},
        ]})
    elif typ == "prompt":
        state["running"] = True
        respond(mid, "prompt", {"disposition": "started"})
        send({"type": "agent_start"})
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
        respond(mid, "compact", {"summary": "compacted", "tokensBefore": 1000, "estimatedTokensAfter": 200})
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
