package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"loomos/internal/pluginapi"
	"loomos/internal/uidesc"
)

const (
	// The explorer opens at the same share of the whole app window width as
	// the session history sidebar. The renderer converts that window share
	// against the split's room beside the sidebar on every frame.
	explorerDefaultWindowShare = 20
	explorerIndentStep         = 14
	explorerMaxFileSize        = 256 * 1024

	explorerBg              = "#171717"
	explorerTabBarBg        = "#1b1b1b"
	explorerHoverBg         = "#242424"
	explorerSelectedBg      = "#303030"
	explorerBorder          = "#2f2f2f"
	explorerText            = "#d4d4d4"
	explorerTextMuted       = "#8a8a8a"
	explorerTabText         = "#b8b8b8"
	explorerTabTextActive   = "#f0f0f0"
	explorerFileIconColor   = "#9aa0a6"
	explorerDanger          = "#c74e39"
	explorerCriticalTimeout = 4 * time.Second

	// The explorer polls the repository state while the panel is open because
	// the host has no file watcher API. Cheap git metadata checks run on every
	// tick; a full git status refresh runs periodically to catch working-tree
	// changes.
	explorerGitPollInterval    = time.Second
	explorerGitFullStatusTicks = 3
)

// Git decoration colors follow VS Code's default dark theme palette.
const (
	gitColorUntracked = "#8c8c8c"
	gitColorAdded     = "#81b88b"
	gitColorModified  = "#e2c08d"
	gitColorDeleted   = "#c74e39"
	gitColorConflict  = "#e4676b"
)

type explorerPlugin struct {
	api pluginapi.HostAPI

	open         pluginapi.Signal
	width        pluginapi.Signal
	rows         pluginapi.Signal
	tabs         pluginapi.Signal
	activeTab    pluginapi.Signal
	rootName     pluginapi.Signal
	rootPath     pluginapi.Signal
	hasWorkspace pluginapi.Signal
	message      pluginapi.Signal
	filePath     pluginapi.Signal
	fileContent  pluginapi.Signal
	fileMeta     pluginapi.Signal
	fileIcon     pluginapi.Signal
	fileColor    pluginapi.Signal
	fileBase     pluginapi.Signal
	fileDiff     pluginapi.Signal

	workspace       string
	expanded        map[string]bool
	statusByPath    map[string]string
	statusByDir     map[string]string
	gitEnabled      bool
	widthUserResize bool
	gitGen          int
	gitProc         pluginapi.ManagedProcess
	gitHead         string
	gitState        string
	pollTicks       int
	polling         bool
	baseGen         int
	baseProc        pluginapi.ManagedProcess
	openFiles       []string
	activeFile      string
	fileStamp       string
}

// Init registers the explorer panel slot, signals and commands.
func Init(api pluginapi.HostAPI) error {
	p := &explorerPlugin{
		api:          api,
		expanded:     map[string]bool{},
		statusByPath: map[string]string{},
		statusByDir:  map[string]string{},
	}

	var err error
	if p.open, _, err = api.Signal("explorer.open", false); err != nil {
		return err
	}
	if p.width, _, err = api.Signal("explorer.width", explorerDefaultWindowShare); err != nil {
		return err
	}
	if p.rows, _, err = api.Signal("explorer.rows", []any{}); err != nil {
		return err
	}
	if p.tabs, _, err = api.Signal("explorer.tabs", initialTabs()); err != nil {
		return err
	}
	if p.activeTab, _, err = api.Signal("explorer.active_tab", ""); err != nil {
		return err
	}
	if p.rootName, _, err = api.Signal("explorer.root_name", "Workspace"); err != nil {
		return err
	}
	if p.rootPath, _, err = api.Signal("explorer.root_path", ""); err != nil {
		return err
	}
	if p.hasWorkspace, _, err = api.Signal("explorer.has_workspace", false); err != nil {
		return err
	}
	if p.message, _, err = api.Signal("explorer.message", ""); err != nil {
		return err
	}
	if p.filePath, _, err = api.Signal("explorer.file_path", ""); err != nil {
		return err
	}
	if p.fileContent, _, err = api.Signal("explorer.file_content", ""); err != nil {
		return err
	}
	if p.fileMeta, _, err = api.Signal("explorer.file_meta", ""); err != nil {
		return err
	}
	if p.fileIcon, _, err = api.Signal("explorer.file_icon", "file"); err != nil {
		return err
	}
	if p.fileColor, _, err = api.Signal("explorer.file_color", explorerFileIconColor); err != nil {
		return err
	}
	if p.fileBase, _, err = api.Signal("explorer.file_base", ""); err != nil {
		return err
	}
	if p.fileDiff, _, err = api.Signal("explorer.file_diff", false); err != nil {
		return err
	}

	api.Command("explorer.toggle", func(ctx context.Context, args []any) (any, error) {
		open, _ := p.open.Get().(bool)
		if open {
			p.open.Set(false)
			return nil, nil
		}
		if !p.widthUserResize {
			share := p.querySidebarShare(ctx)
			if share <= 0 || share >= 100 {
				share = explorerDefaultWindowShare
			}
			p.width.Set(share)
		}
		p.open.Set(true)
		p.refreshFromHost(ctx)
		p.startGitPoll()
		return nil, nil
	})

	api.Command("explorer.width_changed", func(ctx context.Context, args []any) (any, error) {
		p.widthUserResize = true
		return nil, nil
	})

	api.Command("explorer.reload", func(ctx context.Context, args []any) (any, error) {
		p.refreshFromHost(ctx)
		p.startGitPoll()
		return nil, nil
	})

	// explorer.poll is an internal tick driven by the git poll loop. It runs
	// through the host command guard so all plugin state stays serialized.
	api.Command("explorer.poll", func(ctx context.Context, args []any) (any, error) {
		open, _ := p.open.Get().(bool)
		if !open {
			p.polling = false
			return true, nil
		}
		p.pollWorkspace()
		return false, nil
	})

	api.Command("explorer.show_tree", func(ctx context.Context, args []any) (any, error) {
		p.showTree()
		return nil, nil
	})

	api.Command("explorer.select_tab", func(ctx context.Context, args []any) (any, error) {
		path := stringArg(args, 0)
		if path == "" {
			p.showTree()
			return nil, nil
		}
		p.activateFile(path)
		return nil, nil
	})

	api.Command("explorer.close_tab", func(ctx context.Context, args []any) (any, error) {
		p.closeFileTab(stringArg(args, 0))
		return nil, nil
	})

	api.Command("explorer.row_click", func(ctx context.Context, args []any) (any, error) {
		path := stringArg(args, 0)
		if path == "" {
			return nil, nil
		}
		isDir, _ := boolArg(args, 1)
		if !isDir {
			if info, statErr := os.Stat(path); statErr == nil {
				isDir = info.IsDir()
			}
		}
		if isDir {
			p.toggleDir(path)
		} else {
			p.openFile(path)
		}
		return nil, nil
	})

	api.Slot("agent.right.panel", pluginapi.SlotAppend, 10, func(sctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{explorerPanel()}, nil
	})

	api.On("workspace.changed", func(payload any) {
		p.handleWorkspaceChanged(payload)
	})

	api.On("workspace.renamed", func(payload any) {
		m, _ := payload.(map[string]any)
		if m == nil {
			return
		}
		path, _ := m["path"].(string)
		name, _ := m["name"].(string)
		if path == "" || name == "" {
			return
		}
		if filepath.Clean(path) == p.workspace {
			p.rootName.Set(name)
		}
	})

	return nil
}

