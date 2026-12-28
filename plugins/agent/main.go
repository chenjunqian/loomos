package main

import (
	"context"
	"strings"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

// Init registers the agent chat page, signals, commands and shell slot entries.
func Init(api pluginapi.HostAPI) error {
	draft, _, err := api.Signal("agent.draft", "")
	if err != nil {
		return err
	}
	messages, _, err := api.Signal("agent.messages", []any{})
	if err != nil {
		return err
	}
	status, _, err := api.Signal("agent.status", "Plugin agent ready")
	if err != nil {
		return err
	}

	api.Command("agent.send", func(ctx context.Context, args []any) (any, error) {
		raw, _ := draft.Get().(string)
		text := strings.TrimSpace(raw)
		if text == "" {
			status.Set("Type a message first")
			return nil, nil
		}
		appendMessage(messages, "You", text)
		draft.Set("")
		status.Set("Thinking...")

		replyRaw, err := api.ExecCommand(ctx, "model.complete", []any{text})
		if err != nil {
			appendMessage(messages, "Agent", "(model plugin unavailable: "+err.Error()+")")
			status.Set("Model plugin unavailable")
			return nil, nil
		}
		reply, _ := replyRaw.(string)
		if strings.TrimSpace(reply) == "" {
			reply = "(empty response)"
		}
		appendMessage(messages, "Agent", reply)
		status.Set("Ready")
		return reply, nil
	})

	api.Command("agent.clear", func(ctx context.Context, args []any) (any, error) {
		messages.Set([]any{})
		draft.Set("")
		status.Set("Plugin agent ready")
		return nil, nil
	})

	api.Command("agent.navigate", func(ctx context.Context, args []any) (any, error) {
		api.Navigate("agent")
		return nil, nil
	})

	api.Page("agent", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{
			Type:  uidesc.TypeColumn,
			ID:    "agent-page",
			Props: map[string]any{"gap": 10},
			Children: []uidesc.DescNode{
				{
					Type:  uidesc.TypeText,
					ID:    "agent-title",
					Props: map[string]any{"text": "AI Agent - Hello World", "fontSize": 24, "bold": true},
				},
				{
					Type:  uidesc.TypeText,
					ID:    "agent-status",
					Props: map[string]any{"text": "Plugin agent ready", "color": "#475569"},
					Bind:  map[string]string{"text": "signal:agent.status"},
				},
				{
					Type:  uidesc.TypeRow,
					ID:    "agent-input-row",
					Props: map[string]any{"gap": 8},
					Children: []uidesc.DescNode{
						{
							Type:  uidesc.TypeTextInput,
							ID:    "agent-draft",
							Props: map[string]any{"placeholder": "Say hello to the agent", "label": "Agent input", "flex": 1},
							Bind:  map[string]string{"value": "signal:agent.draft"},
						},
						{
							Type:  uidesc.TypeButton,
							ID:    "agent-send-button",
							Props: map[string]any{"text": "Send"},
							On: map[string]uidesc.CommandRef{
								"click": {Command: "agent.send"},
							},
						},
						{
							Type:  uidesc.TypeButton,
							ID:    "agent-clear-button",
							Props: map[string]any{"text": "Clear"},
							On: map[string]uidesc.CommandRef{
								"click": {Command: "agent.clear"},
							},
						},
					},
				},
				{
					Type:  uidesc.TypeText,
					ID:    "agent-transcript-title",
					Props: map[string]any{"text": "Transcript", "bold": true},
				},
				{
					Type:  uidesc.TypeFor,
					ID:    "agent-transcript",
					Bind:  map[string]string{"items": "signal:agent.messages"},
					Props: map[string]any{"gap": 6},
					Children: []uidesc.DescNode{
						{
							Type:  uidesc.TypeRow,
							ID:    "agent-message-row",
							Props: map[string]any{"padding": 8, "gap": 8, "bg": "#f1f5f9"},
							Children: []uidesc.DescNode{
								{
									Type:  uidesc.TypeText,
									ID:    "agent-message-role",
									Props: map[string]any{"text": "", "color": "#64748b", "bold": true},
									Bind:  map[string]string{"text": "item:role"},
								},
								{
									Type:  uidesc.TypeText,
									ID:    "agent-message-text",
									Props: map[string]any{"text": "", "flex": 1},
									Bind:  map[string]string{"text": "item:text"},
								},
							},
						},
					},
				},
			},
		}, nil
	})

	api.Slot("header", pluginapi.SlotReplace, 20, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "agent-header",
				Props: map[string]any{"gap": 8, "fill": true},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "agent-header-title",
						Props: map[string]any{"text": "loomos AI Agent", "fontSize": 18, "bold": true, "flex": 1},
					},
					{
						Type:  uidesc.TypeButton,
						ID:    "agent-header-clear",
						Props: map[string]any{"text": "Clear chat"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "agent.clear"},
						},
					},
				},
			},
		}, nil
	})

	api.Slot("sidebar", pluginapi.SlotAppend, 20, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{
			{
				Type:  uidesc.TypeButton,
				ID:    "agent-nav-button",
				Props: map[string]any{"text": "Agent"},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "agent.navigate"},
				},
			},
		}, nil
	})

	return nil
}

func appendMessage(messages pluginapi.Signal, role string, text string) {
	existing, _ := messages.Get().([]any)
	next := make([]any, 0, len(existing)+1)
	next = append(next, existing...)
	next = append(next, map[string]any{"role": role, "text": text})
	messages.Set(next)
}
