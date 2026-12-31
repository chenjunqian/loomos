package host

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/pluginapi"
	"loomos/internal/procmgr"
	"loomos/internal/uidesc"
)

// Scope creates a pluginapi.HostAPI bound to one cordis-go plugin context.
// Every registration is attached to ctx and removed in reverse order when the
// fiber unloads. Plugin callbacks are wrapped with panic recovery and timeout
// protection.
func (h *Host) Scope(ctx *cordis.Context, pluginName string) pluginapi.HostAPI {
	s := &pluginScope{
		host:   h,
		ctx:    ctx,
		plugin: pluginName,
		guard:  &callGuard{name: pluginName, timeout: h.timeout()},
	}
	s.active.Store(true)
	if ctx != nil {
		ctx.OnDispose(func() {
			s.active.Store(false)
			s.guard.disable()
		})
	}
	return s
}

type pluginScope struct {
	host   *Host
	ctx    *cordis.Context
	plugin string
	guard  *callGuard
	active atomic.Bool
}

var _ pluginapi.HostAPI = (*pluginScope)(nil)

func noopDisposer() {}

func (s *pluginScope) bindDispose(fn func()) pluginapi.Disposer {
	var once sync.Once
	dispose := func() {
		once.Do(fn)
	}
	if s.ctx == nil {
		return dispose
	}
	var registered bool
	func() {
		defer func() {
			if recover() != nil {
				registered = false
			}
		}()
		s.ctx.OnDispose(dispose)
		registered = true
	}()
	if !registered {
		dispose()
		return noopDisposer
	}
	return dispose
}

// Page registers a page provider scoped to this plugin.
func (s *pluginScope) Page(id string, provider pluginapi.PageProvider) pluginapi.Disposer {
	if !s.active.Load() || id == "" || provider == nil {
		return noopDisposer
	}
	wrapped := func(pctx pluginapi.PageContext) (uidesc.DescNode, error) {
		v, err := s.guard.call(context.Background(), "page "+id, func(context.Context) (any, error) {
			node, err := provider(pctx)
			if err != nil {
				return nil, err
			}
			return node, nil
		})
		if err != nil {
			return uidesc.DescNode{}, err
		}
		node, ok := v.(uidesc.DescNode)
		if !ok {
			return uidesc.DescNode{}, fmt.Errorf("page %q provider returned %T, want uidesc.DescNode", id, v)
		}
		return node, nil
	}
	entry := &pageEntry{id: id, plugin: s.plugin, provider: wrapped}
	h := s.host
	if !h.addPage(entry) {
		return noopDisposer
	}
	h.notifyChange()
	return s.bindDispose(func() {
		if h.removePage(id, entry) {
			h.notifyChange()
		}
	})
}

// Slot registers a slot contribution scoped to this plugin.
func (s *pluginScope) Slot(name string, mode pluginapi.SlotMode, priority int, provider pluginapi.SlotProvider) pluginapi.Disposer {
	if !s.active.Load() || name == "" || provider == nil {
		return noopDisposer
	}
	switch mode {
	case pluginapi.SlotAppend, pluginapi.SlotReplace, pluginapi.SlotWrap:
	default:
		return noopDisposer
	}
	wrapped := func(sctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		v, err := s.guard.call(context.Background(), "slot "+name, func(context.Context) (any, error) {
			nodes, err := provider(sctx)
			if err != nil {
				return nil, err
			}
			return nodes, nil
		})
		if err != nil {
			return nil, err
		}
		nodes, ok := v.([]uidesc.DescNode)
		if !ok {
			return nil, fmt.Errorf("slot %q provider returned %T, want []uidesc.DescNode", name, v)
		}
		return nodes, nil
	}
	entry := &slotEntry{name: name, mode: mode, priority: priority, plugin: s.plugin, provider: wrapped}
	h := s.host
	h.addSlot(entry)
	h.notifyChange()
	return s.bindDispose(func() {
		if h.removeSlot(entry) {
			h.notifyChange()
		}
	})
}

// Navigate changes the active page.
func (s *pluginScope) Navigate(pageID string) {
	if !s.active.Load() {
		return
	}
	s.host.Navigate(pageID)
}

