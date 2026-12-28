package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"loomos/internal/pluginapi"
)

const (
	maxKVValueBytes = 256 * 1024
	maxKVTotalBytes = 4 * 1024 * 1024
)

type scopedKV struct {
	mu   sync.Mutex
	path string
}

var _ pluginapi.KVStore = (*scopedKV)(nil)

func (h *Host) newScopedKV(pluginID string) pluginapi.KVStore {
	root := h.StateRoot()
	if strings.TrimSpace(root) == "" {
		if env := strings.TrimSpace(os.Getenv("LOOMOS_HOME")); env != "" {
			root = env
		} else if home, err := os.UserHomeDir(); err == nil {
			root = filepath.Join(home, ".loomos")
		} else {
			root = filepath.Join(os.TempDir(), "loomos")
		}
	}
	parts := []string{root, "state"}
	for _, seg := range strings.Split(pluginID, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == ".." || strings.ContainsAny(seg, "\\\x00") {
			seg = "_"
		}
		parts = append(parts, seg)
	}
	parts = append(parts, "kv.json")
	return &scopedKV{path: filepath.Join(parts...)}
}

func (k *scopedKV) loadLocked() (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(k.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]json.RawMessage{}, nil
		}
		return nil, fmt.Errorf("read kv store: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse kv store: %w", err)
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	return m, nil
}

func (k *scopedKV) saveLocked(m map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if len(data) > maxKVTotalBytes {
		return fmt.Errorf("kv store exceeds %d bytes", maxKVTotalBytes)
	}
	if err := os.MkdirAll(filepath.Dir(k.path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(k.path), "kv-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, k.path)
}

func (k *scopedKV) Get(key string) (any, bool) {
	if key == "" {
		return nil, false
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	m, err := k.loadLocked()
	if err != nil {
		return nil, false
	}
	raw, ok := m[key]
	if !ok {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, false
	}
	return v, true
}

func (k *scopedKV) Set(key string, value any) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("kv key must not be empty")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode kv value: %w", err)
	}
	if len(raw) > maxKVValueBytes {
		return fmt.Errorf("kv value exceeds %d bytes", maxKVValueBytes)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	m, err := k.loadLocked()
	if err != nil {
		return err
	}
	m[key] = raw
	return k.saveLocked(m)
}

func (k *scopedKV) Delete(key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	m, err := k.loadLocked()
	if err != nil {
		return err
	}
	if _, ok := m[key]; !ok {
		return nil
	}
	delete(m, key)
	return k.saveLocked(m)
}

func (k *scopedKV) List() map[string]any {
	k.mu.Lock()
	defer k.mu.Unlock()
	m, err := k.loadLocked()
	if err != nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(m))
	for key, raw := range m {
		var v any
		if err := json.Unmarshal(raw, &v); err == nil {
			out[key] = v
		}
	}
	return out
}
