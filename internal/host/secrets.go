package host

import (
	"fmt"
	"strings"

	"loomos/internal/pluginapi"
)

const maxSecretValueBytes = 2560

// SecretBackend is the host-owned credential storage backend. Keys passed to
// the backend are already namespaced by plugin ID.
type SecretBackend interface {
	Get(key string) ([]byte, bool, error)
	Set(key string, value []byte) error
	Delete(key string) error
}

// SetSecretBackend installs the credential backend used by HostAPI.Secrets.
func (h *Host) SetSecretBackend(backend SecretBackend) {
	h.mu.Lock()
	h.secretBackend = backend
	h.mu.Unlock()
}

type scopedSecrets struct {
	host   *Host
	plugin string
}

var _ pluginapi.SecretStore = (*scopedSecrets)(nil)

func (s *scopedSecrets) fullKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", fmt.Errorf("secret key must not be empty")
	}
	if len(key) > 128 {
		return "", fmt.Errorf("secret key is too long")
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' || c == ':'
		if !ok {
			return "", fmt.Errorf("secret key %q contains invalid characters", key)
		}
	}
	full := s.plugin + ":" + key
	if len(full) > 250 {
		return "", fmt.Errorf("secret key is too long")
	}
	return full, nil
}

func (s *scopedSecrets) backend() (SecretBackend, error) {
	s.host.mu.RLock()
	backend := s.host.secretBackend
	s.host.mu.RUnlock()
	if backend == nil {
		return nil, fmt.Errorf("secret storage is not available")
	}
	return backend, nil
}

func (s *scopedSecrets) Get(key string) (string, bool, error) {
	full, err := s.fullKey(key)
	if err != nil {
		return "", false, err
	}
	backend, err := s.backend()
	if err != nil {
		return "", false, err
	}
	data, found, err := backend.Get(full)
	if err != nil {
		return "", false, err
	}
	if !found {
		return "", false, nil
	}
	return string(data), true, nil
}

func (s *scopedSecrets) Set(key string, value string) error {
	full, err := s.fullKey(key)
	if err != nil {
		return err
	}
	if value == "" {
		return fmt.Errorf("secret value must not be empty")
	}
	if len(value) > maxSecretValueBytes {
		return fmt.Errorf("secret value exceeds %d bytes", maxSecretValueBytes)
	}
	backend, err := s.backend()
	if err != nil {
		return err
	}
	return backend.Set(full, []byte(value))
}

func (s *scopedSecrets) Delete(key string) error {
	full, err := s.fullKey(key)
	if err != nil {
		return err
	}
	backend, err := s.backend()
	if err != nil {
		return err
	}
	return backend.Delete(full)
}
