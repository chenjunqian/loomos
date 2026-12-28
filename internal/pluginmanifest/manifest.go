// Package pluginmanifest parses loomos plugin.json manifests.
package pluginmanifest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Manifest is the plugin.json format.
type Manifest struct {
	Name         string         `json:"name"`
	Version      string         `json:"version,omitempty"`
	Description  string         `json:"description,omitempty"`
	DisplayName  string         `json:"displayName,omitempty"`
	Capabilities []string       `json:"capabilities,omitempty"`
	Contributes  map[string]any `json:"contributes,omitempty"`
	Entry        string         `json:"entry,omitempty"`
}

// Parse parses manifest bytes and applies defaults.
func Parse(data []byte) (Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return Manifest{}, fmt.Errorf("parse plugin.json: %w", err)
	}
	m.Name = strings.TrimSpace(m.Name)
	m.Entry = strings.TrimSpace(m.Entry)
	if m.Entry == "" {
		m.Entry = "main.go"
	}
	if m.Name == "" {
		return Manifest{}, fmt.Errorf("parse plugin.json: name must not be empty")
	}
	return m, nil
}

// ReadDir reads plugin.json from dir.
func ReadDir(dir string) (Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return Manifest{}, fmt.Errorf("read plugin.json: %w", err)
	}
	m, err := Parse(data)
	if err != nil {
		return Manifest{}, err
	}
	return m, nil
}
