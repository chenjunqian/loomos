package main

import (
	"context"
	"strings"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

const (
	shellSidebarBg  = "#171717"
	shellMainBg     = "#1c1c1c"
	shellPanelBg    = "#2a2a2a"
	shellHoverBg    = "#242424"
	shellSelectedBg = "#303030"
	shellText       = "#ececec"
	shellTextMuted  = "#8a8a8a"
	shellAccent     = "#4d6bfe"
	shellBorder     = "#2f2f2f"

	// The session history sidebar takes a share of the whole window width so
	// it stays proportional on narrow and wide displays. The explorer panel
	// opens at the same share. The minimum width keeps the sidebar usable as
	// the window narrows; it matches the share at a 600 DIP wide window.
	shellSidebarShare        = 20
	shellSidebarDefaultFloor = 240
	shellSidebarMinWidth     = 120
	shellCollapsedWidth      = 56
	shellContentWidth        = 216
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
	// attached; the agent runtime replaces these signals once it starts.
	sampleSessions := []any{
		sampleSession("ls_demo_harness", "Meet loomos Harness", "loomos/model-echo", "idle", "● idle", true, "now"),
		sampleSession("ls_demo_slides", "Q3 summary slides", "loomos/model-echo", "idle", "● idle", false, "1d"),
		sampleSession("ls_demo_review", "Review prep", "loomos/model-echo", "idle", "● idle", false, "2d"),
		sampleSession("ls_demo_sales", "Sales report", "loomos/model-echo", "idle", "● idle", false, "3d"),
	}
	sampleView := []any{
		sampleViewSession("ls_demo_harness", "Meet loomos Harness", "loomos/model-echo", "idle", "● idle", true, "now"),
		sampleViewSession("ls_demo_slides", "Q3 summary slides", "loomos/model-echo", "idle", "● idle", false, "1d"),
		sampleViewSession("ls_demo_review", "Review prep", "loomos/model-echo", "idle", "● idle", false, "2d"),
		sampleViewSession("ls_demo_sales", "Sales report", "loomos/model-echo", "idle", "● idle", false, "3d"),
	}
	_, _, _ = api.Signal("sessions.list", sampleSessions)
	_, _, _ = api.Signal("sessions.view", sampleView)
	_, _, _ = api.Signal("sessions.view_empty", false)
	_, _, _ = api.Signal("plugins.list", []any{})
	workspaceActive, _, err := api.Signal("workspace.active", "")
	if err != nil {
		return err
	}
	workspaceActiveName, _, err := api.Signal("workspace.active_name", "")
	if err != nil {
		return err
	}

	collapsed, _, err := api.Signal("shell.sidebar_collapsed", false)
	if err != nil {
		return err
	}
	expanded, _, err := api.Signal("shell.sidebar_expanded", true)
	if err != nil {
		return err
	}
	width, _, err := api.Signal("shell.sidebar_width", shellSidebarShare)
	if err != nil {
		return err
	}
	sidebarMinWidth, _, err := api.Signal("shell.sidebar_min_width", shellSidebarMinWidth)
	if err != nil {
		return err
	}
	sidebarDefault, _, err := api.Signal("shell.sidebar_default", shellSidebarShare)
	if err != nil {
		return err
	}
	searchOpen, _, err := api.Signal("shell.search_open", false)
	if err != nil {
		return err
	}
	searchQuery, _, err := api.Signal("shell.search_query", "")
	if err != nil {
		return err
	}
	orderMenuOpen, _, err := api.Signal("shell.order_menu_open", false)
	if err != nil {
		return err
	}
	orderMode, _, err := api.Signal("shell.order_mode", "workspace")
	if err != nil {
		return err
	}
	orderWorkspaceSelected, _, err := api.Signal("shell.order_workspace_selected", true)
	if err != nil {
		return err
	}
	orderTreeSelected, _, err := api.Signal("shell.order_tree_selected", false)
	if err != nil {
		return err
	}
	orderRecentSelected, _, err := api.Signal("shell.order_recent_selected", false)
	if err != nil {
		return err
	}
	optionsSessionID, _, err := api.Signal("shell.session_options_id", "")
	if err != nil {
		return err
	}
	renameSessionID, _, err := api.Signal("shell.session_rename_id", "")
	if err != nil {
		return err
	}
	renameValue, _, err := api.Signal("shell.session_rename_value", "")
	if err != nil {
		return err
	}
	optionsWorkspacePath, _, err := api.Signal("shell.workspace_options_id", "")
	if err != nil {
		return err
	}
	renameWorkspacePath, _, err := api.Signal("shell.workspace_rename_id", "")
	if err != nil {
		return err
	}
	renameWorkspaceValue, _, err := api.Signal("shell.workspace_rename_value", "")
	if err != nil {
		return err
	}

	api.Command("shell.home", func(ctx context.Context, args []any) (any, error) {
		api.Navigate("shell")
		return nil, nil
	})

	api.Command("shell.workspace.active", func(ctx context.Context, args []any) (any, error) {
		path, _ := workspaceActive.Get().(string)
		name, _ := workspaceActiveName.Get().(string)
		return map[string]any{"path": path, "name": name}, nil
	})

	expandedSidebarShare := any(shellSidebarShare)
	api.Command("shell.toggle_sidebar", func(ctx context.Context, args []any) (any, error) {
		next, _ := collapsed.Get().(bool)
		next = !next
		collapsed.Set(next)
		expanded.Set(!next)
		if next {
			if current := shellSignalWidth(width.Get()); current > 0 {
				expandedSidebarShare = width.Get()
			}
			sidebarMinWidth.Set(shellCollapsedWidth)
			sidebarDefault.Set(shellCollapsedWidth)
			width.Set(shellCollapsedWidth)
		} else {
			sidebarMinWidth.Set(shellSidebarMinWidth)
			sidebarDefault.Set(shellSidebarShare)
			width.Set(expandedSidebarShare)
		}
		return nil, nil
	})

	api.Command("shell.sidebar.share", func(ctx context.Context, args []any) (any, error) {
		if isCollapsed, _ := collapsed.Get().(bool); isCollapsed {
			return 0.0, nil
		}
		return shellSignalWidth(width.Get()), nil
	})

	api.Command("shell.search.toggle", func(ctx context.Context, args []any) (any, error) {
		optionsSessionID.Set("")
		optionsWorkspacePath.Set("")
		renameWorkspacePath.Set("")
		renameWorkspaceValue.Set("")
		orderMenuOpen.Set(false)
		open, _ := searchOpen.Get().(bool)
		if open {
			searchOpen.Set(false)
			if q, _ := searchQuery.Get().(string); q != "" {
				searchQuery.Set("")
			}
		} else {
			searchOpen.Set(true)
		}
		return nil, refreshSessionView(api, ctx)
	})

	api.Command("shell.search.close", func(ctx context.Context, args []any) (any, error) {
		searchOpen.Set(false)
		return nil, nil
	})

	api.Command("shell.search.submit", func(ctx context.Context, args []any) (any, error) {
		return nil, refreshSessionView(api, ctx)
	})

	api.Command("shell.order.toggle", func(ctx context.Context, args []any) (any, error) {
		optionsSessionID.Set("")
		optionsWorkspacePath.Set("")
		renameWorkspacePath.Set("")
		renameWorkspaceValue.Set("")
		searchOpen.Set(false)
		open, _ := orderMenuOpen.Get().(bool)
		orderMenuOpen.Set(!open)
		return nil, refreshSessionView(api, ctx)
	})

	api.Command("shell.order.close", func(ctx context.Context, args []any) (any, error) {
		orderMenuOpen.Set(false)
		return nil, nil
	})

	api.Command("shell.order.set", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		mode, _ := args[0].(string)
		switch mode {
		case "workspace", "tree", "recent":
		default:
			return nil, nil
		}
		orderMode.Set(mode)
		orderWorkspaceSelected.Set(mode == "workspace")
		orderTreeSelected.Set(mode == "tree")
		orderRecentSelected.Set(mode == "recent")
		orderMenuOpen.Set(false)
		optionsSessionID.Set("")
		optionsWorkspacePath.Set("")
		renameWorkspacePath.Set("")
		renameWorkspaceValue.Set("")
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return mode, nil
	})

	api.Command("shell.session.options.toggle", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		if id == "" {
			return nil, nil
		}
		current, _ := optionsSessionID.Get().(string)
		if current == id {
			optionsSessionID.Set("")
		} else {
			optionsSessionID.Set(id)
			optionsWorkspacePath.Set("")
			renameSessionID.Set("")
			renameValue.Set("")
		}
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return id, nil
	})

	api.Command("shell.session.options.close", func(ctx context.Context, args []any) (any, error) {
		current, _ := optionsSessionID.Get().(string)
		if current == "" {
			return nil, nil
		}
		optionsSessionID.Set("")
		return nil, refreshSessionView(api, ctx)
	})

	api.Command("shell.session.rename.start", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		title := ""
		if len(args) > 1 {
			title, _ = args[1].(string)
		}
		if id == "" {
			return nil, nil
		}
		optionsSessionID.Set("")
		renameSessionID.Set(id)
		renameValue.Set(title)
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return id, nil
	})

	api.Command("shell.session.rename.submit", func(ctx context.Context, args []any) (any, error) {
		id := ""
		if len(args) > 0 {
			id, _ = args[0].(string)
		}
		raw, _ := renameValue.Get().(string)
		title := strings.TrimSpace(raw)
		if id != "" && title != "" {
			if _, err := api.ExecCommand(ctx, "session.rename", []any{id, title}); err != nil {
				if !strings.Contains(err.Error(), "not registered") {
					return nil, err
				}
			}
		}
		renameSessionID.Set("")
		renameValue.Set("")
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return title, nil
	})

	api.Command("shell.session.copy_id", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		if id == "" {
			return nil, nil
		}
		optionsSessionID.Set("")
		if _, err := api.ExecCommand(ctx, "session.copy_id", []any{id}); err != nil {
			return nil, err
		}
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return id, nil
	})

	api.Command("shell.session.archive", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		if id == "" {
			return nil, nil
		}
		optionsSessionID.Set("")
		if _, err := api.ExecCommand(ctx, "session.archive", []any{id}); err != nil {
			return nil, err
		}
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return id, nil
	})

	api.Command("shell.workspace.options.toggle", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		path, _ := args[0].(string)
		if path == "" {
			return nil, nil
		}
		current, _ := optionsWorkspacePath.Get().(string)
		if current == path {
			optionsWorkspacePath.Set("")
		} else {
			optionsWorkspacePath.Set(path)
			optionsSessionID.Set("")
			renameWorkspacePath.Set("")
			renameWorkspaceValue.Set("")
		}
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return path, nil
	})

	api.Command("shell.workspace.options.close", func(ctx context.Context, args []any) (any, error) {
		current, _ := optionsWorkspacePath.Get().(string)
		if current == "" {
			return nil, nil
		}
		optionsWorkspacePath.Set("")
		return nil, refreshSessionView(api, ctx)
	})

	api.Command("shell.workspace.rename.start", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		path, _ := args[0].(string)
		title := ""
		if len(args) > 1 {
			title, _ = args[1].(string)
		}
		if path == "" {
			return nil, nil
		}
		optionsWorkspacePath.Set("")
		optionsSessionID.Set("")
		renameWorkspacePath.Set(path)
		renameWorkspaceValue.Set(title)
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return path, nil
	})

	api.Command("shell.workspace.rename.submit", func(ctx context.Context, args []any) (any, error) {
		path := ""
		if len(args) > 0 {
			path, _ = args[0].(string)
		}
		raw, _ := renameWorkspaceValue.Get().(string)
		name := strings.TrimSpace(raw)
		if path != "" && name != "" {
			if _, err := api.ExecCommand(ctx, "workspace.rename", []any{path, name}); err != nil {
				if !strings.Contains(err.Error(), "not registered") {
					return nil, err
				}
			}
		}
		renameWorkspacePath.Set("")
		renameWorkspaceValue.Set("")
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return name, nil
	})

	api.Command("shell.workspace.open_folder", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		path, _ := args[0].(string)
		if path == "" {
			return nil, nil
		}
		optionsWorkspacePath.Set("")
		if _, err := api.ExecCommand(ctx, "workspace.open_folder", []any{path}); err != nil {
			if !strings.Contains(err.Error(), "not registered") {
				return nil, err
			}
		}
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return path, nil
	})

	api.Command("shell.workspace.delete", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		path, _ := args[0].(string)
		if path == "" {
			return nil, nil
		}
		optionsWorkspacePath.Set("")
		renameWorkspacePath.Set("")
		renameWorkspaceValue.Set("")
		if _, err := api.ExecCommand(ctx, "workspace.delete", []any{path}); err != nil {
			if !strings.Contains(err.Error(), "not registered") {
				return nil, err
			}
		}
		if err := refreshSessionView(api, ctx); err != nil {
			return nil, err
		}
		return path, nil
	})

	api.Page("shell", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return shellPage(), nil
	})
	return nil
}

