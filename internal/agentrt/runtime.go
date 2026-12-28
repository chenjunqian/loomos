// Package agentrt is the compiled-Go agent runtime: adapter registry access,
// warm session pool, normalized event ingestion, timeline projection, session
// ledger persistence and control-plane middleware.
package agentrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"loomos/internal/host"
	"loomos/internal/pluginapi"
	"loomos/internal/sessionstore"
)

const (
	// DefaultWarmPoolSize is the default number of warm backend sessions.
	DefaultWarmPoolSize = 4
	// DefaultWindowBlocks is the visible sliding timeline window.
	DefaultWindowBlocks = 100
	// DefaultProjectorInterval coalesces streaming UI projection to ~30 Hz.
	DefaultProjectorInterval = 33 * time.Millisecond
)

// Options configures a Runtime.
type Options struct {
	MaxWarmSessions   int
	WindowBlocks      int
	ProjectorInterval time.Duration
	IdleTimeout       time.Duration
}

// Runtime coordinates sessions, adapters and UI signal projection.
type Runtime struct {
	host  *host.Host
	store *sessionstore.Store

	mu                sync.Mutex
	sessions          map[string]*sessionState
	activeID          string
	workspace         string
	workspaces        []string
	workspaceMu       sync.Mutex
	dirty             map[string]bool
	flushTimer        *time.Timer
	closed            bool
	maxWarm           int
	windowBlocks      int
	projectorInterval time.Duration
	idleTimeout       time.Duration
	disposers         []pluginapi.Disposer

	blobWG sync.WaitGroup
	evtWG  sync.WaitGroup
	seq    atomic.Uint64
}

type sessionState struct {
	mu        sync.Mutex
	openMu    sync.Mutex
	rec       pluginapi.SessionRecord
	status    string
	turnID    string
	adapterID string
	adapter   pluginapi.AgentAdapter
	open      bool
	options   []pluginapi.AgentOption
	blocks    []*block
	blockByID map[string]*block
	pending   []pluginapi.AgentEvent
	loaded    bool
	lastUsed  time.Time
	window    int
	planSteps []any
	metrics   map[string]any
	turnSeen  map[string]bool
}

// New creates a runtime backed by h and store, registers host-projected
// signals and host commands, and loads existing session records.
func New(h *host.Host, store *sessionstore.Store, opts ...Options) *Runtime {
	cfg := Options{MaxWarmSessions: DefaultWarmPoolSize, WindowBlocks: DefaultWindowBlocks, ProjectorInterval: DefaultProjectorInterval, IdleTimeout: 30 * time.Minute}
	if len(opts) > 0 {
		o := opts[0]
		if o.MaxWarmSessions > 0 {
			cfg.MaxWarmSessions = o.MaxWarmSessions
		}
		if o.WindowBlocks > 0 {
			cfg.WindowBlocks = o.WindowBlocks
		}
		if o.ProjectorInterval > 0 {
			cfg.ProjectorInterval = o.ProjectorInterval
		}
		if o.IdleTimeout > 0 {
			cfg.IdleTimeout = o.IdleTimeout
		}
	}
	r := &Runtime{
		host:              h,
		store:             store,
		sessions:          map[string]*sessionState{},
		dirty:             map[string]bool{},
		maxWarm:           clampInt(cfg.MaxWarmSessions, 1, 64),
		windowBlocks:      clampInt(cfg.WindowBlocks, 10, 2000),
		projectorInterval: cfg.ProjectorInterval,
		idleTimeout:       cfg.IdleTimeout,
	}
	if r.projectorInterval <= 0 {
		r.projectorInterval = DefaultProjectorInterval
	}
	if h != nil {
		r.registerSignals()
		r.registerCommands()
	}
	r.loadIndex()
	if h != nil {
		r.projectSessionSignals()
		r.projectWorkspace()
		r.flushActiveMeta()
	}
	return r
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func (r *Runtime) registerSignals() {
	r.host.EnsureSignal("sessions.list", []any{})
	r.host.EnsureSignal("sessions.view", []any{})
	r.host.EnsureSignal("sessions.view_empty", false)
	r.host.EnsureSignal("agent.timeline", []any{})
	r.host.EnsureSignal("agent.has_earlier", false)
	r.host.EnsureSignal("agent.active.status", "idle")
	r.host.EnsureSignal("agent.active.session", "")
	r.host.EnsureSignal("agent.active.turn", "")
	r.host.EnsureSignal("agent.active.adapter", "")
	r.host.EnsureSignal("agent.active.adapter_label", "Select agent ▾")
	r.host.EnsureSignal("agent.interactions", []any{})
	r.host.EnsureSignal("agent.metrics", map[string]any{})
	r.host.EnsureSignal("agent.options", []any{})
	r.host.EnsureSignal("agent.adapters", []any{})
	r.host.EnsureSignal("agent.plan", []any{})
	r.host.EnsureSignal("agent.running", false)
	r.host.EnsureSignal("workspace.active", "")
	r.host.EnsureSignal("workspace.active_name", "")
}

func (r *Runtime) registerCommands() {
	regs := []struct {
		name    string
		handler pluginapi.CommandHandler
	}{
		{"agentrt.send", r.cmdSend},
		{"agentrt.cancel", r.cmdCancel},
		{"session.new", r.cmdNewSession},
		{"session.switch", r.cmdSwitchSession},
		{"session.handoff", r.cmdHandoff},
		{"session.set_adapter", r.cmdSetAdapter},
		{"session.set_option", r.cmdSetOption},
		{"session.delete", r.cmdDeleteSession},
		{"session.rename", r.cmdRenameSession},
		{"session.archive", r.cmdArchiveSession},
		{"session.copy_id", r.cmdCopySessionID},
		{"session.search", r.cmdSearch},
		{"session.view.refresh", r.cmdRefreshSessionView},
		{"session.load_earlier", r.cmdLoadEarlier},
		{"workspace.add", r.cmdAddWorkspace},
		{"workspace.select", r.cmdSelectWorkspace},
		{"interaction.reply", r.cmdInteractionReply},
		{"tool.expand", r.cmdToolExpand},
	}
	for _, reg := range regs {
		r.disposers = append(r.disposers, r.host.RegisterCommand(reg.name, reg.handler))
	}
}

func (r *Runtime) syncProviders() {
	if r.store == nil || r.host == nil {
		return
	}
	r.store.SetStoreProvider(r.host.SessionStoreProvider())
	r.store.SetSearchProvider(r.host.SessionSearchProvider())
}

func (r *Runtime) loadIndex() {
	if r.store == nil {
		return
	}
	r.syncProviders()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	records, err := r.store.LoadIndex(ctx)
	if err != nil {
		return
	}
	r.mu.Lock()
	for _, rec := range records {
		if rec.ID == "" {
			continue
		}
		if _, exists := r.sessions[rec.ID]; exists {
			continue
		}
		status := rec.Status
		switch status {
		case "":
			status = "idle"
		case "running", "waiting_interaction", "cancelling":
			// Backend processes do not survive a host restart; sessions resume
			// lazily through backend_ref when the user sends another prompt.
			status = "idle"
		}
		if rec.Status != status {
			rec.Status = status
		}
		if rec.CWD != "" {
			r.addWorkspaceLocked(rec.CWD)
		}
		st := &sessionState{
			rec:       cloneRecord(rec),
			status:    status,
			adapterID: rec.AdapterID,
			blockByID: map[string]*block{},
			window:    r.windowBlocks,
			turnSeen:  map[string]bool{},
			lastUsed:  rec.UpdatedAt,
		}
		r.sessions[rec.ID] = st
	}
	r.mu.Unlock()
}

func cloneRecord(rec pluginapi.SessionRecord) pluginapi.SessionRecord {
	out := rec
	out.BackendRef = cloneMap(rec.BackendRef)
	out.Meta = cloneMap(rec.Meta)
	return out
}

func cloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		return cloneMap(x)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = cloneValue(x[i])
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

// Close unregisters host commands and closes all open backend sessions.
func (r *Runtime) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	if r.flushTimer != nil {
		r.flushTimer.Stop()
		r.flushTimer = nil
	}
	disposers := append([]pluginapi.Disposer(nil), r.disposers...)
	r.disposers = nil
	sessions := make([]*sessionState, 0, len(r.sessions))
	for _, st := range r.sessions {
		sessions = append(sessions, st)
	}
	r.mu.Unlock()
	for i := len(disposers) - 1; i >= 0; i-- {
		disposers[i]()
	}
	r.Flush()
	for _, st := range sessions {
		st.openMu.Lock()
		st.mu.Lock()
		adapter := st.adapter
		open := st.open
		id := st.rec.ID
		st.open = false
		st.adapter = nil
		st.mu.Unlock()
		if open && adapter != nil {
			_ = adapter.CloseSession(context.Background(), id)
		}
		st.openMu.Unlock()
	}
	r.evtWG.Wait()
	r.blobWG.Wait()
}

