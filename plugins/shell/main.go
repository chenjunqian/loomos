package main

import (
	"context"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

const (
	shellSidebarBg  = "#202020"
	shellMainBg     = "#1e1e1e"
	shellPanelBg    = "#2c2c2c"
	shellSelectedBg = "#343434"
	shellText       = "#ececec"
	shellTextMuted  = "#8a8a8a"
	shellAccent     = "#4d6bfe"
	shellBorder     = "#3a3a3a"
)

// Init registers the shell page, theme design tokens, session list signal and
// navigation commands. Every visible shell region is a named Slot with
// defaults so third-party plugins can replace, append to or wrap any part of
// the frame without modifying the host or this core plugin.
func Init(api pluginapi.HostAPI) error {
	// Theme tokens are host-bound Signals so a theme plugin can restyle the
	// whole app without rebuilding the description tree.
	themeDefaults := []struct {
		name  string
		value any
	}{
		{"theme.bg", shellMainBg},
		{"theme.sidebar_bg", shellSidebarBg},
		{"theme.panel_bg", shellPanelBg},
		{"theme.selected_bg", shellSelectedBg},
		{"theme.text", shellText},
		{"theme.muted", shellTextMuted},
		{"theme.accent", shellAccent},
		{"theme.border", shellBorder},
		{"theme.radius", 10},
	}
	for _, t := range themeDefaults {
		_, _, _ = api.Signal(t.name, t.value)
	}

	// Default sample sessions keep the shell useful before a runtime is
	// attached; the agent runtime replaces this signal once it starts.
	sampleSessions := []any{
		sampleSession("ls_demo_harness", "Meet loomos Harness", "loomos/model-echo", "idle", "● idle", true),
		sampleSession("ls_demo_slides", "Q3 summary slides", "loomos/model-echo", "idle", "● idle", false),
		sampleSession("ls_demo_review", "Review prep", "loomos/model-echo", "idle", "● idle", false),
		sampleSession("ls_demo_sales", "Sales report", "loomos/model-echo", "idle", "● idle", false),
	}
	_, _, _ = api.Signal("sessions.list", sampleSessions)
	_, _, _ = api.Signal("plugins.list", []any{})

	collapsed, _, err := api.Signal("shell.sidebar_collapsed", false)
	if err != nil {
		return err
	}
	expanded, _, err := api.Signal("shell.sidebar_expanded", true)
	if err != nil {
		return err
	}
	width, _, err := api.Signal("shell.sidebar_width", 240)
	if err != nil {
		return err
	}

	api.Command("shell.home", func(ctx context.Context, args []any) (any, error) {
		api.Navigate("shell")
		return nil, nil
	})

	api.Command("shell.toggle_sidebar", func(ctx context.Context, args []any) (any, error) {
		next, _ := collapsed.Get().(bool)
		next = !next
		collapsed.Set(next)
		expanded.Set(!next)
		if next {
			width.Set(56)
		} else {
			width.Set(240)
		}
		return nil, nil
	})

	api.Page("shell", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return shellPage(), nil
	})
	return nil
}

func sampleSession(id, title, adapterID, status, statusLabel string, selected bool) map[string]any {
	bg := ""
	if selected {
		bg = shellSelectedBg
	}
	return map[string]any{
		"id":           id,
		"title":        title,
		"adapter_id":   adapterID,
		"status":       status,
		"status_label": statusLabel,
		"selected":     selected,
		"bg":           bg,
		"running":      false,
		"waiting":      false,
	}
}

