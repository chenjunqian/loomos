package agentrt

import (
	"context"
	"time"

	"loomos/internal/pluginapi"
)

func (r *Runtime) markDirty(sessionID string) {
	r.mu.Lock()
	if r.closed || r.flushTimer != nil {
		r.dirty[sessionID] = true
		r.mu.Unlock()
		return
	}
	r.dirty[sessionID] = true
	r.flushTimer = time.AfterFunc(r.projectorInterval, r.onFlushTimer)
	r.mu.Unlock()
}

func (r *Runtime) onFlushTimer() {
	r.mu.Lock()
	r.flushTimer = nil
	if r.closed {
		r.mu.Unlock()
		return
	}
	ids := make([]string, 0, len(r.dirty))
	for id, dirty := range r.dirty {
		if dirty {
			ids = append(ids, id)
		}
	}
	r.dirty = map[string]bool{}
	r.mu.Unlock()
	for _, id := range ids {
		r.flushSession(id)
	}
}

func (r *Runtime) clearDirty(sessionID string) {
	r.mu.Lock()
	delete(r.dirty, sessionID)
	r.mu.Unlock()
}

func (r *Runtime) sessionWindow(sessionID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.sessions[sessionID]; st != nil {
		st.mu.Lock()
		w := st.window
		st.mu.Unlock()
		if w > 0 {
			return w
		}
	}
	return r.windowBlocks
}

func (r *Runtime) projectWindowLocked(st *sessionState) ([]map[string]any, bool) {
	win := st.window
	if win <= 0 {
		win = r.windowBlocks
	}
	rev := make([]map[string]any, 0, win)
	hasEarlier := false
	for i := len(st.blocks) - 1; i >= 0; i-- {
		items := projectBlock(st, st.blocks[i])
		for j := len(items) - 1; j >= 0; j-- {
			if len(rev) >= win {
				hasEarlier = true
				break
			}
			rev = append(rev, items[j])
		}
		if len(rev) >= win {
			if i > 0 {
				hasEarlier = true
			}
			break
		}
	}
	out := make([]map[string]any, 0, len(rev))
	for i := len(rev) - 1; i >= 0; i-- {
		out = append(out, rev[i])
	}
	return out, hasEarlier
}

func (r *Runtime) flushSession(sessionID string) {
	if sessionID == "" {
		return
	}
	st, err := r.getSession(sessionID)
	if err != nil {
		return
	}
	r.clearDirty(sessionID)

	st.mu.Lock()
	pending := st.pending
	st.pending = nil
	loaded := st.loaded
	timeline, hasEarlier := r.projectWindowLocked(st)
	status := st.status
	turnID := st.turnID
	plan := append([]any(nil), st.planSteps...)
	metrics := cloneMap(st.metrics)
	if metrics == nil {
		metrics = map[string]any{}
	}
	options := append([]pluginapi.AgentOption(nil), st.options...)
	rec := cloneRecord(st.rec)
	st.mu.Unlock()

	if len(pending) > 0 && r.store != nil && loaded {
		r.syncProviders()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = r.store.AppendEvents(ctx, sessionID, pending)
		cancel()
	}

	if r.host == nil {
		return
	}
	r.mu.Lock()
	activeID := r.activeID
	r.mu.Unlock()

	if activeID == sessionID {
		r.host.SetSignalValueIfExists("agent.timeline", mapsToAny(timeline))
		r.host.SetSignalValueIfExists("agent.has_earlier", hasEarlier)
		r.host.SetSignalValueIfExists("agent.active.status", status)
		r.host.SetSignalValueIfExists("agent.active.turn", turnID)
		r.host.SetSignalValueIfExists("agent.plan", cloneAnySlice(plan))
		r.host.SetSignalValueIfExists("agent.metrics", metrics)
		r.host.SetSignalValueIfExists("agent.options", optionsToAny(options))
		r.host.SetSignalValueIfExists("agent.running", status == "running" || status == "waiting_interaction" || status == "cancelling")
		r.host.SetSignalValueIfExists("agent.messages", r.legacyMessages(st))
		r.host.SetSignalValueIfExists("agent.empty", len(timeline) == 0)
	}
	if rec.Title != "" || rec.ID != "" {
		r.host.SetSignalValueIfExists("sessions.list", r.projectSessions())
	}
	r.host.SetSignalValueIfExists("agent.interactions", r.projectInteractions())
}

func (r *Runtime) flushActiveMeta() {
	if r.host == nil {
		return
	}
	r.mu.Lock()
	activeID := r.activeID
	st := r.sessions[activeID]
	r.mu.Unlock()
	r.host.SetSignalValueIfExists("agent.active.session", activeID)
	r.host.SetSignalValueIfExists("sessions.list", r.projectSessions())
	r.host.SetSignalValueIfExists("agent.adapters", r.projectAdapters())
	if st == nil {
		r.host.SetSignalValueIfExists("agent.options", []any{})
		return
	}
	st.mu.Lock()
	options := append([]pluginapi.AgentOption(nil), st.options...)
	status := st.status
	adapterID := st.adapterID
	st.mu.Unlock()
	if len(options) == 0 {
		reg, err := r.adapterFor(adapterID)
		if err == nil {
			options = reg.Desc.Options
		}
	}
	adapterName := adapterID
	if reg, err := r.adapterFor(adapterID); err == nil {
		if reg.Desc.DisplayName != "" {
			adapterName = reg.Desc.DisplayName
		} else if reg.Desc.ID != "" {
			adapterName = reg.Desc.ID
		}
	}
	if adapterName == "" {
		adapterName = "Select agent"
	}
	r.host.SetSignalValueIfExists("agent.active.adapter", adapterID)
	r.host.SetSignalValueIfExists("agent.active.adapter_label", adapterName+" ▾")
	r.host.SetSignalValueIfExists("agent.options", optionsToAny(options))
	r.host.SetSignalValueIfExists("agent.active.status", status)
}

