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
	"time"

	cordis "github.com/chenjunqian/cordis-go"
	"github.com/egoist/mygo/ui"

	"loomos/internal/agentrt"
	"loomos/internal/host"
	loader "loomos/internal/loader/yaegi"
	"loomos/internal/pluginapi"
	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/sessionstore"
	"loomos/internal/uidesc"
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
	waitFor(t, tt, func() bool {
		return tt.HasText("Test Claude")
	})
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
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rt.Flush()
		timeline, _ := h.SignalValue("agent.timeline")
		status, _ := h.SignalValue("agent.active.status")
		if strings.Contains(fmt.Sprint(timeline), "provider reply") && status == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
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

type fakePiSwitchAdapter struct {
	mu       sync.Mutex
	sinks    map[string]pluginapi.AgentStreamSink
	setCalls []string
	prompts  []string
}

func (a *fakePiSwitchAdapter) Probe(context.Context) (pluginapi.AgentProbeResult, error) {
	return pluginapi.AgentProbeResult{Available: true, Detail: "fake-pi"}, nil
}

func (a *fakePiSwitchAdapter) options() []pluginapi.AgentOption {
	return []pluginapi.AgentOption{
		{
			ID:           "model",
			Label:        "Model",
			Value:        "minimax-cn/MiniMax-M3.1-Flash",
			Choices:      []string{"minimax-cn/MiniMax-M3.1-Flash"},
			ChoiceLabels: []string{"MiniMax-M3.1-Flash"},
			Category:     "model",
		},
		{
			ID:       "thinking",
			Label:    "Thinking",
			Value:    "low",
			Choices:  []string{"off", "low", "high"},
			Category: "thinking",
		},
	}
}

func (a *fakePiSwitchAdapter) OpenSession(_ context.Context, req pluginapi.AgentOpenRequest) (pluginapi.AgentOpenResult, error) {
	a.mu.Lock()
	if a.sinks == nil {
		a.sinks = map[string]pluginapi.AgentStreamSink{}
	}
	a.sinks[req.SessionID] = req.Sink
	a.mu.Unlock()
	if req.Sink != nil {
		req.Sink.UpdateOptions(req.SessionID, a.options())
	}
	return pluginapi.AgentOpenResult{Options: a.options()}, nil
}

func (a *fakePiSwitchAdapter) SendPrompt(_ context.Context, req pluginapi.AgentPromptRequest) error {
	a.mu.Lock()
	a.prompts = append(a.prompts, req.Text)
	sink := a.sinks[req.SessionID]
	a.mu.Unlock()
	if sink != nil {
		sink.EmitTextDelta(req.SessionID, req.TurnID, req.TurnID+":pi", "assistant", "pi reply")
		sink.Emit([]pluginapi.AgentEvent{{Type: "turn_done", SessionID: req.SessionID, TurnID: req.TurnID}})
	}
	return nil
}

func (a *fakePiSwitchAdapter) Cancel(context.Context, string, string) error { return nil }
func (a *fakePiSwitchAdapter) ReplyInteraction(context.Context, pluginapi.AgentInteractionReply) error {
	return nil
}
func (a *fakePiSwitchAdapter) SetOption(_ context.Context, _ string, optionID, value string) error {
	a.mu.Lock()
	a.setCalls = append(a.setCalls, optionID+"="+value)
	a.mu.Unlock()
	return nil
}
func (a *fakePiSwitchAdapter) CloseSession(_ context.Context, sessionID string) error {
	a.mu.Lock()
	delete(a.sinks, sessionID)
	a.mu.Unlock()
	return nil
}

