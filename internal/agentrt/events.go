package agentrt

import (
	"context"
	"fmt"
	"strings"
	"time"

	"loomos/internal/pluginapi"
)

type interactionPolicyCall struct {
	sessionID string
	req       pluginapi.InteractionRequest
}

func normalizeEventType(t string) string {
	return strings.ToLower(strings.TrimSpace(t))
}

func isImmediateEvent(t string) bool {
	switch normalizeEventType(t) {
	case "interaction", "interaction_request", "interaction_update", "interaction_resolved",
		"plan", "metrics", "status", "error", "ext", "turn_done", "tool_call", "tool_call_update", "tool_output",
		"queue", "session_info", "commands", "editor_text", "session_tree", "fork_messages":
		return true
	}
	return false
}

func isDiscreteEvent(t string) bool {
	switch normalizeEventType(t) {
	case "tool_call", "plan", "metrics", "error", "ext", "turn_done":
		return true
	}
	return false
}

func payloadString(p map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := p[key]; ok && v != nil {
			if s, ok := v.(string); ok {
				return s
			}
			return fmt.Sprint(v)
		}
	}
	return ""
}

func payloadBool(p map[string]any, keys ...string) bool {
	for _, key := range keys {
		if v, ok := p[key]; ok {
			switch b := v.(type) {
			case bool:
				return b
			case string:
				return strings.EqualFold(b, "true") || b == "1"
			}
		}
	}
	return false
}

func payloadInt64(p map[string]any, keys ...string) (int64, bool) {
	for _, key := range keys {
		if v, ok := p[key]; ok && v != nil {
			switch n := v.(type) {
			case int:
				return int64(n), true
			case int32:
				return int64(n), true
			case int64:
				return n, true
			case float32:
				return int64(n), true
			case float64:
				return int64(n), true
			case uint:
				return int64(n), true
			case uint64:
				return int64(n), true
			}
		}
	}
	return 0, false
}

func (st *sessionState) nextBlockSeqLocked(prefix string) string {
	if st.turnID != "" {
		return prefix + ":" + st.turnID
	}
	return prefix
}

