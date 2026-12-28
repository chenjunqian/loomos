package sessionstore_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"loomos/internal/pluginapi"
	"loomos/internal/sessionstore"
)

func TestIndexEventsBlobsDeleteAndSearch(t *testing.T) {
	dir := t.TempDir()
	store, err := sessionstore.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	records := []pluginapi.SessionRecord{{
		ID:           "ls_test1",
		Title:        "Refactor auth",
		Workspace:    "Default workspace",
		CWD:          "/repo",
		AdapterID:    "mock",
		Status:       "idle",
		CreatedAt:    now,
		UpdatedAt:    now,
		BackendRef:   map[string]any{"session_path": "/tmp/pi.jsonl"},
		Meta:         map[string]any{"plugin.tag": "x"},
		MetricsTotal: pluginapi.SessionMetrics{InputTokens: 5, OutputTokens: 2, CachedTokens: 1, Turns: 1},
	}}
	if err := store.SaveIndex(context.Background(), records); err != nil {
		t.Fatal(err)
	}
	// No temp files left behind.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if e.IsDir() {
			t.Fatalf("unexpected directory %s", e.Name())
		}
	}
	loaded, err := store.LoadIndex(context.Background())
	if err != nil || len(loaded) != 1 {
		t.Fatalf("LoadIndex = %#v, %v", loaded, err)
	}
	if loaded[0].BackendRef["session_path"] != "/tmp/pi.jsonl" || loaded[0].Meta["plugin.tag"] != "x" {
		t.Fatalf("record roundtrip = %#v", loaded[0])
	}
	events := []pluginapi.AgentEvent{
		{Type: "text_delta", SessionID: "ls_test1", TurnID: "t1", BlockID: "b1", Payload: map[string]any{"delta": "hel"}},
		{Type: "text_delta", SessionID: "ls_test1", TurnID: "t1", BlockID: "b1", Payload: map[string]any{"delta": "lo"}},
		{Type: "turn_done", SessionID: "ls_test1", TurnID: "t1"},
	}
	if err := store.AppendEvents(context.Background(), "ls_test1", events); err != nil {
		t.Fatal(err)
	}
	if err := store.AppendEvents(context.Background(), "ls_test1", events[:1]); err != nil {
		t.Fatal(err)
	}
	all, err := store.LoadEvents(context.Background(), "ls_test1", 0, 0)
	if err != nil || len(all) != 4 {
		t.Fatalf("LoadEvents all = %d, %v", len(all), err)
	}
	page, err := store.LoadEvents(context.Background(), "ls_test1", 1, 2)
	if err != nil || len(page) != 2 || page[0].Type != "text_delta" || page[1].Type != "turn_done" {
		t.Fatalf("LoadEvents page = %#v, %v", page, err)
	}
	blob := []byte("0123456789abcdef")
	if err := store.PutBlob(context.Background(), "ls_test1", "call-1.log", blob); err != nil {
		t.Fatal(err)
	}
	part, err := store.ReadBlob(context.Background(), "ls_test1", "call-1.log", 4, 6)
	if err != nil || string(part) != "456789" {
		t.Fatalf("ReadBlob = %q, %v", part, err)
	}
	hits, err := store.Search(context.Background(), "auth", 10)
	if err != nil || len(hits) != 1 || hits[0].SessionID != "ls_test1" {
		t.Fatalf("Search = %#v, %v", hits, err)
	}
	if err := store.DeleteSession(context.Background(), "ls_test1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ls_test1")); !os.IsNotExist(err) {
		t.Fatalf("session dir still exists: %v", err)
	}
	loaded, _ = store.LoadIndex(context.Background())
	if len(loaded) != 0 {
		t.Fatalf("index still contains deleted session: %#v", loaded)
	}
}

type recordingProvider struct {
	appended int
	saved    int
}

func (p *recordingProvider) SaveIndex(ctx context.Context, records []pluginapi.SessionRecord) error {
	p.saved++
	return nil
}
func (p *recordingProvider) AppendEvents(ctx context.Context, sessionID string, events []pluginapi.AgentEvent) error {
	p.appended += len(events)
	return nil
}
func (p *recordingProvider) LoadEvents(ctx context.Context, sessionID string, offset int, limit int) ([]pluginapi.AgentEvent, error) {
	return []pluginapi.AgentEvent{{Type: "provider"}}, nil
}
func (p *recordingProvider) PutBlob(ctx context.Context, sessionID string, blobID string, data []byte) error {
	return nil
}
func (p *recordingProvider) ReadBlob(ctx context.Context, sessionID string, blobID string, offset int64, limit int64) ([]byte, error) {
	return []byte("provider-blob"), nil
}
func (p *recordingProvider) DeleteSession(ctx context.Context, sessionID string) error { return nil }

func TestStoreProviderReplacementAndFallback(t *testing.T) {
	store, err := sessionstore.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	provider := &recordingProvider{}
	store.SetStoreProvider(provider)
	if err := store.AppendEvents(context.Background(), "s1", []pluginapi.AgentEvent{{Type: "a"}, {Type: "b"}}); err != nil {
		t.Fatal(err)
	}
	if provider.appended != 2 {
		t.Fatalf("provider appended = %d, want 2", provider.appended)
	}
	events, _ := store.LoadEvents(context.Background(), "s1", 0, 0)
	if len(events) != 1 || events[0].Type != "provider" {
		t.Fatalf("provider events = %#v", events)
	}
	blob, _ := store.ReadBlob(context.Background(), "s1", "b", 0, 0)
	if string(blob) != "provider-blob" {
		t.Fatalf("provider blob = %q", blob)
	}
	store.SetStoreProvider(nil)
	// After unload/fallback the default local backend works again.
	if err := store.AppendEvents(context.Background(), "s1", []pluginapi.AgentEvent{{Type: "local"}}); err != nil {
		t.Fatal(err)
	}
	events, _ = store.LoadEvents(context.Background(), "s1", 0, 0)
	if len(events) != 1 || events[0].Type != "local" {
		t.Fatalf("fallback events = %#v", events)
	}
}
