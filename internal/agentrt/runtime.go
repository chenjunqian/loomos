// Package agentrt is the compiled-Go agent runtime: adapter registry access,
// warm session pool, normalized event ingestion, timeline projection, session
// ledger persistence and control-plane middleware.
package agentrt

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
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

	mu                 sync.Mutex
	emitCount          int
	emitWait           chan struct{}
	sessions           map[string]*sessionState
	activeID           string
	preferredAdapter   string
	preferredModel     string
	adapterModels      map[string]pluginapi.AgentOption
	workspace          string
	lastWorkspaceEvent string
	workspaces         []string
	workspaceNames     map[string]string
	workspaceCollapsed map[string]bool
	workspaceCreated   map[string]time.Time
	workspaceSeq       map[string]uint64
	workspaceSeqNext   uint64
	workspaceMu        sync.Mutex
	activateMu         sync.Mutex
	dirty              map[string]bool
	flushTimer         *time.Timer
	closed             bool
	maxWarm            int
	windowBlocks       int
	projectorInterval  time.Duration
	idleTimeout        time.Duration
	disposers          []pluginapi.Disposer

	blobWG sync.WaitGroup
	evtWG  sync.WaitGroup
	seq    atomic.Uint64
}

type sessionState struct {
	mu            sync.Mutex
	openMu        sync.Mutex
	rec           pluginapi.SessionRecord
	status        string
	turnID        string
	adapterID     string
	adapter       pluginapi.AgentAdapter
	adapterGen    uint64
	open          bool
	options       []pluginapi.AgentOption
	blocks        []*block
	blockByID     map[string]*block
	pending       []pluginapi.AgentEvent
	loaded        bool
	pristine      bool
	discarding    bool
	lastUsed      time.Time
	window        int
	planSteps     []any
	metrics       map[string]any
	turnSeen      map[string]bool
	turnExpanded  map[string]bool
	queue         map[string]any
	slashCommands []any
	tree          any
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
		host:               h,
		store:              store,
		sessions:           map[string]*sessionState{},
		adapterModels:      map[string]pluginapi.AgentOption{},
		workspaceNames:     map[string]string{},
		workspaceCollapsed: map[string]bool{},
		workspaceCreated:   map[string]time.Time{},
		workspaceSeq:       map[string]uint64{},
		dirty:              map[string]bool{},
		maxWarm:            clampInt(cfg.MaxWarmSessions, 1, 64),
		windowBlocks:       clampInt(cfg.WindowBlocks, 10, 2000),
		projectorInterval:  cfg.ProjectorInterval,
		idleTimeout:        cfg.IdleTimeout,
	}
	if r.projectorInterval <= 0 {
		r.projectorInterval = DefaultProjectorInterval
	}
	if h != nil {
		r.registerSignals()
		r.registerCommands()
		// Adapters can appear or disappear while loomos runs (for example
		// after an on-demand Pi Coding Agent install registers its plugin).
		// Re-project the adapter list so the selector reflects the registry.
		r.disposers = append(r.disposers, h.OnListener("loomos:adapters.changed", func(payload any) {
			if changedID, ok := payload.(string); ok && changedID != "" {
				if reg, exists := r.host.AgentAdapterByID(changedID); exists {
					if opt, found := findModelOption(reg.Desc.Options); found && len(opt.Choices) > 0 {
						r.cacheAdapterOptions(changedID, reg.Desc.Options)
					}
				} else {
					r.mu.Lock()
					delete(r.adapterModels, changedID)
					r.mu.Unlock()
				}
			}
			r.flushActiveMeta()
		}))
	}
	r.loadWorkspaceNames()
	r.loadIndex()
	if h != nil {
		// Restore the active workspace from the restored active session so the
		// sidebar highlight and "new session" target match the open session.
		if activeID := r.ActiveSessionID(); activeID != "" {
			if cwd := r.sessionCWD(activeID); cwd != "" {
				r.mu.Lock()
				r.workspace = cwd
				r.mu.Unlock()
			}
			if st, err := r.getSession(activeID); err == nil {
				if err := r.ensureLoaded(st); err == nil {
					r.flushSession(activeID)
				}
			}
		}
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
	r.host.EnsureSignal("agent.active.title", "New session")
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
	r.host.EnsureSignal("agent.queue", []any{})
	r.host.EnsureSignal("agent.has_queue", false)
	r.host.EnsureSignal("agent.slash_commands", defaultSlashCommands())
	r.host.EnsureSignal("agent.session_tree", []any{})
	r.host.EnsureSignal("agent.model_summary", "Model ^")
	r.host.EnsureSignal("agent.model_selected_summary", "Model ›")
	r.host.EnsureSignal("agent.model_choices", []any{})
	r.host.EnsureSignal("agent.model_groups", []any{})
	r.host.EnsureSignal("agent.model_menu_width", 150)
	r.host.EnsureSignal("agent.thinking_summary", "Medium ›")
	r.host.EnsureSignal("agent.thinking_choices", []any{})
	r.host.EnsureSignal("agent.extra_options", []any{})
	r.host.EnsureSignal("agent.stats.activity", "0 turns")
	r.host.EnsureSignal("agent.stats.tokens", "0 tok · cache 0%")
	r.host.EnsureSignal("agent.stats.session", "Session $0.0000")
	r.host.EnsureSignal("agent.stats.context", "◐ 0%")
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
		{"session.name", r.cmdSessionName},
		{"session.info", r.cmdSessionInfo},
		{"session.options", r.cmdSessionOptions},
		{"session.list", r.cmdSessionList},
		{"session.copy_last", r.cmdSessionCopyLast},
		{"session.notice", r.cmdSessionNotice},
		{"session.clear", r.cmdClearSession},
		{"session.slash_commands", r.cmdSlashCommands},
		{"session.archive", r.cmdArchiveSession},
		{"session.copy_id", r.cmdCopySessionID},
		{"session.search", r.cmdSearch},
		{"session.view.refresh", r.cmdRefreshSessionView},
		{"session.load_earlier", r.cmdLoadEarlier},
		{"workspace.add", r.cmdAddWorkspace},
		{"workspace.select", r.cmdSelectWorkspace},
		{"workspace.new_session", r.cmdNewSessionInWorkspace},
		{"workspace.rename", r.cmdRenameWorkspace},
		{"workspace.open_folder", r.cmdOpenWorkspaceFolder},
		{"workspace.delete", r.cmdDeleteWorkspace},
		{"workspace.toggle", r.cmdToggleWorkspace},
		{"workspace.toggle_collapse", r.cmdToggleWorkspace},
		{"interaction.reply", r.cmdInteractionReply},
		{"tool.expand", r.cmdToolExpand},
		{"tool.toggle", r.cmdToolToggle},
		{"block.toggle", r.cmdBlockToggle},
		{"options.refresh", r.cmdOptionsRefresh},
		{"session.compact", r.cmdCompact},
		{"session.fork", r.cmdFork},
		{"session.clone", r.cmdClone},
		{"session.control", r.cmdControl},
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
		// Legacy index entries may lack updated_at; prefer created_at over
		// rendering them as unknown or stamping them with load time.
		if rec.UpdatedAt.IsZero() && !rec.CreatedAt.IsZero() {
			rec.UpdatedAt = rec.CreatedAt
		}
		if rec.CWD != "" && !sessionArchived(rec) {
			created := rec.CreatedAt
			if created.IsZero() {
				created = rec.UpdatedAt
			}
			r.noteWorkspaceCreatedLocked(rec.CWD, created)
			r.addWorkspaceLocked(rec.CWD)
		}
		recCopy := cloneRecord(rec)
		pristine, _ := rec.Meta["pristine"].(bool)
		st := &sessionState{
			rec:          recCopy,
			status:       status,
			adapterID:    rec.AdapterID,
			options:      r.hydrateOptions(recCopy),
			blockByID:    map[string]*block{},
			pristine:     pristine,
			window:       r.windowBlocks,
			turnSeen:     map[string]bool{},
			turnExpanded: map[string]bool{},
			lastUsed:     rec.UpdatedAt,
		}
		r.sessions[rec.ID] = st
		if active, _ := rec.Meta["active"].(bool); active {
			r.activeID = rec.ID
		}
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
	// Wait for in-flight stream callbacks to finish before tearing down
	// state. Callbacks that arrive later observe closed=true and return.
	r.waitForEmits()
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

// beginEmit admits one stream callback unless the runtime is closing.
func (r *Runtime) beginEmit() bool {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return false
	}
	r.emitCount++
	r.mu.Unlock()
	return true
}

