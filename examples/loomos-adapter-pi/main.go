package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"loomos/internal/pluginapi"
)

// Init registers the native Pi Coding Agent adapter speaking pi --mode rpc
// directly over a host-managed subprocess (no ACP bridge process).
func Init(api pluginapi.HostAPI) error {
	adapter := &piAdapter{
		api:      api,
		sessions: map[string]*piSession{},
	}
	api.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          "pi",
		DisplayName: "Pi Coding Agent",
		Description: "Native Pi Coding Agent adapter using pi --mode rpc.",
		Capabilities: pluginapi.AgentCapabilities{
			Streaming:    true,
			Resume:       true,
			Cancel:       true,
			Options:      true,
			Interactions: true,
			Steering:     true,
			Fork:         true,
		},
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: "default", Category: "model"},
			{ID: "thinking", Label: "Thinking", Value: "default", Choices: []string{"off", "low", "high"}, Category: "thinking"},
		},
	}, adapter)
	return nil
}

type piSession struct {
	id      string
	path    string
	cwd     string
	sink    pluginapi.AgentStreamSink
	proc    pluginapi.ManagedProcess
	turnID  string
	options map[string]string
}

type piAdapter struct {
	api      pluginapi.HostAPI
	mu       sync.Mutex
	sessions map[string]*piSession
}

func (a *piAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	command := piCommand()
	path := lookPath(command)
	if path == "" {
		return pluginapi.AgentProbeResult{Available: false, Detail: command + " not found in PATH"}, nil
	}
	return pluginapi.AgentProbeResult{Available: true, Detail: path}, nil
}

func (a *piAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if existing := a.sessions[req.SessionID]; existing != nil {
		// A warm process already owns this session; reuse it.
		existing.sink = req.Sink
		if path, _ := req.BackendRef["session_path"].(string); path != "" {
			existing.path = path
		}
		return pluginapi.AgentOpenResult{
			BackendRef: map[string]any{"session_path": existing.path},
			Options:    descriptorOptions(),
		}, nil
	}
	sessionPath := ""
	if req.BackendRef != nil {
		sessionPath, _ = req.BackendRef["session_path"].(string)
	}
	if strings.TrimSpace(sessionPath) == "" {
		sessionPath = defaultSessionPath(req.SessionID)
	}
	if dir := parentDir(sessionPath); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	args := []string{"--mode", "rpc"}
	if sessionPath != "" {
		args = append(args, "--session", sessionPath)
	}
	sess := &piSession{
		id:      req.SessionID,
		path:    sessionPath,
		cwd:     req.CWD,
		sink:    req.Sink,
		options: copyStringMap(req.Options),
	}
	proc, err := a.api.SpawnProcess(pluginapi.ProcessSpec{
		Command:         piCommand(),
		Args:            args,
		CWD:             req.CWD,
		FlushIntervalMS: 20,
		MaxBatchLines:   64,
		MaxBatchBytes:   32768,
		MaxLineBytes:    4 * 1024 * 1024,
		OnLines: func(lines []string) {
			a.handleLines(sess, lines)
		},
		OnStderrLines: func(lines []string) {},
		OnExit: func(code int, err error) {
			a.handleExit(sess, code, err)
		},
	})
	if err != nil {
		return pluginapi.AgentOpenResult{}, err
	}
	sess.proc = proc
	a.sessions[req.SessionID] = sess
	return pluginapi.AgentOpenResult{
		BackendRef: map[string]any{"session_path": sessionPath},
		Options:    descriptorOptions(),
	}, nil
}

func (a *piAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	a.mu.Lock()
	sess := a.sessions[req.SessionID]
	if sess != nil {
		sess.turnID = req.TurnID
	}
	a.mu.Unlock()
	if sess == nil || sess.proc == nil {
		return fmt.Errorf("pi session %s is not open", req.SessionID)
	}
	msg := map[string]any{
		"type":    "prompt",
		"message": req.Text,
		"turnId":  req.TurnID,
	}
	if req.Mode == "steer" {
		msg["mode"] = "steer"
	}
	return writeJSONLine(sess.proc, msg)
}

