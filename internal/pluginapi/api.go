// Package pluginapi is the stable host API exposed to loomos plugins.
//
// Plugins implement:
//
//	func Init(api pluginapi.HostAPI) error
//
// This package is extracted into the Yaegi symbol table, so it deliberately
// avoids Go generics. All registrations return a Disposer and are also bound
// to the plugin's cordis-go lifecycle, which unwinds them in reverse
// registration order when the plugin unloads.
package pluginapi

import (
	"context"
	"time"

	"loomos/internal/uidesc"
)

// Disposer releases a resource registered through HostAPI. Calling a Disposer
// more than once is safe.
type Disposer func()

// SlotMode selects how a slot contribution combines with other contributions.
type SlotMode string

// Slot contribution modes.
const (
	// SlotAppend appends nodes in ascending priority order.
	SlotAppend SlotMode = "append"
	// SlotReplace replaces the default content using the highest priority.
	SlotReplace SlotMode = "replace"
	// SlotWrap wraps the existing content in ascending priority order.
	SlotWrap SlotMode = "wrap"
)

// PageContext is passed to a page provider.
type PageContext struct {
	PageID string
	Params map[string]string
}

// SlotContext is passed to a slot provider.
//
// Children carries the lower-level nodes for SlotReplace and SlotWrap.
type SlotContext struct {
	SlotName string
	Children []uidesc.DescNode
}

// CommandHandler runs a named plugin command.
type CommandHandler func(ctx context.Context, args []any) (any, error)

// PageProvider builds the description tree for a page.
type PageProvider func(ctx PageContext) (uidesc.DescNode, error)

// SlotProvider builds a slot contribution.
type SlotProvider func(ctx SlotContext) ([]uidesc.DescNode, error)

// Signal is a named value shared between plugins and the host renderer.
type Signal interface {
	Name() string
	Get() any
	Set(v any)
}

// HostAPI is the host API available to a plugin during and after Init.
type HostAPI interface {
	Page(id string, provider PageProvider) Disposer
	Slot(name string, mode SlotMode, priority int, provider SlotProvider) Disposer
	Navigate(pageID string)

	Signal(name string, initial any) (Signal, Disposer, error)
	Command(name string, handler CommandHandler) Disposer
	ExecCommand(ctx context.Context, name string, args []any) (any, error)

	// PickFolder opens the host's native folder chooser and returns the
	// selected path. The bool is false when the user cancels.
	PickFolder(ctx context.Context, title string, defaultPath string) (string, bool, error)

	// PickFiles opens the host's native file chooser and returns the selected
	// file paths. An empty slice means the user cancelled. When multiple is
	// false the chooser allows a single selection.
	PickFiles(ctx context.Context, title string, multiple bool) ([]string, error)

	On(event string, handler func(payload any)) Disposer
	Emit(event string, payload any)

	AgentAdapter(desc AgentAdapterDescriptor, adapter AgentAdapter) Disposer
	AgentControl(adapterID string, controller AgentController) Disposer
	SpawnProcess(spec ProcessSpec) (ManagedProcess, error)
	SessionStoreProvider(priority int, provider SessionStoreProvider) Disposer
	SessionSearchProvider(priority int, provider SessionSearchProvider) Disposer
	AgentMiddleware(priority int, middleware AgentMiddleware) Disposer
	WrapCommand(name string, priority int, middleware CommandMiddleware) Disposer
	KV() (KVStore, error)

	// Secrets returns a plugin-scoped persistent secret store backed by the
	// host credential store. Secrets are namespaced per plugin and must not be
	// persisted in KV, signals, logs or rendered texts. Namespacing prevents
	// accidental cross-plugin access; plugins are still trusted code, not a
	// sandbox against a malicious plugin using the standard library directly.
	Secrets() (SecretStore, error)

	// OpenWindow opens a new host-rendered window showing a registered page.
	// The window is owned by the calling plugin and closes automatically when
	// the plugin unloads. Opening an already-open window with the same ID
	// focuses the existing window.
	OpenWindow(spec WindowSpec) error
	// CloseWindow closes a window opened by the calling plugin.
	CloseWindow(id string) error
	// OpenExternalURL opens an http(s) URL with the host's default browser.
	OpenExternalURL(url string) error
	// OpenPath opens a local file or folder with the host's default
	// application. Opening a folder shows it in the system file manager.
	OpenPath(path string) error

	// Logger returns a plugin-scoped logger writing into the host log file
	// (~/.loomos/logs/). Records are tagged with the plugin ID.
	Logger() Logger
}

