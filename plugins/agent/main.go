package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

const (
	agentMainBg      = "#1e1e1e"
	agentPanelBg     = "#2a2a2a"
	agentBubbleBg    = "#2f2f2f"
	agentText        = "#e5e5e5"
	agentTextMuted   = "#8a8a8a"
	agentBorder      = "#3a3a3a"
	agentAccent      = "#4d6bfe"
	agentHoverBg     = "#3a3a3a"
	agentAccentHover = "#5b78ff"
	agentDangerHover = "#4a2a2a"

	defaultDraftPlaceholder = "Message or create a task, / commands, @ files or conversations"
	commandDraftPlaceholder = "Add instructions..."

	// agentExplorerShare is the explorer panel's default share of the whole
	// window width, matching the shell sidebar's 20% default share. On small
	// windows the default is floored at 240 DIPs, the explorer's old width.
	agentExplorerShare = 20
	agentExplorerFloor = 240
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
	_, _, _ = api.Signal("agent.active.title", "New session")
	menuOpen, _, menuErr := api.Signal("agent.backend_menu_open", false)
	if menuErr != nil {
		return menuErr
	}
	modelMenuOpen, _, _ := api.Signal("agent.model_menu_open", false)
	modelSubmenu, _, _ := api.Signal("agent.model_submenu", "")
	modelSearch, _, _ := api.Signal("agent.model_search", "")
	slashDismissedDraft, _, _ := api.Signal("agent.slash_dismissed_draft", "")
	selectedCommand, _, _ := api.Signal("agent.selected_command", "")
	selectedCommandLabel, _, _ := api.Signal("agent.selected_command_label", "")
	draftPlaceholder, _, _ := api.Signal("agent.draft_placeholder", defaultDraftPlaceholder)
	interactionText, _, _ := api.Signal("agent.interaction_text", "")
	attachments, _, _ := api.Signal("agent.attachments", []any{})
	commandMenuOpen, _, _ := api.Signal("agent.command_menu_open", false)
	commandMenuKind, _, _ := api.Signal("agent.command_menu_kind", "")
	commandMenuTitle, _, _ := api.Signal("agent.command_menu_title", "")
	commandMenuQuery, _, _ := api.Signal("agent.command_menu_query", "")
	commandMenuItems, _, _ := api.Signal("agent.command_menu_items", []any{})

	clearSelectedCommand := func() {
		selectedCommand.Set("")
		selectedCommandLabel.Set("")
		draftPlaceholder.Set(defaultDraftPlaceholder)
	}

	clearTranscript := func(ctx context.Context) error {
		if ctx == nil {
			ctx = context.Background()
		}
		if _, err := api.ExecCommand(ctx, "session.clear", nil); err != nil && !strings.Contains(err.Error(), "not registered") {
			status.Set("Clear failed: " + err.Error())
			return err
		}
		messages.Set([]any{})
		if timeline != nil {
			timeline.Set([]any{})
		}
		draft.Set("")
		slashDismissedDraft.Set("")
		clearSelectedCommand()
		attachments.Set([]any{})
		empty.Set(true)
		status.Set("Plugin agent ready")
		return nil
	}

	forkPending := false

	closeCommandMenu := func() {
		forkPending = false
		commandMenuOpen.Set(false)
		commandMenuKind.Set("")
		commandMenuTitle.Set("")
		commandMenuQuery.Set("")
		commandMenuItems.Set([]any{})
	}

	openCommandMenu := func(kind, title string, items []any) {
		menuOpen.Set(false)
		modelMenuOpen.Set(false)
		modelSubmenu.Set("")
		modelSearch.Set("")
		commandMenuKind.Set(kind)
		commandMenuTitle.Set(title)
		commandMenuQuery.Set("")
		commandMenuItems.Set(items)
		commandMenuOpen.Set(true)
	}

	showNotice := func(ctx context.Context, title, detail string) {
		_, err := api.ExecCommand(ctx, "session.notice", []any{title, detail})
		if err != nil && strings.Contains(err.Error(), "not registered") {
			status.Set(title)
		}
	}

	lookupSlashAction := func(ctx context.Context, trigger string) string {
		raw, err := api.ExecCommand(ctx, "session.slash_commands", nil)
		if err != nil {
			return ""
		}
		list, _ := raw.([]any)
		for _, item := range list {
			m, _ := item.(map[string]any)
			if m == nil {
				continue
			}
			if t, _ := m["trigger"].(string); t == trigger {
				action, _ := m["action"].(string)
				return action
			}
		}
		return ""
	}

	currentOptions := func(ctx context.Context) []any {
		raw, err := api.ExecCommand(ctx, "session.options", nil)
		if err != nil {
			return nil
		}
		list, _ := raw.([]any)
		return list
	}

	optionValues := func(options []any, optionID string) ([]string, []string, string) {
		for _, raw := range options {
			m, _ := raw.(map[string]any)
			if m == nil {
				continue
			}
			if id, _ := m["id"].(string); id != optionID {
				continue
			}
			value, _ := m["value"].(string)
			rawChoices, _ := m["choices"].([]any)
			rawLabels, _ := m["choice_labels"].([]any)
			choices := make([]string, 0, len(rawChoices))
			for _, c := range rawChoices {
				item, _ := c.(string)
				choices = append(choices, item)
			}
			labels := make([]string, 0, len(rawLabels))
			for _, c := range rawLabels {
				item, _ := c.(string)
				labels = append(labels, item)
			}
			return choices, labels, value
		}
		return nil, nil, ""
	}

	openModelMenu := func(ctx context.Context, submenu, search string) (any, error) {
		if submenu == "" {
			submenu = "model"
		}
		if submenu != "thinking" {
			submenu = "model"
		}
		menuOpen.Set(false)
		commandMenuOpen.Set(false)
		modelSubmenu.Set(submenu)
		modelSearch.Set(search)
		modelMenuOpen.Set(true)
		_, _ = api.ExecCommand(ctx, "options.refresh", nil)
		return submenu, nil
	}

	applyOption := func(ctx context.Context, optID, value string) error {
		modelMenuOpen.Set(false)
		modelSubmenu.Set("")
		modelSearch.Set("")
		if _, err := api.ExecCommand(ctx, "session.set_option", []any{optID, value}); err != nil {
			return err
		}
		_, _ = api.ExecCommand(ctx, "options.refresh", nil)
		return nil
	}

	matchOptionChoice := func(choices []string, labels []string, query string) (string, string, bool) {
		q := strings.ToLower(strings.TrimSpace(query))
		if q == "" {
			return "", "", false
		}
		for i, choice := range choices {
			label := choice
			if i < len(labels) && labels[i] != "" {
				label = labels[i]
			}
			lowerChoice := strings.ToLower(choice)
			short := lowerChoice
			if idx := strings.LastIndex(lowerChoice, "/"); idx >= 0 && idx+1 < len(lowerChoice) {
				short = lowerChoice[idx+1:]
			}
			if q == lowerChoice || q == short || q == strings.ToLower(label) {
				return choice, label, true
			}
		}
		return "", "", false
	}

	handleSlashCommand := func(ctx context.Context, trigger, cmdArgs string) (bool, error) {
		trigger = strings.TrimSpace(trigger)
		cmdArgs = strings.TrimSpace(cmdArgs)
		action := lookupSlashAction(ctx, trigger)
		clearInput := func() {
			draft.Set("")
			slashDismissedDraft.Set("")
			clearSelectedCommand()
		}
		switch trigger {
		case "/clear":
			return true, clearTranscript(ctx)
		case "/new":
			clearInput()
			attachments.Set([]any{})
			_, err := api.ExecCommand(ctx, "session.new", nil)
			return true, err
		case "/compact":
			clearInput()
			var callArgs []any
			if cmdArgs != "" {
				callArgs = []any{map[string]any{"customInstructions": cmdArgs}}
			}
			_, err := api.ExecCommand(ctx, "session.compact", callArgs)
			return true, err
		}
		switch action {
		case "pi.model":
			clearInput()
			if cmdArgs == "" {
				_, err := openModelMenu(ctx, "model", "")
				return true, err
			}
			choices, labels, _ := optionValues(currentOptions(ctx), "model")
			value, label, ok := matchOptionChoice(choices, labels, cmdArgs)
			if ok {
				if err := applyOption(ctx, "model", value); err != nil {
					status.Set("Set model failed: " + err.Error())
					return true, nil
				}
				if label == "" {
					label = value
				}
				status.Set("Model: " + label)
				return true, nil
			}
			_, err := openModelMenu(ctx, "model", cmdArgs)
			return true, err
		case "pi.thinking":
			clearInput()
			if cmdArgs == "" {
				_, err := openModelMenu(ctx, "thinking", "")
				return true, err
			}
			choices, labels, _ := optionValues(currentOptions(ctx), "thinking")
			if len(choices) == 0 {
				_, err := openModelMenu(ctx, "thinking", "")
				return true, err
			}
			value, _, ok := matchOptionChoice(choices, labels, cmdArgs)
			if !ok {
				msg := fmt.Sprintf("Unknown thinking level %q. Available levels: %s.", cmdArgs, strings.Join(choices, ", "))
				status.Set(msg)
				showNotice(ctx, "Unknown thinking level", msg)
				return true, nil
			}
			if err := applyOption(ctx, "thinking", value); err != nil {
				status.Set("Set thinking level failed: " + err.Error())
				return true, nil
			}
			status.Set("Thinking level: " + value)
			return true, nil
		case "pi.name":
			clearInput()
			if cmdArgs == "" {
				raw, err := api.ExecCommand(ctx, "session.name", nil)
				name := strings.TrimSpace(fmt.Sprint(raw))
				if err != nil || name == "" || name == "<nil>" {
					showNotice(ctx, "Session name", "Usage: /name <name>")
				} else {
					showNotice(ctx, "Session name", "Session name: "+name)
				}
				return true, nil
			}
			raw, err := api.ExecCommand(ctx, "session.name", []any{cmdArgs})
			if err != nil {
				showNotice(ctx, "Rename failed", err.Error())
				return true, nil
			}
			showNotice(ctx, "Session name", "Session name set: "+strings.TrimSpace(fmt.Sprint(raw)))
			return true, nil
		case "pi.session":
			clearInput()
			raw, err := api.ExecCommand(ctx, "session.info", nil)
			if err != nil {
				showNotice(ctx, "Session info failed", err.Error())
				return true, nil
			}
			m, _ := raw.(map[string]any)
			showNotice(ctx, "Session Info", formatSessionInfo(m))
			return true, nil
		case "pi.copy":
			clearInput()
			if _, err := api.ExecCommand(ctx, "session.copy_last", nil); err != nil {
				showNotice(ctx, "Copy failed", err.Error())
				return true, nil
			}
			showNotice(ctx, "Copied", "Copied last agent message to clipboard")
			return true, nil
		case "pi.export":
			clearInput()
			outPath := parseCommandPathArg(cmdArgs)
			_, err := api.ExecCommand(ctx, "session.control", []any{"export", map[string]any{"outputPath": outPath}})
			if err != nil {
				showNotice(ctx, "Export failed", err.Error())
				return true, nil
			}
			return true, nil
		case "pi.fork":
			clearInput()
			if _, err := api.ExecCommand(ctx, "session.control", []any{"get_fork_messages"}); err != nil {
				showNotice(ctx, "Fork failed", err.Error())
				return true, nil
			}
			forkPending = true
			status.Set("Loading fork points...")
			return true, nil
		case "pi.clone":
			clearInput()
			if _, err := api.ExecCommand(ctx, "session.clone", nil); err != nil {
				showNotice(ctx, "Clone failed", err.Error())
				return true, nil
			}
			status.Set("Cloning session...")
			return true, nil
		case "pi.resume":
			clearInput()
			raw, err := api.ExecCommand(ctx, "session.list", nil)
			if err != nil {
				showNotice(ctx, "Resume failed", err.Error())
				return true, nil
			}
			items, _ := raw.([]any)
			if len(items) == 0 {
				showNotice(ctx, "Resume", "No sessions to resume")
				return true, nil
			}
			openCommandMenu("resume", "Resume session", items)
			return true, nil
		}
		return false, nil
	}

	currentAttachments := func() []any {
		raw, _ := attachments.Get().([]any)
		out := make([]any, 0, len(raw))
		out = append(out, raw...)
		return out
	}

	api.Command("agent.send", func(ctx context.Context, args []any) (any, error) {
		raw, _ := draft.Get().(string)
		text := strings.TrimSpace(raw)
		mode := ""
		hasExplicitText := false
		if len(args) > 0 {
			if s, ok := args[0].(string); ok && strings.TrimSpace(s) != "" {
				text = strings.TrimSpace(s)
				hasExplicitText = true
			}
			if m, ok := args[0].(map[string]any); ok {
				if s, ok := m["text"].(string); ok && strings.TrimSpace(s) != "" {
					text = strings.TrimSpace(s)
					hasExplicitText = true
				}
				if s, ok := m["mode"].(string); ok {
					mode = s
				}
			}
		}
		if len(args) > 1 {
			if s, ok := args[1].(string); ok && s != "" {
				mode = s
			}
		}
		if !hasExplicitText {
			selCmd, _ := selectedCommand.Get().(string)
			selCmd = strings.TrimSpace(selCmd)
			if selCmd != "" {
				if text != "" {
					text = selCmd + " " + text
				} else {
					text = selCmd
				}
			}
		}
		attachmentsList := currentAttachments()
		if text == "" && len(attachmentsList) == 0 {
			status.Set("Type a message first")
			return nil, nil
		}
		if trigger, cmdArgs, ok := splitSlashCommand(text); ok {
			handled, err := handleSlashCommand(ctx, trigger, cmdArgs)
			if handled {
				if err != nil {
					status.Set(err.Error())
					return nil, err
				}
				return nil, nil
			}
		}
		text, meta := composePromptWithAttachments(text, attachmentsList)
		draft.Set("")
		slashDismissedDraft.Set("")
		attachments.Set([]any{})
		if !hasExplicitText {
			clearSelectedCommand()
		}
		empty.Set(false)
		if mode == "steer" {
			status.Set("Steering...")
		} else {
			status.Set("Thinking...")
		}

		// Prefer the compiled Go agent runtime when present.
		payload := map[string]any{"text": text}
		if mode != "" {
			payload["mode"] = mode
		}
		if meta != nil {
			payload["meta"] = meta
		}
		_, rtErr := api.ExecCommand(ctx, "agentrt.send", []any{payload})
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
		return nil, clearTranscript(ctx)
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
		if !open {
			modelMenuOpen.Set(false)
			modelSubmenu.Set("")
			modelSearch.Set("")
			if raw, _ := draft.Get().(string); strings.HasPrefix(raw, "/") {
				slashDismissedDraft.Set(raw)
			}
		}
		menuOpen.Set(!open)
		return nil, nil
	})

	api.Command("agent.close_backend_menu", func(ctx context.Context, args []any) (any, error) {
		menuOpen.Set(false)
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

	api.Command("agent.steer", func(ctx context.Context, args []any) (any, error) {
		raw, _ := draft.Get().(string)
		text := strings.TrimSpace(raw)
		selCmd, _ := selectedCommand.Get().(string)
		selCmd = strings.TrimSpace(selCmd)
		if selCmd != "" {
			if text != "" {
				text = selCmd + " " + text
			} else {
				text = selCmd
			}
		}
		attachmentsList := currentAttachments()
		if text == "" && len(attachmentsList) == 0 {
			status.Set("Type a steer message first")
			return nil, nil
		}
		text, meta := composePromptWithAttachments(text, attachmentsList)
		draft.Set("")
		slashDismissedDraft.Set("")
		attachments.Set([]any{})
		clearSelectedCommand()
		status.Set("Steering...")
		payload := map[string]any{"text": text, "mode": "steer"}
		if meta != nil {
			payload["meta"] = meta
		}
		_, err := api.ExecCommand(ctx, "agentrt.send", []any{payload})
		return nil, err
	})

	api.Command("agent.attach", func(ctx context.Context, args []any) (any, error) {
		// Run the blocking native chooser off the plugin callback guard so
		// other plugin commands stay responsive while the dialog is open.
		go func() {
			paths, err := api.PickFiles(context.Background(), "Attach files", true)
			if err != nil {
				status.Set("Attach failed: " + err.Error())
				return
			}
			if len(paths) == 0 {
				return
			}
			existing, _ := attachments.Get().([]any)
			next := make([]any, 0, len(existing)+len(paths))
			seen := map[string]bool{}
			for _, raw := range existing {
				next = append(next, raw)
				if item, ok := raw.(map[string]any); ok {
					if id, _ := item["id"].(string); id != "" {
						seen[id] = true
					}
				}
			}
			added := 0
			for _, path := range paths {
				if path == "" || seen[path] {
					continue
				}
				seen[path] = true
				next = append(next, newAttachmentItem(path))
				added++
			}
			if added == 0 {
				return
			}
			attachments.Set(next)
			status.Set(fmt.Sprintf("Attached %d file(s)", added))
		}()
		return nil, nil
	})

	api.Command("agent.attachment.remove", func(ctx context.Context, args []any) (any, error) {
		id := ""
		if len(args) > 0 {
			id, _ = args[0].(string)
		}
		if id == "" {
			return nil, nil
		}
		existing, _ := attachments.Get().([]any)
		next := make([]any, 0, len(existing))
		for _, raw := range existing {
			item, _ := raw.(map[string]any)
			if item != nil && item["id"] == id {
				continue
			}
			next = append(next, raw)
		}
		attachments.Set(next)
		return nil, nil
	})

	api.Command("agent.model_menu_toggle", func(ctx context.Context, args []any) (any, error) {
		open, _ := modelMenuOpen.Get().(bool)
		if !open {
			menuOpen.Set(false)
			if raw, _ := draft.Get().(string); strings.HasPrefix(raw, "/") {
				slashDismissedDraft.Set(raw)
			}
		}
		modelMenuOpen.Set(!open)
		modelSubmenu.Set("")
		modelSearch.Set("")
		if !open {
			// Lazily open the backend session so its model/thinking choices
			// are available before the first message is sent.
			_, _ = api.ExecCommand(ctx, "options.refresh", nil)
		}
		return nil, nil
	})

	api.Command("agent.model_menu_close", func(ctx context.Context, args []any) (any, error) {
		modelMenuOpen.Set(false)
		modelSubmenu.Set("")
		modelSearch.Set("")
		return nil, nil
	})

	api.Command("agent.model_menu_open", func(ctx context.Context, args []any) (any, error) {
		submenu := "model"
		search := ""
		if len(args) > 0 {
			if s, ok := args[0].(string); ok && s != "" {
				submenu = s
			}
		}
		if len(args) > 1 {
			search, _ = args[1].(string)
		}
		return openModelMenu(ctx, submenu, search)
	})

	api.Command("agent.model_submenu_toggle", func(ctx context.Context, args []any) (any, error) {
		id := ""
		if len(args) > 0 {
			id, _ = args[0].(string)
		}
		current, _ := modelSubmenu.Get().(string)
		if current == id {
			modelSubmenu.Set("")
		} else {
			modelSubmenu.Set(id)
			if id == "model" {
				modelSearch.Set("")
			}
		}
		return id, nil
	})

	api.Command("agent.option_select", func(ctx context.Context, args []any) (any, error) {
		if len(args) < 2 {
			return nil, nil
		}
		optID, _ := args[0].(string)
		value, _ := args[1].(string)
		adapterID := ""
		if len(args) >= 3 {
			if raw, ok := args[2].(string); ok && !strings.HasPrefix(raw, "item:") {
				adapterID = raw
			}
		}
		modelMenuOpen.Set(false)
		modelSubmenu.Set("")
		modelSearch.Set("")
		var setArgs []any
		if adapterID != "" {
			setArgs = []any{map[string]any{
				"option_id":  optID,
				"value":      value,
				"adapter_id": adapterID,
			}}
		} else {
			setArgs = []any{optID, value}
		}
		if _, err := api.ExecCommand(ctx, "session.set_option", setArgs); err != nil {
			return nil, err
		}
		_, _ = api.ExecCommand(ctx, "options.refresh", nil)
		return value, nil
	})

	api.Command("agent.slash_dismiss", func(ctx context.Context, args []any) (any, error) {
		raw, _ := draft.Get().(string)
		slashDismissedDraft.Set(raw)
		return nil, nil
	})

	api.Command("agent.selected_command_clear", func(ctx context.Context, args []any) (any, error) {
		clearSelectedCommand()
		return nil, nil
	})

	api.Command("agent.slash_insert", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		trigger, _ := args[0].(string)
		trigger = strings.TrimSpace(trigger)
		if trigger == "" {
			return nil, nil
		}
		slashDismissedDraft.Set("")
		switch trigger {
		case "/clear":
			return nil, clearTranscript(ctx)
		case "/new":
			draft.Set("")
			clearSelectedCommand()
			_, err := api.ExecCommand(ctx, "session.new", nil)
			return nil, err
		case "/compact":
			draft.Set("")
			clearSelectedCommand()
			_, err := api.ExecCommand(ctx, "session.compact", nil)
			return nil, err
		}
		// Adapter-provided commands (skills, prompt templates, extension
		// commands) and /handoff are attached as a chip and prepended when sent.
		selectedCommand.Set(trigger)
		selectedCommandLabel.Set(commandChipLabel(trigger))
		draftPlaceholder.Set(commandDraftPlaceholder)
		if cur, _ := draft.Get().(string); strings.HasPrefix(cur, "/") {
			draft.Set("")
		}
		return nil, nil
	})

	api.Command("agent.command_menu_close", func(ctx context.Context, args []any) (any, error) {
		closeCommandMenu()
		return nil, nil
	})

	api.Command("agent.command_menu_select", func(ctx context.Context, args []any) (any, error) {
		kind, id, entryID := "", "", ""
		if len(args) > 0 {
			kind, _ = args[0].(string)
		}
		if len(args) > 1 {
			id, _ = args[1].(string)
		}
		if len(args) > 2 {
			entryID, _ = args[2].(string)
		}
		closeCommandMenu()
		switch kind {
		case "resume":
			if id == "" {
				return nil, nil
			}
			if _, err := api.ExecCommand(ctx, "session.switch", []any{id}); err != nil {
				showNotice(ctx, "Resume failed", err.Error())
				return nil, err
			}
			status.Set("Resumed session")
			return id, nil
		case "fork":
			if entryID == "" {
				entryID = id
			}
			if entryID == "" {
				return nil, nil
			}
			if _, err := api.ExecCommand(ctx, "session.fork", []any{entryID}); err != nil {
				showNotice(ctx, "Fork failed", err.Error())
				return nil, err
			}
			status.Set("Forking session...")
			return entryID, nil
		}
		return nil, nil
	})

	api.Command("agent.interaction.reply_text", func(ctx context.Context, args []any) (any, error) {
		requestID := ""
		sessionID := ""
		if len(args) > 0 {
			requestID, _ = args[0].(string)
		}
		if len(args) > 1 {
			sessionID, _ = args[1].(string)
		}
		raw, _ := interactionText.Get().(string)
		text := strings.TrimSpace(raw)
		if requestID == "" {
			return nil, nil
		}
		interactionText.Set("")
		_, err := api.ExecCommand(ctx, "interaction.reply", []any{map[string]any{
			"request_id": requestID,
			"session_id": sessionID,
			"text":       text,
		}})
		return nil, err
	})

	api.Command("agent.interaction.cancel", func(ctx context.Context, args []any) (any, error) {
		requestID := ""
		sessionID := ""
		if len(args) > 0 {
			requestID, _ = args[0].(string)
		}
		if len(args) > 1 {
			sessionID, _ = args[1].(string)
		}
		if requestID == "" {
			return nil, nil
		}
		_, err := api.ExecCommand(ctx, "interaction.reply", []any{map[string]any{
			"request_id": requestID,
			"session_id": sessionID,
			"cancelled":  true,
		}})
		return nil, err
	})

	api.Command("agent.clear_queue", func(ctx context.Context, args []any) (any, error) {
		_, err := api.ExecCommand(ctx, "session.control", []any{"clear_queue", map[string]any{"action": "clear_queue"}})
		return nil, err
	})

	api.On("session.fork_messages", func(payload any) {
		if !forkPending {
			return
		}
		forkPending = false
		m, _ := payload.(map[string]any)
		rawItems, _ := m["items"].([]any)
		items := make([]any, 0, len(rawItems))
		for _, raw := range rawItems {
			item, _ := raw.(map[string]any)
			if item == nil {
				continue
			}
			cp := map[string]any{}
			for k, v := range item {
				cp[k] = v
			}
			cp["kind"] = "fork"
			items = append(items, cp)
		}
		if len(items) == 0 {
			status.Set("No messages to fork from")
			return
		}
		openCommandMenu("fork", "Fork from message", items)
	})

	api.Page("agent", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return agentPage(), nil
	})

	api.Slot("header", pluginapi.SlotReplace, 20, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{agentHeader()}, nil
	})

	return nil
}

