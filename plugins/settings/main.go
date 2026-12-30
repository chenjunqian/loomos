package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

const (
	settingsBg        = "#1e1e1e"
	settingsSidebarBg = "#1b1b1b"
	settingsPanelBg   = "#242424"
	settingsCardBg    = "#262626"
	settingsHoverBg   = "#2d2d2d"
	settingsSelected  = "#333333"
	settingsBorder    = "#383838"
	settingsText      = "#ececec"
	settingsMuted     = "#8f8f8f"
	settingsAccent    = "#4d6bfe"
	settingsGreen     = "#3fb950"
	settingsRed       = "#f85149"
	settingsYellow    = "#d29922"

	settingsTabGeneral = "general"
	settingsTabModel   = "model"

	settingsViewList    = "list"
	settingsViewAdd     = "add"
	settingsViewEdit    = "edit"
	settingsViewAccount = "account"

	settingsKindAPI     = "api_key"
	settingsKindAccount = "account"

	providerAdapterID = "loomos/model-provider"

	settingsProtocolOpenAI    = "openai"
	settingsProtocolAnthropic = "anthropic"
	settingsProtocolGemini    = "gemini"
)

type providerPreset struct {
	ID          string
	Name        string
	Protocol    string
	BaseURL     string
	Model       string
	LoginURL    string
	Description string
}

