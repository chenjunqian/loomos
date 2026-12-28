package agentrt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
		r.projectSessionSignals()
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
	r.projectSessionSignals()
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

func (r *Runtime) projectSessionSignals() {
	if r.host == nil {
		return
	}
	records := r.snapshotRecords()
	r.host.SetSignalValueIfExists("sessions.list", r.projectSessionRows(records))
	view := r.projectSessionView(records)
	r.host.SetSignalValueIfExists("sessions.view", view)
	r.host.SetSignalValueIfExists("sessions.view_empty", len(view) == 0)
}

func (r *Runtime) projectSessions() []any {
	return r.projectSessionRows(r.snapshotRecords())
}

func (r *Runtime) projectSessionRows(records []pluginapi.SessionRecord) []any {
	r.mu.Lock()
	activeID := r.activeID
	r.mu.Unlock()
	out := make([]any, 0, len(records))
	for _, rec := range records {
		out = append(out, r.sessionRow(rec, activeID))
	}
	return out
}

func (r *Runtime) sessionRow(rec pluginapi.SessionRecord, activeID string) map[string]any {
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
	optionsID := r.uiSessionOptionsID()
	renameID := r.uiSessionRenameID()
	optionsOpen := optionsID != "" && optionsID == rec.ID
	renameOpen := renameID != "" && renameID == rec.ID
	bg := ""
	color := "#c2c2c2"
	if rec.ID == activeID {
		bg = "#303030"
		color = "#f5f5f5"
	} else if optionsOpen {
		bg = "#242424"
		color = "#f0f0f0"
	}
	return map[string]any{
		"id":                rec.ID,
		"kind":              "session",
		"is_session":        true,
		"is_workspace":      false,
		"options_open":      optionsOpen,
		"rename_open":       renameOpen,
		"show_session_row":  !renameOpen,
		"indent":            0,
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
		"updated_label":     formatUpdatedLabel(rec.UpdatedAt, time.Now()),
		"subtitle":          rec.AdapterID,
	}
}

func formatUpdatedLabel(updated, now time.Time) string {
	if updated.IsZero() {
		return ""
	}
	diff := now.Sub(updated)
	if diff < 0 {
		diff = 0
	}
	switch {
	case diff < time.Minute:
		return "now"
	case diff < time.Hour:
		return fmt.Sprintf("%dm", int(diff.Minutes()))
	case diff < 24*time.Hour:
		return fmt.Sprintf("%dh", int(diff.Hours()))
	case diff < 7*24*time.Hour:
		return fmt.Sprintf("%dd", int(diff.Hours()/24))
	default:
		return updated.Local().Format("Jan 2")
	}
}

func (r *Runtime) uiOrderMode() string {
	if r.host == nil {
		return "workspace"
	}
	if v, ok := r.host.SignalValue("shell.order_mode"); ok {
		if s, _ := v.(string); s == "workspace" || s == "tree" || s == "recent" {
			return s
		}
	}
	return "workspace"
}

