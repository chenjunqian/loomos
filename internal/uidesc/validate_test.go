package uidesc

import (
	"strings"
	"testing"
)

func TestValidateAcceptsWhitelistedTree(t *testing.T) {
	tree := DescNode{
		Type: TypeColumn,
		ID:   "root",
		Props: map[string]any{
			"padding": 16,
			"gap":     8,
		},
		Children: []DescNode{
			{Type: TypeText, Props: map[string]any{"text": "hello"}},
			{
				Type: TypeRow,
				Children: []DescNode{
					{Type: TypeTextInput, Bind: map[string]string{"value": "signal:draft"}},
					{Type: TypeButton, Props: map[string]any{"text": "Add"}, On: map[string]CommandRef{
						"click": {Command: "hello.add"},
					}},
				},
			},
			{Type: TypeShow, Bind: map[string]string{"when": "signal:show"}},
			{Type: TypeIcon, Props: map[string]any{"name": "search", "fontSize": 14}},
			{Type: TypeFor, Bind: map[string]string{"items": "signal:items"}},
			{Type: TypeSlot, Props: map[string]any{"name": "content"}},
			{Type: TypeSplit, Bind: map[string]string{"size": "signal:width"}, Children: []DescNode{{Type: TypeBox}, {Type: TypeBox}}},
			{Type: TypeCodeView, Props: map[string]any{"path": "main.go", "readOnly": true}, Bind: map[string]string{"text": "signal:file"}},
			{Type: TypeScroll, Children: []DescNode{{Type: TypeSpacer}, {Type: TypeDivider}, {Type: TypeBox}}},
		},
	}
	if err := Validate(tree); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

func TestValidateRejectsUnknownNodeType(t *testing.T) {
	tree := DescNode{
		Type:     TypeColumn,
		Children: []DescNode{{Type: "WebView"}},
	}
	err := Validate(tree)
	if err == nil {
		t.Fatal("Validate() = nil, want whitelist error")
	}
	if !strings.Contains(err.Error(), "whitelist") {
		t.Fatalf("Validate() = %v, want whitelist error", err)
	}
}

func TestValidateRejectsDepthOverLimit(t *testing.T) {
	root := DescNode{Type: TypeColumn}
	cur := &root
	for i := 1; i < MaxDepth+1; i++ {
		cur.Children = []DescNode{{Type: TypeColumn}}
		cur = &cur.Children[0]
	}
	err := Validate(root)
	if err == nil {
		t.Fatal("Validate() = nil, want depth error")
	}
	if !strings.Contains(err.Error(), "depth") {
		t.Fatalf("Validate() = %v, want depth error", err)
	}
}

func TestValidateAcceptsExactDepthLimit(t *testing.T) {
	root := DescNode{Type: TypeColumn}
	cur := &root
	for i := 1; i < MaxDepth; i++ {
		cur.Children = []DescNode{{Type: TypeColumn}}
		cur = &cur.Children[0]
	}
	if err := Validate(root); err != nil {
		t.Fatalf("Validate() = %v, want nil at exact max depth", err)
	}
}

func TestValidateRejectsTooManyNodes(t *testing.T) {
	children := make([]DescNode, MaxNodes)
	for i := range children {
		children[i] = DescNode{Type: TypeText, Props: map[string]any{"text": "x"}}
	}
	tree := DescNode{Type: TypeColumn, Children: children}
	err := Validate(tree)
	if err == nil {
		t.Fatal("Validate() = nil, want node count error")
	}
	if !strings.Contains(err.Error(), "node count") {
		t.Fatalf("Validate() = %v, want node count error", err)
	}
}

func TestValidateRejectsOversizedText(t *testing.T) {
	tree := DescNode{
		Type: TypeColumn,
		Children: []DescNode{{
			Type:  TypeText,
			Props: map[string]any{"text": strings.Repeat("a", MaxTextBytes+1)},
		}},
	}
	err := Validate(tree)
	if err == nil {
		t.Fatal("Validate() = nil, want text length error")
	}
	if !strings.Contains(err.Error(), "text length") {
		t.Fatalf("Validate() = %v, want text length error", err)
	}
}

func TestValidateRejectsEmptyCommandRef(t *testing.T) {
	tree := DescNode{
		Type: TypeButton,
		On:   map[string]CommandRef{"click": {}},
	}
	if err := Validate(tree); err == nil {
		t.Fatal("Validate() = nil, want empty command error")
	}
}

func TestErrorNodeIsValid(t *testing.T) {
	if err := Validate(ErrorNode("boom")); err != nil {
		t.Fatalf("ErrorNode() invalid: %v", err)
	}
}
