// Package uidesc defines the UI description tree protocol v0.1 used by loomos
// plugins to describe their interface.
//
// Plugins never import or call MyGo directly. They return DescNode trees and
// the host renderer translates them into MyGo native UI. This package and
// pluginapi are extracted into the Yaegi symbol table, so neither may use Go
// generics.
package uidesc

// Node type constants for the protocol v0.1 whitelist.
const (
	TypeColumn    = "Column"
	TypeRow       = "Row"
	TypeBox       = "Box"
	TypeScroll    = "Scroll"
	TypeSpacer    = "Spacer"
	TypeDivider   = "Divider"
	TypeText      = "Text"
	TypeButton    = "Button"
	TypeTextInput = "TextInput"
	TypeTextArea  = "TextArea"
	TypeIcon      = "Icon"
	TypeShow      = "Show"
	TypeFor       = "For"
	TypeSlot      = "Slot"
)

// allowedTypes is the protocol v0.1 node whitelist.
var allowedTypes = map[string]struct{}{
	TypeColumn:    {},
	TypeRow:       {},
	TypeBox:       {},
	TypeScroll:    {},
	TypeSpacer:    {},
	TypeDivider:   {},
	TypeText:      {},
	TypeButton:    {},
	TypeTextInput: {},
	TypeTextArea:  {},
	TypeIcon:      {},
	TypeShow:      {},
	TypeFor:       {},
	TypeSlot:      {},
}

// IsAllowedType reports whether typ is in the protocol v0.1 node whitelist.
func IsAllowedType(typ string) bool {
	_, ok := allowedTypes[typ]
	return ok
}

// CommandRef references a plugin command and its arguments from an event map.
type CommandRef struct {
	Command string `json:"command"`
	Args    []any  `json:"args,omitempty"`
}

// DescNode is one node of the declarative UI description tree.
//
// Props carries static properties, Bind maps a property name to a dynamic
// binding expression such as "signal:<name>", "item" or "index", and On maps
// an event name to a command reference.
type DescNode struct {
	Type     string                `json:"type"`
	ID       string                `json:"id,omitempty"`
	Props    map[string]any        `json:"props,omitempty"`
	Bind     map[string]string     `json:"bind,omitempty"`
	On       map[string]CommandRef `json:"on,omitempty"`
	Children []DescNode            `json:"children,omitempty"`
}
