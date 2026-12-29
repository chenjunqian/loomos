package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"loomos/internal/pluginapi"
)

// Init registers the native Pi Coding Agent adapter. It speaks pi --mode rpc
// directly over a host-managed JSONL subprocess, so every pi feature exposed
// by the RPC protocol (streaming, steering/follow-up queues, models, thinking
// levels, compaction, retries, session tools, extension UI) can be bridged
// without an intermediate ACP translation layer.
//
// All adapter callbacks are intentionally non-blocking: the host serializes
// plugin callbacks behind one guard lock, so waiting for a process response
// inside a callback would deadlock with the stdout OnLines handler. Commands
// are written immediately and responses are correlated by request id inside
// handleMessage.
func Init(api pluginapi.HostAPI) error {
	// Only expose the adapter when the pi CLI is actually installed; otherwise
	// the agent selector would show an unusable backend.
	if lookPath(piCommand()) == "" {
		return nil
	}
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
		Options: defaultOptions(),
	}, adapter)
	api.AgentControl("pi", adapter)
	return nil
}

func piCommand() string {
	if cmd := strings.TrimSpace(os.Getenv("LOOMOS_PI_COMMAND")); cmd != "" {
		return cmd
	}
	return "pi"
}

func defaultOptions() []pluginapi.AgentOption {
	return []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: "default", Category: "model"},
		{ID: "thinking", Label: "Thinking", Value: "medium", Choices: []string{"off", "minimal", "low", "medium", "high"}, Category: "thinking"},
		{ID: "steering_mode", Label: "Steering mode", Value: "one-at-a-time", Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: "follow_up_mode", Label: "Follow-up mode", Value: "one-at-a-time", Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: "auto_compaction", Label: "Auto compact", Value: "true", Choices: []string{"true", "false"}, Category: "mode"},
	}
}

type piAdapter struct {
	api      pluginapi.HostAPI
	mu       sync.Mutex
	sessions map[string]*piSession
}

type piSession struct {
	id  string
	cwd string

	mu     sync.Mutex
	path   string
	proc   pluginapi.ManagedProcess
	sink   pluginapi.AgentStreamSink
	opts   map[string]string
	models []map[string]any

	running      bool
	turnID       string
	nextReq      int64
	pending      map[string]string
	msgSeq       int
	streamed     map[string]bool
	toolText     map[string]string
	interactions map[string]string
	bashCalls    map[string]string
	thinkLevels  []string
	stderr       []string
}

