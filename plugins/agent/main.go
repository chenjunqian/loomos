package main

import (
	"context"
	"strings"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

const (
	agentMainBg    = "#1e1e1e"
	agentPanelBg   = "#2a2a2a"
	agentBubbleBg  = "#2f2f2f"
	agentText      = "#e5e5e5"
	agentTextMuted = "#8a8a8a"
	agentBorder    = "#3a3a3a"
	agentAccent    = "#4d6bfe"
)

// Init registers the agent chat page, signals, commands and shell slot entries.
//
// All visible chat regions are Slots with defaults so third-party plugins can
// replace, append to or wrap the empty state, transcript, messages, composer
// input and composer actions.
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
	empty, _, err := api.Signal("agent.empty", true)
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
		appendMessage(messages, "You", text, true)
		draft.Set("")
		empty.Set(false)
		status.Set("Thinking...")

		replyRaw, err := api.ExecCommand(ctx, "model.complete", []any{text})
		if err != nil {
			appendMessage(messages, "Agent", "(model plugin unavailable: "+err.Error()+")", false)
			status.Set("Model plugin unavailable")
			return nil, nil
		}
		reply, _ := replyRaw.(string)
		if strings.TrimSpace(reply) == "" {
			reply = "(empty response)"
		}
		appendMessage(messages, "Agent", reply, false)
		status.Set("Ready")
		return reply, nil
	})

	api.Command("agent.clear", func(ctx context.Context, args []any) (any, error) {
		messages.Set([]any{})
		draft.Set("")
		empty.Set(true)
		status.Set("Plugin agent ready")
		return nil, nil
	})

	api.Page("agent", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return agentPage(), nil
	})

	api.Slot("header", pluginapi.SlotReplace, 20, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{agentHeader()}, nil
	})

	return nil
}

func agentPage() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-page",
		Props: map[string]any{"flex": 1, "gap": 10, "bg": agentMainBg},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeSlot,
				ID:    "agent-transcript-slot",
				Props: map[string]any{"name": "chat.transcript", "flex": 1, "gap": 0},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeScroll,
						ID:    "agent-scroll",
						Props: map[string]any{"flex": 1, "gap": 0, "padding": []int{12, 24}},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "agent-thread",
								Props: map[string]any{"gap": 16, "flex": 1},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeSlot,
										ID:    "agent-empty-slot",
										Props: map[string]any{"name": "chat.empty"},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeShow,
												ID:   "agent-empty-show",
												Bind: map[string]string{"when": "signal:agent.empty"},
												Children: []uidesc.DescNode{
													emptyState(),
												},
											},
										},
									},
									{
										Type:  uidesc.TypeSlot,
										ID:    "agent-messages-slot",
										Props: map[string]any{"name": "chat.messages"},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeColumn,
												ID:    "agent-message-list",
												Props: map[string]any{"gap": 16},
												Children: []uidesc.DescNode{
													{
														Type: uidesc.TypeFor,
														ID:   "agent-transcript",
														Bind: map[string]string{"items": "signal:agent.messages"},
														Children: []uidesc.DescNode{
															messageItem(),
														},
													},
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeSlot,
				ID:    "agent-composer-slot",
				Props: map[string]any{"name": "chat.composer", "gap": 0, "padding": []int{0, 24, 8, 24}},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "agent-composer-box",
						Props: map[string]any{"bg": agentPanelBg, "padding": []int{10, 14}, "gap": 8, "radius": 16, "border": 1, "borderColor": agentBorder},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-composer-input-slot",
								Props: map[string]any{"name": "chat.composer.input"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeTextInput,
										ID:   "agent-draft",
										Props: map[string]any{
											"placeholder": "Describe what you want to build, / commands, @ files or sessions",
											"label":       "Agent input",
											"bg":          agentPanelBg,
											"color":       agentText,
											"fontSize":    14,
										},
										Bind: map[string]string{"value": "signal:agent.draft"},
										On: map[string]uidesc.CommandRef{
											"submit": {Command: "agent.send"},
										},
									},
								},
							},
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-composer-actions-slot",
								Props: map[string]any{"name": "chat.composer.actions"},
								Children: []uidesc.DescNode{
									composerActions(),
								},
							},
						},
					},
				},
			},
		},
	}
}

func agentHeader() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "agent-header",
		Props: map[string]any{"gap": 10, "align": "center", "fill": true},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "agent-header-title-block",
				Props: map[string]any{"gap": 0, "flex": 1},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "agent-header-title",
						Props: map[string]any{"text": "Meet loomos Harness", "fontSize": 15, "bold": true, "color": "#f0f0f0"},
					},
					{
						Type:  uidesc.TypeRow,
						ID:    "agent-header-subtitle",
						Props: map[string]any{"gap": 6, "align": "center"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "agent-header-agent-name",
								Props: map[string]any{"text": "loomos AI Agent", "fontSize": 11, "color": agentTextMuted},
							},
							{
								Type:  uidesc.TypeText,
								ID:    "agent-header-status",
								Props: map[string]any{"text": "Plugin agent ready", "fontSize": 11, "color": agentTextMuted},
								Bind:  map[string]string{"text": "signal:agent.status"},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeButton,
				ID:    "agent-header-panel",
				Props: map[string]any{"text": "◫", "bg": agentMainBg, "color": agentTextMuted, "padding": []int{5, 8}, "radius": 8, "fontSize": 13},
			},
		},
	}
}