var settingsPresets = []providerPreset{
	{ID: "openai", Name: "OpenAI", Protocol: settingsProtocolOpenAI, BaseURL: "https://api.openai.com/v1", Model: "gpt-5", LoginURL: "https://platform.openai.com/api-keys", Description: "OpenAI API and ChatGPT account"},
	{ID: "anthropic", Name: "Anthropic", Protocol: settingsProtocolAnthropic, BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", LoginURL: "https://console.anthropic.com/settings/keys", Description: "Claude API and account"},
	{ID: "gemini", Name: "Google Gemini", Protocol: settingsProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com/v1beta", Model: "gemini-2.5-pro", LoginURL: "https://aistudio.google.com/apikey", Description: "Google AI Studio Gemini"},
	{ID: "deepseek", Name: "DeepSeek", Protocol: settingsProtocolOpenAI, BaseURL: "https://api.deepseek.com", Model: "deepseek-chat", LoginURL: "https://platform.deepseek.com/api_keys", Description: "DeepSeek platform account"},
	{ID: "opencode", Name: "OpenCode", Protocol: settingsProtocolOpenAI, BaseURL: "https://opencode.ai/zen/v1", Model: "grok-code", LoginURL: "https://opencode.ai/auth", Description: "OpenCode Zen account"},
	{ID: "minimax", Name: "MiniMax CN", Protocol: settingsProtocolAnthropic, BaseURL: "https://api.minimaxi.com/anthropic", Model: "MiniMax-M4", LoginURL: "https://platform.minimaxi.com/user-center/basic-information/interface-key", Description: "MiniMax China platform"},
}

type settingsPlugin struct {
	api     pluginapi.HostAPI
	kv      pluginapi.KVStore
	secrets pluginapi.SecretStore

	providers []map[string]any
	activeID  string

	language string
	font     string
	theme    string

	tab     string
	view    string
	message string
	msgCol  string
	form    map[string]string

	tabSig            pluginapi.Signal
	tabTitleSig       pluginapi.Signal
	tabsSig           pluginapi.Signal
	viewSig           pluginapi.Signal
	messageSig        pluginapi.Signal
	messageColorSig   pluginapi.Signal
	providersSig      pluginapi.Signal
	providersEmptySig pluginapi.Signal
	activeLabelSig    pluginapi.Signal
	languageSig       pluginapi.Signal
	fontSig           pluginapi.Signal
	themeSig          pluginapi.Signal
	formTitleSig      pluginapi.Signal
	formSubtitleSig   pluginapi.Signal
	formKindOptSig    pluginapi.Signal
	formProtoOptSig   pluginapi.Signal
	formNameSig       pluginapi.Signal
	formBaseURLSig    pluginapi.Signal
	formModelSig      pluginapi.Signal
	formKeySig        pluginapi.Signal

	adapterDispose pluginapi.Disposer
	adapter        *providerAdapter
}

// Init registers the settings window page, the sidebar setting button, the
// provider configuration commands and their signals. Provider credentials are
// stored through the host secret store; metadata stays in the scoped KV store.
func Init(api pluginapi.HostAPI) error {
	kv, err := api.KV()
	if err != nil {
		return err
	}
	secrets, err := api.Secrets()
	if err != nil {
		return err
	}
	s := &settingsPlugin{
		api:     api,
		kv:      kv,
		secrets: secrets,
		tab:     settingsTabGeneral,
		view:    settingsViewList,
		form:    map[string]string{},
	}
	s.loadState()
	if err := s.initSignals(); err != nil {
		return err
	}
	s.registerCommands()
	api.Page("settings", func(p pluginapi.PageContext) (uidesc.DescNode, error) {
		return s.page(), nil
	})
	api.Slot("sidebar.footer", pluginapi.SlotReplace, 10, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{settingsFooterButton()}, nil
	})
	s.pushFormSignals()
	s.refresh()
	s.syncProviderAdapter()
	return nil
}

func registerSettingSignal(api pluginapi.HostAPI, name string, initial any) (pluginapi.Signal, error) {
	sig, _, err := api.Signal(name, initial)
	return sig, err
}

func (s *settingsPlugin) initSignals() error {
	var err error
	if s.tabSig, err = registerSettingSignal(s.api, "settings.tab", s.tab); err != nil {
		return err
	}
	if s.tabTitleSig, err = registerSettingSignal(s.api, "settings.tab_title", "General"); err != nil {
		return err
	}
	if s.tabsSig, err = registerSettingSignal(s.api, "settings.tabs", []any{}); err != nil {
		return err
	}
	if s.viewSig, err = registerSettingSignal(s.api, "settings.view", s.view); err != nil {
		return err
	}
	if s.messageSig, err = registerSettingSignal(s.api, "settings.message", ""); err != nil {
		return err
	}
	if s.messageColorSig, err = registerSettingSignal(s.api, "settings.message_color", settingsMuted); err != nil {
		return err
	}
	if s.providersSig, err = registerSettingSignal(s.api, "settings.providers", []any{}); err != nil {
		return err
	}
	if s.providersEmptySig, err = registerSettingSignal(s.api, "settings.providers_empty", false); err != nil {
		return err
	}
	if s.activeLabelSig, err = registerSettingSignal(s.api, "settings.active_label", "No active provider selected"); err != nil {
		return err
	}
	if s.languageSig, err = registerSettingSignal(s.api, "settings.language_options", []any{}); err != nil {
		return err
	}
	if s.fontSig, err = registerSettingSignal(s.api, "settings.font_options", []any{}); err != nil {
		return err
	}
	if s.themeSig, err = registerSettingSignal(s.api, "settings.theme_options", []any{}); err != nil {
		return err
	}
	if s.formTitleSig, err = registerSettingSignal(s.api, "settings.form_title", ""); err != nil {
		return err
	}
	if s.formSubtitleSig, err = registerSettingSignal(s.api, "settings.form_subtitle", ""); err != nil {
		return err
	}
	if s.formKindOptSig, err = registerSettingSignal(s.api, "settings.form.kind_options", []any{}); err != nil {
		return err
	}
	if s.formProtoOptSig, err = registerSettingSignal(s.api, "settings.form.protocol_options", []any{}); err != nil {
		return err
	}
	if s.formNameSig, err = registerSettingSignal(s.api, "settings.form.name", ""); err != nil {
		return err
	}
	if s.formBaseURLSig, err = registerSettingSignal(s.api, "settings.form.base_url", ""); err != nil {
		return err
	}
	if s.formModelSig, err = registerSettingSignal(s.api, "settings.form.model", ""); err != nil {
		return err
	}
	if s.formKeySig, err = registerSettingSignal(s.api, "settings.form.key", ""); err != nil {
		return err
	}
	return nil
}

func (s *settingsPlugin) loadState() {
	s.language = stringOr(kvString(s.kv, "general.language"), "System")
	s.font = stringOr(kvString(s.kv, "general.font"), "System")
	s.theme = stringOr(kvString(s.kv, "general.theme"), "Dark")
	if !containsString(languageValues(), s.language) {
		s.language = "System"
	}
	if !containsString(fontValues(), s.font) {
		s.font = "System"
	}
	if !containsString(themeValues(), s.theme) {
		s.theme = "Dark"
	}
	s.activeID = kvString(s.kv, "active_provider")
	if raw, ok := s.kv.Get("providers"); ok && raw != nil {
		list, ok := raw.([]any)
		if ok {
			for _, item := range list {
				m, ok := item.(map[string]any)
				if !ok {
					continue
				}
				s.providers = append(s.providers, normalizeProvider(m))
			}
		}
	} else {
		s.providers = defaultProviders()
	}
	if index, _ := s.findProvider(s.activeID); index < 0 {
		s.activeID = ""
	}
}

func defaultProviders() []map[string]any {
	return []map[string]any{
		defaultAccountProvider("account-deepseek", "DeepSeek Account", "deepseek"),
		defaultAccountProvider("account-openai", "OpenAI Account", "openai"),
		defaultAccountProvider("account-opencode", "OpenCode Account", "opencode"),
		defaultAccountProvider("account-minimax", "MiniMax CN Account", "minimax"),
	}
}

func defaultAccountProvider(id, name, presetID string) map[string]any {
	p, _ := findPreset(presetID)
	return map[string]any{
		"id":         id,
		"name":       name,
		"kind":       settingsKindAccount,
		"protocol":   p.Protocol,
		"base_url":   p.BaseURL,
		"model":      p.Model,
		"login_url":  p.LoginURL,
		"has_secret": false,
		"key_hint":   "",
	}
}

func normalizeProvider(m map[string]any) map[string]any {
	return map[string]any{
		"id":         mapString(m, "id"),
		"name":       mapString(m, "name"),
		"kind":       stringOr(mapString(m, "kind"), settingsKindAPI),
		"protocol":   stringOr(mapString(m, "protocol"), settingsProtocolOpenAI),
		"base_url":   mapString(m, "base_url"),
		"model":      mapString(m, "model"),
		"login_url":  mapString(m, "login_url"),
		"has_secret": mapBool(m, "has_secret"),
		"key_hint":   mapString(m, "key_hint"),
	}
}

func kvString(kv pluginapi.KVStore, key string) string {
	v, ok := kv.Get(key)
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

func stringOr(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func mapBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, _ := m[key].(bool)
	return v
}

func signalString(sig pluginapi.Signal) string {
	if sig == nil {
		return ""
	}
	v, _ := sig.Get().(string)
	return v
}

func containsString(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

func languageValues() []string { return []string{"System", "English", "中文"} }
func fontValues() []string     { return []string{"System", "Sans Serif", "Monospace"} }
func themeValues() []string    { return []string{"Dark", "Light", "System"} }

func findPreset(id string) (providerPreset, bool) {
	for _, p := range settingsPresets {
		if p.ID == id {
			return p, true
		}
	}
	return providerPreset{}, false
}

func presetForProtocol(protocol string) providerPreset {
	for _, p := range settingsPresets {
		if p.Protocol == protocol {
			return p
		}
	}
	return settingsPresets[0]
}

func protocolLabel(protocol string) string {
	switch protocol {
	case settingsProtocolAnthropic:
		return "Anthropic"
	case settingsProtocolGemini:
		return "Gemini"
	default:
		return "OpenAI"
	}
}

func (s *settingsPlugin) findProvider(id string) (int, map[string]any) {
	if id == "" {
		return -1, nil
	}
	for i, p := range s.providers {
		if mapString(p, "id") == id {
			return i, p
		}
	}
	return -1, nil
}

func (s *settingsPlugin) saveProviders() error {
	list := make([]any, len(s.providers))
	for i, p := range s.providers {
		list[i] = normalizeProvider(p)
	}
	return s.kv.Set("providers", list)
}

func (s *settingsPlugin) setMessage(text, color string) {
	s.message = text
	s.msgCol = color
	if s.messageSig != nil {
		s.messageSig.Set(text)
	}
	if s.messageColorSig != nil {
		s.messageColorSig.Set(color)
	}
}

func (s *settingsPlugin) clearSensitiveForm() {
	if s.formKeySig != nil {
		s.formKeySig.Set("")
	}
}

func (s *settingsPlugin) resetForm() {
	s.form = map[string]string{}
	s.clearSensitiveForm()
	s.pushFormSignals()
}

func (s *settingsPlugin) pushFormSignals() {
	if s.formNameSig == nil {
		return
	}
	s.formNameSig.Set(s.form["name"])
	s.formBaseURLSig.Set(s.form["base_url"])
	s.formModelSig.Set(s.form["model"])
	if s.form["key"] == "" {
		s.formKeySig.Set("")
	}
}

func (s *settingsPlugin) refresh() {
	tabs := []any{
		settingsOptionRow("general", "General", "general", s.tab == settingsTabGeneral),
		settingsOptionRow("model", "Model", "model", s.tab == settingsTabModel),
	}
	s.tabsSig.Set(tabs)
	s.tabSig.Set(s.tab)
	if s.tab == settingsTabModel {
		s.tabTitleSig.Set("Model")
	} else {
		s.tabTitleSig.Set("General")
	}
	s.viewSig.Set(s.view)
	s.messageSig.Set(s.message)
	s.messageColorSig.Set(s.msgCol)

	s.languageSig.Set(settingsOptionList(languageValues(), s.language))
	s.fontSig.Set(settingsOptionList(fontValues(), s.font))
	s.themeSig.Set(settingsOptionList(themeValues(), s.theme))

	rows := make([]any, 0, len(s.providers))
	for _, p := range s.providers {
		rows = append(rows, s.providerRow(p))
	}
	s.providersSig.Set(rows)
	s.providersEmptySig.Set(len(rows) == 0)
	if idx, active := s.findProvider(s.activeID); idx >= 0 {
		s.activeLabelSig.Set("Active provider: " + mapString(active, "name"))
	} else {
		s.activeLabelSig.Set("No active provider selected")
	}

	kind := s.form["kind"]
	if kind == "" {
		kind = settingsKindAPI
	}
	s.formKindOptSig.Set([]any{
		settingsOptionRow(settingsKindAPI, "API Key", "", kind == settingsKindAPI),
		settingsOptionRow(settingsKindAccount, "Account Sign-In", "", kind == settingsKindAccount),
	})
	protocol := s.form["protocol"]
	if protocol == "" {
		protocol = settingsProtocolOpenAI
	}
	s.formProtoOptSig.Set([]any{
		settingsOptionRow(settingsProtocolOpenAI, "OpenAI", "", protocol == settingsProtocolOpenAI),
		settingsOptionRow(settingsProtocolAnthropic, "Anthropic", "", protocol == settingsProtocolAnthropic),
		settingsOptionRow(settingsProtocolGemini, "Gemini", "", protocol == settingsProtocolGemini),
	})
	switch s.view {
	case settingsViewEdit:
		s.formTitleSig.Set("Edit Model Provider")
		s.formSubtitleSig.Set("Update connection details. Leave the API key blank to keep the saved key.")
	case settingsViewAdd:
		s.formTitleSig.Set("Add Model Provider")
		s.formSubtitleSig.Set("Use an API key with the OpenAI, Anthropic or Gemini protocol.")
	case settingsViewAccount:
		s.formTitleSig.Set("Connect with a Provider Account")
		s.formSubtitleSig.Set("Choose a mainstream provider, open its provider page, then paste the access token or API key it returns.")
	default:
		s.formTitleSig.Set("")
		s.formSubtitleSig.Set("")
	}
}

func (s *settingsPlugin) providerRow(p map[string]any) map[string]any {
	id := mapString(p, "id")
	kind := mapString(p, "kind")
	configured := mapBool(p, "has_secret")
	statusText := "● Not connected"
	statusColor := settingsRed
	if configured {
		statusText = "● Connected"
		statusColor = settingsGreen
	}
	if kind != settingsKindAccount {
		statusText = "● API key not configured"
		if configured {
			statusText = "● API key configured"
			statusColor = settingsGreen
		}
	}
	detail := protocolLabel(mapString(p, "protocol"))
	if model := strings.TrimSpace(mapString(p, "model")); model != "" {
		detail += " · " + model
	}
	if configured {
		if hint := mapString(p, "key_hint"); hint != "" {
			detail += " · " + hint
		}
	}
	active := id == s.activeID && id != ""
	return map[string]any{
		"id":            id,
		"name":          mapString(p, "name"),
		"kind":          kind,
		"kind_label":    kindLabel(kind),
		"is_account":    kind == settingsKindAccount,
		"is_api_key":    kind != settingsKindAccount,
		"is_active":     active,
		"status_text":   statusText,
		"status_color":  statusColor,
		"detail":        detail,
		"active_label":  activeLabel(active),
		"active_color":  activeColor(active),
		"can_activate":  !active,
		"is_configured": configured,
	}
}

func kindLabel(kind string) string {
	if kind == settingsKindAccount {
		return "Account"
	}
	return "API Key"
}

func activeLabel(active bool) string {
	if active {
		return "Active"
	}
	return "Use"
}

func activeColor(active bool) string {
	if active {
		return settingsAccent
	}
	return settingsText
}

func settingsOptionList(values []string, current string) []any {
	rows := make([]any, 0, len(values))
	for _, value := range values {
		rows = append(rows, settingsOptionRow(value, value, "", value == current))
	}
	return rows
}

func settingsOptionRow(value, label, icon string, active bool) map[string]any {
	bg := ""
	color := settingsMuted
	iconColor := settingsMuted
	if active {
		bg = settingsSelected
		color = settingsText
		iconColor = settingsAccent
	}
	return map[string]any{
		"id":         value,
		"value":      value,
		"label":      label,
		"icon":       icon,
		"active":     active,
		"bg":         bg,
		"color":      color,
		"icon_color": iconColor,
	}
}

func maskSecret(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 4 {
		if len(value) == 0 {
			return ""
		}
		return "••••"
	}
	return "••••" + value[len(value)-4:]
}

func (s *settingsPlugin) newProviderID(name string) string {
	slug := makeSlug(name)
	if slug == "" {
		slug = "provider"
	}
	return fmt.Sprintf("%s-%d", slug, time.Now().UnixNano())
}

func makeSlug(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	lastDash := false
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteString("-")
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func validateBaseURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fmt.Errorf("base URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid base URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("base URL must use http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("base URL must include a host")
	}
	if u.User != nil {
		return fmt.Errorf("base URL must not include credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("base URL must not include a query or fragment")
	}
	if scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return fmt.Errorf("base URL must use https (http is only allowed for localhost)")
	}
	return nil
}

func isLoopbackHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

func validateProtocol(protocol string) bool {
	return protocol == settingsProtocolOpenAI || protocol == settingsProtocolAnthropic || protocol == settingsProtocolGemini
}

func (s *settingsPlugin) registerCommands() {
	s.api.Command("settings.open", func(ctx context.Context, args []any) (any, error) {
		s.view = settingsViewList
		s.setMessage("", settingsMuted)
		s.resetForm()
		s.refresh()
		return nil, s.api.OpenWindow(pluginapi.WindowSpec{
			ID:         "settings",
			Title:      "Settings",
			Page:       "settings",
			Width:      760,
			Height:     720,
			MinWidth:   720,
			MinHeight:  560,
			Resizable:  true,
			Modal:      true,
			Background: "#1e1e1e",
		})
	})

	s.api.Command("settings.close", func(ctx context.Context, args []any) (any, error) {
		s.clearSensitiveForm()
		s.resetForm()
		return nil, s.api.CloseWindow("settings")
	})

	s.api.Command("settings.tab.set", func(ctx context.Context, args []any) (any, error) {
		tab := ""
		if len(args) > 0 {
			tab, _ = args[0].(string)
		}
		if tab != settingsTabGeneral && tab != settingsTabModel {
			return nil, nil
		}
		s.tab = tab
		s.view = settingsViewList
		s.setMessage("", settingsMuted)
		s.resetForm()
		s.refresh()
		return tab, nil
	})

	s.api.Command("settings.general.set", func(ctx context.Context, args []any) (any, error) {
		if len(args) < 2 {
			return nil, nil
		}
		group, _ := args[0].(string)
		value, _ := args[1].(string)
		switch group {
		case "language":
			if !containsString(languageValues(), value) {
				return nil, nil
			}
			s.language = value
			if err := s.kv.Set("general.language", value); err != nil {
				return nil, err
			}
		case "font":
			if !containsString(fontValues(), value) {
				return nil, nil
			}
			s.font = value
			if err := s.kv.Set("general.font", value); err != nil {
				return nil, err
			}
		case "theme":
			if !containsString(themeValues(), value) {
				return nil, nil
			}
			s.theme = value
			if err := s.kv.Set("general.theme", value); err != nil {
				return nil, err
			}
		default:
			return nil, nil
		}
		s.setMessage("Preference saved", settingsGreen)
		s.refresh()
		return value, nil
	})

	s.api.Command("settings.view.list", func(ctx context.Context, args []any) (any, error) {
		s.view = settingsViewList
		s.setMessage("", settingsMuted)
		s.resetForm()
		s.refresh()
		return nil, nil
	})

	s.api.Command("settings.provider.add", func(ctx context.Context, args []any) (any, error) {
		s.resetForm()
		kind := settingsKindAPI
		if len(args) > 0 {
			if k, _ := args[0].(string); k == settingsKindAccount || k == settingsKindAPI {
				kind = k
			}
		}
		s.form["kind"] = kind
		s.form["protocol"] = settingsProtocolOpenAI
		if kind == settingsKindAccount {
			s.view = settingsViewAccount
		} else {
			s.view = settingsViewAdd
		}
		s.setMessage("", settingsMuted)
		s.pushFormSignals()
		s.refresh()
		return kind, nil
	})

	s.api.Command("settings.form.kind", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		kind, _ := args[0].(string)
		if kind != settingsKindAPI && kind != settingsKindAccount {
			return nil, nil
		}
		s.form["kind"] = kind
		if kind == settingsKindAccount {
			s.view = settingsViewAccount
		} else {
			s.view = settingsViewAdd
		}
		s.setMessage("", settingsMuted)
		s.refresh()
		return kind, nil
	})

	s.api.Command("settings.form.protocol.set", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		protocol, _ := args[0].(string)
		if !validateProtocol(protocol) {
			return nil, nil
		}
		old := s.form["protocol"]
		oldPreset := presetForProtocol(old)
		newPreset := presetForProtocol(protocol)
		if strings.TrimSpace(s.form["base_url"]) == "" || s.form["base_url"] == oldPreset.BaseURL {
			s.form["base_url"] = newPreset.BaseURL
		}
		if strings.TrimSpace(s.form["model"]) == "" || s.form["model"] == oldPreset.Model {
			s.form["model"] = newPreset.Model
		}
		s.form["protocol"] = protocol
		s.pushFormSignals()
		s.refresh()
		return protocol, nil
	})

	s.api.Command("settings.form.preset", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		presetID, _ := args[0].(string)
		preset, ok := findPreset(presetID)
		if !ok {
			return nil, nil
		}
		s.form["name"] = preset.Name
		s.form["protocol"] = preset.Protocol
		s.form["base_url"] = preset.BaseURL
		s.form["model"] = preset.Model
		s.form["login_url"] = preset.LoginURL
		s.pushFormSignals()
		s.refresh()
		return preset.ID, nil
	})

	s.api.Command("settings.provider.edit", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		_, p := s.findProvider(id)
		if p == nil {
			return nil, nil
		}
		s.resetForm()
		s.form["id"] = mapString(p, "id")
		s.form["kind"] = mapString(p, "kind")
		s.form["name"] = mapString(p, "name")
		s.form["protocol"] = stringOr(mapString(p, "protocol"), settingsProtocolOpenAI)
		s.form["base_url"] = mapString(p, "base_url")
		s.form["model"] = mapString(p, "model")
		s.form["login_url"] = mapString(p, "login_url")
		if s.form["kind"] == settingsKindAccount {
			s.view = settingsViewAccount
		} else {
			s.view = settingsViewEdit
		}
		s.setMessage("", settingsMuted)
		s.pushFormSignals()
		s.refresh()
		return id, nil
	})

	s.api.Command("settings.provider.signin", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		_, p := s.findProvider(id)
		if p == nil {
			return nil, nil
		}
		s.resetForm()
		s.form["id"] = mapString(p, "id")
		s.form["kind"] = settingsKindAccount
		s.form["name"] = mapString(p, "name")
		s.form["protocol"] = stringOr(mapString(p, "protocol"), settingsProtocolOpenAI)
		s.form["base_url"] = mapString(p, "base_url")
		s.form["model"] = mapString(p, "model")
		s.form["login_url"] = mapString(p, "login_url")
		s.view = settingsViewAccount
		s.setMessage("", settingsMuted)
		s.pushFormSignals()
		s.refresh()
		return id, nil
	})

	s.api.Command("settings.provider.save", func(ctx context.Context, args []any) (any, error) {
		name := strings.TrimSpace(signalString(s.formNameSig))
		protocol := s.form["protocol"]
		baseURL := strings.TrimRight(strings.TrimSpace(signalString(s.formBaseURLSig)), "/")
		model := strings.TrimSpace(signalString(s.formModelSig))
		key := strings.TrimSpace(signalString(s.formKeySig))
		if name == "" {
			s.setMessage("Provider name is required", settingsRed)
			s.refresh()
			return nil, nil
		}
		if !validateProtocol(protocol) {
			s.setMessage("Select a valid protocol", settingsRed)
			s.refresh()
			return nil, nil
		}
		if err := validateBaseURL(baseURL); err != nil {
			s.setMessage(err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		if model == "" {
			s.setMessage("Model name is required", settingsRed)
			s.refresh()
			return nil, nil
		}
		id := s.form["id"]
		index := -1
		var existing map[string]any
		if id != "" {
			index, existing = s.findProvider(id)
		}
		if index < 0 {
			if key == "" {
				s.setMessage("API key is required", settingsRed)
				s.refresh()
				return nil, nil
			}
			id = s.newProviderID(name)
		}
		hasSecret := mapBool(existing, "has_secret")
		hint := mapString(existing, "key_hint")
		if index >= 0 && key == "" && hasSecret {
			if mapString(existing, "protocol") != protocol || strings.TrimRight(strings.TrimSpace(mapString(existing, "base_url")), "/") != baseURL {
				s.setMessage("Re-enter the API key when changing protocol or base URL", settingsRed)
				s.refresh()
				return nil, nil
			}
		}
		if key != "" {
			if err := s.secrets.Set(id, key); err != nil {
				s.setMessage("Could not store API key: "+err.Error(), settingsRed)
				s.refresh()
				return nil, nil
			}
			hasSecret = true
			hint = maskSecret(key)
		}
		if !hasSecret {
			s.setMessage("API key is required", settingsRed)
			s.refresh()
			return nil, nil
		}
		next := map[string]any{
			"id":         id,
			"name":       name,
			"kind":       settingsKindAPI,
			"protocol":   protocol,
			"base_url":   baseURL,
			"model":      model,
			"login_url":  "",
			"has_secret": hasSecret,
			"key_hint":   hint,
		}
		if index >= 0 {
			s.providers[index] = next
		} else {
			s.providers = append(s.providers, next)
		}
		if err := s.saveProviders(); err != nil {
			s.setMessage("Could not save providers: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		if s.activeID == "" {
			s.activeID = id
			if err := s.kv.Set("active_provider", s.activeID); err != nil {
				s.setMessage("Saved provider, but could not set active provider", settingsYellow)
				s.refresh()
				return nil, nil
			}
		}
		s.syncProviderAdapter()
		s.view = settingsViewList
		s.setMessage("Saved provider "+name, settingsGreen)
		s.resetForm()
		s.refresh()
		return name, nil
	})

	s.api.Command("settings.account.open_url", func(ctx context.Context, args []any) (any, error) {
		loginURL := strings.TrimSpace(s.form["login_url"])
		if loginURL == "" {
			s.setMessage("No sign-in page is configured for this provider", settingsRed)
			s.refresh()
			return nil, nil
		}
		if err := s.api.OpenExternalURL(loginURL); err != nil {
			s.setMessage("Could not open sign-in page: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		s.setMessage("Opened provider sign-in page in your browser", settingsMuted)
		s.refresh()
		return loginURL, nil
	})

	s.api.Command("settings.account.complete", func(ctx context.Context, args []any) (any, error) {
		name := strings.TrimSpace(signalString(s.formNameSig))
		protocol := s.form["protocol"]
		baseURL := strings.TrimRight(strings.TrimSpace(signalString(s.formBaseURLSig)), "/")
		model := strings.TrimSpace(signalString(s.formModelSig))
		token := strings.TrimSpace(signalString(s.formKeySig))
		if name == "" {
			s.setMessage("Provider name is required", settingsRed)
			s.refresh()
			return nil, nil
		}
		if !validateProtocol(protocol) {
			s.setMessage("Select a valid protocol", settingsRed)
			s.refresh()
			return nil, nil
		}
		if err := validateBaseURL(baseURL); err != nil {
			s.setMessage(err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		if token == "" {
			s.setMessage("Paste the access token or API key from your provider", settingsRed)
			s.refresh()
			return nil, nil
		}
		status, checkErr := checkProvider(ctx, protocol, baseURL, token)
		if checkErr != nil && (status == 401 || status == 403) {
			s.setMessage("Connection failed: provider rejected the credential (HTTP "+fmt.Sprint(status)+")", settingsRed)
			s.refresh()
			return nil, nil
		}
		id := s.form["id"]
		index := -1
		var existing map[string]any
		if id != "" {
			index, existing = s.findProvider(id)
		}
		if index < 0 {
			id = s.newProviderID(name)
		}
		if err := s.secrets.Set(id, token); err != nil {
			s.setMessage("Could not store account token: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		next := map[string]any{
			"id":         id,
			"name":       name,
			"kind":       settingsKindAccount,
			"protocol":   protocol,
			"base_url":   baseURL,
			"model":      model,
			"login_url":  s.form["login_url"],
			"has_secret": true,
			"key_hint":   maskSecret(token),
		}
		if existing != nil && mapString(next, "login_url") == "" {
			next["login_url"] = mapString(existing, "login_url")
		}
		if index >= 0 {
			s.providers[index] = next
		} else {
			s.providers = append(s.providers, next)
		}
		if err := s.saveProviders(); err != nil {
			s.setMessage("Could not save provider: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		if s.activeID == "" {
			s.activeID = id
			_ = s.kv.Set("active_provider", s.activeID)
		}
		s.syncProviderAdapter()
		s.view = settingsViewList
		if checkErr != nil {
			s.setMessage("Connected to "+name+", but connection could not be verified: "+checkErr.Error(), settingsYellow)
		} else {
			s.setMessage("Connected to "+name, settingsGreen)
		}
		s.resetForm()
		s.refresh()
		return name, nil
	})

	s.api.Command("settings.provider.delete", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		index, p := s.findProvider(id)
		if index < 0 || p == nil {
			return nil, nil
		}
		if mapBool(p, "has_secret") {
			if err := s.secrets.Delete(id); err != nil {
				s.setMessage("Could not remove stored credential: "+err.Error(), settingsRed)
				s.refresh()
				return nil, nil
			}
		}
		name := mapString(p, "name")
		s.providers = append(s.providers[:index], s.providers[index+1:]...)
		if s.activeID == id {
			s.activeID = ""
			_ = s.kv.Set("active_provider", "")
		}
		if err := s.saveProviders(); err != nil {
			s.setMessage("Could not save providers: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		s.syncProviderAdapter()
		s.setMessage("Deleted provider "+name, settingsGreen)
		s.refresh()
		return name, nil
	})

	s.api.Command("settings.provider.activate", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		index, p := s.findProvider(id)
		if index < 0 || p == nil {
			return nil, fmt.Errorf("provider %q not found", id)
		}
		if !mapBool(p, "has_secret") {
			s.setMessage("Configure an API key or sign in before selecting this provider", settingsRed)
			s.refresh()
			return nil, nil
		}
		s.activeID = id
		if err := s.kv.Set("active_provider", id); err != nil {
			s.setMessage("Could not save active provider: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		s.syncProviderAdapter()
		s.setMessage("Active provider set to "+mapString(p, "name"), settingsGreen)
		s.refresh()
		return id, nil
	})

	s.api.Command("settings.provider.test", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		_, p := s.findProvider(id)
		if p == nil {
			return nil, nil
		}
		key, ok, err := s.secrets.Get(id)
		if err != nil {
			s.setMessage("Could not read credential: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		if !ok || key == "" {
			s.setMessage("No credential saved for this provider", settingsRed)
			s.refresh()
			return nil, nil
		}
		_, err = checkProvider(ctx, mapString(p, "protocol"), mapString(p, "base_url"), key)
		if err != nil {
			s.setMessage("Connection failed: "+err.Error(), settingsRed)
		} else {
			s.setMessage("Connection succeeded for "+mapString(p, "name"), settingsGreen)
		}
		s.refresh()
		return nil, nil
	})

	s.api.Command("settings.form.test", func(ctx context.Context, args []any) (any, error) {
		protocol := s.form["protocol"]
		baseURL := strings.TrimRight(strings.TrimSpace(signalString(s.formBaseURLSig)), "/")
		key := strings.TrimSpace(signalString(s.formKeySig))
		if id := s.form["id"]; key == "" && id != "" {
			stored, ok, err := s.secrets.Get(id)
			if err == nil && ok {
				key = stored
			}
		}
		if err := validateBaseURL(baseURL); err != nil {
			s.setMessage(err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		if key == "" {
			s.setMessage("Enter an API key or token first", settingsRed)
			s.refresh()
			return nil, nil
		}
		_, err := checkProvider(ctx, protocol, baseURL, key)
		if err != nil {
			s.setMessage("Connection failed: "+err.Error(), settingsRed)
		} else {
			s.setMessage("Connection succeeded", settingsGreen)
		}
		s.refresh()
		return nil, nil
	})

	s.api.Command("settings.providers.list", func(ctx context.Context, args []any) (any, error) {
		out := make([]any, 0, len(s.providers))
		for _, p := range s.providers {
			out = append(out, map[string]any{
				"id":         mapString(p, "id"),
				"name":       mapString(p, "name"),
				"kind":       mapString(p, "kind"),
				"protocol":   mapString(p, "protocol"),
				"base_url":   mapString(p, "base_url"),
				"model":      mapString(p, "model"),
				"configured": mapBool(p, "has_secret"),
				"active":     mapString(p, "id") == s.activeID,
			})
		}
		return out, nil
	})

	s.api.Command("settings.model.complete", func(ctx context.Context, args []any) (any, error) {
		prompt := ""
		if len(args) > 0 {
			prompt, _ = args[0].(string)
		}
		if strings.TrimSpace(prompt) == "" {
			return nil, fmt.Errorf("prompt is required")
		}
		_, p := s.findProvider(s.activeID)
		if p == nil || !mapBool(p, "has_secret") {
			return nil, fmt.Errorf("no active configured model provider")
		}
		id := mapString(p, "id")
		key, ok, err := s.secrets.Get(id)
		if err != nil {
			return nil, err
		}
		if !ok || key == "" {
			return nil, fmt.Errorf("provider credential is missing")
		}
		return completeProvider(ctx, mapString(p, "protocol"), mapString(p, "base_url"), mapString(p, "model"), key, prompt)
	})
}

func providerRequestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, 4*time.Second)
}

func providerEndpoint(base, path string) string {
	return strings.TrimRight(strings.TrimSpace(base), "/") + path
}

func anthropicMessagesURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/messages"
	}
	return base + "/v1/messages"
}

func anthropicModelsURL(base string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(base, "/v1") {
		return base + "/models"
	}
	return base + "/v1/models"
}

func providerClient() *http.Client {
	return &http.Client{
		Timeout: 4 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return fmt.Errorf("provider redirects are not allowed")
		},
	}
}

func drainBody(resp *http.Response) {
	if resp == nil || resp.Body == nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
	_ = resp.Body.Close()
}

func checkProvider(ctx context.Context, protocol, baseURL, apiKey string) (int, error) {
	if err := validateBaseURL(baseURL); err != nil {
		return 0, err
	}
	reqCtx, cancel := providerRequestContext(ctx)
	defer cancel()
	var endpoint string
	switch protocol {
	case settingsProtocolAnthropic:
		endpoint = anthropicModelsURL(baseURL)
	case settingsProtocolGemini:
		endpoint = providerEndpoint(baseURL, "/models")
	default:
		endpoint = providerEndpoint(baseURL, "/models")
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("invalid provider request")
	}
	req.Header.Set("Accept", "application/json")
	switch protocol {
	case settingsProtocolAnthropic:
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
	case settingsProtocolGemini:
		req.Header.Set("x-goog-api-key", apiKey)
	default:
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := providerClient().Do(req)
	if err != nil {
		return 0, fmt.Errorf("request failed: %v", err)
	}
	status := resp.StatusCode
	drainBody(resp)
	if status >= 200 && status < 300 {
		return status, nil
	}
	return status, fmt.Errorf("provider returned HTTP %d", status)
}

func completeProvider(ctx context.Context, protocol, baseURL, model, apiKey, prompt string) (string, error) {
	if err := validateBaseURL(baseURL); err != nil {
		return "", err
	}
	if strings.TrimSpace(model) == "" {
		return "", fmt.Errorf("model is required")
	}
	reqCtx, cancel := providerRequestContext(ctx)
	defer cancel()
	var endpoint string
	var payload any
	headers := map[string]string{"Content-Type": "application/json", "Accept": "application/json"}
	switch protocol {
	case settingsProtocolAnthropic:
		endpoint = anthropicMessagesURL(baseURL)
		payload = map[string]any{
			"model":      model,
			"max_tokens": 512,
			"messages":   []any{map[string]any{"role": "user", "content": prompt}},
		}
		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
	case settingsProtocolGemini:
		endpoint = providerEndpoint(baseURL, "/models/"+url.PathEscape(model)+":generateContent")
		payload = map[string]any{
			"contents": []any{map[string]any{"parts": []any{map[string]any{"text": prompt}}}},
		}
		headers["x-goog-api-key"] = apiKey
	default:
		endpoint = providerEndpoint(baseURL, "/chat/completions")
		payload = map[string]any{
			"model":    model,
			"messages": []any{map[string]any{"role": "user", "content": prompt}},
		}
		headers["Authorization"] = "Bearer " + apiKey
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode provider request failed")
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return "", fmt.Errorf("invalid provider request")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := providerClient().Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return "", fmt.Errorf("read provider response failed")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("provider returned HTTP %d", resp.StatusCode)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return "", fmt.Errorf("provider returned invalid JSON")
	}
	switch protocol {
	case settingsProtocolAnthropic:
		content, _ := root["content"].([]any)
		if len(content) > 0 {
			block, _ := content[0].(map[string]any)
			if text, _ := block["text"].(string); text != "" {
				return text, nil
			}
		}
	case settingsProtocolGemini:
		candidates, _ := root["candidates"].([]any)
		if len(candidates) > 0 {
			candidate, _ := candidates[0].(map[string]any)
			content, _ := candidate["content"].(map[string]any)
			parts, _ := content["parts"].([]any)
			if len(parts) > 0 {
				part, _ := parts[0].(map[string]any)
				if text, _ := part["text"].(string); text != "" {
					return text, nil
				}
			}
		}
	default:
		choices, _ := root["choices"].([]any)
		if len(choices) > 0 {
			choice, _ := choices[0].(map[string]any)
			message, _ := choice["message"].(map[string]any)
			if text, _ := message["content"].(string); text != "" {
				return text, nil
			}
		}
	}
	return "", fmt.Errorf("provider response did not contain text")
}

func (s *settingsPlugin) syncProviderAdapter() {
	if s.adapterDispose != nil {
		s.adapterDispose()
		s.adapterDispose = nil
	}
	_, p := s.findProvider(s.activeID)
	if p == nil || !mapBool(p, "has_secret") {
		s.adapter = nil
		return
	}
	model := strings.TrimSpace(mapString(p, "model"))
	if model == "" {
		model = "default"
	}
	adapter := &providerAdapter{settings: s, sinks: map[string]pluginapi.AgentStreamSink{}}
	s.adapter = adapter
	s.adapterDispose = s.api.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          providerAdapterID,
		DisplayName: "Model Provider",
		Description: "Direct API model provider configured in Settings (" + mapString(p, "name") + ").",
		Priority:    100,
		Capabilities: pluginapi.AgentCapabilities{
			Streaming: true,
			Resume:    true,
			Cancel:    true,
			Options:   true,
		},
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: model, Choices: []string{model}, ChoiceLabels: []string{model}, Category: "model"},
		},
	}, adapter)
}

type providerAdapter struct {
	settings *settingsPlugin
	sinks    map[string]pluginapi.AgentStreamSink
}

func (a *providerAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	_, p := a.settings.findProvider(a.settings.activeID)
	if p == nil || !mapBool(p, "has_secret") {
		return pluginapi.AgentProbeResult{Available: false, Detail: "No configured model provider"}, nil
	}
	return pluginapi.AgentProbeResult{Available: true, Version: "provider-1", Detail: mapString(p, "name")}, nil
}

func (a *providerAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	if req.Sink != nil {
		a.sinks[req.SessionID] = req.Sink
	}
	ref := req.BackendRef
	if ref == nil {
		ref = map[string]any{}
	}
	ref["provider_id"] = a.settings.activeID
	_, p := a.settings.findProvider(a.settings.activeID)
	model := "default"
	if p != nil {
		if m := strings.TrimSpace(mapString(p, "model")); m != "" {
			model = m
		}
	}
	return pluginapi.AgentOpenResult{
		BackendRef: ref,
		Options: []pluginapi.AgentOption{
			{ID: "model", Label: "Model", Value: model, Choices: []string{model}, ChoiceLabels: []string{model}, Category: "model"},
		},
		Title: "Model Provider session",
	}, nil
}

func (a *providerAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	sink := a.sinks[req.SessionID]
	if sink == nil {
		return fmt.Errorf("model provider session is not open")
	}
	_, p := a.settings.findProvider(a.settings.activeID)
	if p == nil || !mapBool(p, "has_secret") {
		return fmt.Errorf("no configured model provider")
	}
	id := mapString(p, "id")
	key, ok, err := a.settings.secrets.Get(id)
	if err != nil {
		return err
	}
	if !ok || key == "" {
		return fmt.Errorf("provider credential is missing")
	}
	reply, err := completeProvider(ctx, mapString(p, "protocol"), mapString(p, "base_url"), mapString(p, "model"), key, req.Text)
	if err != nil {
		return err
	}
	blockID := req.TurnID + ":text"
	sink.EmitTextDelta(req.SessionID, req.TurnID, blockID, "assistant", reply)
	sink.Emit([]pluginapi.AgentEvent{{
		Type:      "turn_done",
		SessionID: req.SessionID,
		TurnID:    req.TurnID,
		Payload: map[string]any{
			"reason": "stop",
		},
	}})
	return nil
}

func (a *providerAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	return nil
}

func (a *providerAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	return nil
}

func (a *providerAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	return nil
}

func (a *providerAdapter) CloseSession(ctx context.Context, sessionID string) error {
	delete(a.sinks, sessionID)
	return nil
}

// ---- UI ----

func settingsFooterButton() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "settings-footer",
		Props: map[string]any{"gap": 6},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeBox,
				ID:    "settings-footer-divider",
				Props: map[string]any{"height": 1, "bg": settingsBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
			{
				Type: uidesc.TypeButton,
				ID:   "setting-button",
				Props: map[string]any{
					"text": "", "label": "setting", "color": settingsText, "plain": true, "hoverBg": "#242424",
					"padding": []int{7, 8}, "radius": 8, "fontSize": 13,
					"gap": 9, "align": "center", "justify": "start",
				},
				Bind: map[string]string{"color": "signal:theme.text"},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "settings.open"},
				},
				Children: []uidesc.DescNode{
					iconNode("setting-button-icon", "settings", 15, settingsMuted, "signal:theme.muted"),
					{
						Type:  uidesc.TypeText,
						ID:    "setting-button-label",
						Props: map[string]any{"text": "setting", "color": settingsText, "fontSize": 13},
						Bind:  map[string]string{"color": "signal:theme.text"},
					},
				},
			},
		},
	}
}