func newPiSession(id, cwd, path string, sink pluginapi.AgentStreamSink, opts map[string]string) *piSession {
	return &piSession{
		id:           id,
		cwd:          cwd,
		path:         path,
		sink:         sink,
		opts:         copyStringMap(opts),
		pending:      map[string]string{},
		streamed:     map[string]bool{},
		toolText:     map[string]string{},
		interactions: map[string]string{},
		bashCalls:    map[string]string{},
		thinkLevels:  []string{"off", "minimal", "low", "medium", "high"},
	}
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
	existing := a.sessions[req.SessionID]
	a.mu.Unlock()
	if existing != nil {
		existing.mu.Lock()
		alive := existing.proc != nil
		existing.sink = req.Sink
		existing.cwd = req.CWD
		if path, _ := req.BackendRef["session_path"].(string); path != "" {
			existing.path = path
		}
		opts := existing.optionsLocked()
		path := existing.path
		existing.mu.Unlock()
		if alive {
			return pluginapi.AgentOpenResult{
				BackendRef: map[string]any{"session_path": path},
				Options:    opts,
			}, nil
		}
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
	if st, statErr := os.Stat(sessionPath); statErr != nil || st.Size() == 0 {
		// pi expects an existing session file to start with a session header;
		// seed a valid v3 header so opening a fresh loomos session path works.
		header := map[string]any{
			"type":      "session",
			"version":   3,
			"id":        sessionFileID(req.SessionID),
			"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
			"cwd":       req.CWD,
		}
		if data, err := json.Marshal(header); err == nil {
			_ = os.WriteFile(sessionPath, append(data, '\n'), 0o600)
		}
	}

	args := []string{"--mode", "rpc"}
	if sessionPath != "" {
		args = append(args, "--session", sessionPath)
	}
	if req.Options != nil {
		if model := strings.TrimSpace(req.Options["model"]); model != "" && model != "default" {
			args = append(args, "--model", model)
		}
		if thinking := strings.TrimSpace(req.Options["thinking"]); thinking != "" {
			args = append(args, "--thinking", thinking)
		}
	}

	sess := newPiSession(req.SessionID, req.CWD, sessionPath, req.Sink, req.Options)
	proc, err := a.api.SpawnProcess(pluginapi.ProcessSpec{
		Command:         piCommand(),
		Args:            args,
		CWD:             req.CWD,
		FlushIntervalMS: 10,
		MaxBatchLines:   64,
		MaxBatchBytes:   64 * 1024,
		MaxLineBytes:    16 * 1024 * 1024,
		OnLines: func(lines []string) {
			a.handleLines(sess, lines)
		},
		OnStderrLines: func(lines []string) {
			sess.mu.Lock()
			for _, line := range lines {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				sess.stderr = append(sess.stderr, line)
				if len(sess.stderr) > 20 {
					sess.stderr = sess.stderr[len(sess.stderr)-20:]
				}
			}
			sess.mu.Unlock()
		},
		OnExit: func(code int, err error) {
			a.handleExit(sess, code, err)
		},
	})
	if err != nil {
		return pluginapi.AgentOpenResult{}, err
	}
	sess.mu.Lock()
	sess.proc = proc
	sess.mu.Unlock()

	a.mu.Lock()
	a.sessions[req.SessionID] = sess
	a.mu.Unlock()

	// Best-effort initial synchronization. These commands are asynchronous:
	// responses update options, session metadata and slash commands later.
	a.request(sess, "get_state", nil)
	a.request(sess, "get_available_models", nil)
	a.request(sess, "get_available_thinking_levels", nil)
	a.request(sess, "get_commands", nil)

	return pluginapi.AgentOpenResult{
		BackendRef: map[string]any{"session_path": sessionPath},
		Options:    sess.optionsLocked(),
	}, nil
}

func (a *piAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	sess := a.session(req.SessionID)
	if sess == nil {
		return fmt.Errorf("pi session %s is not open", req.SessionID)
	}
	behavior := ""
	if req.Meta != nil {
		for _, key := range []string{"streaming_behavior", "streamingBehavior", "behavior"} {
			if s := stringValue(req.Meta[key]); s != "" {
				behavior = s
				break
			}
		}
	}
	images := []any(nil)
	if req.Meta != nil {
		if raw, ok := req.Meta["images"]; ok {
			if list, ok := raw.([]any); ok {
				images = list
			}
		}
	}

	sess.mu.Lock()
	sess.turnID = req.TurnID
	running := sess.running
	if req.Mode == "steer" || behavior == "steer" {
		sess.running = true
	}
	sess.mu.Unlock()

	if (req.Mode == "steer" || behavior == "steer") && running {
		payload := map[string]any{"type": "steer", "message": req.Text}
		if len(images) > 0 {
			payload["images"] = images
		}
		return a.request(sess, "", payload)
	}

	payload := map[string]any{"type": "prompt", "message": req.Text}
	if len(images) > 0 {
		payload["images"] = images
	}
	if running {
		if behavior == "" {
			behavior = "followUp"
		}
		payload["streamingBehavior"] = behavior
	}
	sess.mu.Lock()
	sess.running = true
	sess.mu.Unlock()
	return a.request(sess, "prompt", payload)
}

func (a *piAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	sess := a.session(sessionID)
	if sess == nil {
		return nil
	}
	return a.request(sess, "abort", map[string]any{"type": "abort"})
}

func (a *piAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	sess := a.session(reply.SessionID)
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	method, ok := sess.interactions[reply.RequestID]
	if ok {
		delete(sess.interactions, reply.RequestID)
	}
	sess.mu.Unlock()
	if !ok {
		method = "select"
	}
	payload := map[string]any{
		"type": "extension_ui_response",
		"id":   reply.RequestID,
	}
	if reply.Cancelled {
		payload["cancelled"] = true
	} else {
		switch strings.ToLower(method) {
		case "confirm":
			payload["confirmed"] = confirmValue(reply)
		case "input", "editor":
			value := reply.Text
			if value == "" {
				value = reply.OptionID
			}
			payload["value"] = value
		default:
			value := reply.OptionID
			if value == "" {
				value = reply.Text
			}
			payload["value"] = value
		}
	}
	return a.request(sess, "extension_ui_response", payload)
}

func confirmValue(reply pluginapi.AgentInteractionReply) bool {
	v := strings.ToLower(strings.TrimSpace(reply.OptionID))
	if v == "" {
		v = strings.ToLower(strings.TrimSpace(reply.Text))
	}
	switch v {
	case "true", "yes", "y", "allow", "approve", "confirm", "ok", "1":
		return true
	}
	return false
}

func (a *piAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	sess := a.session(sessionID)
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	if sess.opts == nil {
		sess.opts = map[string]string{}
	}
	sess.opts[optionID] = value
	var modelCtx map[string]any
	if optionID == "model" {
		modelCtx = sess.findModelLocked(value)
	}
	sess.mu.Unlock()

	switch optionID {
	case "model":
		if strings.TrimSpace(value) == "" || value == "default" {
			return nil
		}
		provider, modelID := splitModelChoice(value)
		if modelCtx != nil {
			if p := stringValue(modelCtx["provider"]); p != "" {
				provider = p
			}
			if id := stringValue(modelCtx["id"]); id != "" {
				modelID = id
			}
		}
		if modelID == "" {
			return fmt.Errorf("pi: invalid model option %q", value)
		}
		payload := map[string]any{"type": "set_model", "modelId": modelID}
		if provider != "" {
			payload["provider"] = provider
		}
		return a.request(sess, "set_model", payload)
	case "thinking":
		return a.request(sess, "set_thinking_level", map[string]any{"type": "set_thinking_level", "level": value})
	case "steering_mode":
		return a.request(sess, "set_steering_mode", map[string]any{"type": "set_steering_mode", "mode": value})
	case "follow_up_mode":
		return a.request(sess, "set_follow_up_mode", map[string]any{"type": "set_follow_up_mode", "mode": value})
	case "auto_compaction":
		return a.request(sess, "set_auto_compaction", map[string]any{"type": "set_auto_compaction", "enabled": value == "true"})
	case "auto_retry":
		return a.request(sess, "set_auto_retry", map[string]any{"type": "set_auto_retry", "enabled": value == "true"})
	case "session_name":
		return a.request(sess, "set_session_name", map[string]any{"type": "set_session_name", "name": value})
	default:
		return fmt.Errorf("pi: unknown option %q", optionID)
	}
}

// Control implements optional pluginapi.AgentController actions. Results are
// delivered asynchronously through generic ext events so the UI and
// third-party plugins can render or react to pi-native capabilities.
func (a *piAdapter) Control(ctx context.Context, sessionID string, action string, args map[string]any) (any, error) {
	sess := a.session(sessionID)
	if sess == nil {
		return nil, fmt.Errorf("pi session %s is not open", sessionID)
	}
	switch action {
	case "compact":
		payload := map[string]any{"type": "compact"}
		if instr := stringValue(args["customInstructions"]); instr != "" {
			payload["customInstructions"] = instr
		}
		return nil, a.request(sess, "compact", payload)
	case "fork":
		entryID := firstString(args, "entryId", "entry_id")
		if entryID == "" {
			return nil, fmt.Errorf("pi: fork requires entryId")
		}
		return nil, a.request(sess, "fork", map[string]any{"type": "fork", "entryId": entryID})
	case "clone":
		return nil, a.request(sess, "clone", map[string]any{"type": "clone"})
	case "get_tree":
		return nil, a.request(sess, "get_tree", map[string]any{"type": "get_tree"})
	case "get_fork_messages":
		return nil, a.request(sess, "get_fork_messages", map[string]any{"type": "get_fork_messages"})
	case "get_entries":
		payload := map[string]any{"type": "get_entries"}
		if since := stringValue(args["since"]); since != "" {
			payload["since"] = since
		}
		return nil, a.request(sess, "get_entries", payload)
	case "get_commands":
		return nil, a.request(sess, "get_commands", map[string]any{"type": "get_commands"})
	case "get_session_stats":
		return nil, a.request(sess, "get_session_stats", map[string]any{"type": "get_session_stats"})
	case "get_state":
		return nil, a.request(sess, "get_state", map[string]any{"type": "get_state"})
	case "get_last_assistant_text":
		return nil, a.request(sess, "get_last_assistant_text", map[string]any{"type": "get_last_assistant_text"})
	case "export_html":
		payload := map[string]any{"type": "export_html"}
		if out := stringValue(args["outputPath"]); out != "" {
			payload["outputPath"] = out
		}
		return nil, a.request(sess, "export_html", payload)
	case "clear_queue":
		return nil, a.request(sess, "clear_queue", map[string]any{"type": "clear_queue"})
	case "abort_retry":
		return nil, a.request(sess, "abort_retry", map[string]any{"type": "abort_retry"})
	case "abort_bash":
		return nil, a.request(sess, "abort_bash", map[string]any{"type": "abort_bash"})
	case "set_auto_retry":
		return nil, a.request(sess, "set_auto_retry", map[string]any{"type": "set_auto_retry", "enabled": boolValue(args["enabled"])})
	case "set_auto_compaction":
		return nil, a.request(sess, "set_auto_compaction", map[string]any{"type": "set_auto_compaction", "enabled": boolValue(args["enabled"])})
	case "set_session_name":
		name := firstString(args, "name", "title")
		if name == "" {
			return nil, fmt.Errorf("pi: set_session_name requires name")
		}
		return nil, a.request(sess, "set_session_name", map[string]any{"type": "set_session_name", "name": name})
	case "bash":
		command := stringValue(args["command"])
		if strings.TrimSpace(command) == "" {
			return nil, fmt.Errorf("pi: bash requires command")
		}
		id := a.nextRequestID(sess)
		callID := "bash:" + id
		payload := map[string]any{"id": id, "type": "bash", "command": command}
		if exclude, ok := args["excludeFromContext"].(bool); ok && exclude {
			payload["excludeFromContext"] = true
		}
		sess.mu.Lock()
		sess.pending[id] = "bash"
		sess.bashCalls[id] = callID
		sess.mu.Unlock()
		if err := a.writeJSON(sess, payload); err != nil {
			sess.mu.Lock()
			delete(sess.pending, id)
			delete(sess.bashCalls, id)
			sess.mu.Unlock()
			return nil, err
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call",
			BlockID: callID,
			Payload: map[string]any{
				"call_id":  callID,
				"name":     "bash",
				"category": "shell",
				"status":   "running",
				"args":     map[string]any{"command": command},
			},
		})
		return callID, nil
	default:
		return nil, fmt.Errorf("pi: unsupported control action %q", action)
	}
}