func shellPage() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-root",
		Props: map[string]any{"fill": true, "gap": 0, "bg": shellMainBg, "align": "stretch"},
		Bind:  map[string]string{"bg": "signal:theme.bg"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "shell-sidebar-column",
				Props: map[string]any{"width": 240, "bg": shellSidebarBg, "padding": []int{12, 12}, "gap": 8},
				Bind: map[string]string{
					"bg":    "signal:theme.sidebar_bg",
					"width": "signal:shell.sidebar_width",
				},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "shell-sidebar-slot",
						Props: map[string]any{"name": "sidebar", "flex": 1, "gap": 10},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeRow,
								ID:    "shell-sidebar-top-row",
								Props: map[string]any{"gap": 4, "align": "center", "justify": "center"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeShow,
										ID:   "shell-sidebar-expanded-top-show",
										Bind: map[string]string{"when": "signal:shell.sidebar_expanded"},
										Children: []uidesc.DescNode{
											{
												Type:     uidesc.TypeSlot,
												ID:       "shell-brand-slot",
												Props:    map[string]any{"name": "sidebar.brand", "gap": 0, "flex": 1},
												Children: []uidesc.DescNode{brandRow()},
											},
											{
												Type: uidesc.TypeButton,
												ID:   "shell-sidebar-collapse-button",
												Props: map[string]any{
													"text": "◫", "label": "Collapse sidebar", "bg": shellMainBg, "color": shellTextMuted,
													"padding": []int{5, 8}, "radius": 8, "fontSize": 13,
												},
												Bind: map[string]string{"bg": "signal:theme.bg", "color": "signal:theme.muted"},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "shell.toggle_sidebar"},
												},
											},
										},
									},
									{
										Type: uidesc.TypeShow,
										ID:   "shell-sidebar-collapsed-top-show",
										Bind: map[string]string{"when": "signal:shell.sidebar_collapsed"},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeButton,
												ID:   "shell-sidebar-expand-button",
												Props: map[string]any{
													"text": "◫", "label": "Expand sidebar", "bg": shellMainBg, "color": shellTextMuted,
													"padding": []int{5, 8}, "radius": 8, "fontSize": 13,
												},
												Bind: map[string]string{"bg": "signal:theme.bg", "color": "signal:theme.muted"},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "shell.toggle_sidebar"},
												},
											},
										},
									},
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "shell-sidebar-expanded-content-show",
								Bind: map[string]string{"when": "signal:shell.sidebar_expanded"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeSlot,
										ID:    "shell-new-session-slot",
										Props: map[string]any{"name": "sidebar.new-session"},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeButton,
												ID:   "shell-new-session-button",
												Props: map[string]any{
													"text": "＋  New Session", "bg": shellPanelBg, "color": shellText,
													"padding": []int{10, 12}, "radius": 10, "width": 216, "fontSize": 13,
												},
												Bind: map[string]string{"bg": "signal:theme.panel_bg", "color": "signal:theme.text"},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "session.new"},
												},
											},
										},
									},
									{
										Type:  uidesc.TypeSlot,
										ID:    "shell-nav-slot",
										Props: map[string]any{"name": "sidebar.nav", "gap": 4},
										Children: []uidesc.DescNode{
											navButton("shell-nav-plugins", "❖  Plugins"),
										},
									},
									{
										Type:  uidesc.TypeSlot,
										ID:    "shell-workspace-slot",
										Props: map[string]any{"name": "sidebar.workspace", "flex": 1, "gap": 8},
										Children: []uidesc.DescNode{
											workspaceHeaderRow(),
											{
												Type:  uidesc.TypeSlot,
												ID:    "shell-sessions-slot",
												Props: map[string]any{"name": "sidebar.sessions", "gap": 4},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "shell-session-list",
														Props: map[string]any{"gap": 4},
														Children: []uidesc.DescNode{
															{
																Type: uidesc.TypeFor,
																ID:   "shell-session-items",
																Bind: map[string]string{"items": "signal:sessions.list"},
																Children: []uidesc.DescNode{
																	sessionItem(),
																},
															},
														},
													},
													workspaceFolderRow("shell-workspace-default", "Default workspace"),
													workspaceFolderRow("shell-workspace-data", "Data analysis"),
													workspaceFolderRow("shell-workspace-plugins", "loomos plugin dev"),
												},
											},
										},
									},
								},
							},
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "shell-sidebar-footer-show",
						Bind: map[string]string{"when": "signal:shell.sidebar_expanded"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "shell-footer-slot",
								Props: map[string]any{"name": "sidebar.footer", "gap": 6},
								Children: []uidesc.DescNode{
									{Type: uidesc.TypeBox, ID: "shell-footer-divider", Props: map[string]any{"height": 1, "bg": "#333333"}},
									{
										Type:  uidesc.TypeRow,
										ID:    "shell-profile-row",
										Props: map[string]any{"gap": 8, "align": "center", "padding": []int{4, 4}},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeText,
												ID:    "shell-profile-avatar",
												Props: map[string]any{"text": "◉", "color": shellAccent, "fontSize": 16},
												Bind:  map[string]string{"color": "signal:theme.accent"},
											},
											{
												Type:  uidesc.TypeText,
												ID:    "shell-profile-name",
												Props: map[string]any{"text": "loomos", "color": shellText, "fontSize": 13, "flex": 1},
												Bind:  map[string]string{"color": "signal:theme.text"},
											},
											{
												Type:  uidesc.TypeText,
												ID:    "shell-profile-more",
												Props: map[string]any{"text": "⌃", "color": shellTextMuted, "fontSize": 12},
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
				Type:  uidesc.TypeColumn,
				ID:    "shell-main-column",
				Props: map[string]any{"flex": 1, "gap": 0, "bg": shellMainBg},
				Bind:  map[string]string{"bg": "signal:theme.bg"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "shell-header-slot",
						Props: map[string]any{"name": "header", "bg": shellMainBg, "padding": []int{10, 16}, "gap": 0, "height": 56},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeRow,
								ID:    "shell-default-header",
								Props: map[string]any{"gap": 8, "align": "center", "fill": true},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "shell-header-title",
										Props: map[string]any{"text": "loomos", "fontSize": 16, "bold": true, "color": shellText, "flex": 1},
										Bind:  map[string]string{"color": "signal:theme.text"},
									},
									{
										Type:  uidesc.TypeText,
										ID:    "shell-header-status",
										Props: map[string]any{"text": "idle", "color": shellTextMuted, "fontSize": 11},
										Bind:  map[string]string{"text": "signal:agent.active.status"},
									},
									{
										Type:  uidesc.TypeText,
										ID:    "shell-header-panel-icon",
										Props: map[string]any{"text": "◫", "color": shellTextMuted, "fontSize": 14},
									},
								},
							},
						},
					},
					{
						Type:  uidesc.TypeSlot,
						ID:    "shell-content-slot",
						Props: map[string]any{"name": "content", "flex": 1, "gap": 0, "bg": shellMainBg},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "shell-default-content",
								Props: map[string]any{"flex": 1, "padding": 24, "gap": 8},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "shell-default-content-title",
										Props: map[string]any{"text": "Welcome to loomos", "color": shellText, "fontSize": 18, "bold": true},
										Bind:  map[string]string{"color": "signal:theme.text"},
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

func brandRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-brand-row",
		Props: map[string]any{"gap": 8, "align": "center", "padding": []int{2, 2}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "shell-brand-mark",
				Props: map[string]any{"text": "◆", "color": shellAccent, "fontSize": 16},
				Bind:  map[string]string{"color": "signal:theme.accent"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "shell-brand-name",
				Props: map[string]any{"text": "loomos", "color": shellText, "fontSize": 18, "bold": true},
				Bind:  map[string]string{"color": "signal:theme.text"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "shell-brand-badge",
				Props: map[string]any{"text": "HARNESS", "color": "#1e1e1e", "bg": shellText, "fontSize": 9, "bold": true, "padding": []int{2, 5}, "radius": 4},
			},
		},
	}
}