func stringArg(args []any, index int) string {
	if index < 0 || index >= len(args) {
		return ""
	}
	s, _ := args[index].(string)
	return s
}

func boolArg(args []any, index int) (bool, bool) {
	if index < 0 || index >= len(args) {
		return false, false
	}
	v, ok := args[index].(bool)
	return v, ok
}

func initialTabs() []any {
	return []any{map[string]any{
		"path":        "",
		"title":       "Explorer",
		"is_explorer": true,
		"label":       "Explorer tab",
		"close_label": "",
		"color":       explorerTabTextActive,
		"bg":          explorerSelectedBg,
		"icon":        "folder",
		"icon_color":  explorerTextMuted,
	}}
}

func (p *explorerPlugin) queryWorkspace(ctx context.Context) (string, string) {
	raw, err := p.api.ExecCommand(ctx, "shell.workspace.active", nil)
	if err == nil {
		switch v := raw.(type) {
		case map[string]any:
			path, _ := v["path"].(string)
			name, _ := v["name"].(string)
			path = strings.TrimSpace(path)
			if path != "" {
				path = filepath.Clean(path)
				if name == "" {
					name = filepath.Base(path)
				}
			} else {
				path = ""
				name = ""
			}
			return path, name
		case string:
			path := strings.TrimSpace(v)
			if path != "" {
				path = filepath.Clean(path)
				return path, filepath.Base(path)
			}
			return "", ""
		}
	}
	return p.workspace, ""
}

func (p *explorerPlugin) querySidebarShare(ctx context.Context) float64 {
	raw, err := p.api.ExecCommand(ctx, "shell.sidebar.share", nil)
	if err != nil {
		return 0
	}
	return numericWidth(raw)
}

func numericWidth(v any) float64 {
	switch n := v.(type) {
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case float32:
		return float64(n)
	case float64:
		return n
	}
	return 0
}

func (p *explorerPlugin) refreshFromHost(ctx context.Context) {
	path, name := p.queryWorkspace(ctx)
	if path != p.workspace {
		p.resetForWorkspace(path, name)
	} else if path == "" {
		p.rootName.Set("Workspace")
		p.hasWorkspace.Set(false)
		p.message.Set("No workspace selected")
		p.rows.Set([]any{})
		p.updateTabs()
		return
	} else if name != "" {
		display, _ := p.rootName.Get().(string)
		if display != name {
			p.rootName.Set(name)
		}
	}
	p.reloadTree()
	if p.activeFile != "" {
		p.loadActiveFile()
	}
	p.updateTabs()
}

func (p *explorerPlugin) resetForWorkspace(path, name string) {
	p.workspace = path
	p.expanded = map[string]bool{}
	p.statusByPath = map[string]string{}
	p.statusByDir = map[string]string{}
	p.gitEnabled = false
	p.gitHead = ""
	p.gitState = ""
	p.pollTicks = 0
	p.gitGen++
	if p.gitProc != nil {
		_ = p.gitProc.Close()
		p.gitProc = nil
	}
	p.cancelFileBase()
	p.openFiles = nil
	p.activeFile = ""
	p.fileStamp = ""
	p.activeTab.Set("")
	p.clearFileSignals()
	p.rows.Set([]any{})
	p.rootPath.Set(path)
	if path == "" {
		p.rootName.Set("Workspace")
		p.hasWorkspace.Set(false)
		p.message.Set("No workspace selected")
	} else {
		if name == "" {
			name = filepath.Base(path)
		}
		p.rootName.Set(name)
		p.hasWorkspace.Set(true)
		p.message.Set("")
	}
	p.updateTabs()
}

