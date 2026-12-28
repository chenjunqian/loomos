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
	"loomos/internal/pluginmgr"
	"loomos/internal/sessionstore"
)

const fakePi = `#!/usr/bin/env python3
import sys, json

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
    typ = msg.get("type")
    turn = msg.get("turnId", "t")
    if typ == "prompt":
        send({"type": "text_delta", "turnId": turn, "delta": "Pi says "})
        send({"type": "text_delta", "turnId": turn, "delta": "hi"})
        send({"type": "tool_execution_start", "turnId": turn, "callId": "pi-tool-1", "name": "read", "category": "read", "args": {"path": "a.go"}})
        send({"type": "tool_execution_end", "turnId": turn, "callId": "pi-tool-1", "output": "file contents"})
        send({"type": "usage", "turnId": turn, "model": "pi-model", "inputTokens": 7, "outputTokens": 2})
        send({"type": "agent_end", "turnId": turn})
    elif typ == "abort":
        send({"type": "agent_end", "turnId": turn})
`

func TestThirdPartyPiAdapterInstallAndLoad(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-pi.py")
	if err := os.WriteFile(script, []byte(fakePi), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOOMOS_PI_COMMAND", script)
	t.Setenv("LOOMOS_HOME", dir)

	mgr := pluginmgr.New(dir)
	src, err := filepath.Abs(filepath.Join("..", "..", "..", "examples", "loomos-adapter-pi"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := mgr.InstallLocal(src)
	if err != nil {
		t.Fatalf("InstallLocal: %v", err)
	}
	if rec.ID != "local/loomos-adapter-pi" {
		t.Fatalf("installed id = %s", rec.ID)
	}
	l, h := newTestLoader(t)
	h.SetStateRoot(dir)
	loaded, err := l.LoadUserPluginsDir(mgr.PluginsDir)
	if err != nil {
		t.Fatalf("LoadUserPluginsDir: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Name != "local/loomos-adapter-pi" {
		t.Fatalf("loaded = %+v", loaded)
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
		return strings.Contains(text.String(), "Pi says hi") && status == "idle"
	}, "Pi adapter response")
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
}