func refreshSessionView(api pluginapi.HostAPI, ctx context.Context) error {
	_, err := api.ExecCommand(ctx, "session.view.refresh", nil)
	if err != nil && strings.Contains(err.Error(), "not registered") {
		return nil
	}
	return err
}

func sampleSession(id, title, adapterID, status, statusLabel string, selected bool, updatedLabel string) map[string]any {
	bg := ""
	if selected {
		bg = shellSelectedBg
	}
	return map[string]any{
		"id":            id,
		"title":         title,
		"workspace":     "",
		"cwd":           "",
		"adapter_id":    adapterID,
		"status":        status,
		"status_label":  statusLabel,
		"selected":      selected,
		"bg":            bg,
		"running":       false,
		"waiting":       false,
		"updated_label": updatedLabel,
	}
}

func sampleViewSession(id, title, adapterID, status, statusLabel string, selected bool, updatedLabel string) map[string]any {
	row := sampleSession(id, title, adapterID, status, statusLabel, selected, updatedLabel)
	row["kind"] = "session"
	row["is_session"] = true
	row["is_workspace"] = false
	row["options_open"] = false
	row["rename_open"] = false
	row["show_session_row"] = true
	row["indent"] = 0
	row["color"] = "#c2c2c2"
	if selected {
		row["color"] = "#f5f5f5"
	}
	return row
}

