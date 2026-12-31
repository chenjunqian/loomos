package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

const (
	piInstallActiveSignal  = "pi.install.active"
	piInstallBusySignal    = "pi.install.busy"
	piInstallCanSignal     = "pi.install.can_install"
	piInstallMessageSignal = "pi.install.message"
	piInstallDetailSignal  = "pi.install.detail"
)

// Init registers the native Pi Coding Agent adapter. It speaks pi --mode rpc
// directly over a host-managed JSONL subprocess, so every pi feature exposed
// by the RPC protocol (streaming, steering/follow-up queues, models, thinking
// levels, compaction, retries, session tools, extension UI) can be bridged
// without an intermediate ACP translation layer.
//
// All adapter callbacks are intentionally non-blocking: the host serializes
// plugin callbacks behind one guard lock, so waiting for a process response
// inside a callback would deadlock with the stdout OnLines handler. Commands
// are written immediately and responses are correlated by request id inside
// handleMessage.
func Init(api pluginapi.HostAPI) error {
	active, _, err := api.Signal(piInstallActiveSignal, false)
	if err != nil {
		return err
	}
	busy, _, err := api.Signal(piInstallBusySignal, false)
	if err != nil {
		return err
	}
	canInstall, _, err := api.Signal(piInstallCanSignal, true)
	if err != nil {
		return err
	}
	message, _, err := api.Signal(piInstallMessageSignal, "")
	if err != nil {
		return err
	}
	detail, _, err := api.Signal(piInstallDetailSignal, "")
	if err != nil {
		return err
	}
	settingsRows, _, err := api.Signal(piSettingsRowsSignal, []any{})
	if err != nil {
		return err
	}
	settingsMessage, _, err := api.Signal(piSettingsMessageSignal, "")
	if err != nil {
		return err
	}
	adapter := &piAdapter{
		api:      api,
		sessions: map[string]*piSession{},
		settings: newPiSettingsState(settingsRows, settingsMessage),
	}
	adapter.refreshPiSettings()
	state := &piInstallState{
		api:        api,
		active:     active,
		busy:       busy,
		canInstall: canInstall,
		message:    message,
		detail:     detail,
		adapter:    adapter,
	}
	api.Command("pi.install", func(ctx context.Context, args []any) (any, error) {
		return state.install()
	})
	api.Command("pi.refresh_settings_env", func(ctx context.Context, args []any) (any, error) {
		state.adapter.refreshSettingsEnv()
		return nil, nil
	})
	// Common Pi settings are exposed to the settings UI and to third-party
	// plugins through commands. A plugin can customize the Agent settings tab
	// with the settings.agent slot, intercept writes with WrapCommand, or react
	// to pi.settings.changed events.
	api.Command("pi.settings.get", func(ctx context.Context, args []any) (any, error) {
		return state.adapter.refreshPiSettings(), nil
	})
	api.Command("pi.settings.set", func(ctx context.Context, args []any) (any, error) {
		return state.adapter.setPiSettingArgs(args)
	})
	api.Command("pi.settings.refresh", func(ctx context.Context, args []any) (any, error) {
		return state.adapter.refreshPiSettings(), nil
	})
	api.Command("pi.settings.schema", func(ctx context.Context, args []any) (any, error) {
		return state.adapter.piSettingsSchema(), nil
	})
	api.On("settings.providers.changed", func(payload any) {
		// Dispatch asynchronously so querying settings.runtime.env never
		// deadlocks against the settings plugin's callGuard lock.
		state.adapter.scheduleSettingsRefresh()
	})
	api.On("settings.opened", func(payload any) {
		state.adapter.refreshPiSettings()
	})
	api.On("settings.tab.changed", func(payload any) {
		if tab, _ := payload.(string); tab == "agent" {
			state.adapter.refreshPiSettings()
		}
	})
	api.Slot("chat.empty", pluginapi.SlotAppend, 10, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{piInstallBanner()}, nil
	})
	api.Slot("settings.agent", pluginapi.SlotAppend, 10, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{state.adapter.settingsCard()}, nil
	})
	// Only expose the adapter when the pi CLI is actually installed; otherwise
	// show an install banner that can install the latest pi on demand.
	state.detect()
	return nil
}

func piCommand() string {
	if cmd := strings.TrimSpace(os.Getenv("LOOMOS_PI_COMMAND")); cmd != "" {
		return cmd
	}
	return "pi"
}

func piAdapterDescriptor(values map[string]string) pluginapi.AgentAdapterDescriptor {
	return pluginapi.AgentAdapterDescriptor{
		ID:          "pi",
		DisplayName: "Pi Coding Agent",
		Description: "Native Pi Coding Agent adapter using pi --mode rpc.",
		Capabilities: pluginapi.AgentCapabilities{
			Streaming:    true,
			Resume:       true,
			Cancel:       true,
			Options:      true,
			Interactions: true,
			Steering:     true,
			Fork:         true,
		},
		Options: defaultOptions(),
	}
}

// piInstallState tracks on-demand installation of the latest Pi Coding Agent.
type piInstallState struct {
	api        pluginapi.HostAPI
	active     pluginapi.Signal
	busy       pluginapi.Signal
	canInstall pluginapi.Signal
	message    pluginapi.Signal
	detail     pluginapi.Signal
	adapter    *piAdapter
	registered bool
	installing bool
	output     []string

	// proc and timer are touched by a timeout goroutine, so they are
	// protected separately from the guarded plugin callbacks.
	mu    sync.Mutex
	proc  pluginapi.ManagedProcess
	timer *time.Timer
}

func (s *piInstallState) detect() {
	if resolvePiPath() != "" {
		s.activateAdapter()
		s.active.Set(false)
		s.busy.Set(false)
		s.message.Set("")
		s.detail.Set("")
		return
	}
	if strings.TrimSpace(os.Getenv("LOOMOS_PI_COMMAND")) != "" {
		// An explicit command override is authoritative; installing a
		// different pi build would not satisfy it.
		s.canInstall.Set(false)
		s.message.Set("Configured LOOMOS_PI_COMMAND was not found.")
		s.detail.Set("Point LOOMOS_PI_COMMAND at an existing pi executable, or unset it to install the latest Pi Coding Agent. Configured: " + piCommand())
	} else {
		s.canInstall.Set(true)
		s.message.Set("Pi Coding Agent is not installed.")
		s.detail.Set("Install the latest Pi Coding Agent to enable the Pi backend.")
	}
	s.active.Set(true)
	s.busy.Set(false)
}

func (s *piInstallState) activateAdapter() {
	if s.registered || resolvePiPath() == "" {
		return
	}
	s.registered = true
	s.api.AgentAdapter(piAdapterDescriptor(s.adapter.settingValues()), s.adapter)
	s.api.AgentControl("pi", s.adapter)
}

func (s *piInstallState) install() (any, error) {
	if resolvePiPath() != "" {
		s.detect()
		return "ready", nil
	}
	if strings.TrimSpace(os.Getenv("LOOMOS_PI_COMMAND")) != "" {
		s.detect()
		return "unavailable", nil
	}
	if s.installing {
		return "installing", nil
	}
	if missing := missingPiPrerequisite(); missing != "" {
		s.active.Set(true)
		s.busy.Set(false)
		s.canInstall.Set(true)
		s.message.Set("Cannot install Pi Coding Agent: " + missing + " not found.")
		s.detail.Set("Install Node.js 22.19 or newer and npm, then click Install Pi Coding Agent again.")
		return "prerequisite_missing", nil
	}
	s.installing = true
	s.output = nil
	s.active.Set(true)
	s.busy.Set(true)
	s.canInstall.Set(true)
	s.message.Set("Installing Pi Coding Agent (latest)...")
	s.detail.Set("")
	command, args := piInstallCommand()
	proc, err := s.api.SpawnProcess(pluginapi.ProcessSpec{
		Command:         command,
		Args:            args,
		DetachTerminal:  true,
		FlushIntervalMS: 100,
		MaxBatchLines:   32,
		MaxBatchBytes:   8 * 1024,
		MaxLineBytes:    1024 * 1024,
		OnLines: func(lines []string) {
			s.appendOutput(lines)
		},
		OnStderrLines: func(lines []string) {
			s.appendOutput(lines)
		},
		OnExit: func(code int, err error) {
			s.finishInstall(code, err)
		},
	})
	if err != nil {
		s.finishInstall(1, err)
		return nil, err
	}
	s.mu.Lock()
	s.proc = proc
	s.timer = time.AfterFunc(20*time.Minute, func() {
		s.mu.Lock()
		p := s.proc
		s.mu.Unlock()
		if p != nil {
			_ = p.Close()
		}
	})
	s.mu.Unlock()
	return "installing", nil
}

func (s *piInstallState) appendOutput(lines []string) {
	last := ""
	for _, raw := range lines {
		line := cleanInstallerLine(raw)
		if line == "" {
			continue
		}
		s.output = append(s.output, line)
		if len(s.output) > 24 {
			s.output = s.output[len(s.output)-24:]
		}
		last = line
	}
	if last != "" {
		s.detail.Set(shortenText(last, 240))
	}
}

func (s *piInstallState) finishInstall(code int, cause error) {
	s.installing = false
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.proc = nil
	s.mu.Unlock()
	if code == 0 && resolvePiPath() != "" {
		s.activateAdapter()
		s.active.Set(false)
		s.busy.Set(false)
		s.message.Set("Pi Coding Agent installed.")
		s.detail.Set("")
		s.api.Logger().Info("pi coding agent installed", map[string]any{"path": resolvePiPath()})
		return
	}
	s.active.Set(true)
	s.busy.Set(false)
	s.canInstall.Set(true)
	if code == 0 {
		s.message.Set("Pi Coding Agent installed but was not found.")
	} else {
		s.message.Set("Pi Coding Agent installation failed.")
	}
	detail := strings.Join(s.output, "\n")
	if cause != nil {
		if detail != "" {
			detail = detail + "\n" + cause.Error()
		} else {
			detail = cause.Error()
		}
	}
	if strings.TrimSpace(detail) == "" {
		detail = "The installer exited with code " + strconv.Itoa(code) + "."
	}
	s.detail.Set(shortenText(detail, 1200))
	fields := map[string]any{"exit_code": code}
	if cause != nil {
		fields["error"] = cause.Error()
	}
	s.api.Logger().Warn("pi coding agent install failed", fields)
}

func missingPiPrerequisite() string {
	if lookPath("node") == "" {
		return "Node.js"
	}
	if lookPath("npm") == "" {
		return "npm"
	}
	return ""
}

// piInstallCommand downloads the official installer to a temporary file and
// runs it, so a failed download is never masked by a successful empty shell.
func piInstallCommand() (string, []string) {
	if runtime.GOOS == "windows" {
		ps := `$ErrorActionPreference='Stop'; ` +
			`try { $src = (Invoke-WebRequest -UseBasicParsing -Uri 'https://pi.dev/install.ps1' -TimeoutSec 120).Content; Invoke-Expression $src } ` +
			`catch { Write-Error $_; exit 1 }`
		return "powershell", []string{"-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", ps}
	}
	script := `tmp="$(mktemp 2>/dev/null || printf '/tmp/pi-install.%s' "$$")"; ` +
		`if command -v curl >/dev/null 2>&1; then curl -fsSL --connect-timeout 30 --max-time 600 -o "$tmp" https://pi.dev/install.sh || { rm -f "$tmp"; exit 1; }; ` +
		`elif command -v wget >/dev/null 2>&1; then wget -T 30 -t 2 -qO "$tmp" https://pi.dev/install.sh || { rm -f "$tmp"; exit 1; }; ` +
		`else printf 'curl or wget is required to install Pi Coding Agent\n' >&2; exit 1; fi; ` +
		`sh "$tmp"; rc=$?; rm -f "$tmp"; exit $rc`
	return "sh", []string{"-c", script}
}

const (
	piSettingsPanelBg = "#242424"
	piSettingsCardBg  = "#262626"
	piSettingsBorder  = "#383838"
	piSettingsText    = "#ececec"
	piSettingsMuted   = "#8f8f8f"
	piSettingsHoverBg = "#2d2d2d"
)