func (r *Runtime) uiSearchQuery() string {
	if r.host == nil {
		return ""
	}
	if v, ok := r.host.SignalValue("shell.search_query"); ok {
		if s, _ := v.(string); s != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func (r *Runtime) uiSessionOptionsID() string {
	if r.host == nil {
		return ""
	}
	if v, ok := r.host.SignalValue("shell.session_options_id"); ok {
		if s, _ := v.(string); s != "" {
			return s
		}
	}
	return ""
}

func (r *Runtime) uiSessionRenameID() string {
	if r.host == nil {
		return ""
	}
	if v, ok := r.host.SignalValue("shell.session_rename_id"); ok {
		if s, _ := v.(string); s != "" {
			return s
		}
	}
	return ""
}

func sessionArchived(rec pluginapi.SessionRecord) bool {
	if rec.Meta == nil {
		return false
	}
	archived, _ := rec.Meta["archived"].(bool)
	return archived
}

func sessionSearchMatch(rec pluginapi.SessionRecord, query string) bool {
	hay := strings.ToLower(rec.Title + " " + rec.Workspace + " " + rec.CWD + " " + rec.ID + " " + rec.AdapterID)
	return strings.Contains(hay, query)
}

type sessionGroup struct {
	path     string
	name     string
	sessions []pluginapi.SessionRecord
	updated  time.Time
}

func (r *Runtime) sessionGroups(records []pluginapi.SessionRecord) []*sessionGroup {
	byKey := map[string]*sessionGroup{}
	order := []*sessionGroup{}
	r.mu.Lock()
	known := append([]string(nil), r.workspaces...)
	r.mu.Unlock()
	for _, path := range known {
		key := normalizeWorkspacePath(path)
		if key == "" {
			continue
		}
		if _, exists := byKey[key]; exists {
			continue
		}
		g := &sessionGroup{path: key, name: workspaceName(key)}
		byKey[key] = g
		order = append(order, g)
	}
	for _, rec := range records {
		key := normalizeWorkspacePath(rec.CWD)
		if key == "" {
			key = "label:" + rec.Workspace
		}
		g := byKey[key]
		if g == nil {
			name := rec.Workspace
			if rec.CWD != "" {
				if n := workspaceName(rec.CWD); n != "" {
					name = n
				}
			}
			if name == "" {
				name = "Default workspace"
			}
			path := normalizeWorkspacePath(rec.CWD)
			g = &sessionGroup{path: path, name: name}
			byKey[key] = g
			order = append(order, g)
		}
		g.sessions = append(g.sessions, rec)
		if rec.UpdatedAt.After(g.updated) {
			g.updated = rec.UpdatedAt
		}
	}
	return order
}

func filterSessionGroups(groups []*sessionGroup, query string) []*sessionGroup {
	if query == "" {
		return groups
	}
	out := make([]*sessionGroup, 0, len(groups))
	for _, g := range groups {
		groupHay := strings.ToLower(g.name + " " + g.path)
		if strings.Contains(groupHay, query) {
			out = append(out, g)
			continue
		}
		matched := make([]pluginapi.SessionRecord, 0, len(g.sessions))
		for _, rec := range g.sessions {
			if sessionSearchMatch(rec, query) {
				matched = append(matched, rec)
			}
		}
		if len(matched) == 0 {
			continue
		}
		cp := *g
		cp.sessions = matched
		out = append(out, &cp)
	}
	return out
}

func (r *Runtime) projectSessionView(records []pluginapi.SessionRecord) []any {
	r.mu.Lock()
	activeID := r.activeID
	activeWorkspace := r.workspace
	r.mu.Unlock()
	visible := make([]pluginapi.SessionRecord, 0, len(records))
	for _, rec := range records {
		if sessionArchived(rec) {
			continue
		}
		visible = append(visible, rec)
	}
	records = visible
	mode := r.uiOrderMode()
	query := strings.ToLower(r.uiSearchQuery())
	if mode == "recent" {
		out := make([]any, 0, len(records))
		for _, rec := range records {
			if query != "" && !sessionSearchMatch(rec, query) {
				continue
			}
			out = append(out, r.sessionRow(rec, activeID))
		}
		return out
	}
	groups := filterSessionGroups(r.sessionGroups(records), query)
	if mode == "tree" {
		return r.projectWorkspaceTree(groups, activeID, activeWorkspace)
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if !groups[i].updated.Equal(groups[j].updated) {
			return groups[i].updated.After(groups[j].updated)
		}
		return strings.ToLower(groups[i].name) < strings.ToLower(groups[j].name)
	})
	out := make([]any, 0, len(groups)+len(records))
	for _, g := range groups {
		out = append(out, workspaceRow(g, 0, activeWorkspace))
		for _, rec := range g.sessions {
			row := r.sessionRow(rec, activeID)
			row["indent"] = 20
			out = append(out, row)
		}
	}
	return out
}

func workspaceRow(g *sessionGroup, indent int, activeWorkspace string) map[string]any {
	color := "#c2c2c2"
	iconColor := "#8a8a8a"
	active := g.path != "" && g.path == activeWorkspace
	if active {
		color = "#f0f0f0"
		iconColor = "#8fb0ff"
	}
	return map[string]any{
		"id":           "ws:" + g.path,
		"kind":         "workspace",
		"is_workspace": true,
		"is_session":   false,
		"title":        g.name,
		"workspace":    g.name,
		"path":         g.path,
		"cwd":          g.path,
		"indent":       indent,
		"active":       active,
		"count":        len(g.sessions),
		"color":        color,
		"icon_color":   iconColor,
		"bg":           "",
	}
}

type workspaceTreeNode struct {
	name     string
	path     string
	indent   int
	children map[string]*workspaceTreeNode
	sessions []pluginapi.SessionRecord
}

func workspacePathParts(path string) ([]string, []string) {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return nil, nil
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = normalizeWorkspacePath(home)
		if rel, err := filepath.Rel(home, path); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			names := []string{"~"}
			paths := []string{home}
			if rel == "." {
				return names, paths
			}
			cur := home
			for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
				if part == "" || part == "." {
					continue
				}
				cur = filepath.Join(cur, part)
				names = append(names, part)
				paths = append(paths, cur)
			}
			return names, paths
		}
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	names := []string{"/"}
	paths := []string{"/"}
	cur := "/"
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		names = append(names, part)
		paths = append(paths, cur)
	}
	return names, paths
}