func shellPage() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeSplit,
		ID:   "shell-root",
		Props: map[string]any{
			"fill": true, "gap": 0, "bg": shellMainBg, "align": "stretch",
			"secondMin": 320, "percentFloor": shellSidebarDefaultFloor,
		},
		Bind: map[string]string{
			"bg":       "signal:theme.bg",
			"size":     "signal:shell.sidebar_width",
			"firstMin": "signal:shell.sidebar_min_width",
			"reset":    "signal:shell.sidebar_default",
			"percent":  "signal:shell.sidebar_expanded",
		},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "shell-sidebar-column",
				Props: map[string]any{"flex": 1, "minWidth": 0, "bg": shellSidebarBg, "padding": []int{10, 12}, "gap": 8},
				Bind: map[string]string{
					"bg": "signal:theme.sidebar_bg",
				},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "shell-sidebar-slot",
						Props: map[string]any{"name": "sidebar", "flex": 1, "gap": 8},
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
											iconButton("shell-sidebar-collapse-button", "panel-left", "Collapse sidebar", "shell.toggle_sidebar", nil),
										},
									},
									{
										Type: uidesc.TypeShow,
										ID:   "shell-sidebar-collapsed-top-show",
										Bind: map[string]string{"when": "signal:shell.sidebar_collapsed"},
										Children: []uidesc.DescNode{
											iconButton("shell-sidebar-expand-button", "panel-left", "Expand sidebar", "shell.toggle_sidebar", nil),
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
											newSessionButton(),
										},
									},
									{
										Type:  uidesc.TypeSlot,
										ID:    "shell-nav-slot",
										Props: map[string]any{"name": "sidebar.nav", "gap": 2},
										Children: []uidesc.DescNode{
											navButton("shell-nav-plugins", "plugins", "Plugins"),
										},
									},
									{
										Type:  uidesc.TypeSlot,
										ID:    "shell-workspace-slot",
										Props: map[string]any{"name": "sidebar.workspace", "flex": 1, "gap": 4},
										Children: []uidesc.DescNode{
											workspaceHeaderRow(),
											searchRow(),
											orderMenu(),
											{
												Type:  uidesc.TypeSlot,
												ID:    "shell-sessions-slot",
												Props: map[string]any{"name": "sidebar.sessions", "gap": 2, "flex": 1},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "shell-session-list",
														Props: map[string]any{"gap": 2, "flex": 1},
														Children: []uidesc.DescNode{
															{
																Type: uidesc.TypeFor,
																ID:   "shell-session-items",
																Bind: map[string]string{"items": "signal:sessions.view"},
																Children: []uidesc.DescNode{
																	sidebarViewRow(),
																},
															},
															{
																Type: uidesc.TypeShow,
																ID:   "shell-session-empty-show",
																Bind: map[string]string{"when": "signal:sessions.view_empty"},
																Children: []uidesc.DescNode{
																	{
																		Type:  uidesc.TypeText,
																		ID:    "shell-session-empty",
																		Props: map[string]any{"text": "No sessions yet", "color": shellTextMuted, "fontSize": 12, "padding": []int{6, 6}},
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
									{Type: uidesc.TypeBox, ID: "shell-footer-divider", Props: map[string]any{"height": 1, "bg": shellBorder}},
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
											iconNode("shell-profile-more-icon", "more", 14, shellTextMuted, ""),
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
									iconNode("shell-header-panel-icon", "panel-left", 15, shellTextMuted, "signal:theme.muted"),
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
			iconNode("shell-brand-mark", "spark", 17, shellAccent, "signal:theme.accent"),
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

func iconNode(id, name string, size float32, color, bindColor string) uidesc.DescNode {
	props := map[string]any{"name": name, "fontSize": size, "color": color}
	node := uidesc.DescNode{Type: uidesc.TypeIcon, ID: id, Props: props}
	if bindColor != "" {
		node.Bind = map[string]string{"color": bindColor}
	}
	return node
}

func iconButton(id, iconName, label, command string, args []any) uidesc.DescNode {
	node := uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": "", "label": label, "color": shellTextMuted, "plain": true, "hoverBg": shellHoverBg,
			"padding": []int{4, 6}, "radius": 6, "fontSize": 13, "gap": 0, "align": "center", "justify": "center",
		},
		Bind: map[string]string{"color": "signal:theme.muted"},
	}
	if command != "" {
		node.On = map[string]uidesc.CommandRef{
			"click": {Command: command, Args: args},
		}
	}
	node.Children = []uidesc.DescNode{iconNode(id+"-icon", iconName, 14, shellTextMuted, "signal:theme.muted")}
	return node
}

func newSessionButton() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   "shell-new-session-button",
		Props: map[string]any{
			"text": "", "label": "New Session", "bg": shellPanelBg, "color": shellText,
			"padding": []int{9, 10}, "radius": 10, "fontSize": 13,
			"gap": 8, "align": "center", "justify": "center",
		},
		Bind: map[string]string{"bg": "signal:theme.panel_bg", "color": "signal:theme.text"},
		On: map[string]uidesc.CommandRef{
			"click": {Command: "session.new"},
		},
		Children: []uidesc.DescNode{
			iconNode("shell-new-session-icon", "plus", 14, shellText, "signal:theme.text"),
			{
				Type:  uidesc.TypeText,
				ID:    "shell-new-session-label",
				Props: map[string]any{"text": "New Session", "color": shellText, "fontSize": 13},
				Bind:  map[string]string{"color": "signal:theme.text"},
			},
		},
	}
}

func navButton(id, iconName, label string) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": "", "label": label, "color": shellText, "plain": true, "hoverBg": shellHoverBg,
			"padding": []int{7, 8}, "radius": 8, "fontSize": 13,
			"gap": 9, "align": "center", "justify": "start",
		},
		Bind: map[string]string{"color": "signal:theme.text"},
		Children: []uidesc.DescNode{
			iconNode(id+"-icon", iconName, 15, shellTextMuted, "signal:theme.muted"),
			{
				Type:  uidesc.TypeText,
				ID:    id + "-label",
				Props: map[string]any{"text": label, "color": shellText, "fontSize": 13},
				Bind:  map[string]string{"color": "signal:theme.text"},
			},
		},
	}
}

