package host

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	cordis "github.com/chenjunqian/cordis-go"

	"loomos/internal/pluginapi"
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
