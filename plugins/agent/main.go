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
// replace, append to or wrap the empty state, transcript, timeline blocks,
// composer input, backend/options selectors and actions.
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
	// Runtime-owned signals may already exist if the runtime started first.
	timeline, _, _ := api.Signal("agent.timeline", []any{})
	_, _, _ = api.Signal("agent.adapters", []any{})
	_, _, _ = api.Signal("agent.options", []any{})
	_, _, _ = api.Signal("agent.running", false)
	_, _, _ = api.Signal("agent.slash_commands", defaultSlashCommands())
	_, _, _ = api.Signal("agent.mentions", []any{})
	_, _, _ = api.Signal("agent.active.adapter", "")
	_, _, _ = api.Signal("agent.active.adapter_label", "Select agent ▾")
	menuOpen, _, menuErr := api.Signal("agent.backend_menu_open", false)
	if menuErr != nil {
		return menuErr
	}

	api.Command("agent.send", func(ctx context.Context, args []any) (any, error) {
		raw, _ := draft.Get().(string)
		text := strings.TrimSpace(raw)
		if len(args) > 0 {
			if s, ok := args[0].(string); ok && strings.TrimSpace(s) != "" {
				text = strings.TrimSpace(s)
			}
		}
		if text == "" {
			status.Set("Type a message first")
			return nil, nil
		}
		draft.Set("")
		empty.Set(false)
		status.Set("Thinking...")

		// Prefer the compiled Go agent runtime when present.
		_, rtErr := api.ExecCommand(ctx, "agentrt.send", []any{text})
		if rtErr == nil {
			return nil, nil
		}
		if !strings.Contains(rtErr.Error(), "not registered") {
			status.Set("Model plugin unavailable")
			return nil, nil
		}

		// Backward-compatible fallback when the runtime is not attached.
		appendMessage(messages, "You", text, true)
		appendTimelineMessage(timeline, "You", text, true, "user")

		replyRaw, err := api.ExecCommand(ctx, "model.complete", []any{text})
		if err != nil {
			appendMessage(messages, "Agent", "(model plugin unavailable: "+err.Error()+")", false)
			appendTimelineMessage(timeline, "Agent", "(model plugin unavailable: "+err.Error()+")", false, "assistant")
			status.Set("Model plugin unavailable")
			return nil, nil
		}
		reply, _ := replyRaw.(string)
		if strings.TrimSpace(reply) == "" {
			reply = "(empty response)"
		}
		appendMessage(messages, "Agent", reply, false)
		appendTimelineMessage(timeline, "Agent", reply, false, "assistant")
		status.Set("Ready")
		return reply, nil
	})

	api.Command("agent.clear", func(ctx context.Context, args []any) (any, error) {
		messages.Set([]any{})
		if timeline != nil {
			timeline.Set([]any{})
		}
		draft.Set("")
		empty.Set(true)
		status.Set("Plugin agent ready")
		return nil, nil
	})

	api.Command("agent.cancel", func(ctx context.Context, args []any) (any, error) {
		_, err := api.ExecCommand(ctx, "agentrt.cancel", args)
		return nil, err
	})

	api.Command("agent.set_adapter", func(ctx context.Context, args []any) (any, error) {
		_, err := api.ExecCommand(ctx, "session.set_adapter", args)
		return nil, err
	})

	api.Command("agent.toggle_backend_menu", func(ctx context.Context, args []any) (any, error) {
		open, _ := menuOpen.Get().(bool)
		menuOpen.Set(!open)
		return nil, nil
	})

	api.Command("agent.select_backend", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		_, err := api.ExecCommand(ctx, "session.set_adapter", args)
		menuOpen.Set(false)
		return nil, err
	})

	api.Command("agent.set_option", func(ctx context.Context, args []any) (any, error) {
		_, err := api.ExecCommand(ctx, "session.set_option", args)
		return nil, err
	})

	api.Page("agent", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return agentPage(), nil
	})

	api.Slot("header", pluginapi.SlotReplace, 20, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{agentHeader()}, nil
	})

	return nil
}

func defaultSlashCommands() []any {
	return []any{
		map[string]any{"trigger": "/clear", "label": "/clear", "description": "Clear the current transcript"},
		map[string]any{"trigger": "/new", "label": "/new", "description": "Start a new session"},
		map[string]any{"trigger": "/handoff", "label": "/handoff", "description": "Hand off this session to another agent"},
	}
}