func (s *settingsPlugin) page() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "settings-root",
		Props: map[string]any{"fill": true, "gap": 0, "bg": settingsBg, "align": "stretch"},
		Children: []uidesc.DescNode{
			s.sidebar(),
			{
				Type:  uidesc.TypeColumn,
				ID:    "settings-main",
				Props: map[string]any{"flex": 1, "gap": 12, "bg": settingsBg, "padding": []int{24, 20}},
				Children: []uidesc.DescNode{
					s.header(),
					{
						Type: uidesc.TypeShow,
						ID:   "settings-message-show",
						Bind: map[string]string{"when": "signal:settings.message"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "settings-message",
								Props: map[string]any{"text": "", "color": settingsGreen, "fontSize": 12},
								Bind:  map[string]string{"text": "signal:settings.message", "color": "signal:settings.message_color"},
							},
						},
					},
					{
						Type:  uidesc.TypeScroll,
						ID:    "settings-scroll",
						Props: map[string]any{"flex": 1, "gap": 0},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "settings-content",
								Props: map[string]any{"gap": 12},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeShow,
										ID:   "settings-general-show",
										Bind: map[string]string{"when": "eq:signal:settings.tab=general"},
										Children: []uidesc.DescNode{
											s.generalContent(),
										},
									},
									{
										Type: uidesc.TypeShow,
										ID:   "settings-model-show",
										Bind: map[string]string{"when": "eq:signal:settings.tab=model"},
										Children: []uidesc.DescNode{
											s.modelContent(),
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

func (s *settingsPlugin) sidebar() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "settings-sidebar",
		Props: map[string]any{"width": 200, "bg": settingsSidebarBg, "padding": []int{14, 14}, "gap": 8},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "settings-sidebar-title",
				Props: map[string]any{"text": "Settings", "color": settingsText, "fontSize": 18, "bold": true, "padding": []int{4, 6}},
			},
			{
				Type: uidesc.TypeFor,
				ID:   "settings-tabs",
				Bind: map[string]string{"items": "signal:settings.tabs"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeButton,
						ID:   "settings-tab-button",
						Props: map[string]any{
							"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": settingsHoverBg,
							"padding": []int{9, 10}, "radius": 8, "fontSize": 13,
							"gap": 10, "align": "center", "justify": "start",
						},
						Bind: map[string]string{"bg": "item:bg", "color": "item:color", "text": "item:label", "label": "item:label"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "settings.tab.set", Args: []any{"item:id"}},
						},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeIcon,
								ID:    "settings-tab-icon",
								Props: map[string]any{"name": "general", "fontSize": float32(15), "color": settingsMuted},
								Bind:  map[string]string{"name": "item:icon", "color": "item:icon_color"},
							},
							{
								Type:  uidesc.TypeText,
								ID:    "settings-tab-label",
								Props: map[string]any{"text": "", "color": settingsText, "fontSize": 13},
								Bind:  map[string]string{"text": "item:label", "color": "item:color"},
							},
						},
					},
				},
			},
			{Type: uidesc.TypeSpacer, ID: "settings-sidebar-spacer"},
			{
				Type:  uidesc.TypeText,
				ID:    "settings-sidebar-version",
				Props: map[string]any{"text": "loomos", "color": settingsMuted, "fontSize": 11, "padding": []int{4, 6}},
			},
		},
	}
}