func navButton(id, label string) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": label, "bg": shellSidebarBg, "color": shellText,
			"padding": []int{8, 10}, "radius": 8, "width": 216, "fontSize": 13,
		},
		Bind: map[string]string{"bg": "signal:theme.sidebar_bg", "color": "signal:theme.text"},
	}
}

func workspaceHeaderRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-workspace-header",
		Props: map[string]any{"gap": 6, "align": "center", "padding": []int{2, 2}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "shell-workspace-title",
				Props: map[string]any{"text": "Workspace", "color": shellTextMuted, "fontSize": 11, "flex": 1},
				Bind:  map[string]string{"color": "signal:theme.muted"},
			},
			{Type: uidesc.TypeText, ID: "shell-workspace-actions", Props: map[string]any{"text": "⌕  ≡  ＋", "color": shellTextMuted, "fontSize": 12}},
		},
	}
}

func workspaceFolderRow(id, label string) uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    id,
		Props: map[string]any{"gap": 6, "align": "center", "padding": []int{5, 5}},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeText, ID: id + "-chevron", Props: map[string]any{"text": "▸", "color": shellTextMuted, "fontSize": 10}},
			{Type: uidesc.TypeText, ID: id + "-label", Props: map[string]any{"text": label, "color": "#cfcfcf", "fontSize": 13}},
		},
	}
}

func sessionItem() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "shell-session-item",
		Props: map[string]any{"gap": 2},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeButton,
				ID:   "shell-session-button",
				Props: map[string]any{
					"text": "", "bg": shellSidebarBg, "color": shellText,
					"padding": []int{8, 8}, "radius": 8, "width": 216, "fontSize": 13, "align": "start",
				},
				Bind: map[string]string{
					"text":  "item:title",
					"bg":    "item:bg",
					"color": "item:color",
				},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "session.switch", Args: []any{"item:id"}},
				},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "shell-session-status",
				Props: map[string]any{"text": "", "color": shellTextMuted, "fontSize": 10},
				Bind:  map[string]string{"text": "item:status_label"},
			},
		},
	}
}