func agentPage() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-page",
		Props: map[string]any{"flex": 1, "gap": 10, "bg": agentMainBg},
		Bind:  map[string]string{"bg": "signal:theme.bg"},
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
														Bind: map[string]string{"items": "signal:agent.timeline"},
														Children: []uidesc.DescNode{
															timelineItem(),
														},
													},
												},
											},
										},
									},
									{
										Type: uidesc.TypeShow,
										ID:   "agent-earlier-show",
										Bind: map[string]string{"when": "signal:agent.has_earlier"},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeButton,
												ID:    "agent-load-earlier",
												Props: map[string]any{"text": "Load earlier", "bg": agentPanelBg, "color": agentTextMuted, "padding": []int{6, 10}, "radius": 8, "fontSize": 12},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "session.load_earlier"},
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
				Props: map[string]any{"name": "chat.composer", "gap": 6, "padding": []int{0, 24, 8, 24}},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-composer-backend-slot",
						Props: map[string]any{"name": "chat.composer.backend", "gap": 6},
						Children: []uidesc.DescNode{
							backendSelector(),
						},
					},
					{
						Type:  uidesc.TypeColumn,
						ID:    "agent-composer-box",
						Props: map[string]any{"bg": agentPanelBg, "padding": []int{10, 14}, "gap": 8, "radius": 16, "border": 1, "borderColor": agentBorder},
						Bind:  map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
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
										Bind: map[string]string{"value": "signal:agent.draft", "bg": "signal:theme.panel_bg", "color": "signal:theme.text"},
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
						Bind:  map[string]string{"color": "signal:theme.text"},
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
							{
								Type:  uidesc.TypeText,
								ID:    "agent-header-active-status",
								Props: map[string]any{"text": "", "fontSize": 11, "color": agentTextMuted},
								Bind:  map[string]string{"text": "signal:agent.active.status"},
							},
							{
								Type:  uidesc.TypeText,
								ID:    "agent-header-active-session",
								Props: map[string]any{"text": "", "fontSize": 11, "color": agentTextMuted},
								Bind:  map[string]string{"text": "signal:agent.active.session"},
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

func timelineItem() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-timeline-item",
		Props: map[string]any{"gap": 6, "flex": 1},
		Children: []uidesc.DescNode{
			// User text bubble.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-user-show",
				Bind: map[string]string{"when": "item:is_user"},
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
								Bind:  map[string]string{"bg": "signal:theme.selected_bg"},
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
			// Assistant text.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-assistant-show",
				Bind: map[string]string{"when": "item:is_agent"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "agent-agent-message",
						Props: map[string]any{"gap": 8},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "agent-agent-text",
								Props: map[string]any{"text": "", "color": agentText, "fontSize": 14},
								Bind:  map[string]string{"text": "item:text", "color": "signal:theme.text"},
							},
						},
					},
				},
			},
			// Thought block.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-thought-show",
				Bind: map[string]string{"when": "item:is_thought"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-block-thought-slot",
						Props: map[string]any{"name": "chat.block.thought", "gap": 4},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "agent-thought-text",
								Props: map[string]any{"text": "Thought", "color": agentTextMuted, "fontSize": 12},
								Bind:  map[string]string{"text": "item:text"},
							},
						},
					},
				},
			},
			// Tool call block.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-tool-show",
				Bind: map[string]string{"when": "item:is_tool"},
				Children: []uidesc.DescNode{
					{
						Type:     uidesc.TypeSlot,
						ID:       "agent-block-tool-slot",
						Props:    map[string]any{"name": "chat.block.tool", "gap": 4},
						Children: []uidesc.DescNode{toolCard()},
					},
				},
			},
			// Interaction / approval block.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-interaction-show",
				Bind: map[string]string{"when": "item:is_interaction"},
				Children: []uidesc.DescNode{
					{
						Type:     uidesc.TypeSlot,
						ID:       "agent-block-interaction-slot",
						Props:    map[string]any{"name": "chat.block.interaction", "gap": 6},
						Children: []uidesc.DescNode{interactionCard()},
					},
				},
			},
			// Plan block.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-plan-show",
				Bind: map[string]string{"when": "item:is_plan"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-block-plan-slot",
						Props: map[string]any{"name": "chat.block.plan", "gap": 4},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "agent-plan-text",
								Props: map[string]any{"text": "", "color": agentText, "fontSize": 13},
								Bind:  map[string]string{"text": "item:steps_text"},
							},
						},
					},
				},
			},
			// Metrics block.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-metrics-show",
				Bind: map[string]string{"when": "item:is_metrics"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-block-metrics-slot",
						Props: map[string]any{"name": "chat.block.metrics", "gap": 4},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "agent-metrics-text",
								Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11},
								Bind:  map[string]string{"text": "item:text"},
							},
						},
					},
				},
			},
			// Backend-specific ext block.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-ext-show",
				Bind: map[string]string{"when": "item:is_ext"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-block-ext-slot",
						Props: map[string]any{"name": "chat.block.ext", "gap": 4},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "agent-ext-text",
								Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11},
								Bind:  map[string]string{"text": "item:payload_json"},
							},
						},
					},
				},
			},
			// Error block.
			{
				Type: uidesc.TypeShow,
				ID:   "agent-item-error-show",
				Bind: map[string]string{"when": "item:is_error"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "agent-error-text",
						Props: map[string]any{"text": "", "color": "#f87171", "fontSize": 13},
						Bind:  map[string]string{"text": "item:message"},
					},
				},
			},
		},
	}
}