func (a *piAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	a.mu.Lock()
	sess := a.sessions[sessionID]
	a.mu.Unlock()
	if sess == nil || sess.proc == nil {
		return nil
	}
	return writeJSONLine(sess.proc, map[string]any{"type": "abort", "turnId": turnID})
}

func (a *piAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	a.mu.Lock()
	sess := a.sessions[reply.SessionID]
	a.mu.Unlock()
	if sess == nil || sess.proc == nil {
		return nil
	}
	return writeJSONLine(sess.proc, map[string]any{
		"type":       "interaction_reply",
		"request_id": reply.RequestID,
		"option_id":  reply.OptionID,
		"text":       reply.Text,
		"cancelled":  reply.Cancelled,
	})
}

func (a *piAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	a.mu.Lock()
	sess := a.sessions[sessionID]
	if sess != nil {
		if sess.options == nil {
			sess.options = map[string]string{}
		}
		sess.options[optionID] = value
	}
	a.mu.Unlock()
	if sess == nil || sess.proc == nil {
		return nil
	}
	return writeJSONLine(sess.proc, map[string]any{"type": "set_option", "option_id": optionID, "value": value})
}

func (a *piAdapter) CloseSession(ctx context.Context, sessionID string) error {
	a.mu.Lock()
	sess := a.sessions[sessionID]
	delete(a.sessions, sessionID)
	a.mu.Unlock()
	if sess == nil {
		return nil
	}
	if sess.proc != nil {
		return sess.proc.Close()
	}
	return nil
}

func (a *piAdapter) handleExit(sess *piSession, code int, err error) {
	a.mu.Lock()
	current := a.sessions[sess.id]
	if current == sess {
		sess.proc = nil
	}
	a.mu.Unlock()
	if sess.sink != nil {
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type:      "error",
			SessionID: sess.id,
			TurnID:    sess.turnID,
			Payload:   map[string]any{"message": fmt.Sprintf("pi process exited (%d): %v", code, err), "code": "pi_exit"},
		}})
	}
}

func (a *piAdapter) handleLines(sess *piSession, lines []string) {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		a.handleMessage(sess, msg)
	}
}

