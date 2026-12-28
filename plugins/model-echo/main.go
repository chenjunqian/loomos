package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"loomos/internal/pluginapi"
)

// Init registers the echo model command and a simple in-process AgentAdapter.
// The model.complete command stays available for backward compatibility.
func Init(api pluginapi.HostAPI) error {
	api.Command("model.complete", func(ctx context.Context, args []any) (any, error) {
		prompt := ""
		if len(args) > 0 {
			prompt, _ = args[0].(string)
		}
		return echoReply(prompt), nil
	})
	adapter := &echoAdapter{sinks: map[string]pluginapi.AgentStreamSink{}}
	api.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          "loomos/model-echo",
		DisplayName: "Echo Model",
		Description: "Deterministic in-process echo adapter for development and tests.",
		Capabilities: pluginapi.AgentCapabilities{
			Streaming: true,
			Resume:    true,
			Cancel:    true,
			Options:   true,
		},
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: "echo", Choices: []string{"echo"}, Category: "model"},
		},
	}, adapter)
	return nil
}

func echoReply(prompt string) string {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		prompt = "world"
	}
	return fmt.Sprintf("Hello, %s! I am a plugin AI agent using the echo model.", prompt)
}

type echoAdapter struct {
	mu    sync.Mutex
	sinks map[string]pluginapi.AgentStreamSink
}

func (a *echoAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true, Version: "echo-1"}, nil
}

func (a *echoAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	a.mu.Lock()
	a.sinks[req.SessionID] = req.Sink
	a.mu.Unlock()
	ref := req.BackendRef
	if ref == nil {
		ref = map[string]any{}
	}
	ref["echo_session"] = req.SessionID
	return pluginapi.AgentOpenResult{
		BackendRef: ref,
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: "echo", Choices: []string{"echo"}, Category: "model"},
		},
		Title: "Echo session",
	}, nil
}

func (a *echoAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	a.mu.Lock()
	sink := a.sinks[req.SessionID]
	a.mu.Unlock()
	reply := echoReply(req.Text)
	blockID := req.TurnID + ":text"
	if sink != nil {
		sink.EmitTextDelta(req.SessionID, req.TurnID, blockID, "assistant", reply)
		sink.Emit([]pluginapi.AgentEvent{{
			Type:      "turn_done",
			SessionID: req.SessionID,
			TurnID:    req.TurnID,
			Payload: map[string]any{
				"reason": "stop",
			},
		}})
	}
	return nil
}

func (a *echoAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error { return nil }

func (a *echoAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	return nil
}

func (a *echoAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	return nil
}

func (a *echoAdapter) CloseSession(ctx context.Context, sessionID string) error {
	a.mu.Lock()
	delete(a.sinks, sessionID)
	a.mu.Unlock()
	return nil
}
