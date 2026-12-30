package renderer_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	cordis "github.com/chenjunqian/cordis-go"
	"github.com/egoist/mygo/ui"

	"loomos/internal/agentrt"
	"loomos/internal/host"
	loader "loomos/internal/loader/yaegi"
	"loomos/internal/pluginapi"
	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/sessionstore"
)

type settingsWindowCtl struct {
	mu     sync.Mutex
	opened map[string]pluginapi.WindowSpec
	closed []string
	focus  []string
}

func (c *settingsWindowCtl) Open(key string, spec pluginapi.WindowSpec, onClosed func()) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.opened == nil {
		c.opened = map[string]pluginapi.WindowSpec{}
	}
	c.opened[key] = spec
	return nil
}

func (c *settingsWindowCtl) Close(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = append(c.closed, key)
	return true
}

func (c *settingsWindowCtl) Focus(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.focus = append(c.focus, key)
	return true
}

func (c *settingsWindowCtl) snapshot() (map[string]pluginapi.WindowSpec, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	opened := map[string]pluginapi.WindowSpec{}
	for k, v := range c.opened {
		opened[k] = v
	}
	return opened, append([]string(nil), c.closed...)
}

type settingsSecrets struct {
	mu   sync.Mutex
	data map[string][]byte
}

func (s *settingsSecrets) Get(key string) ([]byte, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), v...), true, nil
}

func (s *settingsSecrets) Set(key string, value []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string][]byte{}
	}
	s.data[key] = append([]byte(nil), value...)
	return nil
}

func (s *settingsSecrets) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
	return nil
}

func (s *settingsSecrets) snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]string{}
	for k, v := range s.data {
		out[k] = string(v)
	}
	return out
}