func (a *piAdapter) CloseSession(ctx context.Context, sessionID string) error {
	a.mu.Lock()
	sess := a.sessions[sessionID]
	delete(a.sessions, sessionID)
	a.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	proc := sess.proc
	sess.proc = nil
	sess.mu.Unlock()
	if proc != nil {
		return proc.Close()
	}
	return nil
}

func (a *piAdapter) session(id string) *piSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

func (a *piAdapter) handleExit(sess *piSession, code int, err error) {
	sess.mu.Lock()
	stderr := append([]string(nil), sess.stderr...)
	sess.proc = nil
	running := sess.running
	sess.running = false
	turnID := sess.turnID
	sess.mu.Unlock()
	detail := fmt.Sprintf("pi process exited (%d)", code)
	if err != nil {
		detail += ": " + err.Error()
	}
	if len(stderr) > 0 {
		detail += " — " + stderr[len(stderr)-1]
	}
	sess.mu.Lock()
	sink := sess.sink
	sess.mu.Unlock()
	if sink == nil {
		return
	}
	sink.Emit([]pluginapi.AgentEvent{{
		Type:      "error",
		SessionID: sess.id,
		TurnID:    turnID,
		Payload:   map[string]any{"message": detail, "code": "pi_exit"},
	}})
	if running {
		sink.Emit([]pluginapi.AgentEvent{{
			Type:      "turn_done",
			SessionID: sess.id,
			TurnID:    turnID,
			Payload:   map[string]any{"reason": "exit"},
		}})
	}
}

func (a *piAdapter) nextRequestID(sess *piSession) string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.nextReq++
	return "req-" + strconv.FormatInt(sess.nextReq, 10)
}

// request writes one command. When command is non-empty the response is
// correlated by request id so failures and result payloads can be mapped back
// to normalized events. It never blocks waiting for the response.
func (a *piAdapter) request(sess *piSession, command string, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	id := a.nextRequestID(sess)
	payload["id"] = id
	if _, ok := payload["type"]; !ok && command != "" {
		payload["type"] = command
	}
	if command != "" {
		sess.mu.Lock()
		sess.pending[id] = command
		sess.mu.Unlock()
	}
	if err := a.writeJSON(sess, payload); err != nil {
		if command != "" {
			sess.mu.Lock()
			delete(sess.pending, id)
			sess.mu.Unlock()
		}
		return err
	}
	return nil
}

