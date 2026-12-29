package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

type acpProfile struct {
	ID          string   `json:"id"`
	DisplayName string   `json:"display_name"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Env         []string `json:"env"`
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type pendingCall struct {
	method  string
	session string
	turnID  string
	blockID string
}

type queuedPrompt struct {
	turnID string
	text   string
	mode   string
	meta   map[string]any
}

type acpSession struct {
	loomosID string
	acpID    string
	cwd      string
	sink     pluginapi.AgentStreamSink
	backend  map[string]any
	options  map[string]string
	queued   []queuedPrompt
	opened   bool
	ready    bool
	turnID   string
}

type pendingInteraction struct {
	acpSessionID string
	rawID        json.RawMessage
	options      map[string]string
}

type acpAdapter struct {
	api     pluginapi.HostAPI
	desc    pluginapi.AgentAdapterDescriptor
	profile acpProfile

	mu           sync.Mutex
	proc         pluginapi.ManagedProcess
	initialized  bool
	initSent     bool
	nextID       int64
	caps         map[string]any
	sessions     map[string]*acpSession
	byACP        map[string]*acpSession
	pending      map[string]*pendingCall
	interactions map[string]*pendingInteraction
}

func Init(api pluginapi.HostAPI) error {
	profiles := loadProfiles()
	for _, p := range profiles {
		// Skip profiles whose agent bridge is not installed so the agent
		// selector only offers usable backends.
		if lookPath(p.Command) == "" {
			continue
		}
		adapter := &acpAdapter{
			api:          api,
			profile:      p,
			sessions:     map[string]*acpSession{},
			byACP:        map[string]*acpSession{},
			pending:      map[string]*pendingCall{},
			interactions: map[string]*pendingInteraction{},
			nextID:       1,
		}
		desc := pluginapi.AgentAdapterDescriptor{
			ID:           p.ID,
			DisplayName:  p.DisplayName,
			Description:  "ACP adapter profile for " + p.Command,
			Capabilities: pluginapi.AgentCapabilities{Streaming: true, Resume: true, Cancel: true, Options: true, Interactions: true, Steering: true},
			Options: []pluginapi.AgentOption{
				{ID: "mode", Label: "Mode", Value: "default", Category: "mode"},
			},
		}
		adapter.desc = desc
		api.AgentAdapter(desc, adapter)
	}
	return nil
}

func loadProfiles() []acpProfile {
	if raw := strings.TrimSpace(os.Getenv("LOOMOS_ACP_PROFILES")); raw != "" {
		var configured []any
		if err := json.Unmarshal([]byte(raw), &configured); err == nil && len(configured) > 0 {
			out := make([]acpProfile, 0, len(configured))
			for i, item := range configured {
				m, _ := item.(map[string]any)
				if m == nil {
					continue
				}
				p := acpProfile{
					ID:          stringValue(m, "id"),
					DisplayName: stringValue(m, "display_name", "displayName", "name"),
					Command:     stringValue(m, "command"),
				}
				if rawArgs, ok := m["args"].([]any); ok {
					for _, a := range rawArgs {
						p.Args = append(p.Args, fmt.Sprint(a))
					}
				}
				if rawEnv, ok := m["env"].([]any); ok {
					for _, e := range rawEnv {
						p.Env = append(p.Env, fmt.Sprint(e))
					}
				}
				if strings.TrimSpace(p.Command) == "" {
					continue
				}
				if strings.TrimSpace(p.ID) == "" {
					p.ID = "acp.profile" + strconv.Itoa(i+1)
				}
				if strings.TrimSpace(p.DisplayName) == "" {
					p.DisplayName = p.ID
				}
				out = append(out, p)
			}
			if len(out) > 0 {
				return out
			}
		}
	}
	return []acpProfile{
		{ID: "acp.agy", DisplayName: "Antigravity CLI (ACP)", Command: "agy", Args: []string{"acp"}},
		{ID: "acp.claude", DisplayName: "Claude Code (ACP)", Command: "claude-agent-acp"},
		{ID: "acp.codex", DisplayName: "Codex CLI (ACP)", Command: "codex-acp"},
		{ID: "acp.pi", DisplayName: "Pi (ACP)", Command: "pi-acp"},
	}
}

func (a *acpAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	path := lookPath(a.profile.Command)
	if path == "" {
		return pluginapi.AgentProbeResult{Available: false, Detail: a.profile.Command + " not found in PATH"}, nil
	}
	return pluginapi.AgentProbeResult{Available: true, Detail: path}, nil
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

func (a *acpAdapter) ensureProcessLocked() error {
	if a.proc != nil {
		return nil
	}
	spec := pluginapi.ProcessSpec{
		Command:         a.profile.Command,
		Args:            append([]string(nil), a.profile.Args...),
		Env:             append([]string(nil), a.profile.Env...),
		FlushIntervalMS: 20,
		MaxBatchLines:   64,
		MaxBatchBytes:   32768,
		MaxLineBytes:    4 * 1024 * 1024,
		OnLines: func(lines []string) {
			a.handleLines(lines)
		},
		OnStderrLines: func(lines []string) {
			// Stderr is diagnostics only; ignore unless needed.
		},
		OnExit: func(exitCode int, err error) {
			a.handleExit(exitCode, err)
		},
	}
	proc, err := a.api.SpawnProcess(spec)
	if err != nil {
		return err
	}
	a.proc = proc
	a.initialized = false
	a.initSent = false
	a.caps = map[string]any{}
	return nil
}

func (a *acpAdapter) ensureInitializeLocked() error {
	if err := a.ensureProcessLocked(); err != nil {
		return err
	}
	if a.initialized || a.initSent {
		return nil
	}
	id := a.nextID
	a.nextID++
	params := map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": true, "writeTextFile": true},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "loomos", "version": "0.1.0"},
	}
	a.pending[strconv.FormatInt(id, 10)] = &pendingCall{method: "initialize"}
	a.initSent = true
	if err := a.writeRPCLocked(map[string]any{"jsonrpc": "2.0", "id": id, "method": "initialize", "params": params}); err != nil {
		a.initSent = false
		return err
	}
	return nil
}

func (a *acpAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ref := copyMap(req.BackendRef)
	session := &acpSession{
		loomosID: req.SessionID,
		cwd:      req.CWD,
		sink:     req.Sink,
		backend:  ref,
		options:  copyStringMap(req.Options),
	}
	a.sessions[req.SessionID] = session
	if err := a.ensureInitializeLocked(); err != nil {
		return pluginapi.AgentOpenResult{}, err
	}
	// If the process is already initialized, start this session immediately.
	if a.initialized {
		a.startSessionLocked(session)
	}
	return pluginapi.AgentOpenResult{
		BackendRef: copyMap(ref),
		Options:    a.desc.Options,
		Title:      a.profile.DisplayName,
	}, nil
}

func (a *acpAdapter) startSessionLocked(session *acpSession) {
	if session.opened {
		return
	}
	session.opened = true
	id := a.nextID
	a.nextID++
	key := strconv.FormatInt(id, 10)
	p := &pendingCall{session: session.loomosID}
	a.pending[key] = p
	existingID := stringValue(session.backend, "session_id")
	if existingID != "" && (a.supportsLoad() || a.supportsResume()) {
		method := "session/load"
		if !a.supportsLoad() && a.supportsResume() {
			method = "session/resume"
		}
		p.method = method
		params := map[string]any{
			"sessionId":  existingID,
			"cwd":        session.cwd,
			"mcpServers": []any{},
		}
		if err := a.writeRPCLocked(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
			delete(a.pending, key)
			session.opened = false
			a.emitErrorLocked(session, "ACP "+method+" failed: "+err.Error())
		}
		return
	}
	p.method = "session/new"
	params := map[string]any{
		"cwd":        session.cwd,
		"mcpServers": []any{},
	}
	if err := a.writeRPCLocked(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/new", "params": params}); err != nil {
		delete(a.pending, key)
		session.opened = false
		a.emitErrorLocked(session, "ACP session/new failed: "+err.Error())
	}
}

func (a *acpAdapter) supportsResume() bool {
	if a.caps == nil {
		return false
	}
	if sc, ok := a.caps["sessionCapabilities"].(map[string]any); ok {
		if v, ok := sc["resume"].(bool); ok && v {
			return true
		}
	}
	if agentCaps, ok := a.caps["agentCapabilities"].(map[string]any); ok {
		if sc, ok := agentCaps["sessionCapabilities"].(map[string]any); ok {
			if v, ok := sc["resume"].(bool); ok && v {
				return true
			}
		}
	}
	return false
}

func (a *acpAdapter) supportsLoad() bool {
	if a.caps == nil {
		return false
	}
	agentCaps, _ := a.caps["agentCapabilities"].(map[string]any)
	if load, ok := agentCaps["loadSession"].(bool); ok && load {
		return true
	}
	if load, ok := a.caps["loadSession"].(bool); ok && load {
		return true
	}
	return false
}

func (a *acpAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	session := a.sessions[req.SessionID]
	if session == nil {
		return fmt.Errorf("ACP session %s is not open", req.SessionID)
	}
	session.turnID = req.TurnID
	if !session.ready {
		if err := a.ensureInitializeLocked(); err != nil {
			return err
		}
		if a.initialized && !session.opened {
			a.startSessionLocked(session)
		}
		session.queued = append(session.queued, queuedPrompt{turnID: req.TurnID, text: req.Text, mode: req.Mode, meta: req.Meta})
		return nil
	}
	return a.sendPromptLocked(session, queuedPrompt{turnID: req.TurnID, text: req.Text, mode: req.Mode, meta: req.Meta})
}

func (a *acpAdapter) sendPromptLocked(session *acpSession, prompt queuedPrompt) error {
	id := a.nextID
	a.nextID++
	key := strconv.FormatInt(id, 10)
	blockID := prompt.turnID + ":text"
	a.pending[key] = &pendingCall{method: "session/prompt", session: session.loomosID, turnID: prompt.turnID, blockID: blockID}
	params := map[string]any{
		"sessionId": session.acpID,
		"prompt": []any{
			map[string]any{"type": "text", "text": prompt.text},
		},
	}
	if err := a.writeRPCLocked(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/prompt", "params": params}); err != nil {
		delete(a.pending, key)
		a.emitErrorLocked(session, "ACP prompt failed: "+err.Error())
		return err
	}
	return nil
}

func (a *acpAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	session := a.sessions[sessionID]
	if session == nil || session.acpID == "" {
		return nil
	}
	params := map[string]any{"sessionId": session.acpID}
	return a.writeRPCLocked(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": params})
}

func (a *acpAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	pending := a.interactions[reply.RequestID]
	if pending == nil {
		return nil
	}
	delete(a.interactions, reply.RequestID)
	var result map[string]any
	if reply.Cancelled {
		result = map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}
	} else {
		optionID := reply.OptionID
		if mapped, ok := pending.options[optionID]; ok {
			optionID = mapped
		}
		outcome := map[string]any{"outcome": "selected"}
		if optionID != "" {
			outcome["optionId"] = optionID
		}
		result = map[string]any{"outcome": outcome}
	}
	return a.writeRPCLocked(map[string]any{"jsonrpc": "2.0", "id": pending.rawID, "result": result})
}

func (a *acpAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	session := a.sessions[sessionID]
	if session == nil || session.acpID == "" {
		return nil
	}
	if session.options == nil {
		session.options = map[string]string{}
	}
	session.options[optionID] = value
	id := a.nextID
	a.nextID++
	key := strconv.FormatInt(id, 10)
	if optionID == "mode" {
		a.pending[key] = &pendingCall{method: "session/set_mode", session: session.loomosID}
		return a.writeRPCLocked(map[string]any{
			"jsonrpc": "2.0", "id": id, "method": "session/set_mode",
			"params": map[string]any{"sessionId": session.acpID, "modeId": value},
		})
	}
	a.pending[key] = &pendingCall{method: "session/set_config_option", session: session.loomosID}
	return a.writeRPCLocked(map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "session/set_config_option",
		"params": map[string]any{"sessionId": session.acpID, "configId": optionID, "value": value},
	})
}

func (a *acpAdapter) CloseSession(ctx context.Context, sessionID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	session := a.sessions[sessionID]
	if session != nil {
		delete(a.sessions, sessionID)
		if session.acpID != "" {
			delete(a.byACP, session.acpID)
		}
	}
	if len(a.sessions) == 0 && a.proc != nil {
		proc := a.proc
		a.proc = nil
		a.initialized = false
		a.initSent = false
		go func() { _ = proc.Close() }()
	}
	return nil
}

func (a *acpAdapter) writeRPCLocked(msg map[string]any) error {
	if a.proc == nil {
		return fmt.Errorf("ACP process is not running")
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return a.proc.WriteLine(string(data))
}

func (a *acpAdapter) emitErrorLocked(session *acpSession, message string) {
	if session == nil || session.sink == nil {
		return
	}
	session.sink.Emit([]pluginapi.AgentEvent{{
		Type:      "error",
		SessionID: session.loomosID,
		TurnID:    session.turnID,
		Payload:   map[string]any{"message": message, "code": "acp_error"},
	}})
}

func (a *acpAdapter) handleExit(code int, err error) {
	a.mu.Lock()
	a.proc = nil
	a.initialized = false
	a.initSent = false
	sessions := make([]*acpSession, 0, len(a.sessions))
	for _, s := range a.sessions {
		s.ready = false
		s.opened = false
		sessions = append(sessions, s)
	}
	a.mu.Unlock()
	for _, s := range sessions {
		a.mu.Lock()
		a.emitErrorLocked(s, fmt.Sprintf("ACP process exited (%d): %v", code, err))
		a.mu.Unlock()
	}
}

func (a *acpAdapter) handleLines(lines []string) {
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		a.handleMessage(msg)
	}
}

func rawIDKey(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if unquoted, err := strconv.Unquote(s); err == nil {
		return unquoted
	}
	return s
}

func (a *acpAdapter) handleMessage(msg rpcMessage) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if msg.Method != "" {
		if len(msg.ID) > 0 && string(msg.ID) != "null" {
			a.handleReverseRequestLocked(msg)
			return
		}
		a.handleNotificationLocked(msg)
		return
	}
	key := rawIDKey(msg.ID)
	pending := a.pending[key]
	delete(a.pending, key)
	session := a.sessionByLoomosLocked("")
	if pending != nil && pending.session != "" {
		session = a.sessions[pending.session]
	}
	if msg.Error != nil {
		if session != nil {
			a.emitErrorLocked(session, msg.Error.Message)
		}
		if pending != nil && (pending.method == "initialize") {
			a.initSent = false
		}
		return
	}
	if pending == nil {
		return
	}
	switch pending.method {
	case "initialize":
		a.initialized = true
		a.initSent = false
		a.caps = map[string]any{}
		if len(msg.Result) > 0 {
			_ = json.Unmarshal(msg.Result, &a.caps)
		}
		for _, s := range a.sessions {
			if !s.opened {
				a.startSessionLocked(s)
			}
		}
	case "session/new":
		var res struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(msg.Result, &res)
		if session != nil && res.SessionID != "" {
			session.acpID = res.SessionID
			a.byACP[res.SessionID] = session
			session.ready = true
			a.flushQueuedLocked(session)
		}
	case "session/load", "session/resume":
		if session != nil {
			if session.acpID == "" {
				session.acpID = stringValue(session.backend, "session_id")
			}
			if session.acpID != "" {
				a.byACP[session.acpID] = session
				session.ready = true
				a.flushQueuedLocked(session)
			}
		}
	case "session/prompt":
		if session != nil {
			if len(msg.Result) > 0 {
				var res map[string]any
				if json.Unmarshal(msg.Result, &res) == nil {
					if usage, ok := res["usage"].(map[string]any); ok {
						session.sink.Emit([]pluginapi.AgentEvent{{
							Type: "metrics", SessionID: session.loomosID, TurnID: pending.turnID,
							Payload: map[string]any{
								"input_tokens":  numberValue(usage, "inputTokens", "input_tokens"),
								"output_tokens": numberValue(usage, "outputTokens", "output_tokens"),
								"cached_tokens": numberValue(usage, "cachedReadTokens", "cached_tokens"),
							},
						}})
					}
				}
			}
			session.sink.Emit([]pluginapi.AgentEvent{{
				Type: "turn_done", SessionID: session.loomosID, TurnID: pending.turnID,
				Payload: map[string]any{"reason": "stop"},
			}})
			session.turnID = ""
		}
	}
}

func (a *acpAdapter) sessionByLoomosLocked(id string) *acpSession {
	if id == "" {
		return nil
	}
	return a.sessions[id]
}

func (a *acpAdapter) flushQueuedLocked(session *acpSession) {
	if session == nil {
		return
	}
	session.sink.UpdateBackendRef(session.loomosID, map[string]any{
		"session_id": session.acpID,
		"profile":    a.profile.ID,
	})
	if session.options != nil && len(session.options) > 0 {
		opts := make([]pluginapi.AgentOption, 0, len(session.options))
		for k, v := range session.options {
			opts = append(opts, pluginapi.AgentOption{ID: k, Label: k, Value: v, Category: "custom"})
		}
		session.sink.UpdateOptions(session.loomosID, opts)
	}
	queued := session.queued
	session.queued = nil
	for _, q := range queued {
		_ = a.sendPromptLocked(session, q)
	}
}

func (a *acpAdapter) handleNotificationLocked(msg rpcMessage) {
	if msg.Method != "session/update" {
		return
	}
	var params struct {
		SessionID string         `json:"sessionId"`
		Update    map[string]any `json:"update"`
	}
	if err := json.Unmarshal(msg.Params, &params); err != nil {
		return
	}
	session := a.byACP[params.SessionID]
	if session == nil {
		return
	}
	a.processUpdateLocked(session, params.Update)
}

func (a *acpAdapter) processUpdateLocked(session *acpSession, update map[string]any) {
	if update == nil || session.sink == nil {
		return
	}
	kind := stringValue(update, "sessionUpdate")
	turnID := session.turnID
	switch kind {
	case "agent_message_chunk":
		text := contentText(update["content"])
		if text != "" {
			session.sink.EmitTextDelta(session.loomosID, turnID, turnID+":text", "assistant", text)
		}
	case "agent_thought_chunk":
		text := contentText(update["content"])
		if text != "" {
			session.sink.EmitThoughtDelta(session.loomosID, turnID, turnID+":thought", text)
		}
	case "tool_call", "tool_call_update":
		callID := stringValue(update, "toolCallId")
		if callID == "" {
			callID = stringValue(update, "tool_call_id")
		}
		status := stringValue(update, "status")
		if status == "" {
			status = "running"
		}
		payload := map[string]any{
			"call_id":  callID,
			"name":     stringValue(update, "title"),
			"category": stringValue(update, "kind"),
			"status":   status,
			"args":     update["rawInput"],
		}
		if out := contentText(update["content"]); out != "" {
			payload["output"] = out
		}
		if diff := contentDiff(update["content"]); diff != "" {
			payload["diff"] = diff
		}
		evType := "tool_call"
		if kind == "tool_call_update" {
			evType = "tool_call_update"
		}
		session.sink.Emit([]pluginapi.AgentEvent{{
			Type: evType, SessionID: session.loomosID, TurnID: turnID, BlockID: callID, Payload: payload,
		}})
	case "plan":
		entries, _ := update["entries"].([]any)
		steps := make([]any, 0, len(entries))
		for i, raw := range entries {
			entry, _ := raw.(map[string]any)
			title := stringValue(entry, "content")
			status := stringValue(entry, "status")
			if status == "" {
				status = "pending"
			}
			steps = append(steps, map[string]any{
				"id":     fmt.Sprintf("step-%d", i+1),
				"title":  title,
				"status": status,
			})
		}
		session.sink.Emit([]pluginapi.AgentEvent{{
			Type: "plan", SessionID: session.loomosID, TurnID: turnID, Payload: map[string]any{"steps": steps},
		}})
	default:
		if kind == "" {
			return
		}
		session.sink.Emit([]pluginapi.AgentEvent{{
			Type: "ext", SessionID: session.loomosID, TurnID: turnID, BlockID: turnID + ":" + kind,
			Payload: map[string]any{"ext_type": "ext.acp." + kind, "payload": update},
		}})
	}
}

func (a *acpAdapter) handleReverseRequestLocked(msg rpcMessage) {
	switch msg.Method {
	case "session/request_permission":
		var params struct {
			SessionID string           `json:"sessionId"`
			ToolCall  map[string]any   `json:"toolCall"`
			Options   []map[string]any `json:"options"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			a.writeErrorResponseLocked(msg.ID, -32602, "invalid params")
			return
		}
		session := a.byACP[params.SessionID]
		if session == nil {
			a.writeErrorResponseLocked(msg.ID, -32000, "unknown session")
			return
		}
		requestID := "acp-perm-" + rawIDKey(msg.ID)
		options := make([]any, 0, len(params.Options))
		optionMap := map[string]string{}
		for _, opt := range params.Options {
			optionID := stringValue(opt, "optionId")
			name := stringValue(opt, "name")
			if name == "" {
				name = optionID
			}
			optionMap[optionID] = optionID
			options = append(options, map[string]any{
				"id":        optionID,
				"option_id": optionID,
				"label":     name,
				"kind":      stringValue(opt, "kind"),
			})
		}
		a.interactions[requestID] = &pendingInteraction{
			acpSessionID: params.SessionID,
			rawID:        append(json.RawMessage(nil), msg.ID...),
			options:      optionMap,
		}
		title := "Permission required"
		if t := stringValue(params.ToolCall, "title"); t != "" {
			title = "Allow tool: " + t
		}
		session.sink.Emit([]pluginapi.AgentEvent{{
			Type: "interaction", SessionID: session.loomosID, TurnID: session.turnID, BlockID: requestID,
			Payload: map[string]any{
				"request_id": requestID,
				"kind":       "permission",
				"title":      title,
				"detail":     stringValue(params.ToolCall, "kind"),
				"options":    options,
			},
		}})
	case "fs/read_text_file":
		var params struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.Path == "" {
			a.writeErrorResponseLocked(msg.ID, -32602, "invalid params")
			return
		}
		data, err := os.ReadFile(params.Path)
		if err != nil {
			a.writeErrorResponseLocked(msg.ID, -32000, err.Error())
			return
		}
		a.writeResultLocked(msg.ID, map[string]any{"content": string(data)})
	case "fs/write_text_file":
		var params struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.Path == "" {
			a.writeErrorResponseLocked(msg.ID, -32602, "invalid params")
			return
		}
		if err := os.WriteFile(params.Path, []byte(params.Content), 0o644); err != nil {
			a.writeErrorResponseLocked(msg.ID, -32000, err.Error())
			return
		}
		a.writeResultLocked(msg.ID, map[string]any{})
	default:
		a.writeErrorResponseLocked(msg.ID, -32601, "method not found: "+msg.Method)
	}
}