func TestSettingsAnthropicReasoningMultiTurnAndCancel(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	probePOST := false
	slowCh := make(chan struct{})
	releaseSlow := make(chan struct{})
	defer close(releaseSlow)
	slowMode := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "minimax-key-1234" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			http.NotFound(w, r)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		maxTok, _ := payload["max_tokens"].(float64)
		if maxTok == 1 {
			mu.Lock()
			probePOST = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
			return
		}
		mu.Lock()
		isSlow := slowMode
		bodies = append(bodies, payload)
		turnNum := len(bodies)
		mu.Unlock()
		if isSlow {
			close(slowCh)
			select {
			case <-r.Context().Done():
				return
			case <-releaseSlow:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		resp := fmt.Sprintf(`{"content":[{"type":"thinking","thinking":"step %d"},{"type":"text","text":"minimax answer %d"}],"usage":{"input_tokens":12,"output_tokens":8,"cache_read_input_tokens":4}}`, turnNum, turnNum)
		_, _ = w.Write([]byte(resp))
	}))
	defer server.Close()

	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	h.SetSecretBackend(&settingsSecrets{})
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.LoadDir(filepath.Join(plugins, "settings")); err != nil {
		t.Fatalf("LoadDir(settings) = %v", err)
	}

	// Account flow should verify via POST /v1/messages fallback when GET /v1/models returns 404.
	if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"account"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.form.preset", []any{"minimax"}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"settings.form.name":     "MiniMax CN Account",
		"settings.form.base_url": server.URL,
		"settings.form.model":    "MiniMax-M4",
		"settings.form.key":      "minimax-key-1234",
	} {
		if err := h.SetSignalValue(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.ExecCommand(context.Background(), "settings.account.complete", nil); err != nil {
		t.Fatalf("account complete: %v", err)
	}
	mu.Lock()
	gotProbe := probePOST
	mu.Unlock()
	if !gotProbe {
		t.Fatal("expected checkProvider to fall back to POST /v1/messages on 404")
	}

	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("MiniMax chat", stateRoot, "loomos/model-provider")
	if err != nil {
		t.Fatal(err)
	}

	// Turn 1: thinking + text + usage.
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "first question", nil); err != nil {
		t.Fatalf("SendPrompt 1: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rt.Flush()
		tl, _ := h.SignalValue("agent.timeline")
		status, _ := h.SignalValue("agent.active.status")
		if strings.Contains(fmt.Sprint(tl), "minimax answer 1") && status == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rt.Flush()
	tlRaw, _ := h.SignalValue("agent.timeline")
	tlStr := fmt.Sprint(tlRaw)
	if !strings.Contains(tlStr, "step 1") || !strings.Contains(tlStr, "minimax answer 1") {
		t.Fatalf("timeline missing thinking or text: %s", tlStr)
	}
	metricsRaw, _ := h.SignalValue("agent.metrics")
	metrics, _ := metricsRaw.(map[string]any)
	if metrics["input_tokens"] != int64(12) || metrics["output_tokens"] != int64(8) || metrics["cached_tokens"] != int64(4) {
		t.Fatalf("metrics = %#v", metricsRaw)
	}

	// Turn 2: sends full history (user 1, assistant 1, user 2).
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "second question", nil); err != nil {
		t.Fatalf("SendPrompt 2: %v", err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rt.Flush()
		tl, _ := h.SignalValue("agent.timeline")
		status, _ := h.SignalValue("agent.active.status")
		if strings.Contains(fmt.Sprint(tl), "minimax answer 2") && status == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(bodies) < 2 {
		mu.Unlock()
		t.Fatalf("expected 2 requests, got %d", len(bodies))
	}
	msgs, _ := bodies[1]["messages"].([]any)
	mu.Unlock()
	if len(msgs) != 3 {
		t.Fatalf("turn 2 messages len = %d, want 3: %#v", len(msgs), msgs)
	}

	// Turn 3: slow request returns immediately from SendPrompt and Cancel aborts it cleanly.
	mu.Lock()
	slowMode = true
	mu.Unlock()
	start := time.Now()
	turnID, err := rt.SendPrompt(context.Background(), rec.ID, "slow question", nil)
	if err != nil {
		t.Fatalf("SendPrompt 3: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("SendPrompt blocked for %v; expected async dispatch", elapsed)
	}
	select {
	case <-slowCh:
	case <-time.After(3 * time.Second):
		t.Fatal("slow request never reached server")
	}
	if err := rt.Cancel(context.Background(), rec.ID, turnID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rt.Flush()
		status, _ := h.SignalValue("agent.active.status")
		if status == "idle" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	status, _ := h.SignalValue("agent.active.status")
	t.Fatalf("status after Cancel = %#v, want idle", status)
}

func TestSettingsModelSelectorCrossAdapterSwitching(t *testing.T) {
	var mu sync.Mutex
	var gotModels []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		gotModels = append(gotModels, fmt.Sprint(payload["model"]))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"settings minimax ok"}]}`))
	}))
	defer server.Close()

	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	h.SetSecretBackend(&settingsSecrets{})
	fakePi := &fakePiSwitchAdapter{}
	piScope := h.Scope(root, "loomos/adapter-pi")
	piScope.AgentAdapter(pluginapi.AgentAdapterDescriptor{
		ID:          "pi",
		DisplayName: "Pi Coding Agent",
		Options:     fakePi.options(),
	}, fakePi)

	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shell", "agent", "settings"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("Existing pi session", stateRoot, "pi")
	if err != nil {
		t.Fatal(err)
	}

	// Open session once so pi's model list is cached.
	if _, err := h.ExecCommand(context.Background(), "options.refresh", nil); err != nil {
		t.Fatal(err)
	}

	// Configure MiniMax CN in Settings.
	if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.form.protocol.set", []any{"anthropic"}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"settings.form.name":     "MiniMax CN Account",
		"settings.form.base_url": server.URL,
		"settings.form.model":    "MiniMax-M4",
		"settings.form.key":      "mm-secret-5678",
	} {
		if err := h.SetSignalValue(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
		t.Fatal(err)
	}

	// Model groups must include both pi and Settings providers right away.
	groupsRaw, _ := h.SignalValue("agent.model_groups")
	groupsStr := fmt.Sprint(groupsRaw)
	if !strings.Contains(groupsStr, "MiniMax-M3.1-Flash") || !strings.Contains(groupsStr, "MiniMax CN Account (Settings)") || !strings.Contains(groupsStr, "MiniMax-M4") {
		t.Fatalf("model_groups = %s", groupsStr)
	}

	// Render chat composer and select MiniMax-M4 from the Model button.
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 980, 695)
	tt.Frame()
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("open model selector: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Model value") })
	if err := tt.Click("Model"); err != nil {
		t.Fatalf("open model submenu: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("MiniMax CN Account (Settings)") && tt.HasText("MiniMax-M4") && tt.HasText("MiniMax-M3.1-Flash")
	})
	if err := tt.Click("MiniMax-M4"); err != nil {
		t.Fatalf("select MiniMax-M4: %v", err)
	}
	waitFor(t, tt, func() bool {
		summary, _ := h.SignalValue("agent.model_summary")
		adapter, _ := h.SignalValue("agent.active.adapter")
		return strings.HasPrefix(fmt.Sprint(summary), "MiniMax-M4") && adapter == "loomos/model-provider"
	})

	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hello from minimax", nil); err != nil {
		t.Fatalf("SendPrompt to settings provider: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rt.Flush()
		tl, _ := h.SignalValue("agent.timeline")
		status, _ := h.SignalValue("agent.active.status")
		if strings.Contains(fmt.Sprint(tl), "settings minimax ok") && status == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	modelsSnapshot := append([]string(nil), gotModels...)
	mu.Unlock()
	if len(modelsSnapshot) != 1 || modelsSnapshot[0] != "MiniMax-M4" {
		t.Fatalf("settings provider got models = %v, want [MiniMax-M4]", modelsSnapshot)
	}

	// Switch back to pi model from the same Model button.
	if err := tt.Click("Model selector"); err != nil {
		t.Fatalf("reopen model selector: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Model value") })
	if err := tt.Click("Model"); err != nil {
		t.Fatalf("reopen model submenu: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("MiniMax-M3.1-Flash") })
	if err := tt.Click("MiniMax-M3.1-Flash"); err != nil {
		t.Fatalf("select MiniMax-M3.1-Flash: %v", err)
	}
	waitFor(t, tt, func() bool {
		adapter, _ := h.SignalValue("agent.active.adapter")
		summary, _ := h.SignalValue("agent.model_summary")
		return adapter == "pi" && strings.HasPrefix(fmt.Sprint(summary), "MiniMax-M3.1-Flash")
	})
}

func TestSettingsMultipleProvidersSwitchInModelMenu(t *testing.T) {
	var mu sync.Mutex
	var hits []string
	mmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		mu.Lock()
		hits = append(hits, "minimax:"+r.Header.Get("x-api-key"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"from minimax"}]}`))
	}))
	defer mmServer.Close()

	dsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		mu.Lock()
		hits = append(hits, "deepseek:"+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"from deepseek"}}]}`))
	}))
	defer dsServer.Close()

	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	h.SetSecretBackend(&settingsSecrets{})
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent", "settings"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	addProvider := func(name, protocol, baseURL, model, key string) {
		if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.ExecCommand(context.Background(), "settings.form.protocol.set", []any{protocol}); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"settings.form.name":     name,
			"settings.form.base_url": baseURL,
			"settings.form.model":    model,
			"settings.form.key":      key,
		} {
			if err := h.SetSignalValue(k, v); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
			t.Fatal(err)
		}
	}
	addProvider("MiniMax Plan", "anthropic", mmServer.URL, "MiniMax-M4", "mm-key")
	addProvider("DeepSeek Plan", "openai", dsServer.URL, "deepseek-chat", "ds-key")

	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("Multi provider", stateRoot, "loomos/model-provider")
	if err != nil {
		t.Fatal(err)
	}

	choicesRaw, _ := h.SignalValue("agent.model_choices")
	choicesStr := fmt.Sprint(choicesRaw)
	if !strings.Contains(choicesStr, "MiniMax Plan/MiniMax-M4") || !strings.Contains(choicesStr, "DeepSeek Plan/deepseek-chat") {
		t.Fatalf("model_choices missing configured providers: %s", choicesStr)
	}

	waitReply := func(want string) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			rt.Flush()
			tl, _ := h.SignalValue("agent.timeline")
			status, _ := h.SignalValue("agent.active.status")
			if strings.Contains(fmt.Sprint(tl), want) && status == "idle" {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		tl, _ := h.SignalValue("agent.timeline")
		t.Fatalf("timeout waiting for %q in timeline: %#v", want, tl)
	}

	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "MiniMax Plan/MiniMax-M4", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi mm", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("from minimax")

	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "DeepSeek Plan/deepseek-chat", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi ds", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("from deepseek")

	mu.Lock()
	gotHits := append([]string(nil), hits...)
	mu.Unlock()
	if len(gotHits) != 2 || gotHits[0] != "minimax:mm-key" || gotHits[1] != "deepseek:Bearer ds-key" {
		t.Fatalf("provider hits = %v", gotHits)
	}
}

func TestSettingsProviderModelDiscoveryAndSelection(t *testing.T) {
	var mu sync.Mutex
	var sentModels []string

	// OpenAI-compatible server advertising 3 models via GET /models.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"model-alpha"},{"id":"model-beta"},{"id":"model-gamma"}]}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		sentModels = append(sentModels, fmt.Sprint(payload["model"]))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok from discovered"}}]}`))
	}))
	defer server.Close()

	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	h.SetSecretBackend(&settingsSecrets{})
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"shell", "agent", "settings"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	// Save provider initially with just model-alpha; activation discovers all 3.
	if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"settings.form.name":     "Custom OpenAI",
		"settings.form.base_url": server.URL,
		"settings.form.model":    "model-alpha",
		"settings.form.key":      "key-1234",
	} {
		if err := h.SetSignalValue(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
		t.Fatal(err)
	}

	// Find saved provider ID and activate it explicitly to trigger discovery.
	listRaw, err := h.ExecCommand(context.Background(), "settings.providers.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	provID := ""
	for _, item := range listRaw.([]any) {
		row, _ := item.(map[string]any)
		if row["name"] == "Custom OpenAI" {
			provID, _ = row["id"].(string)
		}
	}
	if provID == "" {
		t.Fatalf("saved provider not found: %#v", listRaw)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.provider.activate", []any{provID}); err != nil {
		t.Fatal(err)
	}

	// All 3 models appear in Settings -> Model page signals.
	activeModelsRaw, _ := h.SignalValue("settings.active_models")
	activeModelsStr := fmt.Sprint(activeModelsRaw)
	for _, m := range []string{"model-alpha", "model-beta", "model-gamma"} {
		if !strings.Contains(activeModelsStr, m) {
			t.Fatalf("settings.active_models missing %q: %s", m, activeModelsStr)
		}
	}

	// Verify Settings UI renders Available Models card and selecting model-beta works.
	if _, err := h.ExecCommand(context.Background(), "settings.tab.set", []any{"model"}); err != nil {
		t.Fatal(err)
	}
	pageRenderer := renderer.NewPage(h, "settings")
	tt := ui.NewTester(pageRenderer.View, 760, 900)
	tt.Frame()
	if !tt.HasText("Available Models") || !tt.HasText("model-beta") || !tt.HasText("model-gamma") {
		t.Fatalf("settings Model page missing discovered models; texts=%q", tt.Texts())
	}
	if err := tt.Click("model-beta"); err != nil {
		t.Fatalf("click model-beta in settings: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("Active model set to model-beta")
	})
	if !tt.HasText("Active model set to model-beta") {
		t.Fatalf("expected active model message; texts=%q", tt.Texts())
	}

	// All 3 models also appear in the chat composer Model popup.
	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("Discovery chat", stateRoot, "loomos/model-provider")
	if err != nil {
		t.Fatal(err)
	}
	groupsRaw, _ := h.SignalValue("agent.model_groups")
	groupsStr := fmt.Sprint(groupsRaw)
	for _, m := range []string{"model-alpha", "model-beta", "model-gamma"} {
		if !strings.Contains(groupsStr, m) {
			t.Fatalf("agent.model_groups missing %q: %s", m, groupsStr)
		}
	}

	// Selecting model-gamma from the chat composer routes requests with model-gamma.
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "Custom OpenAI/model-gamma", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hello gamma", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rt.Flush()
		tl, _ := h.SignalValue("agent.timeline")
		status, _ := h.SignalValue("agent.active.status")
		if strings.Contains(fmt.Sprint(tl), "ok from discovered") && status == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	got := append([]string(nil), sentModels...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "model-gamma" {
		t.Fatalf("sent models = %v, want [model-gamma]", got)
	}
}

func TestSettingsMiniMaxFallbackModelsVisibleAndSelectable(t *testing.T) {
	var mu sync.Mutex
	var sentModels []string

	// Anthropic/MiniMax gateway where GET /v1/models returns 404 but POST /v1/messages works.
	mmServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			http.NotFound(w, r)
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		maxTok, _ := payload["max_tokens"].(float64)
		w.Header().Set("Content-Type", "application/json")
		if maxTok == 1 {
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
			return
		}
		mu.Lock()
		sentModels = append(sentModels, fmt.Sprint(payload["model"]))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"minimax reply"}]}`))
	}))
	defer mmServer.Close()

	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	h.SetSecretBackend(&settingsSecrets{})
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent", "settings"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	// Select MiniMax preset so fallback M-series models are seeded, then point at mock server.
	if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"account"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.form.preset", []any{"minimax"}); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("settings.form.base_url", mmServer.URL); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("settings.form.key", "mm-token-1234"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "settings.account.complete", nil); err != nil {
		t.Fatal(err)
	}

	// Both Settings and chat composer signals include MiniMax-M4 and MiniMax-M3.1-Flash.
	activeModelsRaw, _ := h.SignalValue("settings.active_models")
	activeModelsStr := fmt.Sprint(activeModelsRaw)
	for _, m := range []string{"MiniMax-M4", "MiniMax-M3.1-Flash", "MiniMax-M3"} {
		if !strings.Contains(activeModelsStr, m) {
			t.Fatalf("settings.active_models missing %q: %s", m, activeModelsStr)
		}
	}

	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("MiniMax models", stateRoot, "loomos/model-provider")
	if err != nil {
		t.Fatal(err)
	}
	choicesRaw, _ := h.SignalValue("agent.model_choices")
	choicesStr := fmt.Sprint(choicesRaw)
	for _, m := range []string{"MiniMax-M4", "MiniMax-M3.1-Flash", "MiniMax-M3"} {
		if !strings.Contains(choicesStr, m) {
			t.Fatalf("agent.model_choices missing %q: %s", m, choicesStr)
		}
	}

	// Switching between MiniMax-M4 and MiniMax-M3.1-Flash sends the chosen model ID.
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "MiniMax CN/MiniMax-M3.1-Flash", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi flash", nil); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rt.Flush()
		tl, _ := h.SignalValue("agent.timeline")
		status, _ := h.SignalValue("agent.active.status")
		if strings.Contains(fmt.Sprint(tl), "minimax reply") && status == "idle" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	got := append([]string(nil), sentModels...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "MiniMax-M3.1-Flash" {
		t.Fatalf("sent models = %v, want [MiniMax-M3.1-Flash]", got)
	}
}

func TestSettingsProviderThinkingOptionAndRuntimeEnv(t *testing.T) {
	var mu sync.Mutex
	var anthropicBodies []map[string]any
	var openaiBodies []map[string]any
	var geminiBodies []map[string]any

	anthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		anthropicBodies = append(anthropicBodies, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"anth ok"}]}`))
	}))
	defer anthServer.Close()

	oaiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		openaiBodies = append(openaiBodies, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"oai ok"}}]}`))
	}))
	defer oaiServer.Close()

	gemServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"models":[]}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		geminiBodies = append(geminiBodies, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"gem ok"}]}}]}`))
	}))
	defer gemServer.Close()

	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	h.SetSecretBackend(&settingsSecrets{})
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent", "settings"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	add := func(name, protocol, baseURL, model, key string) {
		if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.ExecCommand(context.Background(), "settings.form.protocol.set", []any{protocol}); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"settings.form.name":     name,
			"settings.form.base_url": baseURL,
			"settings.form.model":    model,
			"settings.form.key":      key,
		} {
			if err := h.SetSignalValue(k, v); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
			t.Fatal(err)
		}
	}
	add("Anth Test", "anthropic", anthServer.URL, "claude-sonnet-4-5", "anth-secret-1")
	add("OAI Test", "openai", oaiServer.URL, "gpt-5", "oai-secret-2")
	add("Gem Test", "gemini", gemServer.URL, "gemini-2.5-pro", "gem-secret-3")
	// Also save a built-in host provider to verify env var mapping.
	add("MiniMax Official", "anthropic", "https://api.minimaxi.com/anthropic", "MiniMax-M4", "mm-official-secret")

	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("Thinking test", stateRoot, "loomos/model-provider")
	if err != nil {
		t.Fatal(err)
	}

	// Verify thinking choices exist and default is off.
	thinkRaw, _ := h.SignalValue("agent.thinking_choices")
	for _, want := range []string{"off", "minimal", "low", "medium", "high"} {
		if !strings.Contains(fmt.Sprint(thinkRaw), want) {
			t.Fatalf("agent.thinking_choices missing %q: %#v", want, thinkRaw)
		}
	}

	waitReply := func(want string) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			rt.Flush()
			tl, _ := h.SignalValue("agent.timeline")
			status, _ := h.SignalValue("agent.active.status")
			if strings.Contains(fmt.Sprint(tl), want) && status == "idle" {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		tl, _ := h.SignalValue("agent.timeline")
		t.Fatalf("timeout waiting for %q in timeline: %#v", want, tl)
	}

	// Default thinking=off omits thinking fields on Anthropic.
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "no think", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("anth ok")

	// Set thinking=high and verify summary + all 3 protocol payloads.
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"thinking", "high"}); err != nil {
		t.Fatal(err)
	}
	if summary, _ := h.SignalValue("agent.model_summary"); !strings.Contains(fmt.Sprint(summary), "High ^") {
		t.Fatalf("model_summary = %#v, want High ^ suffix", summary)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "anth high", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("anth ok")

	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "OAI Test/gpt-5", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "oai high", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("oai ok")

	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "Gem Test/gemini-2.5-pro", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "gem high", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("gem ok")

	mu.Lock()
	if len(anthropicBodies) != 2 {
		mu.Unlock()
		t.Fatalf("anthropicBodies len = %d, want 2", len(anthropicBodies))
	}
	if _, hasThink := anthropicBodies[0]["thinking"]; hasThink {
		mu.Unlock()
		t.Fatalf("thinking=off should omit thinking field: %#v", anthropicBodies[0])
	}
	anthThink, _ := anthropicBodies[1]["thinking"].(map[string]any)
	anthMax, _ := anthropicBodies[1]["max_tokens"].(float64)
	if anthThink["type"] != "enabled" || anthThink["budget_tokens"] != float64(8192) || anthMax < 12288 {
		mu.Unlock()
		t.Fatalf("anthropic high payload invalid: %#v", anthropicBodies[1])
	}
	if len(openaiBodies) != 1 || openaiBodies[0]["reasoning_effort"] != "high" {
		mu.Unlock()
		t.Fatalf("openai high payload invalid: %#v", openaiBodies)
	}
	var gemBudget float64
	if len(geminiBodies) == 1 {
		gc, _ := geminiBodies[0]["generationConfig"].(map[string]any)
		tc, _ := gc["thinkingConfig"].(map[string]any)
		gemBudget, _ = tc["thinkingBudget"].(float64)
	}
	mu.Unlock()
	if gemBudget != 8192 {
		t.Fatalf("gemini thinkingBudget = %v, want 8192", gemBudget)
	}

	// Verify settings.runtime.env maps built-in hosts and custom endpoints, while settings.providers.list stays secret-free.
	envRaw, err := h.ExecCommand(context.Background(), "settings.runtime.env", nil)
	if err != nil {
		t.Fatalf("settings.runtime.env: %v", err)
	}
	envStr := fmt.Sprint(envRaw)
	if !strings.Contains(envStr, "MINIMAX_CN_API_KEY=mm-official-secret") {
		t.Fatalf("runtime env missing MINIMAX_CN_API_KEY: %s", envStr)
	}
	if !strings.Contains(envStr, "LOOMOS_PROVIDER_KEY_") {
		t.Fatalf("runtime env missing custom LOOMOS_PROVIDER_KEY_*: %s", envStr)
	}
	listRaw, err := h.ExecCommand(context.Background(), "settings.providers.list", nil)
	if err != nil {
		t.Fatal(err)
	}
	listStr := fmt.Sprint(listRaw)
	for _, secret := range []string{"anth-secret-1", "oai-secret-2", "gem-secret-3", "mm-official-secret"} {
		if strings.Contains(listStr, secret) {
			t.Fatalf("settings.providers.list leaked secret %q", secret)
		}
	}
}