func anchoredIconButton(id, iconName, label, command string, args []any, anchorKey string) uidesc.DescNode {
	node := iconButton(id, iconName, label, command, args)
	if anchorKey != "" {
		node.Props["anchorKey"] = anchorKey
	}
	return node
}

func workspaceHeaderRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-workspace-header",
		Props: map[string]any{"gap": 2, "align": "center", "padding": []int{3, 2}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "shell-workspace-title",
				Props: map[string]any{"text": "Workspace", "color": shellTextMuted, "fontSize": 11, "flex": 1},
				Bind:  map[string]string{"color": "signal:theme.muted"},
			},
			anchoredIconButton("shell-workspace-search-button", "search", "Search sessions", "shell.search.toggle", nil, "workspace-search"),
			anchoredIconButton("shell-workspace-order-button", "sort", "Order workspaces and sessions", "shell.order.toggle", nil, "workspace-order"),
			iconButton("shell-workspace-add-button", "folder-plus", "Add workspace", "workspace.add", nil),
		},
	}
}

func searchRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "shell-search-show",
		Bind: map[string]string{"when": "signal:shell.search_open"},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeColumn,
				ID:   "shell-search-popup",
				Props: map[string]any{
					"overlay": true, "anchorKey": "workspace-search",
					"attachAt": "bottom", "attachSelf": "top", "margin": []int{4, 0, 0, 0},
					"label": "Session search popup",
					"bg":    shellPanelBg, "padding": 6, "gap": 4, "radius": 8,
					"border": 1, "borderColor": shellBorder, "width": shellContentWidth,
				},
				Bind: map[string]string{
					"bg":          "signal:theme.panel_bg",
					"borderColor": "signal:theme.border",
				},
				On: map[string]uidesc.CommandRef{
					"dismiss": {Command: "shell.search.close"},
				},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeTextInput,
						ID:   "shell-session-search",
						Props: map[string]any{
							"placeholder": "Search sessions...", "label": "Session search input",
							"autoFocus": true,
							"bg":        shellMainBg, "color": shellText, "fontSize": 12,
							"padding": []int{6, 8}, "radius": 6,
						},
						Bind: map[string]string{
							"value": "signal:shell.search_query",
							"bg":    "signal:theme.bg",
							"color": "signal:theme.text",
						},
						On: map[string]uidesc.CommandRef{
							"submit": {Command: "shell.search.submit"},
						},
					},
				},
			},
		},
	}
}