func (s *settingsPlugin) header() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "settings-header",
		Props: map[string]any{"gap": 8, "align": "center"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "settings-title",
				Props: map[string]any{"text": "General", "color": settingsText, "fontSize": 18, "bold": true, "flex": 1},
				Bind:  map[string]string{"text": "signal:settings.tab_title"},
			},
			{
				Type: uidesc.TypeButton,
				ID:   "settings-close-button",
				Props: map[string]any{
					"text": "", "label": "Close settings", "plain": true, "hoverBg": settingsHoverBg,
					"padding": []int{5, 7}, "radius": 6, "gap": 0, "align": "center", "justify": "center",
				},
				On: map[string]uidesc.CommandRef{"click": {Command: "settings.close"}},
				Children: []uidesc.DescNode{
					iconNode("settings-close-icon", "x", 14, settingsMuted, ""),
				},
			},
		},
	}
}

func (s *settingsPlugin) generalContent() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "settings-general-content",
		Props: map[string]any{"gap": 12},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "settings-general-preview-note",
				Props: map[string]any{"text": "Appearance preferences are UI previews; applying them to the interface is coming later.", "color": settingsMuted, "fontSize": 11},
			},
			settingsPreferenceCard("Language", "Interface language", "signal:settings.language_options", "language"),
			settingsPreferenceCard("Font", "Interface font family", "signal:settings.font_options", "font"),
			settingsPreferenceCard("Theme", "Color appearance", "signal:settings.theme_options", "theme"),
		},
	}
}

