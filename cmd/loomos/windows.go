package main

import (
	"fmt"
	"sync"

	gom "github.com/egoist/mygo"

	"loomos/internal/host"
	"loomos/internal/pluginapi"
	renderer "loomos/internal/renderer/mygo"
)

// appWindowController owns all native windows and renders each plugin window
// with its own page-bound renderer. Plugins only ever pass a declarative
// WindowSpec; the host decides window creation, parenting and lifecycle.
type appWindowController struct {
	host *host.Host

	mu      sync.Mutex
	main    *gom.Window
	windows map[string]*gom.Window
}

func newAppWindowController(h *host.Host) *appWindowController {
	return &appWindowController{
		host:    h,
		windows: map[string]*gom.Window{},
	}
}

func (c *appWindowController) SetMain(w *gom.Window) {
	c.mu.Lock()
	c.main = w
	c.mu.Unlock()
}

func (c *appWindowController) MainWindow() *gom.Window {
	c.mu.Lock()
	w := c.main
	c.mu.Unlock()
	return w
}

func (c *appWindowController) Open(key string, spec pluginapi.WindowSpec, onClosed func()) (err error) {
	c.mu.Lock()
	if existing, ok := c.windows[key]; ok {
		c.mu.Unlock()
		existing.Show()
		return nil
	}
	main := c.main
	c.mu.Unlock()

	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("create window: %v", r)
		}
	}()

	r := renderer.NewPage(c.host, spec.Page)
	opts := gom.WindowOptions{
		Title:           spec.Title,
		Width:           spec.Width,
		Height:          spec.Height,
		MinWidth:        spec.MinWidth,
		MinHeight:       spec.MinHeight,
		DisableResize:   !spec.Resizable,
		BackgroundColor: spec.Background,
		Content:         r.Content(),
	}
	if spec.Modal && main != nil {
		opts.Parent = main
		opts.Modal = true
	}
	win := gom.NewWindow(opts)
	if win == nil {
		return fmt.Errorf("create window failed")
	}
	c.mu.Lock()
	c.windows[key] = win
	c.mu.Unlock()
	win.OnClosed(func() {
		c.mu.Lock()
		delete(c.windows, key)
		c.mu.Unlock()
		if onClosed != nil {
			onClosed()
		}
	})
	return nil
}

func (c *appWindowController) Close(key string) bool {
	c.mu.Lock()
	win, ok := c.windows[key]
	if ok {
		delete(c.windows, key)
	}
	c.mu.Unlock()
	if !ok {
		return false
	}
	win.Close()
	return true
}

func (c *appWindowController) Focus(key string) bool {
	c.mu.Lock()
	win, ok := c.windows[key]
	c.mu.Unlock()
	if !ok {
		return false
	}
	win.Show()
	return true
}

func (c *appWindowController) InvalidateAll() {
	c.mu.Lock()
	main := c.main
	wins := make([]*gom.Window, 0, len(c.windows))
	for _, w := range c.windows {
		wins = append(wins, w)
	}
	c.mu.Unlock()
	if main != nil {
		main.Invalidate()
	}
	for _, w := range wins {
		w.Invalidate()
	}
}