func (r *Runtime) isClosed() bool {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	return closed
}

func (r *Runtime) nextID(prefix string) string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s%x", prefix, time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(buf[:])
}

func (r *Runtime) getSession(id string) (*sessionState, error) {
	r.mu.Lock()
	st, ok := r.sessions[id]
	r.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("session %q not found", id)
	}
	return st, nil
}

func (r *Runtime) activeSession() (*sessionState, error) {
	r.mu.Lock()
	id := r.activeID
	st := r.sessions[id]
	r.mu.Unlock()
	if st == nil {
		return nil, fmt.Errorf("no active session")
	}
	return st, nil
}

// ActiveSessionID returns the active session id.
func (r *Runtime) ActiveSessionID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.activeID
}

func (r *Runtime) defaultAdapterID() string {
	if r.host == nil {
		return ""
	}
	adapters := r.host.AgentAdapters()
	if len(adapters) == 0 {
		return ""
	}
	for _, reg := range adapters {
		if reg.Desc.ID == "loomos/model-echo" {
			return reg.Desc.ID
		}
	}
	return adapters[0].Desc.ID
}

func (r *Runtime) adapterFor(id string) (host.RegisteredAdapter, error) {
	if r.host == nil {
		return host.RegisteredAdapter{}, fmt.Errorf("no host available")
	}
	if id == "" {
		id = r.defaultAdapterID()
	}
	if id == "" {
		return host.RegisteredAdapter{}, fmt.Errorf("no agent adapter registered")
	}
	reg, ok := r.host.AgentAdapterByID(id)
	if !ok {
		return host.RegisteredAdapter{}, fmt.Errorf("agent adapter %q is not registered", id)
	}
	return reg, nil
}

// ActiveWorkspace returns the folder currently selected as the workspace, or
// the empty string when no workspace has been selected yet.
func (r *Runtime) ActiveWorkspace() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.workspace
}

func normalizeWorkspacePath(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	return filepath.Clean(path)
}

func (r *Runtime) addWorkspaceLocked(path string) bool {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return false
	}
	for _, ws := range r.workspaces {
		if ws == path {
			return false
		}
	}
	r.workspaces = append(r.workspaces, path)
	return true
}

// AddWorkspace records path in the workspace list. It returns true when the
// workspace was not already known.
func (r *Runtime) AddWorkspace(path string) bool {
	r.mu.Lock()
	added := r.addWorkspaceLocked(path)
	r.mu.Unlock()
	if added {
		r.projectSessionSignals()
	}
	return added
}

// Workspaces returns a copy of the known workspace paths.
func (r *Runtime) Workspaces() []string {
	r.mu.Lock()
	out := append([]string(nil), r.workspaces...)
	r.mu.Unlock()
	return out
}

// SetWorkspace selects path as the active workspace and projects it to the UI.
func (r *Runtime) SetWorkspace(path string) {
	r.mu.Lock()
	r.workspace = normalizeWorkspacePath(path)
	r.mu.Unlock()
	r.projectWorkspace()
	r.projectSessionSignals()
}

func (r *Runtime) projectWorkspace() {
	if r.host == nil {
		return
	}
	path := r.ActiveWorkspace()
	r.host.SetSignalValueIfExists("workspace.active", path)
	r.host.SetSignalValueIfExists("workspace.active_name", workspaceName(path))
}

