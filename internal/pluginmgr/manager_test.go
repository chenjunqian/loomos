package pluginmgr

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeTestPlugin(t *testing.T, dir, name, version, body string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"` + name + `","version":"` + version + `","entry":"main.go"}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestInstallLocalListUpdateUninstall(t *testing.T) {
	root := t.TempDir()
	mgr := New(root)
	src := filepath.Join(t.TempDir(), "weather")
	writeTestPlugin(t, src, "weather", "0.1.0", "package main\n")
	if err := os.MkdirAll(filepath.Join(src, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".git", "HEAD"), []byte("ignored"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec, err := mgr.InstallLocal(src)
	if err != nil {
		t.Fatalf("InstallLocal() = %v", err)
	}
	if rec.ID != "local/weather" {
		t.Fatalf("record ID = %q, want local/weather", rec.ID)
	}
	target := filepath.Join(mgr.PluginsDir, "local", "weather")
	if _, err := os.Stat(filepath.Join(target, "plugin.json")); err != nil {
		t.Fatalf("installed plugin.json missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".git")); !os.IsNotExist(err) {
		t.Fatalf(".git should not be copied, stat err = %v", err)
	}
	if _, err := mgr.InstallLocal(src); err == nil {
		t.Fatal("second InstallLocal() = nil, want duplicate error")
	}
	records, err := mgr.List()
	if err != nil || len(records) != 1 || records[0].ID != "local/weather" {
		t.Fatalf("List() = %#v, %v", records, err)
	}

	writeTestPlugin(t, src, "weather", "0.2.0", "package main\n// updated\n")
	updated, err := mgr.Update("local/weather")
	if err != nil {
		t.Fatalf("Update() = %v", err)
	}
	if updated.Version != "0.2.0" {
		t.Fatalf("updated version = %q, want 0.2.0", updated.Version)
	}
	body, err := os.ReadFile(filepath.Join(target, "main.go"))
	if err != nil || !strings.Contains(string(body), "updated") {
		t.Fatalf("updated main.go = %q, %v", body, err)
	}

	if err := mgr.Uninstall("local/weather"); err != nil {
		t.Fatalf("Uninstall() = %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("plugin directory still exists after uninstall: %v", err)
	}
	records, err = mgr.List()
	if err != nil || len(records) != 0 {
		t.Fatalf("List() after uninstall = %#v, %v", records, err)
	}
}

func TestParseGitSource(t *testing.T) {
	cases := []struct {
		in       string
		cloneURL string
		host     string
		org      string
		repo     string
		ref      string
	}{
		{
			in:       "https://github.com/acme/loomos-plugin-weather.git",
			cloneURL: "https://github.com/acme/loomos-plugin-weather.git",
			host:     "github.com", org: "acme", repo: "loomos-plugin-weather",
		},
		{
			in:       "github.com/acme/loomos-plugin-weather#v1.2.3",
			cloneURL: "https://github.com/acme/loomos-plugin-weather",
			host:     "github.com", org: "acme", repo: "loomos-plugin-weather", ref: "v1.2.3",
		},
		{
			in:       "https://github.com/acme/weather@main",
			cloneURL: "https://github.com/acme/weather",
			host:     "github.com", org: "acme", repo: "weather", ref: "main",
		},
		{
			in:       "git@github.com:acme/weather.git",
			cloneURL: "git@github.com:acme/weather.git",
			host:     "github.com", org: "acme", repo: "weather",
		},
	}
	for _, tc := range cases {
		gs, err := parseGitSource(tc.in)
		if err != nil {
			t.Fatalf("parseGitSource(%q) = %v", tc.in, err)
		}
		if gs.CloneURL != tc.cloneURL || gs.Host != tc.host || gs.Org != tc.org || gs.Repo != tc.repo || gs.Ref != tc.ref {
			t.Fatalf("parseGitSource(%q) = %+v, want %+v", tc.in, gs, tc)
		}
	}
	if _, err := parseGitSource("https://gitlab.com/group/sub/repo.git"); err == nil {
		t.Fatal("nested group source should be rejected")
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func makeGitPluginRepo(t *testing.T, name string) (dir, v1Main string) {
	t.Helper()
	dir = t.TempDir()
	writeTestPlugin(t, dir, name, "0.1.0", "package main\n// v1\n")
	runGit(t, dir, "init", "--quiet")
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "--quiet", "-m", "v1")
	runGit(t, dir, "tag", "v1")
	// Add a later commit so checking out the tag proves ref handling.
	writeTestPlugin(t, dir, name, "0.2.0", "package main\n// v2\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "--quiet", "-m", "v2")
	return dir, v1Main
}

func TestInstallGitFromLocalRepoWithRef(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repoDir, _ := makeGitPluginRepo(t, "notes")
	mgr := New(t.TempDir())
	gs, err := parseGitSource("https://github.com/acme/notes.git#v1")
	if err != nil {
		t.Fatal(err)
	}
	gs.CloneURL = repoDir // simulate network clone with a local repo
	gs.Host = "github.com"
	gs.Org = "acme"
	rec, err := mgr.installGitSource(gs)
	if err != nil {
		t.Fatalf("installGitSource() = %v", err)
	}
	if rec.ID != "github.com/acme/notes" {
		t.Fatalf("record ID = %q, want github.com/acme/notes", rec.ID)
	}
	if rec.Commit == "" || rec.Ref != "v1" {
		t.Fatalf("record commit/ref = %q/%q", rec.Commit, rec.Ref)
	}
	target := filepath.Join(mgr.PluginsDir, "github.com", "acme", "notes")
	body, err := os.ReadFile(filepath.Join(target, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "v1") || strings.Contains(string(body), "v2") {
		t.Fatalf("expected v1 checkout, got %q", body)
	}
	if _, err := os.Stat(filepath.Join(target, ".git")); !os.IsNotExist(err) {
		t.Fatalf(".git should not be copied: %v", err)
	}
	records, err := mgr.List()
	if err != nil || len(records) != 1 || records[0].ID != rec.ID {
		t.Fatalf("List() = %#v, %v", records, err)
	}
	if err := mgr.Uninstall(rec.ID); err != nil {
		t.Fatalf("Uninstall() = %v", err)
	}
	if _, err := os.Stat(filepath.Join(mgr.PluginsDir, "github.com")); !os.IsNotExist(err) {
		t.Fatalf("empty host directory should be pruned: %v", err)
	}
}