func (p *explorerPlugin) clearFileSignals() {
	p.cancelFileBase()
	p.fileStamp = ""
	p.filePath.Set("")
	p.fileContent.Set("")
	p.fileMeta.Set("")
	p.fileIcon.Set("file")
	p.fileColor.Set(explorerFileIconColor)
	p.fileBase.Set("")
	p.fileDiff.Set(false)
}

func (p *explorerPlugin) handleWorkspaceChanged(payload any) {
	open, _ := p.open.Get().(bool)
	if !open {
		return
	}
	path := ""
	name := ""
	switch v := payload.(type) {
	case map[string]any:
		path, _ = v["path"].(string)
		name, _ = v["name"].(string)
	case string:
		path = v
	}
	path = strings.TrimSpace(path)
	if path != "" {
		path = filepath.Clean(path)
	}
	if path == p.workspace {
		return
	}
	if name == "" && path != "" {
		name = filepath.Base(path)
	}
	p.resetForWorkspace(path, name)
	p.reloadTree()
	p.startGitPoll()
}

func (p *explorerPlugin) reloadTree() {
	p.cancelFileBase()
	if p.workspace == "" {
		p.rows.Set([]any{})
		return
	}
	p.rebuildRows()
	p.requestGitStatus()
}

func (p *explorerPlugin) rebuildRows() {
	if p.workspace == "" {
		p.rows.Set([]any{})
		return
	}
	rows := make([]any, 0, 32)
	ok := p.appendDirRows(&rows, p.workspace, 0)
	if !ok {
		p.message.Set("Unable to read workspace")
		p.rows.Set([]any{})
		return
	}
	if len(rows) == 0 {
		p.message.Set("Empty folder")
	} else {
		p.message.Set("")
	}
	p.rows.Set(rows)
}

func (p *explorerPlugin) appendDirRows(rows *[]any, dir string, depth int) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	sortEntries(entries)
	for _, entry := range entries {
		name := entry.Name()
		if name == ".git" && entry.IsDir() {
			continue
		}
		full := filepath.Join(dir, name)
		if entry.IsDir() {
			expanded := p.expanded[full]
			status := p.dirStatus(full)
			*rows = append(*rows, p.treeRow(full, name, true, depth, expanded, status))
			if !expanded {
				continue
			}
			before := len(*rows)
			if !p.appendDirRows(rows, full, depth+1) {
				*rows = append(*rows, p.noteRow("Unable to open folder", depth+1))
			} else if len(*rows) == before {
				*rows = append(*rows, p.noteRow("Empty folder", depth+1))
			}
			continue
		}
		status := p.statusByPath[filepath.Clean(full)]
		*rows = append(*rows, p.treeRow(full, name, false, depth, false, status))
	}
	return true
}

func sortEntries(entries []os.DirEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		di := entries[i].IsDir()
		dj := entries[j].IsDir()
		if di != dj {
			return di
		}
		a := strings.ToLower(entries[i].Name())
		b := strings.ToLower(entries[j].Name())
		if a != b {
			return a < b
		}
		return entries[i].Name() < entries[j].Name()
	})
}

func (p *explorerPlugin) treeRow(path, name string, isDir bool, depth int, expanded bool, status string) map[string]any {
	icon := explorerFileIcon(name)
	if isDir {
		if expanded {
			icon = "folder-open"
		} else {
			icon = "folder"
		}
	}
	color := explorerText
	iconColor := explorerFileIconColor
	if isDir {
		iconColor = explorerTextMuted
	}
	if status != "" {
		if c := gitColor(status); c != "" {
			color = c
			iconColor = c
		}
	}
	indent := depth * explorerIndentStep
	if indent > 140 {
		indent = 140
	}
	return map[string]any{
		"path":       filepath.Clean(path),
		"name":       name,
		"label":      name,
		"is_dir":     isDir,
		"is_note":    false,
		"indent":     indent,
		"icon":       icon,
		"icon_color": iconColor,
		"color":      color,
	}
}

func (p *explorerPlugin) noteRow(label string, depth int) map[string]any {
	indent := depth * explorerIndentStep
	if indent > 140 {
		indent = 140
	}
	return map[string]any{
		"path":       "",
		"name":       label,
		"label":      label,
		"is_dir":     false,
		"is_note":    true,
		"indent":     indent,
		"icon":       "folder",
		"icon_color": explorerTextMuted,
		"color":      explorerTextMuted,
	}
}

func (p *explorerPlugin) toggleDir(path string) {
	path = filepath.Clean(path)
	if p.expanded[path] {
		delete(p.expanded, path)
	} else {
		p.expanded[path] = true
	}
	p.rebuildRows()
}

func (p *explorerPlugin) dirStatus(path string) string {
	path = filepath.Clean(path)
	if s := p.statusByDir[path]; s != "" {
		return s
	}
	return p.statusByPath[path]
}

func (p *explorerPlugin) openFile(path string) {
	path = filepath.Clean(path)
	found := false
	for _, existing := range p.openFiles {
		if existing == path {
			found = true
			break
		}
	}
	if !found {
		p.openFiles = append(p.openFiles, path)
	}
	p.activeFile = path
	p.loadActiveFile()
	p.updateTabs()
	p.activeTab.Set(path)
}