// endEmit releases one admitted stream callback and wakes Close when the
// last in-flight callback has finished.
func (r *Runtime) endEmit() {
	r.mu.Lock()
	r.emitCount--
	if r.emitCount == 0 && r.emitWait != nil {
		close(r.emitWait)
		r.emitWait = nil
	}
	r.mu.Unlock()
}

// waitForEmits blocks until every admitted stream callback has returned.
func (r *Runtime) waitForEmits() {
	for {
		r.mu.Lock()
		if r.emitCount == 0 {
			r.mu.Unlock()
			return
		}
		if r.emitWait == nil {
			r.emitWait = make(chan struct{})
		}
		ch := r.emitWait
		r.mu.Unlock()
		<-ch
	}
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

// activeSessionCWD returns the working directory of the currently active
// session, or the empty string when there is no active session or it has no
// working directory recorded.
func (r *Runtime) activeSessionCWD() string {
	r.mu.Lock()
	activeID := r.activeID
	r.mu.Unlock()
	return r.sessionCWD(activeID)
}

func (r *Runtime) sessionCWD(sessionID string) string {
	if sessionID == "" {
		return ""
	}
	st, err := r.getSession(sessionID)
	if err != nil {
		return ""
	}
	st.mu.Lock()
	cwd := strings.TrimSpace(st.rec.CWD)
	st.mu.Unlock()
	return normalizeWorkspacePath(cwd)
}

func (r *Runtime) defaultAdapterID() string {
	if r.host == nil {
		return ""
	}
	r.mu.Lock()
	preferred := r.preferredAdapter
	r.mu.Unlock()
	adapters := r.host.AgentAdapters()
	if len(adapters) == 0 {
		return ""
	}
	if preferred != "" {
		if _, ok := r.host.AgentAdapterByID(preferred); ok {
			return preferred
		}
	}
	bestID := ""
	bestPriority := 0
	for _, reg := range adapters {
		// Only core adapters may claim default precedence; third-party
		// adapters need explicit user selection.
		if !strings.HasPrefix(reg.Plugin, "loomos/") {
			continue
		}
		if reg.Desc.Priority > bestPriority {
			bestPriority = reg.Desc.Priority
			bestID = reg.Desc.ID
		}
	}
	if bestID != "" {
		return bestID
	}
	for _, reg := range adapters {
		if reg.Desc.ID == "pi" {
			return reg.Desc.ID
		}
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

// workspaceDisplayName returns the user-assigned display name for path, or the
// folder basename when it has not been renamed.
func (r *Runtime) workspaceDisplayName(path string) string {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return ""
	}
	r.mu.Lock()
	name := ""
	if r.workspaceNames != nil {
		name = strings.TrimSpace(r.workspaceNames[path])
	}
	r.mu.Unlock()
	if name != "" {
		return name
	}
	return workspaceName(path)
}

type workspaceMetadata struct {
	Names     map[string]string `json:"names,omitempty"`
	Collapsed map[string]bool   `json:"collapsed,omitempty"`
}

func (r *Runtime) workspaceMetadataPath() string {
	if r.store == nil {
		return ""
	}
	return filepath.Join(r.store.Root(), "workspaces.json")
}

func (r *Runtime) loadWorkspaceNames() {
	path := r.workspaceMetadataPath()
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var meta workspaceMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return
	}
	r.mu.Lock()
	if r.workspaceNames == nil {
		r.workspaceNames = map[string]string{}
	}
	if r.workspaceCollapsed == nil {
		r.workspaceCollapsed = map[string]bool{}
	}
	for k, v := range meta.Names {
		key := normalizeWorkspacePath(k)
		name := strings.TrimSpace(v)
		if key == "" || name == "" {
			continue
		}
		r.workspaceNames[key] = name
	}
	for k, v := range meta.Collapsed {
		if !v {
			continue
		}
		key := normalizeWorkspacePath(k)
		if key != "" {
			r.workspaceCollapsed[key] = true
		}
	}
	r.mu.Unlock()
}

func (r *Runtime) persistWorkspaceNames() {
	path := r.workspaceMetadataPath()
	if path == "" {
		return
	}
	r.mu.Lock()
	names := make(map[string]string, len(r.workspaceNames))
	for k, v := range r.workspaceNames {
		if strings.TrimSpace(v) != "" {
			names[k] = v
		}
	}
	collapsed := make(map[string]bool, len(r.workspaceCollapsed))
	for k, v := range r.workspaceCollapsed {
		if v {
			collapsed[k] = true
		}
	}
	r.mu.Unlock()
	data, err := json.MarshalIndent(workspaceMetadata{Names: names, Collapsed: collapsed}, "", "  ")
	if err != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".workspaces-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(tmpName, path)
}

func (r *Runtime) noteWorkspaceCreatedLocked(path string, createdAt time.Time) {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return
	}
	if r.workspaceCreated == nil {
		r.workspaceCreated = map[string]time.Time{}
	}
	if r.workspaceSeq == nil {
		r.workspaceSeq = map[string]uint64{}
	}
	existing, ok := r.workspaceCreated[path]
	if !ok {
		if createdAt.IsZero() {
			createdAt = time.Now().UTC()
		}
		r.workspaceCreated[path] = createdAt
		r.workspaceSeqNext++
		r.workspaceSeq[path] = r.workspaceSeqNext
		return
	}
	if !createdAt.IsZero() && createdAt.Before(existing) {
		r.workspaceCreated[path] = createdAt
	}
}

func (r *Runtime) addWorkspaceLocked(path string) bool {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return false
	}
	r.noteWorkspaceCreatedLocked(path, time.Now().UTC())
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
	r.mu.Lock()
	changed := r.lastWorkspaceEvent != path
	r.lastWorkspaceEvent = path
	r.mu.Unlock()
	r.host.SetSignalValueIfExists("workspace.active", path)
	r.host.SetSignalValueIfExists("workspace.active_name", r.workspaceDisplayName(path))
	if changed {
		r.host.Emit("workspace.changed", map[string]any{"path": path})
	}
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

