package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHostSecretBackendFileFallbackIsRestrictedAndOptIn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "secrets.json")
	b := &hostSecretBackend{path: path, allowFile: false}
	if err := b.ensureFileFallback(); err == nil {
		t.Fatal("file fallback allowed without opt-in")
	}
	b.allowFile = true
	if err := b.fileSet("loomos/settings:p1", []byte("secret-value")); err != nil {
		t.Fatalf("fileSet: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat secret file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("secret file mode = %v, want 0600", info.Mode().Perm())
	}
	data, found, err := b.fileGet("loomos/settings:p1")
	if err != nil || !found || string(data) != "secret-value" {
		t.Fatalf("fileGet = %q, %v, %v", data, found, err)
	}
	if err := b.fileDelete("loomos/settings:p1"); err != nil {
		t.Fatalf("fileDelete: %v", err)
	}
	if _, found, err := b.fileGet("loomos/settings:p1"); err != nil || found {
		t.Fatalf("secret still present: found=%v err=%v", found, err)
	}

	// Refuse symlinked secret files.
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte(`{"k":"v"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(dir, "symlink.json")
	if err := os.Symlink(target, symlinkPath); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	s := &hostSecretBackend{path: symlinkPath, allowFile: true}
	if _, _, err := s.fileGet("k"); err == nil {
		t.Fatal("symlinked secret file accepted")
	}

	// Corrupt files fail explicitly.
	corrupt := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(corrupt, []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &hostSecretBackend{path: corrupt, allowFile: true}
	if _, _, err := c.fileGet("k"); err == nil {
		t.Fatal("corrupt secret file accepted")
	}
}