func settingsPreferenceCard(label, description, optionsSignal, group string) uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "settings-card-" + group,
		Props: map[string]any{"bg": settingsPanelBg, "padding": 14, "gap": 10, "radius": 12, "border": 1, "borderColor": settingsBorder},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "settings-card-" + group + "-row",
				Props: map[string]any{"gap": 12, "align": "center", "justify": "space-between"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-card-" + group + "-labels",
						Props: map[string]any{"gap": 2, "flex": 1},
						Children: []uidesc.DescNode{
							{Type: uidesc.TypeText, ID: "settings-card-" + group + "-label", Props: map[string]any{"text": label, "color": settingsText, "fontSize": 13, "bold": true}},
							{Type: uidesc.TypeText, ID: "settings-card-" + group + "-desc", Props: map[string]any{"text": description, "color": settingsMuted, "fontSize": 11}},
						},
					},
					{
						Type:  uidesc.TypeRow,
						ID:    "settings-card-" + group + "-options",
						Props: map[string]any{"gap": 6, "align": "center"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeFor,
								ID:   "settings-card-" + group + "-option-list",
								Bind: map[string]string{"items": optionsSignal},
								Children: []uidesc.DescNode{
									settingsOptionButton(group),
								},
							},
						},
					},
				},
			},
		},
	}
}