func (a *piAdapter) settingsCard() uidesc.DescNode {
	if a != nil {
		a.refreshPiSettings()
	}
	desc := "Common Pi settings shared by every Pi session. Changes are saved to Pi's settings.json and applied to running sessions."
	if path := piSettingsFilePath(); path != "" {
		desc += " File: " + path
	}
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "pi-agent-settings",
		Props: map[string]any{"gap": 10},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "pi-agent-settings-header",
				Props: map[string]any{"bg": piSettingsPanelBg, "padding": 14, "gap": 4, "radius": 12, "border": 1, "borderColor": piSettingsBorder},
				Children: []uidesc.DescNode{
					{Type: uidesc.TypeText, ID: "pi-agent-settings-title", Props: map[string]any{"text": "Pi Coding Agent", "color": piSettingsText, "fontSize": 14, "bold": true}},
					{Type: uidesc.TypeText, ID: "pi-agent-settings-desc", Props: map[string]any{"text": desc, "color": piSettingsMuted, "fontSize": 11}},
					{
						Type: uidesc.TypeShow,
						ID:   "pi-agent-settings-message-show",
						Bind: map[string]string{"when": "signal:" + piSettingsMessageSignal},
						Children: []uidesc.DescNode{
							{Type: uidesc.TypeText, ID: "pi-agent-settings-message", Props: map[string]any{"text": "", "color": piSettingsMuted, "fontSize": 11}, Bind: map[string]string{"text": "signal:" + piSettingsMessageSignal}},
						},
					},
				},
			},
			{
				Type: uidesc.TypeFor,
				ID:   "pi-agent-settings-rows",
				Bind: map[string]string{"items": "signal:" + piSettingsRowsSignal},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "pi-agent-setting-row",
						Props: map[string]any{"bg": piSettingsCardBg, "padding": []int{10, 12}, "gap": 8, "radius": 10, "border": 1, "borderColor": piSettingsBorder},
						Children: []uidesc.DescNode{
							{Type: uidesc.TypeText, ID: "pi-agent-setting-label", Props: map[string]any{"text": "", "color": piSettingsText, "fontSize": 13, "bold": true}, Bind: map[string]string{"text": "item:label"}},
							{Type: uidesc.TypeText, ID: "pi-agent-setting-description", Props: map[string]any{"text": "", "color": piSettingsMuted, "fontSize": 11}, Bind: map[string]string{"text": "item:description"}},
							{
								Type:  uidesc.TypeRow,
								ID:    "pi-agent-setting-choices",
								Props: map[string]any{"gap": 6, "align": "center"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeFor,
										ID:   "pi-agent-setting-choice-list",
										Bind: map[string]string{"items": "item:choices"},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeButton,
												ID:    "pi-agent-setting-choice",
												Props: map[string]any{"text": "", "label": "", "plain": true, "hoverBg": piSettingsHoverBg, "padding": []int{6, 9}, "radius": 7, "fontSize": 12, "gap": 0, "align": "center", "justify": "center"},
												Bind:  map[string]string{"text": "item:label", "label": "item:label", "bg": "item:bg", "color": "item:color"},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "pi.settings.set", Args: []any{"item:key", "item:value"}},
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

func piInstallBanner() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "pi-install-banner-show",
		Bind: map[string]string{"when": "signal:pi.install.active"},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeColumn,
				ID:   "pi-install-banner",
				Props: map[string]any{
					"gap": 6, "padding": []int{10, 12}, "radius": 10, "border": 1,
					"bg": "#2a2a2a", "borderColor": "#3a3a3a",
				},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "pi-install-banner-message",
						Props: map[string]any{"text": "", "fontSize": 13, "color": "#e5e5e5"},
						Bind:  map[string]string{"text": "signal:pi.install.message"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "pi-install-banner-detail",
						Props: map[string]any{"text": "", "fontSize": 11, "color": "#8a8a8a"},
						Bind:  map[string]string{"text": "signal:pi.install.detail"},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "pi-install-banner-action-show",
						Bind: map[string]string{"when": "and:signal:pi.install.can_install|not:signal:pi.install.busy"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeButton,
								ID:   "pi-install-banner-install",
								Props: map[string]any{
									"text": "Install Pi Coding Agent", "label": "Install Pi Coding Agent",
									"bg": "#4d6bfe", "color": "#ffffff", "hoverBg": "#5a78ff",
									"padding": []int{7, 12}, "radius": 8, "fontSize": 12, "align": "start",
								},
								On: map[string]uidesc.CommandRef{
									"click": {Command: "pi.install"},
								},
							},
						},
					},
				},
			},
		},
	}
}

func cleanInstallerLine(line string) string {
	line = strings.ReplaceAll(line, "\r", "\n")
	if idx := strings.LastIndex(line, "\n"); idx >= 0 {
		line = line[idx+1:]
	}
	line = strings.TrimSpace(line)
	if !strings.Contains(line, "\x1b") {
		return line
	}
	var b strings.Builder
	esc := false
	for _, r := range line {
		if esc {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				esc = false
			}
			continue
		}
		if r == 0x1b {
			esc = true
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

func shortenText(text string, max int) string {
	text = strings.TrimSpace(text)
	if len(text) <= max {
		return text
	}
	if max <= 3 {
		return text[:max]
	}
	return text[:max-3] + "..."
}

func defaultOptionsFor(values map[string]string) []pluginapi.AgentOption {
	get := func(id string) string {
		if v := strings.TrimSpace(values[id]); v != "" {
			return v
		}
		for _, spec := range piSettingSpecs {
			if spec.ID == id {
				return spec.Default
			}
		}
		return ""
	}
	return []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: "default", Category: "model"},
		{ID: "thinking", Label: "Thinking", Value: "medium", Choices: []string{"off", "minimal", "low", "medium", "high"}, Category: "thinking"},
		{ID: piSettingSteering, Label: "Steering mode", Value: get(piSettingSteering), Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: piSettingFollowUp, Label: "Follow-up mode", Value: get(piSettingFollowUp), Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: piSettingAutoCompact, Label: "Auto compact", Value: get(piSettingAutoCompact), Choices: []string{"true", "false"}, Category: "mode"},
		{ID: piSettingAutoRetry, Label: "Auto retry", Value: get(piSettingAutoRetry), Choices: []string{"true", "false"}, Category: "mode"},
	}
}

func defaultOptions() []pluginapi.AgentOption {
	return defaultOptionsFor(nil)
}

const (
	piSettingSteering    = "steering_mode"
	piSettingFollowUp    = "follow_up_mode"
	piSettingAutoCompact = "auto_compaction"
	piSettingAutoRetry   = "auto_retry"

	piSettingsRowsSignal    = "pi.settings.rows"
	piSettingsMessageSignal = "pi.settings.message"
)

type piSettingChoice struct {
	Value string
	Label string
}

type piSettingSpec struct {
	ID          string
	Key         string
	Aliases     []string
	Label       string
	Description string
	Default     string
	Boolean     bool
	Choices     []piSettingChoice
}

var piSettingSpecs = []piSettingSpec{
	{
		ID: piSettingSteering, Key: "steeringMode", Aliases: []string{"steering", "steeringMode"},
		Label: "Steering mode", Description: "How queued steering messages are delivered.",
		Default: "one-at-a-time",
		Choices: []piSettingChoice{{Value: "one-at-a-time", Label: "One at a time"}, {Value: "all", Label: "All"}},
	},
	{
		ID: piSettingFollowUp, Key: "followUpMode", Aliases: []string{"followUp", "followUpMode"},
		Label: "Follow-up mode", Description: "How queued follow-up messages are delivered.",
		Default: "one-at-a-time",
		Choices: []piSettingChoice{{Value: "one-at-a-time", Label: "One at a time"}, {Value: "all", Label: "All"}},
	},
	{
		ID: piSettingAutoCompact, Key: "compaction.enabled", Aliases: []string{"autoCompaction", "autoCompactionEnabled"},
		Label: "Auto compact", Description: "Automatically compact context when it approaches the limit.",
		Default: "true", Boolean: true,
		Choices: []piSettingChoice{{Value: "true", Label: "Enabled"}, {Value: "false", Label: "Disabled"}},
	},
	{
		ID: piSettingAutoRetry, Key: "retry.enabled", Aliases: []string{"autoRetry", "autoRetryEnabled"},
		Label: "Auto retry", Description: "Automatically retry transient model failures.",
		Default: "true", Boolean: true,
		Choices: []piSettingChoice{{Value: "true", Label: "Enabled"}, {Value: "false", Label: "Disabled"}},
	},
}

type piSettingsState struct {
	mu       sync.Mutex
	values   map[string]string
	lastRows string
	rows     pluginapi.Signal
	message  pluginapi.Signal
}

func newPiSettingsState(rows, message pluginapi.Signal) *piSettingsState {
	values := map[string]string{}
	for _, spec := range piSettingSpecs {
		values[spec.ID] = spec.Default
	}
	return &piSettingsState{values: values, rows: rows, message: message}
}

func findPiSettingSpec(name string) (piSettingSpec, bool) {
	name = strings.TrimSpace(name)
	for _, spec := range piSettingSpecs {
		if spec.ID == name || spec.Key == name {
			return spec, true
		}
		for _, alias := range spec.Aliases {
			if alias == name {
				return spec, true
			}
		}
	}
	return piSettingSpec{}, false
}

func normalizePiSettingValue(spec piSettingSpec, raw any) (string, bool) {
	if raw == nil {
		return "", false
	}
	var s string
	switch v := raw.(type) {
	case bool:
		s = strconv.FormatBool(v)
	case string:
		s = strings.TrimSpace(v)
	case float64:
		s = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		s = strings.TrimSpace(fmt.Sprint(v))
	}
	if spec.Boolean {
		switch strings.ToLower(s) {
		case "true", "1", "yes", "on", "enabled":
			s = "true"
		case "false", "0", "no", "off", "disabled":
			s = "false"
		}
	}
	for _, choice := range spec.Choices {
		if choice.Value == s {
			return s, true
		}
	}
	return "", false
}

func piSettingsNestedValue(root map[string]any, key string) (any, bool) {
	if root == nil {
		return nil, false
	}
	parts := strings.Split(strings.TrimSpace(key), ".")
	if len(parts) == 0 {
		return nil, false
	}
	var cur any = root
	for _, part := range parts {
		if part == "" {
			return nil, false
		}
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func piSettingsSetNestedValue(root map[string]any, key string, value any) {
	parts := strings.Split(strings.TrimSpace(key), ".")
	if len(parts) == 0 {
		return
	}
	cur := root
	for i := 0; i < len(parts)-1; i++ {
		part := parts[i]
		child, ok := cur[part].(map[string]any)
		if !ok {
			child = map[string]any{}
			cur[part] = child
		}
		cur = child
	}
	cur[parts[len(parts)-1]] = value
}

func piAgentDirPath() string {
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		return filepath.Clean(dir)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".pi", "agent")
	}
	return ""
}

func piSettingsFilePath() string {
	dir := piAgentDirPath()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "settings.json")
}

func readPiSettingsRoot(path string) (map[string]any, error) {
	root := map[string]any{}
	if path == "" {
		return root, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return root, nil
		}
		return nil, err
	}
	if strings.TrimSpace(string(data)) == "" {
		return root, nil
	}
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("parse Pi settings: %w", err)
	}
	if root == nil {
		root = map[string]any{}
	}
	return root, nil
}