func (r *Runtime) applyEventLocked(st *sessionState, ev pluginapi.AgentEvent, live bool) *interactionPolicyCall {
	typ := normalizeEventType(ev.Type)
	p := ev.Payload
	if p == nil {
		p = map[string]any{}
	}
	if ev.TurnID != "" {
		st.turnID = ev.TurnID
	}
	switch typ {
	case "text_delta", "text", "text_done":
		role := payloadString(p, "role")
		if role == "" {
			role = "assistant"
		}
		blockID := ev.BlockID
		if blockID == "" {
			blockID = payloadString(p, "block_id", "blockId")
		}
		b := st.ensureTextBlockLocked("text", blockID, role)
		delta := payloadString(p, "delta", "text")
		b.appendText(delta)
		if typ == "text_done" || payloadBool(p, "done") {
			b.done = true
		}
	case "thought_delta", "thought", "thought_done", "thinking_delta":
		blockID := ev.BlockID
		if blockID == "" {
			blockID = payloadString(p, "block_id", "blockId")
		}
		b := st.ensureTextBlockLocked("thought", blockID, "")
		delta := payloadString(p, "delta", "text")
		b.appendText(delta)
		if d, ok := payloadInt64(p, "duration_ms", "durationMs"); ok {
			b.durationMS = d
		}
		if d, ok := p["collapsed"].(bool); ok {
			b.collapsed = d
		}
		if typ == "thought_done" || payloadBool(p, "done") {
			b.done = true
		}
	case "tool_call", "tool_call_update", "tool_output":
		callID := payloadString(p, "call_id", "callId", "tool_call_id", "id")
		if callID == "" {
			callID = ev.BlockID
		}
		if callID == "" {
			callID = st.nextBlockSeqLocked("tool")
		}
		blockID := ev.BlockID
		if blockID == "" {
			blockID = callID
		}
		key := "tool:" + callID
		b := st.ensureBlockLocked(key, "tool_call", blockID)
		b.callID = callID
		b.category = firstNonEmpty(payloadString(p, "category", "kind"), b.category)
		if name := payloadString(p, "name", "title", "tool_name"); name != "" {
			b.name = name
		}
		if status := payloadString(p, "status", "state"); status != "" {
			b.toolStatus = status
		} else if b.toolStatus == "" {
			b.toolStatus = "running"
		}
		if payloadBool(p, "is_error", "isError") {
			b.toolStatus = "error"
		}
		if args, ok := p["args"]; ok {
			b.args = args
		} else if args, ok := p["arguments"]; ok {
			b.args = args
		}
		if diff, ok := p["diff"]; ok {
			b.diff = diff
		}
		if out := payloadString(p, "output", "content", "result"); out != "" || p["output"] != nil {
			appendMode := payloadBool(p, "append")
			r.applyToolOutputLocked(st.rec.ID, b, out, appendMode)
		} else if delta := payloadString(p, "output_delta", "delta"); delta != "" {
			r.applyToolOutputLocked(st.rec.ID, b, delta, true)
		} else if prev := payloadString(p, "output_preview", "preview"); prev != "" {
			b.outputPreview = prev
		}
		if b.outputBytes == 0 && b.outputPreview != "" {
			b.outputBytes = int64(len(b.outputPreview))
			b.totalLines = countContentLines(b.outputPreview)
		}
		if typ == "tool_call" && payloadBool(p, "done") {
			b.toolStatus = "done"
		}
	case "interaction", "interaction_request", "interaction_update", "interaction_resolved":
		requestID := payloadString(p, "request_id", "requestId", "id")
		if requestID == "" {
			requestID = ev.BlockID
		}
		if requestID == "" {
			requestID = st.nextBlockSeqLocked("interaction")
		}
		key := interactionBlockKey(requestID)
		b := st.ensureBlockLocked(key, "interaction", requestID)
		b.requestID = requestID
		b.interactionKind = firstNonEmpty(payloadString(p, "kind", "interaction_kind"), b.interactionKind, "permission")
		b.title = firstNonEmpty(payloadString(p, "title", "message"), b.title)
		b.detail = firstNonEmpty(payloadString(p, "detail", "description", "body"), b.detail)
		if b.interactionKind == "input" || b.interactionKind == "editor" {
			if b.title == "" {
				b.title = "Input requested"
			}
		}
		if rawOpts, ok := p["options"]; ok {
			b.options = normalizeInteractionOptions(rawOpts)
		}
		status := payloadString(p, "status", "state")
		if status == "" && b.interactionStatus == "" {
			status = "pending"
		}
		if status != "" {
			b.interactionStatus = status
		}
		if res := payloadString(p, "resolution", "selected_option", "option_id"); res != "" {
			b.resolution = res
		}
		if b.interactionStatus == "pending" && typ != "interaction_resolved" {
			st.status = "waiting_interaction"
			st.rec.Status = "waiting_interaction"
			req := pluginapi.InteractionRequest{
				SessionID: st.rec.ID,
				RequestID: b.requestID,
				Kind:      b.interactionKind,
				Title:     b.title,
				Detail:    b.detail,
				Options:   interactionOptions(b.options),
			}
			st.rec.UpdatedAt = time.Now().UTC()
			return &interactionPolicyCall{sessionID: st.rec.ID, req: req}
		}
	case "plan":
		steps := normalizeSteps(p["steps"])
		if steps == nil {
			steps = []any{}
		}
		st.planSteps = steps
		key := "plan:" + st.turnID
		b := st.blockByID[key]
		if b == nil {
			b = &block{kind: "plan", blockID: "plan-" + st.turnID, collapsed: true}
			st.blocks = append(st.blocks, b)
			st.blockByID[key] = b
		}
		b.steps = steps
	case "metrics":
		model := payloadString(p, "model")
		mode := payloadString(p, "mode")
		in, _ := payloadInt64(p, "input_tokens", "inputTokens", "input")
		out, _ := payloadInt64(p, "output_tokens", "outputTokens", "output")
		cached, _ := payloadInt64(p, "cached_tokens", "cachedTokens", "cacheRead")
		cacheWrite, _ := payloadInt64(p, "cache_write", "cacheWrite")
		totalTokens, _ := payloadInt64(p, "total_tokens", "totalTokens")
		latency, _ := payloadInt64(p, "latency_ms", "latencyMs")
		ctxUsed, _ := payloadInt64(p, "context_used", "contextUsed")
		ctxMax, _ := payloadInt64(p, "context_max", "contextMax")
		cost, hasCost := payloadFloat(p, "cost_total", "costTotal", "cost")
		key := "metrics:" + st.turnID
		b := st.blockByID[key]
		if b == nil {
			b = &block{kind: "metrics", blockID: "metrics-" + st.turnID, metrics: map[string]any{}}
			st.blocks = append(st.blocks, b)
			st.blockByID[key] = b
		}
		if b.metrics == nil {
			b.metrics = map[string]any{}
		}
		prevIn, _ := payloadInt64(b.metrics, "input_tokens")
		prevOut, _ := payloadInt64(b.metrics, "output_tokens")
		prevCached, _ := payloadInt64(b.metrics, "cached_tokens")
		b.metrics["input_tokens"] = in
		b.metrics["output_tokens"] = out
		b.metrics["cached_tokens"] = cached
		if model != "" {
			b.metrics["model"] = model
		}
		if mode != "" {
			b.metrics["mode"] = mode
		}
		if latency > 0 {
			b.metrics["latency_ms"] = latency
		}
		if ctxUsed > 0 {
			b.metrics["context_used"] = ctxUsed
		}
		if ctxMax > 0 {
			b.metrics["context_max"] = ctxMax
		}
		if cacheWrite > 0 {
			b.metrics["cache_write"] = cacheWrite
		}
		if totalTokens > 0 {
			b.metrics["total_tokens"] = totalTokens
		}
		if hasCost {
			b.metrics["cost"] = cost
		}
		for _, key := range []string{"user_messages", "assistant_messages", "tool_calls", "total_messages", "context_percent", "cache_percent"} {
			if v, ok := payloadInt64(p, key); ok {
				b.metrics[key] = v
			}
		}
		if in > prevIn {
			st.rec.MetricsTotal.InputTokens += in - prevIn
		}
		if out > prevOut {
			st.rec.MetricsTotal.OutputTokens += out - prevOut
		}
		if cached > prevCached {
			st.rec.MetricsTotal.CachedTokens += cached - prevCached
		}
		next := map[string]any{}
		for k, v := range st.metrics {
			next[k] = v
		}
		next["model"] = firstNonEmpty(model, payloadString(st.metrics, "model"))
		next["mode"] = firstNonEmpty(mode, payloadString(st.metrics, "mode"))
		next["input_tokens"] = in
		next["output_tokens"] = out
		next["cached_tokens"] = cached
		if latency > 0 || next["latency_ms"] == nil {
			next["latency_ms"] = latency
		}
		if ctxUsed > 0 {
			next["context_used"] = ctxUsed
		}
		if ctxMax > 0 {
			next["context_max"] = ctxMax
		}
		if cacheWrite > 0 {
			next["cache_write"] = cacheWrite
		}
		if totalTokens > 0 {
			next["total_tokens"] = totalTokens
		} else if in+out+cached > 0 {
			next["total_tokens"] = in + out + cached
		}
		if hasCost {
			next["cost"] = cost
		}
		for _, key := range []string{"user_messages", "assistant_messages", "tool_calls", "total_messages", "context_percent", "cache_percent"} {
			if v, ok := payloadInt64(p, key); ok {
				next[key] = v
			}
		}
		next["total_input_tokens"] = st.rec.MetricsTotal.InputTokens
		next["total_output_tokens"] = st.rec.MetricsTotal.OutputTokens
		next["total_cached_tokens"] = st.rec.MetricsTotal.CachedTokens
		next["turns"] = st.rec.MetricsTotal.Turns
		st.metrics = next
	case "status":
		state := payloadString(p, "state", "status")
		if state != "" {
			st.status = state
			st.rec.Status = state
		}
		if tid := payloadString(p, "turn_id", "turnId"); tid != "" {
			st.turnID = tid
		}
		if msg := payloadString(p, "message"); msg != "" && st.status == "error" {
			b := st.ensureBlockLocked("error:"+st.nextBlockSeqLocked("status"), "error", "error-"+st.nextBlockSeqLocked("status"))
			b.message = msg
			b.code = payloadString(p, "code")
		}
	case "error":
		message := firstNonEmpty(payloadString(p, "message", "error", "text"), "agent error")
		code := payloadString(p, "code")
		blockID := ev.BlockID
		if blockID == "" {
			blockID = st.nextBlockSeqLocked("error")
		}
		b := st.ensureBlockLocked("error:"+blockID, "error", blockID)
		b.message = message
		b.code = code
		b.state = "error"
		st.status = "error"
		st.rec.Status = "error"
		if msg := payloadString(p, "state"); msg != "" && msg != "error" {
			// keep error status
		}
	case "commands":
		st.slashCommands = mergeSlashCommands(p["commands"])
		return nil
	case "editor_text":
		if live && r.host != nil {
			if text := payloadString(p, "text"); text != "" {
				r.host.SetSignalValueIfExists("agent.draft", text)
			}
		}
		return nil
	case "session_tree":
		st.tree = p["tree"]
		return nil
	case "fork_messages":
		return nil
	case "ext":
		extType := payloadString(p, "ext_type", "extType", "type")
		if extType == "" {
			extType = ev.BlockID
		}
		if extType == "" {
			extType = "ext.unknown"
		}
		var payload any
		if raw, ok := p["payload"]; ok {
			payload = raw
		} else if raw, ok := p["payload_json"]; ok {
			payload = raw
		} else {
			payload = p
		}
		if payloadBool(p, "hidden") {
			return nil
		}
		if pm, ok := payload.(map[string]any); ok && payloadBool(pm, "hidden") {
			return nil
		}
		blockID := ev.BlockID
		if blockID == "" {
			blockID = extType
		}
		key := "ext:" + blockID
		b := st.ensureBlockLocked(key, "ext", blockID)
		b.extType = extType
		b.payload = payload
		if pm, ok := payload.(map[string]any); ok {
			if inline, _ := pm["inline"].(bool); inline {
				b.inline = true
				b.collapsed = false
			}
		}
	case "turn_done":
		st.status = "idle"
		st.rec.Status = "idle"
		turnID := ev.TurnID
		if turnID == "" {
			turnID = st.turnID
		}
		for _, b := range st.blocks {
			if b.kind == "text" || b.kind == "thought" {
				b.done = true
			}
		}
		if turnID != "" && !st.turnSeen[turnID] {
			st.turnSeen[turnID] = true
			st.rec.MetricsTotal.Turns++
		}
		if st.metrics == nil {
			st.metrics = map[string]any{}
		}
		st.metrics["turns"] = st.rec.MetricsTotal.Turns
		st.metrics["total_input_tokens"] = st.rec.MetricsTotal.InputTokens
		st.metrics["total_output_tokens"] = st.rec.MetricsTotal.OutputTokens
		st.metrics["total_cached_tokens"] = st.rec.MetricsTotal.CachedTokens
	case "queue":
		st.queue = map[string]any{
			"steering": normalizeStringList(p["steering"]),
			"followUp": normalizeStringList(p["followUp"]),
		}
	case "session_info":
		title := firstNonEmpty(payloadString(p, "title", "name", "session_name"))
		if title != "" {
			st.rec.Title = title
		}
	case "cancel_done":
		st.status = "idle"
		st.rec.Status = "idle"
	}
	// Replaying persisted history must not overwrite the stored last-updated
	// timestamp, otherwise every loaded session appears updated "now".
	if live {
		st.rec.UpdatedAt = time.Now().UTC()
	}
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func normalizeInteractionOptions(raw any) []map[string]any {
	var out []map[string]any
	switch list := raw.(type) {
	case []any:
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				out = append(out, normalizeOptionMap(m))
			} else if s, ok := item.(string); ok {
				out = append(out, map[string]any{"id": s, "label": s, "option_id": s})
			}
		}
	case []map[string]any:
		for _, m := range list {
			out = append(out, normalizeOptionMap(m))
		}
	case []string:
		for _, s := range list {
			out = append(out, map[string]any{"id": s, "label": s, "option_id": s})
		}
	}
	return out
}

func normalizeOptionMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+3)
	for k, v := range m {
		out[k] = v
	}
	id := firstNonEmpty(payloadString(out, "option_id", "optionId", "id", "value"))
	label := firstNonEmpty(payloadString(out, "label", "name", "title"), id)
	if id != "" {
		out["id"] = id
		out["option_id"] = id
	}
	if label != "" {
		out["label"] = label
	}
	if _, ok := out["kind"]; !ok {
		out["kind"] = "option"
	}
	return out
}

func interactionOptions(maps []map[string]any) []pluginapi.InteractionOption {
	out := make([]pluginapi.InteractionOption, 0, len(maps))
	for _, m := range maps {
		out = append(out, pluginapi.InteractionOption{
			ID:          payloadString(m, "id", "option_id", "optionId"),
			Label:       payloadString(m, "label", "name"),
			Kind:        payloadString(m, "kind"),
			Description: payloadString(m, "description", "detail"),
		})
	}
	return out
}

func normalizeSteps(raw any) []any {
	switch list := raw.(type) {
	case []any:
		out := make([]any, 0, len(list))
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				cp := make(map[string]any, len(m)+2)
				for k, v := range m {
					cp[k] = v
				}
				if _, ok := cp["id"]; !ok {
					cp["id"] = fmt.Sprint(len(out) + 1)
				}
				if _, ok := cp["title"]; !ok {
					if step, ok := cp["step"]; ok {
						cp["title"] = step
					}
				}
				if _, ok := cp["status"]; !ok {
					cp["status"] = "pending"
				}
				out = append(out, cp)
			} else {
				out = append(out, map[string]any{"id": fmt.Sprint(len(out) + 1), "title": fmt.Sprint(item), "status": "pending"})
			}
		}
		return out
	case []map[string]any:
		converted := make([]any, len(list))
		for i := range list {
			converted[i] = list[i]
		}
		return normalizeSteps(converted)
	case []string:
		out := make([]any, 0, len(list))
		for i, s := range list {
			out = append(out, map[string]any{"id": fmt.Sprint(i + 1), "title": s, "status": "pending"})
		}
		return out
	}
	return nil
}

