package main

import (
	"context"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

// Init registers the shell page and its default navigation command.
func Init(api pluginapi.HostAPI) error {
	api.Command("shell.home", func(ctx context.Context, args []any) (any, error) {
		api.Navigate("shell")
		return nil, nil
	})

	api.Page("shell", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return uidesc.DescNode{
			Type:  uidesc.TypeColumn,
			ID:    "shell-root",
			Props: map[string]any{"fill": true},
			Children: []uidesc.DescNode{
				{
					Type:  uidesc.TypeColumn,
					ID:    "shell-header",
					Props: map[string]any{"padding": 12, "gap": 4, "bg": "#eef2ff"},
					Children: []uidesc.DescNode{
						{
							Type:  uidesc.TypeSlot,
							ID:    "shell-header-slot",
							Props: map[string]any{"name": "header"},
							Children: []uidesc.DescNode{
								{
									Type:  uidesc.TypeText,
									ID:    "shell-title",
									Props: map[string]any{"text": "loomos", "fontSize": 20, "bold": true},
								},
							},
						},
					},
				},
				{
					Type:  uidesc.TypeRow,
					ID:    "shell-body",
					Props: map[string]any{"flex": 1, "gap": 1},
					Children: []uidesc.DescNode{
						{
							Type:  uidesc.TypeColumn,
							ID:    "shell-sidebar",
							Props: map[string]any{"width": 200, "padding": 12, "gap": 8, "bg": "#f8fafc"},
							Children: []uidesc.DescNode{
								{
									Type:  uidesc.TypeText,
									ID:    "shell-nav-title",
									Props: map[string]any{"text": "Navigation", "bold": true},
								},
								{
									Type:  uidesc.TypeSlot,
									ID:    "shell-sidebar-slot",
									Props: map[string]any{"name": "sidebar"},
									Children: []uidesc.DescNode{
										{
											Type:  uidesc.TypeButton,
											ID:    "shell-home-button",
											Props: map[string]any{"text": "Home"},
											On: map[string]uidesc.CommandRef{
												"click": {Command: "shell.home"},
											},
										},
									},
								},
							},
						},
						{
							Type:  uidesc.TypeColumn,
							ID:    "shell-content",
							Props: map[string]any{"flex": 1, "padding": 16, "gap": 12},
							Children: []uidesc.DescNode{
								{
									Type:  uidesc.TypeSlot,
									ID:    "shell-content-slot",
									Props: map[string]any{"name": "content"},
									Children: []uidesc.DescNode{
										{
											Type:  uidesc.TypeText,
											ID:    "shell-default-content",
											Props: map[string]any{"text": "Welcome to loomos"},
										},
									},
								},
							},
						},
					},
				},
			},
		}, nil
	})
	return nil
}