func (a *piAdapter) writeJSON(sess *piSession, payload map[string]any) error {
	sess.mu.Lock()
	proc := sess.proc
	sess.mu.Unlock()
	if proc == nil {
		return fmt.Errorf("pi session %s is not running", sess.id)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return proc.WriteLine(string(data))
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
	typ := stringValue(msg["type"])
	switch typ {
	case "response":
		a.handleResponse(sess, msg)
		return
	case "extension_ui_request":
		a.handleExtensionUI(sess, msg)
		return
	}

	sess.mu.Lock()
	sink := sess.sink
	turnID := sess.turnID
	sess.mu.Unlock()
	if sink == nil {
		return
	}

	switch typ {
	case "agent_start":
		sess.mu.Lock()
		sess.running = true
		sess.mu.Unlock()
	case "message_start":
		if message, ok := msg["message"].(map[string]any); ok {
			if stringValue(message["role"]) == "assistant" {
				sess.mu.Lock()
				sess.msgSeq++
				sess.mu.Unlock()
			}
		}
	case "message_update":
		a.handleMessageUpdate(sess, msg, turnID)
	case "message_end":
		a.handleMessageEnd(sess, msg, turnID)
	case "tool_execution_start":
		callID := firstString(msg, "toolCallId", "tool_call_id", "callId", "id")
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call",
			TurnID:  turnID,
			BlockID: callID,
			Payload: map[string]any{
				"call_id": callID,
				"name":    firstString(msg, "toolName", "name"),
				"status":  "running",
				"args":    msg["args"],
			},
		})
	case "tool_execution_update":
		callID := firstString(msg, "toolCallId", "tool_call_id", "callId", "id")
		text := extractContentText(msg["partialResult"])
		a.emitToolUpdate(sess, callID, text, "running", "", false)
	case "tool_execution_end":
		callID := firstString(msg, "toolCallId", "tool_call_id", "callId", "id")
		text := extractContentText(msg["result"])
		status := "done"
		isError := boolValue(msg["isError"])
		if isError {
			status = "error"
		}
		diff := extractToolDiff(msg["result"])
		a.emitToolUpdate(sess, callID, text, status, diff, isError)
	case "agent_end":
		// A low-level run ended; retries, compaction or steering may follow.
		// Completion is signalled by agent_settled.
	case "agent_settled":
		sess.mu.Lock()
		sess.running = false
		sess.mu.Unlock()
		reason := "done"
		if boolValue(msg["aborted"]) {
			reason = "aborted"
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "turn_done",
			TurnID:  turnID,
			Payload: map[string]any{"reason": reason},
		})
		a.request(sess, "get_state", map[string]any{"type": "get_state"})
		a.request(sess, "get_session_stats", map[string]any{"type": "get_session_stats"})
	case "queue_update":
		a.emit(sess, pluginapi.AgentEvent{
			Type:   "queue",
			TurnID: turnID,
			Payload: map[string]any{
				"steering": msg["steering"],
				"followUp": msg["followUp"],
			},
		})
	case "thinking_level_changed":
		if level := stringValue(msg["level"]); level != "" {
			sess.mu.Lock()
			if sess.opts == nil {
				sess.opts = map[string]string{}
			}
			sess.opts["thinking"] = level
			options := sess.optionsLocked()
			sess.mu.Unlock()
			sink.UpdateOptions(sess.id, options)
		}
	case "session_info_changed":
		title := stringValue(msg["name"])
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "session_info",
			Payload: map[string]any{"title": title, "name": title},
		})
	case "compaction_start":
		title := "Compaction start"
		if reason := stringValue(msg["reason"]); reason != "" {
			title += " (" + reason + ")"
		}
		a.emitExt(sess, "ext.pi.compaction", map[string]any{
			"title":  title,
			"phase":  "start",
			"reason": msg["reason"],
		})
	case "compaction_end":
		title := "Compaction end"
		if reason := stringValue(msg["reason"]); reason != "" {
			title += " (" + reason + ")"
		}
		a.emitExt(sess, "ext.pi.compaction", map[string]any{
			"title":        title,
			"detail":       stringValue(msg["errorMessage"]),
			"phase":        "end",
			"reason":       msg["reason"],
			"result":       msg["result"],
			"aborted":      msg["aborted"],
			"willRetry":    msg["willRetry"],
			"errorMessage": msg["errorMessage"],
		})
		if result, ok := msg["result"].(map[string]any); ok {
			a.emitUsageMetrics(sess, turnID, nil, result["usage"])
		}
	case "auto_retry_start", "auto_retry_end",
		"summarization_retry_scheduled", "summarization_retry_attempt_start",
		"summarization_retry_finished":
		title := strings.ReplaceAll(typ, "_", " ")
		attempt, hasAttempt := intFromAny(msg["attempt"])
		maxAttempts, hasMax := intFromAny(msg["maxAttempts"])
		if hasAttempt && hasMax {
			title = fmt.Sprintf("%s (%d/%d)", title, attempt, maxAttempts)
		}
		a.emitExt(sess, "ext.pi.retry", map[string]any{
			"title":   title,
			"detail":  firstString(msg, "errorMessage", "finalError", "reason"),
			"event":   typ,
			"attempt": msg["attempt"], "maxAttempts": msg["maxAttempts"],
			"delayMs": msg["delayMs"], "errorMessage": msg["errorMessage"],
			"success": msg["success"], "finalError": msg["finalError"],
			"source": msg["source"], "reason": msg["reason"],
		})
	case "entry_appended":
		// Pi already emits structured message_update/message_end and
		// tool_execution_* events; skip raw JSONL entry dumps in chat history.
	case "extension_error":
		a.emit(sess, pluginapi.AgentEvent{
			Type:   "error",
			TurnID: turnID,
			Payload: map[string]any{
				"message": firstString(msg, "error", "message"),
				"code":    "pi_extension_error",
				"path":    msg["extensionPath"],
				"event":   msg["event"],
			},
		})
	case "bash_execution_update":
		id := stringValue(msg["id"])
		sess.mu.Lock()
		callID := sess.bashCalls[id]
		sess.mu.Unlock()
		if callID == "" {
			callID = "bash:" + id
		}
		delta := stringValue(msg["delta"])
		if delta != "" {
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "tool_call_update",
				BlockID: callID,
				Payload: map[string]any{
					"call_id": callID,
					"name":    "bash",
					"status":  "running",
					"output":  delta,
					"append":  true,
				},
			})
		}
	}
}

