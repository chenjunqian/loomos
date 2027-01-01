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
	maxTotal := win * 6
	turns := r.projectTurnsLocked(st)
	var chosen [][]map[string]any
	visibleCount := 0
	totalCount := 0
	hasEarlier := false
	for i := len(turns) - 1; i >= 0; i-- {
		turn := turns[i]
		turnVisible := 0
		for _, m := range turn {
			folded, _ := m["turn_folded"].(bool)
			hidden, _ := m["hide_inline"].(bool)
			if !folded && !hidden {
				turnVisible++
			}
		}
		if len(chosen) > 0 && (visibleCount+turnVisible > win || totalCount+len(turn) > maxTotal) {
			hasEarlier = true
			break
		}
		chosen = append(chosen, turn)
		visibleCount += turnVisible
		totalCount += len(turn)
		if visibleCount >= win && i > 0 {
			hasEarlier = true
			break
		}
	}
	out := make([]map[string]any, 0, totalCount)
	for i := len(chosen) - 1; i >= 0; i-- {
		out = append(out, chosen[i]...)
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
	queue := cloneMap(st.queue)
	slashCommands := append([]any(nil), st.slashCommands...)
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
		r.host.SetSignalValueIfExists("agent.options", optionsToAny(options, r.uiOptionMenuID()))
		r.host.SetSignalValueIfExists("agent.running", status == "running" || status == "waiting_interaction" || status == "cancelling")
		queueRows := projectQueue(queue)
		r.host.SetSignalValueIfExists("agent.queue", queueRows)
		r.host.SetSignalValueIfExists("agent.has_queue", len(queueRows) > 0)
		if len(slashCommands) == 0 {
			slashCommands = defaultSlashCommands()
		}
		r.host.SetSignalValueIfExists("agent.slash_commands", slashCommands)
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
		adapterID := r.defaultAdapterID()
		options := []pluginapi.AgentOption(nil)
		adapterName := adapterID
		if reg, err := r.adapterFor(adapterID); err == nil {
			for _, o := range reg.Desc.Options {
				options = append(options, cloneAgentOption(o))
			}
			if reg.Desc.DisplayName != "" {
				adapterName = reg.Desc.DisplayName
			} else if reg.Desc.ID != "" {
				adapterName = reg.Desc.ID
			}
		}
		r.mu.Lock()
		prefModel := r.preferredModel
		prefAdapter := r.preferredAdapter
		r.mu.Unlock()
		if prefModel != "" && (prefAdapter == "" || prefAdapter == adapterID) {
			found := false
			for i := range options {
				if options[i].ID == "model" {
					options[i].Value = prefModel
					found = true
					break
				}
			}
			if !found {
				options = append(options, pluginapi.AgentOption{ID: "model", Label: "Model", Value: prefModel, Category: "model"})
			}
		}
		if adapterName == "" {
			adapterName = "Select agent"
		}
		r.host.SetSignalValueIfExists("agent.active.adapter", adapterID)
		r.host.SetSignalValueIfExists("agent.active.adapter_label", adapterName+" ▾")
		r.host.SetSignalValueIfExists("agent.options", optionsToAny(options, r.uiOptionMenuID()))
		r.projectOptionDerived(adapterID, options)
		r.host.SetSignalValueIfExists("agent.active.status", "idle")
		return
	}
	st.mu.Lock()
	options := make([]pluginapi.AgentOption, 0, len(st.options))
	for _, o := range st.options {
		options = append(options, cloneAgentOption(o))
	}
	status := st.status
	adapterID := st.adapterID
	metrics := cloneMap(st.metrics)
	st.mu.Unlock()
	if adapterID == "" {
		adapterID = r.defaultAdapterID()
	}
	if len(options) == 0 {
		reg, err := r.adapterFor(adapterID)
		if err == nil {
			for _, o := range reg.Desc.Options {
				options = append(options, cloneAgentOption(o))
			}
		}
	}
	if r.host != nil && adapterID != "" {
		if reg, ok := r.host.AgentAdapterByID(adapterID); ok {
			if freshOpt, found := findModelOption(reg.Desc.Options); found && len(freshOpt.Choices) > 0 {
				merged := false
				for i := range options {
					if options[i].ID == "model" {
						options[i].Choices = freshOpt.Choices
						options[i].ChoiceLabels = freshOpt.ChoiceLabels
						if options[i].Value == "" || options[i].Value == "default" {
							options[i].Value = freshOpt.Value
						}
						merged = true
						break
					}
				}
				if !merged {
					options = append(options, freshOpt)
				}
			}
		}
	}
	r.projectOptionDerived(adapterID, options)
	if metrics != nil {
		r.projectStatsSignals(metrics)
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
	r.host.SetSignalValueIfExists("agent.options", optionsToAny(options, r.uiOptionMenuID()))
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
	r.mu.Lock()
	activeID := r.activeID
	r.mu.Unlock()
	activeTitle := "New session"
	for _, rec := range records {
		if rec.ID == activeID && strings.TrimSpace(rec.Title) != "" {
			activeTitle = rec.Title
			break
		}
	}
	r.host.SetSignalValueIfExists("agent.active.title", activeTitle)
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

func (r *Runtime) uiOptionMenuID() string {
	if r.host == nil {
		return ""
	}
	if v, ok := r.host.SignalValue("agent.option_menu"); ok {
		if s, _ := v.(string); s != "" {
			return s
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

func (r *Runtime) uiWorkspaceOptionsID() string {
	if r.host == nil {
		return ""
	}
	if v, ok := r.host.SignalValue("shell.workspace_options_id"); ok {
		if s, _ := v.(string); s != "" {
			return s
		}
	}
	return ""
}

func (r *Runtime) uiWorkspaceRenameID() string {
	if r.host == nil {
		return ""
	}
	if v, ok := r.host.SignalValue("shell.workspace_rename_id"); ok {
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
	path       string
	name       string
	sessions   []pluginapi.SessionRecord
	created    time.Time
	createdSeq uint64
	updated    time.Time
}

func (r *Runtime) sessionGroups(records []pluginapi.SessionRecord) ([]*sessionGroup, []pluginapi.SessionRecord) {
	byKey := map[string]*sessionGroup{}
	order := []*sessionGroup{}
	loose := []pluginapi.SessionRecord{}
	r.mu.Lock()
	known := append([]string(nil), r.workspaces...)
	createdMap := make(map[string]time.Time, len(r.workspaceCreated))
	for k, v := range r.workspaceCreated {
		createdMap[k] = v
	}
	seqMap := make(map[string]uint64, len(r.workspaceSeq))
	for k, v := range r.workspaceSeq {
		seqMap[k] = v
	}
	nameMap := make(map[string]string, len(r.workspaceNames))
	for k, v := range r.workspaceNames {
		if strings.TrimSpace(v) != "" {
			nameMap[k] = v
		}
	}
	r.mu.Unlock()
	displayName := func(path, fallback string) string {
		if name := strings.TrimSpace(nameMap[path]); name != "" {
			return name
		}
		if name := workspaceName(path); name != "" {
			return name
		}
		return fallback
	}
	for _, path := range known {
		key := normalizeWorkspacePath(path)
		if key == "" {
			continue
		}
		if _, exists := byKey[key]; exists {
			continue
		}
		g := &sessionGroup{path: key, name: displayName(key, ""), created: createdMap[key], createdSeq: seqMap[key]}
		byKey[key] = g
		order = append(order, g)
	}
	for _, rec := range records {
		key := normalizeWorkspacePath(rec.CWD)
		if key == "" {
			// Sessions without a workspace folder are listed directly instead
			// of being grouped under a synthetic default workspace.
			loose = append(loose, rec)
			continue
		}
		g := byKey[key]
		if g == nil {
			g = &sessionGroup{path: key, name: displayName(key, rec.Workspace), created: createdMap[key], createdSeq: seqMap[key]}
			byKey[key] = g
			order = append(order, g)
		}
		g.sessions = append(g.sessions, rec)
		recCreated := rec.CreatedAt
		if recCreated.IsZero() {
			recCreated = rec.UpdatedAt
		}
		if !recCreated.IsZero() && (g.created.IsZero() || recCreated.Before(g.created)) {
			g.created = recCreated
		}
		if rec.UpdatedAt.After(g.updated) {
			g.updated = rec.UpdatedAt
		}
	}
	return order, loose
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

func filterSessionRecords(records []pluginapi.SessionRecord, query string) []pluginapi.SessionRecord {
	if query == "" {
		return records
	}
	out := make([]pluginapi.SessionRecord, 0, len(records))
	for _, rec := range records {
		if sessionSearchMatch(rec, query) {
			out = append(out, rec)
		}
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
	rawGroups, loose := r.sessionGroups(records)
	groups := filterSessionGroups(rawGroups, query)
	loose = filterSessionRecords(loose, query)
	if mode == "tree" {
		out := r.projectWorkspaceTree(groups, activeID, activeWorkspace)
		for _, rec := range loose {
			out = append(out, r.sessionRow(rec, activeID))
		}
		return out
	}
	sort.SliceStable(groups, func(i, j int) bool {
		if !groups[i].created.Equal(groups[j].created) {
			return groups[i].created.After(groups[j].created)
		}
		if groups[i].createdSeq != groups[j].createdSeq {
			return groups[i].createdSeq > groups[j].createdSeq
		}
		return strings.ToLower(groups[i].name) < strings.ToLower(groups[j].name)
	})
	out := make([]any, 0, len(groups)+len(records))
	for _, g := range groups {
		wsRow := r.workspaceRow(g, 0, activeWorkspace)
		out = append(out, wsRow)
		if collapsed, _ := wsRow["collapsed"].(bool); collapsed {
			continue
		}
		for _, rec := range g.sessions {
			row := r.sessionRow(rec, activeID)
			row["indent"] = 20
			out = append(out, row)
		}
	}
	for _, rec := range loose {
		out = append(out, r.sessionRow(rec, activeID))
	}
	return out
}

func (r *Runtime) workspaceIsCollapsed(path string) bool {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return false
	}
	r.mu.Lock()
	collapsed := r.workspaceCollapsed[path]
	r.mu.Unlock()
	return collapsed
}

func (r *Runtime) workspaceRow(g *sessionGroup, indent int, activeWorkspace string) map[string]any {
	color := "#c2c2c2"
	iconColor := "#8a8a8a"
	bg := ""
	active := g.path != "" && g.path == activeWorkspace
	if active {
		bg = "#303030"
		color = "#f5f5f5"
		iconColor = "#8fb0ff"
	}
	optionsID := r.uiWorkspaceOptionsID()
	renameID := r.uiWorkspaceRenameID()
	optionsOpen := optionsID != "" && optionsID == g.path
	renameOpen := renameID != "" && renameID == g.path
	collapsed := r.workspaceIsCollapsed(g.path)
	chevron := "chevron-down"
	if collapsed {
		chevron = "chevron-right"
	}
	return map[string]any{
		"id":                 "ws:" + g.path,
		"kind":               "workspace",
		"is_workspace":       true,
		"is_session":         false,
		"title":              g.name,
		"workspace":          g.name,
		"path":               g.path,
		"cwd":                g.path,
		"indent":             indent,
		"active":             active,
		"collapsed":          collapsed,
		"chevron_icon":       chevron,
		"options_open":       optionsOpen,
		"rename_open":        renameOpen,
		"show_workspace_row": !renameOpen,
		"count":              len(g.sessions),
		"color":              color,
		"icon_color":         iconColor,
		"bg":                 bg,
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
			if strings.TrimSpace(g.name) != "" && g.name != workspaceName(g.path) && len(names) > 0 {
				node.name = g.name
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
		*out = append(*out, r.workspaceRow(g, node.indent, activeWorkspace))
		if r.workspaceIsCollapsed(node.path) {
			continue
		}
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
	if activeAdapterID == "" {
		activeAdapterID = r.defaultAdapterID()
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

func optionsToAny(options []pluginapi.AgentOption, openOptionID string) []any {
	out := make([]any, 0, len(options))
	for _, o := range options {
		choices := make([]any, len(o.Choices))
		rows := make([]any, 0, len(o.Choices))
		for i, c := range o.Choices {
			choices[i] = c
			rows = append(rows, map[string]any{
				"option_id": o.ID,
				"value":     c,
				"label":     c,
				"selected":  c == o.Value,
				"id":        o.ID + "=" + c,
			})
		}
		label := o.Label
		if label == "" {
			label = o.ID
		}
		valueLabel := label + ": " + o.Value
		out = append(out, map[string]any{
			"id":          o.ID,
			"label":       label,
			"value":       o.Value,
			"value_label": valueLabel,
			"choices":     choices,
			"choice_rows": rows,
			"menu_open":   openOptionID != "" && openOptionID == o.ID,
			"category":    o.Category,
		})
	}
	return out
}

func projectQueue(queue map[string]any) []any {
	out := []any{}
	if queue == nil {
		return out
	}
	for _, pair := range []struct {
		key  string
		kind string
	}{
		{"steering", "steering"},
		{"followUp", "follow_up"},
	} {
		items, _ := queue[pair.key].([]any)
		for _, raw := range items {
			text := ""
			if m, ok := raw.(map[string]any); ok {
				text = firstNonEmpty(payloadString(m, "text", "message"), fmt.Sprint(m))
			} else if raw != nil {
				text = fmt.Sprint(raw)
			}
			out = append(out, map[string]any{
				"kind": pair.kind,
				"text": "Queued " + pair.kind + ": " + text,
			})
		}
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

func (r *Runtime) projectOptionDerived(activeAdapterID string, options []pluginapi.AgentOption) {
	if r.host == nil {
		return
	}
	var modelOpt, thinkOpt *pluginapi.AgentOption
	extras := make([]any, 0, len(options))
	for i := range options {
		o := &options[i]
		switch o.ID {
		case "model":
			modelOpt = o
		case "thinking":
			thinkOpt = o
		default:
			if o.ID == "" {
				continue
			}
			rows := make([]any, 0, len(o.Choices))
			for _, choice := range o.Choices {
				rows = append(rows, map[string]any{
					"option_id":     o.ID,
					"value":         choice,
					"label":         choice,
					"display_label": markSelected(choice, choice == o.Value),
					"selected":      choice == o.Value,
				})
			}
			label := o.Label
			if label == "" {
				label = o.ID
			}
			extras = append(extras, map[string]any{
				"id":          o.ID,
				"label":       label,
				"value":       o.Value,
				"value_label": o.Value + " ›",
				"choice_rows": rows,
			})
		}
	}

	modelValue := "default"
	if modelOpt != nil && modelOpt.Value != "" {
		modelValue = modelOpt.Value
	}
	modelLabel := shortModelName(modelValue)
	if modelOpt != nil {
		for i, choice := range modelOpt.Choices {
			if choice == modelValue && i < len(modelOpt.ChoiceLabels) && modelOpt.ChoiceLabels[i] != "" {
				modelLabel = modelOpt.ChoiceLabels[i]
				break
			}
		}
	}
	thinkingValue := ""
	if thinkOpt != nil {
		thinkingValue = thinkOpt.Value
	}
	summary := modelLabel
	if thinkingValue != "" && thinkingValue != "off" {
		summary += " " + formatThinkingLabel(thinkingValue)
	}
	summary += " ^"
	r.host.SetSignalValueIfExists("agent.model_summary", summary)

	modelRows := []any{}
	groupOrder := []string{}
	groupLabels := map[string]string{}
	groupModels := map[string][]any{}
	appendGroupRow := func(groupKey, groupLabel string, row map[string]any) {
		modelRows = append(modelRows, row)
		if _, exists := groupModels[groupKey]; !exists {
			groupOrder = append(groupOrder, groupKey)
			groupLabels[groupKey] = groupLabel
		}
		groupModels[groupKey] = append(groupModels[groupKey], row)
	}
	if modelOpt != nil {
		for i, choice := range modelOpt.Choices {
			label := shortModelName(choice)
			if i < len(modelOpt.ChoiceLabels) && modelOpt.ChoiceLabels[i] != "" {
				label = modelOpt.ChoiceLabels[i]
			}
			provider := "other"
			if idx := strings.Index(choice, "/"); idx > 0 {
				provider = choice[:idx]
			}
			groupLabel := provider
			if groupLabel == "other" {
				groupLabel = "Other"
			}
			row := map[string]any{
				"value":         choice,
				"label":         label,
				"display_label": markSelected(label, choice == modelValue),
				"selected":      choice == modelValue,
				"color":         selectedColor(choice == modelValue),
				"provider":      provider,
				"adapter_id":    activeAdapterID,
				"search_text":   strings.ToLower(label + " " + choice + " " + provider),
			}
			appendGroupRow(provider, groupLabel, row)
		}
	}
	if len(modelRows) == 0 && modelValue != "default" {
		row := map[string]any{
			"value":         modelValue,
			"label":         modelLabel,
			"display_label": markSelected(modelLabel, true),
			"selected":      true,
			"color":         selectedColor(true),
			"provider":      "other",
			"adapter_id":    activeAdapterID,
			"search_text":   strings.ToLower(modelLabel + " " + modelValue),
		}
		appendGroupRow("other", "Other", row)
	}
	if r.host != nil {
		for _, reg := range r.host.AgentAdapters() {
			otherID := reg.Desc.ID
			if otherID == activeAdapterID || otherID == "loomos/model-echo" {
				continue
			}
			otherOpt, found := r.adapterModelOption(otherID)
			if !found || len(otherOpt.Choices) == 0 {
				continue
			}
			badge := reg.Desc.DisplayName
			switch otherID {
			case "loomos/model-provider":
				badge = "Settings"
			case "pi":
				badge = "Pi"
			default:
				if badge == "" {
					badge = otherID
				}
			}
			for i, choice := range otherOpt.Choices {
				label := shortModelName(choice)
				if i < len(otherOpt.ChoiceLabels) && otherOpt.ChoiceLabels[i] != "" {
					label = otherOpt.ChoiceLabels[i]
				}
				provider := "other"
				if idx := strings.Index(choice, "/"); idx > 0 {
					provider = choice[:idx]
				}
				groupKey := otherID + ":" + provider
				groupLabel := badge
				if provider != "other" {
					groupLabel = provider + " (" + badge + ")"
				}
				row := map[string]any{
					"value":         choice,
					"label":         label,
					"display_label": markSelected(label, false),
					"selected":      false,
					"color":         selectedColor(false),
					"provider":      provider,
					"adapter_id":    otherID,
					"search_text":   strings.ToLower(label + " " + choice + " " + provider + " " + badge),
				}
				appendGroupRow(groupKey, groupLabel, row)
			}
		}
	}
	modelGroups := make([]any, 0, len(groupOrder))
	showHeader := len(groupOrder) > 1 || (len(groupOrder) == 1 && groupOrder[0] != "other")
	for _, groupKey := range groupOrder {
		label := groupLabels[groupKey]
		if label == "" {
			label = groupKey
		}
		modelGroups = append(modelGroups, map[string]any{
			"provider":    groupKey,
			"label":       label,
			"show_header": showHeader,
			"models":      groupModels[groupKey],
		})
	}
	// Estimate a compact popup width from the longest model display name so
	// the search field does not force an oversized fixed width.
	longest := 14
	for _, provider := range groupOrder {
		for _, raw := range groupModels[provider] {
			row, _ := raw.(map[string]any)
			label, _ := row["label"].(string)
			if n := len([]rune(label)); n > longest {
				longest = n
			}
		}
	}
	menuWidth := longest*7 + 12
	if menuWidth < 140 {
		menuWidth = 140
	}
	r.host.SetSignalValueIfExists("agent.model_menu_width", float64(menuWidth))
	r.host.SetSignalValueIfExists("agent.model_choices", modelRows)
	r.host.SetSignalValueIfExists("agent.model_groups", modelGroups)
	r.host.SetSignalValueIfExists("agent.model_selected_summary", modelLabel+" ›")

	thinkingRows := []any{}
	if thinkOpt != nil {
		for _, choice := range thinkOpt.Choices {
			label := formatThinkingLabel(choice)
			thinkingRows = append(thinkingRows, map[string]any{
				"option_id":     "thinking",
				"value":         choice,
				"label":         label,
				"display_label": markSelected(label, choice == thinkingValue),
				"selected":      choice == thinkingValue,
			})
		}
	}
	r.host.SetSignalValueIfExists("agent.thinking_choices", thinkingRows)
	thinkSummary := "Default ›"
	if thinkingValue != "" {
		thinkSummary = formatThinkingLabel(thinkingValue) + " ›"
	}
	r.host.SetSignalValueIfExists("agent.thinking_summary", thinkSummary)
	r.host.SetSignalValueIfExists("agent.extra_options", extras)
}

func (r *Runtime) projectStatsSignals(metrics map[string]any) {
	if r.host == nil {
		return
	}
	turns := int64Of(metrics, "turns")
	steps := int64Of(metrics, "tool_calls")
	totalTokens := int64Of(metrics, "total_tokens")
	if totalTokens == 0 {
		totalTokens = int64Of(metrics, "input_tokens") + int64Of(metrics, "output_tokens") + int64Of(metrics, "cached_tokens")
	}
	input := int64Of(metrics, "input_tokens")
	output := int64Of(metrics, "output_tokens")
	cached := int64Of(metrics, "cached_tokens")
	cost, _ := payloadFloat(metrics, "cost")
	ctxUsed := int64Of(metrics, "context_used")
	ctxMax := int64Of(metrics, "context_max")
	ctxPct := int64Of(metrics, "context_percent")
	if ctxPct == 0 && ctxMax > 0 {
		ctxPct = ctxUsed * 100 / ctxMax
	}
	cachePct := int64Of(metrics, "cache_percent")
	if cachePct == 0 && input+cached > 0 {
		cachePct = cached * 100 / (input + cached)
	}

	activity := fmt.Sprintf("◔ %d turns", turns)
	if steps > 0 {
		activity += fmt.Sprintf(" · %d steps", steps)
	}
	tokens := fmt.Sprintf("◇ %s tok · cache %d%%", formatCompactCount(totalTokens), cachePct)
	session := fmt.Sprintf("Session $%.4f · hit %d%% · in %s · cached %s · out %s",
		cost, cachePct, formatCompactCount(input), formatCompactCount(cached), formatCompactCount(output))
	context := fmt.Sprintf("◐ %d%%", ctxPct)
	if ctxMax > 0 {
		context = fmt.Sprintf("◐ %d%% (%s/%s)", ctxPct, formatCompactCount(ctxUsed), formatCompactCount(ctxMax))
	}
	r.host.SetSignalValueIfExists("agent.stats.activity", activity)
	r.host.SetSignalValueIfExists("agent.stats.tokens", tokens)
	r.host.SetSignalValueIfExists("agent.stats.session", session)
	r.host.SetSignalValueIfExists("agent.stats.context", context)
}

func int64Of(m map[string]any, key string) int64 {
	if m == nil {
		return 0
	}
	if v, ok := payloadInt64(m, key); ok {
		return v
	}
	if f, ok := payloadFloat(m, key); ok {
		return int64(f)
	}
	return 0
}

func shortModelName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "default" {
		return "Model"
	}
	if idx := strings.LastIndex(value, "/"); idx >= 0 && idx < len(value)-1 {
		value = value[idx+1:]
	}
	return value
}

func formatThinkingLabel(value string) string {
	if strings.EqualFold(strings.TrimSpace(value), "xhigh") {
		return "XHigh"
	}
	return titleCase(value)
}

func titleCase(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	return strings.ToUpper(value[:1]) + value[1:]
}

func markSelected(label string, selected bool) string {
	if selected {
		return "✓ " + label
	}
	return label
}

func selectedColor(selected bool) string {
	if selected {
		return "#f5f5f5"
	}
	return "#c2c2c2"
}

func formatCompactCount(n int64) string {
	if n < 0 {
		n = -n
	}
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.1fB", float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}