func (p *explorerPlugin) activateFile(path string) {
	path = filepath.Clean(path)
	found := false
	for _, existing := range p.openFiles {
		if existing == path {
			found = true
			break
		}
	}
	if !found {
		p.openFile(path)
		return
	}
	p.activeFile = path
	p.loadActiveFile()
	p.updateTabs()
	p.activeTab.Set(path)
}

func (p *explorerPlugin) showTree() {
	p.activeFile = ""
	p.activeTab.Set("")
	p.updateTabs()
}

func (p *explorerPlugin) closeFileTab(path string) {
	path = filepath.Clean(path)
	index := -1
	for i, existing := range p.openFiles {
		if existing == path {
			index = i
			break
		}
	}
	if index < 0 {
		return
	}
	p.openFiles = append(p.openFiles[:index], p.openFiles[index+1:]...)
	if p.activeFile == path {
		if len(p.openFiles) == 0 {
			p.activeFile = ""
			p.activeTab.Set("")
			p.clearFileSignals()
		} else {
			next := index
			if next >= len(p.openFiles) {
				next = len(p.openFiles) - 1
			}
			p.activeFile = p.openFiles[next]
			p.activeTab.Set(p.activeFile)
			p.loadActiveFile()
		}
	}
	p.updateTabs()
}

func (p *explorerPlugin) updateTabs() {
	items := make([]any, 0, len(p.openFiles)+1)
	explorerBg := ""
	explorerColor := explorerTabText
	if p.activeFile == "" {
		explorerBg = explorerSelectedBg
		explorerColor = explorerTabTextActive
	}
	items = append(items, map[string]any{
		"path":        "",
		"title":       "Explorer",
		"is_explorer": true,
		"label":       "Explorer tab",
		"close_label": "",
		"color":       explorerColor,
		"bg":          explorerBg,
		"icon":        "folder",
		"icon_color":  explorerTextMuted,
	})
	for _, path := range p.openFiles {
		name := filepath.Base(path)
		active := p.activeFile == path
		bg := ""
		color := explorerTabText
		if active {
			bg = explorerSelectedBg
			color = explorerTabTextActive
		}
		iconColor := explorerFileIconColor
		if status := p.statusByPath[filepath.Clean(path)]; status != "" {
			if c := gitColor(status); c != "" {
				iconColor = c
			}
		}
		items = append(items, map[string]any{
			"path":        path,
			"title":       name,
			"is_explorer": false,
			"label":       "Open " + name,
			"close_label": "Close " + name,
			"color":       color,
			"bg":          bg,
			"icon":        explorerFileIcon(name),
			"icon_color":  iconColor,
		})
	}
	p.tabs.Set(items)
}

func (p *explorerPlugin) loadActiveFile() {
	path := p.activeFile
	if path == "" {
		p.clearFileSignals()
		return
	}
	path = filepath.Clean(path)
	name := filepath.Base(path)
	rel := path
	if p.workspace != "" {
		if r, err := filepath.Rel(p.workspace, path); err == nil {
			rel = r
		}
	}
	rel = filepath.ToSlash(rel)
	p.filePath.Set(rel)
	p.fileIcon.Set(explorerFileIcon(name))
	iconColor := explorerFileIconColor
	if status := p.statusByPath[path]; status != "" {
		if c := gitColor(status); c != "" {
			iconColor = c
		}
	}
	p.fileColor.Set(iconColor)

	info, err := os.Stat(path)
	if err != nil {
		p.disableFileBase()
		p.fileContent.Set("Unable to open file: " + err.Error())
		p.fileMeta.Set("")
		p.fileColor.Set(explorerDanger)
		return
	}
	p.fileStamp = fileStampOf(info)
	if info.IsDir() {
		p.disableFileBase()
		p.fileContent.Set("This is a directory.")
		p.fileMeta.Set("")
		p.fileColor.Set(explorerDanger)
		return
	}
	size := info.Size()
	data, truncated, err := readPreview(path, size)
	if err != nil {
		p.disableFileBase()
		p.fileContent.Set("Unable to read file: " + err.Error())
		p.fileMeta.Set("")
		p.fileColor.Set(explorerDanger)
		return
	}
	if looksBinary(data) {
		p.disableFileBase()
		p.fileContent.Set("Binary file cannot be displayed.")
		p.fileMeta.Set("Binary · " + formatSize(size))
		return
	}
	content := string(data)
	meta := formatSize(size)
	if len(data) == 0 {
		meta = "0 lines · " + meta
	} else {
		lines := strings.Count(content, "\n")
		if !strings.HasSuffix(content, "\n") {
			lines++
		}
		if lines == 0 {
			lines = 1
		}
		meta = fmt.Sprintf("%d lines · %s", lines, meta)
	}
	if truncated {
		content += "\n\n… truncated"
		meta += " · truncated"
	}
	p.fileContent.Set(content)
	p.fileMeta.Set(meta)
	p.applyFileBase(path)
}

func (p *explorerPlugin) cancelFileBase() {
	p.baseGen++
	if p.baseProc != nil {
		_ = p.baseProc.Close()
		p.baseProc = nil
	}
}

func (p *explorerPlugin) disableFileBase() {
	p.cancelFileBase()
	p.fileBase.Set("")
	p.fileDiff.Set(false)
}

func (p *explorerPlugin) applyFileBase(path string) {
	path = filepath.Clean(path)
	// Always recompute the base from the current HEAD. Caching it across
	// edits or commits kept stale change markers in the gutter.
	p.fileBase.Set("")
	p.fileDiff.Set(false)
	p.requestFileBase(path)
}

