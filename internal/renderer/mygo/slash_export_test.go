package renderer_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"loomos/internal/agentrt"
	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/sessionstore"
)

const fakePiExportScript = `#!/usr/bin/env python3
import sys, json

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
        respond(mid, "get_state", {"model": {"id": "m", "provider": "p", "name": "M"}, "thinkingLevel": "medium", "sessionFileName": "", "sessionFile": "", "sessionId": "s", "sessionName": "S"})
    elif typ == "get_available_models":
        respond(mid, "get_available_models", {"models": [{"id": "m", "provider": "p", "name": "M"}]})
    elif typ == "get_available_thinking_levels":
        respond(mid, "get_available_thinking_levels", {"levels": ["off", "low", "medium", "high"]})
    elif typ == "get_commands":
        respond(mid, "get_commands", {"commands": []})
    elif typ == "export_html":
        respond(mid, "export_html", {"path": msg.get("outputPath") or "/tmp/loomos-export.html"})
    else:
        respond(mid, typ or "unknown")
`

func TestSelectedExportSlashRunsFromUI(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-pi.py")
	if err := os.WriteFile(script, []byte(fakePiExportScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOMOS_PI_COMMAND", script)
	t.Setenv("LOOMOS_HOME", dir)

	h, _ := setup(t, "shell", "agent", "adapter-pi")
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	if _, err := rt.NewSession("Export test", dir, "pi"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(nil, "options.refresh", nil); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		raw, _ := h.SignalValue("agent.slash_commands")
		list, _ := raw.([]any)
		for _, item := range list {
			if m, _ := item.(map[string]any); m["trigger"] == "/export" {
				goto found
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("export command missing")
found:
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1100, 720)
	tt.Frame()
	if err := tt.Click("Agent input"); err != nil {
		t.Fatal(err)
	}
	tt.Type("/")
	waitFor(t, tt, func() bool { return tt.HasText("/export") && tt.HasText("Slash commands") })
	if err := tt.Click("/export"); err != nil {
		t.Fatalf("click export: %v", err)
	}
	waitFor(t, tt, func() bool {
		cmd, _ := h.SignalValue("agent.selected_command")
		return cmd == "/export" && tt.HasText("/export") && !tt.HasText("Slash commands")
	})
	tt.Key(0, ui.KeyEnter)
	waitFor(t, tt, func() bool {
		tl, _ := h.SignalValue("agent.timeline")
		list, _ := tl.([]any)
		for _, raw := range list {
			m, _ := raw.(map[string]any)
			if m["kind"] == "ext" && fmt.Sprint(m["ext_type"]) == "ext.pi.export_html" {
				return true
			}
		}
		return false
	})
	tt.Frame()
	if !tt.HasText("Exported HTML") || !tt.HasText("/tmp/loomos-export.html") {
		t.Fatalf("export result not visible inline; texts=%q", tt.Texts())
	}
}