// Signal registers a named signal owned by this plugin.
func (s *pluginScope) Signal(name string, initial any) (pluginapi.Signal, pluginapi.Disposer, error) {
	if !s.active.Load() {
		return nil, noopDisposer, fmt.Errorf("plugin %s is not active", s.plugin)
	}
	if name == "" {
		return nil, noopDisposer, fmt.Errorf("signal name must not be empty")
	}
	sig, ok := s.host.addSignal(name, s.plugin, initial)
	if !ok {
		return nil, noopDisposer, fmt.Errorf("signal %q is already registered", name)
	}
	h := s.host
	dispose := s.bindDispose(func() {
		if h.removeSignal(name, sig) {
			h.notifyChange()
		}
	})
	h.notifyChange()
	return sig, dispose, nil
}

// Command registers a named command owned by this plugin.
func (s *pluginScope) Command(name string, handler pluginapi.CommandHandler) pluginapi.Disposer {
	if !s.active.Load() || name == "" || handler == nil {
		return noopDisposer
	}
	wrapped := func(ctx context.Context, args []any) (any, error) {
		v, err := s.guard.call(ctx, "command "+name, func(c context.Context) (any, error) {
			return handler(c, args)
		})
		return v, err
	}
	entry := &commandEntry{name: name, plugin: s.plugin, handler: wrapped}
	h := s.host
	if !h.addCommand(entry) {
		return noopDisposer
	}
	return s.bindDispose(func() {
		h.removeCommand(name, entry)
	})
}

// ExecCommand invokes a registered command through the host.
func (s *pluginScope) ExecCommand(ctx context.Context, name string, args []any) (any, error) {
	if !s.active.Load() {
		return nil, fmt.Errorf("plugin %s is not active", s.plugin)
	}
	return s.host.ExecCommand(ctx, name, args)
}

// PickFolder opens the host's native folder chooser.
func (s *pluginScope) PickFolder(ctx context.Context, title, defaultPath string) (string, bool, error) {
	if !s.active.Load() {
		return "", false, fmt.Errorf("plugin %s is not active", s.plugin)
	}
	return s.host.PickFolder(ctx, title, defaultPath)
}

// PickFiles opens the host's native file chooser.
func (s *pluginScope) PickFiles(ctx context.Context, title string, multiple bool) ([]string, error) {
	if !s.active.Load() {
		return nil, fmt.Errorf("plugin %s is not active", s.plugin)
	}
	return s.host.PickFiles(ctx, title, multiple)
}

// On registers an event listener scoped to this plugin.
func (s *pluginScope) On(event string, handler func(payload any)) pluginapi.Disposer {
	if !s.active.Load() || event == "" || handler == nil {
		return noopDisposer
	}
	wrapped := safeListener(func(payload any) {
		_, _ = s.guard.call(context.Background(), "event "+event, func(context.Context) (any, error) {
			handler(payload)
			return nil, nil
		})
	})
	entry := &listenerEntry{seq: s.host.allocSeq(), invoke: wrapped}
	h := s.host
	h.addListener(event, entry)
	return s.bindDispose(func() {
		h.removeListener(event, entry)
	})
}

// Emit delivers an event payload through the host.
func (s *pluginScope) Emit(event string, payload any) {
	if !s.active.Load() {
		return
	}
	s.host.Emit(event, payload)
}

// callGuard serializes interpreted callbacks of one plugin and enforces a
// timeout plus panic recovery around each call.
type callGuard struct {
	name     string
	timeout  time.Duration
	mu       sync.Mutex
	disabled atomic.Bool
}

func (g *callGuard) disable() {
	g.disabled.Store(true)
}

type callResult struct {
	value any
	err   error
}

func (g *callGuard) call(parent context.Context, label string, fn func(context.Context) (any, error)) (any, error) {
	if g.disabled.Load() {
		return nil, fmt.Errorf("plugin %s is unloaded", g.name)
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, g.timeout)
	defer cancel()

	ch := make(chan callResult, 1)
	go func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		var res callResult
		func() {
			defer func() {
				if r := recover(); r != nil {
					res = callResult{err: fmt.Errorf("panic in plugin %s %s: %v", g.name, label, r)}
				}
			}()
			res.value, res.err = fn(ctx)
		}()
		ch <- res
	}()

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("plugin %s %s timed out: %w", g.name, label, ctx.Err())
	case res := <-ch:
		return res.value, res.err
	}
}