func settingsOptionButton(group string) uidesc.DescNode {
	command := "settings.general.set"
	args := []any{group, "item:value"}
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   "settings-option-" + group,
		Props: map[string]any{
			"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": settingsHoverBg,
			"padding": []int{6, 9}, "radius": 7, "fontSize": 12,
			"gap": 0, "align": "center", "justify": "center",
		},
		Bind: map[string]string{"text": "item:label", "label": "item:label", "color": "item:color", "bg": "item:bg"},
		On:   map[string]uidesc.CommandRef{"click": {Command: command, Args: args}},
	}
}

func (s *settingsPlugin) modelContent() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "settings-model-content",
		Props: map[string]any{"gap": 12},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "settings-model-description",
				Props: map[string]any{"text": "Configure model providers. Credentials are stored in your OS keychain through the host secret store and are never stored in plugin KV.", "color": settingsMuted, "fontSize": 12},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "settings-model-list-show",
				Bind: map[string]string{"when": "eq:signal:settings.view=list"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-model-list",
						Props: map[string]any{"gap": 10},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "settings-active-provider",
								Props: map[string]any{"text": "No active provider selected", "color": settingsMuted, "fontSize": 11},
								Bind:  map[string]string{"text": "signal:settings.active_label"},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "settings-providers-empty-show",
								Bind: map[string]string{"when": "signal:settings.providers_empty"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "settings-providers-empty",
										Props: map[string]any{"text": "No model providers configured yet.", "color": settingsMuted, "fontSize": 12, "padding": []int{8, 0}},
									},
								},
							},
							{
								Type: uidesc.TypeFor,
								ID:   "settings-provider-list",
								Bind: map[string]string{"items": "signal:settings.providers"},
								Children: []uidesc.DescNode{
									providerCard(),
								},
							},
							{
								Type: uidesc.TypeButton,
								ID:   "settings-add-provider-button",
								Props: map[string]any{
									"text": "+ Add Model Provider", "label": "Add model provider",
									"color": settingsText, "plain": true, "hoverBg": settingsCardBg,
									"bg": settingsPanelBg, "border": 1, "borderColor": settingsBorder,
									"padding": []int{12, 12}, "radius": 10, "fontSize": 13,
									"align": "center", "justify": "center",
								},
								On: map[string]uidesc.CommandRef{"click": {Command: "settings.provider.add", Args: []any{settingsKindAPI}}},
							},
							{
								Type:  uidesc.TypeRow,
								ID:    "settings-add-account-row",
								Props: map[string]any{"gap": 8, "align": "center"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeButton,
										ID:   "settings-add-account-button",
										Props: map[string]any{
											"text": "Sign in with an account provider", "label": "Sign in with an account provider",
											"color": settingsMuted, "plain": true, "hoverBg": settingsCardBg,
											"padding": []int{8, 8}, "radius": 8, "fontSize": 12,
										},
										On: map[string]uidesc.CommandRef{"click": {Command: "settings.provider.add", Args: []any{settingsKindAccount}}},
									},
								},
							},
						},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "settings-model-form-show",
				Bind: map[string]string{"when": "not:eq:signal:settings.view=list"},
				Children: []uidesc.DescNode{
					s.providerForm(),
				},
			},
		},
	}
}