func (r *Runtime) projectSessions() []any {
	records := r.snapshotRecords()
	r.mu.Lock()
	activeID := r.activeID
	r.mu.Unlock()
	out := make([]any, 0, len(records))
	for _, rec := range records {
		status := rec.Status
		if status == "" {
			status = "idle"
		}
		label := status
		switch status {
		case "running":
			label = "● running"
		case "waiting_interaction":
			label = "◆ approval"
		case "cancelling":
			label = "… cancelling"
		case "error":
			label = "! error"
		default:
			label = "idle"
		}
		bg := ""
		color := "#c2c2c2"
		if rec.ID == activeID {
			bg = "#343434"
			color = "#f5f5f5"
		}
		out = append(out, map[string]any{
			"id":                rec.ID,
			"bg":                bg,
			"color":             color,
			"title":             rec.Title,
			"workspace":         rec.Workspace,
			"cwd":               rec.CWD,
			"adapter_id":        rec.AdapterID,
			"status":            status,
			"status_label":      label,
			"selected":          rec.ID == activeID,
			"running":           status == "running" || status == "cancelling",
			"waiting":           status == "waiting_interaction",
			"parent_session_id": rec.ParentSessionID,
			"updated_at":        rec.UpdatedAt.Format(time.RFC3339),
			"subtitle":          rec.AdapterID,
		})
	}
	return out
}

func (r *Runtime) projectInteractions() []any {
	r.mu.Lock()
	states := make([]*sessionState, 0, len(r.sessions))
	for _, st := range r.sessions {
		states = append(states, st)
	}
	r.mu.Unlock()
	out := []any{}
	for _, st := range states {
		st.mu.Lock()
		for _, b := range st.blocks {
			if b.kind != "interaction" || b.interactionStatus != "pending" {
				continue
			}
			opts := make([]any, 0, len(b.options))
			for _, opt := range b.options {
				cp := make(map[string]any, len(opt)+2)
				for k, v := range opt {
					cp[k] = v
				}
				cp["request_id"] = b.requestID
				cp["session_id"] = st.rec.ID
				opts = append(opts, cp)
			}
			out = append(out, map[string]any{
				"session_id": st.rec.ID,
				"request_id": b.requestID,
				"kind":       b.interactionKind,
				"title":      b.title,
				"detail":     b.detail,
				"options":    opts,
			})
		}
		st.mu.Unlock()
	}
	return out
}

func (r *Runtime) projectAdapters() []any {
	if r.host == nil {
		return []any{}
	}
	r.mu.Lock()
	var activeState *sessionState
	if st := r.sessions[r.activeID]; st != nil {
		activeState = st
	}
	r.mu.Unlock()
	activeAdapterID := ""
	if activeState != nil {
		activeState.mu.Lock()
		activeAdapterID = activeState.adapterID
		activeState.mu.Unlock()
	}
	regs := r.host.AgentAdapters()
	out := make([]any, 0, len(regs))
	for _, reg := range regs {
		bg := "#2a2a2a"
		color := "#e5e5e5"
		selected := reg.Desc.ID == activeAdapterID
		if selected {
			bg = "#343434"
			color = "#f5f5f5"
		}
		out = append(out, map[string]any{
			"id":           reg.Desc.ID,
			"display_name": reg.Desc.DisplayName,
			"description":  reg.Desc.Description,
			"selected":     selected,
			"bg":           bg,
			"color":        color,
			"plugin":       reg.Plugin,
			"capabilities": map[string]any{
				"streaming":    reg.Desc.Capabilities.Streaming,
				"resume":       reg.Desc.Capabilities.Resume,
				"cancel":       reg.Desc.Capabilities.Cancel,
				"options":      reg.Desc.Capabilities.Options,
				"interactions": reg.Desc.Capabilities.Interactions,
				"steering":     reg.Desc.Capabilities.Steering,
				"fork":         reg.Desc.Capabilities.Fork,
			},
		})
	}
	return out
}

func optionsToAny(options []pluginapi.AgentOption) []any {
	out := make([]any, 0, len(options))
	for _, o := range options {
		choices := make([]any, len(o.Choices))
		for i, c := range o.Choices {
			choices[i] = c
		}
		out = append(out, map[string]any{
			"id":       o.ID,
			"label":    o.Label,
			"value":    o.Value,
			"choices":  choices,
			"category": o.Category,
		})
	}
	return out
}

func (r *Runtime) legacyMessages(st *sessionState) []any {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []any{}
	for _, b := range st.blocks {
		if b.kind != "text" {
			continue
		}
		text := b.fullText()
		if text == "" {
			continue
		}
		isUser := b.role == "user"
		role := "Agent"
		if isUser {
			role = "You"
		}
		out = append(out, map[string]any{
			"role":    role,
			"text":    text,
			"isUser":  isUser,
			"isAgent": !isUser,
		})
	}
	return out
}

func mapsToAny(maps []map[string]any) []any {
	out := make([]any, len(maps))
	for i := range maps {
		out[i] = maps[i]
	}
	return out
}

func cloneAnySlice(src []any) []any {
	if src == nil {
		return []any{}
	}
	out := make([]any, len(src))
	copy(out, src)
	return out
}

func (r *Runtime) flushAll() {
	r.mu.Lock()
	ids := make([]string, 0, len(r.sessions))
	for id := range r.sessions {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	for _, id := range ids {
		r.flushSession(id)
	}
	r.flushActiveMeta()
}