func workspaceName(path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	cleaned := filepath.Clean(path)
	base := filepath.Base(cleaned)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return cleaned
	}
	return base
}

// EnsureWorkspace returns the active workspace, opening the host's native
// folder chooser when none has been selected. It returns ("", nil) when the
// user cancels the chooser.
func (r *Runtime) EnsureWorkspace(ctx context.Context) (string, error) {
	r.workspaceMu.Lock()
	defer r.workspaceMu.Unlock()
	if ws := r.ActiveWorkspace(); ws != "" {
		return ws, nil
	}
	if r.host == nil {
		return "", fmt.Errorf("workspace selection requires a host")
	}
	return r.pickWorkspace(ctx)
}

// PickWorkspace always opens the folder chooser, adds the selected folder to
// the workspace list and makes it active. It returns ("", nil) on cancel.
func (r *Runtime) PickWorkspace(ctx context.Context) (string, error) {
	r.workspaceMu.Lock()
	defer r.workspaceMu.Unlock()
	return r.pickWorkspace(ctx)
}

func (r *Runtime) pickWorkspace(ctx context.Context) (string, error) {
	if r.host == nil {
		return "", fmt.Errorf("workspace selection requires a host")
	}
	path, ok, err := r.host.PickFolder(ctx, "Select workspace folder", "")
	if err != nil {
		return "", err
	}
	path = normalizeWorkspacePath(path)
	if !ok || path == "" {
		return "", nil
	}
	r.AddWorkspace(path)
	r.SetWorkspace(path)
	return path, nil
}

// NewSession creates a new local session record and makes it active.
func (r *Runtime) NewSession(title, cwd, adapterID string) (pluginapi.SessionRecord, error) {
	if adapterID == "" {
		adapterID = r.defaultAdapterID()
	}
	now := time.Now().UTC()
	if title == "" {
		title = "New session"
	}
	workspace := workspaceName(cwd)
	if workspace == "" {
		workspace = "Default workspace"
	}
	rec := pluginapi.SessionRecord{
		ID:        r.nextID("ls_"),
		Title:     title,
		Workspace: workspace,
		CWD:       cwd,
		AdapterID: adapterID,
		Status:    "idle",
		CreatedAt: now,
		UpdatedAt: now,
		Meta:      map[string]any{},
	}
	st := &sessionState{
		rec:       rec,
		status:    "idle",
		adapterID: adapterID,
		blockByID: map[string]*block{},
		loaded:    true,
		lastUsed:  now,
		window:    r.windowBlocks,
		turnSeen:  map[string]bool{},
		metrics:   map[string]any{},
	}
	r.mu.Lock()
	r.sessions[rec.ID] = st
	r.activeID = rec.ID
	r.mu.Unlock()
	r.persistIndex()
	r.flushSession(rec.ID)
	r.flushActiveMeta()
	return cloneRecord(rec), nil
}

// SwitchSession makes sessionID active, loading its event history lazily
// without spawning a backend process.
func (r *Runtime) SwitchSession(sessionID string) (pluginapi.SessionRecord, error) {
	st, err := r.getSession(sessionID)
	if err != nil {
		return pluginapi.SessionRecord{}, err
	}
	if err := r.ensureLoaded(st); err != nil {
		return pluginapi.SessionRecord{}, err
	}
	r.mu.Lock()
	r.activeID = sessionID
	r.mu.Unlock()
	st.mu.Lock()
	st.lastUsed = time.Now()
	rec := cloneRecord(st.rec)
	st.mu.Unlock()
	if r.host != nil {
		r.host.Emit("session.switched", map[string]any{"session_id": sessionID})
	}
	r.evictIdle()
	r.flushSession(sessionID)
	r.flushActiveMeta()
	return rec, nil
}

// ListSessions returns session records ordered by most recently updated.
func (r *Runtime) ListSessions() []pluginapi.SessionRecord {
	r.mu.Lock()
	states := make([]*sessionState, 0, len(r.sessions))
	for _, st := range r.sessions {
		states = append(states, st)
	}
	active := r.activeID
	r.mu.Unlock()
	out := make([]pluginapi.SessionRecord, 0, len(states))
	for _, st := range states {
		st.mu.Lock()
		rec := cloneRecord(st.rec)
		if st.status != "" {
			rec.Status = st.status
		}
		st.mu.Unlock()
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].ID == active && out[j].ID != active {
			return true
		}
		if out[j].ID == active && out[i].ID != active {
			return false
		}
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// RenameSession changes a session's title and persists the index.
func (r *Runtime) RenameSession(sessionID, title string) error {
	title = strings.TrimSpace(title)
	if title == "" {
		return fmt.Errorf("session title must not be empty")
	}
	st, err := r.getSession(sessionID)
	if err != nil {
		return err
	}
	st.mu.Lock()
	st.rec.Title = title
	st.mu.Unlock()
	r.persistIndex()
	r.flushActiveMeta()
	if r.host != nil {
		r.host.Emit("session.renamed", map[string]any{"session_id": sessionID, "title": title})
	}
	return nil
}

// ArchiveSession marks a session archived so it no longer appears in the
// sidebar view. The session record remains in the ledger.
func (r *Runtime) ArchiveSession(sessionID string) error {
	st, err := r.getSession(sessionID)
	if err != nil {
		return err
	}
	st.mu.Lock()
	if st.rec.Meta == nil {
		st.rec.Meta = map[string]any{}
	}
	st.rec.Meta["archived"] = true
	st.mu.Unlock()
	r.mu.Lock()
	if r.activeID == sessionID {
		r.activeID = ""
	}
	r.mu.Unlock()
	st.openMu.Lock()
	st.mu.Lock()
	adapter := st.adapter
	open := st.open
	st.open = false
	st.adapter = nil
	st.mu.Unlock()
	if open && adapter != nil {
		_ = adapter.CloseSession(context.Background(), sessionID)
	}
	st.openMu.Unlock()
	r.persistIndex()
	r.flushActiveMeta()
	if r.host != nil {
		r.host.Emit("session.archived", map[string]any{"session_id": sessionID})
	}
	return nil
}

// DeleteSession removes a session from memory and storage.
func (r *Runtime) DeleteSession(sessionID string) error {
	r.mu.Lock()
	st, ok := r.sessions[sessionID]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("session %q not found", sessionID)
	}
	delete(r.sessions, sessionID)
	if r.activeID == sessionID {
		r.activeID = ""
		for id := range r.sessions {
			r.activeID = id
			break
		}
	}
	r.mu.Unlock()
	st.openMu.Lock()
	st.mu.Lock()
	adapter := st.adapter
	open := st.open
	st.open = false
	st.adapter = nil
	st.mu.Unlock()
	if open && adapter != nil {
		_ = adapter.CloseSession(context.Background(), sessionID)
	}
	st.openMu.Unlock()
	r.syncProviders()
	if r.store != nil {
		_ = r.store.DeleteSession(context.Background(), sessionID)
	}
	r.persistIndex()
	r.flushAll()
	if r.host != nil {
		r.host.Emit("session.deleted", map[string]any{"session_id": sessionID})
	}
	return nil
}