// RenameWorkspace sets a custom display name for path and persists it.
func (r *Runtime) RenameWorkspace(path, name string) error {
	path = normalizeWorkspacePath(path)
	name = strings.TrimSpace(name)
	if path == "" {
		return fmt.Errorf("workspace path must not be empty")
	}
	if name == "" {
		return fmt.Errorf("workspace name must not be empty")
	}
	r.mu.Lock()
	if r.workspaceNames == nil {
		r.workspaceNames = map[string]string{}
	}
	r.workspaceNames[path] = name
	r.mu.Unlock()
	r.persistWorkspaceNames()
	r.projectWorkspace()
	r.projectSessionSignals()
	if r.host != nil {
		r.host.Emit("workspace.renamed", map[string]any{"path": path, "name": name})
	}
	return nil
}

// OpenWorkspaceFolder opens path in the system file manager.
func (r *Runtime) OpenWorkspaceFolder(path string) error {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return fmt.Errorf("workspace path must not be empty")
	}
	if r.host == nil {
		return fmt.Errorf("workspace opening requires a host")
	}
	return r.host.OpenPath(path)
}

// ToggleWorkspaceCollapse toggles whether the workspace's sessions are shown
// in the sidebar, focuses the workspace, and persists the collapsed state.
func (r *Runtime) ToggleWorkspaceCollapse(path string) (bool, error) {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return false, fmt.Errorf("workspace path must not be empty")
	}
	r.mu.Lock()
	if r.workspaceCollapsed == nil {
		r.workspaceCollapsed = map[string]bool{}
	}
	collapsed := !r.workspaceCollapsed[path]
	if collapsed {
		r.workspaceCollapsed[path] = true
	} else {
		delete(r.workspaceCollapsed, path)
	}
	r.workspace = path
	r.mu.Unlock()
	r.persistWorkspaceNames()
	r.projectWorkspace()
	r.projectSessionSignals()
	if r.host != nil {
		r.host.Emit("workspace.collapsed", map[string]any{"path": path, "collapsed": collapsed})
	}
	return collapsed, nil
}

// DeleteWorkspace removes path from the loomos workspace list and archives its
// sessions. Files on disk are left untouched.
func (r *Runtime) DeleteWorkspace(path string) error {
	path = normalizeWorkspacePath(path)
	if path == "" {
		return fmt.Errorf("workspace path must not be empty")
	}
	r.mu.Lock()
	states := make([]*sessionState, 0, len(r.sessions))
	for _, st := range r.sessions {
		states = append(states, st)
	}
	r.mu.Unlock()
	var sessionIDs []string
	for _, st := range states {
		st.mu.Lock()
		id := st.rec.ID
		cwd := normalizeWorkspacePath(st.rec.CWD)
		archived := sessionArchived(st.rec)
		st.mu.Unlock()
		if cwd == path && !archived {
			sessionIDs = append(sessionIDs, id)
		}
	}
	for _, id := range sessionIDs {
		if err := r.ArchiveSession(id); err != nil {
			return err
		}
	}
	r.mu.Lock()
	kept := r.workspaces[:0]
	for _, ws := range r.workspaces {
		if normalizeWorkspacePath(ws) != path {
			kept = append(kept, ws)
		}
	}
	r.workspaces = kept
	delete(r.workspaceCreated, path)
	delete(r.workspaceSeq, path)
	delete(r.workspaceNames, path)
	delete(r.workspaceCollapsed, path)
	if r.workspace == path {
		r.workspace = ""
	}
	r.mu.Unlock()
	r.persistWorkspaceNames()
	r.projectWorkspace()
	r.projectSessionSignals()
	if r.host != nil {
		r.host.Emit("workspace.deleted", map[string]any{"path": path})
	}
	return nil
}

// NewSession creates a new local session record and makes it active.
func (r *Runtime) NewSession(title, cwd, adapterID string) (pluginapi.SessionRecord, error) {
	return r.newSession(title, cwd, adapterID, false)
}

// newSession creates a session record. pristine marks a session created from
// the "New Session" action that should be discarded when it is left without
// any user input.
func (r *Runtime) newSession(title, cwd, adapterID string, pristine bool) (pluginapi.SessionRecord, error) {
	if adapterID == "" {
		adapterID = r.defaultAdapterID()
	}
	now := time.Now().UTC()
	if title == "" {
		title = "New session"
	}
	workspace := r.workspaceDisplayName(cwd)
	meta := map[string]any{}
	if pristine {
		meta["pristine"] = true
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
		Meta:      meta,
	}
	st := &sessionState{
		rec:          rec,
		status:       "idle",
		adapterID:    adapterID,
		blockByID:    map[string]*block{},
		loaded:       true,
		pristine:     pristine,
		lastUsed:     now,
		window:       r.windowBlocks,
		turnSeen:     map[string]bool{},
		turnExpanded: map[string]bool{},
		metrics:      map[string]any{},
	}
	r.mu.Lock()
	prefAdapter := r.preferredAdapter
	prefModel := r.preferredModel
	r.sessions[rec.ID] = st
	r.noteWorkspaceCreatedLocked(cwd, now)
	r.mu.Unlock()
	if prefModel != "" && prefAdapter == adapterID {
		opt := pluginapi.AgentOption{ID: "model", Label: "Model", Value: prefModel, Category: "model"}
		if baseOpt, ok := r.adapterModelOption(adapterID); ok {
			opt = cloneAgentOption(baseOpt)
			opt.Value = prefModel
		}
		st.mu.Lock()
		st.options = []pluginapi.AgentOption{opt}
		persistOptionsMeta(st.rec.Meta, st.options)
		st.mu.Unlock()
	}
	r.activateSession(rec.ID)
	r.flushSession(rec.ID)
	r.flushActiveMeta()
	st.mu.Lock()
	out := cloneRecord(st.rec)
	st.mu.Unlock()
	return out, nil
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
	r.activateSession(sessionID)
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
	adapter := st.adapter
	st.mu.Unlock()
	// Persist first; syncing the display name back to the backend is best-effort
	// because not every adapter stores a session title.
	if adapter != nil {
		_ = adapter.SetOption(context.Background(), sessionID, "session_name", title)
	}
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
	delete(st.rec.Meta, "active")
	st.mu.Unlock()
	r.activateMu.Lock()
	r.mu.Lock()
	if r.activeID == sessionID {
		r.activeID = ""
	}
	r.mu.Unlock()
	r.activateMu.Unlock()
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
	r.activateMu.Lock()
	defer r.activateMu.Unlock()
	r.mu.Lock()
	st, ok := r.sessions[sessionID]
	if !ok {
		r.mu.Unlock()
		return fmt.Errorf("session %q not found", sessionID)
	}
	delete(r.sessions, sessionID)
	wasActive := r.activeID == sessionID
	nextActive := ""
	var candidates []*sessionState
	if wasActive {
		r.activeID = ""
		for _, candidate := range r.sessions {
			candidates = append(candidates, candidate)
		}
	}
	r.mu.Unlock()
	if wasActive {
		var bestTime time.Time
		for _, candidate := range candidates {
			candidate.mu.Lock()
			id := candidate.rec.ID
			updated := candidate.rec.UpdatedAt
			candidate.mu.Unlock()
			if nextActive == "" || updated.After(bestTime) {
				nextActive = id
				bestTime = updated
			}
		}
	}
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
	if wasActive {
		if nextActive != "" {
			r.activateSessionLocked(nextActive)
			if nextSt, err := r.getSession(nextActive); err == nil {
				_ = r.ensureLoaded(nextSt)
			}
		} else {
			r.persistIndex()
		}
	} else {
		r.persistIndex()
	}
	r.flushAll()
	if r.host != nil {
		r.host.Emit("session.deleted", map[string]any{"session_id": sessionID})
	}
	return nil
}

