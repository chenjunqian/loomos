package main

import (
	"context"
	"strings"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

// Init registers the hello page, signals, commands and slot contributions.
func Init(api pluginapi.HostAPI) error {
	draft, _, err := api.Signal("hello.draft", "")
	if err != nil {
		return err
	}
	items, _, err := api.Signal("hello.items", []any{})
	if err != nil {
		return err
	}
	status, _, err := api.Signal("hello.status", "Ready")
	if err != nil {
		return err
	}

	api.Command("hello.add", func(ctx context.Context, args []any) (any, error) {
		raw, _ := draft.Get().(string)
		text := strings.TrimSpace(raw)
		if text == "" {
			status.Set("Type something first")
			return nil, nil
		}
		existing, _ := items.Get().([]any)
		next := make([]any, 0, len(existing)+1)
		next = append(next, existing...)
		next = append(next, text)
		items.Set(next)
		draft.Set("")
		status.Set("Added: " + text)
		return nil, nil
	})

	api.Command("hello.clear", func(ctx context.Context, args []any) (any, error) {
		items.Set([]any{})
		draft.Set("")
		status.Set("Cleared")
		return nil, nil
	})

	api.Command("hello.navigate", func(ctx context.Context, args []any) (any, error) {
		api.Navigate("hello")
		return nil, nil
	})

	api.Command("hello.unload", func(ctx context.Context, args []any) (any, error) {
		api.Emit("loomos:unload", "hello")
		return nil, nil
	})

	api.Page("hello", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{
			Type:  uidesc.TypeColumn,
			ID:    "hello-page",
			Props: map[string]any{"gap": 12},
			Children: []uidesc.DescNode{
				{
					Type:  uidesc.TypeText,
					ID:    "hello-title",
					Props: map[string]any{"text": "Hello plugin", "fontSize": 24, "bold": true},
				},
				{
					Type:  uidesc.TypeText,
					ID:    "hello-status",
					Props: map[string]any{"text": "Ready", "color": "#475569"},
					Bind:  map[string]string{"text": "signal:hello.status"},
				},
				{
					Type: uidesc.TypeRow,
					ID:   "hello-input-row",
					Props: map[string]any{
						"gap": 8,
					},
					Children: []uidesc.DescNode{
						{
							Type:  uidesc.TypeTextInput,
							ID:    "hello-draft",
							Props: map[string]any{"placeholder": "Type a task and press Add", "label": "Task input", "flex": 1},
							Bind:  map[string]string{"value": "signal:hello.draft"},
						},
						{
							Type:  uidesc.TypeButton,
							ID:    "hello-add-button",
							Props: map[string]any{"text": "Add"},
							On: map[string]uidesc.CommandRef{
								"click": {Command: "hello.add"},
							},
						},
						{
							Type:  uidesc.TypeButton,
							ID:    "hello-clear-button",
							Props: map[string]any{"text": "Clear"},
							On: map[string]uidesc.CommandRef{
								"click": {Command: "hello.clear"},
							},
						},
					},
				},
				{
					Type:  uidesc.TypeText,
					ID:    "hello-list-title",
					Props: map[string]any{"text": "Items", "bold": true},
				},
				{
					Type:  uidesc.TypeFor,
					ID:    "hello-items",
					Bind:  map[string]string{"items": "signal:hello.items"},
					Props: map[string]any{"gap": 4},
					Children: []uidesc.DescNode{
						{
							Type:  uidesc.TypeRow,
							ID:    "hello-item-row",
							Props: map[string]any{"padding": 8, "gap": 8, "bg": "#f1f5f9"},
							Children: []uidesc.DescNode{
								{
									Type: uidesc.TypeText,
									ID:   "hello-item-text",
									Bind: map[string]string{"text": "item"},
								},
							},
						},
					},
				},
			},
		}, nil
	})

	api.Slot("header", pluginapi.SlotReplace, 10, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "hello-header",
				Props: map[string]any{"gap": 8, "fill": true},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "hello-header-title",
						Props: map[string]any{"text": "loomos + hello plugin", "fontSize": 18, "bold": true, "flex": 1},
					},
					{
						Type:  uidesc.TypeButton,
						ID:    "hello-unload-button",
						Props: map[string]any{"text": "Unload hello"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "hello.unload"},
						},
					},
				},
			},
		}, nil
	})

	api.Slot("sidebar", pluginapi.SlotAppend, 10, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{
			{
				Type:  uidesc.TypeButton,
				ID:    "hello-nav-button",
				Props: map[string]any{"text": "Hello"},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "hello.navigate"},
				},
			},
		}, nil
	})

	return nil
}