// AgentAdapter registers an agent backend adapter scoped to this plugin.
func (s *pluginScope) AgentAdapter(desc pluginapi.AgentAdapterDescriptor, adapter pluginapi.AgentAdapter) pluginapi.Disposer {
	if !s.active.Load() || adapter == nil || desc.ID == "" {
		return noopDisposer
	}
	wrapped := s.wrapAdapter(adapter)
	entry := &adapterEntry{desc: desc, adapter: wrapped, plugin: s.plugin}
	h := s.host
	if !h.addAdapter(entry) {
		return noopDisposer
	}
	h.notifyChange()
	h.Emit("loomos:adapters.changed", desc.ID)
	return s.bindDispose(func() {
		if h.removeAdapter(desc.ID, entry) {
			h.notifyChange()
			h.Emit("loomos:adapters.changed", desc.ID)
		}
	})
}

func (s *pluginScope) wrapAdapter(adapter pluginapi.AgentAdapter) pluginapi.AgentAdapter {
	return &guardedAdapter{scope: s, adapter: adapter, plugin: s.plugin}
}

type guardedAdapter struct {
	scope   *pluginScope
	adapter pluginapi.AgentAdapter
	plugin  string
}

func (a *guardedAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	v, err := a.scope.guard.call(ctx, "adapter probe", func(c context.Context) (any, error) {
		return a.adapter.Probe(c)
	})
	if err != nil {
		return pluginapi.AgentProbeResult{}, err
	}
	res, _ := v.(pluginapi.AgentProbeResult)
	return res, nil
}

func (a *guardedAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	v, err := a.scope.guard.call(ctx, "adapter open", func(c context.Context) (any, error) {
		return a.adapter.OpenSession(c, req)
	})
	if err != nil {
		return pluginapi.AgentOpenResult{}, err
	}
	res, ok := v.(pluginapi.AgentOpenResult)
	if !ok {
		return pluginapi.AgentOpenResult{}, fmt.Errorf("adapter %s OpenSession returned %T", a.plugin, v)
	}
	return res, nil
}

func (a *guardedAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	_, err := a.scope.guard.call(ctx, "adapter prompt", func(c context.Context) (any, error) {
		return nil, a.adapter.SendPrompt(c, req)
	})
	return err
}

func (a *guardedAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	_, err := a.scope.guard.call(ctx, "adapter cancel", func(c context.Context) (any, error) {
		return nil, a.adapter.Cancel(c, sessionID, turnID)
	})
	return err
}

func (a *guardedAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	_, err := a.scope.guard.call(ctx, "adapter interaction reply", func(c context.Context) (any, error) {
		return nil, a.adapter.ReplyInteraction(c, reply)
	})
	return err
}

func (a *guardedAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	_, err := a.scope.guard.call(ctx, "adapter set option", func(c context.Context) (any, error) {
		return nil, a.adapter.SetOption(c, sessionID, optionID, value)
	})
	return err
}

func (a *guardedAdapter) CloseSession(ctx context.Context, sessionID string) error {
	_, err := a.scope.guard.call(ctx, "adapter close", func(c context.Context) (any, error) {
		return nil, a.adapter.CloseSession(c, sessionID)
	})
	return err
}

// AgentControl registers an optional controller for an already registered
// adapter id. It is bound to the plugin's cordis-go lifecycle and uses the
// same guard as the adapter callbacks.
func (s *pluginScope) AgentControl(adapterID string, controller pluginapi.AgentController) pluginapi.Disposer {
	if !s.active.Load() || adapterID == "" || controller == nil {
		return noopDisposer
	}
	entry := &controllerEntry{adapterID: adapterID, controller: &guardedController{scope: s, controller: controller}, plugin: s.plugin}
	h := s.host
	if !h.addController(entry) {
		return noopDisposer
	}
	return s.bindDispose(func() { h.removeController(adapterID, entry) })
}

type guardedController struct {
	scope      *pluginScope
	controller pluginapi.AgentController
}

func (c *guardedController) Control(ctx context.Context, sessionID string, action string, args map[string]any) (any, error) {
	return c.scope.guard.call(ctx, "adapter control "+action, func(gctx context.Context) (any, error) {
		return c.controller.Control(gctx, sessionID, action, args)
	})
}