func orderMenu() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "shell-order-menu-show",
		Bind: map[string]string{"when": "signal:shell.order_menu_open"},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeColumn,
				ID:   "shell-order-menu",
				Props: map[string]any{
					"overlay": true, "anchorKey": "workspace-order",
					"attachAt": "bottom-end", "attachSelf": "top-end", "margin": []int{4, 0, 0, 0},
					"label": "Workspace order menu",
					"bg":    shellPanelBg, "padding": 4, "gap": 2, "radius": 8,
					"border": 1, "borderColor": shellBorder, "width": 180,
				},
				Bind: map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
				On: map[string]uidesc.CommandRef{
					"dismiss": {Command: "shell.order.close"},
				},
				Children: []uidesc.DescNode{
					orderOptionRow("workspace", "By workspace", "signal:shell.order_workspace_selected"),
					orderOptionRow("tree", "Folder tree", "signal:shell.order_tree_selected"),
					orderOptionRow("recent", "Recent sessions", "signal:shell.order_recent_selected"),
				},
			},
		},
	}
}

func orderOptionRow(mode, label, selectedSignal string) uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-order-option-" + mode,
		Props: map[string]any{"gap": 4, "align": "center"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeBox,
				ID:    "shell-order-option-" + mode + "-check",
				Props: map[string]any{"width": 14, "height": 14},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeShow,
						ID:   "shell-order-option-" + mode + "-selected",
						Bind: map[string]string{"when": selectedSignal},
						Children: []uidesc.DescNode{
							iconNode("shell-order-option-"+mode+"-check-icon", "check", 12, shellAccent, "signal:theme.accent"),
						},
					},
				},
			},
			{
				Type: uidesc.TypeButton,
				ID:   "shell-order-option-" + mode + "-button",
				Props: map[string]any{
					"text": label, "label": label, "color": shellText, "plain": true, "hoverBg": shellHoverBg,
					"padding": []int{4, 6}, "radius": 5, "fontSize": 12, "flex": 1, "align": "start",
				},
				Bind: map[string]string{"color": "signal:theme.text"},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "shell.order.set", Args: []any{mode}},
				},
			},
		},
	}
}

func sidebarViewRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "shell-view-row",
		Props: map[string]any{"gap": 1},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeShow,
				ID:   "shell-view-workspace-show",
				Bind: map[string]string{"when": "item:is_workspace"},
				Children: []uidesc.DescNode{
					workspaceItemContent(),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-view-session-show",
				Bind: map[string]string{"when": "item:is_session"},
				Children: []uidesc.DescNode{
					sessionItemContent(),
				},
			},
		},
	}
}

func sessionItemContent() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "shell-session-item-content",
		Props: map[string]any{"gap": 2},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeShow,
				ID:   "shell-session-normal-show",
				Bind: map[string]string{"when": "item:show_session_row"},
				Children: []uidesc.DescNode{
					sessionViewRow(),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-session-rename-show",
				Bind: map[string]string{"when": "item:rename_open"},
				Children: []uidesc.DescNode{
					sessionRenameRow(),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-session-options-menu-show",
				Bind: map[string]string{"when": "item:options_open"},
				Children: []uidesc.DescNode{
					sessionOptionsMenu(),
				},
			},
		},
	}
}

func sessionRenameRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-session-rename-row",
		Props: map[string]any{"gap": 6, "align": "center"},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeBox, ID: "shell-session-rename-indent", Props: map[string]any{"width": 0}, Bind: map[string]string{"width": "item:indent"}},
			{
				Type: uidesc.TypeTextInput,
				ID:   "shell-session-rename-input",
				Props: map[string]any{
					"placeholder": "Session name", "label": "Rename session input",
					"bg": shellPanelBg, "color": shellText, "fontSize": 12,
					"padding": []int{5, 8}, "radius": 6, "flex": 1,
				},
				Bind: map[string]string{
					"value": "signal:shell.session_rename_value",
					"bg":    "signal:theme.panel_bg",
					"color": "signal:theme.text",
				},
				On: map[string]uidesc.CommandRef{
					"submit": {Command: "shell.session.rename.submit", Args: []any{"item:id"}},
				},
			},
		},
	}
}

func sessionOptionsMenu() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeColumn,
		ID:   "shell-session-options-menu",
		Props: map[string]any{
			"overlay": true, "anchorKey": "options",
			"attachAt": "bottom-end", "attachSelf": "top-end", "margin": []int{4, 0, 0, 0},
			"bg": shellPanelBg, "padding": 4, "gap": 2, "radius": 8, "border": 1, "borderColor": shellBorder, "width": 180,
		},
		Bind: map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
		On: map[string]uidesc.CommandRef{
			"dismiss": {Command: "shell.session.options.close"},
		},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeSlot,
				ID:    "shell-session-menu-slot",
				Props: map[string]any{"name": "sidebar.session.menu", "gap": 2},
				Children: []uidesc.DescNode{
					sessionOptionButton("shell-session-option-rename", "edit", "Rename session", "shell.session.rename.start", []any{"item:id", "item:title"}),
					sessionOptionButton("shell-session-option-copy", "copy", "Copy session ID", "shell.session.copy_id", []any{"item:id"}),
					sessionOptionButton("shell-session-option-compact", "sort", "Compact context", "session.compact", []any{"item:id"}),
					sessionOptionButton("shell-session-option-clone", "copy", "Clone session", "session.clone", []any{"item:id"}),
					sessionOptionButton("shell-session-option-archive", "archive", "Archive session", "shell.session.archive", []any{"item:id"}),
				},
			},
		},
	}
}