func (r *Runtime) persistIndex() {
	if r.store == nil {
		return
	}
	records := r.snapshotRecords()
	r.syncProviders()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.store.SaveIndex(ctx, records)
}

func (r *Runtime) snapshotRecords() []pluginapi.SessionRecord {
	r.mu.Lock()
	states := make([]*sessionState, 0, len(r.sessions))
	for _, st := range r.sessions {
		states = append(states, st)
	}
	r.mu.Unlock()
	out := make([]pluginapi.SessionRecord, 0, len(states))
	for _, st := range states {
		st.mu.Lock()
		rec := cloneRecord(st.rec)
		if st.status != "" {
			rec.Status = st.status
		}
		st.mu.Unlock()
		out = append(out, rec)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Search delegates to the session store/provider.
func (r *Runtime) Search(ctx context.Context, query string, limit int) ([]pluginapi.SessionSearchHit, error) {
	if r.store == nil {
		return nil, nil
	}
	r.syncProviders()
	if ctx == nil {
		ctx = context.Background()
	}
	return r.store.Search(ctx, query, limit)
}

// SendPrompt runs the BeforePrompt middleware chain, opens/resumes the backend
// session if needed and dispatches one turn.
func (r *Runtime) SendPrompt(ctx context.Context, sessionID string, text string, meta map[string]any) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var st *sessionState
	var err error
	if sessionID == "" {
		st, err = r.activeSession()
		if err != nil {
			rec, nerr := r.NewSession("New session", "", "")
			if nerr != nil {
				return "", nerr
			}
			st, err = r.getSession(rec.ID)
			if err != nil {
				return "", err
			}
		}
	} else {
		st, err = r.getSession(sessionID)
		if err != nil {
			return "", err
		}
	}
	if err := r.ensureLoaded(st); err != nil {
		return "", err
	}
	ctx = context.Background()
	turnID := r.nextID("turn_")
	st.mu.Lock()
	sid := st.rec.ID
	req := pluginapi.PromptRequest{
		SessionID: sid,
		TurnID:    turnID,
		Text:      text,
		Mode:      "prompt",
		AdapterID: st.adapterID,
		CWD:       st.rec.CWD,
		Options:   optionMap(st.options),
		Meta:      cloneMap(meta),
	}
	if req.Meta == nil {
		req.Meta = map[string]any{}
	}
	if recMeta := st.rec.Meta; recMeta != nil {
		if hc, ok := recMeta["handoff_context"].(string); ok && strings.TrimSpace(hc) != "" {
			req.Meta["handoff_context"] = hc
			if strings.TrimSpace(req.Text) != "" {
				req.Text = hc + "\n\nUser request:\n" + req.Text
			} else {
				req.Text = hc
			}
			delete(recMeta, "handoff_context")
		}
	}
	st.mu.Unlock()

	if r.host != nil {
		for _, mw := range r.host.AgentMiddlewares() {
			if mw.BeforePrompt == nil {
				continue
			}
			next, abort, err := mw.BeforePrompt(ctx, req)
			if err != nil {
				r.setStatus(sid, "error", turnID, err.Error(), "middleware_error")
				return "", err
			}
			if abort != "" {
				r.setStatus(sid, "idle", turnID, abort, "aborted")
				if r.host != nil {
					r.host.SetSignalValueIfExists("agent.status", abort)
				}
				return "", fmt.Errorf("prompt aborted: %s", abort)
			}
			req = next
		}
	}

	adapterID := req.AdapterID
	if adapterID == "" {
		adapterID = st.currentAdapterID()
	}
	if adapterID == "" {
		adapterID = r.defaultAdapterID()
	}
	adapter, err := r.ensureAdapterOpen(st, adapterID)
	if err != nil {
		r.setStatus(sid, "error", turnID, err.Error(), "adapter_error")
		if r.host != nil {
			r.host.SetSignalValueIfExists("agent.status", "Model plugin unavailable")
		}
		return "", err
	}

	st.mu.Lock()
	st.turnID = req.TurnID
	st.status = "running"
	st.rec.Status = "running"
	st.rec.UpdatedAt = time.Now().UTC()
	st.rec.AdapterID = adapterID
	st.lastUsed = time.Now()
	st.mu.Unlock()
	r.persistIndex()
	// Record the user turn in the timeline ledger before dispatching.
	_, _ = r.applyIncomingEvent(st, pluginapi.AgentEvent{
		Type:      "text",
		SessionID: sid,
		TurnID:    req.TurnID,
		BlockID:   req.TurnID + ":user",
		Payload:   map[string]any{"role": "user", "text": req.Text, "done": true},
	})
	r.flushSession(sid)
	r.flushActiveMeta()

	prompt := pluginapi.AgentPromptRequest{
		SessionID: sid,
		TurnID:    req.TurnID,
		Text:      req.Text,
		Mode:      req.Mode,
		Meta:      req.Meta,
	}
	if err := adapter.SendPrompt(ctx, prompt); err != nil {
		r.setStatus(sid, "error", req.TurnID, err.Error(), "prompt_error")
		return "", err
	}
	st.mu.Lock()
	running := st.status != "idle" && st.status != "error"
	st.mu.Unlock()
	if running {
		r.flushSession(sid)
		r.flushActiveMeta()
	}
	r.evictIdle()
	return req.TurnID, nil
}

func optionMap(opts []pluginapi.AgentOption) map[string]string {
	out := map[string]string{}
	for _, o := range opts {
		if o.ID != "" {
			out[o.ID] = o.Value
		}
	}
	return out
}

func (st *sessionState) currentAdapterID() string {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.adapterID
}

func (r *Runtime) ensureLoaded(st *sessionState) error {
	st.mu.Lock()
	if st.loaded {
		st.mu.Unlock()
		return nil
	}
	sid := st.rec.ID
	st.mu.Unlock()
	if r.store != nil {
		r.syncProviders()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		events, err := r.store.LoadEvents(ctx, sid, 0, 0)
		cancel()
		if err != nil {
			return err
		}
		st.mu.Lock()
		for _, ev := range events {
			r.replayEventLocked(st, ev)
		}
		st.loaded = true
		st.mu.Unlock()
	} else {
		st.mu.Lock()
		st.loaded = true
		st.mu.Unlock()
	}
	r.flushSession(sid)
	return nil
}

func (r *Runtime) ensureAdapterOpen(st *sessionState, adapterID string) (pluginapi.AgentAdapter, error) {
	st.openMu.Lock()
	defer st.openMu.Unlock()
	st.mu.Lock()
	if st.open && st.adapter != nil && (adapterID == "" || st.adapterID == adapterID) {
		adapter := st.adapter
		st.mu.Unlock()
		return adapter, nil
	}
	oldAdapter := st.adapter
	oldOpen := st.open
	oldID := st.rec.ID
	prevAdapterID := st.adapterID
	st.open = false
	st.adapter = nil
	req := pluginapi.AgentOpenRequest{
		SessionID:  st.rec.ID,
		CWD:        st.rec.CWD,
		BackendRef: cloneMap(st.rec.BackendRef),
		Options:    optionMap(st.options),
		Sink:       &streamSink{rt: r, sessionID: st.rec.ID},
	}
	st.mu.Unlock()
	if oldOpen && oldAdapter != nil && prevAdapterID != adapterID {
		_ = oldAdapter.CloseSession(context.Background(), oldID)
	}
	reg, err := r.adapterFor(adapterID)
	if err != nil {
		return nil, err
	}
	res, err := reg.Adapter.OpenSession(context.Background(), req)
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	if res.BackendRef != nil {
		st.rec.BackendRef = cloneMap(res.BackendRef)
	}
	if len(res.Options) > 0 {
		st.options = append([]pluginapi.AgentOption(nil), res.Options...)
	}
	if strings.TrimSpace(res.Title) != "" && (st.rec.Title == "" || st.rec.Title == "New session") {
		st.rec.Title = res.Title
	}
	st.adapterID = reg.Desc.ID
	st.rec.AdapterID = reg.Desc.ID
	st.adapter = reg.Adapter
	st.open = true
	st.rec.UpdatedAt = time.Now().UTC()
	st.mu.Unlock()
	r.persistIndex()
	r.flushActiveMeta()
	return reg.Adapter, nil
}

// Cancel requests cancellation of a running turn.
func (r *Runtime) Cancel(ctx context.Context, sessionID string, turnID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var st *sessionState
	var err error
	if sessionID == "" {
		st, err = r.activeSession()
	} else {
		st, err = r.getSession(sessionID)
	}
	if err != nil {
		return err
	}
	st.mu.Lock()
	sid := st.rec.ID
	if turnID == "" {
		turnID = st.turnID
	}
	adapter := st.adapter
	st.status = "cancelling"
	st.rec.Status = "cancelling"
	st.mu.Unlock()
	r.flushSession(sid)
	r.flushActiveMeta()
	if adapter == nil {
		return fmt.Errorf("session %s has no open adapter", sid)
	}
	return adapter.Cancel(ctx, sid, turnID)
}

// SetOption updates a runtime option for a session and notifies its adapter.
func (r *Runtime) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var st *sessionState
	var err error
	if sessionID == "" {
		st, err = r.activeSession()
	} else {
		st, err = r.getSession(sessionID)
	}
	if err != nil {
		return err
	}
	st.mu.Lock()
	sid := st.rec.ID
	found := false
	for i := range st.options {
		if st.options[i].ID == optionID {
			st.options[i].Value = value
			found = true
			break
		}
	}
	if !found {
		st.options = append(st.options, pluginapi.AgentOption{ID: optionID, Label: optionID, Value: value})
	}
	if st.rec.Meta == nil {
		st.rec.Meta = map[string]any{}
	}
	st.rec.Meta["option."+optionID] = value
	adapter := st.adapter
	st.mu.Unlock()
	r.flushActiveMeta()
	if adapter != nil {
		return adapter.SetOption(ctx, sid, optionID, value)
	}
	return nil
}

