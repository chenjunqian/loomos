package pluginmgr

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"loomos/internal/pluginid"
)

type gitSource struct {
	CloneURL string
	Host     string
	Org      string
	Repo     string
	Ref      string
}

// splitSourceRef splits an optional #ref or @ref suffix from a non-ssh URL.
func splitSourceRef(input string) (source, ref string) {
	input = strings.TrimSpace(input)
	if idx := strings.Index(input, "#"); idx >= 0 {
		ref = strings.TrimSpace(input[idx+1:])
		input = strings.TrimSpace(input[:idx])
	}
	if ref == "" {
		lastSlash := strings.LastIndex(input, "/")
		if at := strings.LastIndex(input, "@"); at > lastSlash && at > 0 {
			ref = strings.TrimSpace(input[at+1:])
			input = strings.TrimSpace(input[:at])
		}
	}
	return input, ref
}

func parseGitSource(input string) (gitSource, error) {
	raw, ref := splitSourceRef(input)
	if raw == "" {
		return gitSource{}, fmt.Errorf("empty plugin source")
	}

	var cloneURL, host, path string
	switch {
	case strings.HasPrefix(raw, "git@"):
		// git@host:org/repo.git
		rest := strings.TrimPrefix(raw, "git@")
		colon := strings.Index(rest, ":")
		if colon <= 0 || colon == len(rest)-1 {
			return gitSource{}, fmt.Errorf("invalid git ssh source %q", input)
		}
		host = strings.ToLower(rest[:colon])
		path = strings.TrimPrefix(rest[colon+1:], "/")
		cloneURL = raw
	case strings.Contains(raw, "://"):
		u, err := url.Parse(raw)
		if err != nil {
			return gitSource{}, fmt.Errorf("parse git source %q: %w", input, err)
		}
		if u.Scheme == "file" {
			return gitSource{}, fmt.Errorf("file:// git sources are not supported; use a local path instead")
		}
		host = strings.ToLower(u.Hostname())
		path = strings.TrimPrefix(u.Path, "/")
		cloneURL = raw
	default:
		// Shorthand github.com/org/repo
		if !strings.Contains(raw, "/") {
			return gitSource{}, fmt.Errorf("invalid plugin source %q: expected a git URL such as https://github.com/org/repo", input)
		}
		host = strings.ToLower(strings.SplitN(raw, "/", 2)[0])
		path = strings.SplitN(raw, "/", 2)[1]
		cloneURL = "https://" + raw
	}
	if host == "" || path == "" {
		return gitSource{}, fmt.Errorf("invalid git source %q: host and repository path are required", input)
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 2 {
		return gitSource{}, fmt.Errorf("invalid git source %q: expected <host>/<org>/<repo>, nested groups are not supported", input)
	}
	org := strings.ToLower(parts[0])
	repo := strings.TrimSuffix(parts[1], ".git")
	if repo == "" {
		return gitSource{}, fmt.Errorf("invalid git source %q: repository name is empty", input)
	}
	if err := pluginid.ValidateName(org); err != nil {
		return gitSource{}, fmt.Errorf("invalid git org %q: %w", parts[0], err)
	}
	if err := pluginid.ValidateName(strings.ToLower(host)); err != nil {
		return gitSource{}, fmt.Errorf("invalid git host %q: %w", host, err)
	}
	return gitSource{
		CloneURL: cloneURL,
		Host:     host,
		Org:      org,
		Repo:     repo,
		Ref:      ref,
	}, nil
}

// InstallLocal copies a local plugin source directory into the user plugin
// store under local/<plugin-name>.
func (m *Manager) InstallLocal(srcDir string) (Record, error) {
	abs, err := filepath.Abs(srcDir)
	if err != nil {
		return Record{}, err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return Record{}, fmt.Errorf("local plugin source %s: %w", srcDir, err)
	}
	if !st.IsDir() {
		return Record{}, fmt.Errorf("local plugin source %s is not a directory", srcDir)
	}
	manifest, err := m.readManifest(abs)
	if err != nil {
		return Record{}, err
	}
	id := pluginid.Local(manifest.Name)
	if err := pluginid.ValidateInstallID(id); err != nil {
		return Record{}, err
	}
	reg, err := m.readRegistry()
	if err != nil {
		return Record{}, err
	}
	if err := m.checkAvailable(id, reg, false); err != nil {
		return Record{}, err
	}
	record := Record{
		Version: manifest.Version,
		Source:  abs,
		Local:   true,
	}
	return m.installStaged(id, abs, record, reg, false)
}

// InstallGit clones a git plugin repository and installs it under
// <host>/<org>/<manifest-name>. Supported source forms include
// https://github.com/org/repo(.git), github.com/org/repo,
// git@host:org/repo.git, with an optional #ref or @ref suffix.
func (m *Manager) InstallGit(source, ref string) (Record, error) {
	gs, err := parseGitSource(source)
	if err != nil {
		return Record{}, err
	}
	if strings.TrimSpace(ref) != "" {
		gs.Ref = strings.TrimSpace(ref)
	}
	return m.installGitSource(gs)
}

func (m *Manager) installGitSource(gs gitSource) (Record, error) {
	cloneDir, err := os.MkdirTemp("", "loomos-git-*")
	if err != nil {
		return Record{}, err
	}
	defer os.RemoveAll(cloneDir)
	if err := cloneGit(gs, cloneDir); err != nil {
		return Record{}, err
	}
	commit, err := gitOutput(cloneDir, "rev-parse", "HEAD")
	if err != nil {
		return Record{}, err
	}
	manifest, err := m.readManifest(cloneDir)
	if err != nil {
		return Record{}, err
	}
	id := pluginid.Remote(gs.Host, gs.Org, manifest.Name)
	if err := pluginid.ValidateInstallID(id); err != nil {
		return Record{}, err
	}
	reg, err := m.readRegistry()
	if err != nil {
		return Record{}, err
	}
	if err := m.checkAvailable(id, reg, false); err != nil {
		return Record{}, err
	}
	record := Record{
		Version: manifest.Version,
		Host:    gs.Host,
		Org:     gs.Org,
		Source:  gs.CloneURL,
		Ref:     gs.Ref,
		Commit:  commit,
	}
	return m.installStaged(id, cloneDir, record, reg, false)
}

func cloneGit(gs gitSource, dest string) error {
	if _, err := exec.LookPath("git"); err != nil {
		return fmt.Errorf("git is required to install git plugins: %w", err)
	}
	// Clone into a temporary sibling path then move contents, because git
	// clone requires an empty/nonexistent destination and dest exists.
	_ = os.RemoveAll(dest)
	args := []string{"clone", "--quiet", gs.CloneURL, dest}
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("git clone %s: %v: %s", gs.CloneURL, err, strings.TrimSpace(string(out)))
	}
	if gs.Ref != "" {
		if _, err := gitOutput(dest, "checkout", "--quiet", gs.Ref); err != nil {
			// The ref may be a remote-only branch or commit; fetch it once.
			if _, fetchErr := gitOutput(dest, "fetch", "--quiet", "--depth", "1", "origin", gs.Ref); fetchErr != nil {
				return fmt.Errorf("git checkout %s: %w", gs.Ref, err)
			}
			if _, err := gitOutput(dest, "checkout", "--quiet", "FETCH_HEAD"); err != nil {
				return fmt.Errorf("git checkout FETCH_HEAD for %s: %w", gs.Ref, err)
			}
		}
	}
	return nil
}

