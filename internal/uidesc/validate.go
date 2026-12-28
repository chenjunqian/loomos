package uidesc

import (
	"fmt"
	"strings"
)

// Validator limits for protocol v0.1.
const (
	// MaxDepth is the maximum nesting depth of a description tree. The root
	// node has depth 1.
	MaxDepth = 32
	// MaxNodes is the maximum number of nodes in one validated tree.
	MaxNodes = 1000
	// MaxTextBytes is the maximum size in bytes of a single text property.
	MaxTextBytes = 64 * 1024
)

// ValidationError describes why a description tree was rejected.
type ValidationError struct {
	Path   string
	Reason string
}

// Error implements the error interface.
func (e *ValidationError) Error() string {
	if e.Path == "" {
		return "uidesc: " + e.Reason
	}
	return fmt.Sprintf("uidesc: %s: %s", e.Path, e.Reason)
}

// Validate checks the whitelist, depth, node count and text length limits for
// a description tree. It returns a *ValidationError at the first violation.
func Validate(root DescNode) error {
	v := &validator{}
	v.visit(root, 1, "root")
	if v.err != nil {
		return v.err
	}
	return nil
}

type validator struct {
	nodes int
	err   *ValidationError
}

func (v *validator) fail(path, format string, args ...any) {
	if v.err == nil {
		v.err = &ValidationError{Path: path, Reason: fmt.Sprintf(format, args...)}
	}
}

func (v *validator) visit(node DescNode, depth int, path string) {
	if v.err != nil {
		return
	}
	if depth > MaxDepth {
		v.fail(path, "tree depth exceeds maximum of %d", MaxDepth)
		return
	}
	v.nodes++
	if v.nodes > MaxNodes {
		v.fail(path, "node count exceeds maximum of %d", MaxNodes)
		return
	}
	if !IsAllowedType(node.Type) {
		v.fail(path, "node type %q is not in the whitelist", node.Type)
		return
	}
	if text, ok := node.Props["text"]; ok {
		s, isString := text.(string)
		if isString && len(s) > MaxTextBytes {
			v.fail(path, "text length %d exceeds maximum of %d bytes", len(s), MaxTextBytes)
			return
		}
	}
	for event, ref := range node.On {
		if strings.TrimSpace(ref.Command) == "" {
			v.fail(path, "event %q references an empty command", event)
			return
		}
	}
	for i := range node.Children {
		childPath := fmt.Sprintf("%s/%s[%d]", path, node.Type, i)
		v.visit(node.Children[i], depth+1, childPath)
		if v.err != nil {
			return
		}
	}
}

// ErrorNode builds a safe fallback node used when a description tree is
// rejected or a provider fails.
func ErrorNode(message string) DescNode {
	return DescNode{
		Type:  TypeColumn,
		ID:    "loomos-error",
		Props: map[string]any{"padding": 16, "gap": 8},
		Children: []DescNode{
			{
				Type:  TypeText,
				Props: map[string]any{"text": "Unable to render UI: " + message, "color": "#b91c1c"},
			},
		},
	}
}