// ReplyInteraction resolves a pending interaction and dispatches the reply.
func (r *Runtime) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if reply.SessionID == "" {
		st, err := r.activeSession()
		if err != nil {
			return err
		}
		reply.SessionID = st.rec.ID
	}
	st, err := r.getSession(reply.SessionID)
	if err != nil {
		return err
	}
	st.mu.Lock()
	if reply.RequestID == "" {
		for _, b := range st.blocks {
			if b.kind == "interaction" && b.interactionStatus == "pending" {
				reply.RequestID = b.requestID
				break
			}
		}
	}
	block := st.blockByID[interactionBlockKey(reply.RequestID)]
	if block != nil && block.kind == "interaction" {
		if reply.Cancelled {
			block.interactionStatus = "cancelled"
			block.resolution = "cancelled"
		} else {
			block.interactionStatus = "resolved"
			block.resolution = reply.OptionID
			if reply.Text != "" {
				if block.resolution != "" {
					block.resolution += ": " + reply.Text
				} else {
					block.resolution = reply.Text
				}
			}
		}
	}
	adapter := st.adapter
	sid := st.rec.ID
	stillPending := false
	for _, b := range st.blocks {
		if b.kind == "interaction" && b.interactionStatus == "pending" {
			stillPending = true
			break
		}
	}
	if !stillPending && st.status == "waiting_interaction" {
		st.status = "running"
		st.rec.Status = "running"
	}
	st.rec.UpdatedAt = time.Now().UTC()
	st.mu.Unlock()
	r.flushSession(sid)
	r.flushActiveMeta()
	if adapter == nil {
		return fmt.Errorf("session %s has no open adapter", sid)
	}
	return adapter.ReplyInteraction(ctx, reply)
}