func (a *piAdapter) handleMessageUpdate(sess *piSession, msg map[string]any, turnID string) {
	update, ok := msg["assistantMessageEvent"].(map[string]any)
	if !ok {
		return
	}
	sub := stringValue(update["type"])
	idx := intValue(update["contentIndex"])
	sess.mu.Lock()
	seq := sess.msgSeq
	sink := sess.sink
	sess.mu.Unlock()
	if sink == nil {
		return
	}
	switch sub {
	case "text_delta":
		blockID := fmt.Sprintf("%s:text:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		sess.streamed[blockID] = true
		sess.mu.Unlock()
		sink.EmitTextDelta(sess.id, turnID, blockID, "assistant", stringValue(update["delta"]))
	case "text_end":
		blockID := fmt.Sprintf("%s:text:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		already := sess.streamed[blockID]
		sess.mu.Unlock()
		if !already {
			if content := stringValue(update["content"]); content != "" {
				sink.EmitTextDelta(sess.id, turnID, blockID, "assistant", content)
			}
		}
		a.emit(sess, pluginapi.AgentEvent{Type: "text_done", TurnID: turnID, BlockID: blockID})
	case "thinking_delta":
		blockID := fmt.Sprintf("%s:thought:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		sess.streamed[blockID] = true
		sess.mu.Unlock()
		sink.EmitThoughtDelta(sess.id, turnID, blockID, stringValue(update["delta"]))
	case "thinking_end":
		blockID := fmt.Sprintf("%s:thought:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		already := sess.streamed[blockID]
		sess.mu.Unlock()
		if !already {
			if content := stringValue(update["content"]); content != "" {
				sink.EmitThoughtDelta(sess.id, turnID, blockID, content)
			}
		}
		a.emit(sess, pluginapi.AgentEvent{Type: "thought_done", TurnID: turnID, BlockID: blockID})
	case "toolcall_start":
		callID := firstString(update, "id", "toolCallId")
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call",
			TurnID:  turnID,
			BlockID: callID,
			Payload: map[string]any{
				"call_id": callID,
				"name":    firstString(update, "toolName", "name"),
				"status":  "preparing",
			},
		})
	case "toolcall_end":
		if call, ok := update["toolCall"].(map[string]any); ok {
			callID := firstString(call, "id", "toolCallId")
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "tool_call_update",
				TurnID:  turnID,
				BlockID: callID,
				Payload: map[string]any{
					"call_id": callID,
					"name":    firstString(call, "name", "toolName"),
					"args":    call["arguments"],
					"status":  "preparing",
				},
			})
		}
	}
}

func (a *piAdapter) handleMessageEnd(sess *piSession, msg map[string]any, turnID string) {
	message, ok := msg["message"].(map[string]any)
	if !ok {
		return
	}
	if stringValue(message["role"]) != "assistant" {
		return
	}
	sess.mu.Lock()
	seq := sess.msgSeq
	sink := sess.sink
	sess.mu.Unlock()
	if sink == nil {
		return
	}
	// Emit any content blocks that never arrived as streaming deltas (for
	// example non-streaming providers).
	if content, ok := message["content"].([]any); ok {
		for i, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch stringValue(block["type"]) {
			case "text":
				blockID := fmt.Sprintf("%s:text:%d:%d", turnID, seq, i)
				sess.mu.Lock()
				already := sess.streamed[blockID]
				streamed := sess.streamed[blockID]
				sess.mu.Unlock()
				if !already {
					if text := stringValue(block["text"]); text != "" {
						sink.EmitTextDelta(sess.id, turnID, blockID, "assistant", text)
					}
				}
				if !streamed {
					// Mark done so the UI stops showing a streaming cursor.
				}
				a.emit(sess, pluginapi.AgentEvent{Type: "text_done", TurnID: turnID, BlockID: blockID})
			case "thinking":
				blockID := fmt.Sprintf("%s:thought:%d:%d", turnID, seq, i)
				sess.mu.Lock()
				already := sess.streamed[blockID]
				sess.mu.Unlock()
				if !already {
					if text := firstString(block, "thinking", "text"); text != "" {
						sink.EmitThoughtDelta(sess.id, turnID, blockID, text)
					}
				}
				a.emit(sess, pluginapi.AgentEvent{Type: "thought_done", TurnID: turnID, BlockID: blockID})
			}
		}
	}
	if usage, ok := message["usage"]; ok {
		a.emitUsageMetrics(sess, turnID, message, usage)
	}
	if stop := stringValue(message["stopReason"]); stop == "error" {
		if errText := firstString(message, "errorMessage", "error"); errText != "" {
			a.emit(sess, pluginapi.AgentEvent{
				Type:   "error",
				TurnID: turnID,
				Payload: map[string]any{
					"message": errText,
					"code":    "pi_provider_error",
				},
			})
		}
	}
}

func (a *piAdapter) emitUsageMetrics(sess *piSession, turnID string, message map[string]any, usageRaw any) {
	usage, ok := usageRaw.(map[string]any)
	if !ok {
		return
	}
	payload := map[string]any{
		"input_tokens":  firstIntValue(usage, "input", "inputTokens", "input_tokens"),
		"output_tokens": firstIntValue(usage, "output", "outputTokens", "output_tokens"),
		"cached_tokens": firstIntValue(usage, "cacheRead", "cachedTokens", "cached_tokens"),
		"cache_write":   firstIntValue(usage, "cacheWrite"),
		"total_tokens":  firstIntValue(usage, "totalTokens", "total_tokens"),
	}
	if cost, ok := usage["cost"].(map[string]any); ok {
		payload["cost"] = cost
		payload["cost_total"] = floatValue(cost["total"])
	} else if cost, ok := usage["cost"].(float64); ok {
		payload["cost_total"] = cost
	}
	if message != nil {
		if model := firstString(message, "model", "responseModel"); model != "" {
			payload["model"] = model
		}
		if provider := stringValue(message["provider"]); provider != "" {
			payload["provider"] = provider
		}
		if level := firstString(message, "thinkingLevel", "providerThinkingLevel"); level != "" {
			payload["thinking"] = level
		}
	}
	a.emit(sess, pluginapi.AgentEvent{Type: "metrics", TurnID: turnID, Payload: payload})
}

func (a *piAdapter) emitToolUpdate(sess *piSession, callID, text, status, diff string, isError bool) {
	if callID == "" {
		return
	}
	sess.mu.Lock()
	changed := sess.toolText[callID] != text
	if changed {
		sess.toolText[callID] = text
	}
	sess.mu.Unlock()
	payload := map[string]any{
		"call_id":  callID,
		"status":   status,
		"is_error": isError,
	}
	if changed || text != "" {
		payload["output"] = text
	}
	if diff != "" {
		payload["diff"] = diff
	}
	a.emit(sess, pluginapi.AgentEvent{
		Type:    "tool_call_update",
		BlockID: callID,
		Payload: payload,
	})
}

