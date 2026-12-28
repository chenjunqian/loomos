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
)

// Init registers the shell page and its default navigation command.
//
// Every visible shell region is a named Slot with sensible defaults, so
// third-party plugins can replace, append to or wrap any part of the frame
// without modifying the host or this core plugin.
func Init(api pluginapi.HostAPI) error {
	api.Command("shell.home", func(ctx context.Context, args []any) (any, error) {
		api.Navigate("shell")
		return nil, nil
	})

	api.Page("shell", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return shellPage(), nil
	})
	return nil
}

func shellPage() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-root",
		Props: map[string]any{"fill": true, "gap": 0, "bg": shellMainBg, "align": "stretch"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "shell-sidebar-column",
				Props: map[string]any{"width": 240, "bg": shellSidebarBg, "padding": []int{12, 12}, "gap": 8},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "shell-sidebar-slot",
						Props: map[string]any{"name": "sidebar", "flex": 1, "gap": 10},
						Children: []uidesc.DescNode{
							{
								Type:     uidesc.TypeSlot,
								ID:       "shell-brand-slot",
								Props:    map[string]any{"name": "sidebar.brand", "gap": 0},
								Children: []uidesc.DescNode{brandRow()},
							},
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
											workspaceFolderRow("shell-workspace-default", "Default workspace"),
											sessionRow("shell-session-meet", "Meet loomos Harness", true),
											sessionRow("shell-session-slides", "Q3 summary slides", false),
											sessionRow("shell-session-review", "Review prep", false),
											sessionRow("shell-session-sales", "Sales report", false),
											workspaceFolderRow("shell-workspace-data", "Data analysis"),
											workspaceFolderRow("shell-workspace-plugins", "loomos plugin dev"),
										},
									},
								},
							},
						},
					},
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
									},
									{
										Type:  uidesc.TypeText,
										ID:    "shell-profile-name",
										Props: map[string]any{"text": "loomos", "color": shellText, "fontSize": 13, "flex": 1},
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
			{
				Type:  uidesc.TypeColumn,
				ID:    "shell-main-column",
				Props: map[string]any{"flex": 1, "gap": 0, "bg": shellMainBg},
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
			{Type: uidesc.TypeText, ID: "shell-brand-mark", Props: map[string]any{"text": "◆", "color": shellAccent, "fontSize": 16}},
			{Type: uidesc.TypeText, ID: "shell-brand-name", Props: map[string]any{"text": "loomos", "color": shellText, "fontSize": 18, "bold": true}},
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
	}
}

func workspaceHeaderRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "shell-workspace-header",
		Props: map[string]any{"gap": 6, "align": "center", "padding": []int{2, 2}},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeText, ID: "shell-workspace-title", Props: map[string]any{"text": "Workspace", "color": shellTextMuted, "fontSize": 11, "flex": 1}},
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

func sessionRow(id, label string, selected bool) uidesc.DescNode {
	props := map[string]any{"padding": []int{8, 8}, "gap": 8, "align": "center"}
	color := "#c2c2c2"
	if selected {
		props["bg"] = shellSelectedBg
		props["radius"] = 8
		color = "#f5f5f5"
	}
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    id,
		Props: props,
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeText, ID: id + "-label", Props: map[string]any{"text": label, "color": color, "fontSize": 13}},
		},
	}
}