// Handoff creates a new session on targetAdapterID carrying structured context
// from srcSessionID.
func (r *Runtime) Handoff(ctx context.Context, srcSessionID string, targetAdapterID string, firstPrompt string) (pluginapi.SessionRecord, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	src, err := r.getSession(srcSessionID)
	if err != nil {
		return pluginapi.SessionRecord{}, err
	}
	if err := r.ensureLoaded(src); err != nil {
		return pluginapi.SessionRecord{}, err
	}
	r.syncProviders()
	handoffCtx := ""
	if r.host != nil {
		mws := r.host.AgentMiddlewares()
		for i := len(mws) - 1; i >= 0; i-- {
			if mws[i].HandoffBuilder == nil {
				continue
			}
			built, err := mws[i].HandoffBuilder(ctx, srcSessionID, targetAdapterID)
			if err != nil {
				return pluginapi.SessionRecord{}, err
			}
			if strings.TrimSpace(built) != "" {
				handoffCtx = built
				break
			}
		}
	}
	if handoffCtx == "" {
		handoffCtx = r.buildDefaultHandoff(src)
	}
	src.mu.Lock()
	title := src.rec.Title
	cwd := src.rec.CWD
	src.mu.Unlock()
	if title == "" {
		title = "Session"
	}
	rec, err := r.NewSession("Handoff: "+title, cwd, targetAdapterID)
	if err != nil {
		return pluginapi.SessionRecord{}, err
	}
	dst, err := r.getSession(rec.ID)
	if err != nil {
		return pluginapi.SessionRecord{}, err
	}
	dst.mu.Lock()
	dst.rec.ParentSessionID = srcSessionID
	if dst.rec.Meta == nil {
		dst.rec.Meta = map[string]any{}
	}
	dst.rec.Meta["handoff_from"] = srcSessionID
	dst.rec.Meta["handoff_context"] = handoffCtx
	for k, v := range map[string]any{
		"handoff_from": srcSessionID,
		"context":      handoffCtx,
	} {
		dst.rec.Meta[k] = v
	}
	dst.mu.Unlock()
	if r.host != nil {
		r.host.Emit("session.created", map[string]any{
			"session_id":        rec.ID,
			"parent_session_id": srcSessionID,
			"harness":           "handoff",
		})
	}
	r.persistIndex()
	r.flushSession(rec.ID)
	if strings.TrimSpace(firstPrompt) != "" {
		if _, err := r.SendPrompt(ctx, rec.ID, firstPrompt, nil); err != nil {
			return cloneRecord(rec), err
		}
	}
	return cloneRecord(rec), nil
}

func (r *Runtime) buildDefaultHandoff(src *sessionState) string {
	src.mu.Lock()
	items := r.projectBlocksLocked(src, false)
	title := src.rec.Title
	id := src.rec.ID
	src.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Continuing from session %s (%s).\n\nRecent context:\n", id, title)
	start := 0
	if len(items) > 30 {
		start = len(items) - 30
	}
	for _, item := range items[start:] {
		kind, _ := item["kind"].(string)
		text, _ := item["text"].(string)
		role, _ := item["role"].(string)
		name, _ := item["name"].(string)
		switch kind {
		case "text":
			if strings.TrimSpace(text) == "" {
				continue
			}
			if role == "" {
				role = "assistant"
			}
			fmt.Fprintf(&b, "%s: %s\n", role, truncateString(text, 1200))
		case "tool_call":
			fmt.Fprintf(&b, "tool %s: %s\n", name, truncateString(text, 400))
		}
		if b.Len() > 16000 {
			break
		}
	}
	return b.String()
}