func sessionOptionButton(id, iconName, label, command string, args []any) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": "", "label": label, "color": shellText, "plain": true, "hoverBg": shellHoverBg,
			"padding": []int{5, 7}, "radius": 5, "fontSize": 12, "gap": 8, "align": "center", "justify": "start",
		},
		Bind: map[string]string{"color": "signal:theme.text"},
		On: map[string]uidesc.CommandRef{
			"click": {Command: command, Args: args},
		},
		Children: []uidesc.DescNode{
			iconNode(id+"-icon", iconName, 14, shellTextMuted, "signal:theme.muted"),
			{
				Type:  uidesc.TypeText,
				ID:    id + "-label",
				Props: map[string]any{"text": label, "color": shellText, "fontSize": 12},
				Bind:  map[string]string{"color": "signal:theme.text"},
			},
		},
	}
}

func workspaceItemContent() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "shell-workspace-item-content",
		Props: map[string]any{"gap": 1},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeShow,
				ID:   "shell-workspace-normal-show",
				Bind: map[string]string{"when": "item:show_workspace_row"},
				Children: []uidesc.DescNode{
					workspaceViewRow(),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-workspace-rename-show",
				Bind: map[string]string{"when": "item:rename_open"},
				Children: []uidesc.DescNode{
					workspaceRenameRow(),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-workspace-options-menu-show",
				Bind: map[string]string{"when": "item:options_open"},
				Children: []uidesc.DescNode{
					workspaceOptionsMenu(),
				},
			},
		},
	}
}

func workspaceRenameRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-workspace-rename-row",
		Props: map[string]any{"gap": 6, "align": "center"},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeBox, ID: "shell-workspace-rename-indent", Props: map[string]any{"width": 0}, Bind: map[string]string{"width": "item:indent"}},
			{
				Type: uidesc.TypeTextInput,
				ID:   "shell-workspace-rename-input",
				Props: map[string]any{
					"placeholder": "Workspace name", "label": "Rename workspace input",
					"bg": shellPanelBg, "color": shellText, "fontSize": 12,
					"padding": []int{5, 8}, "radius": 6, "flex": 1,
				},
				Bind: map[string]string{
					"value": "signal:shell.workspace_rename_value",
					"bg":    "signal:theme.panel_bg",
					"color": "signal:theme.text",
				},
				On: map[string]uidesc.CommandRef{
					"submit": {Command: "shell.workspace.rename.submit", Args: []any{"item:path"}},
				},
			},
		},
	}
}

func workspaceOptionsMenu() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeColumn,
		ID:   "shell-workspace-options-menu",
		Props: map[string]any{
			"overlay": true, "anchorKey": "workspace-options",
			"attachAt": "bottom-end", "attachSelf": "top-end", "margin": []int{4, 0, 0, 0},
			"bg": shellPanelBg, "padding": 4, "gap": 2, "radius": 8, "border": 1, "borderColor": shellBorder, "width": 180,
		},
		Bind: map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
		On: map[string]uidesc.CommandRef{
			"dismiss": {Command: "shell.workspace.options.close"},
		},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeSlot,
				ID:    "shell-workspace-menu-slot",
				Props: map[string]any{"name": "sidebar.workspace.menu", "gap": 2},
				Children: []uidesc.DescNode{
					sessionOptionButton("shell-workspace-option-rename", "edit", "Rename workspace", "shell.workspace.rename.start", []any{"item:path", "item:title"}),
					sessionOptionButton("shell-workspace-option-open", "folder", "Open in file manager", "shell.workspace.open_folder", []any{"item:path"}),
					sessionOptionButton("shell-workspace-option-delete", "trash", "Delete workspace", "shell.workspace.delete", []any{"item:path"}),
				},
			},
		},
	}
}

func workspaceViewRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   "shell-workspace-row-button",
		Props: map[string]any{
			"text": "", "label": "", "color": shellText, "plain": true, "hoverable": true, "hoverBg": shellHoverBg,
			"padding": []int{5, 6}, "radius": 6, "fontSize": 12,
			"gap": 6, "align": "center", "justify": "start",
		},
		Bind: map[string]string{"bg": "item:bg", "color": "item:color"},
		On: map[string]uidesc.CommandRef{
			"click": {Command: "workspace.toggle", Args: []any{"item:path"}},
		},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeBox, ID: "shell-workspace-row-indent", Props: map[string]any{"width": 0, "shrink": 0}, Bind: map[string]string{"width": "item:indent"}},
			{Type: uidesc.TypeIcon, ID: "shell-workspace-chevron", Props: map[string]any{"name": "chevron-down", "fontSize": float32(12), "color": shellTextMuted, "shrink": 0}, Bind: map[string]string{"name": "item:chevron_icon", "color": "item:icon_color"}},
			{Type: uidesc.TypeIcon, ID: "shell-workspace-row-icon", Props: map[string]any{"name": "folder", "fontSize": float32(14), "color": shellTextMuted, "shrink": 0}, Bind: map[string]string{"color": "item:icon_color"}},
			{
				Type:  uidesc.TypeText,
				ID:    "shell-workspace-row-title",
				Props: map[string]any{"text": "", "color": "#c2c2c2", "fontSize": 12, "flex": 1, "minWidth": 0, "singleLine": true},
				Bind:  map[string]string{"text": "item:title", "color": "item:color"},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-workspace-options-button-show",
				Bind: map[string]string{"when": "or:hover|item:options_open"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeButton,
						ID:   "shell-workspace-options-button",
						Props: map[string]any{
							"text": "", "label": "Workspace options", "color": shellTextMuted, "plain": true, "hoverBg": shellSelectedBg,
							"anchorKey": "workspace-options", "shrink": 0,
							"padding": []int{2, 4}, "radius": 4, "fontSize": 12, "gap": 0, "align": "center", "justify": "center",
						},
						Bind: map[string]string{"color": "signal:theme.muted"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "shell.workspace.options.toggle", Args: []any{"item:path"}},
						},
						Children: []uidesc.DescNode{
							iconNode("shell-workspace-options-button-icon", "more", 14, shellTextMuted, "signal:theme.muted"),
						},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-workspace-add-session-show",
				Bind: map[string]string{"when": "or:hover|item:options_open"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeButton,
						ID:   "shell-workspace-add-session-button",
						Props: map[string]any{
							"text": "", "label": "New session in workspace", "color": shellTextMuted, "plain": true, "hoverBg": shellSelectedBg,
							"shrink":  0,
							"padding": []int{2, 4}, "radius": 4, "fontSize": 12, "gap": 0, "align": "center", "justify": "center",
						},
						Bind: map[string]string{"color": "signal:theme.muted"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "workspace.new_session", Args: []any{"item:path"}},
						},
						Children: []uidesc.DescNode{
							iconNode("shell-workspace-add-session-icon", "plus", 14, shellTextMuted, "signal:theme.muted"),
						},
					},
				},
			},
		},
	}
}

func sessionViewRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   "shell-session-button",
		Props: map[string]any{
			"text": "", "label": "", "color": shellText, "plain": true, "hoverable": true, "hoverBg": shellHoverBg,
			"padding": []int{5, 8}, "radius": 6, "height": 28, "fontSize": 12,
			"gap": 6, "align": "center", "justify": "start",
		},
		Bind: map[string]string{"bg": "item:bg", "color": "item:color"},
		On: map[string]uidesc.CommandRef{
			"click": {Command: "session.switch", Args: []any{"item:id"}},
		},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeBox, ID: "shell-session-indent", Props: map[string]any{"width": 0, "shrink": 0}, Bind: map[string]string{"width": "item:indent"}},
			{
				Type:  uidesc.TypeText,
				ID:    "shell-session-title",
				Props: map[string]any{"text": "", "color": "#c2c2c2", "fontSize": 12, "flex": 1, "minWidth": 0, "singleLine": true, "scrollOnHover": true},
				Bind:  map[string]string{"text": "item:title", "color": "item:color"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "shell-session-time",
				Props: map[string]any{"text": "", "color": shellTextMuted, "fontSize": 10, "shrink": 0, "singleLine": true},
				Bind:  map[string]string{"text": "item:updated_label"},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "shell-session-options-button-show",
				Bind: map[string]string{"when": "or:hover|item:options_open"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeButton,
						ID:   "shell-session-options-button",
						Props: map[string]any{
							"text": "", "label": "Session options", "color": shellTextMuted, "plain": true, "hoverBg": shellSelectedBg,
							"anchorKey": "options", "shrink": 0,
							"padding": []int{2, 4}, "radius": 4, "fontSize": 12, "gap": 0, "align": "center", "justify": "center",
						},
						Bind: map[string]string{"color": "signal:theme.muted"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "shell.session.options.toggle", Args: []any{"item:id"}},
						},
						Children: []uidesc.DescNode{
							iconNode("shell-session-options-button-icon", "more", 14, shellTextMuted, "signal:theme.muted"),
						},
					},
				},
			},
		},
	}
}

func shellSignalWidth(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float32:
		return float64(n)
	case float64:
		return n
	}
	return 0
}
