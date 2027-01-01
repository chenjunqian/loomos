// Package plugins embeds the core plugins shipped with loomos.
package plugins

import "embed"

// Core contains the built-in core plugin source directories. Each immediate
// subdirectory has a plugin.json and an entry source file (usually main.go).
//
//go:embed shell agent explorer model-echo adapter-acp adapter-pi settings
var Core embed.FS