// SecretStore is a scoped, persistent secret store for credentials such as
// API keys and access tokens. Keys are namespaced per plugin by the host.
type SecretStore interface {
	// Get returns the stored secret, or ("", false, nil) when it is missing.
	Get(key string) (string, bool, error)
	Set(key string, value string) error
	Delete(key string) error
}

// WindowSpec describes a plugin-owned window that renders a registered loomos
// page. The host validates and clamps all fields before creating native UI.
type WindowSpec struct {
	ID         string
	Title      string
	Page       string
	Width      int
	Height     int
	MinWidth   int
	MinHeight  int
	Resizable  bool
	Modal      bool
	Background string
}

// AgentCapabilities declares optional features supported by an adapter.
type AgentCapabilities struct {
	Streaming    bool
	Resume       bool
	Cancel       bool
	Options      bool
	Interactions bool
	Steering     bool
	Fork         bool
}

// AgentOption describes a user-selectable runtime knob (model, mode, etc.).
type AgentOption struct {
	ID    string
	Label string
	Value string
	// Choices holds selectable option values. ChoiceLabels optionally holds
	// parallel human-readable labels; when shorter than Choices the raw value
	// is used as the display label.
	Choices      []string
	ChoiceLabels []string
	Category     string // "model", "mode", "thinking", "custom"
}

// AgentAdapterDescriptor identifies an adapter registered by a plugin.
type AgentAdapterDescriptor struct {
	ID          string
	DisplayName string
	Description string
	// Priority marks a core adapter as the default choice for new sessions
	// when higher than other available core adapters (zero is the normal
	// priority). The runtime only honors priority for core plugins
	// (loomos/*); an explicit user adapter selection still wins.
	Priority     int
	Capabilities AgentCapabilities
	Options      []AgentOption
}

// AgentEvent is one normalized event emitted by an adapter into the host.
type AgentEvent struct {
	Type      string         `json:"type"`
	SessionID string         `json:"session_id,omitempty"`
	TurnID    string         `json:"turn_id,omitempty"`
	BlockID   string         `json:"block_id,omitempty"`
	Payload   map[string]any `json:"payload,omitempty"`
}

// AgentStreamSink is implemented by the host (compiled Go). It is safe to call
// from any goroutine and never blocks waiting for UI rendering or disk sync.
type AgentStreamSink interface {
	Emit(events []AgentEvent)
	EmitTextDelta(sessionID, turnID, blockID, role, delta string)
	EmitThoughtDelta(sessionID, turnID, blockID, delta string)
	UpdateBackendRef(sessionID string, ref map[string]any)
	UpdateOptions(sessionID string, options []AgentOption)
}

// AgentOpenRequest opens or resumes one session.
type AgentOpenRequest struct {
	SessionID  string
	CWD        string
	BackendRef map[string]any
	Options    map[string]string
	Sink       AgentStreamSink
}

// AgentOpenResult returns the adapter's opaque resume anchor and active options.
type AgentOpenResult struct {
	BackendRef map[string]any
	Options    []AgentOption
	Title      string
}

// AgentPromptRequest initiates or steers one turn.
type AgentPromptRequest struct {
	SessionID string
	TurnID    string
	Text      string
	Mode      string // "prompt" or "steer"
	Meta      map[string]any
}

// AgentInteractionReply returns the user's decision for a pending interaction.
type AgentInteractionReply struct {
	SessionID string
	RequestID string
	OptionID  string
	Text      string
	Cancelled bool
}

// AgentProbeResult reports whether the backing CLI/service is available.
type AgentProbeResult struct {
	Available bool
	Version   string
	Detail    string
}