func (r *Runtime) finalizeDiscardedSession(st *sessionState) {
	if st == nil {
		return
	}
	st.mu.Lock()
	sessionID := st.rec.ID
	st.mu.Unlock()
	st.openMu.Lock()
	st.mu.Lock()
	adapter := st.adapter
	open := st.open
	st.open = false
	st.adapter = nil
	st.mu.Unlock()
	if open && adapter != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := adapter.CloseSession(ctx, sessionID)
		cancel()
		if err != nil && r.host != nil {
			r.host.Logger().Warn("agentrt", "close discarded session failed", map[string]any{
				"session": sessionID,
				"error":   err.Error(),
			})
		}
	}
	st.openMu.Unlock()
	r.syncProviders()
	if r.store != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := r.store.DeleteSession(ctx, sessionID)
		cancel()
		if err != nil && r.host != nil {
			r.host.Logger().Warn("agentrt", "delete discarded session failed", map[string]any{
				"session": sessionID,
				"error":   err.Error(),
			})
		}
	}
	if r.host != nil {
		r.host.Emit("session.deleted", map[string]any{"session_id": sessionID})
	}
}

// activateSession focuses sessionID and persists an "active" marker so the
// next startup restores focus to the session that was open on exit. A
// pristine active session that is left without user input is atomically
// claimed for disposal before the switch.
func (r *Runtime) activateSession(sessionID string) {
	r.activateMu.Lock()
	defer r.activateMu.Unlock()
	r.activateSessionLocked(sessionID)
}