func providerCard() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeColumn,
		ID:   "settings-provider-card",
		Props: map[string]any{
			"bg": settingsPanelBg, "padding": []int{12, 14}, "gap": 8,
			"radius": 12, "border": 1, "borderColor": settingsBorder,
		},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "settings-provider-row",
				Props: map[string]any{"gap": 10, "align": "center"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-provider-info",
						Props: map[string]any{"gap": 3, "flex": 1},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeRow,
								ID:    "settings-provider-title-row",
								Props: map[string]any{"gap": 8, "align": "center"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "settings-provider-name",
										Props: map[string]any{"text": "", "color": settingsText, "fontSize": 13, "bold": true},
										Bind:  map[string]string{"text": "item:name"},
									},
									{
										Type:  uidesc.TypeText,
										ID:    "settings-provider-status",
										Props: map[string]any{"text": "", "color": settingsGreen, "fontSize": 11},
										Bind:  map[string]string{"text": "item:status_text", "color": "item:status_color"},
									},
								},
							},
							{
								Type:  uidesc.TypeText,
								ID:    "settings-provider-detail",
								Props: map[string]any{"text": "", "color": settingsMuted, "fontSize": 11},
								Bind:  map[string]string{"text": "item:detail"},
							},
						},
					},
					{
						Type:  uidesc.TypeRow,
						ID:    "settings-provider-actions",
						Props: map[string]any{"gap": 4, "align": "center"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeShow,
								ID:   "settings-provider-account-actions-show",
								Bind: map[string]string{"when": "item:is_account"},
								Children: []uidesc.DescNode{
									providerActionButton("settings-provider-signin-button", "Sign in", "settings.provider.signin", settingsText),
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "settings-provider-api-actions-show",
								Bind: map[string]string{"when": "item:is_api_key"},
								Children: []uidesc.DescNode{
									providerActionButton("settings-provider-edit-button", "Edit", "settings.provider.edit", settingsText),
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "settings-provider-activate-show",
								Bind: map[string]string{"when": "item:can_activate"},
								Children: []uidesc.DescNode{
									providerActionButton("settings-provider-activate-button", "Use", "settings.provider.activate", settingsText),
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "settings-provider-active-show",
								Bind: map[string]string{"when": "item:is_active"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "settings-provider-active-badge",
										Props: map[string]any{"text": "Active", "color": settingsAccent, "fontSize": 11, "padding": []int{3, 4}},
									},
								},
							},
							providerActionButton("settings-provider-delete-button", "Delete", "settings.provider.delete", settingsRed),
						},
					},
				},
			},
		},
	}
}

func providerActionButton(id, label, command, color string) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": label, "label": label, "plain": true, "hoverBg": settingsHoverBg,
			"color": color, "padding": []int{4, 7}, "radius": 6, "fontSize": 11,
		},
		On: map[string]uidesc.CommandRef{
			"click": {Command: command, Args: []any{"item:id"}},
		},
	}
}