func (a *piAdapter) handleMessage(sess *piSession, msg map[string]any) {
	if sess == nil || sess.sink == nil {
		return
	}
	typ := stringField(msg, "type")
	turnID := firstString(msg, "turnId", "turn_id")
	if turnID == "" {
		turnID = sess.turnID
	}
	switch typ {
	case "text_delta", "assistant_delta", "message_update", "text":
		delta := firstString(msg, "delta", "text")
		if delta == "" {
			if inner, ok := msg["assistantMessageEvent"].(map[string]any); ok {
				delta = firstString(inner, "delta", "text")
			}
		}
		if delta != "" {
			sess.sink.EmitTextDelta(sess.id, turnID, turnID+":text", "assistant", delta)
		}
	case "thinking_delta", "thought_delta", "thinking":
		delta := firstString(msg, "delta", "text")
		if delta != "" {
			sess.sink.EmitThoughtDelta(sess.id, turnID, turnID+":thought", delta)
		}
	case "tool_execution_start", "tool_call":
		callID := firstString(msg, "callId", "call_id", "toolCallId", "id")
		if callID == "" {
			callID = fmt.Sprintf("tool-%d", len(sess.id))
		}
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type: "tool_call", SessionID: sess.id, TurnID: turnID, BlockID: callID,
			Payload: map[string]any{
				"call_id":  callID,
				"name":     firstString(msg, "name", "toolName", "title"),
				"category": firstString(msg, "category", "kind"),
				"status":   "running",
				"args":     msg["args"],
			},
		}})
	case "tool_execution_end", "tool_result":
		callID := firstString(msg, "callId", "call_id", "toolCallId", "id")
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type: "tool_call_update", SessionID: sess.id, TurnID: turnID, BlockID: callID,
			Payload: map[string]any{
				"call_id": callID,
				"status":  "done",
				"output":  firstString(msg, "output", "result", "text"),
			},
		}})
	case "interaction", "permission_request":
		requestID := firstString(msg, "requestId", "request_id", "id")
		if requestID == "" {
			requestID = "pi-perm-" + turnID
		}
		payload := map[string]any{
			"request_id": requestID,
			"kind":       firstString(msg, "kind"),
			"title":      firstString(msg, "title", "message"),
			"detail":     firstString(msg, "detail", "description"),
			"options":    msg["options"],
		}
		if payload["kind"] == "" {
			payload["kind"] = "permission"
		}
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type: "interaction", SessionID: sess.id, TurnID: turnID, BlockID: requestID, Payload: payload,
		}})
	case "metrics", "usage":
		payload := map[string]any{}
		for _, key := range []string{"model", "mode", "input_tokens", "output_tokens", "cached_tokens", "latency_ms", "context_used", "context_max", "inputTokens", "outputTokens", "cachedTokens"} {
			if v, ok := msg[key]; ok {
				payload[key] = v
			}
		}
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type: "metrics", SessionID: sess.id, TurnID: turnID, Payload: payload,
		}})
	case "error":
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type: "error", SessionID: sess.id, TurnID: turnID,
			Payload: map[string]any{"message": firstString(msg, "message", "error"), "code": firstString(msg, "code")},
		}})
	case "turn_end", "agent_end", "done":
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type: "turn_done", SessionID: sess.id, TurnID: turnID,
			Payload: map[string]any{"reason": firstString(msg, "reason")},
		}})
		sess.turnID = ""
	case "fork", "fork_tree":
		sess.sink.Emit([]pluginapi.AgentEvent{{
			Type: "ext", SessionID: sess.id, TurnID: turnID,
			Payload: map[string]any{"ext_type": "ext.pi.fork", "payload": msg},
		}})
	case "response":
		if ok, _ := msg["ok"].(bool); !ok {
			if errText := firstString(msg, "error", "message"); errText != "" {
				sess.sink.Emit([]pluginapi.AgentEvent{{
					Type: "error", SessionID: sess.id, TurnID: turnID,
					Payload: map[string]any{"message": errText, "code": "pi_error"},
				}})
			}
		}
	}
}

func writeJSONLine(proc pluginapi.ManagedProcess, msg map[string]any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return proc.WriteLine(string(data))
}

func piCommand() string {
	if cmd := strings.TrimSpace(os.Getenv("LOOMOS_PI_COMMAND")); cmd != "" {
		return cmd
	}
	return "pi"
}

func descriptorOptions() []pluginapi.AgentOption {
	return []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: "default", Category: "model"},
		{ID: "thinking", Label: "Thinking", Value: "default", Choices: []string{"off", "low", "high"}, Category: "thinking"},
	}
}

func defaultSessionPath(sessionID string) string {
	home := strings.TrimSpace(os.Getenv("LOOMOS_HOME"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h + "/.loomos"
		} else {
			home = "/tmp/loomos"
		}
	}
	return strings.TrimRight(home, "/") + "/sessions/" + sessionID + "/backend/pi.jsonl"
}

func parentDir(path string) string {
	idx := strings.LastIndex(path, "/")
	if idx <= 0 {
		return ""
	}
	return path[:idx]
}

func lookPath(command string) string {
	if command == "" {
		return ""
	}
	if strings.Contains(command, "/") {
		if st, err := os.Stat(command); err == nil && !st.IsDir() {
			return command
		}
		return ""
	}
	for _, dir := range strings.Split(os.Getenv("PATH"), string(os.PathListSeparator)) {
		if dir == "" {
			dir = "."
		}
		candidate := strings.TrimRight(dir, "/") + "/" + command
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate
		}
	}
	return ""
}

func stringField(m map[string]any, key string) string {
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func firstString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if s := stringField(m, key); s != "" {
			return s
		}
	}
	return ""
}

func copyStringMap(src map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range src {
		out[k] = v
	}
	return out
}