func commandChipLabel(trigger string) string {
	trigger = strings.TrimSpace(trigger)
	if trigger == "" {
		return ""
	}
	if !strings.HasPrefix(trigger, "/") {
		trigger = "/" + trigger
	}
	if strings.HasPrefix(trigger, "/skill:") {
		if name := strings.TrimPrefix(trigger, "/skill:"); name != "" {
			return "/" + name
		}
	}
	return trigger
}

func splitSlashCommand(text string) (string, string, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") || len(trimmed) < 2 {
		return "", "", false
	}
	idx := strings.IndexAny(trimmed, " \t\r\n")
	if idx < 0 {
		return trimmed, "", true
	}
	trigger := trimmed[:idx]
	if trigger == "" || trigger == "/" {
		return "", "", false
	}
	return trigger, strings.TrimSpace(trimmed[idx:]), true
}

func parseCommandPathArg(args string) string {
	args = strings.TrimSpace(args)
	if args == "" {
		return ""
	}
	if args[0] == '"' || args[0] == '\'' {
		quote := args[0]
		if idx := strings.IndexByte(args[1:], quote); idx >= 0 {
			return args[1 : 1+idx]
		}
		return strings.Trim(args, string(quote))
	}
	if idx := strings.IndexAny(args, " \t\r\n"); idx >= 0 {
		return args[:idx]
	}
	return args
}