func truncateString(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// Flush forces pending projections and event log writes to complete.
func (r *Runtime) Flush() {
	r.mu.Lock()
	ids := make([]string, 0, len(r.sessions))
	for id := range r.sessions {
		ids = append(ids, id)
		r.dirty[id] = false
	}
	if r.flushTimer != nil {
		r.flushTimer.Stop()
		r.flushTimer = nil
	}
	r.mu.Unlock()
	for _, id := range ids {
		r.flushSession(id)
	}
	r.evtWG.Wait()
	r.blobWG.Wait()
}

// RuntimePolicy returns the effective policy after middleware overrides.
func (r *Runtime) RuntimePolicy() pluginapi.RuntimePolicy {
	policy := pluginapi.RuntimePolicy{
		MaxWarmSessions: r.maxWarm,
		IdleTimeoutMS:   int(r.idleTimeout / time.Millisecond),
	}
	if r.host == nil {
		return policy
	}
	for _, mw := range r.host.AgentMiddlewares() {
		if mw.RuntimePolicy != nil {
			policy = mw.RuntimePolicy(context.Background(), policy)
		}
	}
	return policy
}

func (r *Runtime) applyPolicy() {
	p := r.RuntimePolicy()
	r.mu.Lock()
	if p.MaxWarmSessions > 0 {
		r.maxWarm = clampInt(p.MaxWarmSessions, 1, 64)
	}
	if p.IdleTimeoutMS > 0 {
		r.idleTimeout = time.Duration(clampInt(p.IdleTimeoutMS, 1000, 24*3600*1000)) * time.Millisecond
	}
	r.mu.Unlock()
}

func (r *Runtime) evictIdle() {
	r.applyPolicy()
	r.mu.Lock()
	maxWarm := r.maxWarm
	r.mu.Unlock()
	type candidate struct {
		id       string
		lastUsed time.Time
	}
	r.mu.Lock()
	states := make([]*sessionState, 0, len(r.sessions))
	for _, st := range r.sessions {
		states = append(states, st)
	}
	r.mu.Unlock()
	var openIdle []candidate
	openCount := 0
	for _, st := range states {
		st.mu.Lock()
		isOpen := st.open
		pinned := st.rec.ID == r.ActiveSessionID() || st.status == "running" || st.status == "waiting_interaction" || st.status == "cancelling"
		last := st.lastUsed
		id := st.rec.ID
		st.mu.Unlock()
		if isOpen {
			openCount++
		}
		if isOpen && !pinned {
			openIdle = append(openIdle, candidate{id: id, lastUsed: last})
		}
	}
	if openCount <= maxWarm {
		return
	}
	sort.Slice(openIdle, func(i, j int) bool { return openIdle[i].lastUsed.Before(openIdle[j].lastUsed) })
	need := openCount - maxWarm
	for _, c := range openIdle {
		if need <= 0 {
			break
		}
		st, err := r.getSession(c.id)
		if err != nil {
			continue
		}
		st.openMu.Lock()
		st.mu.Lock()
		if !st.open || st.status == "running" || st.status == "waiting_interaction" || st.status == "cancelling" || st.rec.ID == r.ActiveSessionID() {
			st.mu.Unlock()
			st.openMu.Unlock()
			continue
		}
		adapter := st.adapter
		id := st.rec.ID
		st.open = false
		st.adapter = nil
		st.mu.Unlock()
		if adapter != nil {
			_ = adapter.CloseSession(context.Background(), id)
		}
		st.openMu.Unlock()
		need--
	}
}

func (r *Runtime) setStatus(sessionID, state, turnID, message, code string) {
	st, err := r.getSession(sessionID)
	if err != nil {
		return
	}
	st.mu.Lock()
	st.status = state
	st.rec.Status = state
	st.rec.UpdatedAt = time.Now().UTC()
	if turnID != "" {
		st.turnID = turnID
	}
	if code != "" || message != "" {
		r.applyEventLocked(st, pluginapi.AgentEvent{
			Type:      "status",
			SessionID: sessionID,
			TurnID:    turnID,
			Payload: map[string]any{
				"state":   state,
				"message": message,
				"code":    code,
			},
		})
	}
	st.mu.Unlock()
	r.persistIndex()
	r.flushSession(sessionID)
	r.flushActiveMeta()
}

// --- host command handlers ---

func (r *Runtime) cmdSend(ctx context.Context, args []any) (any, error) {
	sessionID := ""
	text := ""
	var meta map[string]any
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i == 0 {
				text = v
			} else if i == 1 && sessionID == "" {
				sessionID = v
			}
		case map[string]any:
			if s, ok := v["text"].(string); ok {
				text = s
			}
			if s, ok := v["session_id"].(string); ok {
				sessionID = s
			}
			if m, ok := v["meta"].(map[string]any); ok {
				meta = m
			}
		}
	}
	if strings.TrimSpace(text) == "" && r.host != nil {
		if v, ok := r.host.SignalValue("agent.draft"); ok {
			text, _ = v.(string)
		}
	}
	if strings.TrimSpace(text) == "" {
		if r.host != nil {
			r.host.SetSignalValueIfExists("agent.status", "Type a message first")
		}
		return nil, nil
	}
	if r.host != nil {
		r.host.SetSignalValueIfExists("agent.draft", "")
		r.host.SetSignalValueIfExists("agent.empty", false)
		r.host.SetSignalValueIfExists("agent.status", "Thinking...")
	}
	turnID, err := r.SendPrompt(ctx, sessionID, strings.TrimSpace(text), meta)
	if err != nil {
		if r.host != nil {
			r.host.SetSignalValueIfExists("agent.status", "Model plugin unavailable")
		}
		return nil, err
	}
	if r.host != nil {
		r.host.SetSignalValueIfExists("agent.status", "Ready")
	}
	// Legacy compatibility: keep agent.messages mirrored with assistant reply.
	if r.host != nil {
		if v, ok := r.host.SignalValue("agent.last_reply"); ok {
			_ = v
		}
	}
	return turnID, nil
}

func (r *Runtime) cmdCancel(ctx context.Context, args []any) (any, error) {
	sessionID, turnID := "", ""
	if len(args) > 0 {
		sessionID, _ = args[0].(string)
	}
	if len(args) > 1 {
		turnID, _ = args[1].(string)
	}
	if err := r.Cancel(ctx, sessionID, turnID); err != nil {
		return nil, err
	}
	return nil, nil
}

func (r *Runtime) cmdNewSession(ctx context.Context, args []any) (any, error) {
	title, cwd, adapterID := "", "", ""
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i == 0 {
				title = v
			} else if i == 1 {
				cwd = v
			} else if i == 2 {
				adapterID = v
			}
		case map[string]any:
			if s, ok := v["title"].(string); ok {
				title = s
			}
			if s, ok := v["cwd"].(string); ok {
				cwd = s
			}
			if s, ok := v["adapter_id"].(string); ok {
				adapterID = s
			}
		}
	}
	if cwd == "" {
		ws, err := r.EnsureWorkspace(ctx)
		if err != nil {
			return nil, err
		}
		if ws == "" {
			// The user dismissed the folder chooser; do not create a session.
			return nil, nil
		}
		cwd = ws
	}
	rec, err := r.NewSession(title, cwd, adapterID)
	if err != nil {
		return nil, err
	}
	if r.host != nil {
		r.host.Emit("session.created", map[string]any{"session_id": rec.ID})
	}
	return rec.ID, nil
}

func (r *Runtime) cmdSwitchSession(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("session.switch requires a session id")
	}
	id, _ := args[0].(string)
	rec, err := r.SwitchSession(id)
	if err != nil {
		return nil, err
	}
	return rec.ID, nil
}

func (r *Runtime) cmdHandoff(ctx context.Context, args []any) (any, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("session.handoff requires [src_session_id, target_adapter_id]")
	}
	src, _ := args[0].(string)
	target, _ := args[1].(string)
	prompt := ""
	if len(args) > 2 {
		prompt, _ = args[2].(string)
	}
	rec, err := r.Handoff(ctx, src, target, prompt)
	if err != nil {
		return nil, err
	}
	return rec.ID, nil
}