func writePiSettingsRoot(path string, root map[string]any) error {
	if path == "" {
		return fmt.Errorf("could not resolve Pi settings path")
	}
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != "" {
		target = resolved
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	mode := os.FileMode(0o600)
	if st, statErr := os.Stat(target); statErr == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".settings-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func (s *piSettingsState) snapshotValues() map[string]string {
	if s == nil {
		return map[string]string{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out
}

func (s *piSettingsState) publish(message string, force bool) {
	if s == nil {
		return
	}
	values := s.snapshotValues()
	rows := make([]any, 0, len(piSettingSpecs))
	for _, spec := range piSettingSpecs {
		value := values[spec.ID]
		valueLabel := value
		for _, choice := range spec.Choices {
			if choice.Value == value {
				valueLabel = choice.Label
				break
			}
		}
		choices := make([]any, 0, len(spec.Choices))
		for _, choice := range spec.Choices {
			selected := choice.Value == value
			bg := "#262626"
			color := "#c9c9c9"
			if selected {
				bg = "#333333"
				color = "#ffffff"
			}
			choices = append(choices, map[string]any{
				"id":        spec.ID + "=" + choice.Value,
				"key":       spec.ID,
				"option_id": spec.ID,
				"value":     choice.Value,
				"label":     choice.Label,
				"selected":  selected,
				"bg":        bg,
				"color":     color,
			})
		}
		rows = append(rows, map[string]any{
			"id":          spec.ID,
			"key":         spec.ID,
			"label":       spec.Label,
			"description": spec.Description,
			"value":       value,
			"value_label": valueLabel,
			"choices":     choices,
		})
	}
	rowBytes, _ := json.Marshal(rows)
	rowKey := string(rowBytes)
	s.mu.Lock()
	changed := force || rowKey != s.lastRows
	if changed {
		s.lastRows = rowKey
	}
	s.mu.Unlock()
	if changed && s.rows != nil {
		s.rows.Set(rows)
	}
	if s.message != nil {
		s.message.Set(message)
	}
}

func (s *piSettingsState) load() string {
	values := map[string]string{}
	for _, spec := range piSettingSpecs {
		values[spec.ID] = spec.Default
	}
	message := ""
	root, err := readPiSettingsRoot(piSettingsFilePath())
	if err != nil {
		message = "Could not load Pi settings: " + err.Error()
	} else {
		for _, spec := range piSettingSpecs {
			if raw, ok := piSettingsNestedValue(root, spec.Key); ok {
				if v, valid := normalizePiSettingValue(spec, raw); valid {
					values[spec.ID] = v
				}
			}
		}
	}
	s.mu.Lock()
	s.values = values
	s.mu.Unlock()
	s.publish(message, true)
	return message
}

type piAdapter struct {
	api      pluginapi.HostAPI
	settings *piSettingsState
	mu       sync.Mutex
	sessions map[string]*piSession
}

func (a *piAdapter) settingValues() map[string]string {
	if a == nil || a.settings == nil {
		return map[string]string{}
	}
	return a.settings.snapshotValues()
}

func (a *piAdapter) piSettingsSnapshot() map[string]any {
	out := map[string]any{}
	for k, v := range a.settingValues() {
		out[k] = v
	}
	out["settings_path"] = piSettingsFilePath()
	return out
}

func (a *piAdapter) refreshPiSettings() map[string]any {
	if a != nil && a.settings != nil {
		a.settings.load()
	}
	return a.piSettingsSnapshot()
}

func (a *piAdapter) piSettingsSchema() []any {
	values := a.settingValues()
	out := make([]any, 0, len(piSettingSpecs))
	for _, spec := range piSettingSpecs {
		choices := make([]any, 0, len(spec.Choices))
		for _, choice := range spec.Choices {
			choices = append(choices, map[string]any{"value": choice.Value, "label": choice.Label})
		}
		out = append(out, map[string]any{
			"id":          spec.ID,
			"key":         spec.Key,
			"label":       spec.Label,
			"description": spec.Description,
			"default":     spec.Default,
			"value":       values[spec.ID],
			"choices":     choices,
		})
	}
	return out
}

func (a *piAdapter) persistPiSetting(spec piSettingSpec, value string) error {
	path := piSettingsFilePath()
	root, err := readPiSettingsRoot(path)
	if err != nil {
		return err
	}
	var stored any = value
	if spec.Boolean {
		stored = value == "true"
	}
	piSettingsSetNestedValue(root, spec.Key, stored)
	if err := writePiSettingsRoot(path, root); err != nil {
		return err
	}
	if a.settings != nil {
		a.settings.mu.Lock()
		if a.settings.values == nil {
			a.settings.values = map[string]string{}
		}
		a.settings.values[spec.ID] = value
		a.settings.mu.Unlock()
		a.settings.publish("Saved "+spec.Label, false)
	}
	if a.api != nil {
		a.api.Emit("pi.settings.changed", map[string]any{
			"id":     spec.ID,
			"key":    spec.ID,
			"value":  value,
			"values": a.piSettingsSnapshot(),
		})
	}
	return nil
}

func (a *piAdapter) persistPiSettingByID(id, rawValue string) {
	spec, ok := findPiSettingSpec(id)
	if !ok {
		return
	}
	value, valid := normalizePiSettingValue(spec, rawValue)
	if !valid {
		return
	}
	if err := a.persistPiSetting(spec, value); err != nil && a.api != nil {
		a.api.Logger().Warn("persist Pi setting failed", map[string]any{
			"setting": id,
			"error":   err.Error(),
		})
	}
}

func (a *piAdapter) setPiSetting(key string, rawValue any) (string, error) {
	spec, ok := findPiSettingSpec(key)
	if !ok {
		return "", fmt.Errorf("pi: unknown setting %q", key)
	}
	value, valid := normalizePiSettingValue(spec, rawValue)
	if !valid {
		return "", fmt.Errorf("pi: invalid value for %s", spec.ID)
	}
	if err := a.persistPiSetting(spec, value); err != nil {
		if a.settings != nil {
			a.settings.publish("Could not save Pi settings: "+err.Error(), true)
		}
		return "", err
	}
	a.applyPiSettingToSessions(spec.ID, value)
	return value, nil
}

func (a *piAdapter) setPiSettingArgs(args []any) (any, error) {
	key := ""
	var value any
	if len(args) > 0 {
		if m, ok := args[0].(map[string]any); ok {
			key = firstString(m, "key", "id", "option_id", "setting")
			if v, ok := m["value"]; ok {
				value = v
			}
		} else {
			key, _ = args[0].(string)
			if len(args) > 1 {
				value = args[1]
			}
		}
	}
	if strings.TrimSpace(key) == "" {
		return nil, fmt.Errorf("pi.settings.set requires [key, value]")
	}
	valueResult, err := a.setPiSetting(key, value)
	if err != nil {
		return nil, err
	}
	return valueResult, nil
}

func (a *piAdapter) applyPiSettingToSessions(optionID, value string) {
	a.mu.Lock()
	sessions := make([]*piSession, 0, len(a.sessions))
	for _, sess := range a.sessions {
		sessions = append(sessions, sess)
	}
	a.mu.Unlock()
	for _, sess := range sessions {
		sess.mu.Lock()
		if sess.opts == nil {
			sess.opts = map[string]string{}
		}
		sess.opts[optionID] = value
		closed := sess.closed
		hasProc := sess.proc != nil
		options := sess.optionsLocked()
		sink := sess.sink
		sess.mu.Unlock()
		if closed {
			continue
		}
		if hasProc {
			switch optionID {
			case piSettingSteering:
				_ = a.request(sess, "set_steering_mode", map[string]any{"type": "set_steering_mode", "mode": value})
			case piSettingFollowUp:
				_ = a.request(sess, "set_follow_up_mode", map[string]any{"type": "set_follow_up_mode", "mode": value})
			case piSettingAutoCompact:
				_ = a.request(sess, "set_auto_compaction", map[string]any{"type": "set_auto_compaction", "enabled": value == "true"})
			case piSettingAutoRetry:
				_ = a.request(sess, "set_auto_retry", map[string]any{"type": "set_auto_retry", "enabled": value == "true"})
			}
		}
		if sink != nil {
			sink.UpdateOptions(sess.id, options)
		}
	}
}

func (a *piAdapter) seedSessionOptions(initial map[string]string) map[string]string {
	out := copyStringMap(initial)
	values := a.settingValues()
	for _, spec := range piSettingSpecs {
		if strings.TrimSpace(out[spec.ID]) == "" {
			if v := strings.TrimSpace(values[spec.ID]); v != "" {
				out[spec.ID] = v
			}
		}
	}
	return out
}

type piSession struct {
	id  string
	cwd string

	mu     sync.Mutex
	path   string
	proc   pluginapi.ManagedProcess
	sink   pluginapi.AgentStreamSink
	opts   map[string]string
	models []map[string]any

	running      bool
	closed       bool
	procGen      int64
	turnID       string
	nextReq      int64
	pending      map[string]string
	msgSeq       int
	streamed     map[string]bool
	toolText     map[string]string
	interactions map[string]string
	bashCalls    map[string]string
	thinkLevels  []string
	stderr       []string
}

func newPiSession(id, cwd, path string, sink pluginapi.AgentStreamSink, opts map[string]string) *piSession {
	return &piSession{
		id:           id,
		cwd:          cwd,
		path:         path,
		sink:         sink,
		opts:         copyStringMap(opts),
		pending:      map[string]string{},
		streamed:     map[string]bool{},
		toolText:     map[string]string{},
		interactions: map[string]string{},
		bashCalls:    map[string]string{},
		thinkLevels:  []string{"off", "minimal", "low", "medium", "high"},
	}
}

func (a *piAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	command := piCommand()
	path := resolvePiPath()
	if path == "" {
		return pluginapi.AgentProbeResult{Available: false, Detail: command + " not found in PATH"}, nil
	}
	return pluginapi.AgentProbeResult{Available: true, Detail: path}, nil
}

func (a *piAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	a.mu.Lock()
	existing := a.sessions[req.SessionID]
	a.mu.Unlock()
	if existing != nil {
		existing.mu.Lock()
		alive := existing.proc != nil
		existing.sink = req.Sink
		existing.cwd = req.CWD
		if path, _ := req.BackendRef["session_path"].(string); path != "" {
			existing.path = path
		}
		opts := existing.optionsLocked()
		path := existing.path
		existing.mu.Unlock()
		if alive {
			return pluginapi.AgentOpenResult{
				BackendRef: map[string]any{"session_path": path},
				Options:    opts,
			}, nil
		}
	}

	sessionPath := ""
	if req.BackendRef != nil {
		sessionPath, _ = req.BackendRef["session_path"].(string)
	}
	if strings.TrimSpace(sessionPath) == "" {
		sessionPath = defaultSessionPath(req.SessionID)
	}
	if dir := parentDir(sessionPath); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	if st, statErr := os.Stat(sessionPath); statErr != nil || st.Size() == 0 {
		// pi expects an existing session file to start with a session header;
		// seed a valid v3 header so opening a fresh loomos session path works.
		header := map[string]any{
			"type":      "session",
			"version":   3,
			"id":        sessionFileID(req.SessionID),
			"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
			"cwd":       req.CWD,
		}
		if data, err := json.Marshal(header); err == nil {
			_ = os.WriteFile(sessionPath, append(data, '\n'), 0o600)
		}
	}

	sess := newPiSession(req.SessionID, req.CWD, sessionPath, req.Sink, a.seedSessionOptions(req.Options))
	a.mu.Lock()
	a.sessions[req.SessionID] = sess
	a.mu.Unlock()

	if err := a.spawnSessionProc(sess, req.Options); err != nil {
		a.mu.Lock()
		delete(a.sessions, req.SessionID)
		a.mu.Unlock()
		return pluginapi.AgentOpenResult{}, err
	}

	return pluginapi.AgentOpenResult{
		BackendRef: map[string]any{"session_path": sessionPath},
		Options:    sess.optionsLocked(),
	}, nil
}

func (a *piAdapter) spawnSessionProc(sess *piSession, initialOpts map[string]string) error {
	sess.mu.Lock()
	sessionPath := sess.path
	cwd := sess.cwd
	sess.procGen++
	myGen := sess.procGen
	sess.mu.Unlock()

	args := []string{"--mode", "rpc"}
	if sessionPath != "" {
		args = append(args, "--session", sessionPath)
	}
	if initialOpts != nil {
		if model := strings.TrimSpace(initialOpts["model"]); model != "" && model != "default" {
			args = append(args, "--model", model)
		}
		if thinking := strings.TrimSpace(initialOpts["thinking"]); thinking != "" {
			args = append(args, "--thinking", thinking)
		}
	}

	env, customProviders := a.loadSettingsRuntimeEnv()
	if extPath := writeCustomProvidersExtension(customProviders); extPath != "" {
		args = append(args, "-e", extPath)
	}

	proc, err := a.api.SpawnProcess(pluginapi.ProcessSpec{
		Command:         piExecutablePath(),
		Args:            args,
		CWD:             cwd,
		Env:             env,
		FlushIntervalMS: 10,
		MaxBatchLines:   64,
		MaxBatchBytes:   64 * 1024,
		MaxLineBytes:    16 * 1024 * 1024,
		OnLines: func(lines []string) {
			sess.mu.Lock()
			stale := sess.closed || sess.procGen != myGen
			sess.mu.Unlock()
			if stale {
				return
			}
			a.handleLines(sess, lines)
		},
		OnStderrLines: func(lines []string) {
			sess.mu.Lock()
			if sess.closed || sess.procGen != myGen {
				sess.mu.Unlock()
				return
			}
			for _, line := range lines {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				sess.stderr = append(sess.stderr, line)
				if len(sess.stderr) > 20 {
					sess.stderr = sess.stderr[len(sess.stderr)-20:]
				}
			}
			sess.mu.Unlock()
		},
		OnExit: func(code int, err error) {
			sess.mu.Lock()
			stale := sess.closed || sess.procGen != myGen
			sess.mu.Unlock()
			if stale {
				return
			}
			a.handleExit(sess, code, err)
		},
	})
	if err != nil {
		return err
	}
	sess.mu.Lock()
	if sess.closed || sess.procGen != myGen {
		sess.mu.Unlock()
		_ = proc.Close()
		return nil
	}
	sess.proc = proc
	sess.mu.Unlock()

	// Best-effort initial synchronization. These commands are asynchronous:
	// responses update options, session metadata and slash commands later.
	a.request(sess, "get_state", nil)
	a.request(sess, "get_available_models", nil)
	a.request(sess, "get_available_thinking_levels", nil)
	a.request(sess, "get_commands", nil)
	return nil
}

func (a *piAdapter) scheduleSettingsRefresh() {
	go func() {
		_, _ = a.api.ExecCommand(context.Background(), "pi.refresh_settings_env", nil)
	}()
}

func (a *piAdapter) refreshSettingsEnv() {
	a.mu.Lock()
	sessions := make([]*piSession, 0, len(a.sessions))
	for _, s := range a.sessions {
		sessions = append(sessions, s)
	}
	a.mu.Unlock()
	for _, sess := range sessions {
		sess.mu.Lock()
		if sess.closed || sess.running || sess.proc == nil {
			sess.mu.Unlock()
			continue
		}
		sess.procGen++
		oldProc := sess.proc
		sess.proc = nil
		sess.pending = map[string]string{}
		opts := copyStringMap(sess.opts)
		sess.mu.Unlock()
		_ = oldProc.Close()
		if err := a.spawnSessionProc(sess, opts); err != nil {
			a.api.Logger().Warn("pi respawn after settings change failed", map[string]any{
				"session": sess.id,
				"error":   err.Error(),
			})
		}
	}
}

func (a *piAdapter) loadSettingsRuntimeEnv() ([]string, []map[string]any) {
	raw, err := a.api.ExecCommand(context.Background(), "settings.runtime.env", nil)
	if err != nil || raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, nil
	}
	var env []string
	if envRaw, ok := m["env"].([]any); ok {
		for _, item := range envRaw {
			if s, ok := item.(string); ok && strings.Contains(s, "=") {
				env = append(env, s)
			}
		}
	}
	var custom []map[string]any
	if customRaw, ok := m["custom_providers"].([]any); ok {
		for _, item := range customRaw {
			if cm, ok := item.(map[string]any); ok {
				custom = append(custom, cm)
			}
		}
	}
	return env, custom
}

func loomosHomeDir() string {
	home := strings.TrimSpace(os.Getenv("LOOMOS_HOME"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h + "/.loomos"
		} else {
			home = "/tmp/loomos"
		}
	}
	return strings.TrimRight(home, "/")
}

func piAPIName(protocol string) string {
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "anthropic":
		return "anthropic-messages"
	case "gemini":
		return "google-generative-ai"
	default:
		return "openai-completions"
	}
}

// writeCustomProvidersExtension writes a small Pi extension that registers
// non-built-in providers configured in loomos Settings. It NEVER contains raw
// secrets—only "$ENV_VAR" references resolved from the subprocess environment.
func writeCustomProvidersExtension(customProviders []map[string]any) string {
	if len(customProviders) == 0 {
		return ""
	}
	type extModel struct {
		Type          string         `json:"type"`
		ID            string         `json:"id"`
		Name          string         `json:"name"`
		Reasoning     bool           `json:"reasoning"`
		Input         []string       `json:"input"`
		Cost          map[string]any `json:"cost"`
		ContextWindow int            `json:"contextWindow"`
		MaxTokens     int            `json:"maxTokens"`
	}
	type extProvider struct {
		Name    string     `json:"name"`
		BaseURL string     `json:"baseUrl"`
		APIKey  string     `json:"apiKey"`
		API     string     `json:"api"`
		Models  []extModel `json:"models"`
	}
	var b strings.Builder
	b.WriteString("// Auto-generated by loomos adapter-pi. Contains no secrets.\n")
	b.WriteString("export default function (pi) {\n")
	wrote := 0
	for _, p := range customProviders {
		id := strings.TrimSpace(stringValue(p["id"]))
		baseURL := strings.TrimSpace(stringValue(p["base_url"]))
		envVar := strings.TrimSpace(stringValue(p["env_var"]))
		if id == "" || baseURL == "" || envVar == "" {
			continue
		}
		var models []extModel
		if rawModels, ok := p["models"].([]any); ok {
			for _, rm := range rawModels {
				mid := strings.TrimSpace(stringValue(rm))
				if mid == "" {
					continue
				}
				models = append(models, extModel{
					Type:          "chat",
					ID:            mid,
					Name:          mid,
					Reasoning:     true,
					Input:         []string{"text"},
					Cost:          map[string]any{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
					ContextWindow: 128000,
					MaxTokens:     16384,
				})
			}
		}
		if len(models) == 0 {
			continue
		}
		name := strings.TrimSpace(stringValue(p["name"]))
		if name == "" {
			name = id
		}
		cfg := extProvider{
			Name:    name,
			BaseURL: baseURL,
			APIKey:  "$" + envVar,
			API:     piAPIName(stringValue(p["protocol"])),
			Models:  models,
		}
		idJSON, err1 := json.Marshal(id)
		cfgJSON, err2 := json.MarshalIndent(cfg, "  ", "  ")
		if err1 != nil || err2 != nil {
			continue
		}
		b.WriteString("  pi.registerProvider(")
		b.Write(idJSON)
		b.WriteString(", ")
		b.Write(cfgJSON)
		b.WriteString(");\n")
		wrote++
	}
	b.WriteString("}\n")
	if wrote == 0 {
		return ""
	}
	dir := loomosHomeDir() + "/state/loomos/adapter-pi"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	target := dir + "/settings-providers.mjs"
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return ""
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return ""
	}
	return target
}

func (a *piAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	sess := a.session(req.SessionID)
	if sess == nil {
		return fmt.Errorf("pi session %s is not open", req.SessionID)
	}
	behavior := ""
	if req.Meta != nil {
		for _, key := range []string{"streaming_behavior", "streamingBehavior", "behavior"} {
			if s := stringValue(req.Meta[key]); s != "" {
				behavior = s
				break
			}
		}
	}
	images := []any(nil)
	if req.Meta != nil {
		if raw, ok := req.Meta["images"]; ok {
			if list, ok := raw.([]any); ok {
				images = list
			}
		}
	}

	sess.mu.Lock()
	sess.turnID = req.TurnID
	running := sess.running
	if req.Mode == "steer" || behavior == "steer" {
		sess.running = true
	}
	sess.mu.Unlock()

	if (req.Mode == "steer" || behavior == "steer") && running {
		payload := map[string]any{"type": "steer", "message": req.Text}
		if len(images) > 0 {
			payload["images"] = images
		}
		return a.request(sess, "", payload)
	}

	payload := map[string]any{"type": "prompt", "message": req.Text}
	if len(images) > 0 {
		payload["images"] = images
	}
	if running {
		if behavior == "" {
			behavior = "followUp"
		}
		payload["streamingBehavior"] = behavior
	}
	sess.mu.Lock()
	sess.running = true
	sess.mu.Unlock()
	return a.request(sess, "prompt", payload)
}

func (a *piAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	sess := a.session(sessionID)
	if sess == nil {
		return nil
	}
	return a.request(sess, "abort", map[string]any{"type": "abort"})
}

func (a *piAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	sess := a.session(reply.SessionID)
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	method, ok := sess.interactions[reply.RequestID]
	if ok {
		delete(sess.interactions, reply.RequestID)
	}
	sess.mu.Unlock()
	if !ok {
		method = "select"
	}
	payload := map[string]any{
		"type": "extension_ui_response",
		"id":   reply.RequestID,
	}
	if reply.Cancelled {
		payload["cancelled"] = true
	} else {
		switch strings.ToLower(method) {
		case "confirm":
			payload["confirmed"] = confirmValue(reply)
		case "input", "editor":
			value := reply.Text
			if value == "" {
				value = reply.OptionID
			}
			payload["value"] = value
		default:
			value := reply.OptionID
			if value == "" {
				value = reply.Text
			}
			payload["value"] = value
		}
	}
	return a.request(sess, "extension_ui_response", payload)
}

func confirmValue(reply pluginapi.AgentInteractionReply) bool {
	v := strings.ToLower(strings.TrimSpace(reply.OptionID))
	if v == "" {
		v = strings.ToLower(strings.TrimSpace(reply.Text))
	}
	switch v {
	case "true", "yes", "y", "allow", "approve", "confirm", "ok", "1":
		return true
	}
	return false
}

func (a *piAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	sess := a.session(sessionID)
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	if sess.opts == nil {
		sess.opts = map[string]string{}
	}
	sess.opts[optionID] = value
	var modelCtx map[string]any
	if optionID == "model" {
		modelCtx = sess.findModelLocked(value)
	}
	sess.mu.Unlock()

	switch optionID {
	case "model":
		if strings.TrimSpace(value) == "" || value == "default" {
			return nil
		}
		provider, modelID := splitModelChoice(value)
		if modelCtx != nil {
			if p := stringValue(modelCtx["provider"]); p != "" {
				provider = p
			}
			if id := stringValue(modelCtx["id"]); id != "" {
				modelID = id
			}
		}
		if modelID == "" {
			return fmt.Errorf("pi: invalid model option %q", value)
		}
		payload := map[string]any{"type": "set_model", "modelId": modelID}
		if provider != "" {
			payload["provider"] = provider
		}
		return a.request(sess, "set_model", payload)
	case "thinking":
		return a.request(sess, "set_thinking_level", map[string]any{"type": "set_thinking_level", "level": value})
	case piSettingSteering:
		err := a.request(sess, "set_steering_mode", map[string]any{"type": "set_steering_mode", "mode": value})
		if err == nil {
			a.persistPiSettingByID(optionID, value)
		}
		return err
	case piSettingFollowUp:
		err := a.request(sess, "set_follow_up_mode", map[string]any{"type": "set_follow_up_mode", "mode": value})
		if err == nil {
			a.persistPiSettingByID(optionID, value)
		}
		return err
	case piSettingAutoCompact:
		err := a.request(sess, "set_auto_compaction", map[string]any{"type": "set_auto_compaction", "enabled": value == "true"})
		if err == nil {
			a.persistPiSettingByID(optionID, value)
		}
		return err
	case piSettingAutoRetry:
		err := a.request(sess, "set_auto_retry", map[string]any{"type": "set_auto_retry", "enabled": value == "true"})
		if err == nil {
			a.persistPiSettingByID(optionID, value)
		}
		return err
	case "session_name":
		return a.request(sess, "set_session_name", map[string]any{"type": "set_session_name", "name": value})
	default:
		return fmt.Errorf("pi: unknown option %q", optionID)
	}
}

// Control implements optional pluginapi.AgentController actions. Results are
// delivered asynchronously through generic ext events so the UI and
// third-party plugins can render or react to pi-native capabilities.
func (a *piAdapter) Control(ctx context.Context, sessionID string, action string, args map[string]any) (any, error) {
	sess := a.session(sessionID)
	if sess == nil {
		return nil, fmt.Errorf("pi session %s is not open", sessionID)
	}
	switch action {
	case "compact":
		payload := map[string]any{"type": "compact"}
		if instr := stringValue(args["customInstructions"]); instr != "" {
			payload["customInstructions"] = instr
		}
		return nil, a.request(sess, "compact", payload)
	case "fork":
		entryID := firstString(args, "entryId", "entry_id")
		if entryID == "" {
			return nil, fmt.Errorf("pi: fork requires entryId")
		}
		return nil, a.request(sess, "fork", map[string]any{"type": "fork", "entryId": entryID})
	case "clone":
		return nil, a.request(sess, "clone", map[string]any{"type": "clone"})
	case "get_tree":
		return nil, a.request(sess, "get_tree", map[string]any{"type": "get_tree"})
	case "get_fork_messages":
		return nil, a.request(sess, "get_fork_messages", map[string]any{"type": "get_fork_messages"})
	case "get_entries":
		payload := map[string]any{"type": "get_entries"}
		if since := stringValue(args["since"]); since != "" {
			payload["since"] = since
		}
		return nil, a.request(sess, "get_entries", payload)
	case "get_commands":
		return nil, a.request(sess, "get_commands", map[string]any{"type": "get_commands"})
	case "get_session_stats":
		return nil, a.request(sess, "get_session_stats", map[string]any{"type": "get_session_stats"})
	case "get_state":
		return nil, a.request(sess, "get_state", map[string]any{"type": "get_state"})
	case "get_last_assistant_text":
		return nil, a.request(sess, "get_last_assistant_text", map[string]any{"type": "get_last_assistant_text"})
	case "export_html":
		payload := map[string]any{"type": "export_html"}
		if out := stringValue(args["outputPath"]); out != "" {
			payload["outputPath"] = out
		}
		return nil, a.request(sess, "export_html", payload)
	case "export":
		out := firstString(args, "outputPath", "path")
		if strings.HasSuffix(strings.ToLower(strings.TrimSpace(out)), ".jsonl") {
			sess.mu.Lock()
			src := sess.path
			cwd := sess.cwd
			sess.mu.Unlock()
			if strings.TrimSpace(src) == "" {
				return nil, fmt.Errorf("pi: session file is not available")
			}
			out = strings.TrimSpace(out)
			if !filepath.IsAbs(out) {
				out = filepath.Join(cwd, out)
			}
			data, err := os.ReadFile(src)
			if err != nil {
				return nil, err
			}
			if dir := filepath.Dir(out); dir != "" && dir != "." {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, err
				}
			}
			tmp := out + ".tmp"
			if err := os.WriteFile(tmp, data, 0o600); err != nil {
				return nil, err
			}
			if err := os.Rename(tmp, out); err != nil {
				_ = os.Remove(tmp)
				return nil, err
			}
			a.emitExt(sess, "ext.pi.export", map[string]any{
				"title":  "Exported JSONL",
				"detail": out,
				"inline": true,
			})
			return nil, nil
		}
		payload := map[string]any{"type": "export_html"}
		if out != "" {
			payload["outputPath"] = out
		}
		return nil, a.request(sess, "export_html", payload)
	case "clear_queue":
		return nil, a.request(sess, "clear_queue", map[string]any{"type": "clear_queue"})
	case "abort_retry":
		return nil, a.request(sess, "abort_retry", map[string]any{"type": "abort_retry"})
	case "abort_bash":
		return nil, a.request(sess, "abort_bash", map[string]any{"type": "abort_bash"})
	case "set_auto_retry":
		return nil, a.request(sess, "set_auto_retry", map[string]any{"type": "set_auto_retry", "enabled": boolValue(args["enabled"])})
	case "set_auto_compaction":
		return nil, a.request(sess, "set_auto_compaction", map[string]any{"type": "set_auto_compaction", "enabled": boolValue(args["enabled"])})
	case "set_session_name":
		name := firstString(args, "name", "title")
		if name == "" {
			return nil, fmt.Errorf("pi: set_session_name requires name")
		}
		return nil, a.request(sess, "set_session_name", map[string]any{"type": "set_session_name", "name": name})
	case "bash":
		command := stringValue(args["command"])
		if strings.TrimSpace(command) == "" {
			return nil, fmt.Errorf("pi: bash requires command")
		}
		id := a.nextRequestID(sess)
		callID := "bash:" + id
		payload := map[string]any{"id": id, "type": "bash", "command": command}
		if exclude, ok := args["excludeFromContext"].(bool); ok && exclude {
			payload["excludeFromContext"] = true
		}
		sess.mu.Lock()
		sess.pending[id] = "bash"
		sess.bashCalls[id] = callID
		sess.mu.Unlock()
		if err := a.writeJSON(sess, payload); err != nil {
			sess.mu.Lock()
			delete(sess.pending, id)
			delete(sess.bashCalls, id)
			sess.mu.Unlock()
			return nil, err
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call",
			BlockID: callID,
			Payload: map[string]any{
				"call_id":  callID,
				"name":     "bash",
				"category": "shell",
				"status":   "running",
				"args":     map[string]any{"command": command},
			},
		})
		return callID, nil
	default:
		return nil, fmt.Errorf("pi: unsupported control action %q", action)
	}
}