// applyIncomingEvent persists and applies one live event. It returns whether an
// immediate projection flush is needed, plus any policy interaction request.
func (r *Runtime) applyIncomingEvent(st *sessionState, ev pluginapi.AgentEvent) (bool, *interactionPolicyCall) {
	st.mu.Lock()
	if ev.SessionID == "" {
		ev.SessionID = st.rec.ID
	}
	if ev.TurnID == "" {
		ev.TurnID = st.turnID
	}
	st.pending = append(st.pending, ev)
	policy := r.applyEventLocked(st, ev, true)
	sessionID := st.rec.ID
	st.mu.Unlock()
	if normalizeEventType(ev.Type) == "fork_messages" && r.host != nil && sessionID == r.ActiveSessionID() {
		r.host.Emit("session.fork_messages", map[string]any{
			"session_id": sessionID,
			"items":      forkMessageRows(ev.Payload["messages"]),
		})
	}
	return isImmediateEvent(ev.Type), policy
}

func forkMessageRows(raw any) []any {
	list, _ := raw.([]any)
	out := make([]any, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		entryID, _ := m["entryId"].(string)
		if entryID == "" {
			entryID, _ = m["entry_id"].(string)
		}
		if entryID == "" {
			entryID, _ = m["id"].(string)
		}
		text, _ := m["text"].(string)
		if entryID == "" || strings.TrimSpace(text) == "" {
			continue
		}
		label := strings.TrimSpace(text)
		if idx := strings.IndexByte(label, '\n'); idx >= 0 {
			label = label[:idx]
		}
		if len(label) > 96 {
			label = label[:96] + "…"
		}
		out = append(out, map[string]any{
			"kind":        "fork",
			"id":          entryID,
			"entry_id":    entryID,
			"label":       label,
			"description": strings.TrimSpace(text),
			"search_text": strings.ToLower(label + " " + text),
		})
	}
	return out
}