func (r *Runtime) activateSessionLocked(sessionID string) {
	var discard *sessionState
	r.mu.Lock()
	if _, ok := r.sessions[sessionID]; !ok {
		r.mu.Unlock()
		return
	}
	if activeID := r.activeID; activeID != "" && activeID != sessionID {
		if old := r.sessions[activeID]; old != nil {
			old.mu.Lock()
			if old.pristine && !old.discarding {
				old.pristine = false
				old.discarding = true
				delete(r.sessions, activeID)
				delete(r.dirty, activeID)
				discard = old
			}
			old.mu.Unlock()
		}
	}
	states := make([]*sessionState, 0, len(r.sessions))
	for _, st := range r.sessions {
		states = append(states, st)
	}
	r.activeID = sessionID
	r.mu.Unlock()
	activeCWD := ""
	for _, st := range states {
		st.mu.Lock()
		id := st.rec.ID
		if id == sessionID {
			if st.rec.Meta == nil {
				st.rec.Meta = map[string]any{}
			}
			st.rec.Meta["active"] = true
			activeCWD = normalizeWorkspacePath(st.rec.CWD)
		} else if st.rec.Meta != nil {
			delete(st.rec.Meta, "active")
		}
		st.mu.Unlock()
	}
	// Keep the focused workspace in sync with the active session: selecting a
	// session focuses the workspace it belongs to, and a session without a
	// workspace clears the workspace focus instead of leaving a stale one.
	r.mu.Lock()
	r.workspace = activeCWD
	r.mu.Unlock()
	r.projectWorkspace()
	r.persistIndex()
	r.finalizeDiscardedSession(discard)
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
// session if needed and dispatches one prompt turn.
func (r *Runtime) SendPrompt(ctx context.Context, sessionID string, text string, meta map[string]any) (string, error) {
	return r.SendPromptMode(ctx, sessionID, text, meta, "prompt")
}

// SendPromptMode dispatches a turn with an explicit mode ("prompt" or "steer").
// Middleware can still rewrite the mode on the PromptRequest.
func (r *Runtime) SendPromptMode(ctx context.Context, sessionID string, text string, meta map[string]any, mode string) (string, error) {
	if mode == "" {
		mode = "prompt"
	}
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
	st.mu.Lock()
	if st.discarding {
		sid := st.rec.ID
		st.mu.Unlock()
		return "", fmt.Errorf("session %q is being closed", sid)
	}
	clearedPristine := false
	if strings.TrimSpace(text) != "" {
		if st.pristine {
			clearedPristine = true
		}
		st.pristine = false
		if st.rec.Meta != nil {
			if _, ok := st.rec.Meta["pristine"]; ok {
				delete(st.rec.Meta, "pristine")
				clearedPristine = true
			}
		}
	}
	st.mu.Unlock()
	if clearedPristine {
		r.persistIndex()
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
		Mode:      mode,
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
	if st.discarding {
		sid := st.rec.ID
		st.mu.Unlock()
		return fmt.Errorf("session %q is being closed", sid)
	}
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
		if st.discarding {
			st.mu.Unlock()
			return fmt.Errorf("session %q is being closed", sid)
		}
		for _, ev := range events {
			r.replayEventLocked(st, ev)
		}
		st.loaded = true
		st.mu.Unlock()
	} else {
		st.mu.Lock()
		if st.discarding {
			st.mu.Unlock()
			return fmt.Errorf("session %q is being closed", sid)
		}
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
	st.adapterGen++
	req := pluginapi.AgentOpenRequest{
		SessionID:  st.rec.ID,
		CWD:        st.rec.CWD,
		BackendRef: cloneMap(st.rec.BackendRef),
		Options:    optionMap(st.options),
		Sink:       &streamSink{rt: r, sessionID: st.rec.ID, gen: st.adapterGen},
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
	if st.rec.Meta == nil {
		st.rec.Meta = map[string]any{}
	}
	persistOptionsMeta(st.rec.Meta, st.options)
	if strings.TrimSpace(res.Title) != "" && (st.rec.Title == "" || st.rec.Title == "New session") {
		st.rec.Title = res.Title
	}
	st.adapterID = reg.Desc.ID
	st.rec.AdapterID = reg.Desc.ID
	st.adapter = reg.Adapter
	st.open = true
	st.rec.UpdatedAt = time.Now().UTC()
	st.mu.Unlock()
	r.cacheAdapterOptions(reg.Desc.ID, res.Options)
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

func cloneAgentOption(o pluginapi.AgentOption) pluginapi.AgentOption {
	out := o
	if o.Choices != nil {
		out.Choices = append([]string(nil), o.Choices...)
	}
	if o.ChoiceLabels != nil {
		out.ChoiceLabels = append([]string(nil), o.ChoiceLabels...)
	}
	return out
}

func findModelOption(options []pluginapi.AgentOption) (pluginapi.AgentOption, bool) {
	for _, o := range options {
		if o.ID == "model" {
			return cloneAgentOption(o), true
		}
	}
	return pluginapi.AgentOption{}, false
}

func optionHasChoice(o pluginapi.AgentOption, value string) bool {
	if value == "" {
		return false
	}
	for _, c := range o.Choices {
		if c == value {
			return true
		}
	}
	return false
}

func (r *Runtime) cacheAdapterOptions(adapterID string, options []pluginapi.AgentOption) {
	if adapterID == "" {
		return
	}
	opt, ok := findModelOption(options)
	if !ok || len(opt.Choices) == 0 {
		return
	}
	r.mu.Lock()
	if r.adapterModels == nil {
		r.adapterModels = map[string]pluginapi.AgentOption{}
	}
	r.adapterModels[adapterID] = opt
	r.mu.Unlock()
}

func (r *Runtime) cachedAdapterModel(adapterID string) (pluginapi.AgentOption, bool) {
	r.mu.Lock()
	opt, ok := r.adapterModels[adapterID]
	r.mu.Unlock()
	if !ok || len(opt.Choices) == 0 {
		return pluginapi.AgentOption{}, false
	}
	return cloneAgentOption(opt), true
}

func (r *Runtime) adapterModelOption(adapterID string) (pluginapi.AgentOption, bool) {
	if adapterID == "" {
		return pluginapi.AgentOption{}, false
	}
	if r.host != nil {
		if reg, ok := r.host.AgentAdapterByID(adapterID); ok {
			if opt, found := findModelOption(reg.Desc.Options); found && len(opt.Choices) > 0 {
				return opt, true
			}
		}
	}
	return r.cachedAdapterModel(adapterID)
}

func (r *Runtime) findModelOwnerAdapter(currentAdapterID string, sessionOpts []pluginapi.AgentOption, value string) string {
	if value == "" || r.host == nil {
		return ""
	}
	if currentAdapterID != "" {
		if opt, ok := findModelOption(sessionOpts); ok && optionHasChoice(opt, value) {
			return currentAdapterID
		}
		if opt, ok := r.adapterModelOption(currentAdapterID); ok && optionHasChoice(opt, value) {
			return currentAdapterID
		}
		if reg, ok := r.host.AgentAdapterByID(currentAdapterID); ok {
			if opt, found := findModelOption(reg.Desc.Options); found && optionHasChoice(opt, value) {
				return currentAdapterID
			}
		}
	}
	if currentAdapterID != "loomos/model-provider" {
		if opt, ok := r.adapterModelOption("loomos/model-provider"); ok && optionHasChoice(opt, value) {
			return "loomos/model-provider"
		}
	}
	for _, reg := range r.host.AgentAdapters() {
		id := reg.Desc.ID
		if id == currentAdapterID || id == "loomos/model-provider" {
			continue
		}
		if opt, ok := findModelOption(reg.Desc.Options); ok && optionHasChoice(opt, value) {
			return id
		}
		if opt, ok := r.cachedAdapterModel(id); ok && optionHasChoice(opt, value) {
			return id
		}
	}
	return ""
}

// SetOption updates a runtime option for a session and notifies its adapter.
func (r *Runtime) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	return r.SetOptionForAdapter(ctx, sessionID, "", optionID, value)
}

// SetOptionForAdapter updates a runtime option, optionally switching the
// session to targetAdapterID (or inferring the owning adapter when choosing a
// model from another adapter's catalog).
func (r *Runtime) SetOptionForAdapter(ctx context.Context, sessionID string, targetAdapterID string, optionID string, value string) error {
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
		if sessionID == "" {
			if targetAdapterID == "" && optionID == "model" {
				targetAdapterID = r.findModelOwnerAdapter(r.defaultAdapterID(), nil, value)
			}
			if targetAdapterID != "" {
				if r.host != nil {
					if _, ok := r.host.AgentAdapterByID(targetAdapterID); !ok {
						return fmt.Errorf("agent adapter %q is not registered", targetAdapterID)
					}
				}
				r.mu.Lock()
				r.preferredAdapter = targetAdapterID
				if optionID == "model" {
					r.preferredModel = value
				}
				r.mu.Unlock()
				r.flushActiveMeta()
				return nil
			}
		}
		return err
	}

	st.mu.Lock()
	sid := st.rec.ID
	currentAdapterID := st.adapterID
	sessionOpts := append([]pluginapi.AgentOption(nil), st.options...)
	st.mu.Unlock()

	if currentAdapterID == "" {
		currentAdapterID = r.defaultAdapterID()
	}
	if targetAdapterID == "" && optionID == "model" {
		targetAdapterID = r.findModelOwnerAdapter(currentAdapterID, sessionOpts, value)
	}
	if targetAdapterID == "" {
		targetAdapterID = currentAdapterID
	}

	switching := targetAdapterID != "" && targetAdapterID != currentAdapterID
	if switching {
		if r.host != nil {
			if _, ok := r.host.AgentAdapterByID(targetAdapterID); !ok {
				return fmt.Errorf("agent adapter %q is not registered", targetAdapterID)
			}
		}
		st.openMu.Lock()
		st.mu.Lock()
		oldAdapter := st.adapter
		oldOpen := st.open
		st.open = false
		st.adapter = nil
		st.adapterGen++
		st.adapterID = targetAdapterID
		st.rec.AdapterID = targetAdapterID
		st.rec.BackendRef = nil
		st.options = nil
		if st.rec.Meta != nil {
			for key := range st.rec.Meta {
				if strings.HasPrefix(key, "option.") {
					delete(st.rec.Meta, key)
				}
			}
		}
		st.mu.Unlock()
		if oldOpen && oldAdapter != nil {
			_ = oldAdapter.CloseSession(ctx, sid)
		}
		st.openMu.Unlock()

		r.mu.Lock()
		r.preferredAdapter = targetAdapterID
		if optionID == "model" {
			r.preferredModel = value
		}
		r.mu.Unlock()
	}

	st.mu.Lock()
	if len(st.options) == 0 && r.host != nil {
		if reg, regErr := r.adapterFor(targetAdapterID); regErr == nil {
			st.options = make([]pluginapi.AgentOption, 0, len(reg.Desc.Options))
			for _, o := range reg.Desc.Options {
				st.options = append(st.options, cloneAgentOption(o))
			}
		}
	}
	if optionID == "model" {
		if cached, ok := r.adapterModelOption(targetAdapterID); ok {
			foundModel := false
			for i := range st.options {
				if st.options[i].ID == "model" {
					if len(st.options[i].Choices) == 0 {
						st.options[i].Choices = cached.Choices
						st.options[i].ChoiceLabels = cached.ChoiceLabels
					}
					foundModel = true
					break
				}
			}
			if !foundModel {
				st.options = append(st.options, cached)
			}
		}
	}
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
	persistOptionsMeta(st.rec.Meta, st.options)
	st.rec.Meta["option."+optionID] = value
	for i := range st.options {
		if st.options[i].ID == optionID {
			if label := optionValueLabel(st.options[i]); label != "" {
				st.rec.Meta["option."+optionID+".label"] = label
			}
			break
		}
	}
	st.rec.UpdatedAt = time.Now().UTC()
	adapter := st.adapter
	adapterID := st.adapterID
	st.mu.Unlock()
	r.persistIndex()
	r.flushActiveMeta()
	if adapter == nil {
		if adapterID == "" {
			adapterID = r.defaultAdapterID()
		}
		if opened, openErr := r.ensureAdapterOpen(st, adapterID); openErr == nil {
			adapter = opened
		}
	}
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
		}, true)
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
	mode := ""
	var meta map[string]any
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i == 0 {
				text = v
			} else if i == 1 && sessionID == "" {
				sessionID = v
			} else if i == 2 && mode == "" {
				mode = v
			}
		case map[string]any:
			if s, ok := v["text"].(string); ok {
				text = s
			}
			if s, ok := v["session_id"].(string); ok {
				sessionID = s
			}
			if s, ok := v["mode"].(string); ok {
				mode = s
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
	if mode == "steer" && r.host != nil {
		r.host.SetSignalValueIfExists("agent.status", "Steering...")
	}
	turnID, err := r.SendPromptMode(ctx, sessionID, strings.TrimSpace(text), meta, mode)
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
	cwd = normalizeWorkspacePath(cwd)
	if cwd == "" {
		// Prefer the workspace of the session that is currently open so new
		// sessions stay in the same folder without re-prompting.
		cwd = r.activeSessionCWD()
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
	rec, err := r.newSession(title, cwd, adapterID, true)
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
		// No active session yet: remember the preferred adapter so the
		// selector reflects the choice and the next session uses it.
		if r.host != nil {
			if _, ok := r.host.AgentAdapterByID(adapterID); !ok {
				return nil, fmt.Errorf("agent adapter %q is not registered", adapterID)
			}
		}
		r.mu.Lock()
		r.preferredAdapter = adapterID
		r.mu.Unlock()
		r.flushActiveMeta()
		return adapterID, nil
	}
	st.mu.Lock()
	changed := st.adapterID != adapterID
	st.adapterID = adapterID
	st.rec.AdapterID = adapterID
	if changed {
		st.options = nil
	}
	st.mu.Unlock()
	r.mu.Lock()
	r.preferredAdapter = adapterID
	r.mu.Unlock()
	r.persistIndex()
	r.flushActiveMeta()
	return adapterID, nil
}

func (r *Runtime) cmdSetOption(ctx context.Context, args []any) (any, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("session.set_option requires [option_id, value]")
	}
	optID, val, sessionID, adapterID := "", "", "", ""
	if m, ok := args[0].(map[string]any); ok {
		optID, _ = m["option_id"].(string)
		val, _ = m["value"].(string)
		sessionID, _ = m["session_id"].(string)
		adapterID, _ = m["adapter_id"].(string)
		if optID == "" {
			return nil, fmt.Errorf("session.set_option requires option_id")
		}
	} else {
		if len(args) < 2 {
			return nil, fmt.Errorf("session.set_option requires [option_id, value]")
		}
		optID, _ = args[0].(string)
		val, _ = args[1].(string)
		if len(args) > 2 {
			sessionID, _ = args[2].(string)
		}
	}
	if err := r.SetOptionForAdapter(ctx, sessionID, adapterID, optID, val); err != nil {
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
	if strings.TrimSpace(id) == "" {
		st, err := r.activeSession()
		if err != nil {
			return nil, err
		}
		id = st.rec.ID
	}
	if err := r.RenameSession(id, title); err != nil {
		return nil, err
	}
	return strings.TrimSpace(title), nil
}

func (r *Runtime) cmdSessionName(ctx context.Context, args []any) (any, error) {
	st, err := r.activeSession()
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	id := st.rec.ID
	current := st.rec.Title
	st.mu.Unlock()
	if len(args) == 0 {
		return current, nil
	}
	name, _ := args[0].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return current, nil
	}
	if err := r.RenameSession(id, name); err != nil {
		return nil, err
	}
	return name, nil
}