func (a *piAdapter) CloseSession(ctx context.Context, sessionID string) error {
	a.mu.Lock()
	sess := a.sessions[sessionID]
	delete(a.sessions, sessionID)
	a.mu.Unlock()
	if sess == nil {
		return nil
	}
	sess.mu.Lock()
	sess.closed = true
	sess.sink = nil
	proc := sess.proc
	sess.proc = nil
	sess.mu.Unlock()
	if proc != nil {
		return proc.Close()
	}
	return nil
}

func (a *piAdapter) session(id string) *piSession {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessions[id]
}

func (a *piAdapter) handleExit(sess *piSession, code int, err error) {
	sess.mu.Lock()
	closed := sess.closed
	sink := sess.sink
	stderr := append([]string(nil), sess.stderr...)
	sess.proc = nil
	running := sess.running
	sess.running = false
	turnID := sess.turnID
	sess.mu.Unlock()
	if closed || sink == nil {
		return
	}
	detail := fmt.Sprintf("pi process exited (%d)", code)
	if err != nil {
		detail += ": " + err.Error()
	}
	if len(stderr) > 0 {
		detail += " — " + stderr[len(stderr)-1]
	}
	sink.Emit([]pluginapi.AgentEvent{{
		Type:      "error",
		SessionID: sess.id,
		TurnID:    turnID,
		Payload:   map[string]any{"message": detail, "code": "pi_exit"},
	}})
	if running {
		sink.Emit([]pluginapi.AgentEvent{{
			Type:      "turn_done",
			SessionID: sess.id,
			TurnID:    turnID,
			Payload:   map[string]any{"reason": "exit"},
		}})
	}
}