func (p *explorerPlugin) requestFileBase(path string) {
	p.baseGen++
	gen := p.baseGen
	if p.baseProc != nil {
		_ = p.baseProc.Close()
		p.baseProc = nil
	}
	root := p.workspace
	if root == "" || path == "" {
		return
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		return
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	relSlash := filepath.ToSlash(rel)
	lines := make([]string, 0, 64)
	stderrLines := make([]string, 0, 4)
	var proc pluginapi.ManagedProcess
	var timer *time.Timer
	spawned, err := p.api.SpawnProcess(pluginapi.ProcessSpec{
		Command:            "git",
		Args:               []string{"show", "--no-color", "HEAD:" + relSlash},
		CWD:                root,
		PreserveEmptyLines: true,
		OnLines: func(batch []string) {
			if gen != p.baseGen {
				return
			}
			lines = append(lines, batch...)
		},
		OnStderrLines: func(batch []string) {
			if gen != p.baseGen {
				return
			}
			stderrLines = append(stderrLines, batch...)
		},
		OnExit: func(code int, exitErr error) {
			if timer != nil {
				timer.Stop()
			}
			if gen != p.baseGen {
				return
			}
			p.baseProc = nil
			if code < 0 {
				return
			}
			if p.activeFile != path || p.workspace != root {
				return
			}
			base := ""
			if code == 0 {
				base = strings.Join(lines, "\n")
				if len(lines) > 0 {
					base += "\n"
				}
			} else if !gitMissingInHead(strings.Join(stderrLines, "\n")) {
				_ = exitErr
				return
			}
			if len(base) > explorerMaxFileSize {
				base = base[:explorerMaxFileSize]
				for i := 0; i < 3 && len(base) > 0 && !utf8.ValidString(base); i++ {
					base = base[:len(base)-1]
				}
			}
			p.fileBase.Set(base)
			p.fileDiff.Set(true)
		},
	})
	if err != nil {
		return
	}
	proc = spawned
	p.baseProc = proc
	timer = time.AfterFunc(explorerCriticalTimeout, func() {
		if proc != nil {
			_ = proc.Close()
		}
	})
}

func gitMissingInHead(message string) bool {
	lower := strings.ToLower(message)
	for _, phrase := range []string{
		"does not exist in",
		"exists on disk, but not in",
		"invalid object name",
		"unknown revision",
		"bad revision",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func readPreview(path string, size int64) ([]byte, bool, error) {
	if size <= explorerMaxFileSize {
		data, err := os.ReadFile(path)
		return data, false, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	buf := make([]byte, explorerMaxFileSize)
	total := 0
	for total < len(buf) {
		n, readErr := f.Read(buf[total:])
		total += n
		if readErr != nil || n == 0 {
			break
		}
	}
	data := buf[:total]
	// Avoid cutting a multi-byte UTF-8 rune at the truncation boundary.
	for i := 0; i < 3 && len(data) > 0 && !utf8.Valid(data); i++ {
		data = data[:len(data)-1]
	}
	return data, true, nil
}

func looksBinary(data []byte) bool {
	for _, b := range data {
		if b == 0 {
			return true
		}
	}
	return !utf8.Valid(data)
}

func formatSize(size int64) string {
	if size < 1024 {
		return fmt.Sprintf("%d B", size)
	}
	if size < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(size)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(size)/(1024*1024))
}

func explorerFileIcon(name string) string {
	lower := strings.ToLower(name)
	switch lower {
	case "makefile", "dockerfile", "license", "readme":
		return "file-text"
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".go", ".js", ".jsx", ".ts", ".tsx", ".py", ".rs", ".java", ".c", ".h", ".cc", ".cpp", ".cs", ".rb", ".php", ".sh", ".bash", ".zsh", ".sql", ".html", ".css", ".scss", ".json", ".yaml", ".yml", ".toml", ".xml", ".vue", ".svelte":
		return "file-code"
	case ".md", ".markdown", ".txt", ".rst", ".log", ".csv":
		return "file-text"
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg", ".ico", ".bmp":
		return "file-image"
	}
	return "file"
}

func (p *explorerPlugin) requestGitStatus() {
	root := p.workspace
	p.gitGen++
	gen := p.gitGen
	if p.gitProc != nil {
		_ = p.gitProc.Close()
		p.gitProc = nil
	}
	if root == "" {
		return
	}
	if _, err := os.Stat(filepath.Join(root, ".git")); err != nil {
		p.gitState = ""
		p.clearGitStatus()
		return
	}
	p.gitState = gitStateFingerprint(root)
	lines := make([]string, 0, 16)
	var proc pluginapi.ManagedProcess
	var timer *time.Timer
	spawned, err := p.api.SpawnProcess(pluginapi.ProcessSpec{
		Command: "git",
		Args:    []string{"-c", "core.quotePath=false", "status", "--porcelain=v1", "-uall"},
		CWD:     root,
		OnLines: func(batch []string) {
			if gen != p.gitGen {
				return
			}
			lines = append(lines, batch...)
		},
		OnExit: func(code int, exitErr error) {
			if timer != nil {
				timer.Stop()
			}
			if gen != p.gitGen {
				return
			}
			p.gitProc = nil
			if code != 0 || exitErr != nil {
				p.clearGitStatus()
				return
			}
			byPath := map[string]string{}
			byDir := map[string]string{}
			for _, line := range lines {
				if len(line) < 4 || line[2] != ' ' {
					continue
				}
				kind := gitStatusKind(line[:2])
				if kind == "" {
					continue
				}
				rel := parsePorcelainPath(line[3:])
				if rel == "" {
					continue
				}
				abs := filepath.Clean(filepath.Join(root, filepath.FromSlash(rel)))
				byPath[abs] = kind
			}
			for abs, kind := range byPath {
				dir := filepath.Dir(abs)
				for dir != root && len(dir) > len(root) {
					mergeDirStatus(byDir, dir, kind)
					parent := filepath.Dir(dir)
					if parent == dir {
						break
					}
					dir = parent
				}
			}
			statusChanged := !p.gitEnabled || !sameStatusMap(p.statusByPath, byPath) || !sameStatusMap(p.statusByDir, byDir)
			head := gitHeadFingerprint(root)
			headChanged := head != p.gitHead
			activeClean := ""
			if p.activeFile != "" {
				activeClean = filepath.Clean(p.activeFile)
			}
			activeStatusChanged := activeClean != "" && p.statusByPath[activeClean] != byPath[activeClean]
			p.statusByPath = byPath
			p.statusByDir = byDir
			p.gitEnabled = true
			p.gitHead = head
			if statusChanged {
				p.rebuildRows()
				p.refreshFileColor()
				p.updateTabs()
			}
			if activeClean != "" && p.workspace == root && (headChanged || activeStatusChanged) {
				p.loadActiveFile()
			}
		},
	})
	if err != nil {
		p.clearGitStatus()
		return
	}
	proc = spawned
	p.gitProc = proc
	timer = time.AfterFunc(explorerCriticalTimeout, func() {
		if proc != nil {
			_ = proc.Close()
		}
	})
}

func (p *explorerPlugin) clearGitStatus() {
	p.gitHead = ""
	if !p.gitEnabled && len(p.statusByPath) == 0 && len(p.statusByDir) == 0 {
		return
	}
	p.statusByPath = map[string]string{}
	p.statusByDir = map[string]string{}
	p.gitEnabled = false
	p.rebuildRows()
	p.refreshFileColor()
	p.updateTabs()
	if p.activeFile != "" {
		p.loadActiveFile()
	}
}

func (p *explorerPlugin) refreshFileColor() {
	if p.activeFile == "" {
		return
	}
	color := explorerFileIconColor
	if status := p.statusByPath[filepath.Clean(p.activeFile)]; status != "" {
		if c := gitColor(status); c != "" {
			color = c
		}
	}
	p.fileColor.Set(color)
}

func (p *explorerPlugin) startGitPoll() {
	if p.polling {
		return
	}
	p.polling = true
	go func() {
		for {
			time.Sleep(explorerGitPollInterval)
			raw, err := p.api.ExecCommand(context.Background(), "explorer.poll", nil)
			if err != nil {
				// Guard timeouts while another callback holds the plugin lock are
				// transient and should keep polling alive. Only unload rejects the
				// call permanently.
				msg := err.Error()
				if strings.Contains(msg, "not active") || strings.Contains(msg, "unloaded") {
					return
				}
				continue
			}
			if stop, _ := raw.(bool); stop {
				return
			}
		}
	}()
}

func (p *explorerPlugin) pollWorkspace() {
	if p.workspace == "" {
		return
	}
	if p.activeFile != "" {
		if info, err := os.Stat(p.activeFile); err == nil {
			if fileStampOf(info) != p.fileStamp {
				p.loadActiveFile()
			}
		}
	}
	if p.gitProc != nil {
		return
	}
	state := gitStateFingerprint(p.workspace)
	p.pollTicks++
	if state == p.gitState && p.pollTicks < explorerGitFullStatusTicks {
		return
	}
	p.pollTicks = 0
	p.requestGitStatus()
}

func fileStampOf(info os.FileInfo) string {
	return fmt.Sprintf("%d:%d", info.ModTime().UnixNano(), info.Size())
}

func sameStatusMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for key, value := range a {
		if b[key] != value {
			return false
		}
	}
	return true
}

func resolveGitDir(root string) string {
	path := filepath.Join(root, ".git")
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	if info.IsDir() {
		return path
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir:") {
		return ""
	}
	target := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if target == "" {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(root, target)
	}
	return filepath.Clean(target)
}

func resolveGitCommonDir(gitDir string) string {
	if gitDir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return gitDir
	}
	target := strings.TrimSpace(string(data))
	if target == "" {
		return gitDir
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(gitDir, target)
	}
	return filepath.Clean(target)
}

// gitHeadFingerprint resolves HEAD without spawning git so polling can detect
// commits, checkouts and resets cheaply.
func gitHeadFingerprint(root string) string {
	gitDir := resolveGitDir(root)
	if gitDir == "" {
		return ""
	}
	commonDir := resolveGitCommonDir(gitDir)
	headData, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(headData))
	if !strings.HasPrefix(head, "ref:") {
		return head
	}
	ref := strings.TrimSpace(strings.TrimPrefix(head, "ref:"))
	resolved := ""
	for _, base := range []string{commonDir, gitDir} {
		if base == "" {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(base, filepath.FromSlash(ref))); err == nil {
			resolved = strings.TrimSpace(string(data))
			if resolved != "" {
				break
			}
		}
	}
	if resolved == "" {
		if data, err := os.ReadFile(filepath.Join(commonDir, "packed-refs")); err == nil {
			for _, raw := range strings.Split(string(data), "\n") {
				line := strings.TrimSpace(raw)
				if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "^") {
					continue
				}
				parts := strings.Fields(line)
				if len(parts) >= 2 && parts[1] == ref {
					resolved = parts[0]
					break
				}
			}
		}
	}
	return head + "|" + resolved
}