func (r *Runtime) projectWorkspaceTree(groups []*sessionGroup, activeID, activeWorkspace string) []any {
	roots := map[string]*workspaceTreeNode{}
	rootOrder := []string{}
	for _, g := range groups {
		names, paths := workspacePathParts(g.path)
		if len(names) == 0 {
			names = []string{g.name}
			paths = []string{g.path}
		}
		children := roots
		var node *workspaceTreeNode
		for i, name := range names {
			child := children[name]
			if child == nil {
				path := ""
				if i < len(paths) {
					path = paths[i]
				}
				child = &workspaceTreeNode{name: name, path: path, indent: i * 12, children: map[string]*workspaceTreeNode{}}
				children[name] = child
				if i == 0 {
					rootOrder = append(rootOrder, name)
				}
			}
			node = child
			children = child.children
		}
		if node != nil {
			node.sessions = append(node.sessions, g.sessions...)
			if node.path == "" {
				node.path = g.path
			}
		}
	}
	sort.SliceStable(rootOrder, func(i, j int) bool {
		return strings.ToLower(rootOrder[i]) < strings.ToLower(rootOrder[j])
	})
	out := []any{}
	r.appendTreeNodes(&out, roots, rootOrder, activeID, activeWorkspace)
	return out
}

func (r *Runtime) appendTreeNodes(out *[]any, nodes map[string]*workspaceTreeNode, order []string, activeID, activeWorkspace string) {
	for _, key := range order {
		node := nodes[key]
		if node == nil {
			continue
		}
		g := &sessionGroup{path: node.path, name: node.name, sessions: node.sessions}
		*out = append(*out, workspaceRow(g, node.indent, activeWorkspace))
		for _, rec := range node.sessions {
			row := r.sessionRow(rec, activeID)
			row["indent"] = node.indent + 20
			*out = append(*out, row)
		}
		childOrder := make([]string, 0, len(node.children))
		for name := range node.children {
			childOrder = append(childOrder, name)
		}
		sort.SliceStable(childOrder, func(i, j int) bool {
			return strings.ToLower(childOrder[i]) < strings.ToLower(childOrder[j])
		})
		r.appendTreeNodes(out, node.children, childOrder, activeID, activeWorkspace)
	}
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