func (a *piAdapter) nextRequestID(sess *piSession) string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	sess.nextReq++
	return "req-" + strconv.FormatInt(sess.nextReq, 10)
}

// request writes one command. When command is non-empty the response is
// correlated by request id so failures and result payloads can be mapped back
// to normalized events. It never blocks waiting for the response.
func (a *piAdapter) request(sess *piSession, command string, payload map[string]any) error {
	if payload == nil {
		payload = map[string]any{}
	}
	id := a.nextRequestID(sess)
	payload["id"] = id
	if _, ok := payload["type"]; !ok && command != "" {
		payload["type"] = command
	}
	if command != "" {
		sess.mu.Lock()
		sess.pending[id] = command
		sess.mu.Unlock()
	}
	if err := a.writeJSON(sess, payload); err != nil {
		if command != "" {
			sess.mu.Lock()
			delete(sess.pending, id)
			sess.mu.Unlock()
		}
		return err
	}
	return nil
}

func (a *piAdapter) writeJSON(sess *piSession, payload map[string]any) error {
	sess.mu.Lock()
	proc := sess.proc
	sess.mu.Unlock()
	if proc == nil {
		return fmt.Errorf("pi session %s is not running", sess.id)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return proc.WriteLine(string(data))
}

func (a *piAdapter) handleLines(sess *piSession, lines []string) {
	sess.mu.Lock()
	closed := sess.closed
	sess.mu.Unlock()
	if closed {
		return
	}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		a.handleMessage(sess, msg)
	}
}

func (a *piAdapter) handleMessage(sess *piSession, msg map[string]any) {
	typ := stringValue(msg["type"])
	switch typ {
	case "response":
		a.handleResponse(sess, msg)
		return
	case "extension_ui_request":
		a.handleExtensionUI(sess, msg)
		return
	}

	sess.mu.Lock()
	sink := sess.sink
	turnID := sess.turnID
	sess.mu.Unlock()
	if sink == nil {
		return
	}

	switch typ {
	case "agent_start":
		sess.mu.Lock()
		sess.running = true
		sess.mu.Unlock()
	case "message_start":
		if message, ok := msg["message"].(map[string]any); ok {
			if stringValue(message["role"]) == "assistant" {
				sess.mu.Lock()
				sess.msgSeq++
				sess.mu.Unlock()
			}
		}
	case "message_update":
		a.handleMessageUpdate(sess, msg, turnID)
	case "message_end":
		a.handleMessageEnd(sess, msg, turnID)
	case "tool_execution_start":
		callID := firstString(msg, "toolCallId", "tool_call_id", "callId", "id")
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call",
			TurnID:  turnID,
			BlockID: callID,
			Payload: map[string]any{
				"call_id": callID,
				"name":    firstString(msg, "toolName", "name"),
				"status":  "running",
				"args":    msg["args"],
			},
		})
	case "tool_execution_update":
		callID := firstString(msg, "toolCallId", "tool_call_id", "callId", "id")
		text := extractContentText(msg["partialResult"])
		a.emitToolUpdate(sess, callID, text, "running", "", false)
	case "tool_execution_end":
		callID := firstString(msg, "toolCallId", "tool_call_id", "callId", "id")
		text := extractContentText(msg["result"])
		status := "done"
		isError := boolValue(msg["isError"])
		if isError {
			status = "error"
		}
		diff := extractToolDiff(msg["result"])
		a.emitToolUpdate(sess, callID, text, status, diff, isError)
	case "agent_end":
		// A low-level run ended; retries, compaction or steering may follow.
		// Completion is signalled by agent_settled.
	case "agent_settled":
		sess.mu.Lock()
		sess.running = false
		sess.mu.Unlock()
		reason := "done"
		if boolValue(msg["aborted"]) {
			reason = "aborted"
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "turn_done",
			TurnID:  turnID,
			Payload: map[string]any{"reason": reason},
		})
		a.request(sess, "get_state", map[string]any{"type": "get_state"})
		a.request(sess, "get_session_stats", map[string]any{"type": "get_session_stats"})
	case "queue_update":
		a.emit(sess, pluginapi.AgentEvent{
			Type:   "queue",
			TurnID: turnID,
			Payload: map[string]any{
				"steering": msg["steering"],
				"followUp": msg["followUp"],
			},
		})
	case "thinking_level_changed":
		if level := stringValue(msg["level"]); level != "" {
			sess.mu.Lock()
			if sess.opts == nil {
				sess.opts = map[string]string{}
			}
			sess.opts["thinking"] = level
			options := sess.optionsLocked()
			sess.mu.Unlock()
			sink.UpdateOptions(sess.id, options)
		}
	case "session_info_changed":
		title := stringValue(msg["name"])
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "session_info",
			Payload: map[string]any{"title": title, "name": title},
		})
	case "compaction_start":
		title := "Compaction start"
		if reason := stringValue(msg["reason"]); reason != "" {
			title += " (" + reason + ")"
		}
		a.emitExt(sess, "ext.pi.compaction", map[string]any{
			"title":  title,
			"phase":  "start",
			"reason": msg["reason"],
		})
	case "compaction_end":
		title := "Compaction end"
		if reason := stringValue(msg["reason"]); reason != "" {
			title += " (" + reason + ")"
		}
		a.emitExt(sess, "ext.pi.compaction", map[string]any{
			"title":        title,
			"detail":       stringValue(msg["errorMessage"]),
			"phase":        "end",
			"reason":       msg["reason"],
			"result":       msg["result"],
			"aborted":      msg["aborted"],
			"willRetry":    msg["willRetry"],
			"errorMessage": msg["errorMessage"],
		})
		if result, ok := msg["result"].(map[string]any); ok {
			a.emitUsageMetrics(sess, turnID, nil, result["usage"])
		}
	case "auto_retry_start", "auto_retry_end",
		"summarization_retry_scheduled", "summarization_retry_attempt_start",
		"summarization_retry_finished":
		title := strings.ReplaceAll(typ, "_", " ")
		attempt, hasAttempt := intFromAny(msg["attempt"])
		maxAttempts, hasMax := intFromAny(msg["maxAttempts"])
		if hasAttempt && hasMax {
			title = fmt.Sprintf("%s (%d/%d)", title, attempt, maxAttempts)
		}
		a.emitExt(sess, "ext.pi.retry", map[string]any{
			"title":   title,
			"detail":  firstString(msg, "errorMessage", "finalError", "reason"),
			"event":   typ,
			"attempt": msg["attempt"], "maxAttempts": msg["maxAttempts"],
			"delayMs": msg["delayMs"], "errorMessage": msg["errorMessage"],
			"success": msg["success"], "finalError": msg["finalError"],
			"source": msg["source"], "reason": msg["reason"],
		})
	case "entry_appended":
		// Pi already emits structured message_update/message_end and
		// tool_execution_* events; skip raw JSONL entry dumps in chat history.
	case "extension_error":
		a.emit(sess, pluginapi.AgentEvent{
			Type:   "error",
			TurnID: turnID,
			Payload: map[string]any{
				"message": firstString(msg, "error", "message"),
				"code":    "pi_extension_error",
				"path":    msg["extensionPath"],
				"event":   msg["event"],
			},
		})
	case "bash_execution_update":
		id := stringValue(msg["id"])
		sess.mu.Lock()
		callID := sess.bashCalls[id]
		sess.mu.Unlock()
		if callID == "" {
			callID = "bash:" + id
		}
		delta := stringValue(msg["delta"])
		if delta != "" {
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "tool_call_update",
				BlockID: callID,
				Payload: map[string]any{
					"call_id": callID,
					"name":    "bash",
					"status":  "running",
					"output":  delta,
					"append":  true,
				},
			})
		}
	}
}

