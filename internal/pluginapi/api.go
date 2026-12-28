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

	On(event string, handler func(payload any)) Disposer
	Emit(event string, payload any)
}