func (a *piAdapter) handleExtensionUI(sess *piSession, msg map[string]any) {
	id := firstString(msg, "id", "requestId")
	method := stringValue(msg["method"])
	switch method {
	case "select", "confirm", "input", "editor":
		sess.mu.Lock()
		sess.interactions[id] = method
		sess.mu.Unlock()
		title := stringValue(msg["title"])
		detail := firstString(msg, "message", "detail", "placeholder")
		options := []any{}
		switch method {
		case "select":
			if rawOptions, ok := msg["options"].([]any); ok {
				for _, raw := range rawOptions {
					label := stringValue(raw)
					if label == "" {
						continue
					}
					options = append(options, map[string]any{"option_id": label, "label": label})
				}
			}
		case "confirm":
			options = append(options,
				map[string]any{"option_id": "true", "label": "Confirm"},
				map[string]any{"option_id": "false", "label": "Cancel"},
			)
			if detail == "" {
				detail = title
				title = "Confirm"
			}
		case "editor":
			if prefill := stringValue(msg["prefill"]); prefill != "" {
				detail = prefill
			}
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "interaction",
			BlockID: id,
			Payload: map[string]any{
				"request_id": id,
				"kind":       method,
				"title":      title,
				"detail":     detail,
				"options":    options,
			},
		})
	case "notify":
		message := stringValue(msg["message"])
		title := message
		if title == "" {
			title = "Notification"
		}
		a.emitExt(sess, "ext.pi.notify", map[string]any{
			"title":      title,
			"message":    message,
			"notifyType": firstString(msg, "notifyType", "notify_type"),
		})
	case "setStatus":
		a.emitExtKey(sess, "ext.pi.status", "ext.pi.status:"+firstString(msg, "statusKey"), map[string]any{
			"hidden":     true,
			"statusKey":  stringValue(msg["statusKey"]),
			"statusText": stringValue(msg["statusText"]),
		})
	case "setWidget":
		a.emitExtKey(sess, "ext.pi.widget", "ext.pi.widget:"+firstString(msg, "widgetKey"), map[string]any{
			"hidden":          true,
			"widgetKey":       stringValue(msg["widgetKey"]),
			"widgetLines":     msg["widgetLines"],
			"widgetPlacement": msg["widgetPlacement"],
		})
	case "setTitle":
		a.emitExtKey(sess, "ext.pi.title", "ext.pi.title", map[string]any{
			"hidden": true,
			"title":  stringValue(msg["title"]),
		})
	case "set_editor_text":
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "editor_text",
			Payload: map[string]any{"text": stringValue(msg["text"])},
		})
	}
}

func (a *piAdapter) handleResponse(sess *piSession, msg map[string]any) {
	id := stringValue(msg["id"])
	command := stringValue(msg["command"])
	sess.mu.Lock()
	if id != "" {
		if tracked, ok := sess.pending[id]; ok {
			if command == "" {
				command = tracked
			}
			delete(sess.pending, id)
		}
	}
	turnID := sess.turnID
	sink := sess.sink
	sess.mu.Unlock()
	if command == "" {
		command = stringValue(msg["command"])
	}
	success := true
	if v, ok := msg["success"].(bool); ok {
		success = v
	}
	data, _ := msg["data"].(map[string]any)

	if !success {
		errText := firstString(msg, "error", "message")
		if errText == "" {
			errText = "pi command failed: " + command
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:   "error",
			TurnID: turnID,
			Payload: map[string]any{
				"message": errText,
				"code":    "pi_" + command,
			},
		})
		if command == "prompt" || command == "steer" || command == "follow_up" || command == "bash" {
			sess.mu.Lock()
			sess.running = false
			sess.mu.Unlock()
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "turn_done",
				TurnID:  turnID,
				Payload: map[string]any{"reason": "error"},
			})
		}
		return
	}
	if sink == nil {
		return
	}
	switch command {
	case "prompt", "steer", "follow_up":
		disposition := ""
		if data != nil {
			disposition = stringValue(data["disposition"])
		}
		if disposition == "handled" {
			sess.mu.Lock()
			sess.running = false
			sess.mu.Unlock()
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "turn_done",
				TurnID:  turnID,
				Payload: map[string]any{"reason": "handled"},
			})
		}
	case "get_state":
		a.applyState(sess, data)
	case "get_available_models":
		if data != nil {
			if list, ok := data["models"].([]any); ok {
				models := make([]map[string]any, 0, len(list))
				for _, item := range list {
					if m, ok := item.(map[string]any); ok {
						models = append(models, m)
					}
				}
				sess.mu.Lock()
				sess.models = models
				options := sess.optionsLocked()
				sess.mu.Unlock()
				sink.UpdateOptions(sess.id, options)
			}
		}
	case "get_available_thinking_levels":
		if data != nil {
			if list, ok := data["levels"].([]any); ok {
				levels := make([]string, 0, len(list))
				for _, item := range list {
					if s := stringValue(item); s != "" {
						levels = append(levels, s)
					}
				}
				if len(levels) > 0 {
					sess.mu.Lock()
					sess.thinkLevels = levels
					options := sess.optionsLocked()
					sess.mu.Unlock()
					sink.UpdateOptions(sess.id, options)
				}
			}
		}
	case "set_model":
		if data != nil {
			model := firstString(data, "provider") + "/" + firstString(data, "id")
			if firstString(data, "provider") == "" || firstString(data, "id") == "" {
				model = firstString(data, "id", "name")
			}
			if model != "" && model != "/" {
				sess.mu.Lock()
				if sess.opts == nil {
					sess.opts = map[string]string{}
				}
				sess.opts["model"] = model
				options := sess.optionsLocked()
				sess.mu.Unlock()
				sink.UpdateOptions(sess.id, options)
			}
		}
		a.request(sess, "get_available_thinking_levels", map[string]any{"type": "get_available_thinking_levels"})
	case "get_thinking_level":
		// not a pi command, kept for forward compatibility
	case "get_commands":
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "commands",
			TurnID:  turnID,
			Payload: map[string]any{"commands": commandsFromData(data)},
		})
	case "get_session_stats":
		a.applyStats(sess, turnID, data)
	case "fork":
		a.emitExt(sess, "ext.pi.fork", withExtTitleDetail(data, "Session forked", ""))
		a.request(sess, "get_state", map[string]any{"type": "get_state"})
	case "clone":
		a.emitExt(sess, "ext.pi.clone", withExtTitleDetail(data, "Session cloned", ""))
		a.request(sess, "get_state", map[string]any{"type": "get_state"})
	case "compact":
		title := "Context compacted"
		detail := ""
		if data != nil {
			before, hasBefore := intFromAny(data["tokensBefore"])
			after, hasAfter := intFromAny(data["estimatedTokensAfter"])
			if hasBefore && hasAfter {
				title = fmt.Sprintf("Context compacted (%d → %d tokens)", before, after)
			}
			detail = stringValue(data["summary"])
		}
		a.emitExt(sess, "ext.pi.compact", withExtTitleDetail(data, title, detail))
	case "get_tree":
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "session_tree",
			TurnID:  turnID,
			Payload: map[string]any{"tree": data},
		})
	case "get_fork_messages", "get_entries", "get_last_assistant_text":
		a.emitExt(sess, "ext.pi."+command, withHiddenFlag(data))
	case "export_html":
		detail := ""
		if data != nil {
			detail = firstString(data, "outputPath", "path")
		}
		a.emitExt(sess, "ext.pi.export_html", withExtTitleDetail(data, "Exported HTML", detail))
	case "clear_queue":
		a.emitExt(sess, "ext.pi.clear_queue", withHiddenFlag(data))
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "queue",
			TurnID:  turnID,
			Payload: map[string]any{"steering": []any{}, "followUp": []any{}},
		})
	case "bash":
		sess.mu.Lock()
		callID := sess.bashCalls[id]
		delete(sess.bashCalls, id)
		sess.mu.Unlock()
		if callID == "" {
			callID = "bash:" + id
		}
		output := ""
		status := "done"
		if data != nil {
			output = stringValue(data["output"])
			if cancelled, _ := data["cancelled"].(bool); cancelled {
				status = "done"
			}
			if code, ok := intFromAny(data["exitCode"]); ok && code != 0 {
				status = "error"
			}
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call_update",
			BlockID: callID,
			Payload: map[string]any{
				"call_id": callID,
				"name":    "bash",
				"status":  status,
				"output":  output,
				"append":  false,
			},
		})
	}
}