func (a *piAdapter) handleMessageUpdate(sess *piSession, msg map[string]any, turnID string) {
	update, ok := msg["assistantMessageEvent"].(map[string]any)
	if !ok {
		return
	}
	sub := stringValue(update["type"])
	idx := intValue(update["contentIndex"])
	sess.mu.Lock()
	seq := sess.msgSeq
	sink := sess.sink
	sess.mu.Unlock()
	if sink == nil {
		return
	}
	switch sub {
	case "text_delta":
		blockID := fmt.Sprintf("%s:text:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		sess.streamed[blockID] = true
		sess.mu.Unlock()
		sink.EmitTextDelta(sess.id, turnID, blockID, "assistant", stringValue(update["delta"]))
	case "text_end":
		blockID := fmt.Sprintf("%s:text:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		already := sess.streamed[blockID]
		sess.mu.Unlock()
		if !already {
			if content := stringValue(update["content"]); content != "" {
				sink.EmitTextDelta(sess.id, turnID, blockID, "assistant", content)
			}
		}
		a.emit(sess, pluginapi.AgentEvent{Type: "text_done", TurnID: turnID, BlockID: blockID})
	case "thinking_delta":
		blockID := fmt.Sprintf("%s:thought:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		sess.streamed[blockID] = true
		sess.mu.Unlock()
		sink.EmitThoughtDelta(sess.id, turnID, blockID, stringValue(update["delta"]))
	case "thinking_end":
		blockID := fmt.Sprintf("%s:thought:%d:%d", turnID, seq, idx)
		sess.mu.Lock()
		already := sess.streamed[blockID]
		sess.mu.Unlock()
		if !already {
			if content := stringValue(update["content"]); content != "" {
				sink.EmitThoughtDelta(sess.id, turnID, blockID, content)
			}
		}
		a.emit(sess, pluginapi.AgentEvent{Type: "thought_done", TurnID: turnID, BlockID: blockID})
	case "toolcall_start":
		callID := firstString(update, "id", "toolCallId")
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call",
			TurnID:  turnID,
			BlockID: callID,
			Payload: map[string]any{
				"call_id": callID,
				"name":    firstString(update, "toolName", "name"),
				"status":  "preparing",
			},
		})
	case "toolcall_end":
		if call, ok := update["toolCall"].(map[string]any); ok {
			callID := firstString(call, "id", "toolCallId")
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "tool_call_update",
				TurnID:  turnID,
				BlockID: callID,
				Payload: map[string]any{
					"call_id": callID,
					"name":    firstString(call, "name", "toolName"),
					"args":    call["arguments"],
					"status":  "preparing",
				},
			})
		}
	}
}

func (a *piAdapter) handleMessageEnd(sess *piSession, msg map[string]any, turnID string) {
	message, ok := msg["message"].(map[string]any)
	if !ok {
		return
	}
	if stringValue(message["role"]) != "assistant" {
		return
	}
	sess.mu.Lock()
	seq := sess.msgSeq
	sink := sess.sink
	sess.mu.Unlock()
	if sink == nil {
		return
	}
	// Emit any content blocks that never arrived as streaming deltas (for
	// example non-streaming providers).
	if content, ok := message["content"].([]any); ok {
		for i, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch stringValue(block["type"]) {
			case "text":
				blockID := fmt.Sprintf("%s:text:%d:%d", turnID, seq, i)
				sess.mu.Lock()
				already := sess.streamed[blockID]
				streamed := sess.streamed[blockID]
				sess.mu.Unlock()
				if !already {
					if text := stringValue(block["text"]); text != "" {
						sink.EmitTextDelta(sess.id, turnID, blockID, "assistant", text)
					}
				}
				if !streamed {
					// Mark done so the UI stops showing a streaming cursor.
				}
				a.emit(sess, pluginapi.AgentEvent{Type: "text_done", TurnID: turnID, BlockID: blockID})
			case "thinking":
				blockID := fmt.Sprintf("%s:thought:%d:%d", turnID, seq, i)
				sess.mu.Lock()
				already := sess.streamed[blockID]
				sess.mu.Unlock()
				if !already {
					if text := firstString(block, "thinking", "text"); text != "" {
						sink.EmitThoughtDelta(sess.id, turnID, blockID, text)
					}
				}
				a.emit(sess, pluginapi.AgentEvent{Type: "thought_done", TurnID: turnID, BlockID: blockID})
			}
		}
	}
	if usage, ok := message["usage"]; ok {
		a.emitUsageMetrics(sess, turnID, message, usage)
	}
	if stop := stringValue(message["stopReason"]); stop == "error" {
		if errText := firstString(message, "errorMessage", "error"); errText != "" {
			a.emit(sess, pluginapi.AgentEvent{
				Type:   "error",
				TurnID: turnID,
				Payload: map[string]any{
					"message": errText,
					"code":    "pi_provider_error",
				},
			})
		}
	}
}

func (a *piAdapter) emitUsageMetrics(sess *piSession, turnID string, message map[string]any, usageRaw any) {
	usage, ok := usageRaw.(map[string]any)
	if !ok {
		return
	}
	payload := map[string]any{
		"input_tokens":  firstIntValue(usage, "input", "inputTokens", "input_tokens"),
		"output_tokens": firstIntValue(usage, "output", "outputTokens", "output_tokens"),
		"cached_tokens": firstIntValue(usage, "cacheRead", "cachedTokens", "cached_tokens"),
		"cache_write":   firstIntValue(usage, "cacheWrite"),
		"total_tokens":  firstIntValue(usage, "totalTokens", "total_tokens"),
	}
	if cost, ok := usage["cost"].(map[string]any); ok {
		payload["cost"] = cost
		payload["cost_total"] = floatValue(cost["total"])
	} else if cost, ok := usage["cost"].(float64); ok {
		payload["cost_total"] = cost
	}
	if message != nil {
		if model := firstString(message, "model", "responseModel"); model != "" {
			payload["model"] = model
		}
		if provider := stringValue(message["provider"]); provider != "" {
			payload["provider"] = provider
		}
		if level := firstString(message, "thinkingLevel", "providerThinkingLevel"); level != "" {
			payload["thinking"] = level
		}
	}
	a.emit(sess, pluginapi.AgentEvent{Type: "metrics", TurnID: turnID, Payload: payload})
}

func (a *piAdapter) emitToolUpdate(sess *piSession, callID, text, status, diff string, isError bool) {
	if callID == "" {
		return
	}
	sess.mu.Lock()
	changed := sess.toolText[callID] != text
	if changed {
		sess.toolText[callID] = text
	}
	sess.mu.Unlock()
	payload := map[string]any{
		"call_id":  callID,
		"status":   status,
		"is_error": isError,
	}
	if changed || text != "" {
		payload["output"] = text
	}
	if diff != "" {
		payload["diff"] = diff
	}
	a.emit(sess, pluginapi.AgentEvent{
		Type:    "tool_call_update",
		BlockID: callID,
		Payload: payload,
	})
}

func (a *piAdapter) handleExtensionUI(sess *piSession, msg map[string]any) {
	id := firstString(msg, "id", "requestId")
	method := stringValue(msg["method"])
	switch method {
	case "select", "confirm", "input", "editor":
		sess.mu.Lock()
		sess.interactions[id] = method
		sess.mu.Unlock()
		title := stringValue(msg["title"])
		detail := firstString(msg, "message", "detail", "placeholder")
		options := []any{}
		switch method {
		case "select":
			if rawOptions, ok := msg["options"].([]any); ok {
				for _, raw := range rawOptions {
					label := stringValue(raw)
					if label == "" {
						continue
					}
					options = append(options, map[string]any{"option_id": label, "label": label})
				}
			}
		case "confirm":
			options = append(options,
				map[string]any{"option_id": "true", "label": "Confirm"},
				map[string]any{"option_id": "false", "label": "Cancel"},
			)
			if detail == "" {
				detail = title
				title = "Confirm"
			}
		case "editor":
			if prefill := stringValue(msg["prefill"]); prefill != "" {
				detail = prefill
			}
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "interaction",
			BlockID: id,
			Payload: map[string]any{
				"request_id": id,
				"kind":       method,
				"title":      title,
				"detail":     detail,
				"options":    options,
			},
		})
	case "notify":
		message := stringValue(msg["message"])
		title := message
		if title == "" {
			title = "Notification"
		}
		a.emitExt(sess, "ext.pi.notify", map[string]any{
			"title":      title,
			"message":    message,
			"notifyType": firstString(msg, "notifyType", "notify_type"),
		})
	case "setStatus":
		a.emitExtKey(sess, "ext.pi.status", "ext.pi.status:"+firstString(msg, "statusKey"), map[string]any{
			"hidden":     true,
			"statusKey":  stringValue(msg["statusKey"]),
			"statusText": stringValue(msg["statusText"]),
		})
	case "setWidget":
		a.emitExtKey(sess, "ext.pi.widget", "ext.pi.widget:"+firstString(msg, "widgetKey"), map[string]any{
			"hidden":          true,
			"widgetKey":       stringValue(msg["widgetKey"]),
			"widgetLines":     msg["widgetLines"],
			"widgetPlacement": msg["widgetPlacement"],
		})
	case "setTitle":
		a.emitExtKey(sess, "ext.pi.title", "ext.pi.title", map[string]any{
			"hidden": true,
			"title":  stringValue(msg["title"]),
		})
	case "set_editor_text":
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "editor_text",
			Payload: map[string]any{"text": stringValue(msg["text"])},
		})
	}
}