// SpawnProcess starts a host-managed subprocess whose callbacks and teardown
// are bound to this plugin's cordis-go lifecycle.
func (s *pluginScope) SpawnProcess(spec pluginapi.ProcessSpec) (pluginapi.ManagedProcess, error) {
	if !s.active.Load() {
		return nil, fmt.Errorf("plugin %s is not active", s.plugin)
	}
	wrapped := spec
	if spec.OnLines != nil {
		fn := spec.OnLines
		wrapped.OnLines = func(lines []string) {
			cp := append([]string(nil), lines...)
			_, _ = s.guard.call(context.Background(), "process lines", func(context.Context) (any, error) {
				fn(cp)
				return nil, nil
			})
		}
	}
	if spec.OnStderrLines != nil {
		fn := spec.OnStderrLines
		wrapped.OnStderrLines = func(lines []string) {
			cp := append([]string(nil), lines...)
			_, _ = s.guard.call(context.Background(), "process stderr", func(context.Context) (any, error) {
				fn(cp)
				return nil, nil
			})
		}
	}
	if spec.OnExit != nil {
		fn := spec.OnExit
		wrapped.OnExit = func(code int, err error) {
			_, _ = s.guard.call(context.Background(), "process exit", func(context.Context) (any, error) {
				fn(code, err)
				return nil, nil
			})
		}
	}
	proc, err := procmgr.Start(wrapped)
	if err != nil {
		return nil, err
	}
	s.bindDispose(func() { _ = proc.Close() })
	return proc, nil
}

// SessionStoreProvider registers a pluggable session persistence backend.
func (s *pluginScope) SessionStoreProvider(priority int, provider pluginapi.SessionStoreProvider) pluginapi.Disposer {
	if !s.active.Load() || provider == nil {
		return noopDisposer
	}
	entry := &storeProviderEntry{priority: priority, plugin: s.plugin, provider: s.wrapStoreProvider(provider)}
	h := s.host
	h.addStoreProvider(entry)
	return s.bindDispose(func() { h.removeStoreProvider(entry) })
}

func (s *pluginScope) wrapStoreProvider(provider pluginapi.SessionStoreProvider) pluginapi.SessionStoreProvider {
	return &guardedStoreProvider{scope: s, provider: provider}
}

type guardedStoreProvider struct {
	scope    *pluginScope
	provider pluginapi.SessionStoreProvider
}

func (p *guardedStoreProvider) SaveIndex(ctx context.Context, records []pluginapi.SessionRecord) error {
	_, err := p.scope.guard.call(ctx, "store SaveIndex", func(c context.Context) (any, error) {
		return nil, p.provider.SaveIndex(c, records)
	})
	return err
}

func (p *guardedStoreProvider) AppendEvents(ctx context.Context, sessionID string, events []pluginapi.AgentEvent) error {
	_, err := p.scope.guard.call(ctx, "store AppendEvents", func(c context.Context) (any, error) {
		return nil, p.provider.AppendEvents(c, sessionID, events)
	})
	return err
}

func (p *guardedStoreProvider) LoadEvents(ctx context.Context, sessionID string, offset int, limit int) ([]pluginapi.AgentEvent, error) {
	v, err := p.scope.guard.call(ctx, "store LoadEvents", func(c context.Context) (any, error) {
		return p.provider.LoadEvents(c, sessionID, offset, limit)
	})
	if err != nil {
		return nil, err
	}
	events, _ := v.([]pluginapi.AgentEvent)
	return events, nil
}

func (p *guardedStoreProvider) PutBlob(ctx context.Context, sessionID string, blobID string, data []byte) error {
	cp := append([]byte(nil), data...)
	_, err := p.scope.guard.call(ctx, "store PutBlob", func(c context.Context) (any, error) {
		return nil, p.provider.PutBlob(c, sessionID, blobID, cp)
	})
	return err
}

func (p *guardedStoreProvider) ReadBlob(ctx context.Context, sessionID string, blobID string, offset int64, limit int64) ([]byte, error) {
	v, err := p.scope.guard.call(ctx, "store ReadBlob", func(c context.Context) (any, error) {
		return p.provider.ReadBlob(c, sessionID, blobID, offset, limit)
	})
	if err != nil {
		return nil, err
	}
	data, _ := v.([]byte)
	return data, nil
}

func (p *guardedStoreProvider) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := p.scope.guard.call(ctx, "store DeleteSession", func(c context.Context) (any, error) {
		return nil, p.provider.DeleteSession(c, sessionID)
	})
	return err
}