func gitOutput(dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// Update reinstalls an installed plugin from its recorded source.
func (m *Manager) Update(idString string) (Record, error) {
	id, err := pluginid.Parse(idString)
	if err != nil {
		return Record{}, err
	}
	if id.Kind == pluginid.KindCore {
		return Record{}, fmt.Errorf("plugin %s is a core plugin and cannot be updated", id.String())
	}
	reg, err := m.readRegistry()
	if err != nil {
		return Record{}, err
	}
	existing, ok := reg.Plugins[id.String()]
	if !ok {
		return Record{}, fmt.Errorf("plugin %s is not installed", id.String())
	}
	var record Record
	if existing.Local {
		abs := existing.Source
		manifest, err := m.readManifest(abs)
		if err != nil {
			return Record{}, err
		}
		newID := pluginid.Local(manifest.Name)
		if newID.String() != id.String() {
			return Record{}, fmt.Errorf("source plugin name changed to %s", newID.String())
		}
		record = existing
		record.Version = manifest.Version
		record.InstalledAt = time.Now().UTC()
		return m.installStaged(id, abs, record, reg, true)
	}
	gs, err := parseGitSource(existing.Source)
	if err != nil {
		return Record{}, err
	}
	if existing.Ref != "" {
		gs.Ref = existing.Ref
	}
	cloneDir, err := os.MkdirTemp("", "loomos-git-*")
	if err != nil {
		return Record{}, err
	}
	defer os.RemoveAll(cloneDir)
	if err := cloneGit(gs, cloneDir); err != nil {
		return Record{}, err
	}
	commit, err := gitOutput(cloneDir, "rev-parse", "HEAD")
	if err != nil {
		return Record{}, err
	}
	manifest, err := m.readManifest(cloneDir)
	if err != nil {
		return Record{}, err
	}
	newID := pluginid.Remote(gs.Host, gs.Org, manifest.Name)
	if newID.String() != id.String() {
		return Record{}, fmt.Errorf("source plugin id changed to %s", newID.String())
	}
	record = existing
	record.Version = manifest.Version
	record.Commit = commit
	record.InstalledAt = time.Now().UTC()
	return m.installStaged(id, cloneDir, record, reg, true)
}