func (a *piAdapter) applyState(sess *piSession, data map[string]any) {
	if data == nil {
		return
	}
	sess.mu.Lock()
	if sess.opts == nil {
		sess.opts = map[string]string{}
	}
	if model, ok := data["model"].(map[string]any); ok {
		provider := firstString(model, "provider")
		modelID := firstString(model, "id")
		if modelID != "" {
			if provider != "" {
				sess.opts["model"] = provider + "/" + modelID
			} else {
				sess.opts["model"] = modelID
			}
		}
	}
	if level := stringValue(data["thinkingLevel"]); level != "" {
		sess.opts["thinking"] = level
	}
	if mode := stringValue(data["steeringMode"]); mode != "" {
		sess.opts["steering_mode"] = mode
	}
	if mode := stringValue(data["followUpMode"]); mode != "" {
		sess.opts["follow_up_mode"] = mode
	}
	if enabled, ok := data["autoCompactionEnabled"].(bool); ok {
		sess.opts["auto_compaction"] = strconv.FormatBool(enabled)
	}
	if streaming, ok := data["isStreaming"].(bool); ok {
		sess.running = streaming
	}
	if file := firstString(data, "sessionFile", "session_file"); file != "" {
		sess.path = file
	}
	sessionID := firstString(data, "sessionId", "session_id")
	sessionName := firstString(data, "sessionName", "session_name")
	path := sess.path
	options := sess.optionsLocked()
	sink := sess.sink
	sess.mu.Unlock()

	if sink != nil {
		sink.UpdateBackendRef(sess.id, map[string]any{
			"session_path": path,
			"session_id":   sessionID,
			"session_name": sessionName,
		})
		sink.UpdateOptions(sess.id, options)
	}
	if sessionName != "" {
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "session_info",
			Payload: map[string]any{"title": sessionName, "name": sessionName},
		})
	}
}

func (a *piAdapter) applyStats(sess *piSession, turnID string, data map[string]any) {
	if data == nil {
		return
	}
	payload := map[string]any{}
	if tokens, ok := data["tokens"].(map[string]any); ok {
		payload["input_tokens"] = firstIntValue(tokens, "input", "inputTokens")
		payload["output_tokens"] = firstIntValue(tokens, "output", "outputTokens")
		payload["cached_tokens"] = firstIntValue(tokens, "cacheRead", "cache_read")
		payload["cache_write"] = firstIntValue(tokens, "cacheWrite", "cache_write")
		payload["total_tokens"] = firstIntValue(tokens, "total", "totalTokens")
	}
	if cost, ok := floatFromAny(data["cost"]); ok {
		payload["cost_total"] = cost
	}
	if usage, ok := data["contextUsage"].(map[string]any); ok {
		payload["context_used"] = firstIntValue(usage, "tokens")
		payload["context_max"] = firstIntValue(usage, "contextWindow", "context_window")
		if pct, ok := intFromAny(usage["percent"]); ok {
			payload["context_percent"] = pct
		}
	}
	for _, pair := range []struct {
		key  string
		keys []string
	}{
		{"user_messages", []string{"userMessages", "user_messages"}},
		{"assistant_messages", []string{"assistantMessages", "assistant_messages"}},
		{"tool_calls", []string{"toolCalls", "tool_calls"}},
		{"total_messages", []string{"totalMessages", "total_messages"}},
	} {
		if v, ok := intFromAny(firstField(data, pair.keys...)); ok {
			payload[pair.key] = v
		}
	}
	if model := stringValue(data["model"]); model != "" {
		payload["model"] = model
	}
	sess.mu.Lock()
	model := ""
	if sess.opts != nil {
		model = sess.opts["model"]
	}
	sess.mu.Unlock()
	if model != "" {
		if _, ok := payload["model"]; !ok {
			payload["model"] = model
		}
	}
	a.emit(sess, pluginapi.AgentEvent{Type: "metrics", TurnID: turnID, Payload: payload})
}

func commandsFromData(data map[string]any) []any {
	if data == nil {
		return []any{}
	}
	list, _ := data["commands"].([]any)
	out := make([]any, 0, len(list))
	for _, raw := range list {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := firstString(m, "name", "trigger")
		if name == "" {
			continue
		}
		trigger := name
		if !strings.HasPrefix(trigger, "/") {
			trigger = "/" + trigger
		}
		searchName := strings.TrimPrefix(name, "skill:")
		out = append(out, map[string]any{
			"trigger":     trigger,
			"name":        name,
			"search_name": searchName,
			"label":       trigger,
			"description": firstString(m, "description"),
			"source":      firstString(m, "source", "source_type"),
		})
	}
	return out
}