// SessionSearchProvider registers a pluggable session search provider.
func (s *pluginScope) SessionSearchProvider(priority int, provider pluginapi.SessionSearchProvider) pluginapi.Disposer {
	if !s.active.Load() || provider == nil {
		return noopDisposer
	}
	wrapped := &guardedSearchProvider{scope: s, provider: provider}
	entry := &searchProviderEntry{priority: priority, plugin: s.plugin, provider: wrapped}
	h := s.host
	h.addSearchProvider(entry)
	return s.bindDispose(func() { h.removeSearchProvider(entry) })
}

type guardedSearchProvider struct {
	scope    *pluginScope
	provider pluginapi.SessionSearchProvider
}

func (p *guardedSearchProvider) Search(ctx context.Context, query string, limit int) ([]pluginapi.SessionSearchHit, error) {
	v, err := p.scope.guard.call(ctx, "session search", func(c context.Context) (any, error) {
		return p.provider.Search(c, query, limit)
	})
	if err != nil {
		return nil, err
	}
	hits, _ := v.([]pluginapi.SessionSearchHit)
	return hits, nil
}

// AgentMiddleware registers control-plane hooks with a priority.
func (s *pluginScope) AgentMiddleware(priority int, middleware pluginapi.AgentMiddleware) pluginapi.Disposer {
	if !s.active.Load() {
		return noopDisposer
	}
	wrapped := s.wrapMiddleware(middleware)
	entry := &middlewareEntry{priority: priority, plugin: s.plugin, hooks: wrapped}
	h := s.host
	h.addAgentMiddleware(entry)
	return s.bindDispose(func() { h.removeAgentMiddleware(entry) })
}

func (s *pluginScope) wrapMiddleware(mw pluginapi.AgentMiddleware) pluginapi.AgentMiddleware {
	out := mw
	if mw.BeforePrompt != nil {
		fn := mw.BeforePrompt
		out.BeforePrompt = func(ctx context.Context, req pluginapi.PromptRequest) (pluginapi.PromptRequest, string, error) {
			v, err := s.guard.call(ctx, "middleware BeforePrompt", func(c context.Context) (any, error) {
				next, abort, err := fn(c, req)
				return beforePromptResult{next: next, abort: abort}, err
			})
			if err != nil {
				return req, "", err
			}
			res, _ := v.(beforePromptResult)
			if reflect.ValueOf(res.next).IsZero() && !reflect.ValueOf(req).IsZero() {
				return req, res.abort, nil
			}
			return res.next, res.abort, nil
		}
	}
	if mw.OnInteraction != nil {
		fn := mw.OnInteraction
		out.OnInteraction = func(ctx context.Context, req pluginapi.InteractionRequest) (string, pluginapi.AgentInteractionReply, error) {
			v, err := s.guard.call(ctx, "middleware OnInteraction", func(c context.Context) (any, error) {
				decision, reply, err := fn(c, req)
				return interactionResult{decision: decision, reply: reply}, err
			})
			if err != nil {
				return "", pluginapi.AgentInteractionReply{}, err
			}
			res, _ := v.(interactionResult)
			return res.decision, res.reply, nil
		}
	}
	if mw.OnDiscreteEvent != nil {
		fn := mw.OnDiscreteEvent
		out.OnDiscreteEvent = func(ctx context.Context, event pluginapi.AgentEvent) {
			_, _ = s.guard.call(ctx, "middleware OnDiscreteEvent", func(c context.Context) (any, error) {
				fn(c, event)
				return nil, nil
			})
		}
	}
	if mw.HandoffBuilder != nil {
		fn := mw.HandoffBuilder
		out.HandoffBuilder = func(ctx context.Context, srcSessionID string, targetAdapterID string) (string, error) {
			v, err := s.guard.call(ctx, "middleware HandoffBuilder", func(c context.Context) (any, error) {
				return fn(c, srcSessionID, targetAdapterID)
			})
			if err != nil {
				return "", err
			}
			s, _ := v.(string)
			return s, nil
		}
	}
	if mw.RuntimePolicy != nil {
		fn := mw.RuntimePolicy
		out.RuntimePolicy = func(ctx context.Context, current pluginapi.RuntimePolicy) pluginapi.RuntimePolicy {
			v, err := s.guard.call(ctx, "middleware RuntimePolicy", func(c context.Context) (any, error) {
				return fn(c, current), nil
			})
			if err != nil {
				return current
			}
			p, ok := v.(pluginapi.RuntimePolicy)
			if !ok {
				return current
			}
			return p
		}
	}
	return out
}