func (a *piAdapter) handleResponse(sess *piSession, msg map[string]any) {
	id := stringValue(msg["id"])
	command := stringValue(msg["command"])
	sess.mu.Lock()
	if id != "" {
		if tracked, ok := sess.pending[id]; ok {
			if command == "" {
				command = tracked
			}
			delete(sess.pending, id)
		}
	}
	turnID := sess.turnID
	sink := sess.sink
	sess.mu.Unlock()
	if command == "" {
		command = stringValue(msg["command"])
	}
	success := true
	if v, ok := msg["success"].(bool); ok {
		success = v
	}
	data, _ := msg["data"].(map[string]any)

	if !success {
		errText := firstString(msg, "error", "message")
		if errText == "" {
			errText = "pi command failed: " + command
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:   "error",
			TurnID: turnID,
			Payload: map[string]any{
				"message": errText,
				"code":    "pi_" + command,
			},
		})
		if command == "prompt" || command == "steer" || command == "follow_up" || command == "bash" {
			sess.mu.Lock()
			sess.running = false
			sess.mu.Unlock()
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "turn_done",
				TurnID:  turnID,
				Payload: map[string]any{"reason": "error"},
			})
		}
		return
	}
	if sink == nil {
		return
	}
	switch command {
	case "prompt", "steer", "follow_up":
		disposition := ""
		if data != nil {
			disposition = stringValue(data["disposition"])
		}
		if disposition == "handled" {
			sess.mu.Lock()
			sess.running = false
			sess.mu.Unlock()
			a.emit(sess, pluginapi.AgentEvent{
				Type:    "turn_done",
				TurnID:  turnID,
				Payload: map[string]any{"reason": "handled"},
			})
		}
	case "get_state":
		a.applyState(sess, data)
	case "get_available_models":
		if data != nil {
			if list, ok := data["models"].([]any); ok {
				models := make([]map[string]any, 0, len(list))
				for _, item := range list {
					if m, ok := item.(map[string]any); ok {
						models = append(models, m)
					}
				}
				sess.mu.Lock()
				sess.models = models
				options := sess.optionsLocked()
				sess.mu.Unlock()
				sink.UpdateOptions(sess.id, options)
			}
		}
	case "get_available_thinking_levels":
		if data != nil {
			if list, ok := data["levels"].([]any); ok {
				levels := make([]string, 0, len(list))
				for _, item := range list {
					if s := stringValue(item); s != "" {
						levels = append(levels, s)
					}
				}
				if len(levels) > 0 {
					sess.mu.Lock()
					sess.thinkLevels = levels
					options := sess.optionsLocked()
					sess.mu.Unlock()
					sink.UpdateOptions(sess.id, options)
				}
			}
		}
	case "set_model":
		if data != nil {
			model := firstString(data, "provider") + "/" + firstString(data, "id")
			if firstString(data, "provider") == "" || firstString(data, "id") == "" {
				model = firstString(data, "id", "name")
			}
			if model != "" && model != "/" {
				sess.mu.Lock()
				if sess.opts == nil {
					sess.opts = map[string]string{}
				}
				sess.opts["model"] = model
				options := sess.optionsLocked()
				sess.mu.Unlock()
				sink.UpdateOptions(sess.id, options)
			}
		}
		a.request(sess, "get_available_thinking_levels", map[string]any{"type": "get_available_thinking_levels"})
	case "get_thinking_level":
		// not a pi command, kept for forward compatibility
	case "get_commands":
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "commands",
			TurnID:  turnID,
			Payload: map[string]any{"commands": commandsFromData(data)},
		})
	case "get_session_stats":
		a.applyStats(sess, turnID, data)
	case "fork":
		if data != nil {
			if text := firstString(data, "text", "selectedText"); text != "" {
				a.emit(sess, pluginapi.AgentEvent{
					Type:    "editor_text",
					TurnID:  turnID,
					Payload: map[string]any{"text": text},
				})
			}
		}
		payload := withExtTitleDetail(data, "Session forked", "")
		payload["inline"] = true
		a.emitExt(sess, "ext.pi.fork", payload)
		a.request(sess, "get_state", map[string]any{"type": "get_state"})
	case "clone":
		payload := withExtTitleDetail(data, "Session cloned", "")
		payload["inline"] = true
		a.emitExt(sess, "ext.pi.clone", payload)
		a.request(sess, "get_state", map[string]any{"type": "get_state"})
	case "compact":
		title := "Context compacted"
		detail := ""
		if data != nil {
			before, hasBefore := intFromAny(data["tokensBefore"])
			after, hasAfter := intFromAny(data["estimatedTokensAfter"])
			if hasBefore && hasAfter {
				title = fmt.Sprintf("Context compacted (%d → %d tokens)", before, after)
			}
			detail = stringValue(data["summary"])
		}
		payload := withExtTitleDetail(data, title, detail)
		payload["inline"] = true
		a.emitExt(sess, "ext.pi.compact", payload)
	case "get_tree":
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "session_tree",
			TurnID:  turnID,
			Payload: map[string]any{"tree": data},
		})
	case "get_fork_messages":
		messages := []any{}
		if data != nil {
			if list, ok := data["messages"].([]any); ok {
				messages = list
			}
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "fork_messages",
			TurnID:  turnID,
			Payload: map[string]any{"messages": messages},
		})
	case "get_entries", "get_last_assistant_text":
		a.emitExt(sess, "ext.pi."+command, withHiddenFlag(data))
	case "export_html":
		detail := ""
		if data != nil {
			detail = firstString(data, "outputPath", "path")
		}
		if detail != "" && !filepath.IsAbs(detail) {
			sess.mu.Lock()
			cwd := sess.cwd
			sess.mu.Unlock()
			if cwd != "" {
				detail = filepath.Join(cwd, detail)
			}
		}
		payload := withExtTitleDetail(data, "Exported HTML", detail)
		payload["inline"] = true
		a.emitExt(sess, "ext.pi.export_html", payload)
	case "clear_queue":
		a.emitExt(sess, "ext.pi.clear_queue", withHiddenFlag(data))
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "queue",
			TurnID:  turnID,
			Payload: map[string]any{"steering": []any{}, "followUp": []any{}},
		})
	case "bash":
		sess.mu.Lock()
		callID := sess.bashCalls[id]
		delete(sess.bashCalls, id)
		sess.mu.Unlock()
		if callID == "" {
			callID = "bash:" + id
		}
		output := ""
		status := "done"
		if data != nil {
			output = stringValue(data["output"])
			if cancelled, _ := data["cancelled"].(bool); cancelled {
				status = "done"
			}
			if code, ok := intFromAny(data["exitCode"]); ok && code != 0 {
				status = "error"
			}
		}
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "tool_call_update",
			BlockID: callID,
			Payload: map[string]any{
				"call_id": callID,
				"name":    "bash",
				"status":  status,
				"output":  output,
				"append":  false,
			},
		})
	}
}

func (a *piAdapter) applyState(sess *piSession, data map[string]any) {
	if data == nil {
		return
	}
	sess.mu.Lock()
	if sess.opts == nil {
		sess.opts = map[string]string{}
	}
	if model, ok := data["model"].(map[string]any); ok {
		provider := firstString(model, "provider")
		modelID := firstString(model, "id")
		if modelID != "" {
			if provider != "" {
				sess.opts["model"] = provider + "/" + modelID
			} else {
				sess.opts["model"] = modelID
			}
		}
	}
	if level := stringValue(data["thinkingLevel"]); level != "" {
		sess.opts["thinking"] = level
	}
	if mode := stringValue(data["steeringMode"]); mode != "" {
		sess.opts["steering_mode"] = mode
	}
	if mode := stringValue(data["followUpMode"]); mode != "" {
		sess.opts["follow_up_mode"] = mode
	}
	if enabled, ok := data["autoCompactionEnabled"].(bool); ok {
		sess.opts["auto_compaction"] = strconv.FormatBool(enabled)
	}
	if streaming, ok := data["isStreaming"].(bool); ok {
		sess.running = streaming
	}
	if file := firstString(data, "sessionFile", "session_file"); file != "" {
		sess.path = file
	}
	sessionID := firstString(data, "sessionId", "session_id")
	sessionName := firstString(data, "sessionName", "session_name")
	path := sess.path
	options := sess.optionsLocked()
	sink := sess.sink
	sess.mu.Unlock()

	if sink != nil {
		sink.UpdateBackendRef(sess.id, map[string]any{
			"session_path": path,
			"session_id":   sessionID,
			"session_name": sessionName,
		})
		sink.UpdateOptions(sess.id, options)
	}
	if sessionName != "" {
		a.emit(sess, pluginapi.AgentEvent{
			Type:    "session_info",
			Payload: map[string]any{"title": sessionName, "name": sessionName},
		})
	}
}

func (a *piAdapter) applyStats(sess *piSession, turnID string, data map[string]any) {
	if data == nil {
		return
	}
	payload := map[string]any{}
	if tokens, ok := data["tokens"].(map[string]any); ok {
		payload["input_tokens"] = firstIntValue(tokens, "input", "inputTokens")
		payload["output_tokens"] = firstIntValue(tokens, "output", "outputTokens")
		payload["cached_tokens"] = firstIntValue(tokens, "cacheRead", "cache_read")
		payload["cache_write"] = firstIntValue(tokens, "cacheWrite", "cache_write")
		payload["total_tokens"] = firstIntValue(tokens, "total", "totalTokens")
	}
	if cost, ok := floatFromAny(data["cost"]); ok {
		payload["cost_total"] = cost
	}
	if usage, ok := data["contextUsage"].(map[string]any); ok {
		payload["context_used"] = firstIntValue(usage, "tokens")
		payload["context_max"] = firstIntValue(usage, "contextWindow", "context_window")
		if pct, ok := intFromAny(usage["percent"]); ok {
			payload["context_percent"] = pct
		}
	}
	for _, pair := range []struct {
		key  string
		keys []string
	}{
		{"user_messages", []string{"userMessages", "user_messages"}},
		{"assistant_messages", []string{"assistantMessages", "assistant_messages"}},
		{"tool_calls", []string{"toolCalls", "tool_calls"}},
		{"total_messages", []string{"totalMessages", "total_messages"}},
	} {
		if v, ok := intFromAny(firstField(data, pair.keys...)); ok {
			payload[pair.key] = v
		}
	}
	if model := stringValue(data["model"]); model != "" {
		payload["model"] = model
	}
	sess.mu.Lock()
	model := ""
	if sess.opts != nil {
		model = sess.opts["model"]
	}
	sess.mu.Unlock()
	if model != "" {
		if _, ok := payload["model"]; !ok {
			payload["model"] = model
		}
	}
	a.emit(sess, pluginapi.AgentEvent{Type: "metrics", TurnID: turnID, Payload: payload})
}

// piBuiltinSlashCommands lists the Pi built-in slash commands whose behavior
// is exposed by the Pi RPC protocol and can therefore be implemented by loomos.
// Interactive-only built-ins without an RPC equivalent are intentionally
// omitted so loomos never advertises unsupported commands.
func piBuiltinSlashCommands() []any {
	specs := []struct {
		name   string
		desc   string
		hint   string
		action string
	}{
		{"model", "Select model (opens selector UI)", "<provider/model>", "pi.model"},
		{"thinking", "Set thinking level", "<level>", "pi.thinking"},
		{"export", "Export session (HTML default, or specify path: .html/.jsonl)", "", "pi.export"},
		{"copy", "Copy last agent message to clipboard", "", "pi.copy"},
		{"name", "Set session display name", "[name]", "pi.name"},
		{"session", "Show session info and stats", "", "pi.session"},
		{"fork", "Create a new fork from a previous user message", "", "pi.fork"},
		{"clone", "Duplicate the current session at the current position", "", "pi.clone"},
		{"new", "Start a new session", "", "session.new"},
		{"compact", "Manually compact the session context", "[instructions]", "session.compact"},
		{"resume", "Resume another session", "", "pi.resume"},
	}
	out := make([]any, 0, len(specs))
	for _, spec := range specs {
		desc := spec.desc
		if spec.hint != "" {
			desc += " " + spec.hint
		}
		out = append(out, map[string]any{
			"trigger":       "/" + spec.name,
			"name":          spec.name,
			"search_name":   spec.name,
			"label":         "/" + spec.name,
			"description":   desc,
			"argument_hint": spec.hint,
			"source":        "builtin",
			"source_info":   map[string]any{"source": "builtin", "path": "builtin:" + spec.name},
			"action":        spec.action,
		})
	}
	return out
}