func (r *Runtime) cmdSessionInfo(ctx context.Context, args []any) (any, error) {
	sessionID := ""
	if len(args) > 0 {
		sessionID, _ = args[0].(string)
	}
	st, err := r.sessionOrActive(sessionID)
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	rec := cloneRecord(st.rec)
	status := st.status
	options := optionMap(st.options)
	blocks := append([]*block(nil), st.blocks...)
	metrics := cloneMap(st.metrics)
	st.mu.Unlock()
	var userMessages, assistantMessages, toolCalls, toolResults int
	for _, b := range blocks {
		switch b.kind {
		case "text":
			if b.role == "user" {
				userMessages++
			} else if b.role == "" || b.role == "assistant" || b.role == "agent" {
				assistantMessages++
			}
		case "tool_call":
			toolCalls++
			if b.toolStatus == "done" || b.toolStatus == "error" {
				toolResults++
			}
		}
	}
	sessionFile := ""
	if rec.BackendRef != nil {
		sessionFile, _ = rec.BackendRef["session_path"].(string)
	}
	return map[string]any{
		"id":                 rec.ID,
		"title":              rec.Title,
		"name":               rec.Title,
		"status":             status,
		"adapter_id":         rec.AdapterID,
		"workspace":          rec.Workspace,
		"cwd":                rec.CWD,
		"session_file":       sessionFile,
		"model":              options["model"],
		"thinking":           options["thinking"],
		"total_messages":     userMessages + assistantMessages + toolCalls,
		"user_messages":      userMessages,
		"assistant_messages": assistantMessages,
		"tool_calls":         toolCalls,
		"tool_results":       toolResults,
		"turns":              rec.MetricsTotal.Turns,
		"input_tokens":       rec.MetricsTotal.InputTokens,
		"output_tokens":      rec.MetricsTotal.OutputTokens,
		"cached_tokens":      rec.MetricsTotal.CachedTokens,
		"metrics":            metrics,
	}, nil
}

func (r *Runtime) cmdSessionOptions(ctx context.Context, args []any) (any, error) {
	st, err := r.sessionOrActive("")
	if err != nil {
		return []any{}, nil
	}
	st.mu.Lock()
	options := append([]pluginapi.AgentOption(nil), st.options...)
	st.mu.Unlock()
	out := make([]any, 0, len(options))
	for _, o := range options {
		choices := make([]any, len(o.Choices))
		for i, c := range o.Choices {
			choices[i] = c
		}
		labels := make([]any, len(o.ChoiceLabels))
		for i, c := range o.ChoiceLabels {
			labels[i] = c
		}
		out = append(out, map[string]any{
			"id":            o.ID,
			"label":         o.Label,
			"value":         o.Value,
			"choices":       choices,
			"choice_labels": labels,
			"category":      o.Category,
		})
	}
	return out, nil
}

func (r *Runtime) cmdSessionList(ctx context.Context, args []any) (any, error) {
	recs := r.ListSessions()
	r.mu.Lock()
	activeID := r.activeID
	r.mu.Unlock()
	out := make([]any, 0, len(recs))
	for _, rec := range recs {
		if sessionArchived(rec) {
			continue
		}
		label := rec.Title
		if strings.TrimSpace(label) == "" {
			label = rec.ID
		}
		desc := rec.Workspace
		if desc == "" {
			desc = rec.CWD
		}
		if desc == "" {
			desc = rec.AdapterID
		}
		selected := rec.ID == activeID
		if selected {
			label += " (current)"
		}
		out = append(out, map[string]any{
			"kind":        "resume",
			"id":          rec.ID,
			"label":       label,
			"description": desc,
			"search_text": strings.ToLower(label + " " + desc + " " + rec.ID),
			"selected":    selected,
		})
	}
	return out, nil
}

func (r *Runtime) cmdSessionCopyLast(ctx context.Context, args []any) (any, error) {
	st, err := r.activeSession()
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	last := ""
	for i := len(st.blocks) - 1; i >= 0; i-- {
		b := st.blocks[i]
		if b.kind != "text" || b.role == "user" {
			continue
		}
		if text := b.fullText(); strings.TrimSpace(text) != "" {
			last = text
			break
		}
	}
	sessionID := st.rec.ID
	st.mu.Unlock()
	if last == "" {
		return nil, fmt.Errorf("No agent messages to copy yet.")
	}
	if r.host == nil {
		return nil, fmt.Errorf("clipboard requires a host")
	}
	if err := r.host.WriteClipboard(last); err != nil {
		return nil, err
	}
	_ = sessionID
	return last, nil
}