type beforePromptResult struct {
	next  pluginapi.PromptRequest
	abort string
}

type interactionResult struct {
	decision string
	reply    pluginapi.AgentInteractionReply
}

// WrapCommand registers command interception middleware.
func (s *pluginScope) WrapCommand(name string, priority int, middleware pluginapi.CommandMiddleware) pluginapi.Disposer {
	if !s.active.Load() || name == "" {
		return noopDisposer
	}
	entry := &commandMiddlewareEntry{pattern: name, priority: priority, plugin: s.plugin}
	if middleware.Before != nil {
		fn := middleware.Before
		entry.before = func(ctx context.Context, call pluginapi.CommandCall) (pluginapi.CommandCall, error) {
			v, err := s.guard.call(ctx, "command middleware before", func(c context.Context) (any, error) {
				return fn(c, call)
			})
			if err != nil {
				return call, err
			}
			next, ok := v.(pluginapi.CommandCall)
			if !ok {
				return call, fmt.Errorf("command middleware before returned %T", v)
			}
			// Some interpreted returns leave zero-valued struct copies when a
			// nested slice was mutated in place; preserve the original fields.
			if next.Name == "" {
				next.Name = call.Name
			}
			if next.Args == nil {
				next.Args = call.Args
			}
			return next, nil
		}
	}
	if middleware.After != nil {
		fn := middleware.After
		entry.after = func(ctx context.Context, call pluginapi.CommandCall, result any, callErr error) (any, error) {
			v, err := s.guard.call(ctx, "command middleware after", func(c context.Context) (any, error) {
				return fn(c, call, result, callErr)
			})
			if err != nil {
				return result, err
			}
			return v, nil
		}
	}
	h := s.host
	h.addCommandMiddleware(entry)
	return s.bindDispose(func() { h.removeCommandMiddleware(entry) })
}

// KV returns a scoped persistent key-value store for this plugin.
func (s *pluginScope) KV() (pluginapi.KVStore, error) {
	if !s.active.Load() {
		return nil, fmt.Errorf("plugin %s is not active", s.plugin)
	}
	return s.host.newScopedKV(s.plugin), nil
}

// Logger returns a plugin-scoped logger that writes into the host log file.
func (s *pluginScope) Logger() pluginapi.Logger {
	return s.host.PluginLogger(s.plugin)
}

// Secrets returns a scoped persistent secret store for credentials.
func (s *pluginScope) Secrets() (pluginapi.SecretStore, error) {
	if !s.active.Load() {
		return nil, fmt.Errorf("plugin %s is not active", s.plugin)
	}
	return &scopedSecrets{host: s.host, plugin: s.plugin}, nil
}

// OpenWindow opens a plugin-owned window rendering a registered page.
func (s *pluginScope) OpenWindow(spec pluginapi.WindowSpec) error {
	if !s.active.Load() {
		return fmt.Errorf("plugin %s is not active", s.plugin)
	}
	dispose, err := s.host.openPluginWindow(s.plugin, spec)
	if err != nil {
		return err
	}
	s.bindDispose(dispose)
	return nil
}

// CloseWindow closes a window owned by this plugin.
func (s *pluginScope) CloseWindow(id string) error {
	if !s.active.Load() {
		return fmt.Errorf("plugin %s is not active", s.plugin)
	}
	id = strings.TrimSpace(id)
	if !validWindowID(id) {
		return fmt.Errorf("window id %q is invalid", id)
	}
	return s.host.closePluginWindow(s.plugin, id)
}

// OpenExternalURL opens an http(s) URL with the host's default browser.
func (s *pluginScope) OpenExternalURL(raw string) error {
	if !s.active.Load() {
		return fmt.Errorf("plugin %s is not active", s.plugin)
	}
	return s.host.OpenExternalURL(raw)
}

// OpenPath opens a local file or folder with the host's default application.
func (s *pluginScope) OpenPath(path string) error {
	if !s.active.Load() {
		return fmt.Errorf("plugin %s is not active", s.plugin)
	}
	return s.host.OpenPath(path)
}