func TestSettingsPerModelThinkingLevelsAndWireFormats(t *testing.T) {
	var mu sync.Mutex
	var anthBodies []map[string]any
	var dsBodies []map[string]any

	anthServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		anthBodies = append(anthBodies, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"m4 ok"}]}`))
	}))
	defer anthServer.Close()

	dsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[]}`))
			return
		}
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		dsBodies = append(dsBodies, payload)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ds ok"}}]}`))
	}))
	defer dsServer.Close()

	// Seed a fake local pi-ai catalog dir to verify direct catalog loading.
	piAgentDir := t.TempDir()
	dataDir := filepath.Join(piAgentDir, "install", "releases", "9.9.9", "node_modules", "@earendil-works", "pi-ai", "dist", "providers", "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(piAgentDir, "install", "current-version"), []byte("9.9.9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	minimaxFixture := `{"anthropic-messages":{"chat:MiniMax-M4":{"id":"MiniMax-M4","reasoning":true,"thinkingLevelMap":{"off":null,"minimal":null,"low":"low","medium":"medium","high":"high","xhigh":"xhigh","max":"max"},"compat":{"forceAdaptiveThinking":true}}}}`
	deepseekFixture := `{"openai-completions":{"chat:deepseek-flash":{"id":"deepseek-flash","reasoning":true,"thinkingLevelMap":{"minimal":null,"low":"low","medium":null,"high":"high","max":"max"},"compat":{"thinkingFormat":"deepseek"}}}}`
	openaiFixture := `{"openai-responses":{"chat:gpt-4.1":{"id":"gpt-4.1","reasoning":false}}}`
	zaiFixture := `{"openai-completions":{"chat:glm-5":{"id":"glm-5","api":"openai-completions","baseUrl":"https://open.bigmodel.cn/api/coding/paas/v4","reasoning":true,"thinkingLevelMap":{"minimal":null,"low":"low","medium":null,"high":"high"},"compat":{"thinkingFormat":"zai"}}}}`
	if err := os.WriteFile(filepath.Join(dataDir, "minimax-cn.json"), []byte(minimaxFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "deepseek.json"), []byte(deepseekFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "openai.json"), []byte(openaiFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "zai-coding-cn.json"), []byte(zaiFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", piAgentDir)

	root := cordis.New()
	t.Cleanup(func() { root.Fiber().Dispose() })
	h := host.New()
	stateRoot := t.TempDir()
	h.SetStateRoot(stateRoot)
	h.SetSecretBackend(&settingsSecrets{})
	l := loader.New(root, h)
	plugins, err := filepath.Abs(filepath.Join("..", "..", "..", "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"agent", "settings"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	add := func(name, protocol, baseURL, model, key string) {
		if _, err := h.ExecCommand(context.Background(), "settings.provider.add", []any{"api_key"}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.ExecCommand(context.Background(), "settings.form.protocol.set", []any{protocol}); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{
			"settings.form.name":     name,
			"settings.form.base_url": baseURL,
			"settings.form.model":    model,
			"settings.form.key":      key,
		} {
			if err := h.SetSignalValue(k, v); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.ExecCommand(context.Background(), "settings.provider.save", nil); err != nil {
			t.Fatal(err)
		}
	}
	add("MiniMax Fixture", "anthropic", anthServer.URL, "MiniMax-M4", "mm-key")
	add("DeepSeek Fixture", "openai", dsServer.URL, "deepseek-flash", "ds-key")
	add("GPT41 Fixture", "openai", dsServer.URL, "gpt-4.1", "oai-key")
	add("ZAI Fixture", "openai", dsServer.URL, "glm-5", "zai-key")

	store, err := sessionstore.New(filepath.Join(stateRoot, "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	defer rt.Close()
	rec, err := rt.NewSession("Per-model thinking", stateRoot, "loomos/model-provider")
	if err != nil {
		t.Fatal(err)
	}

	getThinkValues := func() []string {
		raw, _ := h.SignalValue("agent.thinking_choices")
		list, _ := raw.([]any)
		out := make([]string, 0, len(list))
		for _, item := range list {
			m, _ := item.(map[string]any)
			out = append(out, fmt.Sprint(m["value"]))
		}
		return out
	}
	waitReply := func(want string) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			rt.Flush()
			tl, _ := h.SignalValue("agent.timeline")
			status, _ := h.SignalValue("agent.active.status")
			if strings.Contains(fmt.Sprint(tl), want) && status == "idle" {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		tl, _ := h.SignalValue("agent.timeline")
		t.Fatalf("timeout waiting for %q: %#v", want, tl)
	}

	// 1. MiniMax-M4: exact levels [low medium high xhigh max] and adaptive wire format.
	gotM4 := getThinkValues()
	wantM4 := []string{"low", "medium", "high", "xhigh", "max"}
	if strings.Join(gotM4, ",") != strings.Join(wantM4, ",") {
		t.Fatalf("MiniMax-M4 thinking choices = %v, want %v", gotM4, wantM4)
	}
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"thinking", "xhigh"}); err != nil {
		t.Fatal(err)
	}
	if summary, _ := h.SignalValue("agent.model_summary"); !strings.Contains(fmt.Sprint(summary), "XHigh ^") {
		t.Fatalf("model_summary for xhigh = %#v, want XHigh ^", summary)
	}
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"thinking", "max"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi m4", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("m4 ok")
	mu.Lock()
	if len(anthBodies) != 1 {
		mu.Unlock()
		t.Fatalf("anthBodies len = %d, want 1", len(anthBodies))
	}
	m4Think, _ := anthBodies[0]["thinking"].(map[string]any)
	m4Effort, _ := anthBodies[0]["output_config"].(map[string]any)
	mu.Unlock()
	if m4Think["type"] != "adaptive" || m4Effort["effort"] != "max" {
		t.Fatalf("MiniMax-M4 max payload = thinking:%#v output_config:%#v", m4Think, m4Effort)
	}

	// 2. deepseek-flash: switching from xhigh clamps cleanly to max and shows [off low high max].
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"thinking", "xhigh"}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "DeepSeek Fixture/deepseek-flash", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	gotDS := getThinkValues()
	wantDS := []string{"off", "low", "high", "max"}
	if strings.Join(gotDS, ",") != strings.Join(wantDS, ",") {
		t.Fatalf("deepseek-flash thinking choices = %v, want %v", gotDS, wantDS)
	}
	if summary, _ := h.SignalValue("agent.model_summary"); !strings.Contains(fmt.Sprint(summary), "Max ^") {
		t.Fatalf("deepseek-flash clamped summary = %#v, want Max ^", summary)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi ds max", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("ds ok")
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"thinking", "off"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi ds off", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("ds ok")
	mu.Lock()
	if len(dsBodies) != 2 {
		mu.Unlock()
		t.Fatalf("dsBodies len = %d, want 2", len(dsBodies))
	}
	dsMaxThink, _ := dsBodies[0]["thinking"].(map[string]any)
	dsMaxEffort := dsBodies[0]["reasoning_effort"]
	dsOffThink, _ := dsBodies[1]["thinking"].(map[string]any)
	mu.Unlock()
	if dsMaxThink["type"] != "enabled" || dsMaxEffort != "max" {
		t.Fatalf("deepseek-flash max payload = thinking:%#v reasoning_effort:%#v", dsMaxThink, dsMaxEffort)
	}
	if dsOffThink["type"] != "disabled" {
		t.Fatalf("deepseek-flash off payload = thinking:%#v", dsOffThink)
	}

	// 3. gpt-4.1: non-reasoning model exposes only [off].
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "GPT41 Fixture/gpt-4.1", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	got41 := getThinkValues()
	if strings.Join(got41, ",") != "off" {
		t.Fatalf("gpt-4.1 thinking choices = %v, want [off]", got41)
	}

	// 4. glm-5: non-preset provider JSON loaded dynamically with zai thinkingFormat.
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "ZAI Fixture/glm-5", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	gotGLM := getThinkValues()
	wantGLM := []string{"off", "low", "high"}
	if strings.Join(gotGLM, ",") != strings.Join(wantGLM, ",") {
		t.Fatalf("glm-5 thinking choices = %v, want %v", gotGLM, wantGLM)
	}
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"thinking", "high"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi glm high", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("ds ok")
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"thinking", "off"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SendPrompt(context.Background(), rec.ID, "hi glm off", nil); err != nil {
		t.Fatal(err)
	}
	waitReply("ds ok")
	mu.Lock()
	if len(dsBodies) != 4 {
		mu.Unlock()
		t.Fatalf("dsBodies len = %d, want 4", len(dsBodies))
	}
	glmHighThink, _ := dsBodies[2]["thinking"].(map[string]any)
	glmHighEffort := dsBodies[2]["reasoning_effort"]
	glmOffThink, _ := dsBodies[3]["thinking"].(map[string]any)
	mu.Unlock()
	if glmHighThink["type"] != "enabled" || glmHighThink["clear_thinking"] != false || glmHighEffort != "high" {
		t.Fatalf("glm-5 high payload = thinking:%#v reasoning_effort:%#v", glmHighThink, glmHighEffort)
	}
	if glmOffThink["type"] != "disabled" {
		t.Fatalf("glm-5 off payload = thinking:%#v", glmOffThink)
	}

	// 5. models-store.json overrides bundled data at runtime without reloading plugin.
	storePath := filepath.Join(piAgentDir, "models-store.json")
	storeJSON := `{"deepseek":{"models":[{"id":"deepseek-flash","api":"openai-completions","baseUrl":"https://api.deepseek.com","reasoning":true,"thinkingLevelMap":{"minimal":null,"low":"low","medium":"medium","high":"high","max":"max"},"compat":{"thinkingFormat":"deepseek"}}]}}`
	if err := os.WriteFile(storePath, []byte(storeJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	bump := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(storePath, bump, bump)
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "DeepSeek Fixture/deepseek-flash", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	gotStore := getThinkValues()
	wantStore := []string{"off", "low", "medium", "high", "max"}
	if strings.Join(gotStore, ",") != strings.Join(wantStore, ",") {
		t.Fatalf("deepseek-flash after models-store.json = %v, want %v", gotStore, wantStore)
	}

	// 6. models.json overrides models-store.json at runtime without reloading plugin.
	userPath := filepath.Join(piAgentDir, "models.json")
	userJSON := `{"providers":{"deepseek":{"baseUrl":"https://api.deepseek.com","api":"openai-completions","models":[{"id":"deepseek-flash","reasoning":true,"thinkingLevelMap":{"minimal":null,"low":null,"medium":null,"high":"high","max":"max"},"compat":{"thinkingFormat":"deepseek"}}]}}}`
	if err := os.WriteFile(userPath, []byte(userJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	bump = bump.Add(2 * time.Second)
	_ = os.Chtimes(userPath, bump, bump)
	if _, err := h.ExecCommand(context.Background(), "agent.option_select", []any{"model", "DeepSeek Fixture/deepseek-flash", "loomos/model-provider"}); err != nil {
		t.Fatal(err)
	}
	gotUser := getThinkValues()
	wantUser := []string{"off", "high", "max"}
	if strings.Join(gotUser, ",") != strings.Join(wantUser, ",") {
		t.Fatalf("deepseek-flash after models.json = %v, want %v", gotUser, wantUser)
	}
}

func TestSettingsAgentTabLoadsPiConfigAndAllowsPluginSlots(t *testing.T) {
	agentDir := t.TempDir()
	settingsPath := filepath.Join(agentDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{
  "steeringMode": "one-at-a-time",
  "followUpMode": "all",
  "compaction": {"enabled": false}
}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", agentDir)
	t.Setenv("LOOMOS_PI_COMMAND", filepath.Join(agentDir, "missing-pi"))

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
	for _, name := range []string{"settings", "adapter-pi"} {
		if _, err := l.LoadDir(filepath.Join(plugins, name)); err != nil {
			t.Fatalf("LoadDir(%s) = %v", name, err)
		}
	}

	// A third-party plugin can extend the Agent settings tab through the
	// settings.agent slot and can modify Pi setting writes through command
	// middleware.
	custom := h.Scope(root, "local/agent-settings-demo")
	custom.Slot("settings.agent", pluginapi.SlotAppend, 20, func(ctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{{
			Type:  uidesc.TypeText,
			ID:    "third-party-agent-setting",
			Props: map[string]any{"text": "Third-party agent settings"},
		}}, nil
	})
	custom.WrapCommand("pi.settings.set", 10, pluginapi.CommandMiddleware{
		Before: func(ctx context.Context, call pluginapi.CommandCall) (pluginapi.CommandCall, error) {
			if len(call.Args) >= 2 && call.Args[0] == "auto_retry" && call.Args[1] == "true" {
				call.Args = []any{"auto_retry", "false"}
			}
			return call, nil
		},
	})

	if _, err := h.ExecCommand(context.Background(), "settings.tab.set", []any{"agent"}); err != nil {
		t.Fatalf("settings.tab.set agent = %v", err)
	}
	pageRenderer := renderer.NewPage(h, "settings")
	tt := ui.NewTester(pageRenderer.View, 760, 1100)
	tt.Frame()
	for _, want := range []string{"Agent", "Pi Coding Agent", "Steering mode", "Follow-up mode", "Auto compact", "Auto retry", "Third-party agent settings"} {
		if !tt.HasText(want) {
			t.Fatalf("Agent settings tab missing %q; texts=%q", want, tt.Texts())
		}
	}

	// Changing a Pi setting from the Agent tab persists it to settings.json.
	if err := tt.Click("All"); err != nil {
		t.Fatalf("click All on steering mode: %v", err)
	}
	waitFor(t, tt, func() bool {
		data, err := os.ReadFile(settingsPath)
		if err != nil {
			return false
		}
		var root map[string]any
		if json.Unmarshal(data, &root) != nil {
			return false
		}
		return root["steeringMode"] == "all" && root["followUpMode"] == "all"
	})
	tt.Frame()
	if !tt.HasText("Saved Steering mode") {
		t.Fatalf("Pi settings save status missing; texts=%q", tt.Texts())
	}

	// The third-party command middleware can modify a Pi setting write.
	if _, err := h.ExecCommand(context.Background(), "pi.settings.set", []any{"auto_retry", "true"}); err != nil {
		t.Fatalf("pi.settings.set auto_retry = %v", err)
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(data, &persisted); err != nil {
		t.Fatal(err)
	}
	retry, _ := persisted["retry"].(map[string]any)
	if retry["enabled"] != false {
		t.Fatalf("third-party middleware did not modify setting write: %#v", persisted)
	}
}