func (r *Runtime) cmdClearSession(ctx context.Context, args []any) (any, error) {
	sessionID := ""
	if len(args) > 0 {
		sessionID, _ = args[0].(string)
	}
	st, err := r.sessionOrActive(sessionID)
	if err != nil {
		return nil, err
	}
	if err := r.ensureLoaded(st); err != nil {
		return nil, err
	}
	sid := st.rec.ID
	st.mu.Lock()
	st.blocks = nil
	st.blockByID = map[string]*block{}
	st.pending = nil
	st.planSteps = nil
	st.mu.Unlock()

	if r.store != nil {
		r.syncProviders()
		clearCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := r.store.ClearEvents(clearCtx, sid)
		cancel()
		if err != nil {
			return nil, err
		}
	}
	r.flushSession(sid)
	r.flushActiveMeta()
	return nil, nil
}

func (r *Runtime) cmdSlashCommands(ctx context.Context, args []any) (any, error) {
	st, err := r.sessionOrActive("")
	if err != nil {
		return defaultSlashCommands(), nil
	}
	st.mu.Lock()
	commands := append([]any(nil), st.slashCommands...)
	st.mu.Unlock()
	if len(commands) == 0 {
		return defaultSlashCommands(), nil
	}
	return commands, nil
}

func (r *Runtime) cmdSessionNotice(ctx context.Context, args []any) (any, error) {
	st, err := r.activeSession()
	if err != nil {
		return nil, err
	}
	title, detail := "", ""
	if len(args) > 0 {
		title, _ = args[0].(string)
	}
	if len(args) > 1 {
		detail, _ = args[1].(string)
	}
	if strings.TrimSpace(title) == "" {
		title = "Command output"
	}
	blockID := r.nextID("notice_")
	st.mu.Lock()
	b := st.ensureBlockLocked("ext:"+blockID, "ext", blockID)
	b.extType = "ext.pi.command"
	b.payload = map[string]any{"title": title, "detail": detail, "inline": true}
	b.inline = true
	b.collapsed = false
	sessionID := st.rec.ID
	st.mu.Unlock()
	r.flushSession(sessionID)
	return nil, nil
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

func (r *Runtime) cmdNewSessionInWorkspace(ctx context.Context, args []any) (any, error) {
	path := ""
	for _, arg := range args {
		switch v := arg.(type) {
		case string:
			if path == "" {
				path = v
			}
		case map[string]any:
			if s, ok := v["path"].(string); ok && s != "" {
				path = s
			}
			if s, ok := v["cwd"].(string); ok && s != "" && path == "" {
				path = s
			}
		}
	}
	path = normalizeWorkspacePath(path)
	if path == "" {
		return r.cmdNewSession(ctx, nil)
	}
	r.AddWorkspace(path)
	return r.cmdNewSession(ctx, []any{"", path})
}

func workspaceCommandPath(args []any) string {
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i == 0 {
				return normalizeWorkspacePath(v)
			}
		case map[string]any:
			for _, key := range []string{"path", "workspace", "cwd"} {
				if s, ok := v[key].(string); ok && strings.TrimSpace(s) != "" {
					return normalizeWorkspacePath(s)
				}
			}
		}
	}
	return ""
}

func (r *Runtime) cmdRenameWorkspace(ctx context.Context, args []any) (any, error) {
	path := workspaceCommandPath(args)
	name := ""
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i > 0 {
				name = v
			}
		case map[string]any:
			for _, key := range []string{"name", "title"} {
				if s, ok := v[key].(string); ok && s != "" {
					name = s
				}
			}
		}
	}
	if err := r.RenameWorkspace(path, name); err != nil {
		return nil, err
	}
	return r.workspaceDisplayName(path), nil
}

func (r *Runtime) cmdOpenWorkspaceFolder(ctx context.Context, args []any) (any, error) {
	path := workspaceCommandPath(args)
	if err := r.OpenWorkspaceFolder(path); err != nil {
		return nil, err
	}
	return path, nil
}

func (r *Runtime) cmdDeleteWorkspace(ctx context.Context, args []any) (any, error) {
	path := workspaceCommandPath(args)
	if err := r.DeleteWorkspace(path); err != nil {
		return nil, err
	}
	return path, nil
}

func (r *Runtime) cmdToggleWorkspace(ctx context.Context, args []any) (any, error) {
	path := workspaceCommandPath(args)
	collapsed, err := r.ToggleWorkspaceCollapse(path)
	if err != nil {
		return nil, err
	}
	return collapsed, nil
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
			case 3:
				reply.Text = v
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

func (r *Runtime) controlSession(ctx context.Context, sessionID string, action string, args map[string]any) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	st, err := r.sessionOrActive(sessionID)
	if err != nil {
		return nil, err
	}
	if err := r.ensureLoaded(st); err != nil {
		return nil, err
	}
	adapterID := st.currentAdapterID()
	if adapterID == "" {
		adapterID = r.defaultAdapterID()
	}
	if _, err := r.ensureAdapterOpen(st, adapterID); err != nil {
		return nil, err
	}
	if r.host == nil {
		return nil, fmt.Errorf("control actions require a host")
	}
	ctrl, ok := r.host.AgentControllerByID(adapterID)
	if !ok {
		return nil, fmt.Errorf("adapter %s does not support control action %q", adapterID, action)
	}
	return ctrl.Control(ctx, st.rec.ID, action, args)
}

func (r *Runtime) cmdCompact(ctx context.Context, args []any) (any, error) {
	sessionID := ""
	controlArgs := map[string]any{}
	for _, arg := range args {
		switch v := arg.(type) {
		case string:
			if sessionID == "" {
				sessionID = v
			}
		case map[string]any:
			for k, val := range v {
				if k == "session_id" {
					sessionID, _ = val.(string)
					continue
				}
				controlArgs[k] = val
			}
		}
	}
	return r.controlSession(ctx, sessionID, "compact", controlArgs)
}

func (r *Runtime) cmdFork(ctx context.Context, args []any) (any, error) {
	entryID := ""
	sessionID := ""
	for i, arg := range args {
		if s, ok := arg.(string); ok {
			if i == 0 {
				entryID = s
			} else if i == 1 {
				sessionID = s
			}
		} else if m, ok := arg.(map[string]any); ok {
			if s, ok := m["entry_id"].(string); ok {
				entryID = s
			}
			if s, ok := m["session_id"].(string); ok {
				sessionID = s
			}
		}
	}
	return r.controlSession(ctx, sessionID, "fork", map[string]any{"entryId": entryID})
}

func (r *Runtime) cmdClone(ctx context.Context, args []any) (any, error) {
	sessionID := ""
	if len(args) > 0 {
		sessionID, _ = args[0].(string)
	}
	return r.controlSession(ctx, sessionID, "clone", nil)
}

func (r *Runtime) cmdControl(ctx context.Context, args []any) (any, error) {
	action := ""
	sessionID := ""
	controlArgs := map[string]any{}
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i == 0 {
				action = v
			} else if i == 1 && sessionID == "" {
				sessionID = v
			}
		case map[string]any:
			if s, ok := v["session_id"].(string); ok {
				sessionID = s
			}
			if s, ok := v["action"].(string); ok && action == "" {
				action = s
			}
			if nested, ok := v["args"].(map[string]any); ok {
				for k, val := range nested {
					controlArgs[k] = val
				}
			}
			for k, val := range v {
				switch k {
				case "session_id", "action", "args":
					continue
				}
				controlArgs[k] = val
			}
		}
	}
	if strings.TrimSpace(action) == "" {
		return nil, fmt.Errorf("session.control requires an action")
	}
	return r.controlSession(ctx, sessionID, action, controlArgs)
}