func formatSessionInfo(m map[string]any) string {
	if m == nil {
		return "No session information"
	}
	lines := make([]string, 0, 14)
	if name := strings.TrimSpace(fmt.Sprint(m["name"])); name != "" && name != "<nil>" {
		lines = append(lines, "Name: "+name)
	}
	file := strings.TrimSpace(fmt.Sprint(m["session_file"]))
	if file == "" || file == "<nil>" {
		file = "In-memory"
	}
	lines = append(lines, "File: "+file)
	if id := strings.TrimSpace(fmt.Sprint(m["id"])); id != "" && id != "<nil>" {
		lines = append(lines, "ID: "+id)
	}
	if model := strings.TrimSpace(fmt.Sprint(m["model"])); model != "" && model != "<nil>" && model != "default" {
		line := "Model: " + model
		if thinking := strings.TrimSpace(fmt.Sprint(m["thinking"])); thinking != "" && thinking != "<nil>" {
			line += " · Thinking: " + thinking
		}
		lines = append(lines, line)
	}
	lines = append(lines, "")
	lines = append(lines, "Messages")
	lines = append(lines, "  Total: "+fmt.Sprint(m["total_messages"]))
	lines = append(lines, "  User: "+fmt.Sprint(m["user_messages"]))
	lines = append(lines, "  Assistant: "+fmt.Sprint(m["assistant_messages"]))
	lines = append(lines, fmt.Sprintf("  Tools: %v calls, %v results", m["tool_calls"], m["tool_results"]))
	lines = append(lines, "")
	lines = append(lines, "Tokens")
	lines = append(lines, "  Input: "+fmt.Sprint(m["input_tokens"]))
	lines = append(lines, "  Cached: "+fmt.Sprint(m["cached_tokens"]))
	lines = append(lines, "  Output: "+fmt.Sprint(m["output_tokens"]))
	if metrics, ok := m["metrics"].(map[string]any); ok {
		if cost, ok := metrics["cost_total"]; ok {
			lines = append(lines, fmt.Sprintf("  Cost: $%.4f", toFloat(cost)))
		}
		if used, ok := metrics["context_used"]; ok {
			line := fmt.Sprintf("  Context: %v", used)
			if max, ok := metrics["context_max"]; ok {
				line += fmt.Sprintf(" / %v", max)
			}
			if pct, ok := metrics["context_percent"]; ok {
				line += fmt.Sprintf(" (%v%%)", pct)
			}
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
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
		Type: uidesc.TypeSplit,
		ID:   "agent-page",
		Props: map[string]any{
			"flex": 1, "fill": true, "gap": 0, "align": "stretch", "bg": agentMainBg,
			"second": true, "percent": true, "reset": agentExplorerShare,
			"percentFloor": agentExplorerFloor, "firstMin": 240, "secondMin": 120,
		},
		Bind: map[string]string{
			"bg":   "signal:theme.bg",
			"size": "signal:explorer.width",
			"when": "signal:explorer.open",
		},
		On: map[string]uidesc.CommandRef{
			"change": {Command: "explorer.width_changed"},
		},
		Children: []uidesc.DescNode{
			agentMainColumn(),
			{
				Type:  uidesc.TypeSlot,
				ID:    "agent-right-panel-slot",
				Props: map[string]any{"name": "agent.right.panel", "gap": 0, "flex": 1, "minHeight": 0, "minWidth": 0},
			},
		},
	}
}

func agentMainColumn() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-main-column",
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
						Props: map[string]any{"flex": 1, "gap": 0, "padding": []int{12, 24}, "followEnd": true},
						Bind:  map[string]string{"followEndKey": "signal:agent.active.session"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "agent-thread",
								Props: map[string]any{"gap": 10},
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
												Props: map[string]any{"gap": 8},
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
				Props: map[string]any{"name": "chat.composer", "gap": 4, "padding": []int{0, 24, 6, 24}},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-queue-slot",
						Props: map[string]any{"name": "chat.queue", "gap": 4},
						Children: []uidesc.DescNode{
							queueSection(),
						},
					},
					{
						Type:  uidesc.TypeColumn,
						ID:    "agent-composer-box",
						Props: map[string]any{"anchorKey": "agent-composer", "label": "Agent composer", "bg": agentPanelBg, "padding": []int{12, 14}, "gap": 8, "radius": 18, "border": 1, "borderColor": agentBorder},
						Bind:  map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-composer-input-slot",
								Props: map[string]any{"name": "chat.composer.input"},
								Children: []uidesc.DescNode{
									attachmentChips(),
									{
										Type:  uidesc.TypeRow,
										ID:    "agent-input-row",
										Props: map[string]any{"gap": 4, "align": "start", "padding": []int{4, 2}},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeShow,
												ID:   "agent-selected-command-show",
												Bind: map[string]string{"when": "signal:agent.selected_command"},
												Children: []uidesc.DescNode{
													{
														Type: uidesc.TypeButton,
														ID:   "agent-selected-command-chip",
														Props: map[string]any{
															"text":       "",
															"label":      "Selected command",
															"plain":      true,
															"keepFocus":  true,
															"hoverBg":    "#2e3952",
															"color":      "#7aa2f7",
															"padding":    []int{2, 4},
															"radius":     5,
															"fontSize":   14,
															"singleLine": true,
															"shrink":     0,
														},
														Bind: map[string]string{"text": "signal:agent.selected_command_label"},
														On: map[string]uidesc.CommandRef{
															"click": {Command: "agent.selected_command_clear"},
														},
													},
												},
											},
											{
												Type: uidesc.TypeTextArea,
												ID:   "agent-draft",
												Props: map[string]any{
													"placeholder": defaultDraftPlaceholder,
													"label":       "Agent input",
													"plain":       true,
													"padding":     []int{2, 0},
													"minHeight":   24,
													"lines":       []int{1, 8},
													"anchorKey":   "agent-input",
													"navGroup":    "slash",
													"flex":        1,
													"minWidth":    0,
													"bg":          agentPanelBg,
													"color":       agentText,
													"fontSize":    14,
												},
												Bind: map[string]string{
													"value":              "signal:agent.draft",
													"placeholder":        "signal:agent.draft_placeholder",
													"bg":                 "signal:theme.panel_bg",
													"color":              "signal:theme.text",
													"backspaceEmptyWhen": "signal:agent.selected_command",
												},
												On: map[string]uidesc.CommandRef{
													"submit":         {Command: "agent.send"},
													"backspaceEmpty": {Command: "agent.selected_command_clear"},
												},
											},
										},
									},
								},
							},
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-composer-commands-slot",
								Props: map[string]any{"name": "chat.composer.commands", "gap": 0},
								Children: []uidesc.DescNode{
									slashMenu(),
									commandMenu(),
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
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-composer-stats-slot",
						Props: map[string]any{"name": "chat.composer.stats", "gap": 0},
						Children: []uidesc.DescNode{
							statsBar(),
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
						Props: map[string]any{"text": "New session", "fontSize": 15, "bold": true, "color": "#f0f0f0"},
						Bind:  map[string]string{"text": "signal:agent.active.title", "color": "signal:theme.text"},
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
				Type: uidesc.TypeShow,
				ID:   "agent-header-panel-closed-show",
				Bind: map[string]string{"when": "not:signal:explorer.open"},
				Children: []uidesc.DescNode{
					agentHeaderPanelButton(false),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "agent-header-panel-open-show",
				Bind: map[string]string{"when": "signal:explorer.open"},
				Children: []uidesc.DescNode{
					agentHeaderPanelButton(true),
				},
			},
		},
	}
}