func (r *Runtime) replayEventLocked(st *sessionState, ev pluginapi.AgentEvent) {
	_ = r.applyEventLocked(st, ev, false)
}

func (r *Runtime) scheduleInteractionPolicy(call *interactionPolicyCall) {
	if call == nil || r.host == nil || r.isClosed() {
		return
	}
	r.evtWG.Add(1)
	go func() {
		defer r.evtWG.Done()
		r.runInteractionPolicy(call)
	}()
}

func (r *Runtime) runInteractionPolicy(call *interactionPolicyCall) {
	if call == nil || r.host == nil {
		return
	}
	ctx := context.Background()
	for _, mw := range r.host.AgentMiddlewares() {
		if mw.OnInteraction == nil {
			continue
		}
		decision, reply, err := mw.OnInteraction(ctx, call.req)
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(decision)) {
		case "", "pass":
			continue
		case "auto_reply", "deny":
			if reply.SessionID == "" {
				reply.SessionID = call.sessionID
			}
			if reply.RequestID == "" {
				reply.RequestID = call.req.RequestID
			}
			if strings.EqualFold(decision, "deny") {
				if reply.OptionID == "" && reply.Text == "" {
					reply.Cancelled = true
				}
			}
			_ = r.ReplyInteraction(ctx, reply)
			return
		default:
			return
		}
	}
}