func gitStateFingerprint(root string) string {
	head := gitHeadFingerprint(root)
	if head == "" {
		return ""
	}
	gitDir := resolveGitDir(root)
	commonDir := resolveGitCommonDir(gitDir)
	index := ""
	if info, err := os.Stat(filepath.Join(commonDir, "index")); err == nil {
		index = fileStampOf(info)
	}
	return head + "|" + index
}

func parsePorcelainPath(raw string) string {
	if idx := strings.Index(raw, " -> "); idx >= 0 {
		raw = raw[idx+4:]
	}
	if strings.HasPrefix(raw, "\"") && strings.HasSuffix(raw, "\"") {
		if unquoted, err := strconv.Unquote(raw); err == nil {
			return unquoted
		}
		return strings.Trim(raw, "\"")
	}
	return raw
}

func gitStatusKind(code string) string {
	if len(code) < 2 {
		return ""
	}
	x := code[0]
	y := code[1]
	if x == '?' && y == '?' {
		return "untracked"
	}
	if x == '!' && y == '!' {
		return ""
	}
	if x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D') {
		return "conflict"
	}
	if x == 'D' || y == 'D' {
		return "deleted"
	}
	if x == 'A' || y == 'A' {
		return "added"
	}
	if x == 'M' || y == 'M' || x == 'R' || y == 'R' || x == 'C' || y == 'C' || x == 'T' || y == 'T' {
		return "modified"
	}
	return ""
}