func withExtTitleDetail(src map[string]any, title, detail string) map[string]any {
	out := make(map[string]any, len(src)+2)
	for k, v := range src {
		out[k] = v
	}
	if title != "" {
		out["title"] = title
	}
	if detail != "" {
		out["detail"] = detail
	}
	return out
}

func withHiddenFlag(src map[string]any) map[string]any {
	out := make(map[string]any, len(src)+1)
	for k, v := range src {
		out[k] = v
	}
	out["hidden"] = true
	return out
}

func (a *piAdapter) emit(sess *piSession, ev pluginapi.AgentEvent) {
	sess.mu.Lock()
	sink := sess.sink
	sess.mu.Unlock()
	if sink == nil {
		return
	}
	ev.SessionID = sess.id
	if ev.TurnID == "" {
		sess.mu.Lock()
		ev.TurnID = sess.turnID
		sess.mu.Unlock()
	}
	sink.Emit([]pluginapi.AgentEvent{ev})
}

func (a *piAdapter) emitExt(sess *piSession, extType string, payload any) {
	a.emitExtKey(sess, extType, extType+":"+a.nextRequestID(sess), payload)
}

func (a *piAdapter) emitExtKey(sess *piSession, extType, key string, payload any) {
	if payload == nil {
		payload = map[string]any{}
	}
	blockID := key
	if blockID == "" {
		blockID = extType + ":" + a.nextRequestID(sess)
	}
	sess.mu.Lock()
	turnID := sess.turnID
	sink := sess.sink
	sess.mu.Unlock()
	if sink == nil {
		return
	}
	sink.Emit([]pluginapi.AgentEvent{{
		Type:      "ext",
		SessionID: sess.id,
		TurnID:    turnID,
		BlockID:   blockID,
		Payload: map[string]any{
			"ext_type": extType,
			"payload":  payload,
		},
	}})
}

func (s *piSession) optionsLocked() []pluginapi.AgentOption {
	model := "default"
	thinking := "medium"
	steering := "one-at-a-time"
	followUp := "one-at-a-time"
	autoCompact := "true"
	if s.opts != nil {
		if v := s.opts["model"]; v != "" {
			model = v
		}
		if v := s.opts["thinking"]; v != "" {
			thinking = v
		}
		if v := s.opts["steering_mode"]; v != "" {
			steering = v
		}
		if v := s.opts["follow_up_mode"]; v != "" {
			followUp = v
		}
		if v := s.opts["auto_compaction"]; v != "" {
			autoCompact = v
		}
	}
	modelChoices := make([]string, 0, len(s.models))
	modelLabels := make([]string, 0, len(s.models))
	for _, m := range s.models {
		provider := firstString(m, "provider")
		id := firstString(m, "id")
		if id == "" {
			continue
		}
		if provider != "" {
			modelChoices = append(modelChoices, provider+"/"+id)
		} else {
			modelChoices = append(modelChoices, id)
		}
		label := firstString(m, "name")
		if label == "" {
			label = id
		}
		modelLabels = append(modelLabels, label)
	}
	levels := append([]string(nil), s.thinkLevels...)
	if len(levels) == 0 {
		levels = []string{"off", "minimal", "low", "medium", "high"}
	}
	return []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: model, Choices: modelChoices, ChoiceLabels: modelLabels, Category: "model"},
		{ID: "thinking", Label: "Thinking", Value: thinking, Choices: levels, Category: "thinking"},
		{ID: "steering_mode", Label: "Steering mode", Value: steering, Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: "follow_up_mode", Label: "Follow-up mode", Value: followUp, Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: "auto_compaction", Label: "Auto compact", Value: autoCompact, Choices: []string{"true", "false"}, Category: "mode"},
	}
}

func (s *piSession) findModelLocked(choice string) map[string]any {
	provider, modelID := splitModelChoice(choice)
	for _, m := range s.models {
		p := firstString(m, "provider")
		id := firstString(m, "id")
		if id == "" {
			continue
		}
		if modelID != "" && id == modelID && (provider == "" || p == provider) {
			return m
		}
		full := id
		if p != "" {
			full = p + "/" + id
		}
		if full == choice {
			return m
		}
	}
	return nil
}

func splitModelChoice(choice string) (string, string) {
	choice = strings.TrimSpace(choice)
	idx := strings.Index(choice, "/")
	if idx <= 0 || idx == len(choice)-1 {
		return "", choice
	}
	return choice[:idx], choice[idx+1:]
}

func extractContentText(raw any) string {
	if raw == nil {
		return ""
	}
	if s, ok := raw.(string); ok {
		return s
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	if content, ok := m["content"]; ok {
		switch list := content.(type) {
		case string:
			return list
		case []any:
			parts := make([]string, 0, len(list))
			for _, item := range list {
				part, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if text := firstString(part, "text", "content"); text != "" {
					parts = append(parts, text)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	if text := firstString(m, "text", "output", "result"); text != "" {
		return text
	}
	return ""
}

func extractToolDiff(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	if diff := stringValue(m["diff"]); diff != "" {
		return diff
	}
	details, ok := m["details"].(map[string]any)
	if !ok {
		return ""
	}
	return firstString(details, "diff", "patch")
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

func sessionFileID(sessionID string) string {
	var b strings.Builder
	b.WriteString("loomos")
	for _, r := range sessionID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == len("loomos") {
		b.WriteString("-session")
	}
	return b.String()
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

func copyStringMap(src map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range src {
		out[k] = v
	}
	return out
}

func stringValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func firstField(m map[string]any, keys ...string) any {
	if m == nil {
		return nil
	}
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			return v
		}
	}
	return nil
}

func firstString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, key := range keys {
		if s := stringValue(m[key]); s != "" {
			return s
		}
	}
	return ""
}

func boolValue(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "true" || b == "1"
	}
	return false
}

func intValue(v any) int {
	if n, ok := intFromAny(v); ok {
		return n
	}
	return 0
}

func intFromAny(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float32:
		return int(n), true
	case float64:
		return int(n), true
	case string:
		parsed, err := strconv.Atoi(n)
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func floatFromAny(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func firstIntValue(m map[string]any, keys ...string) int {
	if m == nil {
		return 0
	}
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			if n, ok := intFromAny(v); ok {
				return n
			}
		}
	}
	return 0
}

func floatValue(v any) float64 {
	f, _ := floatFromAny(v)
	return f
}