func (s *settingsPlugin) providerForm() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "settings-provider-form",
		Props: map[string]any{"bg": settingsPanelBg, "padding": 14, "gap": 12, "radius": 12, "border": 1, "borderColor": settingsBorder},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "settings-form-header",
				Props: map[string]any{"gap": 8, "align": "center"},
				Children: []uidesc.DescNode{
					iconButtonNode("settings-form-back", "arrow-left", "Back to providers", "settings.view.list", nil),
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-form-heading",
						Props: map[string]any{"gap": 2, "flex": 1},
						Children: []uidesc.DescNode{
							{Type: uidesc.TypeText, ID: "settings-form-title", Props: map[string]any{"text": "", "color": settingsText, "fontSize": 15, "bold": true}, Bind: map[string]string{"text": "signal:settings.form_title"}},
							{Type: uidesc.TypeText, ID: "settings-form-subtitle", Props: map[string]any{"text": "", "color": settingsMuted, "fontSize": 11}, Bind: map[string]string{"text": "signal:settings.form_subtitle"}},
						},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "settings-form-kind-show",
				Bind: map[string]string{"when": "or:eq:signal:settings.view=add|eq:signal:settings.view=account"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-form-kind",
						Props: map[string]any{"gap": 6},
						Children: []uidesc.DescNode{
							{Type: uidesc.TypeText, ID: "settings-form-kind-label", Props: map[string]any{"text": "Provider type", "color": settingsMuted, "fontSize": 11}},
							{
								Type:  uidesc.TypeRow,
								ID:    "settings-form-kind-options",
								Props: map[string]any{"gap": 6, "align": "center"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeFor,
										ID:   "settings-form-kind-list",
										Bind: map[string]string{"items": "signal:settings.form.kind_options"},
										Children: []uidesc.DescNode{
											formToggleButton("settings-form-kind-button", "settings.form.kind", "item:value"),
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
				ID:   "settings-form-account-presets-show",
				Bind: map[string]string{"when": "eq:signal:settings.view=account"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-form-account-presets",
						Props: map[string]any{"gap": 6},
						Children: []uidesc.DescNode{
							{Type: uidesc.TypeText, ID: "settings-form-preset-label", Props: map[string]any{"text": "Choose a provider account", "color": settingsMuted, "fontSize": 11}},
							presetButtonRow(0),
							presetButtonRow(3),
						},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "settings-form-api-presets-show",
				Bind: map[string]string{"when": "eq:signal:settings.view=add"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-form-api-presets",
						Props: map[string]any{"gap": 6},
						Children: []uidesc.DescNode{
							{Type: uidesc.TypeText, ID: "settings-form-api-preset-label", Props: map[string]any{"text": "Quick presets", "color": settingsMuted, "fontSize": 11}},
							presetButtonRow(0),
							presetButtonRow(3),
						},
					},
				},
			},
			settingsFormInput("settings-form-name", "Provider name", "e.g. DeepSeek API", "signal:settings.form.name", false),
			{
				Type:  uidesc.TypeColumn,
				ID:    "settings-form-protocol-field",
				Props: map[string]any{"gap": 6},
				Children: []uidesc.DescNode{
					{Type: uidesc.TypeText, ID: "settings-form-protocol-label", Props: map[string]any{"text": "Protocol", "color": settingsMuted, "fontSize": 11}},
					{
						Type:  uidesc.TypeRow,
						ID:    "settings-form-protocol-options",
						Props: map[string]any{"gap": 6, "align": "center"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeFor,
								ID:   "settings-form-protocol-list",
								Bind: map[string]string{"items": "signal:settings.form.protocol_options"},
								Children: []uidesc.DescNode{
									formToggleButton("settings-form-protocol-button", "settings.form.protocol.set", "item:value"),
								},
							},
						},
					},
				},
			},
			settingsFormInput("settings-form-base-url", "Base URL", "https://api.openai.com/v1", "signal:settings.form.base_url", false),
			settingsFormInput("settings-form-model", "Model", "e.g. gpt-5", "signal:settings.form.model", false),
			{
				Type: uidesc.TypeShow,
				ID:   "settings-form-api-key-show",
				Bind: map[string]string{"when": "not:eq:signal:settings.view=account"},
				Children: []uidesc.DescNode{
					settingsFormInput("settings-form-api-key", "API key", "Enter API key (hidden)", "signal:settings.form.key", true),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "settings-form-account-token-show",
				Bind: map[string]string{"when": "eq:signal:settings.view=account"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "settings-form-account-actions",
						Props: map[string]any{"gap": 10},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeRow,
								ID:    "settings-form-account-open-row",
								Props: map[string]any{"gap": 8, "align": "center"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeButton,
										ID:   "settings-account-open-button",
										Props: map[string]any{
											"text": "Open provider page", "label": "Open provider sign-in page",
											"color": settingsText, "plain": true, "hoverBg": settingsCardBg,
											"bg": settingsCardBg, "padding": []int{8, 10}, "radius": 8, "fontSize": 12,
										},
										On: map[string]uidesc.CommandRef{"click": {Command: "settings.account.open_url"}},
									},
								},
							},
							settingsFormInput("settings-form-account-token", "Access token or API key", "Paste the credential from the provider (hidden)", "signal:settings.form.key", true),
						},
					},
				},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "settings-form-buttons",
				Props: map[string]any{"gap": 8, "align": "center"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeButton,
						ID:   "settings-form-test-button",
						Props: map[string]any{
							"text": "Test connection", "label": "Test connection",
							"plain": true, "hoverBg": settingsHoverBg, "color": settingsText,
							"bg": settingsCardBg, "padding": []int{8, 12}, "radius": 8, "fontSize": 12,
						},
						On: map[string]uidesc.CommandRef{"click": {Command: "settings.form.test"}},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "settings-form-save-show",
						Bind: map[string]string{"when": "not:eq:signal:settings.view=account"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeButton,
								ID:   "settings-form-save-button",
								Props: map[string]any{
									"text": "Save provider", "label": "Save provider",
									"plain": true, "hoverBg": "#3f5bd6", "color": "#ffffff",
									"bg": settingsAccent, "padding": []int{8, 14}, "radius": 8, "fontSize": 12,
								},
								On: map[string]uidesc.CommandRef{"click": {Command: "settings.provider.save"}},
							},
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "settings-form-complete-show",
						Bind: map[string]string{"when": "eq:signal:settings.view=account"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeButton,
								ID:   "settings-form-complete-button",
								Props: map[string]any{
									"text": "Connect provider", "label": "Connect provider",
									"plain": true, "hoverBg": "#3f5bd6", "color": "#ffffff",
									"bg": settingsAccent, "padding": []int{8, 14}, "radius": 8, "fontSize": 12,
								},
								On: map[string]uidesc.CommandRef{"click": {Command: "settings.account.complete"}},
							},
						},
					},
					{
						Type: uidesc.TypeButton,
						ID:   "settings-form-cancel-button",
						Props: map[string]any{
							"text": "Cancel", "label": "Cancel",
							"plain": true, "hoverBg": settingsHoverBg, "color": settingsMuted,
							"padding": []int{8, 12}, "radius": 8, "fontSize": 12,
						},
						On: map[string]uidesc.CommandRef{"click": {Command: "settings.view.list"}},
					},
				},
			},
		},
	}
}

func settingsFormInput(id, label, placeholder, signalExpr string, password bool) uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    id + "-field",
		Props: map[string]any{"gap": 6},
		Children: []uidesc.DescNode{
			{Type: uidesc.TypeText, ID: id + "-label", Props: map[string]any{"text": label, "color": settingsMuted, "fontSize": 11}},
			{
				Type: uidesc.TypeTextInput,
				ID:   id + "-input",
				Props: map[string]any{
					"placeholder": placeholder, "label": label + " input", "password": password,
					"bg": settingsBg, "color": settingsText, "fontSize": 13,
					"padding": []int{8, 10}, "radius": 8, "border": 1, "borderColor": settingsBorder,
				},
				Bind: map[string]string{"value": signalExpr},
			},
		},
	}
}

func formToggleButton(id, command, valueExpr string) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": settingsHoverBg,
			"padding": []int{6, 10}, "radius": 7, "fontSize": 12,
			"gap": 0, "align": "center", "justify": "center",
		},
		Bind: map[string]string{"text": "item:label", "label": "item:label", "color": "item:color", "bg": "item:bg"},
		On:   map[string]uidesc.CommandRef{"click": {Command: command, Args: []any{valueExpr}}},
	}
}

func presetButtonRow(start int) uidesc.DescNode {
	children := make([]uidesc.DescNode, 0, 3)
	for i := start; i < start+3 && i < len(settingsPresets); i++ {
		p := settingsPresets[i]
		children = append(children, uidesc.DescNode{
			Type: uidesc.TypeButton,
			ID:   "settings-preset-" + p.ID,
			Props: map[string]any{
				"text": p.Name, "label": "Use " + p.Name + " preset",
				"plain": true, "hoverBg": settingsCardBg, "color": settingsText,
				"bg": settingsCardBg, "padding": []int{6, 10}, "radius": 8,
				"fontSize": 12, "flex": 1, "align": "center", "justify": "center",
			},
			On: map[string]uidesc.CommandRef{
				"click": {Command: "settings.form.preset", Args: []any{p.ID}},
			},
		})
	}
	return uidesc.DescNode{
		Type:     uidesc.TypeRow,
		ID:       fmt.Sprintf("settings-preset-row-%d", start),
		Props:    map[string]any{"gap": 6, "align": "center"},
		Children: children,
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

func iconButtonNode(id, iconName, label, command string, args []any) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": "", "label": label, "color": settingsMuted, "plain": true, "hoverBg": settingsHoverBg,
			"padding": []int{5, 7}, "radius": 6, "gap": 0, "align": "center", "justify": "center",
		},
		On: map[string]uidesc.CommandRef{"click": {Command: command, Args: args}},
		Children: []uidesc.DescNode{
			iconNode(id+"-icon", iconName, 14, settingsMuted, ""),
		},
	}
}