// AgentController is an optional extension interface implemented by adapters
// that accept host-defined control actions beyond the core lifecycle (for
// example compaction, forking, command discovery or bash execution). Actions
// are dispatched asynchronously: adapters publish results through their
// stream sink (for example as generic ext events). Unknown actions must return
// an error so third-party plugins can feature-detect support.
type AgentController interface {
	Control(ctx context.Context, sessionID string, action string, args map[string]any) (any, error)
}

// AgentAdapter is implemented by plugins providing an agent backend.
// All callbacks are invoked asynchronously on the control plane, wrapped by
// the host's callGuard (panic recovery + timeout).
type AgentAdapter interface {
	Probe(ctx context.Context) (AgentProbeResult, error)
	OpenSession(ctx context.Context, req AgentOpenRequest) (AgentOpenResult, error)
	SendPrompt(ctx context.Context, req AgentPromptRequest) error
	Cancel(ctx context.Context, sessionID string, turnID string) error
	ReplyInteraction(ctx context.Context, reply AgentInteractionReply) error
	SetOption(ctx context.Context, sessionID string, optionID string, value string) error
	CloseSession(ctx context.Context, sessionID string) error
}

// ProcessSpec configures a host-managed line-oriented subprocess.
type ProcessSpec struct {
	Command string
	Args    []string
	CWD     string
	Env     []string
	// DetachTerminal starts the process in a new session without a controlling
	// terminal on Unix, so interactive /dev/tty prompts cannot block it. The
	// process remains its own process-group leader and is still terminated by
	// ManagedProcess.Close and plugin unload. Ignored on platforms without
	// sessions.
	DetachTerminal bool
	// PreserveEmptyLines delivers blank lines to OnLines and OnStderrLines
	// instead of dropping them. Use this for content streams where blank
	// lines are significant, such as file contents emitted by git.
	PreserveEmptyLines bool
	FlushIntervalMS    int // default 20ms (bounded 5..100ms)
	MaxBatchLines      int // default 64
	MaxBatchBytes      int // default 32768
	MaxLineBytes       int // default 4194304 (4 MiB; oversized lines truncated safely)
	OnLines            func(lines []string)
	OnStderrLines      func(lines []string)
	OnExit             func(exitCode int, err error)
}

// ManagedProcess is bound to the plugin's cordis-go lifecycle. Unloading the
// plugin or calling Close terminates the entire OS process group.
type ManagedProcess interface {
	PID() int
	WriteLine(line string) error
	Close() error
}

// SessionMetrics aggregates token usage and turn counts for a session.
type SessionMetrics struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
	CachedTokens int64 `json:"cached_tokens"`
	Turns        int64 `json:"turns"`
}