func agentHeaderPanelButton(open bool) uidesc.DescNode {
	bg := agentMainBg
	color := agentTextMuted
	label := "Open file explorer"
	if open {
		bg = agentPanelBg
		color = agentText
		label = "Collapse file explorer"
	}
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   "agent-header-panel",
		Props: map[string]any{
			"text": "◫", "label": label, "bg": bg, "color": color,
			"hoverBg": agentHoverBg, "padding": []int{5, 8}, "radius": 8, "fontSize": 13,
		},
		On: map[string]uidesc.CommandRef{
			"click": {Command: "explorer.toggle"},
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
		Type: uidesc.TypeShow,
		ID:   "agent-timeline-item-show",
		Bind: map[string]string{"when": "and:not:item:turn_folded|not:item:hide_inline"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "agent-timeline-item",
				Props: map[string]any{"gap": 4},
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
					// Completed-turn collapsible summary bar.
					{
						Type: uidesc.TypeShow,
						ID:   "agent-item-turn-summary-show",
						Bind: map[string]string{"when": "item:is_turn_summary"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-block-turn-summary-slot",
								Props: map[string]any{"name": "chat.block.turn_summary", "gap": 2},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeButton,
										ID:   "agent-turn-summary-toggle",
										Props: map[string]any{
											"text": "", "label": "Toggle turn details", "plain": true,
											"hoverBg": agentPanelBg, "color": agentTextMuted,
											"fontSize": 12, "padding": []int{4, 8}, "radius": 6,
											"singleLine": true, "minWidth": 0, "align": "center", "justify": "start",
										},
										Bind: map[string]string{"text": "item:header_text", "color": "signal:theme.muted"},
										On: map[string]uidesc.CommandRef{
											"click": {Command: "block.toggle", Args: []any{"item:session_id", "item:turn_key"}},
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
						Bind: map[string]string{"when": "and:item:is_agent|not:item:turn_folded"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeShow,
								ID:   "agent-item-assistant-final-show",
								Bind: map[string]string{"when": "not:item:is_intermediate"},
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
							{
								Type: uidesc.TypeShow,
								ID:   "agent-item-assistant-intermediate-show",
								Bind: map[string]string{"when": "item:is_intermediate"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "agent-agent-note",
										Props: map[string]any{"gap": 4, "padding": []int{2, 0, 2, 12}},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeText,
												ID:    "agent-agent-note-text",
												Props: map[string]any{"text": "", "color": "#b8b8b8", "fontSize": 13},
												Bind:  map[string]string{"text": "item:text"},
											},
										},
									},
								},
							},
						},
					},
					// Thought block.
					{
						Type: uidesc.TypeShow,
						ID:   "agent-item-thought-show",
						Bind: map[string]string{"when": "and:item:is_thought|not:item:turn_folded"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-block-thought-slot",
								Props: map[string]any{"name": "chat.block.thought", "gap": 4},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "agent-thought-block",
										Props: map[string]any{"gap": 4},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeShow,
												ID:   "agent-thought-header-show",
												Bind: map[string]string{"when": "item:is_first_segment"},
												Children: []uidesc.DescNode{
													{
														Type: uidesc.TypeButton,
														ID:   "agent-thought-toggle",
														Props: map[string]any{
															"text": "▸ Thought", "label": "Thought block", "plain": true,
															"hoverBg": agentPanelBg, "color": agentTextMuted,
															"fontSize": 12, "padding": []int{4, 8}, "radius": 6,
															"singleLine": true, "minWidth": 0, "align": "center", "justify": "start",
														},
														Bind: map[string]string{"text": "item:header_text", "color": "signal:theme.muted"},
														On: map[string]uidesc.CommandRef{
															"click": {Command: "block.toggle", Args: []any{"item:session_id", "item:logical_id"}},
														},
													},
												},
											},
											{
												Type: uidesc.TypeShow,
												ID:   "agent-thought-body-show",
												Bind: map[string]string{"when": "not:item:is_collapsed"},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "agent-thought-body",
														Props: map[string]any{"padding": []int{6, 10}, "bg": "#232323", "radius": 8, "border": 1, "borderColor": "#303030"},
														Children: []uidesc.DescNode{
															{
																Type:  uidesc.TypeText,
																ID:    "agent-thought-text",
																Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 12},
																Bind:  map[string]string{"text": "item:text"},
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
					// Tool call block.
					{
						Type: uidesc.TypeShow,
						ID:   "agent-item-tool-show",
						Bind: map[string]string{"when": "and:item:is_tool|not:item:turn_folded"},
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
						Bind: map[string]string{"when": "and:item:is_interaction|not:item:turn_folded"},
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
						Bind: map[string]string{"when": "and:item:is_plan|not:item:turn_folded"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-block-plan-slot",
								Props: map[string]any{"name": "chat.block.plan", "gap": 4},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "agent-plan-block",
										Props: map[string]any{"gap": 4},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeButton,
												ID:   "agent-plan-toggle",
												Props: map[string]any{
													"text": "▸ Plan", "label": "Plan block", "plain": true,
													"hoverBg": agentPanelBg, "color": agentTextMuted,
													"fontSize": 12, "padding": []int{4, 8}, "radius": 6,
													"singleLine": true, "minWidth": 0, "align": "center", "justify": "start",
												},
												Bind: map[string]string{"text": "item:header_text", "color": "signal:theme.muted"},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "block.toggle", Args: []any{"item:session_id", "item:block_id"}},
												},
											},
											{
												Type: uidesc.TypeShow,
												ID:   "agent-plan-body-show",
												Bind: map[string]string{"when": "not:item:is_collapsed"},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "agent-plan-body",
														Props: map[string]any{"padding": []int{6, 10}, "bg": "#232323", "radius": 8, "border": 1, "borderColor": "#303030"},
														Children: []uidesc.DescNode{
															{
																Type:  uidesc.TypeText,
																ID:    "agent-plan-text",
																Props: map[string]any{"text": "", "color": agentText, "fontSize": 12},
																Bind:  map[string]string{"text": "item:steps_text"},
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
					// Metrics block (hidden inline; totals live in the bottom stats bar).
					{
						Type: uidesc.TypeShow,
						ID:   "agent-item-metrics-show",
						Bind: map[string]string{"when": "and:item:is_metrics|not:item:hide_inline"},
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
						Bind: map[string]string{"when": "and:item:is_ext|not:item:turn_folded"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-block-ext-slot",
								Props: map[string]any{"name": "chat.block.ext", "gap": 4},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "agent-ext-block",
										Props: map[string]any{"gap": 4},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeButton,
												ID:   "agent-ext-toggle",
												Props: map[string]any{
													"text": "", "label": "Event details", "plain": true,
													"hoverBg": agentPanelBg, "color": agentTextMuted,
													"fontSize": 12, "padding": []int{4, 8}, "radius": 6,
													"singleLine": true, "minWidth": 0, "align": "center", "justify": "start",
												},
												Bind: map[string]string{"text": "item:header_text", "color": "signal:theme.muted"},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "block.toggle", Args: []any{"item:session_id", "item:block_id"}},
												},
											},
											{
												Type: uidesc.TypeShow,
												ID:   "agent-ext-detail-show",
												Bind: map[string]string{"when": "and:not:item:is_collapsed|item:has_ext_detail"},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "agent-ext-detail-box",
														Props: map[string]any{"padding": []int{6, 10}, "bg": "#232323", "radius": 8, "border": 1, "borderColor": "#303030"},
														Children: []uidesc.DescNode{
															{
																Type:  uidesc.TypeText,
																ID:    "agent-ext-detail",
																Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11},
																Bind:  map[string]string{"text": "item:ext_detail"},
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
					// Error block.
					{
						Type: uidesc.TypeShow,
						ID:   "agent-item-error-show",
						Bind: map[string]string{"when": "item:is_error"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSlot,
								ID:    "agent-block-error-slot",
								Props: map[string]any{"name": "chat.block.error", "gap": 4},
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
		Props: map[string]any{"gap": 4},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeButton,
				ID:   "agent-tool-toggle",
				Props: map[string]any{
					"text": "", "label": "Tool call", "plain": true,
					"hoverBg": agentPanelBg, "color": agentTextMuted,
					"fontSize": 12, "padding": []int{4, 8}, "radius": 6,
					"singleLine": true, "minWidth": 0, "align": "center", "justify": "start",
				},
				Bind: map[string]string{"text": "item:header_text", "color": "signal:theme.muted"},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "block.toggle", Args: []any{"item:session_id", "item:call_id"}},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "agent-tool-body-show",
				Bind: map[string]string{"when": "not:item:is_collapsed"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "agent-tool-body",
						Props: map[string]any{"bg": agentPanelBg, "padding": []int{8, 10}, "gap": 6, "radius": 8, "border": 1, "borderColor": agentBorder},
						Bind:  map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeShow,
								ID:   "agent-tool-args-show",
								Bind: map[string]string{"when": "item:has_args"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "agent-tool-args",
										Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11},
										Bind:  map[string]string{"text": "item:args_text"},
									},
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "agent-tool-diff-show",
								Bind: map[string]string{"when": "item:has_diff"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "agent-tool-diff",
										Props: map[string]any{"text": "", "color": agentText, "fontSize": 11},
										Bind:  map[string]string{"text": "item:diff_text"},
									},
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "agent-tool-output-show",
								Bind: map[string]string{"when": "item:has_output"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "agent-tool-output",
										Props: map[string]any{"text": "", "color": agentText, "fontSize": 12},
										Bind:  map[string]string{"text": "item:output_text"},
									},
								},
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
										Bind:  map[string]string{"text": "item:expand_label"},
										On: map[string]uidesc.CommandRef{
											"click": {Command: "tool.toggle", Args: []any{"item:session_id", "item:call_id"}},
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

func interactionCard() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-interaction-wrapper",
		Props: map[string]any{"gap": 4},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeShow,
				ID:   "agent-interaction-resolved-show",
				Bind: map[string]string{"when": "not:item:is_pending"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "agent-interaction-resolved",
						Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 12, "padding": []int{2, 8}},
						Bind:  map[string]string{"text": "item:summary_text", "color": "signal:theme.muted"},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "agent-interaction-pending-show",
				Bind: map[string]string{"when": "item:is_pending"},
				Children: []uidesc.DescNode{
					{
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
								Type: uidesc.TypeShow,
								ID:   "agent-interaction-options-show",
								Bind: map[string]string{"when": "item:has_options"},
								Children: []uidesc.DescNode{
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
							},
							{
								Type: uidesc.TypeShow,
								ID:   "agent-interaction-free-text-show",
								Bind: map[string]string{"when": "item:free_text"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeSlot,
										ID:    "agent-interaction-reply-slot",
										Props: map[string]any{"name": "chat.block.interaction.reply", "gap": 6},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeRow,
												ID:    "agent-interaction-reply-row",
												Props: map[string]any{"gap": 6, "align": "center"},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeTextInput,
														ID:    "agent-interaction-input",
														Props: map[string]any{"placeholder": "Reply to backend...", "label": "Interaction reply", "bg": agentMainBg, "color": agentText, "fontSize": 12, "flex": 1},
														Bind:  map[string]string{"value": "signal:agent.interaction_text"},
													},
													{
														Type:  uidesc.TypeButton,
														ID:    "agent-interaction-reply-send",
														Props: map[string]any{"text": "Reply", "bg": agentAccent, "color": "#ffffff", "padding": []int{5, 10}, "radius": 8, "fontSize": 12},
														On: map[string]uidesc.CommandRef{
															"click": {Command: "agent.interaction.reply_text", Args: []any{"item:request_id", "item:session_id"}},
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
								ID:   "agent-interaction-cancel-show",
								Bind: map[string]string{"when": "item:allow_cancel"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeButton,
										ID:    "agent-interaction-cancel",
										Props: map[string]any{"text": "Cancel", "bg": agentMainBg, "color": "#f87171", "padding": []int{4, 8}, "radius": 6, "fontSize": 11},
										On: map[string]uidesc.CommandRef{
											"click": {Command: "agent.interaction.cancel", Args: []any{"item:request_id", "item:session_id"}},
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

func backendSelector() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-backend-selector",
		Props: map[string]any{"gap": 0},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeButton,
				ID:   "agent-backend-trigger",
				Props: map[string]any{
					"text": "Select agent ▾", "label": "Agent backend selector", "bg": agentPanelBg, "color": agentText,
					"hoverBg": agentHoverBg, "padding": []int{4, 10}, "radius": 8, "fontSize": 12, "anchorKey": "backend-selector",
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
			{
				Type: uidesc.TypeShow,
				ID:   "agent-backend-menu-show",
				Bind: map[string]string{"when": "signal:agent.backend_menu_open"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeColumn,
						ID:   "agent-backend-menu",
						Props: map[string]any{
							"overlay": true, "anchorKey": "backend-selector",
							"attachAt": "top-start", "attachSelf": "bottom-start", "margin": []int{0, 0, 4, 0},
							"width": 260, "bg": agentPanelBg, "padding": 8, "gap": 4, "radius": 12, "border": 1, "borderColor": agentBorder,
						},
						Bind: map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
						On: map[string]uidesc.CommandRef{
							"dismiss": {Command: "agent.close_backend_menu"},
						},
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
												Props: map[string]any{"text": "", "bg": agentPanelBg, "color": agentText, "hoverBg": agentHoverBg, "padding": []int{7, 10}, "radius": 8, "fontSize": 12, "width": 244, "align": "start"},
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
	}
}

func composerActions() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "agent-composer-actions",
		Props: map[string]any{"gap": 6, "align": "center"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "agent-composer-left",
				Props: map[string]any{"gap": 6, "align": "center", "flex": 1},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-composer-backend-slot",
						Props: map[string]any{"name": "chat.composer.backend", "gap": 0},
						Children: []uidesc.DescNode{
							backendSelector(),
						},
					},
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-composer-attach-slot",
						Props: map[string]any{"name": "chat.composer.attach", "gap": 0},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeButton,
								ID:    "agent-attach-button",
								Props: map[string]any{"text": "+", "label": "Attach", "bg": "#2f2f2f", "color": agentText, "radius": 14, "padding": []int{3, 9}, "fontSize": 14, "hoverBg": agentHoverBg},
								On: map[string]uidesc.CommandRef{
									"click": {Command: "agent.attach"},
								},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "agent-composer-right",
				Props: map[string]any{"gap": 6, "align": "center"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-composer-options-slot",
						Props: map[string]any{"name": "chat.composer.options", "gap": 0},
						Children: []uidesc.DescNode{
							modelSelector(),
						},
					},
					{
						Type:  uidesc.TypeSlot,
						ID:    "agent-composer-steer-slot",
						Props: map[string]any{"name": "chat.composer.steer", "gap": 0},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeShow,
								ID:   "agent-steer-show",
								Bind: map[string]string{"when": "signal:agent.running"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeButton,
										ID:    "agent-steer-button",
										Props: map[string]any{"text": "Steer", "bg": agentPanelBg, "color": agentAccent, "hoverBg": agentHoverBg, "radius": 14, "padding": []int{6, 12}, "fontSize": 12},
										On: map[string]uidesc.CommandRef{
											"click": {Command: "agent.steer"},
										},
									},
								},
							},
						},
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
										Props: map[string]any{"text": "Cancel", "bg": agentPanelBg, "color": "#f87171", "hoverBg": agentDangerHover, "radius": 14, "padding": []int{6, 12}, "fontSize": 12},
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
						Props: map[string]any{"text": "↑", "label": "Send", "bg": agentAccent, "color": "#ffffff", "hoverBg": agentAccentHover, "radius": 17, "padding": []int{5, 10}, "fontSize": 15, "bold": true, "width": 32, "height": 32, "align": "center", "justify": "center"},
						Bind:  map[string]string{"bg": "signal:theme.accent"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "agent.send"},
						},
					},
				},
			},
		},
	}
}

func modelSelector() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "agent-model-selector",
		Props: map[string]any{"gap": 0},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeButton,
				ID:   "agent-model-trigger",
				Props: map[string]any{
					"text": "Model ^", "label": "Model selector", "anchorKey": "model-selector",
					"bg": "#2f2f2f", "color": "#d4d4d4", "hoverBg": agentHoverBg, "padding": []int{5, 10}, "radius": 10, "fontSize": 12,
				},
				Bind: map[string]string{
					"text":  "signal:agent.model_summary",
					"bg":    "signal:theme.panel_bg",
					"color": "signal:theme.text",
				},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "agent.model_menu_toggle"},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "agent-model-menu-show",
				Bind: map[string]string{"when": "signal:agent.model_menu_open"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeColumn,
						ID:   "agent-model-menu",
						Props: map[string]any{
							"overlay": true, "anchorKey": "model-selector",
							"attachAt": "top-end", "attachSelf": "bottom-end", "margin": []int{0, 0, 4, 0},
							"label": "Model menu", "bg": agentPanelBg, "padding": 6, "gap": 2, "radius": 10, "border": 1, "borderColor": agentBorder,
						},
						Bind: map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border"},
						On: map[string]uidesc.CommandRef{
							"dismiss": {Command: "agent.model_menu_close"},
						},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeShow,
								ID:   "agent-model-menu-overview-show",
								Bind: map[string]string{"when": "not:eq:signal:agent.model_submenu=model"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "agent-model-menu-overview",
										Props: map[string]any{"gap": 2},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeText,
												ID:    "agent-model-menu-title",
												Props: map[string]any{"text": "Select model", "color": agentTextMuted, "fontSize": 10, "padding": []int{2, 4}},
												Bind:  map[string]string{"color": "signal:theme.muted"},
											},
											{
												Type: uidesc.TypeButton,
												ID:   "agent-model-current-trigger",
												Props: map[string]any{
													"text": "", "label": "Model value", "plain": true, "hoverBg": agentMainBg,
													"padding": []int{5, 6}, "radius": 6, "fontSize": 12, "gap": 8, "align": "center", "justify": "start",
												},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "agent.model_submenu_toggle", Args: []any{"model"}},
												},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeText,
														ID:    "agent-model-current-label",
														Props: map[string]any{"text": "Model", "color": agentText, "fontSize": 12, "flex": 1},
														Bind:  map[string]string{"color": "signal:theme.text"},
													},
													{
														Type:  uidesc.TypeText,
														ID:    "agent-model-current-value",
														Props: map[string]any{"text": "Model ›", "color": agentTextMuted, "fontSize": 12},
														Bind:  map[string]string{"text": "signal:agent.model_selected_summary", "color": "signal:theme.muted"},
													},
												},
											},
											{
												Type:  uidesc.TypeBox,
												ID:    "agent-model-menu-divider",
												Props: map[string]any{"height": 1, "bg": agentBorder},
												Bind:  map[string]string{"bg": "signal:theme.border"},
											},
											{
												Type: uidesc.TypeButton,
												ID:   "agent-thinking-trigger",
												Props: map[string]any{
													"text": "", "label": "Reasoning level value", "plain": true, "hoverBg": agentMainBg,
													"padding": []int{5, 6}, "radius": 6, "fontSize": 12, "gap": 8, "align": "center", "justify": "start",
												},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "agent.model_submenu_toggle", Args: []any{"thinking"}},
												},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeText,
														ID:    "agent-thinking-label",
														Props: map[string]any{"text": "Reasoning level", "color": agentText, "fontSize": 12, "flex": 1},
														Bind:  map[string]string{"color": "signal:theme.text"},
													},
													{
														Type:  uidesc.TypeText,
														ID:    "agent-thinking-value",
														Props: map[string]any{"text": "High ›", "color": agentTextMuted, "fontSize": 12},
														Bind:  map[string]string{"text": "signal:agent.thinking_summary", "color": "signal:theme.muted"},
													},
												},
											},
											{
												Type: uidesc.TypeShow,
												ID:   "agent-thinking-submenu-show",
												Bind: map[string]string{"when": "eq:signal:agent.model_submenu=thinking"},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "agent-thinking-submenu",
														Props: map[string]any{"gap": 1, "padding": []int{0, 4}},
														Children: []uidesc.DescNode{
															{
																Type: uidesc.TypeFor,
																ID:   "agent-thinking-choices",
																Bind: map[string]string{"items": "signal:agent.thinking_choices"},
																Children: []uidesc.DescNode{
																	{
																		Type:  uidesc.TypeButton,
																		ID:    "agent-thinking-choice",
																		Props: map[string]any{"text": "", "plain": true, "hoverBg": agentMainBg, "color": agentText, "padding": []int{2, 6}, "radius": 5, "fontSize": 12, "align": "start", "justify": "start"},
																		On: map[string]uidesc.CommandRef{
																			"click": {Command: "agent.option_select", Args: []any{"thinking", "item:value"}},
																		},
																		Children: []uidesc.DescNode{
																			{
																				Type:  uidesc.TypeText,
																				ID:    "agent-thinking-choice-label",
																				Props: map[string]any{"text": "", "fontSize": 12},
																				Bind:  map[string]string{"text": "item:display_label", "color": "signal:theme.text"},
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
								ID:   "agent-model-list-show",
								Bind: map[string]string{"when": "eq:signal:agent.model_submenu=model"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "agent-model-list-panel",
										Props: map[string]any{"gap": 3},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeTextInput,
												ID:   "agent-model-search",
												Props: map[string]any{
													"placeholder": "Search models...", "label": "Model search",
													"bg": agentMainBg, "color": agentText, "fontSize": 12,
													"padding": []int{3, 6}, "radius": 6,
												},
												Bind: map[string]string{
													"value": "signal:agent.model_search",
													"bg":    "signal:theme.bg",
													"color": "signal:theme.text",
													"width": "signal:agent.model_menu_width",
												},
											},
											{
												Type:  uidesc.TypeScroll,
												ID:    "agent-model-scroll",
												Props: map[string]any{"height": 240, "gap": 0},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "agent-model-groups",
														Props: map[string]any{"gap": 1},
														Children: []uidesc.DescNode{
															{
																Type: uidesc.TypeFor,
																ID:   "agent-model-group-list",
																Bind: map[string]string{"items": "signal:agent.model_groups"},
																Children: []uidesc.DescNode{
																	{
																		Type:  uidesc.TypeColumn,
																		ID:    "agent-model-group",
																		Props: map[string]any{"gap": 1},
																		Children: []uidesc.DescNode{
																			{
																				Type: uidesc.TypeShow,
																				ID:   "agent-model-group-header-show",
																				Bind: map[string]string{"when": "item:show_header"},
																				Children: []uidesc.DescNode{
																					{
																						Type:  uidesc.TypeText,
																						ID:    "agent-model-group-header",
																						Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 10, "padding": []int{2, 3}},
																						Bind:  map[string]string{"text": "item:label", "color": "signal:theme.muted"},
																					},
																				},
																			},
																			{
																				Type: uidesc.TypeFor,
																				ID:   "agent-model-group-models",
																				Bind: map[string]string{"items": "item:models"},
																				Children: []uidesc.DescNode{
																					{
																						Type: uidesc.TypeShow,
																						ID:   "agent-model-row-match-show",
																						Bind: map[string]string{"when": "icontains:item:search_text=signal:agent.model_search"},
																						Children: []uidesc.DescNode{
																							{
																								Type:  uidesc.TypeButton,
																								ID:    "agent-model-choice",
																								Props: map[string]any{"text": "", "plain": true, "hoverBg": agentMainBg, "padding": []int{2, 6}, "radius": 5, "fontSize": 12, "align": "start", "justify": "start"},
																								On: map[string]uidesc.CommandRef{
																									"click": {Command: "agent.option_select", Args: []any{"model", "item:value", "item:adapter_id"}},
																								},
																								Children: []uidesc.DescNode{
																									{
																										Type:  uidesc.TypeText,
																										ID:    "agent-model-choice-label",
																										Props: map[string]any{"text": "", "fontSize": 12},
																										Bind:  map[string]string{"text": "item:display_label", "color": "item:color"},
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

func commandMenu() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "agent-command-menu-show",
		Bind: map[string]string{"when": "signal:agent.command_menu_open"},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeColumn,
				ID:   "agent-command-menu",
				Props: map[string]any{
					"overlay": true, "anchorKey": "agent-composer", "matchAnchorWidth": true,
					"attachAt": "top-start", "attachSelf": "bottom-start", "margin": []int{0, 0, 8, 0},
					"navGroup": "cmdmenu", "keepFocus": true,
					"label": "Command options",
					"bg":    agentPanelBg, "padding": 6, "gap": 4, "radius": 14,
					"border": 1, "borderColor": agentBorder,
				},
				Bind: map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border", "navQuery": "signal:agent.command_menu_query"},
				On: map[string]uidesc.CommandRef{
					"dismiss": {Command: "agent.command_menu_close"},
					"select":  {Command: "agent.command_menu_select", Args: []any{"item:kind", "item:id", "item:entry_id"}},
				},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "agent-command-menu-title",
						Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 10, "padding": []int{2, 4}},
						Bind:  map[string]string{"text": "signal:agent.command_menu_title", "color": "signal:theme.muted"},
					},
					{
						Type: uidesc.TypeTextInput,
						ID:   "agent-command-menu-search",
						Props: map[string]any{
							"placeholder": "Search...", "label": "Command menu search",
							"autoFocus": true,
							"bg":        agentMainBg, "color": agentText, "fontSize": 12,
							"padding": []int{3, 6}, "radius": 6,
						},
						Bind: map[string]string{
							"value": "signal:agent.command_menu_query",
							"bg":    "signal:theme.bg",
							"color": "signal:theme.text",
						},
					},
					{
						Type:  uidesc.TypeScroll,
						ID:    "agent-command-menu-scroll",
						Props: map[string]any{"maxHeight": 260, "gap": 0, "keepFocus": true},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "agent-command-menu-list",
								Props: map[string]any{"gap": 2},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeFor,
										ID:   "agent-command-menu-rows",
										Bind: map[string]string{"items": "fuzzyfilter:signal:agent.command_menu_items,search_text,label,signal:agent.command_menu_query"},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeButton,
												ID:   "agent-command-menu-row",
												Props: map[string]any{
													"text": "", "plain": true, "keepFocus": true,
													"hoverBg": agentMainBg, "activeBg": "#333d52",
													"padding": []int{6, 10}, "radius": 8, "gap": 8,
													"align": "center", "justify": "start",
												},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "agent.command_menu_select", Args: []any{"item:kind", "item:id", "item:entry_id"}},
												},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "agent-command-menu-row-text",
														Props: map[string]any{"gap": 1, "flex": 1, "minWidth": 0},
														Children: []uidesc.DescNode{
															{
																Type:  uidesc.TypeText,
																ID:    "agent-command-menu-row-label",
																Props: map[string]any{"text": "", "color": agentText, "fontSize": 12, "singleLine": true, "minWidth": 0},
																Bind:  map[string]string{"text": "item:label", "color": "signal:theme.text"},
															},
															{
																Type: uidesc.TypeShow,
																ID:   "agent-command-menu-row-desc-show",
																Bind: map[string]string{"when": "item:description"},
																Children: []uidesc.DescNode{
																	{
																		Type:  uidesc.TypeText,
																		ID:    "agent-command-menu-row-desc",
																		Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11, "singleLine": true, "minWidth": 0},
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
					},
				},
			},
		},
	}
}

func statsBar() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "agent-stats-bar",
		Props: map[string]any{"gap": 14, "align": "center", "padding": []int{0, 10}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "agent-stats-activity",
				Props: map[string]any{"text": "0 turns", "color": agentTextMuted, "fontSize": 10},
				Bind:  map[string]string{"text": "signal:agent.stats.activity", "color": "signal:theme.muted"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-stats-tokens",
				Props: map[string]any{"text": "0 tok · cache 0%", "color": agentTextMuted, "fontSize": 10},
				Bind:  map[string]string{"text": "signal:agent.stats.tokens", "color": "signal:theme.muted"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-stats-session",
				Props: map[string]any{"text": "Session $0.0000", "color": agentTextMuted, "fontSize": 10, "flex": 1},
				Bind:  map[string]string{"text": "signal:agent.stats.session", "color": "signal:theme.muted"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "agent-stats-context",
				Props: map[string]any{"text": "◐ 0%", "color": agentTextMuted, "fontSize": 10},
				Bind:  map[string]string{"text": "signal:agent.stats.context", "color": "signal:theme.muted"},
			},
		},
	}
}

func attachmentChips() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "agent-attachments-show",
		Bind: map[string]string{"when": "signal:agent.attachments"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "agent-attachments-list",
				Props: map[string]any{"gap": 4},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeFor,
						ID:   "agent-attachment-items",
						Bind: map[string]string{"items": "signal:agent.attachments"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeRow,
								ID:    "agent-attachment-chip",
								Props: map[string]any{"gap": 6, "align": "center", "bg": "#2f2f2f", "padding": []int{3, 8}, "radius": 8},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "agent-attachment-name",
										Props: map[string]any{"text": "", "color": agentText, "fontSize": 12, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
										Bind:  map[string]string{"text": "item:name", "color": "signal:theme.text"},
									},
									{
										Type:  uidesc.TypeText,
										ID:    "agent-attachment-size",
										Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11, "shrink": 0},
										Bind:  map[string]string{"text": "item:size_label", "color": "signal:theme.muted"},
									},
									{
										Type:  uidesc.TypeButton,
										ID:    "agent-attachment-remove",
										Props: map[string]any{"text": "×", "label": "Remove attachment", "color": agentTextMuted, "plain": true, "padding": []int{1, 4}, "radius": 6, "fontSize": 13, "hoverBg": "#3a3a3a"},
										Bind:  map[string]string{"color": "signal:theme.muted", "label": "item:remove_label"},
										On: map[string]uidesc.CommandRef{
											"click": {Command: "agent.attachment.remove", Args: []any{"item:id"}},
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

const (
	maxAttachmentTextBytes  = 64 * 1024
	maxAttachmentImageBytes = 10 * 1024 * 1024
)

func attachmentMimeType(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	case ".txt":
		return "text/plain"
	case ".md":
		return "text/markdown"
	case ".json":
		return "application/json"
	case ".go":
		return "text/x-go"
	}
	return ""
}

func formatAttachmentSize(size int64) string {
	if size < 1024 {
		return fmt.Sprintf("%d B", size)
	}
	if size < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(size)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(size)/(1024*1024))
}

func newAttachmentItem(path string) map[string]any {
	name := filepath.Base(path)
	var size int64
	if info, err := os.Stat(path); err == nil {
		size = info.Size()
	}
	mimeType := attachmentMimeType(path)
	return map[string]any{
		"id":           path,
		"path":         path,
		"name":         name,
		"size":         size,
		"size_label":   formatAttachmentSize(size),
		"mime_type":    mimeType,
		"is_image":     strings.HasPrefix(mimeType, "image/"),
		"remove_label": "Remove " + name,
	}
}

func isTextAttachmentData(data []byte) bool {
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	return utf8.Valid(data)
}

func composePromptWithAttachments(text string, attachments []any) (string, map[string]any) {
	if len(attachments) == 0 {
		return text, nil
	}
	metaItems := make([]any, 0, len(attachments))
	images := make([]any, 0)
	blocks := make([]string, 0, len(attachments))
	for _, raw := range attachments {
		item, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		path, _ := item["path"].(string)
		if path == "" {
			continue
		}
		name, _ := item["name"].(string)
		if name == "" {
			name = filepath.Base(path)
		}
		mimeType, _ := item["mime_type"].(string)
		if mimeType == "" {
			mimeType = attachmentMimeType(path)
		}
		metaItems = append(metaItems, map[string]any{
			"path":      path,
			"name":      name,
			"mime_type": mimeType,
		})
		data, err := os.ReadFile(path)
		if err != nil {
			blocks = append(blocks, fmt.Sprintf("[Attached file unavailable: %s]", path))
			continue
		}
		if strings.HasPrefix(mimeType, "image/") {
			if len(data) > maxAttachmentImageBytes {
				blocks = append(blocks, fmt.Sprintf("[Attached image too large: %s]", path))
				continue
			}
			images = append(images, map[string]any{
				"type":     "image",
				"mimeType": mimeType,
				"data":     base64.StdEncoding.EncodeToString(data),
			})
			blocks = append(blocks, fmt.Sprintf("<file name=\"%s\"></file>", path))
			continue
		}
		if isTextAttachmentData(data) {
			truncated := false
			if len(data) > maxAttachmentTextBytes {
				data = data[:maxAttachmentTextBytes]
				truncated = true
			}
			content := string(data)
			if truncated {
				content += "\n...[truncated]"
			}
			blocks = append(blocks, fmt.Sprintf("<file name=\"%s\">\n%s\n</file>", path, content))
			continue
		}
		blocks = append(blocks, fmt.Sprintf("[Attached file: %s]", path))
	}
	prompt := strings.TrimSpace(text)
	if len(blocks) > 0 {
		block := strings.Join(blocks, "\n\n")
		if prompt != "" {
			prompt = prompt + "\n\n" + block
		} else {
			prompt = block
		}
	}
	meta := map[string]any{"attachments": metaItems}
	if len(images) > 0 {
		meta["images"] = images
	}
	return prompt, meta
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

func queueSection() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "agent-queue-show",
		Bind: map[string]string{"when": "signal:agent.has_queue"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "agent-queue-row",
				Props: map[string]any{"gap": 6, "align": "center"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "agent-queue-items",
						Props: map[string]any{"gap": 2, "flex": 1},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeFor,
								ID:   "agent-queue-list",
								Bind: map[string]string{"items": "signal:agent.queue"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "agent-queue-item",
										Props: map[string]any{"text": "", "color": agentTextMuted, "fontSize": 11},
										Bind:  map[string]string{"text": "item:text"},
									},
								},
							},
						},
					},
					{
						Type:  uidesc.TypeButton,
						ID:    "agent-queue-clear",
						Props: map[string]any{"text": "Clear queue", "bg": agentPanelBg, "color": agentTextMuted, "hoverBg": agentHoverBg, "padding": []int{4, 8}, "radius": 6, "fontSize": 11},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "agent.clear_queue"},
						},
					},
				},
			},
		},
	}
}

func slashMenu() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "agent-slash-menu-show",
		Bind: map[string]string{"when": "and:prefix:signal:agent.draft=/|nospace:signal:agent.draft|not:eq:signal:agent.draft=signal:agent.slash_dismissed_draft|fuzzyfilter:signal:agent.slash_commands,search_name,trigger,signal:agent.draft"},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeColumn,
				ID:   "agent-slash-menu",
				Props: map[string]any{
					"overlay": true, "anchorKey": "agent-composer", "matchAnchorWidth": true,
					"attachAt": "top-start", "attachSelf": "bottom-start", "margin": []int{0, 0, 8, 0},
					"navGroup": "slash", "clearInputOnSelect": true, "keepFocus": true,
					"label": "Slash commands",
					"bg":    agentPanelBg, "padding": 6, "gap": 0, "radius": 14,
					"border": 1, "borderColor": agentBorder,
				},
				Bind: map[string]string{"bg": "signal:theme.panel_bg", "borderColor": "signal:theme.border", "navQuery": "signal:agent.draft"},
				On: map[string]uidesc.CommandRef{
					"dismiss": {Command: "agent.slash_dismiss"},
					"select":  {Command: "agent.slash_insert", Args: []any{"item:trigger"}},
				},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeScroll,
						ID:    "agent-slash-scroll",
						Props: map[string]any{"maxHeight": 260, "gap": 0, "keepFocus": true},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "agent-slash-list",
								Props: map[string]any{"gap": 2},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeFor,
										ID:   "agent-slash-commands",
										Bind: map[string]string{"items": "fuzzyfilter:signal:agent.slash_commands,search_name,trigger,signal:agent.draft"},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeButton,
												ID:   "agent-slash-command",
												Props: map[string]any{
													"text": "", "plain": true, "keepFocus": true,
													"hoverBg": agentMainBg, "activeBg": "#333d52",
													"padding": []int{6, 10}, "radius": 8, "gap": 12,
													"align": "center", "justify": "start", "height": 30,
												},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "agent.slash_insert", Args: []any{"item:trigger"}},
												},
												Children: []uidesc.DescNode{
													{
														Type: uidesc.TypeText,
														ID:   "agent-slash-command-trigger",
														Props: map[string]any{
															"text": "", "color": agentAccent, "fontSize": 12, "bold": true,
															"width": 200, "shrink": 0, "minWidth": 0, "singleLine": true,
														},
														Bind: map[string]string{"text": "item:trigger", "color": "signal:theme.accent"},
													},
													{
														Type: uidesc.TypeText,
														ID:   "agent-slash-command-desc",
														Props: map[string]any{
															"text": "", "color": agentTextMuted, "fontSize": 12,
															"flex": 1, "minWidth": 0, "singleLine": true,
														},
														Bind: map[string]string{"text": "item:description", "color": "signal:theme.muted"},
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