func toolCard() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-tool-card",
		Props: map[string]any{"bg": agentPanelBg, "padding": []int{8, 10}, "gap": 4, "radius": 10, "border": 1, "borderColor": agentBorder},
		Bind:  map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "agent-tool-name",
				Props: map[string]any{"text": "", "color": agentText, "fontSize": 12, "bold": true},
				Bind:  map[string]string{"text": "item:name"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-tool-status",
				Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11},
				Bind:  map[string]string{"text": "item:status"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-tool-output",
				Props: map[string]any{"text": "", "color": agentText, "fontSize": 12},
				Bind:  map[string]string{"text": "item:output_preview"},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "agent-tool-expand-show",
				Bind: map[string]string{"when": "item:truncated"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeButton,
						ID:    "agent-tool-expand",
						Props: map[string]any{"text": "Expand output", "bg": agentMainBg, "color": agentAccent, "padding": []int{4, 8}, "radius": 6, "fontSize": 11},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "tool.expand", Args: []any{"item:call_id", 0, 200, "item:session_id"}},
						},
					},
				},
			},
		},
	}
}

func interactionCard() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-interaction-card",
		Props: map[string]any{"bg": agentPanelBg, "padding": []int{10, 12}, "gap": 6, "radius": 10, "border": 1, "borderColor": agentAccent},
		Bind:  map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.accent"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "agent-interaction-title",
				Props: map[string]any{"text": "", "color": agentText, "fontSize": 13, "bold": true},
				Bind:  map[string]string{"text": "item:title"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-interaction-detail",
				Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 12},
				Bind:  map[string]string{"text": "item:detail"},
			},
			{
				Type: uidesc.TypeFor,
				ID:   "agent-interaction-options",
				Bind: map[string]string{"items": "item:options"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeRow,
						ID:    "agent-interaction-option-row",
						Props: map[string]any{"gap": 6},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeButton,
								ID:    "agent-interaction-option",
								Props: map[string]any{"text": "", "bg": agentAccent, "color": "#ffffff", "padding": []int{5, 10}, "radius": 8, "fontSize": 12},
								Bind:  map[string]string{"text": "item:label"},
								On: map[string]uidesc.CommandRef{
									"click": {Command: "interaction.reply", Args: []any{"item:request_id", "item:option_id", "item:session_id"}},
								},
							},
						},
					},
				},
			},
		},
	}
}

