package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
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
	settingsTabAgent   = "agent"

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
	Models      []string
	LoginURL    string
	Description string
}

var settingsPresets = []providerPreset{
	{ID: "openai", Name: "OpenAI", Protocol: settingsProtocolOpenAI, BaseURL: "https://api.openai.com/v1", Model: "gpt-5", Models: []string{"gpt-5", "gpt-5-mini", "gpt-4.1", "o3", "o4-mini"}, LoginURL: "https://platform.openai.com/api-keys", Description: "OpenAI API and ChatGPT account"},
	{ID: "anthropic", Name: "Anthropic", Protocol: settingsProtocolAnthropic, BaseURL: "https://api.anthropic.com", Model: "claude-sonnet-4-5", Models: []string{"claude-sonnet-4-5", "claude-opus-4-1", "claude-haiku-4-5"}, LoginURL: "https://console.anthropic.com/settings/keys", Description: "Claude API and account"},
	{ID: "gemini", Name: "Google Gemini", Protocol: settingsProtocolGemini, BaseURL: "https://generativelanguage.googleapis.com/v1beta", Model: "gemini-2.5-pro", Models: []string{"gemini-2.5-pro", "gemini-2.5-flash", "gemini-2.0-flash"}, LoginURL: "https://aistudio.google.com/apikey", Description: "Google AI Studio Gemini"},
	{ID: "deepseek", Name: "DeepSeek", Protocol: settingsProtocolOpenAI, BaseURL: "https://api.deepseek.com", Model: "deepseek-chat", Models: []string{"deepseek-chat", "deepseek-reasoner"}, LoginURL: "https://platform.deepseek.com/api_keys", Description: "DeepSeek platform account"},
	{ID: "opencode", Name: "OpenCode", Protocol: settingsProtocolOpenAI, BaseURL: "https://opencode.ai/zen/v1", Model: "grok-code", Models: []string{"grok-code"}, LoginURL: "https://opencode.ai/auth", Description: "OpenCode Zen account"},
	{ID: "minimax", Name: "MiniMax CN", Protocol: settingsProtocolAnthropic, BaseURL: "https://api.minimaxi.com/anthropic", Model: "MiniMax-M4", Models: []string{"MiniMax-M4", "MiniMax-M3.1-Flash", "MiniMax-M3", "MiniMax-M2.5", "MiniMax-M2.5-highspeed"}, LoginURL: "https://platform.minimaxi.com/user-center/basic-information/interface-key", Description: "MiniMax China platform"},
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

	tab        string
	view       string
	message    string
	msgCol     string
	form       map[string]string
	formModels []string

	tabSig               pluginapi.Signal
	tabTitleSig          pluginapi.Signal
	tabsSig              pluginapi.Signal
	viewSig              pluginapi.Signal
	messageSig           pluginapi.Signal
	messageColorSig      pluginapi.Signal
	providersSig         pluginapi.Signal
	providersEmptySig    pluginapi.Signal
	activeLabelSig       pluginapi.Signal
	hasActiveProviderSig pluginapi.Signal
	activeModelsSubSig   pluginapi.Signal
	activeModelsSig      pluginapi.Signal
	languageSig          pluginapi.Signal
	fontSig              pluginapi.Signal
	themeSig             pluginapi.Signal
	formTitleSig         pluginapi.Signal
	formSubtitleSig      pluginapi.Signal
	formKindOptSig       pluginapi.Signal
	formProtoOptSig      pluginapi.Signal
	formNameSig          pluginapi.Signal
	formBaseURLSig       pluginapi.Signal
	formModelSig         pluginapi.Signal
	formKeySig           pluginapi.Signal
	formHasModelsSig     pluginapi.Signal
	formModelsSig        pluginapi.Signal

	adapterDispose   pluginapi.Disposer
	adapter          *providerAdapter
	piCatalogStamp   string
	piCatalogDataDir string
	piDataFiles      []piDataFileMeta
	piDataFilesDone  bool
	piLocalDone      bool
	piLoadedFiles    map[string][]piCatalogEntry
	piHostSlugs      map[string][]string
	piStoreEntries   []piCatalogEntry
	piUserEntries    []piCatalogEntry
	piResolvedCache  map[string]modelThinkingProfile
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
	if s.hasActiveProviderSig, err = registerSettingSignal(s.api, "settings.has_active_provider", false); err != nil {
		return err
	}
	if s.activeModelsSubSig, err = registerSettingSignal(s.api, "settings.active_models_subtitle", ""); err != nil {
		return err
	}
	if s.activeModelsSig, err = registerSettingSignal(s.api, "settings.active_models", []any{}); err != nil {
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
	if s.formHasModelsSig, err = registerSettingSignal(s.api, "settings.form.has_models", false); err != nil {
		return err
	}
	if s.formModelsSig, err = registerSettingSignal(s.api, "settings.form.models", []any{}); err != nil {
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

func mergeModelLists(primary string, lists ...[]string) []string {
	seen := map[string]bool{}
	out := make([]string, 0)
	add := func(m string) {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			return
		}
		seen[m] = true
		out = append(out, m)
	}
	add(primary)
	for _, list := range lists {
		for _, m := range list {
			add(m)
		}
	}
	return out
}

func stringSliceFromAny(raw any) []string {
	if raw == nil {
		return nil
	}
	switch list := raw.(type) {
	case []string:
		return append([]string(nil), list...)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	}
	return nil
}

func stringSliceToAny(list []string) []any {
	out := make([]any, 0, len(list))
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		out = append(out, s)
	}
	return out
}

func presetForBaseURL(baseURL string) (providerPreset, bool) {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return providerPreset{}, false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	switch host {
	case "api.minimaxi.com", "api.minimax.cn", "api.minimax.io", "api.minimax.chat":
		return findPreset("minimax")
	case "api.deepseek.com":
		return findPreset("deepseek")
	case "api.openai.com":
		return findPreset("openai")
	case "api.anthropic.com":
		return findPreset("anthropic")
	case "generativelanguage.googleapis.com":
		return findPreset("gemini")
	case "opencode.ai":
		return findPreset("opencode")
	}
	return providerPreset{}, false
}

func fallbackModelsForProvider(protocol, baseURL, configuredModel string) []string {
	if preset, ok := presetForBaseURL(baseURL); ok && len(preset.Models) > 0 {
		return mergeModelLists(configuredModel, preset.Models)
	}
	return mergeModelLists(configuredModel)
}

func (s *settingsPlugin) fallbackModelsForProvider(protocol, baseURL, configuredModel string) []string {
	agentDir, dataDir := s.resetPiCatalogIfNeeded()
	s.ensurePiLocalStores(agentDir)
	host := urlHost(baseURL)
	var catalogModels []string
	if host != "" && !isLoopbackHost(host) {
		for _, e := range s.piUserEntries {
			if e.Host == host {
				catalogModels = append(catalogModels, e.ID)
			}
		}
		for _, e := range s.piStoreEntries {
			if e.Host == host {
				catalogModels = append(catalogModels, e.ID)
			}
		}
		for _, meta := range s.piDataFilesForHost(dataDir, host) {
			for _, e := range s.loadPiDataFile(meta) {
				if e.Host == host {
					catalogModels = append(catalogModels, e.ID)
				}
			}
		}
	}
	if len(catalogModels) > 0 {
		return mergeModelLists(configuredModel, catalogModels, fallbackModelsForProvider(protocol, baseURL, configuredModel))
	}
	return fallbackModelsForProvider(protocol, baseURL, configuredModel)
}

func providerModels(p map[string]any) []string {
	if p == nil {
		return nil
	}
	configured := strings.TrimSpace(mapString(p, "model"))
	stored := stringSliceFromAny(p["models"])
	if len(stored) > 0 {
		return mergeModelLists(configured, stored)
	}
	return fallbackModelsForProvider(mapString(p, "protocol"), mapString(p, "base_url"), configured)
}

func defaultAccountProvider(id, name, presetID string) map[string]any {
	p, _ := findPreset(presetID)
	models := mergeModelLists(p.Model, p.Models)
	return map[string]any{
		"id":         id,
		"name":       name,
		"kind":       settingsKindAccount,
		"protocol":   p.Protocol,
		"base_url":   p.BaseURL,
		"model":      p.Model,
		"models":     stringSliceToAny(models),
		"login_url":  p.LoginURL,
		"has_secret": false,
		"key_hint":   "",
	}
}

func normalizeProvider(m map[string]any) map[string]any {
	protocol := stringOr(mapString(m, "protocol"), settingsProtocolOpenAI)
	baseURL := mapString(m, "base_url")
	model := mapString(m, "model")
	models := mergeModelLists(model, stringSliceFromAny(m["models"]))
	return map[string]any{
		"id":         mapString(m, "id"),
		"name":       mapString(m, "name"),
		"kind":       stringOr(mapString(m, "kind"), settingsKindAPI),
		"protocol":   protocol,
		"base_url":   baseURL,
		"model":      model,
		"models":     stringSliceToAny(models),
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
	s.formModels = nil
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
		settingsOptionRow("agent", "Agent", "agent", s.tab == settingsTabAgent),
	}
	s.tabsSig.Set(tabs)
	s.tabSig.Set(s.tab)
	switch s.tab {
	case settingsTabModel:
		s.tabTitleSig.Set("Model")
	case settingsTabAgent:
		s.tabTitleSig.Set("Agent")
	default:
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
		activeName := mapString(active, "name")
		activeModel := strings.TrimSpace(mapString(active, "model"))
		models := providerModels(active)
		s.activeLabelSig.Set("Active provider: " + activeName)
		s.hasActiveProviderSig.Set(true)
		sub := fmt.Sprintf("%s · %d models", activeName, len(models))
		if len(models) == 1 {
			sub = fmt.Sprintf("%s · 1 model", activeName)
		}
		s.activeModelsSubSig.Set(sub)
		modelRows := make([]any, 0, len(models))
		for _, m := range models {
			selected := m == activeModel
			bg := settingsCardBg
			color := settingsText
			display := m
			if selected {
				bg = settingsSelected
				color = "#ffffff"
				display = "✓ " + m
			}
			modelRows = append(modelRows, map[string]any{
				"value":         m,
				"label":         m,
				"display_label": display,
				"selected":      selected,
				"bg":            bg,
				"color":         color,
			})
		}
		s.activeModelsSig.Set(modelRows)
	} else {
		s.activeLabelSig.Set("No active provider selected")
		s.hasActiveProviderSig.Set(false)
		s.activeModelsSubSig.Set("")
		s.activeModelsSig.Set([]any{})
	}

	curFormModel := strings.TrimSpace(signalString(s.formModelSig))
	formModelRows := make([]any, 0, len(s.formModels))
	for _, m := range s.formModels {
		selected := m == curFormModel
		bg := settingsCardBg
		color := settingsText
		display := m
		if selected {
			bg = settingsSelected
			color = "#ffffff"
			display = "✓ " + m
		}
		formModelRows = append(formModelRows, map[string]any{
			"value":         m,
			"label":         m,
			"display_label": display,
			"selected":      selected,
			"bg":            bg,
			"color":         color,
		})
	}
	s.formHasModelsSig.Set(len(formModelRows) > 0)
	s.formModelsSig.Set(formModelRows)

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
		s.api.Emit("settings.opened", nil)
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
		if tab != settingsTabGeneral && tab != settingsTabModel && tab != settingsTabAgent {
			return nil, nil
		}
		s.tab = tab
		s.view = settingsViewList
		s.setMessage("", settingsMuted)
		s.resetForm()
		s.refresh()
		s.api.Emit("settings.tab.changed", tab)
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
		s.formModels = append([]string(nil), preset.Models...)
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
		s.formModels = providerModels(p)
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
		s.formModels = providerModels(p)
		s.view = settingsViewAccount
		s.setMessage("", settingsMuted)
		s.pushFormSignals()
		s.refresh()
		return id, nil
	})

	s.api.Command("settings.form.model.select", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		modelID, _ := args[0].(string)
		modelID = strings.TrimSpace(modelID)
		if modelID == "" {
			return nil, nil
		}
		s.form["model"] = modelID
		if s.formModelSig != nil {
			s.formModelSig.Set(modelID)
		}
		s.refresh()
		return modelID, nil
	})

	s.api.Command("settings.form.load_models", func(ctx context.Context, args []any) (any, error) {
		protocol := s.form["protocol"]
		baseURL := strings.TrimRight(strings.TrimSpace(signalString(s.formBaseURLSig)), "/")
		model := strings.TrimSpace(signalString(s.formModelSig))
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
		models, _, err := discoverProviderModels(ctx, protocol, baseURL, model, key)
		if err != nil {
			s.setMessage("Could not load models: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		s.formModels = models
		if model == "" && len(models) > 0 {
			s.form["model"] = models[0]
			if s.formModelSig != nil {
				s.formModelSig.Set(models[0])
			}
		}
		s.setMessage(fmt.Sprintf("Loaded %d models", len(models)), settingsGreen)
		s.refresh()
		return stringSliceToAny(models), nil
	})

	s.api.Command("settings.active.select_model", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		modelID, _ := args[0].(string)
		modelID = strings.TrimSpace(modelID)
		if modelID == "" {
			return nil, nil
		}
		index, p := s.findProvider(s.activeID)
		if index < 0 || p == nil {
			return nil, fmt.Errorf("no active provider selected")
		}
		models := mergeModelLists(modelID, providerModels(p))
		next := normalizeProvider(p)
		next["model"] = modelID
		next["models"] = stringSliceToAny(models)
		s.providers[index] = next
		if err := s.saveProviders(); err != nil {
			s.setMessage("Could not save selected model: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		s.syncProviderAdapter()
		s.setMessage("Active model set to "+modelID, settingsGreen)
		s.refresh()
		return modelID, nil
	})

	s.api.Command("settings.active.refresh_models", func(ctx context.Context, args []any) (any, error) {
		index, p := s.findProvider(s.activeID)
		if index < 0 || p == nil {
			s.setMessage("No active provider selected", settingsRed)
			s.refresh()
			return nil, nil
		}
		id := mapString(p, "id")
		key, ok, err := s.secrets.Get(id)
		if err != nil {
			s.setMessage("Could not read credential: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		if !ok || strings.TrimSpace(key) == "" {
			s.setMessage("No credential saved for this provider", settingsRed)
			s.refresh()
			return nil, nil
		}
		models, _, err := discoverProviderModels(ctx, mapString(p, "protocol"), mapString(p, "base_url"), mapString(p, "model"), strings.TrimSpace(key))
		if err != nil {
			s.setMessage("Could not refresh models: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		next := normalizeProvider(p)
		next["models"] = stringSliceToAny(models)
		s.providers[index] = next
		if err := s.saveProviders(); err != nil {
			s.setMessage("Could not save models: "+err.Error(), settingsRed)
			s.refresh()
			return nil, nil
		}
		s.syncProviderAdapter()
		s.setMessage(fmt.Sprintf("Loaded %d models for %s", len(models), mapString(p, "name")), settingsGreen)
		s.refresh()
		return stringSliceToAny(models), nil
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
		models := mergeModelLists(model, s.formModels, stringSliceFromAny(existing["models"]))
		if len(models) <= 1 {
			probeKey := key
			if probeKey == "" {
				if stored, ok, err := s.secrets.Get(id); err == nil && ok {
					probeKey = strings.TrimSpace(stored)
				}
			}
			if probeKey != "" {
				probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				discovered, _, discErr := discoverProviderModels(probeCtx, protocol, baseURL, model, probeKey)
				cancel()
				if discErr == nil && len(discovered) > 0 {
					models = mergeModelLists(model, discovered)
				} else {
					models = s.fallbackModelsForProvider(protocol, baseURL, model)
				}
			} else {
				models = s.fallbackModelsForProvider(protocol, baseURL, model)
			}
		}
		next := map[string]any{
			"id":         id,
			"name":       name,
			"kind":       settingsKindAPI,
			"protocol":   protocol,
			"base_url":   baseURL,
			"model":      model,
			"models":     stringSliceToAny(models),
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
		hasSecret := mapBool(existing, "has_secret")
		hint := mapString(existing, "key_hint")
		checkKey := token
		if index >= 0 && token == "" && hasSecret {
			if mapString(existing, "protocol") != protocol || strings.TrimRight(strings.TrimSpace(mapString(existing, "base_url")), "/") != baseURL {
				s.setMessage("Re-enter the access token or API key when changing protocol or base URL", settingsRed)
				s.refresh()
				return nil, nil
			}
			stored, ok, err := s.secrets.Get(id)
			if err != nil {
				s.setMessage("Could not read stored credential: "+err.Error(), settingsRed)
				s.refresh()
				return nil, nil
			}
			if !ok || strings.TrimSpace(stored) == "" {
				s.setMessage("Paste the access token or API key from your provider", settingsRed)
				s.refresh()
				return nil, nil
			}
			checkKey = strings.TrimSpace(stored)
		} else if token == "" {
			s.setMessage("Paste the access token or API key from your provider", settingsRed)
			s.refresh()
			return nil, nil
		}
		models, status, checkErr := discoverProviderModels(ctx, protocol, baseURL, model, checkKey)
		if checkErr != nil && (status == 401 || status == 403) {
			s.setMessage("Connection failed: provider rejected the credential (HTTP "+fmt.Sprint(status)+")", settingsRed)
			s.refresh()
			return nil, nil
		}
		if checkErr != nil || len(models) <= 1 {
			models = mergeModelLists(model, models, s.formModels, s.fallbackModelsForProvider(protocol, baseURL, model))
		}
		if index < 0 {
			id = s.newProviderID(name)
		}
		if token != "" {
			if err := s.secrets.Set(id, token); err != nil {
				s.setMessage("Could not store account token: "+err.Error(), settingsRed)
				s.refresh()
				return nil, nil
			}
			hasSecret = true
			hint = maskSecret(token)
		}
		next := map[string]any{
			"id":         id,
			"name":       name,
			"kind":       settingsKindAccount,
			"protocol":   protocol,
			"base_url":   baseURL,
			"model":      model,
			"models":     stringSliceToAny(models),
			"login_url":  s.form["login_url"],
			"has_secret": hasSecret,
			"key_hint":   hint,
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
		models := providerModels(p)
		if key, ok, err := s.secrets.Get(id); err == nil && ok && strings.TrimSpace(key) != "" {
			probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			discovered, _, discErr := discoverProviderModels(probeCtx, mapString(p, "protocol"), mapString(p, "base_url"), mapString(p, "model"), strings.TrimSpace(key))
			cancel()
			if discErr == nil && len(discovered) > 0 {
				models = discovered
			}
		}
		next := normalizeProvider(p)
		next["models"] = stringSliceToAny(models)
		s.providers[index] = next
		_ = s.saveProviders()
		s.syncProviderAdapter()
		s.setMessage(fmt.Sprintf("Active provider set to %s (%d models loaded)", mapString(p, "name"), len(models)), settingsGreen)
		s.refresh()
		return id, nil
	})

	s.api.Command("settings.provider.test", func(ctx context.Context, args []any) (any, error) {
		if len(args) == 0 {
			return nil, nil
		}
		id, _ := args[0].(string)
		index, p := s.findProvider(id)
		if index < 0 || p == nil {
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
		models, _, err := discoverProviderModels(ctx, mapString(p, "protocol"), mapString(p, "base_url"), mapString(p, "model"), key)
		if err != nil {
			s.setMessage("Connection failed: "+err.Error(), settingsRed)
		} else {
			if len(models) > 0 {
				next := normalizeProvider(p)
				next["models"] = stringSliceToAny(models)
				s.providers[index] = next
				_ = s.saveProviders()
				s.syncProviderAdapter()
			}
			s.setMessage(fmt.Sprintf("Connection succeeded for %s (%d models loaded)", mapString(p, "name"), len(models)), settingsGreen)
		}
		s.refresh()
		return nil, nil
	})

	s.api.Command("settings.form.test", func(ctx context.Context, args []any) (any, error) {
		protocol := s.form["protocol"]
		baseURL := strings.TrimRight(strings.TrimSpace(signalString(s.formBaseURLSig)), "/")
		model := strings.TrimSpace(signalString(s.formModelSig))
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
		models, _, err := discoverProviderModels(ctx, protocol, baseURL, model, key)
		if err != nil {
			s.setMessage("Connection failed: "+err.Error(), settingsRed)
		} else {
			s.formModels = models
			if model == "" && len(models) > 0 {
				s.form["model"] = models[0]
				if s.formModelSig != nil {
					s.formModelSig.Set(models[0])
				}
			}
			s.setMessage(fmt.Sprintf("Connection succeeded (%d models loaded)", len(models)), settingsGreen)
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

	s.api.Command("settings.runtime.env", func(ctx context.Context, args []any) (any, error) {
		return s.buildRuntimeEnv(), nil
	})
}

func builtinEnvVarForBaseURL(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	switch host {
	case "api.minimaxi.com", "api.minimax.cn":
		return "MINIMAX_CN_API_KEY"
	case "api.minimax.io", "api.minimax.chat":
		return "MINIMAX_API_KEY"
	case "api.openai.com":
		return "OPENAI_API_KEY"
	case "api.anthropic.com":
		return "ANTHROPIC_API_KEY"
	case "api.deepseek.com":
		return "DEEPSEEK_API_KEY"
	case "generativelanguage.googleapis.com":
		return "GEMINI_API_KEY"
	case "opencode.ai":
		return "OPENCODE_API_KEY"
	}
	return ""
}

func (s *settingsPlugin) buildRuntimeEnv() map[string]any {
	configured := s.configuredProviders()
	// Put the active provider last so its credential wins when multiple
	// configured providers share the same built-in env var.
	ordered := make([]map[string]any, 0, len(configured))
	var activeProvider map[string]any
	for _, p := range configured {
		if mapString(p, "id") == s.activeID {
			activeProvider = p
			continue
		}
		ordered = append(ordered, p)
	}
	if activeProvider != nil {
		ordered = append(ordered, activeProvider)
	}
	envMap := map[string]string{}
	custom := make([]any, 0)
	usedSlugs := map[string]int{}
	customSeq := 0
	for _, p := range ordered {
		id := mapString(p, "id")
		key, ok, err := s.secrets.Get(id)
		if err != nil || !ok || strings.TrimSpace(key) == "" {
			continue
		}
		key = strings.TrimSpace(key)
		baseURL := strings.TrimRight(strings.TrimSpace(mapString(p, "base_url")), "/")
		if envVar := builtinEnvVarForBaseURL(baseURL); envVar != "" {
			envMap[envVar] = key
			continue
		}
		customSeq++
		envVar := fmt.Sprintf("LOOMOS_PROVIDER_KEY_%d", customSeq)
		envMap[envVar] = key
		slug := makeSlug(mapString(p, "name"))
		if slug == "" {
			slug = makeSlug(id)
		}
		if slug == "" {
			slug = fmt.Sprintf("custom-%d", customSeq)
		}
		usedSlugs[slug]++
		if usedSlugs[slug] > 1 {
			slug = fmt.Sprintf("%s-%d", slug, usedSlugs[slug])
		}
		custom = append(custom, map[string]any{
			"id":       slug,
			"name":     stringOr(mapString(p, "name"), slug),
			"protocol": stringOr(mapString(p, "protocol"), settingsProtocolOpenAI),
			"base_url": baseURL,
			"models":   stringSliceToAny(providerModels(p)),
			"env_var":  envVar,
		})
	}
	envList := make([]any, 0, len(envMap))
	for k, v := range envMap {
		envList = append(envList, k+"="+v)
	}
	return map[string]any{
		"env":              envList,
		"custom_providers": custom,
	}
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

type chatMessage struct {
	Role    string
	Content string
}

type completionResult struct {
	Text         string
	Thinking     string
	InputTokens  int
	OutputTokens int
	CachedTokens int
	TotalTokens  int
}

func providerClient() *http.Client {
	return &http.Client{
		Timeout: 4 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return fmt.Errorf("provider redirects are not allowed")
		},
	}
}

func completeClient() *http.Client {
	return &http.Client{
		Timeout: 120 * time.Second,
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

func checkProvider(ctx context.Context, protocol, baseURL, model, apiKey string) (int, error) {
	_, status, err := discoverProviderModels(ctx, protocol, baseURL, model, apiKey)
	return status, err
}

func fetchProviderModels(ctx context.Context, protocol, baseURL, apiKey string) ([]string, int, error) {
	if err := validateBaseURL(baseURL); err != nil {
		return nil, 0, err
	}
	reqCtx := ctx
	var cancel context.CancelFunc
	if ctx == nil {
		reqCtx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
	} else if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		reqCtx, cancel = context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
	}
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
		return nil, 0, fmt.Errorf("invalid provider request")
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
		return nil, 0, fmt.Errorf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	status := resp.StatusCode
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return nil, status, fmt.Errorf("read models response failed")
	}
	if status < 200 || status >= 300 {
		return nil, status, fmt.Errorf("provider returned HTTP %d", status)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, status, nil
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, status, nil
	}
	var models []string
	switch protocol {
	case settingsProtocolGemini:
		list, _ := root["models"].([]any)
		for _, raw := range list {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if methods, hasMethods := item["supportedGenerationMethods"].([]any); hasMethods && len(methods) > 0 {
				supportsGenerate := false
				for _, m := range methods {
					if s, ok := m.(string); ok && s == "generateContent" {
						supportsGenerate = true
						break
					}
				}
				if !supportsGenerate {
					continue
				}
			}
			name := strings.TrimSpace(mapString(item, "name"))
			name = strings.TrimPrefix(name, "models/")
			if name != "" {
				models = append(models, name)
			}
		}
	case settingsProtocolAnthropic:
		list, _ := root["data"].([]any)
		if len(list) == 0 {
			list, _ = root["models"].([]any)
		}
		for _, raw := range list {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if id := strings.TrimSpace(mapString(item, "id")); id != "" {
				models = append(models, id)
			}
		}
	default:
		list, _ := root["data"].([]any)
		for _, raw := range list {
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if id := strings.TrimSpace(mapString(item, "id")); id != "" {
				models = append(models, id)
			}
		}
	}
	return mergeModelLists("", models), status, nil
}

func discoverProviderModels(ctx context.Context, protocol, baseURL, model, apiKey string) ([]string, int, error) {
	models, status, err := fetchProviderModels(ctx, protocol, baseURL, apiKey)
	if err == nil {
		if len(models) > 0 {
			return mergeModelLists(model, models), status, nil
		}
		return fallbackModelsForProvider(protocol, baseURL, model), status, nil
	}
	if status == 401 || status == 403 {
		return nil, status, err
	}
	if protocol == settingsProtocolAnthropic && (status == 404 || status == 405) && strings.TrimSpace(model) != "" {
		reqCtx := ctx
		var cancel context.CancelFunc
		if ctx == nil {
			reqCtx, cancel = context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
		} else if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			reqCtx, cancel = context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
		}
		probeStatus, probeErr := probeAnthropicMessages(reqCtx, baseURL, model, apiKey)
		if probeErr == nil {
			return fallbackModelsForProvider(protocol, baseURL, model), probeStatus, nil
		}
		return nil, probeStatus, probeErr
	}
	return nil, status, err
}

func probeAnthropicMessages(ctx context.Context, baseURL, model, apiKey string) (int, error) {
	payload := map[string]any{
		"model":      strings.TrimSpace(model),
		"max_tokens": 1,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, fmt.Errorf("encode provider request failed")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, anthropicMessagesURL(baseURL), strings.NewReader(string(bodyBytes)))
	if err != nil {
		return 0, fmt.Errorf("invalid provider request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", "2023-06-01")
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

func intFromAny(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case float32:
		return int(n)
	case int:
		return n
	case int64:
		return int(n)
	case int32:
		return int(n)
	}
	return 0
}

func sanitizeProviderError(data []byte, apiKey string) string {
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return ""
	}
	msg := ""
	if errObj, ok := root["error"].(map[string]any); ok {
		msg = mapString(errObj, "message")
	}
	if msg == "" {
		msg = mapString(root, "message")
	}
	msg = strings.TrimSpace(msg)
	if apiKey != "" && msg != "" {
		msg = strings.ReplaceAll(msg, apiKey, "[redacted]")
	}
	if len(msg) > 200 {
		msg = msg[:197] + "..."
	}
	return msg
}

var extendedThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

type modelThinkingProfile struct {
	Levels           []string
	AdaptiveThinking bool
	ThinkingFormat   string
	LevelMap         map[string]string
}

func computeSupportedThinkingLevels(reasoning bool, rawMap map[string]any) ([]string, map[string]string) {
	if !reasoning {
		return []string{"off"}, nil
	}
	levels := make([]string, 0, len(extendedThinkingLevels))
	levelMap := map[string]string{}
	for _, level := range extendedThinkingLevels {
		val, present := rawMap[level]
		if present && val == nil {
			continue
		}
		if (level == "xhigh" || level == "max") && (!present || val == nil) {
			continue
		}
		levels = append(levels, level)
		if s, ok := val.(string); ok && strings.TrimSpace(s) != "" {
			levelMap[level] = strings.TrimSpace(s)
		}
	}
	if len(levels) == 0 {
		return []string{"off"}, nil
	}
	return levels, levelMap
}

func containsLevel(levels []string, target string) bool {
	for _, l := range levels {
		if l == target {
			return true
		}
	}
	return false
}

func clampThinkingLevel(levels []string, requested string) string {
	if len(levels) == 0 {
		return "off"
	}
	req := strings.ToLower(strings.TrimSpace(requested))
	if req == "" {
		if containsLevel(levels, "off") {
			return "off"
		}
		if containsLevel(levels, "medium") {
			return "medium"
		}
		if containsLevel(levels, "high") {
			return "high"
		}
		return levels[0]
	}
	if containsLevel(levels, req) {
		return req
	}
	reqIdx := -1
	for i, l := range extendedThinkingLevels {
		if l == req {
			reqIdx = i
			break
		}
	}
	if reqIdx < 0 {
		return levels[0]
	}
	for i := reqIdx; i < len(extendedThinkingLevels); i++ {
		if containsLevel(levels, extendedThinkingLevels[i]) {
			return extendedThinkingLevels[i]
		}
	}
	for i := reqIdx - 1; i >= 0; i-- {
		if containsLevel(levels, extendedThinkingLevels[i]) {
			return extendedThinkingLevels[i]
		}
	}
	return levels[0]
}

type piDataFileMeta struct {
	Slug string
	Path string
	Size int64
}

type piCatalogEntry struct {
	Slug    string
	ID      string
	LowerID string
	API     string
	Host    string
	Profile modelThinkingProfile
}

func defaultThinkingProfile() modelThinkingProfile {
	return modelThinkingProfile{Levels: []string{"off", "minimal", "low", "medium", "high"}}
}

func isDir(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fileStamp(path string) string {
	if strings.TrimSpace(path) == "" {
		return "0:0"
	}
	info, err := os.Stat(path)
	if err != nil {
		return "0:0"
	}
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

func urlHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.Hostname()))
}

func protocolMatchesPiAPI(protocol, api string) bool {
	api = strings.ToLower(strings.TrimSpace(api))
	if api == "" {
		return false
	}
	switch protocol {
	case settingsProtocolAnthropic:
		return strings.Contains(api, "anthropic")
	case settingsProtocolGemini:
		return strings.Contains(api, "google") || strings.Contains(api, "gemini")
	default:
		return strings.Contains(api, "openai") || api == "mistral-conversations"
	}
}

func piDataDirFromInstallRoot(installRoot string) string {
	verBytes, err := os.ReadFile(filepath.Join(installRoot, "current-version"))
	if err != nil {
		return ""
	}
	version := strings.TrimSpace(string(verBytes))
	if version == "" || strings.Contains(version, "/") || strings.Contains(version, "\\") || strings.Contains(version, "..") {
		return ""
	}
	dataDir := filepath.Join(installRoot, "releases", version, "node_modules", "@earendil-works", "pi-ai", "dist", "providers", "data")
	if isDir(dataDir) {
		return dataDir
	}
	return ""
}

func resolvePiAIDataDir(agentDir string) string {
	if envDir := strings.TrimSpace(os.Getenv("PI_AI_DATA_DIR")); envDir != "" && isDir(envDir) {
		return envDir
	}
	if agentDir != "" {
		if dir := piDataDirFromInstallRoot(filepath.Join(agentDir, "install")); dir != "" {
			return dir
		}
	}
	// Keep hermetic tests isolated when PI_CODING_AGENT_DIR is explicitly set.
	if strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")) != "" {
		return ""
	}
	candidates := []string{"pi", "pi.cmd", "pi.exe"}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		for _, name := range candidates {
			binPath := filepath.Join(dir, name)
			info, err := os.Stat(binPath)
			if err != nil || info.IsDir() {
				continue
			}
			resolved := binPath
			if sym, err := filepath.EvalSymlinks(binPath); err == nil && sym != "" {
				resolved = sym
			}
			cur := filepath.Dir(resolved)
			for i := 0; i < 6; i++ {
				if d := filepath.Join(cur, "pi-ai", "dist", "providers", "data"); isDir(d) {
					return d
				}
				if d := filepath.Join(cur, "node_modules", "@earendil-works", "pi-ai", "dist", "providers", "data"); isDir(d) {
					return d
				}
				if d := piDataDirFromInstallRoot(filepath.Join(cur, "install")); d != "" {
					return d
				}
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
		}
	}
	return ""
}

func piAgentDir() string {
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		return strings.TrimRight(dir, "/")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return strings.TrimRight(home, "/") + "/.pi/agent"
	}
	return ""
}

func parseProfileFromModelMap(m map[string]any) (string, modelThinkingProfile, bool) {
	id := strings.TrimSpace(mapString(m, "id"))
	if id == "" {
		return "", modelThinkingProfile{}, false
	}
	reasoning := true
	if r, ok := m["reasoning"].(bool); ok {
		reasoning = r
	}
	rawMap, _ := m["thinkingLevelMap"].(map[string]any)
	levels, levelMap := computeSupportedThinkingLevels(reasoning, rawMap)
	adaptive := false
	format := ""
	if compat, ok := m["compat"].(map[string]any); ok {
		adaptive = mapBool(compat, "forceAdaptiveThinking")
		format = strings.TrimSpace(mapString(compat, "thinkingFormat"))
	}
	return strings.ToLower(id), modelThinkingProfile{
		Levels:           levels,
		AdaptiveThinking: adaptive,
		ThinkingFormat:   format,
		LevelMap:         levelMap,
	}, true
}

func parseCatalogEntry(slug, fallbackAPI, fallbackBaseURL string, m map[string]any) (piCatalogEntry, bool) {
	if t := strings.TrimSpace(mapString(m, "type")); t != "" && t != "chat" {
		return piCatalogEntry{}, false
	}
	id := strings.TrimSpace(mapString(m, "id"))
	if id == "" {
		return piCatalogEntry{}, false
	}
	lowerID, prof, ok := parseProfileFromModelMap(m)
	if !ok {
		return piCatalogEntry{}, false
	}
	api := strings.TrimSpace(mapString(m, "api"))
	if api == "" {
		api = strings.TrimSpace(fallbackAPI)
	}
	baseURL := strings.TrimSpace(mapString(m, "baseUrl"))
	if baseURL == "" {
		baseURL = strings.TrimSpace(fallbackBaseURL)
	}
	return piCatalogEntry{
		Slug:    slug,
		ID:      id,
		LowerID: lowerID,
		API:     api,
		Host:    urlHost(baseURL),
		Profile: prof,
	}, true
}

func (s *settingsPlugin) resetPiCatalogIfNeeded() (string, string) {
	agentDir := piAgentDir()
	dataDir := resolvePiAIDataDir(agentDir)
	storeStamp := "0:0"
	userStamp := "0:0"
	if agentDir != "" {
		storeStamp = fileStamp(filepath.Join(agentDir, "models-store.json"))
		userStamp = fileStamp(filepath.Join(agentDir, "models.json"))
	}
	stamp := fmt.Sprintf("%s|%s|%s|%s", agentDir, dataDir, storeStamp, userStamp)
	if s.piCatalogStamp != stamp || s.piLoadedFiles == nil {
		s.piCatalogStamp = stamp
		s.piCatalogDataDir = dataDir
		s.piDataFiles = nil
		s.piDataFilesDone = false
		s.piLocalDone = false
		s.piLoadedFiles = map[string][]piCatalogEntry{}
		s.piHostSlugs = map[string][]string{}
		s.piStoreEntries = nil
		s.piUserEntries = nil
		s.piResolvedCache = map[string]modelThinkingProfile{}
	}
	return agentDir, dataDir
}

func (s *settingsPlugin) ensurePiLocalStores(agentDir string) {
	if s.piLocalDone || agentDir == "" {
		return
	}
	s.piLocalDone = true

	// Layer 2: dynamically refreshed catalog in <agentDir>/models-store.json.
	if raw, err := os.ReadFile(filepath.Join(agentDir, "models-store.json")); err == nil {
		var root map[string]any
		if err := json.Unmarshal(raw, &root); err == nil {
			for slug, pv := range root {
				pm, ok := pv.(map[string]any)
				if !ok {
					continue
				}
				list, ok := pm["models"].([]any)
				if !ok {
					continue
				}
				for _, mv := range list {
					mm, ok := mv.(map[string]any)
					if !ok {
						continue
					}
					if entry, ok := parseCatalogEntry(slug, "", "", mm); ok {
						s.piStoreEntries = append(s.piStoreEntries, entry)
					}
				}
			}
		}
	}

	// Layer 3: user overrides in <agentDir>/models.json (metadata only; ignore apiKey).
	if raw, err := os.ReadFile(filepath.Join(agentDir, "models.json")); err == nil {
		var root map[string]any
		if err := json.Unmarshal(raw, &root); err == nil {
			if provs, ok := root["providers"].(map[string]any); ok {
				for slug, pv := range provs {
					pm, ok := pv.(map[string]any)
					if !ok {
						continue
					}
					fallbackAPI := mapString(pm, "api")
					fallbackBaseURL := mapString(pm, "baseUrl")
					list, ok := pm["models"].([]any)
					if !ok {
						continue
					}
					for _, mv := range list {
						mm, ok := mv.(map[string]any)
						if !ok {
							continue
						}
						if entry, ok := parseCatalogEntry(slug, fallbackAPI, fallbackBaseURL, mm); ok {
							s.piUserEntries = append(s.piUserEntries, entry)
						}
					}
				}
			}
		}
	}
}

func (s *settingsPlugin) ensurePiDataFiles(dataDir string) {
	if s.piDataFilesDone || dataDir == "" {
		return
	}
	s.piDataFilesDone = true
	dirEntries, err := os.ReadDir(dataDir)
	if err != nil {
		return
	}
	files := make([]piDataFileMeta, 0, len(dirEntries))
	for _, de := range dirEntries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		var size int64
		if info, err := de.Info(); err == nil {
			size = info.Size()
		}
		slug := strings.TrimSuffix(name, ".json")
		files = append(files, piDataFileMeta{
			Slug: slug,
			Path: filepath.Join(dataDir, name),
			Size: size,
		})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].Size != files[j].Size {
			return files[i].Size < files[j].Size
		}
		return files[i].Slug < files[j].Slug
	})
	s.piDataFiles = files
}

func (s *settingsPlugin) loadPiDataFile(meta piDataFileMeta) []piCatalogEntry {
	if entries, ok := s.piLoadedFiles[meta.Slug]; ok {
		return entries
	}
	raw, err := os.ReadFile(meta.Path)
	if err != nil {
		s.piLoadedFiles[meta.Slug] = nil
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		s.piLoadedFiles[meta.Slug] = nil
		return nil
	}
	var entries []piCatalogEntry
	for apiName, apiVal := range root {
		apiMap, ok := apiVal.(map[string]any)
		if !ok {
			continue
		}
		for key, entryVal := range apiMap {
			if !strings.HasPrefix(key, "chat:") {
				continue
			}
			mm, ok := entryVal.(map[string]any)
			if !ok {
				continue
			}
			if entry, ok := parseCatalogEntry(meta.Slug, apiName, "", mm); ok {
				entries = append(entries, entry)
			}
		}
	}
	s.piLoadedFiles[meta.Slug] = entries
	return entries
}

func (s *settingsPlugin) piDataFilesForHost(dataDir, host string) []piDataFileMeta {
	if dataDir == "" || host == "" || isLoopbackHost(host) {
		return nil
	}
	s.ensurePiDataFiles(dataDir)
	if slugs, ok := s.piHostSlugs[host]; ok {
		out := make([]piDataFileMeta, 0, len(slugs))
		for _, slug := range slugs {
			for _, meta := range s.piDataFiles {
				if meta.Slug == slug {
					out = append(out, meta)
					break
				}
			}
		}
		return out
	}
	var matched []piDataFileMeta
	var slugs []string
	for _, meta := range s.piDataFiles {
		if entries, loaded := s.piLoadedFiles[meta.Slug]; loaded {
			found := false
			for _, e := range entries {
				if e.Host == host {
					found = true
					break
				}
			}
			if found {
				matched = append(matched, meta)
				slugs = append(slugs, meta.Slug)
			}
			continue
		}
		raw, err := os.ReadFile(meta.Path)
		if err != nil {
			continue
		}
		if strings.Contains(strings.ToLower(string(raw)), host) {
			entries := s.loadPiDataFile(meta)
			found := false
			for _, e := range entries {
				if e.Host == host {
					found = true
					break
				}
			}
			if found {
				matched = append(matched, meta)
				slugs = append(slugs, meta.Slug)
			}
		}
	}
	s.piHostSlugs[host] = slugs
	return matched
}

func findInEntries(entries []piCatalogEntry, protocol, host, lowerID string, requireHost bool) (modelThinkingProfile, bool) {
	bestScore := 0
	var best modelThinkingProfile
	for _, e := range entries {
		if e.LowerID != lowerID {
			continue
		}
		hostMatch := host != "" && e.Host == host
		if requireHost && !hostMatch {
			continue
		}
		protoMatch := protocolMatchesPiAPI(protocol, e.API)
		score := 1
		if hostMatch && protoMatch {
			score = 4
		} else if hostMatch {
			score = 3
		} else if protoMatch {
			score = 2
		}
		if score > bestScore {
			bestScore = score
			best = e.Profile
			if score == 4 {
				break
			}
		}
	}
	if bestScore == 0 {
		return modelThinkingProfile{}, false
	}
	return best, true
}

func cloneThinkingProfile(p modelThinkingProfile) modelThinkingProfile {
	out := p
	if p.Levels != nil {
		out.Levels = append([]string(nil), p.Levels...)
	}
	if p.LevelMap != nil {
		out.LevelMap = make(map[string]string, len(p.LevelMap))
		for k, v := range p.LevelMap {
			out.LevelMap[k] = v
		}
	}
	return out
}

func (s *settingsPlugin) resolveThinkingProfile(protocol, baseURL, modelID string) modelThinkingProfile {
	lowerID := strings.ToLower(strings.TrimSpace(modelID))
	if lowerID == "" {
		return defaultThinkingProfile()
	}
	agentDir, dataDir := s.resetPiCatalogIfNeeded()
	host := urlHost(baseURL)
	cacheKey := protocol + "|" + host + "|" + lowerID
	if cached, ok := s.piResolvedCache[cacheKey]; ok {
		return cloneThinkingProfile(cached)
	}
	s.ensurePiLocalStores(agentDir)

	var resolved modelThinkingProfile
	found := false

	// 1. User overrides in models.json (host match first, then protocol/ID match).
	if prof, ok := findInEntries(s.piUserEntries, protocol, host, lowerID, true); ok {
		resolved, found = prof, true
	} else if prof, ok := findInEntries(s.piUserEntries, protocol, host, lowerID, false); ok {
		resolved, found = prof, true
	}

	// 2. Dynamically refreshed catalog in models-store.json.
	if !found {
		if prof, ok := findInEntries(s.piStoreEntries, protocol, host, lowerID, true); ok {
			resolved, found = prof, true
		} else if prof, ok := findInEntries(s.piStoreEntries, protocol, host, lowerID, false); ok {
			resolved, found = prof, true
		}
	}

	// 3. Bundled pi-ai provider data matching the configured host.
	if !found && dataDir != "" && host != "" && !isLoopbackHost(host) {
		var hostEntries []piCatalogEntry
		for _, meta := range s.piDataFilesForHost(dataDir, host) {
			hostEntries = append(hostEntries, s.loadPiDataFile(meta)...)
		}
		if prof, ok := findInEntries(hostEntries, protocol, host, lowerID, true); ok {
			resolved, found = prof, true
		}
	}

	// 4. Bundled pi-ai provider data matching the model ID (smallest files first).
	if !found && dataDir != "" {
		s.ensurePiDataFiles(dataDir)
		var fallbackMatch modelThinkingProfile
		hasFallbackMatch := false
		for _, meta := range s.piDataFiles {
			var entries []piCatalogEntry
			if cached, loaded := s.piLoadedFiles[meta.Slug]; loaded {
				entries = cached
			} else {
				raw, err := os.ReadFile(meta.Path)
				if err != nil {
					continue
				}
				if !strings.Contains(strings.ToLower(string(raw)), lowerID) {
					continue
				}
				entries = s.loadPiDataFile(meta)
			}
			for _, e := range entries {
				if e.LowerID != lowerID {
					continue
				}
				if protocolMatchesPiAPI(protocol, e.API) {
					resolved, found = e.Profile, true
					break
				}
				if !hasFallbackMatch {
					fallbackMatch = e.Profile
					hasFallbackMatch = true
				}
			}
			if found {
				break
			}
		}
		if !found && hasFallbackMatch {
			resolved, found = fallbackMatch, true
		}
	}

	if !found {
		resolved = defaultThinkingProfile()
	}
	s.piResolvedCache[cacheKey] = resolved
	return cloneThinkingProfile(resolved)
}

func (s *settingsPlugin) thinkingOptionFor(p map[string]any, modelID, currentLevel string) pluginapi.AgentOption {
	protocol := mapString(p, "protocol")
	baseURL := mapString(p, "base_url")
	if strings.TrimSpace(modelID) == "" {
		modelID = strings.TrimSpace(mapString(p, "model"))
	}
	profile := s.resolveThinkingProfile(protocol, baseURL, modelID)
	value := clampThinkingLevel(profile.Levels, currentLevel)
	return pluginapi.AgentOption{
		ID:       "thinking",
		Label:    "Thinking",
		Value:    value,
		Choices:  append([]string(nil), profile.Levels...),
		Category: "thinking",
	}
}

func thinkingBudgetTokens(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "minimal":
		return 1024
	case "low":
		return 2048
	case "medium":
		return 4096
	case "high":
		return 8192
	case "xhigh":
		return 16384
	case "max":
		return 32768
	default:
		return 0
	}
}

func geminiThinkingBudgetTokens(level string) int {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "minimal":
		return 1024
	case "low":
		return 2048
	case "medium":
		return 4096
	case "high":
		return 8192
	case "xhigh":
		return 16384
	case "max":
		return 24576
	default:
		return 0
	}
}

func completeProvider(ctx context.Context, protocol, baseURL, model, apiKey, prompt string) (string, error) {
	profile := modelThinkingProfile{Levels: []string{"off"}}
	res, err := completeProviderMessages(ctx, protocol, baseURL, model, apiKey, "off", profile, []chatMessage{{Role: "user", Content: prompt}})
	if err != nil {
		return "", err
	}
	return res.Text, nil
}

func completeProviderMessages(ctx context.Context, protocol, baseURL, model, apiKey, thinking string, profile modelThinkingProfile, messages []chatMessage) (completionResult, error) {
	var result completionResult
	if err := validateBaseURL(baseURL); err != nil {
		return result, err
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return result, fmt.Errorf("model is required")
	}
	if len(messages) == 0 {
		return result, fmt.Errorf("message is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx := ctx
	var cancel context.CancelFunc
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		reqCtx, cancel = context.WithTimeout(ctx, 120*time.Second)
		defer cancel()
	}
	thinkLevel := clampThinkingLevel(profile.Levels, thinking)
	wireLevel := thinkLevel
	if profile.LevelMap != nil {
		if mapped := strings.TrimSpace(profile.LevelMap[thinkLevel]); mapped != "" {
			wireLevel = mapped
		}
	}
	var endpoint string
	var payload any
	headers := map[string]string{"Content-Type": "application/json", "Accept": "application/json"}
	switch protocol {
	case settingsProtocolAnthropic:
		endpoint = anthropicMessagesURL(baseURL)
		apiMsgs := make([]any, 0, len(messages))
		for _, m := range messages {
			role := m.Role
			if role != "assistant" {
				role = "user"
			}
			apiMsgs = append(apiMsgs, map[string]any{"role": role, "content": m.Content})
		}
		body := map[string]any{
			"model":      model,
			"max_tokens": 4096,
			"messages":   apiMsgs,
		}
		if thinkLevel != "off" {
			if profile.AdaptiveThinking {
				body["max_tokens"] = 16384
				body["thinking"] = map[string]any{
					"type":    "adaptive",
					"display": "summarized",
				}
				body["output_config"] = map[string]any{
					"effort": wireLevel,
				}
			} else if budget := thinkingBudgetTokens(thinkLevel); budget > 0 {
				body["max_tokens"] = budget + 4096
				body["thinking"] = map[string]any{
					"type":          "enabled",
					"budget_tokens": budget,
				}
			}
		}
		payload = body
		headers["x-api-key"] = apiKey
		headers["anthropic-version"] = "2023-06-01"
	case settingsProtocolGemini:
		endpoint = providerEndpoint(baseURL, "/models/"+url.PathEscape(model)+":generateContent")
		contents := make([]any, 0, len(messages))
		for _, m := range messages {
			role := "user"
			if m.Role == "assistant" {
				role = "model"
			}
			contents = append(contents, map[string]any{
				"role":  role,
				"parts": []any{map[string]any{"text": m.Content}},
			})
		}
		body := map[string]any{
			"contents": contents,
		}
		if budget := geminiThinkingBudgetTokens(thinkLevel); budget > 0 {
			body["generationConfig"] = map[string]any{
				"thinkingConfig": map[string]any{
					"thinkingBudget": budget,
				},
			}
		}
		payload = body
		headers["x-goog-api-key"] = apiKey
	default:
		endpoint = providerEndpoint(baseURL, "/chat/completions")
		apiMsgs := make([]any, 0, len(messages))
		for _, m := range messages {
			role := m.Role
			if role != "assistant" && role != "system" {
				role = "user"
			}
			apiMsgs = append(apiMsgs, map[string]any{"role": role, "content": m.Content})
		}
		body := map[string]any{
			"model":    model,
			"messages": apiMsgs,
		}
		switch profile.ThinkingFormat {
		case "deepseek":
			if thinkLevel == "off" {
				if containsLevel(profile.Levels, "off") {
					body["thinking"] = map[string]any{"type": "disabled"}
				}
			} else {
				body["thinking"] = map[string]any{"type": "enabled"}
				body["reasoning_effort"] = wireLevel
			}
		case "zai":
			if thinkLevel == "off" {
				body["thinking"] = map[string]any{"type": "disabled"}
			} else {
				body["thinking"] = map[string]any{"type": "enabled", "clear_thinking": false}
				body["reasoning_effort"] = wireLevel
			}
		case "qwen":
			body["enable_thinking"] = thinkLevel != "off"
			if thinkLevel != "off" {
				body["reasoning_effort"] = wireLevel
			}
		default:
			if thinkLevel != "off" {
				effort := wireLevel
				if effort == "minimal" {
					effort = "low"
				}
				body["reasoning_effort"] = effort
			}
		}
		payload = body
		headers["Authorization"] = "Bearer " + apiKey
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return result, fmt.Errorf("encode provider request failed")
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, strings.NewReader(string(bodyBytes)))
	if err != nil {
		return result, fmt.Errorf("invalid provider request")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := completeClient().Do(req)
	if err != nil {
		return result, fmt.Errorf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return result, fmt.Errorf("read provider response failed")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := sanitizeProviderError(data, apiKey)
		if detail != "" {
			return result, fmt.Errorf("provider returned HTTP %d: %s", resp.StatusCode, detail)
		}
		return result, fmt.Errorf("provider returned HTTP %d", resp.StatusCode)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return result, fmt.Errorf("provider returned invalid JSON")
	}
	switch protocol {
	case settingsProtocolAnthropic:
		content, _ := root["content"].([]any)
		var textParts []string
		var thinkingParts []string
		var fallbackText []string
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			blockType := mapString(block, "type")
			switch blockType {
			case "thinking":
				t := mapString(block, "thinking")
				if t == "" {
					t = mapString(block, "text")
				}
				if t != "" {
					thinkingParts = append(thinkingParts, t)
				}
			case "text":
				if t := mapString(block, "text"); t != "" {
					textParts = append(textParts, t)
				}
			default:
				if t := mapString(block, "text"); t != "" {
					fallbackText = append(fallbackText, t)
				}
			}
		}
		if len(textParts) == 0 && len(fallbackText) > 0 {
			textParts = fallbackText
		}
		result.Text = strings.Join(textParts, "\n")
		result.Thinking = strings.Join(thinkingParts, "\n")
		if usage, ok := root["usage"].(map[string]any); ok {
			result.InputTokens = intFromAny(usage["input_tokens"])
			result.OutputTokens = intFromAny(usage["output_tokens"])
			result.CachedTokens = intFromAny(usage["cache_read_input_tokens"])
			result.TotalTokens = result.InputTokens + result.OutputTokens + result.CachedTokens
		}
	case settingsProtocolGemini:
		candidates, _ := root["candidates"].([]any)
		var textParts []string
		var thinkingParts []string
		if len(candidates) > 0 {
			candidate, _ := candidates[0].(map[string]any)
			content, _ := candidate["content"].(map[string]any)
			parts, _ := content["parts"].([]any)
			for _, raw := range parts {
				part, ok := raw.(map[string]any)
				if !ok {
					continue
				}
				t := mapString(part, "text")
				if t == "" {
					continue
				}
				if mapBool(part, "thought") {
					thinkingParts = append(thinkingParts, t)
				} else {
					textParts = append(textParts, t)
				}
			}
		}
		result.Text = strings.Join(textParts, "\n")
		result.Thinking = strings.Join(thinkingParts, "\n")
		if usage, ok := root["usageMetadata"].(map[string]any); ok {
			result.InputTokens = intFromAny(usage["promptTokenCount"])
			result.OutputTokens = intFromAny(usage["candidatesTokenCount"])
			result.TotalTokens = intFromAny(usage["totalTokenCount"])
			if result.TotalTokens == 0 {
				result.TotalTokens = result.InputTokens + result.OutputTokens
			}
		}
	default:
		choices, _ := root["choices"].([]any)
		if len(choices) > 0 {
			choice, _ := choices[0].(map[string]any)
			message, _ := choice["message"].(map[string]any)
			result.Text = mapString(message, "content")
			result.Thinking = mapString(message, "reasoning_content")
		}
		if usage, ok := root["usage"].(map[string]any); ok {
			result.InputTokens = intFromAny(usage["prompt_tokens"])
			result.OutputTokens = intFromAny(usage["completion_tokens"])
			result.TotalTokens = intFromAny(usage["total_tokens"])
			if result.TotalTokens == 0 {
				result.TotalTokens = result.InputTokens + result.OutputTokens
			}
		}
	}
	if result.Text == "" {
		return result, fmt.Errorf("provider response did not contain text")
	}
	return result, nil
}

func (s *settingsPlugin) configuredProviders() []map[string]any {
	out := make([]map[string]any, 0, len(s.providers))
	for _, p := range s.providers {
		if !mapBool(p, "has_secret") {
			continue
		}
		if strings.TrimSpace(mapString(p, "model")) == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

func (s *settingsPlugin) defaultConfiguredProviderID() string {
	configured := s.configuredProviders()
	if len(configured) == 0 {
		return ""
	}
	for _, p := range configured {
		if mapString(p, "id") == s.activeID {
			return s.activeID
		}
	}
	return mapString(configured[0], "id")
}

func shortProviderID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 6 {
		return id[len(id)-6:]
	}
	return id
}

func providerGroupLabel(p map[string]any) string {
	group := strings.TrimSpace(mapString(p, "name"))
	group = strings.ReplaceAll(group, "/", "-")
	if group == "" {
		group = strings.ReplaceAll(strings.TrimSpace(mapString(p, "id")), "/", "-")
	}
	if group == "" {
		group = "provider"
	}
	return group
}

func (s *settingsPlugin) providerGroupNames() ([]map[string]any, map[string]string) {
	configured := s.configuredProviders()
	rawGroups := make([]string, len(configured))
	counts := map[string]int{}
	for i, p := range configured {
		g := providerGroupLabel(p)
		rawGroups[i] = g
		counts[g]++
	}
	groupByID := make(map[string]string, len(configured))
	for i, p := range configured {
		id := mapString(p, "id")
		g := rawGroups[i]
		if counts[g] > 1 {
			g = g + " (" + shortProviderID(id) + ")"
		}
		groupByID[id] = g
	}
	return configured, groupByID
}

func (s *settingsPlugin) providerModelOption(selectedProviderID, selectedModel string) pluginapi.AgentOption {
	configured, groupByID := s.providerGroupNames()
	choices := make([]string, 0)
	labels := make([]string, 0)
	selectedValue := ""
	for _, p := range configured {
		id := mapString(p, "id")
		group := groupByID[id]
		models := providerModels(p)
		defaultModel := strings.TrimSpace(mapString(p, "model"))
		targetModel := defaultModel
		if id == selectedProviderID && strings.TrimSpace(selectedModel) != "" {
			targetModel = strings.TrimSpace(selectedModel)
		}
		for _, m := range models {
			choice := group + "/" + m
			choices = append(choices, choice)
			labels = append(labels, m)
			if id == selectedProviderID && m == targetModel {
				selectedValue = choice
			}
		}
		if id == selectedProviderID && selectedValue == "" && len(models) > 0 {
			selectedValue = group + "/" + models[0]
		}
	}
	if selectedValue == "" && len(choices) > 0 {
		selectedValue = choices[0]
	}
	if selectedValue == "" {
		selectedValue = "default"
	}
	return pluginapi.AgentOption{
		ID:           "model",
		Label:        "Model",
		Value:        selectedValue,
		Choices:      choices,
		ChoiceLabels: labels,
		Category:     "model",
	}
}

func (s *settingsPlugin) findConfiguredProviderAndModelByChoice(choice string) (map[string]any, string) {
	choice = strings.TrimSpace(choice)
	if choice == "" {
		return nil, ""
	}
	configured, groupByID := s.providerGroupNames()
	// Exact "<group>/<model>" match.
	for _, p := range configured {
		id := mapString(p, "id")
		group := groupByID[id]
		for _, m := range providerModels(p) {
			if group+"/"+m == choice {
				return p, m
			}
		}
	}
	// Group prefix fallback for custom model entered under the same provider group.
	if idx := strings.Index(choice, "/"); idx > 0 && idx < len(choice)-1 {
		prefix := choice[:idx]
		modelID := strings.TrimSpace(choice[idx+1:])
		for _, p := range configured {
			if groupByID[mapString(p, "id")] == prefix {
				return p, modelID
			}
		}
	}
	// Provider ID match.
	for _, p := range configured {
		if mapString(p, "id") == choice {
			return p, strings.TrimSpace(mapString(p, "model"))
		}
	}
	// Raw model ID match, preferring the active provider first.
	for _, p := range configured {
		if mapString(p, "id") != s.activeID {
			continue
		}
		for _, m := range providerModels(p) {
			if m == choice {
				return p, m
			}
		}
	}
	for _, p := range configured {
		for _, m := range providerModels(p) {
			if m == choice {
				return p, m
			}
		}
	}
	return nil, ""
}

func (s *settingsPlugin) syncProviderAdapter() {
	configured := s.configuredProviders()
	if len(configured) == 0 {
		if s.adapter != nil {
			s.adapter.cancelAll()
		}
		if s.adapterDispose != nil {
			s.adapterDispose()
			s.adapterDispose = nil
		}
		s.adapter = nil
		s.api.Emit("settings.providers.changed", map[string]any{"active_id": s.activeID})
		return
	}
	if s.adapter == nil {
		s.adapter = &providerAdapter{
			settings:        s,
			sinks:           map[string]pluginapi.AgentStreamSink{},
			sessionProvider: map[string]string{},
			sessionModel:    map[string]string{},
			sessionThinking: map[string]string{},
			histories:       map[string][]chatMessage{},
			cancels:         map[string]activeTurnCancel{},
		}
	}
	if s.adapterDispose != nil {
		s.adapterDispose()
		s.adapterDispose = nil
	}
	defaultID := s.defaultConfiguredProviderID()
	_, def := s.findProvider(defaultID)
	defaultModel := ""
	desc := "Direct API model provider configured in Settings."
	if def != nil {
		defaultModel = strings.TrimSpace(mapString(def, "model"))
		desc = "Direct API model provider configured in Settings (" + mapString(def, "name") + ")."
	}
	s.adapterDispose = s.api.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          providerAdapterID,
		DisplayName: "Model Provider",
		Description: desc,
		Priority:    100,
		Capabilities: pluginapi.AgentCapabilities{
			Streaming: true,
			Resume:    true,
			Cancel:    true,
			Options:   true,
		},
		Options: []pluginapi.AgentOption{
			s.providerModelOption(defaultID, defaultModel),
			s.thinkingOptionFor(def, defaultModel, ""),
		},
	}, s.adapter)

	// Push updated options to any open sessions outside the adapter mutex.
	s.adapter.mu.Lock()
	type sinkUpdate struct {
		sid      string
		sink     pluginapi.AgentStreamSink
		pid      string
		model    string
		thinking string
	}
	updates := make([]sinkUpdate, 0, len(s.adapter.sinks))
	for sid, sink := range s.adapter.sinks {
		if sink == nil {
			continue
		}
		updates = append(updates, sinkUpdate{
			sid:      sid,
			sink:     sink,
			pid:      s.adapter.sessionProvider[sid],
			model:    s.adapter.sessionModel[sid],
			thinking: s.adapter.sessionThinking[sid],
		})
	}
	s.adapter.mu.Unlock()
	for _, u := range updates {
		pid := u.pid
		model := u.model
		_, p := s.findProvider(pid)
		if p == nil || !mapBool(p, "has_secret") || strings.TrimSpace(mapString(p, "model")) == "" {
			pid = defaultID
			model = defaultModel
			p = def
		} else if model == "" {
			model = strings.TrimSpace(mapString(p, "model"))
		}
		u.sink.UpdateOptions(u.sid, []pluginapi.AgentOption{
			s.providerModelOption(pid, model),
			s.thinkingOptionFor(p, model, u.thinking),
		})
	}
	s.api.Emit("settings.providers.changed", map[string]any{"active_id": s.activeID})
}

type activeTurnCancel struct {
	token  int64
	cancel context.CancelFunc
}

type providerAdapter struct {
	settings *settingsPlugin

	mu              sync.Mutex
	sinks           map[string]pluginapi.AgentStreamSink
	sessionProvider map[string]string
	sessionModel    map[string]string
	sessionThinking map[string]string
	histories       map[string][]chatMessage
	cancels         map[string]activeTurnCancel
	nextToken       int64
}

func (a *providerAdapter) cancelAll() {
	a.mu.Lock()
	list := make([]context.CancelFunc, 0, len(a.cancels))
	for sid, entry := range a.cancels {
		if entry.cancel != nil {
			list = append(list, entry.cancel)
		}
		delete(a.cancels, sid)
	}
	a.mu.Unlock()
	for _, cancel := range list {
		cancel()
	}
}

func (a *providerAdapter) optionsForSession(sessionID string) []pluginapi.AgentOption {
	a.mu.Lock()
	pid := a.sessionProvider[sessionID]
	model := a.sessionModel[sessionID]
	thinking := a.sessionThinking[sessionID]
	a.mu.Unlock()
	_, p := a.settings.findProvider(pid)
	if p == nil || !mapBool(p, "has_secret") || strings.TrimSpace(mapString(p, "model")) == "" {
		pid = a.settings.defaultConfiguredProviderID()
		_, p = a.settings.findProvider(pid)
		model = ""
	}
	if model == "" && p != nil {
		model = strings.TrimSpace(mapString(p, "model"))
	}
	return []pluginapi.AgentOption{
		a.settings.providerModelOption(pid, model),
		a.settings.thinkingOptionFor(p, model, thinking),
	}
}

func (a *providerAdapter) resolveSessionProviderAndModel(sessionID string) (map[string]any, string) {
	a.mu.Lock()
	pid := a.sessionProvider[sessionID]
	model := strings.TrimSpace(a.sessionModel[sessionID])
	a.mu.Unlock()
	if pid != "" {
		if _, p := a.settings.findProvider(pid); p != nil && mapBool(p, "has_secret") && strings.TrimSpace(mapString(p, "model")) != "" {
			if model == "" {
				model = strings.TrimSpace(mapString(p, "model"))
			}
			return p, model
		}
	}
	defaultID := a.settings.defaultConfiguredProviderID()
	if defaultID == "" {
		return nil, ""
	}
	_, p := a.settings.findProvider(defaultID)
	if p == nil {
		return nil, ""
	}
	return p, strings.TrimSpace(mapString(p, "model"))
}

func (a *providerAdapter) Probe(ctx context.Context) (pluginapi.AgentProbeResult, error) {
	defaultID := a.settings.defaultConfiguredProviderID()
	if defaultID == "" {
		return pluginapi.AgentProbeResult{Available: false, Detail: "No configured model provider"}, nil
	}
	_, p := a.settings.findProvider(defaultID)
	if p == nil {
		return pluginapi.AgentProbeResult{Available: false, Detail: "No configured model provider"}, nil
	}
	return pluginapi.AgentProbeResult{Available: true, Version: "provider-1", Detail: mapString(p, "name")}, nil
}

func (a *providerAdapter) OpenSession(ctx context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	provID := ""
	modelID := ""
	if req.Options != nil {
		if modelChoice := strings.TrimSpace(req.Options["model"]); modelChoice != "" {
			if p, m := a.settings.findConfiguredProviderAndModelByChoice(modelChoice); p != nil {
				provID = mapString(p, "id")
				modelID = m
			}
		}
	}
	if provID == "" && req.BackendRef != nil {
		if refID, ok := req.BackendRef["provider_id"].(string); ok && refID != "" {
			if _, p := a.settings.findProvider(refID); p != nil && mapBool(p, "has_secret") && strings.TrimSpace(mapString(p, "model")) != "" {
				provID = refID
				if refModel, ok := req.BackendRef["model"].(string); ok && strings.TrimSpace(refModel) != "" {
					modelID = strings.TrimSpace(refModel)
				} else {
					modelID = strings.TrimSpace(mapString(p, "model"))
				}
			}
		}
	}
	if provID == "" {
		provID = a.settings.defaultConfiguredProviderID()
		if _, p := a.settings.findProvider(provID); p != nil {
			modelID = strings.TrimSpace(mapString(p, "model"))
		}
	}
	requestedThinking := ""
	if req.Options != nil {
		if t := strings.TrimSpace(req.Options["thinking"]); t != "" {
			requestedThinking = t
		}
	}
	if requestedThinking == "" && req.BackendRef != nil {
		if t, ok := req.BackendRef["thinking"].(string); ok && strings.TrimSpace(t) != "" {
			requestedThinking = t
		}
	}
	_, openProv := a.settings.findProvider(provID)
	thinkOpt := a.settings.thinkingOptionFor(openProv, modelID, requestedThinking)
	thinking := thinkOpt.Value
	a.mu.Lock()
	if req.Sink != nil {
		a.sinks[req.SessionID] = req.Sink
	}
	if provID != "" {
		a.sessionProvider[req.SessionID] = provID
	}
	if modelID != "" {
		a.sessionModel[req.SessionID] = modelID
	}
	a.sessionThinking[req.SessionID] = thinking
	a.mu.Unlock()
	ref := req.BackendRef
	if ref == nil {
		ref = map[string]any{}
	}
	ref["provider_id"] = provID
	if modelID != "" {
		ref["model"] = modelID
	}
	ref["thinking"] = thinking
	return pluginapi.AgentOpenResult{
		BackendRef: ref,
		Options:    a.optionsForSession(req.SessionID),
		Title:      "Model Provider session",
	}, nil
}

func (a *providerAdapter) SendPrompt(ctx context.Context, req pluginapi.AgentPromptRequest) error {
	a.mu.Lock()
	sink := a.sinks[req.SessionID]
	a.mu.Unlock()
	if sink == nil {
		return fmt.Errorf("model provider session is not open")
	}
	p, model := a.resolveSessionProviderAndModel(req.SessionID)
	if p == nil {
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
	protocol := mapString(p, "protocol")
	baseURL := mapString(p, "base_url")
	if model == "" {
		model = strings.TrimSpace(mapString(p, "model"))
	}

	profile := a.settings.resolveThinkingProfile(protocol, baseURL, model)
	reqCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	a.mu.Lock()
	if prev, exists := a.cancels[req.SessionID]; exists && prev.cancel != nil {
		prev.cancel()
	}
	a.nextToken++
	token := a.nextToken
	a.cancels[req.SessionID] = activeTurnCancel{token: token, cancel: cancel}
	thinking := clampThinkingLevel(profile.Levels, a.sessionThinking[req.SessionID])
	history := a.histories[req.SessionID]
	messages := make([]chatMessage, 0, len(history)+1)
	messages = append(messages, history...)
	messages = append(messages, chatMessage{Role: "user", Content: req.Text})
	a.mu.Unlock()

	sessionID := req.SessionID
	turnID := req.TurnID
	userText := req.Text

	go func() {
		defer func() {
			cancel()
			a.mu.Lock()
			if cur, exists := a.cancels[sessionID]; exists && cur.token == token {
				delete(a.cancels, sessionID)
			}
			a.mu.Unlock()
		}()
		res, callErr := completeProviderMessages(reqCtx, protocol, baseURL, model, key, thinking, profile, messages)
		if callErr != nil {
			if reqCtx.Err() == context.Canceled {
				sink.Emit([]pluginapi.AgentEvent{{
					Type:      "cancel_done",
					SessionID: sessionID,
					TurnID:    turnID,
					Payload:   map[string]any{"reason": "cancelled"},
				}})
				return
			}
			sink.Emit([]pluginapi.AgentEvent{
				{
					Type:      "error",
					SessionID: sessionID,
					TurnID:    turnID,
					Payload: map[string]any{
						"message": callErr.Error(),
						"code":    "provider_error",
					},
				},
				{
					Type:      "turn_done",
					SessionID: sessionID,
					TurnID:    turnID,
					Payload:   map[string]any{"reason": "error"},
				},
			})
			return
		}
		a.mu.Lock()
		nextHist := append(a.histories[sessionID],
			chatMessage{Role: "user", Content: userText},
			chatMessage{Role: "assistant", Content: res.Text},
		)
		if len(nextHist) > 40 {
			nextHist = append([]chatMessage(nil), nextHist[len(nextHist)-40:]...)
		}
		a.histories[sessionID] = nextHist
		a.mu.Unlock()

		if res.Thinking != "" {
			thoughtID := turnID + ":thought"
			sink.EmitThoughtDelta(sessionID, turnID, thoughtID, res.Thinking)
			sink.Emit([]pluginapi.AgentEvent{{
				Type:      "thought_done",
				SessionID: sessionID,
				TurnID:    turnID,
				BlockID:   thoughtID,
			}})
		}
		blockID := turnID + ":text"
		sink.EmitTextDelta(sessionID, turnID, blockID, "assistant", res.Text)
		events := []pluginapi.AgentEvent{{
			Type:      "text_done",
			SessionID: sessionID,
			TurnID:    turnID,
			BlockID:   blockID,
		}}
		if res.InputTokens > 0 || res.OutputTokens > 0 || res.CachedTokens > 0 || res.TotalTokens > 0 {
			events = append(events, pluginapi.AgentEvent{
				Type:      "metrics",
				SessionID: sessionID,
				TurnID:    turnID,
				Payload: map[string]any{
					"model":         model,
					"input_tokens":  res.InputTokens,
					"output_tokens": res.OutputTokens,
					"cached_tokens": res.CachedTokens,
					"total_tokens":  res.TotalTokens,
				},
			})
		}
		events = append(events, pluginapi.AgentEvent{
			Type:      "turn_done",
			SessionID: sessionID,
			TurnID:    turnID,
			Payload:   map[string]any{"reason": "stop"},
		})
		sink.Emit(events)
	}()
	return nil
}

func (a *providerAdapter) Cancel(ctx context.Context, sessionID string, turnID string) error {
	a.mu.Lock()
	entry, exists := a.cancels[sessionID]
	a.mu.Unlock()
	if exists && entry.cancel != nil {
		entry.cancel()
	}
	return nil
}

func (a *providerAdapter) ReplyInteraction(ctx context.Context, reply pluginapi.AgentInteractionReply) error {
	return nil
}

func (a *providerAdapter) SetOption(ctx context.Context, sessionID string, optionID string, value string) error {
	switch optionID {
	case "model":
		p, modelID := a.settings.findConfiguredProviderAndModelByChoice(value)
		if p == nil {
			return fmt.Errorf("unknown model provider choice %q", value)
		}
		id := mapString(p, "id")
		if modelID == "" {
			modelID = strings.TrimSpace(mapString(p, "model"))
		}
		a.mu.Lock()
		prevThinking := a.sessionThinking[sessionID]
		a.sessionProvider[sessionID] = id
		a.sessionModel[sessionID] = modelID
		thinkOpt := a.settings.thinkingOptionFor(p, modelID, prevThinking)
		a.sessionThinking[sessionID] = thinkOpt.Value
		sink := a.sinks[sessionID]
		a.mu.Unlock()
		if sink != nil {
			sink.UpdateOptions(sessionID, []pluginapi.AgentOption{
				a.settings.providerModelOption(id, modelID),
				thinkOpt,
			})
			sink.UpdateBackendRef(sessionID, map[string]any{"provider_id": id, "model": modelID, "thinking": thinkOpt.Value})
		}
		return nil
	case "thinking":
		p, modelID := a.resolveSessionProviderAndModel(sessionID)
		thinkOpt := a.settings.thinkingOptionFor(p, modelID, value)
		pid := mapString(p, "id")
		a.mu.Lock()
		a.sessionThinking[sessionID] = thinkOpt.Value
		sink := a.sinks[sessionID]
		a.mu.Unlock()
		if sink != nil {
			sink.UpdateOptions(sessionID, a.optionsForSession(sessionID))
			sink.UpdateBackendRef(sessionID, map[string]any{"provider_id": pid, "model": modelID, "thinking": thinkOpt.Value})
		}
		return nil
	default:
		return nil
	}
}

func (a *providerAdapter) CloseSession(ctx context.Context, sessionID string) error {
	a.mu.Lock()
	entry, exists := a.cancels[sessionID]
	delete(a.cancels, sessionID)
	delete(a.sinks, sessionID)
	delete(a.sessionProvider, sessionID)
	delete(a.sessionModel, sessionID)
	delete(a.sessionThinking, sessionID)
	delete(a.histories, sessionID)
	a.mu.Unlock()
	if exists && entry.cancel != nil {
		entry.cancel()
	}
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
									{
										Type: uidesc.TypeShow,
										ID:   "settings-agent-show",
										Bind: map[string]string{"when": "eq:signal:settings.tab=agent"},
										Children: []uidesc.DescNode{
											s.agentContent(),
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

func (s *settingsPlugin) agentContent() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "settings-agent-content",
		Props: map[string]any{"gap": 12},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "settings-agent-description",
				Props: map[string]any{"text": "Configure the active agent backend. Session model and reasoning level stay in the chat composer; other agent settings live here.", "color": settingsMuted, "fontSize": 12},
			},
			// Third-party plugins can add, wrap or replace agent settings
			// sections through the settings.agent slot.
			{
				Type:  uidesc.TypeSlot,
				ID:    "settings-agent-slot",
				Props: map[string]any{"name": "settings.agent", "gap": 12},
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
								ID:   "settings-active-models-show",
								Bind: map[string]string{"when": "signal:settings.has_active_provider"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeColumn,
										ID:   "settings-active-models-card",
										Props: map[string]any{
											"bg": settingsPanelBg, "padding": []int{10, 12}, "gap": 8,
											"radius": 12, "border": 1, "borderColor": settingsBorder,
										},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeRow,
												ID:    "settings-active-models-header",
												Props: map[string]any{"gap": 8, "align": "center"},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "settings-active-models-titles",
														Props: map[string]any{"gap": 1, "flex": 1},
														Children: []uidesc.DescNode{
															{Type: uidesc.TypeText, ID: "settings-active-models-title", Props: map[string]any{"text": "Available Models", "color": settingsText, "fontSize": 13, "bold": true}},
															{Type: uidesc.TypeText, ID: "settings-active-models-subtitle", Props: map[string]any{"text": "", "color": settingsMuted, "fontSize": 11}, Bind: map[string]string{"text": "signal:settings.active_models_subtitle"}},
														},
													},
													{
														Type: uidesc.TypeButton,
														ID:   "settings-active-models-refresh",
														Props: map[string]any{
															"text": "Refresh models", "label": "Refresh models",
															"plain": true, "hoverBg": settingsHoverBg, "color": settingsText,
															"bg": settingsCardBg, "padding": []int{5, 9}, "radius": 6, "fontSize": 11,
														},
														On: map[string]uidesc.CommandRef{"click": {Command: "settings.active.refresh_models"}},
													},
												},
											},
											{
												Type:  uidesc.TypeScroll,
												ID:    "settings-active-models-scroll",
												Props: map[string]any{"maxHeight": 160, "gap": 0},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeColumn,
														ID:    "settings-active-models-list",
														Props: map[string]any{"gap": 3},
														Children: []uidesc.DescNode{
															{
																Type: uidesc.TypeFor,
																ID:   "settings-active-models-for",
																Bind: map[string]string{"items": "signal:settings.active_models"},
																Children: []uidesc.DescNode{
																	{
																		Type: uidesc.TypeButton,
																		ID:   "settings-active-model-button",
																		Props: map[string]any{
																			"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": settingsHoverBg,
																			"padding": []int{5, 8}, "radius": 6, "fontSize": 12,
																			"align": "start", "justify": "start",
																		},
																		Bind: map[string]string{"bg": "item:bg", "color": "item:color", "label": "item:label"},
																		On: map[string]uidesc.CommandRef{
																			"click": {Command: "settings.active.select_model", Args: []any{"item:value"}},
																		},
																		Children: []uidesc.DescNode{
																			{
																				Type:  uidesc.TypeText,
																				ID:    "settings-active-model-label",
																				Props: map[string]any{"text": "", "fontSize": 12, "color": settingsText},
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
				ID:   "settings-form-models-show",
				Bind: map[string]string{"when": "signal:settings.form.has_models"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeScroll,
						ID:    "settings-form-models-scroll",
						Props: map[string]any{"maxHeight": 96, "gap": 0},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "settings-form-models-list",
								Props: map[string]any{"gap": 2},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeFor,
										ID:   "settings-form-models-for",
										Bind: map[string]string{"items": "signal:settings.form.models"},
										Children: []uidesc.DescNode{
											{
												Type: uidesc.TypeButton,
												ID:   "settings-form-model-button",
												Props: map[string]any{
													"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": settingsHoverBg,
													"padding": []int{4, 8}, "radius": 6, "fontSize": 11,
													"align": "start", "justify": "start",
												},
												Bind: map[string]string{"bg": "item:bg", "color": "item:color", "label": "item:label"},
												On: map[string]uidesc.CommandRef{
													"click": {Command: "settings.form.model.select", Args: []any{"item:value"}},
												},
												Children: []uidesc.DescNode{
													{
														Type:  uidesc.TypeText,
														ID:    "settings-form-model-label",
														Props: map[string]any{"text": "", "fontSize": 11, "color": settingsText},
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