// SessionRecord is one entry in the local session index.
type SessionRecord struct {
	ID              string         `json:"id"`
	Title           string         `json:"title"`
	Workspace       string         `json:"workspace,omitempty"`
	CWD             string         `json:"cwd,omitempty"`
	AdapterID       string         `json:"adapter_id,omitempty"`
	Profile         string         `json:"profile,omitempty"`
	Status          string         `json:"status,omitempty"`
	ParentSessionID string         `json:"parent_session_id,omitempty"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	BackendRef      map[string]any `json:"backend_ref,omitempty"`
	MetricsTotal    SessionMetrics `json:"metrics_total"`
	Meta            map[string]any `json:"meta,omitempty"`
}

// SessionSearchHit is one search result returned by a SessionSearchProvider.
type SessionSearchHit struct {
	SessionID string  `json:"session_id"`
	Title     string  `json:"title,omitempty"`
	Snippet   string  `json:"snippet,omitempty"`
	Score     float64 `json:"score,omitempty"`
}

// SessionStoreProvider is a pluggable persistence backend. The highest
// priority provider replaces the default local files backend.
type SessionStoreProvider interface {
	SaveIndex(ctx context.Context, records []SessionRecord) error
	AppendEvents(ctx context.Context, sessionID string, events []AgentEvent) error
	LoadEvents(ctx context.Context, sessionID string, offset int, limit int) ([]AgentEvent, error)
	PutBlob(ctx context.Context, sessionID string, blobID string, data []byte) error
	ReadBlob(ctx context.Context, sessionID string, blobID string, offset int64, limit int64) ([]byte, error)
	DeleteSession(ctx context.Context, sessionID string) error
}

// SessionSearchProvider ranks sessions for a sidebar search query.
type SessionSearchProvider interface {
	Search(ctx context.Context, query string, limit int) ([]SessionSearchHit, error)
}

// PromptRequest is the mutable prompt context passed through BeforePrompt
// middleware before it is dispatched to an adapter.
type PromptRequest struct {
	SessionID string
	TurnID    string
	Text      string
	Mode      string
	AdapterID string
	CWD       string
	Options   map[string]string
	Meta      map[string]any
}

// BeforePromptFunc may rewrite a prompt, route it to another adapter, or abort
// the turn by returning a non-empty abort reason.
type BeforePromptFunc func(ctx context.Context, req PromptRequest) (PromptRequest, string, error)

// InteractionOption is one selectable choice on an interaction request.
type InteractionOption struct {
	ID          string
	Label       string
	Kind        string
	Description string
}

// InteractionRequest is a normalized human-in-the-loop prompt.
type InteractionRequest struct {
	SessionID string
	RequestID string
	Kind      string
	Title     string
	Detail    string
	Options   []InteractionOption
}

// OnInteractionFunc returns a policy decision ("pass", "auto_reply" or "deny")
// and the reply to dispatch when the decision is not "pass".
type OnInteractionFunc func(ctx context.Context, req InteractionRequest) (decision string, reply AgentInteractionReply, err error)

// OnDiscreteEventFunc observes discrete events asynchronously.
type OnDiscreteEventFunc func(ctx context.Context, event AgentEvent)

// HandoffBuilderFunc builds the context bundle used for cross-agent handoff.
type HandoffBuilderFunc func(ctx context.Context, srcSessionID string, targetAdapterID string) (string, error)

// RuntimePolicy controls warm-pool and retry behavior. Values are clamped to
// safe host bounds before use.
type RuntimePolicy struct {
	MaxWarmSessions int
	IdleTimeoutMS   int
	MaxRetries      int
	RetryBackoffMS  int
}

// RuntimePolicyFunc may override the runtime policy from loaded middleware.
type RuntimePolicyFunc func(ctx context.Context, current RuntimePolicy) RuntimePolicy

// AgentMiddleware groups optional control-plane hooks. Any field may be nil.
type AgentMiddleware struct {
	BeforePrompt    BeforePromptFunc
	OnInteraction   OnInteractionFunc
	OnDiscreteEvent OnDiscreteEventFunc
	HandoffBuilder  HandoffBuilderFunc
	RuntimePolicy   RuntimePolicyFunc
}

// CommandCall is the mutable call context passed to command middleware.
type CommandCall struct {
	Name string
	Args []any
}

// CommandBeforeFunc runs before a command handler.
type CommandBeforeFunc func(ctx context.Context, call CommandCall) (CommandCall, error)

// CommandAfterFunc runs after a command handler and may replace its result.
type CommandAfterFunc func(ctx context.Context, call CommandCall, result any, err error) (any, error)

// CommandMiddleware intercepts host command execution. Any field may be nil.
type CommandMiddleware struct {
	Before CommandBeforeFunc
	After  CommandAfterFunc
}

// LogLevel selects the severity of a log record.
type LogLevel string

// Log severity levels.
const (
	LogDebug LogLevel = "debug"
	LogInfo  LogLevel = "info"
	LogWarn  LogLevel = "warn"
	LogError LogLevel = "error"
)

// Logger writes structured log records into the host log file. Implementations
// are safe for concurrent use from plugin goroutines. The standard library log
// package's package-level functions and log.Default() are also captured into
// the same file and tagged with the plugin ID; loggers created explicitly with
// log.New write to the writer the plugin chooses.
type Logger interface {
	Log(level LogLevel, message string, fields map[string]any)
	Debug(message string, fields map[string]any)
	Info(message string, fields map[string]any)
	Warn(message string, fields map[string]any)
	Error(message string, fields map[string]any)
}

// KVStore is a scoped, persistent per-plugin JSON key-value store.
type KVStore interface {
	Get(key string) (any, bool)
	Set(key string, value any) error
	Delete(key string) error
	List() map[string]any
}

// HostAPI method additions are declared in the HostAPI interface below.