func backendSelector() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-backend-selector",
		Props: map[string]any{"gap": 6},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "agent-backend-trigger-row",
				Props: map[string]any{"gap": 8, "align": "center", "justify": "end"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "agent-backend-trigger-label",
						Props: map[string]any{"text": "Agent", "color": agentTextMuted, "fontSize": 11},
						Bind:  map[string]string{"color": "signal:theme.muted"},
					},
					{
						Type: uidesc.TypeButton,
						ID:   "agent-backend-trigger",
						Props: map[string]any{
							"text": "Select agent ▾", "label": "Agent backend selector", "bg": agentPanelBg, "color": agentText,
							"padding": []int{4, 10}, "radius": 8, "fontSize": 12,
						},
						Bind: map[string]string{
							"text":  "signal:agent.active.adapter_label",
							"bg":    "signal:theme.panel_bg",
							"color": "signal:theme.text",
						},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "agent.toggle_backend_menu"},
						},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "agent-backend-menu-show",
				Bind: map[string]string{"when": "signal:agent.backend_menu_open"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeRow,
						ID:    "agent-backend-menu-row",
						Props: map[string]any{"justify": "end"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "agent-backend-menu",
								Props: map[string]any{"width": 260, "bg": agentPanelBg, "padding": 8, "gap": 4, "radius": 12, "border": 1, "borderColor": agentBorder},
								Bind:  map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "agent-backend-menu-title",
										Props: map[string]any{"text": "Select agent backend", "color": agentTextMuted, "fontSize": 11},
										Bind:  map[string]string{"color": "signal:theme.muted"},
									},
									{
										Type: uidesc.TypeFor,
										ID:   "agent-backend-options",
										Bind: map[string]string{"items": "signal:agent.adapters"},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeColumn,
												ID:    "agent-backend-option-item",
												Props: map[string]any{"gap": 2},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeButton,
														ID:    "agent-backend-option-button",
														Props: map[string]any{"text": "", "bg": agentPanelBg, "color": agentText, "padding": []int{7, 10}, "radius": 8, "fontSize": 12, "width": 244, "align": "start"},
														Bind:  map[string]string{"text": "item:display_name", "bg": "item:bg", "color": "item:color"},
														On: map[string]uidesc.CommandRef{
															"click": {Command: "agent.select_backend", Args: []any{"item:id"}},
														},
													},
													{
														Type:  uidesc.TypeText,
														ID:    "agent-backend-option-description",
														Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 10},
														Bind:  map[string]string{"text": "item:description", "color": "signal:theme.muted"},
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
				Type:  uidesc.TypeSlot,
				ID:    "agent-composer-options-slot",
				Props: map[string]any{"name": "chat.composer.options", "gap": 4},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeFor,
						ID:   "agent-model-options",
						Bind: map[string]string{"items": "signal:agent.options"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "agent-option-text",
								Props: map[string]any{"text": "DeepSeek-V4.1-Flash High ⌄", "color": "#bdbdbd", "fontSize": 12},
								Bind:  map[string]string{"text": "item:value"},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-workspace-mode",
				Props: map[string]any{"text": "Workspace Write ⌄", "color": "#bdbdbd", "fontSize": 12, "flex": 1},
			},
			{
				Type:  uidesc.TypeSlot,
				ID:    "agent-composer-cancel-slot",
				Props: map[string]any{"name": "chat.composer.cancel", "gap": 0},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeShow,
						ID:   "agent-cancel-show",
						Bind: map[string]string{"when": "signal:agent.running"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeButton,
								ID:    "agent-cancel-button",
								Props: map[string]any{"text": "Cancel", "bg": agentPanelBg, "color": "#f87171", "radius": 14, "padding": []int{6, 12}, "fontSize": 12},
								On: map[string]uidesc.CommandRef{
									"click": {Command: "agent.cancel"},
								},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeButton,
				ID:    "agent-send-button",
				Props: map[string]any{"text": "Send", "bg": agentAccent, "color": "#ffffff", "radius": 14, "padding": []int{6, 14}, "fontSize": 13, "bold": true},
				Bind:  map[string]string{"bg": "signal:theme.accent"},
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

func appendTimelineMessage(sig pluginapi.Signal, role string, text string, isUser bool, blockRole string) {
	if sig == nil {
		return
	}
	existing, _ := sig.Get().([]any)
	next := make([]any, 0, len(existing)+1)
	next = append(next, existing...)
	next = append(next, map[string]any{
		"kind":         "text",
		"block_id":     "legacy:" + role + ":" + text,
		"role":         blockRole,
		"text":         text,
		"is_text":      true,
		"is_user":      isUser,
		"is_agent":     !isUser,
		"is_assistant": !isUser,
		"final":        true,
		"done":         true,
	})
	sig.Set(next)
}