func (r *Runtime) cmdOptionsRefresh(ctx context.Context, args []any) (any, error) {
	// Opening the option popup should populate adapter-provided choices
	// (models, thinking levels, commands) even before the first prompt.
	if st, err := r.sessionOrActive(""); err == nil {
		adapterID := st.currentAdapterID()
		if adapterID == "" {
			adapterID = r.defaultAdapterID()
		}
		if adapterID != "" {
			if _, openErr := r.ensureAdapterOpen(st, adapterID); openErr != nil {
				r.setStatus(st.rec.ID, "error", "", openErr.Error(), "adapter_error")
			}
		}
	}
	r.flushActiveMeta()
	return nil, nil
}

func (r *Runtime) cmdToolToggle(ctx context.Context, args []any) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sessionID := ""
	callID := ""
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i == 0 {
				sessionID = v
			} else if i == 1 {
				callID = v
			}
		case map[string]any:
			if s, ok := v["session_id"].(string); ok {
				sessionID = s
			}
			if s, ok := v["call_id"].(string); ok {
				callID = s
			}
		}
	}
	if callID == "" {
		callID = sessionID
		sessionID = ""
	}
	var st *sessionState
	var err error
	if sessionID != "" {
		st, err = r.getSession(sessionID)
	} else {
		st, err = r.sessionOrActive("")
	}
	if err != nil {
		return nil, err
	}
	if err := r.ensureLoaded(st); err != nil {
		return nil, err
	}
	st.mu.Lock()
	b := st.findBlockLocked(callID)
	if b == nil || b.kind != "tool_call" {
		st.mu.Unlock()
		return nil, fmt.Errorf("tool call %q not found", callID)
	}
	sid := st.rec.ID
	prevExpanded := b.expanded
	blobID := b.blobID
	preview := b.outputPreview
	truncated := b.truncated
	st.mu.Unlock()
	if prevExpanded {
		st.mu.Lock()
		if b := st.findBlockLocked(callID); b != nil {
			b.expanded = false
		}
		st.mu.Unlock()
		r.flushSession(sid)
		return false, nil
	}
	content := preview
	if truncated && blobID != "" && r.store != nil {
		r.syncProviders()
		loaded, _, _, err := r.readBlobLineRange(ctx, sid, blobID, 0, 400, 0)
		if err == nil {
			content = loaded
		}
	}
	if len(content) > 64*1024 {
		content = content[:64*1024] + "\n... (truncated for display)"
	}
	st.mu.Lock()
	if b := st.findBlockLocked(callID); b != nil {
		b.outputFull = content
		b.expanded = true
		b.collapsed = false
	}
	st.mu.Unlock()
	r.flushSession(sid)
	return true, nil
}

func (r *Runtime) cmdBlockToggle(ctx context.Context, args []any) (any, error) {
	sessionID := ""
	blockID := ""
	for i, arg := range args {
		switch v := arg.(type) {
		case string:
			if i == 0 {
				sessionID = v
			} else if i == 1 {
				blockID = v
			}
		case map[string]any:
			if s, ok := v["session_id"].(string); ok {
				sessionID = s
			}
			if s, ok := v["block_id"].(string); ok {
				blockID = s
			}
		}
	}
	if blockID == "" {
		blockID = sessionID
		sessionID = ""
	}
	st, err := r.sessionOrActive(sessionID)
	if err != nil {
		return nil, err
	}
	st.mu.Lock()
	if strings.HasPrefix(blockID, "turn:") {
		if st.turnExpanded == nil {
			st.turnExpanded = map[string]bool{}
		}
		st.turnExpanded[blockID] = !st.turnExpanded[blockID]
		collapsed := !st.turnExpanded[blockID]
		sid := st.rec.ID
		st.mu.Unlock()
		r.flushSession(sid)
		return collapsed, nil
	}
	var target *block
	for _, b := range st.blocks {
		if b.blockID == blockID || b.callID == blockID || b.requestID == blockID {
			target = b
			break
		}
	}
	if target == nil {
		st.mu.Unlock()
		return nil, fmt.Errorf("block %q not found", blockID)
	}
	target.collapsed = !target.collapsed
	collapsed := target.collapsed
	sid := st.rec.ID
	st.mu.Unlock()
	r.flushSession(sid)
	return collapsed, nil
}

// persistOptionsMeta stores the current option values (and selected display
// labels when adapters provide them) in the session record so a restarted
// loomos can render the last known model/thinking state without spawning the
// backend first.
func persistOptionsMeta(meta map[string]any, options []pluginapi.AgentOption) {
	if meta == nil {
		return
	}
	for _, o := range options {
		if o.ID == "" || o.Value == "" {
			continue
		}
		meta["option."+o.ID] = o.Value
		if label := optionValueLabel(o); label != "" {
			meta["option."+o.ID+".label"] = label
		}
	}
}

func optionValueLabel(o pluginapi.AgentOption) string {
	for i, choice := range o.Choices {
		if choice == o.Value && i < len(o.ChoiceLabels) && o.ChoiceLabels[i] != "" {
			return o.ChoiceLabels[i]
		}
	}
	return ""
}

func ensureOptionChoiceLabel(o *pluginapi.AgentOption, value, label string) {
	if o == nil || value == "" || label == "" {
		return
	}
	for i, choice := range o.Choices {
		if choice != value {
			continue
		}
		if i >= len(o.ChoiceLabels) {
			labels := make([]string, len(o.Choices))
			copy(labels, o.ChoiceLabels)
			o.ChoiceLabels = labels
		}
		if o.ChoiceLabels[i] == "" {
			o.ChoiceLabels[i] = label
		}
		return
	}
	o.Choices = append(o.Choices, value)
	labels := make([]string, len(o.Choices))
	copy(labels, o.ChoiceLabels)
	labels[len(o.Choices)-1] = label
	o.ChoiceLabels = labels
}

func (r *Runtime) hydrateOptions(rec pluginapi.SessionRecord) []pluginapi.AgentOption {
	adapterID := rec.AdapterID
	if adapterID == "" {
		adapterID = r.defaultAdapterID()
	}
	var options []pluginapi.AgentOption
	if reg, err := r.adapterFor(adapterID); err == nil {
		options = append(options, reg.Desc.Options...)
	}
	if rec.Meta == nil {
		return options
	}
	for key, raw := range rec.Meta {
		if !strings.HasPrefix(key, "option.") || strings.HasSuffix(key, ".label") {
			continue
		}
		optID := strings.TrimPrefix(key, "option.")
		value, ok := raw.(string)
		if optID == "" || !ok || value == "" {
			continue
		}
		label, _ := rec.Meta["option."+optID+".label"].(string)
		found := false
		for i := range options {
			if options[i].ID != optID {
				continue
			}
			options[i].Value = value
			ensureOptionChoiceLabel(&options[i], value, label)
			found = true
			break
		}
		if !found {
			opt := pluginapi.AgentOption{ID: optID, Label: optID, Value: value}
			ensureOptionChoiceLabel(&opt, value, label)
			options = append(options, opt)
		}
	}
	return options
}

func defaultSlashCommands() []any {
	return []any{
		map[string]any{"trigger": "/clear", "label": "/clear", "description": "Clear the current transcript", "source": "loomos"},
		map[string]any{"trigger": "/new", "label": "/new", "description": "Start a new session", "source": "loomos"},
		map[string]any{"trigger": "/handoff", "label": "/handoff", "description": "Hand off this session to another agent", "source": "loomos"},
		map[string]any{"trigger": "/compact", "label": "/compact", "description": "Compact the session context", "source": "loomos"},
	}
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