func commandsFromData(data map[string]any) []any {
	out := piBuiltinSlashCommands()
	if data == nil {
		return out
	}
	list, _ := data["commands"].([]any)
	for _, raw := range list {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		name := firstString(m, "name", "trigger")
		if name == "" {
			continue
		}
		trigger := name
		if !strings.HasPrefix(trigger, "/") {
			trigger = "/" + trigger
		}
		searchName := strings.TrimPrefix(name, "skill:")
		entry := map[string]any{
			"trigger":     trigger,
			"name":        name,
			"search_name": searchName,
			"label":       trigger,
			"description": firstString(m, "description"),
			"source":      firstString(m, "source", "source_type"),
		}
		if hint := firstString(m, "argumentHint", "argument_hint"); hint != "" {
			entry["argument_hint"] = hint
		}
		if info, ok := m["sourceInfo"].(map[string]any); ok {
			entry["source_info"] = info
		} else if info, ok := m["source_info"].(map[string]any); ok {
			entry["source_info"] = info
		}
		out = append(out, entry)
	}
	return out
}

func withExtTitleDetail(src map[string]any, title, detail string) map[string]any {
	out := make(map[string]any, len(src)+2)
	for k, v := range src {
		out[k] = v
	}
	if title != "" {
		out["title"] = title
	}
	if detail != "" {
		out["detail"] = detail
	}
	return out
}

func withHiddenFlag(src map[string]any) map[string]any {
	out := make(map[string]any, len(src)+1)
	for k, v := range src {
		out[k] = v
	}
	out["hidden"] = true
	return out
}

func (a *piAdapter) emit(sess *piSession, ev pluginapi.AgentEvent) {
	sess.mu.Lock()
	closed := sess.closed
	sink := sess.sink
	sess.mu.Unlock()
	if closed || sink == nil {
		return
	}
	ev.SessionID = sess.id
	if ev.TurnID == "" {
		sess.mu.Lock()
		ev.TurnID = sess.turnID
		sess.mu.Unlock()
	}
	sink.Emit([]pluginapi.AgentEvent{ev})
}

func (a *piAdapter) emitExt(sess *piSession, extType string, payload any) {
	a.emitExtKey(sess, extType, extType+":"+a.nextRequestID(sess), payload)
}

func (a *piAdapter) emitExtKey(sess *piSession, extType, key string, payload any) {
	if payload == nil {
		payload = map[string]any{}
	}
	blockID := key
	if blockID == "" {
		blockID = extType + ":" + a.nextRequestID(sess)
	}
	sess.mu.Lock()
	closed := sess.closed
	turnID := sess.turnID
	sink := sess.sink
	sess.mu.Unlock()
	if closed || sink == nil {
		return
	}
	sink.Emit([]pluginapi.AgentEvent{{
		Type:      "ext",
		SessionID: sess.id,
		TurnID:    turnID,
		BlockID:   blockID,
		Payload: map[string]any{
			"ext_type": extType,
			"payload":  payload,
		},
	}})
}

func (s *piSession) optionsLocked() []pluginapi.AgentOption {
	model := "default"
	thinking := "medium"
	steering := "one-at-a-time"
	followUp := "one-at-a-time"
	autoCompact := "true"
	autoRetry := "true"
	if s.opts != nil {
		if v := s.opts["model"]; v != "" {
			model = v
		}
		if v := s.opts["thinking"]; v != "" {
			thinking = v
		}
		if v := s.opts["steering_mode"]; v != "" {
			steering = v
		}
		if v := s.opts["follow_up_mode"]; v != "" {
			followUp = v
		}
		if v := s.opts["auto_compaction"]; v != "" {
			autoCompact = v
		}
		if v := s.opts["auto_retry"]; v != "" {
			autoRetry = v
		}
	}
	modelChoices := make([]string, 0, len(s.models))
	modelLabels := make([]string, 0, len(s.models))
	for _, m := range s.models {
		provider := firstString(m, "provider")
		id := firstString(m, "id")
		if id == "" {
			continue
		}
		if provider != "" {
			modelChoices = append(modelChoices, provider+"/"+id)
		} else {
			modelChoices = append(modelChoices, id)
		}
		label := firstString(m, "name")
		if label == "" {
			label = id
		}
		modelLabels = append(modelLabels, label)
	}
	levels := append([]string(nil), s.thinkLevels...)
	if len(levels) == 0 {
		levels = []string{"off", "minimal", "low", "medium", "high"}
	}
	return []pluginapi.AgentOption{
		{ID: "model", Label: "Model", Value: model, Choices: modelChoices, ChoiceLabels: modelLabels, Category: "model"},
		{ID: "thinking", Label: "Thinking", Value: thinking, Choices: levels, Category: "thinking"},
		{ID: piSettingSteering, Label: "Steering mode", Value: steering, Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: piSettingFollowUp, Label: "Follow-up mode", Value: followUp, Choices: []string{"one-at-a-time", "all"}, Category: "mode"},
		{ID: piSettingAutoCompact, Label: "Auto compact", Value: autoCompact, Choices: []string{"true", "false"}, Category: "mode"},
		{ID: piSettingAutoRetry, Label: "Auto retry", Value: autoRetry, Choices: []string{"true", "false"}, Category: "mode"},
	}
}

func (s *piSession) findModelLocked(choice string) map[string]any {
	provider, modelID := splitModelChoice(choice)
	for _, m := range s.models {
		p := firstString(m, "provider")
		id := firstString(m, "id")
		if id == "" {
			continue
		}
		if modelID != "" && id == modelID && (provider == "" || p == provider) {
			return m
		}
		full := id
		if p != "" {
			full = p + "/" + id
		}
		if full == choice {
			return m
		}
	}
	return nil
}

func splitModelChoice(choice string) (string, string) {
	choice = strings.TrimSpace(choice)
	idx := strings.Index(choice, "/")
	if idx <= 0 || idx == len(choice)-1 {
		return "", choice
	}
	return choice[:idx], choice[idx+1:]
}

func extractContentText(raw any) string {
	if raw == nil {
		return ""
	}
	if s, ok := raw.(string); ok {
		return s
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	if content, ok := m["content"]; ok {
		switch list := content.(type) {
		case string:
			return list
		case []any:
			parts := make([]string, 0, len(list))
			for _, item := range list {
				part, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if text := firstString(part, "text", "content"); text != "" {
					parts = append(parts, text)
				}
			}
			if len(parts) > 0 {
				return strings.Join(parts, "\n")
			}
		}
	}
	if text := firstString(m, "text", "output", "result"); text != "" {
		return text
	}
	return ""
}

func extractToolDiff(raw any) string {
	m, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	if diff := stringValue(m["diff"]); diff != "" {
		return diff
	}
	details, ok := m["details"].(map[string]any)
	if !ok {
		return ""
	}
	return firstString(details, "diff", "patch")
}

func defaultSessionPath(sessionID string) string {
	home := strings.TrimSpace(os.Getenv("LOOMOS_HOME"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h + "/.loomos"
		} else {
			home = "/tmp/loomos"
		}
	}
	return strings.TrimRight(home, "/") + "/sessions/" + sessionID + "/backend/pi.jsonl"
}

func sessionFileID(sessionID string) string {
	var b strings.Builder
	b.WriteString("loomos")
	for _, r := range sessionID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	if b.Len() == len("loomos") {
		b.WriteString("-session")
	}
	return b.String()
}

func parentDir(path string) string {
	idx := strings.LastIndex(path, "/")
	if idx <= 0 {
		return ""
	}
	return path[:idx]
}

func lookPath(command string) string {
	if command == "" {
		return ""
	}
	if strings.Contains(command, "/") {
		if isExecutableFile(command) {
			return command
		}
		return ""
	}
	for _, dir := range strings.Split(os.Getenv("PATH"), string(os.PathListSeparator)) {
		if dir == "" {
			dir = "."
		}
		candidate := strings.TrimRight(dir, "/") + "/" + command
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

func isExecutableFile(path string) bool {
	if path == "" {
		return false
	}
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return st.Mode()&0o111 != 0
}

// piCandidatePaths lists user-local install locations so a pi installed by
// the official installer is still found when a GUI launch inherits a PATH
// that does not include the user's shell profile additions.
func piCandidatePaths() []string {
	var out []string
	// Managed installs record their real entrypoint in managed-install.json,
	// which may live outside the default bin directory (for example in a
	// user-writable Homebrew bin).
	var roots []string
	if root := strings.TrimSpace(os.Getenv("PI_MANAGED_INSTALL_ROOT")); root != "" {
		roots = append(roots, root)
	}
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		dir = strings.TrimRight(dir, "/")
		roots = append(roots, dir+"/install")
		out = append(out, dir+"/bin/pi")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = strings.TrimRight(home, "/")
		roots = append(roots, home+"/.pi/agent/install")
		out = append(out,
			home+"/.pi/agent/bin/pi",
			home+"/.local/bin/pi",
			home+"/bin/pi",
			home+"/.bin/pi",
			home+"/local/bin/pi",
		)
	}
	for _, root := range roots {
		if path := managedInstallEntrypoint(root); path != "" {
			out = append(out, path)
		}
	}
	out = append(out, "/usr/local/bin/pi", "/opt/homebrew/bin/pi")
	return out
}

// managedInstallEntrypoint reads the entrypoint path recorded by the official
// managed installer. Invalid or missing markers are ignored.
func managedInstallEntrypoint(root string) string {
	root = strings.TrimRight(strings.TrimSpace(root), "/")
	if root == "" {
		return ""
	}
	data, err := os.ReadFile(root + "/managed-install.json")
	if err != nil {
		return ""
	}
	var marker map[string]any
	if err := json.Unmarshal(data, &marker); err != nil {
		return ""
	}
	if kind, _ := marker["kind"].(string); kind != "pi-managed-install" {
		return ""
	}
	entry, _ := marker["entrypoint"].(map[string]any)
	path, _ := entry["path"].(string)
	path = strings.TrimSpace(path)
	if path == "" || !isExecutableFile(path) {
		return ""
	}
	return path
}

func resolvePiPath() string {
	if override := strings.TrimSpace(os.Getenv("LOOMOS_PI_COMMAND")); override != "" {
		return lookPath(override)
	}
	if path := lookPath("pi"); path != "" {
		return path
	}
	for _, candidate := range piCandidatePaths() {
		if isExecutableFile(candidate) {
			return candidate
		}
	}
	return ""
}

func piExecutablePath() string {
	if path := resolvePiPath(); path != "" {
		return path
	}
	return piCommand()
}

func copyStringMap(src map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range src {
		out[k] = v
	}
	return out
}

func stringValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func firstField(m map[string]any, keys ...string) any {
	if m == nil {
		return nil
	}
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			return v
		}
	}
	return nil
}

func firstString(m map[string]any, keys ...string) string {
	if m == nil {
		return ""
	}
	for _, key := range keys {
		if s := stringValue(m[key]); s != "" {
			return s
		}
	}
	return ""
}

func boolValue(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "true" || b == "1"
	}
	return false
}

func intValue(v any) int {
	if n, ok := intFromAny(v); ok {
		return n
	}
	return 0
}

func intFromAny(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case float32:
		return int(n), true
	case float64:
		return int(n), true
	case string:
		parsed, err := strconv.Atoi(n)
		if err == nil {
			return parsed, true
		}
	}
	return 0, false
}

func floatFromAny(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func firstIntValue(m map[string]any, keys ...string) int {
	if m == nil {
		return 0
	}
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			if n, ok := intFromAny(v); ok {
				return n
			}
		}
	}
	return 0
}

func floatValue(v any) float64 {
	f, _ := floatFromAny(v)
	return f
}
