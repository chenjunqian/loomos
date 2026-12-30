package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	gom "github.com/egoist/mygo"

	"loomos/internal/logging"
)

// hostSecretBackend stores plugin credentials in the OS credential store when
// available and falls back to a user-only (0600) JSON file otherwise. Secrets
// are never stored in plugin KV files, signals, logs or rendered text.
type hostSecretBackend struct {
	mu     sync.Mutex
	path   string
	os     gom.SecretsModule
	logger *logging.Logger

	allowFile bool
	warned    bool
}

func newHostSecretBackend(home string, logger *logging.Logger) *hostSecretBackend {
	return &hostSecretBackend{
		path:      filepath.Join(home, "state", "secrets.json"),
		os:        gom.Secrets.Service("loomos"),
		logger:    logger,
		allowFile: strings.TrimSpace(os.Getenv("LOOMOS_ALLOW_FILE_SECRETS")) == "1",
	}
}

func (b *hostSecretBackend) ensureFileFallback() error {
	if !b.allowFile {
		return fmt.Errorf("OS credential store is unavailable; set LOOMOS_ALLOW_FILE_SECRETS=1 to allow a user-only file fallback")
	}
	return nil
}

func (b *hostSecretBackend) warnFallback(err error) {
	if b.warned {
		return
	}
	b.warned = true
	if b.logger != nil {
		b.logger.Warn("host", "secret keychain unavailable; using restricted local secret file", map[string]any{
			"error": fmt.Sprint(err),
		})
	}
}

func safeSecretGet(s gom.SecretsModule, key string) (data []byte, found bool, unsupported bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("secret store unavailable: %v", r)
		}
	}()
	v, getErr := s.Get(key)
	if getErr == nil {
		return v, true, false, nil
	}
	if errors.Is(getErr, gom.ErrSecretNotFound) {
		return nil, false, false, nil
	}
	if errors.Is(getErr, errors.ErrUnsupported) {
		return nil, false, true, nil
	}
	return nil, false, false, getErr
}

func safeSecretSet(s gom.SecretsModule, key string, value []byte) (unsupported bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("secret store unavailable: %v", r)
		}
	}()
	setErr := s.Set(key, value)
	if setErr == nil {
		return false, nil
	}
	if errors.Is(setErr, errors.ErrUnsupported) {
		return true, nil
	}
	return false, setErr
}

func safeSecretDelete(s gom.SecretsModule, key string) (unsupported bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("secret store unavailable: %v", r)
		}
	}()
	delErr := s.Delete(key)
	if delErr == nil || errors.Is(delErr, gom.ErrSecretNotFound) {
		return false, nil
	}
	if errors.Is(delErr, errors.ErrUnsupported) {
		return true, nil
	}
	return false, delErr
}

func (b *hostSecretBackend) Get(key string) ([]byte, bool, error) {
	data, found, unsupported, err := safeSecretGet(b.os, key)
	if err == nil {
		if found {
			return data, true, nil
		}
		if b.allowFile {
			return b.fileGet(key)
		}
		return nil, false, nil
	}
	if !unsupported {
		return nil, false, err
	}
	if err := b.ensureFileFallback(); err != nil {
		return nil, false, err
	}
	b.warnFallback(fmt.Errorf("OS credential store unavailable"))
	return b.fileGet(key)
}

func (b *hostSecretBackend) Set(key string, value []byte) error {
	unsupported, err := safeSecretSet(b.os, key, value)
	if err == nil && !unsupported {
		if b.allowFile {
			// Remove any stale fallback copy after the keychain write succeeds.
			_ = b.fileDelete(key)
		}
		return nil
	}
	if err != nil && !unsupported {
		return err
	}
	if err := b.ensureFileFallback(); err != nil {
		return err
	}
	b.warnFallback(fmt.Errorf("OS credential store unavailable"))
	return b.fileSet(key, value)
}

func (b *hostSecretBackend) Delete(key string) error {
	unsupported, err := safeSecretDelete(b.os, key)
	if err != nil && !unsupported {
		return err
	}
	if !unsupported {
		if b.allowFile {
			return b.fileDelete(key)
		}
		return nil
	}
	if err := b.ensureFileFallback(); err != nil {
		return err
	}
	b.warnFallback(fmt.Errorf("OS credential store unavailable"))
	return b.fileDelete(key)
}

func (b *hostSecretBackend) loadFileLocked() (map[string]string, error) {
	if info, err := os.Lstat(b.path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("secret file must not be a symlink")
	}
	data, err := os.ReadFile(b.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("read secret file: %w", err)
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse secret file: %w", err)
	}
	if m == nil {
		m = map[string]string{}
	}
	return m, nil
}

func (b *hostSecretBackend) saveFileLocked(m map[string]string) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(b.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create secret dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".secrets-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp secret file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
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
	if err := os.Rename(tmpName, b.path); err != nil {
		return err
	}
	_ = os.Chmod(b.path, 0o600)
	return nil
}

func (b *hostSecretBackend) fileGet(key string) ([]byte, bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.loadFileLocked()
	if err != nil {
		return nil, false, err
	}
	v, ok := m[key]
	if !ok {
		return nil, false, nil
	}
	return []byte(v), true, nil
}

func (b *hostSecretBackend) fileSet(key string, value []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.loadFileLocked()
	if err != nil {
		return err
	}
	m[key] = string(value)
	return b.saveFileLocked(m)
}

func (b *hostSecretBackend) fileDelete(key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	m, err := b.loadFileLocked()
	if err != nil {
		return err
	}
	if _, ok := m[key]; !ok {
		return nil
	}
	delete(m, key)
	return b.saveFileLocked(m)
}