func (r *Runtime) cmdSetAdapter(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("session.set_adapter requires an adapter id")
	}
	adapterID, _ := args[0].(string)
	sessionID := ""
	if len(args) > 1 {
		sessionID, _ = args[1].(string)
	}
	var st *sessionState
	var err error
	if sessionID == "" {
		st, err = r.activeSession()
	} else {
		st, err = r.getSession(sessionID)
	}
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	st.adapterID = adapterID
	st.rec.AdapterID = adapterID
	st.mu.Unlock()
	r.persistIndex()
	r.flushActiveMeta()
	return adapterID, nil
}

func (r *Runtime) cmdSetOption(ctx context.Context, args []any) (any, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("session.set_option requires [option_id, value]")
	}
	optID, _ := args[0].(string)
	val, _ := args[1].(string)
	sessionID := ""
	if len(args) > 2 {
		sessionID, _ = args[2].(string)
	}
	if err := r.SetOption(ctx, sessionID, optID, val); err != nil {
		return nil, err
	}
	return val, nil
}

func (r *Runtime) cmdDeleteSession(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("session.delete requires a session id")
	}
	id, _ := args[0].(string)
	if err := r.DeleteSession(id); err != nil {
		return nil, err
	}
	return nil, nil
}

func (r *Runtime) cmdRenameSession(ctx context.Context, args []any) (any, error) {
	if len(args) < 2 {
		return nil, fmt.Errorf("session.rename requires [session_id, title]")
	}
	id, _ := args[0].(string)
	title, _ := args[1].(string)
	if err := r.RenameSession(id, title); err != nil {
		return nil, err
	}
	return strings.TrimSpace(title), nil
}

func (r *Runtime) cmdArchiveSession(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("session.archive requires a session id")
	}
	id, _ := args[0].(string)
	if err := r.ArchiveSession(id); err != nil {
		return nil, err
	}
	return id, nil
}

func (r *Runtime) cmdCopySessionID(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("session.copy_id requires a session id")
	}
	id, _ := args[0].(string)
	if id == "" {
		return nil, fmt.Errorf("session.copy_id requires a session id")
	}
	if _, err := r.getSession(id); err != nil {
		return nil, err
	}
	if r.host == nil {
		return nil, fmt.Errorf("clipboard requires a host")
	}
	if err := r.host.WriteClipboard(id); err != nil {
		return nil, err
	}
	return id, nil
}

func (r *Runtime) cmdSearch(ctx context.Context, args []any) (any, error) {
	query := ""
	limit := 20
	if len(args) > 0 {
		query, _ = args[0].(string)
	}
	if len(args) > 1 {
		if n, ok := toInt(args[1]); ok {
			limit = n
		}
	}
	hits, err := r.Search(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	out := make([]any, len(hits))
	for i, hit := range hits {
		out[i] = map[string]any{"session_id": hit.SessionID, "title": hit.Title, "snippet": hit.Snippet, "score": hit.Score}
	}
	return out, nil
}

func (r *Runtime) cmdRefreshSessionView(ctx context.Context, args []any) (any, error) {
	r.projectSessionSignals()
	return nil, nil
}

func (r *Runtime) cmdAddWorkspace(ctx context.Context, args []any) (any, error) {
	return r.PickWorkspace(ctx)
}

func (r *Runtime) cmdSelectWorkspace(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, nil
	}
	path, _ := args[0].(string)
	path = normalizeWorkspacePath(path)
	if path == "" {
		return nil, nil
	}
	r.AddWorkspace(path)
	r.SetWorkspace(path)
	return path, nil
}

func (r *Runtime) cmdLoadEarlier(ctx context.Context, args []any) (any, error) {
	sessionID := ""
	count := r.windowBlocks
	if len(args) > 0 {
		if s, ok := args[0].(string); ok && s != "" {
			sessionID = s
		} else if n, ok := toInt(args[0]); ok {
			count = n
		}
	}
	if len(args) > 1 {
		if n, ok := toInt(args[1]); ok {
			count = n
		}
	}
	st, err := r.sessionOrActive(sessionID)
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	if count < r.windowBlocks {
		count = r.windowBlocks
	}
	st.window += count
	st.mu.Unlock()
	r.flushSession(st.rec.ID)
	return st.window, nil
}

func (r *Runtime) sessionOrActive(sessionID string) (*sessionState, error) {
	if sessionID == "" {
		return r.activeSession()
	}
	return r.getSession(sessionID)
}

func (r *Runtime) cmdInteractionReply(ctx context.Context, args []any) (any, error) {
	reply := pluginapi.AgentInteractionReply{}
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			switch i {
			case 0:
				reply.RequestID = v
			case 1:
				reply.OptionID = v
			case 2:
				reply.SessionID = v
			}
		case map[string]any:
			if s, ok := v["request_id"].(string); ok {
				reply.RequestID = s
			}
			if s, ok := v["option_id"].(string); ok {
				reply.OptionID = s
			}
			if s, ok := v["text"].(string); ok {
				reply.Text = s
			}
			if s, ok := v["session_id"].(string); ok {
				reply.SessionID = s
			}
			if b, ok := v["cancelled"].(bool); ok {
				reply.Cancelled = b
			}
		}
	}
	if err := r.ReplyInteraction(ctx, reply); err != nil {
		return nil, err
	}
	return nil, nil
}

func (r *Runtime) cmdToolExpand(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("tool.expand requires a call id")
	}
	callID, _ := args[0].(string)
	offset, limit := 0, 200
	if len(args) > 1 {
		if n, ok := toInt(args[1]); ok {
			offset = n
		}
	}
	if len(args) > 2 {
		if n, ok := toInt(args[2]); ok {
			limit = n
		}
	}
	sessionID := ""
	if len(args) > 3 {
		sessionID, _ = args[3].(string)
	}
	return r.ExpandToolOutput(ctx, sessionID, callID, offset, limit)
}

func toInt(v any) (int, bool) {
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
	case uint:
		return int(n), true
	case uint64:
		return int(n), true
	default:
		return 0, false
	}
}