func TestSettingsWindowModelProvidersAndSecurityBoundary(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	ctl := &settingsWindowCtl{}
	secrets := &settingsSecrets{}
	h.SetWindowController(ctl)
	h.SetSecretBackend(secrets)
	openedURL := ""
	h.SetURLOpener(func(raw string) error {
		openedURL = raw
		return nil
	})
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.LoadCorePlugins(os.DirFS(plugins)); err != nil {
		t.Fatalf("LoadCorePlugins() = %v", err)
	}

	// Main shell footer now hosts the setting button.
	mainRenderer := renderer.New(h)
	mainTester := ui.NewTester(mainRenderer.View, 960, 640)
	mainTester.Frame()
	if !mainTester.HasText("setting") {
		t.Fatalf("shell footer setting button missing; texts=%q", mainTester.Texts())
	}
	if err := mainTester.Click("setting"); err != nil {
		t.Fatalf("click setting: %v", err)
	}
	pluginID := ""
	for _, name := range l.Names() {
		if strings.HasSuffix(name, "/settings") || name == "settings" {
			pluginID = name
		}
	}
	if pluginID == "" {
		t.Fatalf("settings plugin not loaded: %v", l.Names())
	}
	opened, _ := ctl.snapshot()
	spec, ok := opened[pluginID+"/settings"]
	if !ok {
		t.Fatalf("settings window not opened: %#v", opened)
	}
	if spec.Page != "settings" || !spec.Modal {
		t.Fatalf("window spec = %#v", spec)
	}

	// Settings page renders two tabs and starts on General.
	pageRenderer := renderer.NewPage(h, "settings")
	tt := ui.NewTester(pageRenderer.View, 760, 900)
	tt.Frame()
	for _, want := range []string{"Settings", "General", "Model", "Language", "Font", "Theme"} {
		if !tt.HasText(want) {
			t.Fatalf("settings page missing %q; texts=%q", want, tt.Texts())
		}
	}
	// General preferences are UI-first but persist their selection.
	if err := tt.Click("English"); err != nil {
		t.Fatalf("click English: %v", err)
	}
	if got, _ := h.SignalValue("settings.language_options"); got == nil {
		t.Fatal("language options missing")
	}
	tt.Frame()
	if !tt.HasText("Preference saved") {
		t.Fatalf("preference saved message missing; texts=%q", tt.Texts())
	}

	if err := tt.Click("Model"); err != nil {
		t.Fatalf("click Model tab: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"DeepSeek Account", "OpenAI Account", "OpenCode Account", "MiniMax CN Account"} {
		if !tt.HasText(want) {
			t.Fatalf("model tab missing %q; texts=%q", want, tt.Texts())
		}
	}

	// Add an API-key provider through the UI, selecting the Anthropic protocol.
	if err := tt.Click("Add model provider"); err != nil {
		t.Fatalf("click add provider: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Add Model Provider") {
		t.Fatalf("add form not shown; texts=%q", tt.Texts())
	}
	if err := tt.Click("Use Anthropic preset"); err != nil {
		t.Fatalf("click Anthropic preset: %v", err)
	}
	tt.Frame()
	if got, _ := h.SignalValue("settings.form.base_url"); !strings.Contains(fmt.Sprint(got), "api.anthropic.com") {
		t.Fatalf("protocol preset base_url = %v", got)
	}
	if err := h.SetSignalValue("settings.form.name", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("settings.form.model", ""); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if err := tt.Click("Provider name input"); err != nil {
		t.Fatalf("click name input: %v", err)
	}
	tt.Type("Test Claude")
	if err := tt.Click("Model input"); err != nil {
		t.Fatalf("click model input: %v", err)
	}
	tt.Type("claude-test")
	if err := tt.Click("API key input"); err != nil {
		t.Fatalf("click API key input: %v", err)
	}
	tt.Type("sk-ant-secret-123456")
	if err := tt.Click("Save provider"); err != nil {
		t.Fatalf("click save provider: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Test Claude") {
		t.Fatalf("saved provider not listed; texts=%q", tt.Texts())
	}
	if !tt.HasText("Saved provider Test Claude") {
		t.Fatalf("save message missing; texts=%q", tt.Texts())
	}

	providersRaw, _ := h.SignalValue("settings.providers")
	providers, _ := providersRaw.([]any)
	var savedID string
	for _, item := range providers {
		row, _ := item.(map[string]any)
		if row["name"] == "Test Claude" {
			savedID, _ = row["id"].(string)
			if row["is_active"] != true {
				t.Fatalf("first configured provider not active: %#v", row)
			}
		}
	}
	if savedID == "" {
		t.Fatalf("saved provider id not found in %#v", providersRaw)
	}
	stored := secrets.snapshot()
	secretKey := pluginID + ":" + savedID
	if stored[secretKey] != "sk-ant-secret-123456" {
		t.Fatalf("secret not stored under scoped key %q: %#v", secretKey, stored)
	}
	// The API key must never be rendered or written to the KV file.
	for _, text := range tt.Texts() {
		if strings.Contains(text, "sk-ant-secret-123456") {
			t.Fatalf("API key leaked into rendered UI text: %q", text)
		}
	}
	kvPath := filepath.Join(stateRoot, "state", filepath.FromSlash(pluginID), "kv.json")
	kvData, err := os.ReadFile(kvPath)
	if err != nil {
		t.Fatalf("read KV file: %v", err)
	}
	if strings.Contains(string(kvData), "sk-ant-secret-123456") {
		t.Fatal("API key leaked into KV file")
	}

	// Editing keeps the stored secret when the key field is left blank.
	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("click edit: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Edit Model Provider") {
		t.Fatalf("edit form not shown; texts=%q", tt.Texts())
	}
	if got, _ := h.SignalValue("settings.form.key"); got != "" {
		t.Fatalf("edit form prefilled secret signal: %#v", got)
	}
	if err := tt.Click("Model input"); err != nil {
		t.Fatalf("click model input: %v", err)
	}
	// Replace model text by setting the bound signal through the input buffer is
	// unnecessary; save without changes and verify secret survives.
	if err := tt.Click("Save provider"); err != nil {
		t.Fatalf("click save provider (edit): %v", err)
	}
	tt.Frame()
	if got := secrets.snapshot()[secretKey]; got != "sk-ant-secret-123456" {
		t.Fatalf("secret lost after edit: %q", got)
	}

	// Account sign-in flow: open sign-in page, verify credential against a
	// local test server, and store it in the secret store.
	if err := tt.Click("Sign in with an account provider"); err != nil {
		t.Fatalf("click account add: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Connect with a Provider Account") {
		t.Fatalf("account form not shown; texts=%q", tt.Texts())
	}
	if err := tt.Click("Use DeepSeek preset"); err != nil {
		t.Fatalf("click DeepSeek preset: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Open provider sign-in page"); err != nil {
		t.Fatalf("click open sign-in page: %v", err)
	}
	if openedURL != "https://platform.deepseek.com/api_keys" {
		t.Fatalf("openedURL = %q", openedURL)
	}
	var completeMu sync.Mutex
	completeModel := ""
	completePrompt := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer deepseek-token-9999" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/chat/completions" {
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			completeMu.Lock()
			completeModel, _ = payload["model"].(string)
			if messages, ok := payload["messages"].([]any); ok && len(messages) > 0 {
				if msg, ok := messages[0].(map[string]any); ok {
					completePrompt, _ = msg["content"].(string)
				}
			}
			completeMu.Unlock()
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"provider reply"}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer server.Close()
	// Use the test server as the provider base URL via the bound input.
	if _, err := h.ExecCommand(context.Background(), "settings.form.preset", []any{"deepseek"}); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("settings.form.base_url", server.URL); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("settings.form.name", "DeepSeek Signed In"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Access token or API key input"); err != nil {
		t.Fatalf("click token input: %v", err)
	}
	tt.Type("deepseek-token-9999")
	if err := tt.Click("Connect provider"); err != nil {
		t.Fatalf("click complete sign-in: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Connected to DeepSeek Signed In") {
		t.Fatalf("sign-in message missing; texts=%q", tt.Texts())
	}
	if !tt.HasText("● Connected") {
		t.Fatalf("connected status missing; texts=%q", tt.Texts())
	}
	foundAccountSecret := false
	accountID := ""
	for key, value := range secrets.snapshot() {
		if strings.HasPrefix(key, pluginID+":") && value == "deepseek-token-9999" {
			foundAccountSecret = true
		}
	}
	if !foundAccountSecret {
		t.Fatalf("account token not stored in secret backend: %#v", secrets.snapshot())
	}
	providersRaw, _ = h.SignalValue("settings.providers")
	for _, item := range providersRaw.([]any) {
		row, _ := item.(map[string]any)
		if row["name"] == "DeepSeek Signed In" {
			accountID, _ = row["id"].(string)
		}
	}
	if accountID == "" {
		t.Fatalf("signed-in account provider missing from list: %#v", providersRaw)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.activate", []any{accountID}); err != nil {
		t.Fatalf("activate account provider: %v", err)
	}
	reply, err := h.ExecCommand(context.Background(), "settings.model.complete", []any{"hello"})
	if err != nil {
		t.Fatalf("settings.model.complete = %v", err)
	}
	if reply != "provider reply" {
		t.Fatalf("settings.model.complete = %#v, want provider reply", reply)
	}

	// The configured provider is also the default adapter for new agent
	// sessions, so normal chat uses the selected protocol/model/credential.
	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatalf("sessionstore.New: %v", err)
	}
	rt := agentrt.New(h, store)
	defer rt.Close()
	rec, err := rt.NewSession("Provider chat", "", "")
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if rec.AdapterID != "loomos/model-provider" {
		t.Fatalf("default adapter = %q, want loomos/model-provider", rec.AdapterID)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hello provider", nil); err != nil {
		t.Fatalf("SendPrompt: %v", err)
	}
	rt.Flush()
	timeline, _ := h.SignalValue("agent.timeline")
	if !strings.Contains(fmt.Sprint(timeline), "provider reply") {
		t.Fatalf("provider reply not projected into timeline: %#v", timeline)
	}
	completeMu.Lock()
	gotModel, gotPrompt := completeModel, completePrompt
	completeMu.Unlock()
	if gotModel != "deepseek-chat" || gotPrompt != "hello provider" {
		t.Fatalf("provider request = model %q prompt %q", gotModel, gotPrompt)
	}

	// Provider list command never exposes secrets.
	listRaw, err := h.ExecCommand(context.Background(), "settings.providers.list", nil)
	if err != nil {
		t.Fatalf("settings.providers.list = %v", err)
	}
	for _, item := range listRaw.([]any) {
		row, _ := item.(map[string]any)
		for _, value := range row {
			if strings.Contains(fmt.Sprint(value), "sk-ant-secret") || strings.Contains(fmt.Sprint(value), "deepseek-token") {
				t.Fatalf("provider list leaked secret: %#v", row)
			}
		}
	}

	// Deleting a provider removes its secret and metadata.
	if _, err := h.ExecCommand(context.Background(), "settings.provider.delete", []any{savedID}); err != nil {
		t.Fatalf("delete provider: %v", err)
	}
	if _, ok := secrets.snapshot()[secretKey]; ok {
		t.Fatal("secret still present after delete")
	}
	tt.Frame()
	if !tt.HasText("Deleted provider Test Claude") {
		t.Fatalf("delete message missing; texts=%q", tt.Texts())
	}
	if _, err := h.ExecCommand(context.Background(), "settings.view.list", nil); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("Test Claude") {
		t.Fatalf("deleted provider row still rendered; texts=%q", tt.Texts())
	}
	providersRaw, _ = h.SignalValue("settings.providers")
	for _, item := range providersRaw.([]any) {
		row, _ := item.(map[string]any)
		if row["id"] == savedID || row["name"] == "Test Claude" {
			t.Fatalf("deleted provider still listed: %#v", row)
		}
	}

	// Unloading settings closes its window and restores the shell footer.
	opened, _ = ctl.snapshot()
	_ = opened
	if err := l.Unload(pluginID); err != nil {
		t.Fatalf("unload settings: %v", err)
	}
	_, closed := ctl.snapshot()
	foundClose := false
	for _, key := range closed {
		if key == pluginID+"/settings" {
			foundClose = true
		}
	}
	if !foundClose {
		t.Fatalf("settings window not closed on unload: %v", closed)
	}
	if h.HasPage("settings") {
		t.Fatal("settings page still registered after unload")
	}
	mainTester.Frame()
	if mainTester.HasText("setting") {
		t.Fatal("setting footer button still rendered after unload")
	}
	if !mainTester.HasText("loomos") {
		t.Fatalf("shell footer default not restored; texts=%q", mainTester.Texts())
	}

	// A fresh host over the same state/secrets restores non-secret provider
	// config, the active selection, and the provider adapter.
	root2 := cordis.New()
	defer root2.Fiber().Dispose()
	h2 := host.New()
	h2.SetStateRoot(stateRoot)
	h2.SetSecretBackend(secrets)
	l2 := loader.New(root2, h2)
	if _, err := l2.LoadCorePlugins(os.DirFS(plugins)); err != nil {
		t.Fatalf("reload core plugins: %v", err)
	}
	listRaw, err = h2.ExecCommand(context.Background(), "settings.providers.list", nil)
	if err != nil {
		t.Fatalf("settings.providers.list after restart: %v", err)
	}
	restored := false
	for _, item := range listRaw.([]any) {
		row, _ := item.(map[string]any)
		if row["name"] == "DeepSeek Signed In" && row["configured"] == true && row["active"] == true {
			restored = true
		}
	}
	if !restored {
		t.Fatalf("provider config not restored after restart: %#v", listRaw)
	}
	if _, ok := h2.AgentAdapterByID("loomos/model-provider"); !ok {
		t.Fatal("model provider adapter not restored after restart")
	}
}

func TestSettingsProviderProtocolsAndRequestHeaders(t *testing.T) {
	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	h.SetStateRoot(t.TempDir())
	h.SetSecretBackend(&settingsSecrets{})
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.LoadDir(filepath.Join(plugins, "settings")); err != nil {
		t.Fatalf("LoadDir(settings) = %v", err)
	}

	var mu sync.Mutex
	anthropicModel := ""
	anthropicHeader := ""
	anthropicPath := ""
	anthropicServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		anthropicModel, _ = payload["model"].(string)
		anthropicHeader = r.Header.Get("x-api-key")
		anthropicPath = r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"anthropic reply"}]}`))
	}))
	defer anthropicServer.Close()

	if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.form.protocol.set", []any{"anthropic"}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"settings.form.name":     "Anthropic Protocol",
		"settings.form.base_url": anthropicServer.URL,
		"settings.form.model":    "claude-test",
		"settings.form.key":      "anthropic-secret",
	} {
		if err := h.SetSignalValue(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
		t.Fatalf("save anthropic provider: %v", err)
	}
	reply, err := h.ExecCommand(context.Background(), "settings.model.complete", []any{"hi anthropic"})
	if err != nil {
		t.Fatalf("anthropic complete: %v", err)
	}
	if reply != "anthropic reply" {
		t.Fatalf("anthropic reply = %#v", reply)
	}
	mu.Lock()
	gotModel, gotHeader, gotPath := anthropicModel, anthropicHeader, anthropicPath
	mu.Unlock()
	if gotModel != "claude-test" || gotHeader != "anthropic-secret" || gotPath != "/v1/messages" {
		t.Fatalf("anthropic request = model %q header %q path %q", gotModel, gotHeader, gotPath)
	}

	geminiKeyInQuery := true
	geminiHeader := ""
	geminiPath := ""
	geminiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		geminiKeyInQuery = strings.Contains(r.URL.RawQuery, "gemini-secret")
		geminiHeader = r.Header.Get("x-goog-api-key")
		geminiPath = r.URL.Path
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"gemini reply"}]}}]}`))
	}))
	defer geminiServer.Close()

	if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.form.protocol.set", []any{"gemini"}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"settings.form.name":     "Gemini Protocol",
		"settings.form.base_url": geminiServer.URL,
		"settings.form.model":    "gemini-test",
		"settings.form.key":      "gemini-secret",
	} {
		if err := h.SetSignalValue(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
		t.Fatalf("save gemini provider: %v", err)
	}
	providersRaw, _ := h.SignalValue("settings.providers")
	geminiID := ""
	for _, item := range providersRaw.([]any) {
		row, _ := item.(map[string]any)
		if row["name"] == "Gemini Protocol" {
			geminiID, _ = row["id"].(string)
		}
	}
	if geminiID == "" {
		t.Fatalf("gemini provider missing: %#v", providersRaw)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.activate", []any{geminiID}); err != nil {
		t.Fatal(err)
	}
	reply, err = h.ExecCommand(context.Background(), "settings.model.complete", []any{"hi gemini"})
	if err != nil {
		t.Fatalf("gemini complete: %v", err)
	}
	if reply != "gemini reply" {
		t.Fatalf("gemini reply = %#v", reply)
	}
	mu.Lock()
	keyInQuery, gHeader, gPath := geminiKeyInQuery, geminiHeader, geminiPath
	mu.Unlock()
	if keyInQuery || gHeader != "gemini-secret" || gPath != "/models/gemini-test:generateContent" {
		t.Fatalf("gemini request = keyInQuery %v header %q path %q", keyInQuery, gHeader, gPath)
	}
	// Changing the endpoint while leaving the key blank must not reuse the
	// stored credential for the new host.
	anthropicID := ""
	providersRaw, _ = h.SignalValue("settings.providers")
	for _, item := range providersRaw.([]any) {
		row, _ := item.(map[string]any)
		if row["name"] == "Anthropic Protocol" {
			anthropicID, _ = row["id"].(string)
		}
	}
	if anthropicID == "" {
		t.Fatalf("anthropic provider missing: %#v", providersRaw)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.edit", []any{anthropicID}); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("settings.form.base_url", "http://127.0.0.1:1/changed"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
		t.Fatal(err)
	}
	msg, _ := h.SignalValue("settings.message")
	if !strings.Contains(fmt.Sprint(msg), "Re-enter the API key") {
		t.Fatalf("endpoint change without key not rejected: %#v", msg)
	}

	if _, err := h.ExecCommand(context.Background(), "settings.provider.delete", []any{geminiID}); err != nil {
		t.Fatalf("delete gemini provider: %v", err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.activate", []any{geminiID}); err == nil {
		t.Fatal("activating deleted provider succeeded")
	}
	if _, err := h.ExecCommand(context.Background(), "settings.model.complete", []any{"after delete"}); err == nil {
		t.Fatal("model completion succeeded without an active provider")
	}
}