func (a *acpAdapter) writeResultLocked(id json.RawMessage, result any) {
	_ = a.writeRPCLocked(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (a *acpAdapter) writeErrorResponseLocked(id json.RawMessage, code int, message string) {
	_ = a.writeRPCLocked(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message},
	})
}

func stringValue(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			if s, ok := v.(string); ok {
				return s
			}
			return fmt.Sprint(v)
		}
	}
	return ""
}

func numberValue(m map[string]any, keys ...string) int64 {
	if m == nil {
		return 0
	}
	for _, key := range keys {
		if v, ok := m[key]; ok {
			switch n := v.(type) {
			case float64:
				return int64(n)
			case int64:
				return n
			case int:
				return int64(n)
			}
		}
	}
	return 0
}

func contentText(content any) string {
	switch c := content.(type) {
	case map[string]any:
		if t := stringValue(c, "text", "content"); t != "" {
			return t
		}
		if nested, ok := c["content"]; ok {
			return contentText(nested)
		}
	case []any:
		var b strings.Builder
		for _, item := range c {
			t := contentText(item)
			if t != "" {
				b.WriteString(t)
			}
		}
		return b.String()
	}
	return ""
}

func contentDiff(content any) string {
	list, ok := content.([]any)
	if !ok {
		if m, ok := content.(map[string]any); ok {
			return stringValue(m, "diff", "newText")
		}
		return ""
	}
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if stringValue(m, "type") == "diff" {
			return stringValue(m, "diff", "newText", "path")
		}
	}
	return ""
}

func copyMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func copyStringMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

var _ = uidesc.TypeColumn