func gitPriority(kind string) int {
	switch kind {
	case "conflict":
		return 5
	case "deleted":
		return 4
	case "modified":
		return 3
	case "added":
		return 2
	case "untracked":
		return 1
	}
	return 0
}

func mergeDirStatus(byDir map[string]string, dir, kind string) {
	if gitPriority(kind) > gitPriority(byDir[dir]) {
		byDir[dir] = kind
	}
}

func gitColor(kind string) string {
	switch kind {
	case "untracked":
		return gitColorUntracked
	case "added":
		return gitColorAdded
	case "modified":
		return gitColorModified
	case "deleted":
		return gitColorDeleted
	case "conflict":
		return gitColorConflict
	}
	return ""
}

func explorerPanel() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "explorer-panel-show",
		Bind: map[string]string{"when": "signal:explorer.open"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "explorer-panel",
				Props: map[string]any{"flex": 1, "minWidth": 0, "minHeight": 0, "gap": 0, "bg": explorerBg},
				Bind:  map[string]string{"bg": "signal:theme.sidebar_bg"},
				Children: []uidesc.DescNode{
					explorerTabsBar(),
					explorerTreePane(),
					explorerFilePane(),
				},
			},
		},
	}
}

func explorerTabsBar() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "explorer-tabs-wrapper",
		Props: map[string]any{"gap": 0},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "explorer-tabs-row",
				Props: map[string]any{"gap": 2, "align": "center", "padding": []int{6, 6}, "bg": explorerTabBarBg, "wrap": true},
				Bind:  map[string]string{"bg": "signal:theme.sidebar_bg"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeFor,
						ID:   "explorer-tab-items",
						Bind: map[string]string{"items": "signal:explorer.tabs"},
						Children: []uidesc.DescNode{
							explorerTabItem(),
						},
					},
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    "explorer-tabs-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
		},
	}
}

func explorerTabItem() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "explorer-tab",
		Props: map[string]any{"gap": 0, "align": "center", "radius": 6},
		Bind:  map[string]string{"bg": "item:bg"},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeButton,
				ID:   "explorer-tab-main",
				Props: map[string]any{
					"text": "", "label": "", "plain": true, "hoverBg": explorerHoverBg,
					"padding": []int{4, 6}, "radius": 6, "gap": 5, "align": "center", "justify": "start", "fontSize": 12,
				},
				Bind: map[string]string{"label": "item:label", "color": "item:color"},
				On: map[string]uidesc.CommandRef{
					"click": {Command: "explorer.select_tab", Args: []any{"item:path"}},
				},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeIcon,
						ID:    "explorer-tab-icon",
						Props: map[string]any{"name": "file", "fontSize": float32(13), "color": explorerTextMuted, "shrink": 0},
						Bind:  map[string]string{"name": "item:icon", "color": "item:icon_color"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "explorer-tab-title",
						Props: map[string]any{"text": "", "color": explorerText, "fontSize": 12, "maxWidth": 110, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"text": "item:title", "color": "item:color"},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "explorer-tab-close-show",
				Bind: map[string]string{"when": "not:item:is_explorer"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeButton,
						ID:   "explorer-tab-close",
						Props: map[string]any{
							"text": "", "label": "", "plain": true, "hoverBg": explorerHoverBg,
							"padding": []int{2, 4}, "radius": 4, "gap": 0, "align": "center", "justify": "center",
						},
						Bind: map[string]string{"label": "item:close_label", "color": "item:color"},
						On: map[string]uidesc.CommandRef{
							"click": {Command: "explorer.close_tab", Args: []any{"item:path"}},
						},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeIcon,
								ID:    "explorer-tab-close-icon",
								Props: map[string]any{"name": "x", "fontSize": float32(11), "color": explorerTextMuted, "shrink": 0},
								Bind:  map[string]string{"color": "item:icon_color"},
							},
						},
					},
				},
			},
		},
	}
}