func emptyState() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-empty-state",
		Props: map[string]any{"gap": 10},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "agent-empty-eyebrow",
				Props: map[string]any{"text": "AI Agent - Hello World", "color": "#7a7a7a", "fontSize": 11},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "agent-empty-thought",
				Props: map[string]any{"gap": 6, "align": "center"},
				Children: []uidesc.DescNode{
					{Type: uidesc.TypeText, ID: "agent-empty-thought-text", Props: map[string]any{"text": "Thought for a while", "color": agentTextMuted, "fontSize": 12}},
					{Type: uidesc.TypeText, ID: "agent-empty-thought-chevron", Props: map[string]any{"text": "›", "color": agentTextMuted, "fontSize": 12}},
				},
			},
			{Type: uidesc.TypeBox, ID: "agent-empty-divider", Props: map[string]any{"height": 1, "bg": "#333333"}},
			{
				Type: uidesc.TypeText,
				ID:   "agent-empty-intro",
				Props: map[string]any{
					"text":     "I'm loomos Harness, an extensible agent workspace built on a plugin-first architecture. Run me as a desktop app or extend me with plugins.",
					"color":    agentText,
					"fontSize": 14,
				},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-empty-help-title",
				Props: map[string]any{"text": "I can help with:", "color": agentText, "fontSize": 14},
			},
			emptyHelpLine("agent-empty-help-1", "1. Everyday work — Organize files, analyze data, draft docs, and create slides."),
			emptyHelpLine("agent-empty-help-2", "2. Coding — Explore repos, fix bugs, build features, and run tests."),
			emptyHelpLine("agent-empty-help-3", "3. Research — Find information, verify facts, and cite sources."),
			emptyHelpLine("agent-empty-help-4", "4. Background tasks — Run scripts, batch-process files, and track progress."),
			emptyHelpLine("agent-empty-help-5", "5. Plugins — Add or build plugins to fit your workflow."),
			{
				Type:  uidesc.TypeText,
				ID:    "agent-empty-more",
				Props: map[string]any{"text": "And so much more...", "color": agentTextMuted, "fontSize": 13},
			},
		},
	}
}

func emptyHelpLine(id, text string) uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeText,
		ID:    id,
		Props: map[string]any{"text": text, "color": "#d4d4d4", "fontSize": 13},
	}
}

func messageItem() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-message-item",
		Props: map[string]any{"gap": 8, "flex": 1},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeShow,
				ID:   "agent-message-user-show",
				Bind: map[string]string{"when": "item:isUser"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeRow,
						ID:    "agent-user-row",
						Props: map[string]any{"justify": "end", "gap": 0},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "agent-user-bubble",
								Props: map[string]any{"bg": agentBubbleBg, "padding": []int{10, 14}, "radius": 14, "maxWidth": 480, "gap": 0},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "agent-user-text",
										Props: map[string]any{"text": "", "color": "#f0f0f0", "fontSize": 14},
										Bind:  map[string]string{"text": "item:text"},
									},
								},
							},
						},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "agent-message-agent-show",
				Bind: map[string]string{"when": "item:isAgent"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "agent-agent-message",
						Props: map[string]any{"gap": 8},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeRow,
								ID:    "agent-agent-thought",
								Props: map[string]any{"gap": 6, "align": "center"},
								Children: []uidesc.DescNode{
									{Type: uidesc.TypeText, ID: "agent-agent-thought-text", Props: map[string]any{"text": "Thought for a while", "color": agentTextMuted, "fontSize": 12}},
									{Type: uidesc.TypeText, ID: "agent-agent-thought-chevron", Props: map[string]any{"text": "›", "color": agentTextMuted, "fontSize": 12}},
								},
							},
							{Type: uidesc.TypeBox, ID: "agent-agent-divider", Props: map[string]any{"height": 1, "bg": "#333333"}},
							{
								Type:  uidesc.TypeText,
								ID:    "agent-agent-text",
								Props: map[string]any{"text": "", "color": agentText, "fontSize": 14},
								Bind:  map[string]string{"text": "item:text"},
							},
						},
					},
				},
			},
		},
	}
}

func composerActions() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "agent-composer-actions",
		Props: map[string]any{"gap": 8, "align": "center"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeButton,
				ID:    "agent-attach-button",
				Props: map[string]any{"text": "+", "bg": "#333333", "color": agentText, "radius": 14, "padding": []int{3, 9}, "fontSize": 14},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-workspace-mode",
				Props: map[string]any{"text": "Workspace Write ⌄", "color": "#bdbdbd", "fontSize": 12, "flex": 1},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-model-selector",
				Props: map[string]any{"text": "DeepSeek-V4.1-Flash High ⌄", "color": "#bdbdbd", "fontSize": 12},
			},
			{
				Type:  uidesc.TypeButton,
				ID:    "agent-send-button",
				Props: map[string]any{"text": "Send", "bg": agentAccent, "color": "#ffffff", "radius": 14, "padding": []int{6, 14}, "fontSize": 13, "bold": true},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "agent.send"},
				},
			},
		},
	}
}

func appendMessage(messages pluginapi.Signal, role string, text string, isUser bool) {
	existing, _ := messages.Get().([]any)
	next := make([]any, 0, len(existing)+1)
	next = append(next, existing...)
	next = append(next, map[string]any{
		"role":    role,
		"text":    text,
		"isUser":  isUser,
		"isAgent": !isUser,
	})
	messages.Set(next)
}