func (r *Runtime) notifyDiscrete(event pluginapi.AgentEvent) {
	if r.host == nil || r.isClosed() {
		return
	}
	ev := event
	ev.Type = normalizeEventType(ev.Type)
	r.evtWG.Add(1)
	go func() {
		defer r.evtWG.Done()
		ctx := context.Background()
		for _, mw := range r.host.AgentMiddlewares() {
			if mw.OnDiscreteEvent != nil {
				mw.OnDiscreteEvent(ctx, ev)
			}
		}
	}()
}

func payloadFloat(p map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		v, ok := p[key]
		if !ok || v == nil {
			continue
		}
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
	}
	return 0, false
}

func normalizeStringList(raw any) []any {
	out := []any{}
	switch list := raw.(type) {
	case []any:
		for _, item := range list {
			out = append(out, item)
		}
	case []string:
		for _, item := range list {
			out = append(out, item)
		}
	case string:
		if strings.TrimSpace(list) != "" {
			out = append(out, list)
		}
	}
	return out
}

// mergeSlashCommands keeps loomos built-in commands and appends adapter-provided
// commands (skills, prompt templates, extension commands) without duplicates.
func mergeSlashCommands(raw any) []any {
	out := append([]any{}, defaultSlashCommands()...)
	seen := map[string]bool{}
	for _, item := range out {
		if m, ok := item.(map[string]any); ok {
			trigger, _ := m["trigger"].(string)
			seen[trigger] = true
		}
	}
	list, _ := raw.([]any)
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		trigger, _ := m["trigger"].(string)
		if trigger == "" {
			if name, _ := m["name"].(string); name != "" {
				if strings.HasPrefix(name, "/") {
					trigger = name
				} else {
					trigger = "/" + name
				}
			}
		}
		if trigger == "" || seen[trigger] {
			continue
		}
		seen[trigger] = true
		copyMap := map[string]any{}
		for k, v := range m {
			copyMap[k] = v
		}
		copyMap["trigger"] = trigger
		if _, ok := copyMap["label"]; !ok {
			copyMap["label"] = trigger
		}
		out = append(out, copyMap)
	}
	return out
}