func explorerTreePane() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "explorer-tree-pane-show",
		Bind: map[string]string{"when": "not:signal:explorer.active_tab"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "explorer-tree-pane",
				Props: map[string]any{"flex": 1, "minHeight": 0, "gap": 0},
				Children: []uidesc.DescNode{
					explorerTreeHeader(),
					{
						Type: uidesc.TypeShow,
						ID:   "explorer-message-show",
						Bind: map[string]string{"when": "signal:explorer.message"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "explorer-message",
								Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 11, "padding": []int{4, 10}},
								Bind:  map[string]string{"text": "signal:explorer.message", "color": "signal:theme.muted"},
							},
						},
					},
					{
						Type:  uidesc.TypeScroll,
						ID:    "explorer-tree-scroll",
						Props: map[string]any{"flex": 1, "minHeight": 0, "gap": 1, "padding": []int{4, 8}},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "explorer-tree-list",
								Props: map[string]any{"gap": 1},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeFor,
										ID:   "explorer-tree-items",
										Bind: map[string]string{"items": "signal:explorer.rows"},
										Children: []uidesc.DescNode{
											explorerTreeRow(),
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func explorerTreeHeader() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "explorer-tree-header",
		Props: map[string]any{"padding": []int{8, 10}, "gap": 6, "align": "center"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeIcon,
				ID:    "explorer-tree-header-icon",
				Props: map[string]any{"name": "folder", "fontSize": float32(14), "color": explorerTextMuted, "shrink": 0},
				Bind:  map[string]string{"color": "signal:theme.muted"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "explorer-tree-header-title",
				Props: map[string]any{"text": "Workspace", "color": explorerText, "fontSize": 12, "bold": true, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
				Bind:  map[string]string{"text": "signal:explorer.root_name", "color": "signal:theme.text"},
			},
			explorerHeaderButton("explorer-tree-reload", "refresh", "Reload explorer", "explorer.reload"),
		},
	}
}

func explorerTreeRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   "explorer-tree-row",
		Props: map[string]any{
			"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": explorerHoverBg,
			"padding": []int{3, 4}, "radius": 6,
			"gap": 6, "align": "center", "justify": "start", "fontSize": 12,
		},
		Bind: map[string]string{"label": "item:label", "color": "item:color"},
		On: map[string]uidesc.CommandRef{
			"click": {Command: "explorer.row_click", Args: []any{"item:path", "item:is_dir"}},
		},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeBox,
				ID:    "explorer-tree-row-indent",
				Props: map[string]any{"width": 0, "shrink": 0},
				Bind:  map[string]string{"width": "item:indent"},
			},
			{
				Type:  uidesc.TypeIcon,
				ID:    "explorer-tree-row-icon",
				Props: map[string]any{"name": "file", "fontSize": float32(14), "color": explorerTextMuted, "shrink": 0},
				Bind:  map[string]string{"name": "item:icon", "color": "item:icon_color"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "explorer-tree-row-name",
				Props: map[string]any{"text": "", "color": explorerText, "fontSize": 12, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
				Bind:  map[string]string{"text": "item:name", "color": "item:color"},
			},
		},
	}
}

func explorerFilePane() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "explorer-file-pane-show",
		Bind: map[string]string{"when": "signal:explorer.active_tab"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "explorer-file-pane",
				Props: map[string]any{"flex": 1, "minHeight": 0, "gap": 0},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeRow,
						ID:    "explorer-file-header",
						Props: map[string]any{"padding": []int{8, 10}, "gap": 6, "align": "center"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeIcon,
								ID:    "explorer-file-header-icon",
								Props: map[string]any{"name": "file", "fontSize": float32(14), "color": explorerFileIconColor, "shrink": 0},
								Bind:  map[string]string{"name": "signal:explorer.file_icon", "color": "signal:explorer.file_color"},
							},
							{
								Type:  uidesc.TypeText,
								ID:    "explorer-file-header-path",
								Props: map[string]any{"text": "", "color": explorerText, "fontSize": 12, "bold": true, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
								Bind:  map[string]string{"text": "signal:explorer.file_path", "color": "signal:theme.text"},
							},
							explorerHeaderButton("explorer-file-reload", "refresh", "Reload file", "explorer.reload"),
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "explorer-file-meta-show",
						Bind: map[string]string{"when": "signal:explorer.file_meta"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "explorer-file-meta",
								Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 11, "padding": []int{0, 10, 4, 10}},
								Bind:  map[string]string{"text": "signal:explorer.file_meta", "color": "signal:theme.muted"},
							},
						},
					},
					{
						Type: uidesc.TypeCodeView,
						ID:   "explorer-file-content",
						Props: map[string]any{
							"text": "", "readOnly": true, "wrap": false, "lineNumbers": true,
							"label": "File content", "flex": 1, "minHeight": 0,
						},
						Bind: map[string]string{
							"text":        "signal:explorer.file_content",
							"path":        "signal:explorer.file_path",
							"key":         "signal:explorer.file_path",
							"diffBase":    "signal:explorer.file_base",
							"diffEnabled": "signal:explorer.file_diff",
						},
					},
				},
			},
		},
	}
}

func explorerHeaderButton(id, icon, label, command string) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": "", "label": label, "color": explorerTextMuted, "plain": true, "hoverBg": explorerHoverBg,
			"padding": []int{4, 6}, "radius": 6, "fontSize": 12, "gap": 0, "align": "center", "justify": "center",
		},
		Bind: map[string]string{"color": "signal:theme.muted"},
		On: map[string]uidesc.CommandRef{
			"click": {Command: command},
		},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeIcon,
				ID:    id + "-icon",
				Props: map[string]any{"name": icon, "fontSize": float32(14), "color": explorerTextMuted},
				Bind:  map[string]string{"color": "signal:theme.muted"},
			},
		},
	}
}
