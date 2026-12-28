package main

import (
	"context"
	"fmt"
	"strings"

	"loomos/internal/pluginapi"
)

// Init registers the echo model command. A real model adapter can replace
// this plugin later without changing the agent UI plugin.
func Init(api pluginapi.HostAPI) error {
	api.Command("model.complete", func(ctx context.Context, args []any) (any, error) {
		prompt := ""
		if len(args) > 0 {
			prompt, _ = args[0].(string)
		}
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			prompt = "world"
		}
		return fmt.Sprintf("Hello, %s! I am a plugin AI agent using the echo model.", prompt), nil
	})
	return nil
}
