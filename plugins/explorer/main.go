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
	// The Git overview/change views use a wider master-detail layout; the
	// panel expands to this window share while the Git tab is active and
	// restores the explorer share when switching back.
	gitViewWindowShare  = 60
	explorerIndentStep  = 14
	explorerMaxFileSize = 256 * 1024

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
	// changes. The same polling loop keeps the composer Git marker fresh while
	// the panel is collapsed.
	explorerGitPollInterval    = time.Second
	explorerGitFullStatusTicks = 3

	// The Git tab path sentinel used by the tab bar. Real open files are
	// absolute paths, so this cannot collide with a workspace file.
	gitTabKey          = "__loomos_git__"
	gitDefaultLogLimit = 100
	gitLogStep         = 100
	gitEditMaxBytes    = 2 * 1024 * 1024
	gitMaxDiffBytes    = 128 * 1024
	gitLocalTimeout    = 12 * time.Second
	gitNetworkTimeout  = 90 * time.Second
	gitDiffTimeout     = 15 * time.Second
)

// Git decoration colors follow VS Code's default dark theme palette.
const (
	gitColorUntracked = "#8c8c8c"
	gitColorAdded     = "#81b88b"
	gitColorModified  = "#e2c08d"
	gitColorDeleted   = "#c74e39"
	gitColorConflict  = "#e4676b"
	gitColorAccent    = "#7aa2f7"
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
	activeView   pluginapi.Signal
	fileEditing  pluginapi.Signal
	fileReadOnly pluginapi.Signal
	editStatus   pluginapi.Signal
	fileBlame    pluginapi.Signal
	fileBlameOn  pluginapi.Signal

	gitSignals map[string]pluginapi.Signal
	gitRowSig  map[string]string
	pendingRun func()

	workspace       string
	expanded        map[string]bool
	statusByPath    map[string]string
	statusByDir     map[string]string
	gitEnabled      bool
	widthUserResize bool
	gitWidened      bool
	gitPrevWidth    any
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
	editing         bool
	fileEditable    bool
	fileTruncated   bool
	blameGen        int
	blameProc       pluginapi.ManagedProcess

	gitRoot        string
	gitDefaultRoot string
	gitRepoChosen  string
	gitUnborn      bool
	gitDetached    bool
	gitDirty       bool
	gitHasUpstream bool
	gitRemote      string
	gitRemotes     []string
	gitRemoteURLs  map[string]string
	gitBranches    []gitBranchInfo
	gitTags        []gitTagInfo
	gitChanges     []gitChangeEntry
	gitCommits     []gitCommitInfo
	gitListsLoaded bool
	gitLogLimit    int
	gitDetailHash  string
	gitDiffSpec    gitDiffSpec
	gitDetailSeq   *gitSeq
	gitDiffSeq     *gitSeq
	gitListSeq     *gitSeq
	diffFromCommit bool
	gitTaskSeq     *gitSeq
	gitTasks       []*gitTask
	gitTaskRunning bool
	listTicks      int
	flowKind       string
}

// Init registers the explorer panel slot, signals and commands.
func Init(api pluginapi.HostAPI) error {
	p := &explorerPlugin{
		api:           api,
		expanded:      map[string]bool{},
		statusByPath:  map[string]string{},
		statusByDir:   map[string]string{},
		gitSignals:    map[string]pluginapi.Signal{},
		gitRowSig:     map[string]string{},
		gitRemoteURLs: map[string]string{},
		gitLogLimit:   gitDefaultLogLimit,
		flowKind:      "feature",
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
	if p.activeView, _, err = api.Signal("explorer.active_view", "explorer"); err != nil {
		return err
	}
	if p.fileEditing, _, err = api.Signal("explorer.file_editing", false); err != nil {
		return err
	}
	if p.fileReadOnly, _, err = api.Signal("explorer.file_read_only", true); err != nil {
		return err
	}
	if p.editStatus, _, err = api.Signal("explorer.edit_status", ""); err != nil {
		return err
	}
	if p.fileBlame, _, err = api.Signal("explorer.file_blame", ""); err != nil {
		return err
	}
	if p.fileBlameOn, _, err = api.Signal("explorer.file_blame_visible", false); err != nil {
		return err
	}
	if err := p.initGitSignals(api); err != nil {
		return err
	}
	if kv, kvErr := api.KV(); kvErr == nil {
		if raw, ok := kv.Get("commit_rules"); ok {
			if text, ok := raw.(string); ok && text != "" {
				p.gsetStr("commit_rules", text)
			}
		}
	}

	api.Command("explorer.toggle", func(ctx context.Context, args []any) (any, error) {
		open, _ := p.open.Get().(bool)
		if open {
			p.open.Set(false)
			return nil, nil
		}
		p.openPanelWidth(ctx)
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
		// Keep polling while the plugin is loaded: the composer Git marker
		// must stay current even when the explorer panel is collapsed.
		p.syncWorkspaceFromHost(ctx)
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
		if path == gitTabKey {
			p.showGitView(ctx)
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

	api.Slot("chat.composer.actions", pluginapi.SlotAppend, 5, func(sctx pluginapi.SlotContext) ([]uidesc.DescNode, error) {
		return []uidesc.DescNode{gitMarkerNode()}, nil
	})

	p.registerGitCommands(api)
	p.registerEditCommands(api)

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

	p.startGitPoll()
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
	return []any{
		map[string]any{
			"path":        "",
			"title":       "Explorer",
			"is_explorer": true,
			"closable":    false,
			"label":       "Explorer tab",
			"close_label": "",
			"color":       explorerTabTextActive,
			"bg":          explorerSelectedBg,
			"icon":        "folder",
			"icon_color":  explorerTextMuted,
		},
		map[string]any{
			"path":        gitTabKey,
			"title":       "Git",
			"is_explorer": true,
			"closable":    false,
			"label":       "Git tab",
			"close_label": "",
			"color":       explorerTabText,
			"bg":          "",
			"icon":        "git-branch",
			"icon_color":  explorerTextMuted,
		},
	}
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

// syncWorkspaceFromHost keeps the explorer and the Git marker in sync with
// the shell's active workspace even when no change event was delivered.
func (p *explorerPlugin) syncWorkspaceFromHost(ctx context.Context) {
	path, name := p.queryWorkspace(ctx)
	if path == p.workspace {
		if path != "" && name != "" {
			display, _ := p.rootName.Get().(string)
			if display != name {
				p.rootName.Set(name)
			}
		}
		return
	}
	if name == "" && path != "" {
		name = filepath.Base(path)
	}
	p.resetForWorkspace(path, name)
	open, _ := p.open.Get().(bool)
	if open {
		p.reloadTree()
	} else {
		p.requestGitStatus()
	}
	p.startGitPoll()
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
	p.listTicks = 0
	p.gitGen++
	if p.gitProc != nil {
		_ = p.gitProc.Close()
		p.gitProc = nil
	}
	p.gitRepoChosen = ""
	p.gitLogLimit = gitDefaultLogLimit
	p.flowKind = "feature"
	p.resetGitPanel()
	p.cancelFileBase()
	p.openFiles = nil
	p.activeFile = ""
	p.fileStamp = ""
	p.activeTab.Set("")
	if view, _ := p.activeView.Get().(string); view == "file" {
		p.activeView.Set("explorer")
	}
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
	p.editing = false
	p.fileEditable = false
	p.fileTruncated = false
	p.fileEditing.Set(false)
	p.fileReadOnly.Set(true)
	p.editStatus.Set("")
	p.cancelFileBlame()
	p.fileBlame.Set("")
	p.fileBlameOn.Set(false)
}

func (p *explorerPlugin) handleWorkspaceChanged(payload any) {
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
	open, _ := p.open.Get().(bool)
	if open {
		p.reloadTree()
	} else {
		p.requestGitStatus()
	}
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

func signalNumberValue(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

func (p *explorerPlugin) openPanelWidth(ctx context.Context) {
	if p.widthUserResize {
		return
	}
	share := p.querySidebarShare(ctx)
	if share <= 0 || share >= 100 {
		share = explorerDefaultWindowShare
	}
	view, _ := p.activeView.Get().(string)
	if view == "git" {
		if p.gitPrevWidth == nil {
			p.gitPrevWidth = share
		}
		p.gitWidened = true
		p.width.Set(gitViewWindowShare)
		return
	}
	p.width.Set(share)
}

func (p *explorerPlugin) applyGitWidth() {
	if p.widthUserResize || p.gitWidened {
		return
	}
	if p.gitPrevWidth == nil {
		p.gitPrevWidth = p.width.Get()
	}
	p.gitWidened = true
	p.width.Set(gitViewWindowShare)
}

func (p *explorerPlugin) restoreExplorerWidth() {
	if !p.gitWidened {
		return
	}
	p.gitWidened = false
	if p.widthUserResize {
		p.gitPrevWidth = nil
		return
	}
	prev := signalNumberValue(p.gitPrevWidth)
	if prev <= 0 || prev >= 100 {
		prev = explorerDefaultWindowShare
	}
	p.gitPrevWidth = nil
	p.width.Set(prev)
}

func (p *explorerPlugin) setActiveView(view string) {
	cur, _ := p.activeView.Get().(string)
	if cur == view {
		if view == "git" {
			p.applyGitWidth()
		}
		return
	}
	if view == "git" {
		p.applyGitWidth()
	} else if cur == "git" {
		p.restoreExplorerWidth()
	}
	p.activeView.Set(view)
}

func (p *explorerPlugin) stopBlameOnSwitch(nextPath string) {
	if p.activeFile != "" && p.activeFile != nextPath {
		p.cancelFileBlame()
		p.fileBlameOn.Set(false)
		p.fileBlame.Set("")
	}
}

func (p *explorerPlugin) openFile(path string) {
	path = filepath.Clean(path)
	p.stopBlameOnSwitch(path)
	if p.activeFile != path || !p.editing {
		p.resetEditState()
	}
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
	p.setActiveView("file")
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
	p.stopBlameOnSwitch(path)
	if p.activeFile != path || !p.editing {
		p.resetEditState()
	}
	p.activeFile = path
	p.loadActiveFile()
	p.setActiveView("file")
	p.updateTabs()
	p.activeTab.Set(path)
}

func (p *explorerPlugin) showTree() {
	if p.editing {
		p.resetEditState()
	}
	p.activeFile = ""
	p.activeTab.Set("")
	p.setActiveView("explorer")
	p.updateTabs()
}

func (p *explorerPlugin) showGitView(ctx context.Context) {
	if p.editing {
		p.resetEditState()
	}
	p.activeFile = ""
	p.activeTab.Set("")
	p.setActiveView("git")
	p.updateTabs()
	p.ensureGitLoaded(ctx)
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
	if p.activeFile == path {
		p.resetEditState()
	}
	p.openFiles = append(p.openFiles[:index], p.openFiles[index+1:]...)
	if p.activeFile == path {
		if len(p.openFiles) == 0 {
			p.activeFile = ""
			p.activeTab.Set("")
			p.clearFileSignals()
			if view, _ := p.activeView.Get().(string); view == "file" {
				p.setActiveView("explorer")
			}
		} else {
			next := index
			if next >= len(p.openFiles) {
				next = len(p.openFiles) - 1
			}
			p.activeFile = p.openFiles[next]
			p.activeTab.Set(p.activeFile)
			p.loadActiveFile()
			p.setActiveView("file")
		}
	}
	p.updateTabs()
}

func (p *explorerPlugin) updateTabs() {
	items := make([]any, 0, len(p.openFiles)+2)
	view, _ := p.activeView.Get().(string)
	explorerBg := ""
	explorerColor := explorerTabText
	if view == "explorer" {
		explorerBg = explorerSelectedBg
		explorerColor = explorerTabTextActive
	}
	items = append(items, map[string]any{
		"path":        "",
		"title":       "Explorer",
		"is_explorer": true,
		"closable":    false,
		"label":       "Explorer tab",
		"close_label": "",
		"color":       explorerColor,
		"bg":          explorerBg,
		"icon":        "folder",
		"icon_color":  explorerTextMuted,
	})
	gitBg := ""
	gitTabColor := explorerTabText
	if view == "git" {
		gitBg = explorerSelectedBg
		gitTabColor = explorerTabTextActive
	}
	gitIconColor := explorerTextMuted
	if p.gitAvailable() {
		if p.gitDirty {
			gitIconColor = gitColorModified
		} else {
			gitIconColor = gitColorAdded
		}
	}
	items = append(items, map[string]any{
		"path":        gitTabKey,
		"title":       "Git",
		"is_explorer": true,
		"closable":    false,
		"label":       "Git tab",
		"close_label": "",
		"color":       gitTabColor,
		"bg":          gitBg,
		"icon":        "git-branch",
		"icon_color":  gitIconColor,
	})
	for _, path := range p.openFiles {
		name := filepath.Base(path)
		active := view == "file" && p.activeFile == path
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
			"closable":    true,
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
	if p.editing && p.activeFile == path {
		return
	}
	name := filepath.Base(path)
	p.fileEditable = false
	p.fileTruncated = false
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
		p.fileEditable = false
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
	p.fileEditable = !truncated
	p.fileTruncated = truncated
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
	if visible, _ := p.fileBlameOn.Get().(bool); visible {
		p.requestFileBlame(path)
	}
}

func (p *explorerPlugin) requestFileBase(path string) {
	p.baseGen++
	gen := p.baseGen
	if p.baseProc != nil {
		_ = p.baseProc.Close()
		p.baseProc = nil
	}
	root := p.workspaceGitRoot()
	if root == "" || path == "" {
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
			if p.activeFile != path {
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
	root := p.activeGitRoot()
	p.gitGen++
	gen := p.gitGen
	if p.gitProc != nil {
		_ = p.gitProc.Close()
		p.gitProc = nil
	}
	if root == "" {
		p.gitState = ""
		p.clearGitStatus()
		return
	}
	p.gitState = gitStateFingerprint(root)
	proc, err := p.spawnGitCmd(root, []string{"-c", "core.quotePath=false", "status", "--porcelain=v1", "-b", "-uall"}, false, explorerCriticalTimeout, func(res gitExec) {
		if gen != p.gitGen {
			return
		}
		p.gitProc = nil
		if res.code != 0 {
			p.clearGitStatus()
			return
		}
		p.applyGitStatus(root, res.out)
	})
	if err != nil {
		p.clearGitStatus()
		return
	}
	p.gitProc = proc
}

func (p *explorerPlugin) clearGitStatus() {
	p.gitHead = ""
	clearedTree := false
	if p.gitEnabled || len(p.statusByPath) > 0 || len(p.statusByDir) > 0 {
		p.statusByPath = map[string]string{}
		p.statusByDir = map[string]string{}
		p.gitEnabled = false
		p.rebuildRows()
		p.refreshFileColor()
		p.updateTabs()
		if p.activeFile != "" {
			p.loadActiveFile()
		}
		clearedTree = true
	}
	_ = clearedTree
	p.clearGitPanelState()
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
	open, _ := p.open.Get().(bool)
	if open && p.activeFile != "" && !p.editing {
		if info, err := os.Stat(p.activeFile); err == nil {
			if fileStampOf(info) != p.fileStamp {
				p.loadActiveFile()
			}
		}
	}
	if p.gitProc != nil {
		return
	}
	root := p.activeGitRoot()
	if root == "" {
		p.pollTicks = 0
		if p.gitEnabled || p.gitRoot != "" {
			p.clearGitStatus()
		}
		return
	}
	state := gitStateFingerprint(root)
	p.pollTicks++
	p.listTicks++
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
					gitPane(),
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
				Bind: map[string]string{"when": "item:closable"},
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
		Bind: map[string]string{"when": "eq:signal:explorer.active_view=explorer"},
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
		Bind: map[string]string{"when": "eq:signal:explorer.active_view=file"},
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
							{
								Type: uidesc.TypeShow,
								ID:   "explorer-file-blame-off-show",
								Bind: map[string]string{"when": "not:signal:explorer.file_blame_visible"},
								Children: []uidesc.DescNode{
									explorerHeaderButton("explorer-file-blame", "git-branch", "Show blame", "explorer.toggle_blame"),
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "explorer-file-blame-on-show",
								Bind: map[string]string{"when": "signal:explorer.file_blame_visible"},
								Children: []uidesc.DescNode{
									explorerHeaderButton("explorer-file-blame-hide", "git-branch", "Hide blame", "explorer.toggle_blame"),
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "explorer-file-edit-show",
								Bind: map[string]string{"when": "and:not:signal:explorer.file_editing|not:signal:explorer.file_blame_visible"},
								Children: []uidesc.DescNode{
									explorerHeaderButton("explorer-file-edit", "edit", "Edit file", "explorer.edit_file"),
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "explorer-file-saving-show",
								Bind: map[string]string{"when": "signal:explorer.file_editing"},
								Children: []uidesc.DescNode{
									explorerHeaderButton("explorer-file-save", "check", "Save file", "explorer.save_file"),
									explorerHeaderButton("explorer-file-cancel", "x", "Cancel edit", "explorer.cancel_edit"),
								},
							},
							explorerHeaderButton("explorer-file-reload", "refresh", "Reload file", "explorer.reload"),
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "explorer-edit-status-show",
						Bind: map[string]string{"when": "signal:explorer.edit_status"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "explorer-edit-status",
								Props: map[string]any{"text": "", "color": gitColorAccent, "fontSize": 11, "padding": []int{0, 10, 4, 10}},
								Bind:  map[string]string{"text": "signal:explorer.edit_status"},
							},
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
						Type: uidesc.TypeShow,
						ID:   "explorer-file-content-show",
						Bind: map[string]string{"when": "not:signal:explorer.file_blame_visible"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeCodeView,
								ID:   "explorer-file-content",
								Props: map[string]any{
									"text": "", "readOnly": true, "wrap": false, "lineNumbers": true,
									"label": "File content", "flex": 1, "minHeight": 0,
								},
								Bind: map[string]string{
									"text":        "signal:explorer.file_content",
									"readOnly":    "signal:explorer.file_read_only",
									"path":        "signal:explorer.file_path",
									"key":         "signal:explorer.file_path",
									"diffBase":    "signal:explorer.file_base",
									"diffEnabled": "signal:explorer.file_diff",
								},
							},
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "explorer-file-blame-show",
						Bind: map[string]string{"when": "signal:explorer.file_blame_visible"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeCodeView,
								ID:   "explorer-file-blame-content",
								Props: map[string]any{
									"text": "", "readOnly": true, "wrap": false, "lineNumbers": false,
									"label": "File blame", "flex": 1, "minHeight": 0,
								},
								Bind: map[string]string{
									"text": "signal:explorer.file_blame",
									"key":  "signal:explorer.file_path",
								},
							},
						},
					},
				},
			},
		},
	}
}

// ---------------------------------------------------------------------------
// Git panel state, signals and command plumbing
// ---------------------------------------------------------------------------

func (p *explorerPlugin) initGitSignals(api pluginapi.HostAPI) error {
	initial := map[string]any{
		"page":                  "overview",
		"overview_bg":           explorerSelectedBg,
		"overview_color":        explorerTabTextActive,
		"changes_bg":            "#202020",
		"changes_color":         explorerTabText,
		"flow_open":             false,
		"available":             false,
		"root":                  "",
		"branch":                "",
		"head":                  "",
		"upstream":              "",
		"sync":                  "",
		"summary":               "",
		"staged_changes":        []any{},
		"unstaged_changes":      []any{},
		"staged_tree":           []any{},
		"changed_tree":          []any{},
		"untracked_tree":        []any{},
		"untracked_changes":     []any{},
		"commits":               []any{},
		"branches":              []any{},
		"local_branches":        []any{},
		"remote_branches":       []any{},
		"local_branches_title":  "Local (0)",
		"remote_branches_title": "Remote (0)",
		"tags_title":            "Tags (0)",
		"tags":                  []any{},
		"stashes":               []any{},
		"repos":                 []any{},
		"multi_repo":            false,
		"remote_label":          "",
		"push_label":            "Push",
		"staged_title":          "Staged changes (0)",
		"unstaged_title":        "Changes (0)",
		"untracked_title":       "Untracked files (0)",
		"stashes_title":         "",
		"detail":                "none",
		"detail_title":          "",
		"detail_subtitle":       "",
		"detail_body":           "",
		"detail_files":          []any{},
		"detail_files_title":    "",
		"detail_hash":           "",
		"diff_mode":             "unified",
		"diff_title":            "",
		"diff_path":             "",
		"diff_unified":          "",
		"diff_before":           "",
		"diff_after":            "",
		"diff_has_base":         false,
		"diff_from_commit":      false,
		"diff_added":            "",
		"diff_deleted":          "",
		"message":               "",
		"amend":                 false,
		"amend_label":           "Amend",
		"amend_color":           explorerTextMuted,
		"commit_rules":          "",
		"search":                "",
		"search_path":           "",
		"search_author":         "",
		"new_branch":            "",
		"new_tag":               "",
		"new_tag_message":       "",
		"tag_target":            "HEAD",
		"stash_message":         "",
		"flow_kind":             "feature",
		"flow_kind_label":       "Feature",
		"flow_name":             "",
		"flow_tag":              "",
		"notice":                "",
		"notice_color":          explorerTextMuted,
		"busy":                  false,
		"confirm":               "",
		"confirm_label":         "",
		"marker_visible":        false,
		"marker_text":           "",
		"marker_color":          gitColorAdded,
		"marker_label":          "Open Git panel",
		"history_has_more":      false,
	}
	for name, initVal := range initial {
		sig, _, err := api.Signal("git."+name, initVal)
		if err != nil {
			return err
		}
		p.gitSignals[name] = sig
	}
	return nil
}

func (p *explorerPlugin) gsig(key string) pluginapi.Signal {
	return p.gitSignals[key]
}

func (p *explorerPlugin) gget(key string) any {
	if sig := p.gsig(key); sig != nil {
		return sig.Get()
	}
	return nil
}

func (p *explorerPlugin) gset(key string, value any) {
	if sig := p.gsig(key); sig != nil {
		sig.Set(value)
	}
}

func (p *explorerPlugin) gstr(key string) string {
	s, _ := p.gget(key).(string)
	return s
}

func (p *explorerPlugin) gbool(key string) bool {
	v, _ := p.gget(key).(bool)
	return v
}

func (p *explorerPlugin) gint(key string) int {
	return intFromAny(p.gget(key))
}

func (p *explorerPlugin) gsetStr(key, value string) {
	if p.gstr(key) != value {
		p.gset(key, value)
	}
}

func (p *explorerPlugin) gsetBool(key string, value bool) {
	if p.gbool(key) != value {
		p.gset(key, value)
	}
}

func (p *explorerPlugin) gsetChanged(key string, value any) {
	if fmt.Sprint(p.gget(key)) != fmt.Sprint(value) {
		p.gset(key, value)
	}
}

func (p *explorerPlugin) gsetRows(key string, rows []any) {
	sig := fmt.Sprint(rows)
	if p.gitRowSig[key] == sig {
		return
	}
	p.gitRowSig[key] = sig
	p.gset(key, rows)
}

func intFromAny(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float32:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

func intArg(args []any, index int) int {
	if index < 0 || index >= len(args) {
		return 0
	}
	return intFromAny(args[index])
}

func truncateGitText(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := s[:max]
	for i := 0; i < 3 && len(cut) > 0 && !utf8.ValidString(cut); i++ {
		cut = cut[:len(cut)-1]
	}
	return cut + "\n… truncated"
}

func gitTrimLines(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// gitSafePath reports whether a repository-relative path stays inside the work
// tree and never addresses .git internals.
func gitSafePath(path string) bool {
	if path == "" || strings.ContainsRune(path, 0) {
		return false
	}
	if filepath.IsAbs(path) || strings.HasPrefix(path, "/") {
		return false
	}
	clean := filepath.Clean(filepath.FromSlash(path))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return false
	}
	for _, seg := range strings.Split(filepath.ToSlash(clean), "/") {
		if strings.EqualFold(seg, ".git") {
			return false
		}
	}
	return true
}

func gitSafeRev(input string) bool {
	if input == "" || strings.HasPrefix(input, "-") {
		return false
	}
	if strings.Contains(input, "..") || strings.Contains(input, "@{") {
		return false
	}
	for _, r := range input {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '~', '^', ':', '?', '*', '[', '\\':
			return false
		}
	}
	return true
}

func gitSafeBranchName(name string) bool {
	if !gitSafeRev(name) {
		return false
	}
	if name == "." || name == "@" || strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.HasSuffix(name, ".") || strings.HasSuffix(name, ".lock") {
		return false
	}
	if strings.Contains(name, "//") {
		return false
	}
	return true
}

func gitSafeRemoteName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	first := true
	for _, r := range name {
		if first {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_') {
				return false
			}
			first = false
			continue
		}
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '/' || r == '-') {
			return false
		}
	}
	return true
}

func gitEscapePathspec(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '\\', '*', '?', '[', ']':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func gitScrubCredentials(text string) string {
	out := text
	search := 0
	for {
		if search >= len(out) {
			return out
		}
		rel := strings.Index(out[search:], "://")
		if rel < 0 {
			return out
		}
		idx := search + rel
		rest := out[idx+3:]
		end := strings.IndexAny(rest, " \t\r\n\"'")
		if end < 0 {
			end = len(rest)
		}
		at := strings.IndexByte(rest[:end], '@')
		if at < 0 {
			search = idx + 3
			continue
		}
		out = out[:idx+3] + "***@" + rest[at+1:]
		search = idx + 3 + 4
	}
}

func gitLastLine(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			return line
		}
	}
	return ""
}

func classifyGitFailure(res gitExec) string {
	combined := strings.ToLower(res.out + "\n" + res.err)
	raw := strings.TrimSpace(res.err)
	if raw == "" {
		raw = gitLastLine(res.out)
	}
	raw = gitScrubCredentials(raw)
	switch {
	case strings.Contains(combined, "conflict") || strings.Contains(combined, "needs merge"):
		return "Merge conflict. Resolve the conflict or abort the operation."
	case strings.Contains(combined, "index.lock") || strings.Contains(combined, "another git process"):
		return "Another git process is using this repository."
	case strings.Contains(combined, "nothing to commit") || strings.Contains(combined, "nothing added to commit") || strings.Contains(combined, "no changes added"):
		return "Nothing to commit."
	case strings.Contains(combined, "is not fully merged"):
		return "Branch is not fully merged."
	case strings.Contains(combined, "already exists"):
		return "A branch or tag with that name already exists."
	case strings.Contains(combined, "not possible to fast-forward") || strings.Contains(combined, "not a fast-forward") || strings.Contains(combined, "divergent branches"):
		return "Cannot fast-forward: branches diverged."
	case strings.Contains(combined, "would be overwritten") || strings.Contains(combined, "local changes") || strings.Contains(combined, "overwritten by merge"):
		return "Local changes would be overwritten. Commit or stash them first."
	case strings.Contains(combined, "[rejected]") || strings.Contains(combined, "failed to push some refs") || strings.Contains(combined, "fetch first") || strings.Contains(combined, "tip of your current branch is behind"):
		return "Push rejected: the remote has new commits. Fetch first."
	case strings.Contains(combined, "authentication failed") || strings.Contains(combined, "terminal prompts disabled") || strings.Contains(combined, "permission denied") || strings.Contains(combined, "could not read"):
		return "Authentication failed or remote unavailable."
	case strings.Contains(combined, "no such ref") || strings.Contains(combined, "not a valid object") || strings.Contains(combined, "unknown revision") || strings.Contains(combined, "not found") || strings.Contains(combined, "could not resolve") || strings.Contains(combined, "ambiguous argument"):
		return "Reference not found."
	case strings.Contains(combined, "no such remote") || strings.Contains(combined, "does not appear to be a git repository"):
		return "Remote or repository not found."
	case strings.Contains(combined, "already used by worktree") || strings.Contains(combined, "already checked out"):
		return "Branch is checked out in another worktree."
	}
	if raw != "" {
		return truncateGitText(raw, 300)
	}
	if res.err != "" {
		return truncateGitText(gitScrubCredentials(res.err), 300)
	}
	return "git exited with code " + strconv.Itoa(res.code)
}

// ---------------------------------------------------------------------------
// Git command execution helpers
// ---------------------------------------------------------------------------

type gitExec struct {
	code int
	out  string
	err  string
}

type gitSeqStep struct {
	args     []string
	preserve bool
	timeout  time.Duration
}

type gitSeq struct {
	root       string
	steps      []gitSeqStep
	results    []gitExec
	idx        int
	proc       pluginapi.ManagedProcess
	stopOnFail bool
	cancelled  bool
	onDone     func(results []gitExec, failed int)
}

func gitLiteralPathspecCommand(name string) bool {
	switch name {
	case "add", "commit", "checkout", "diff", "ls-files", "reset", "restore", "rm", "show", "update-index":
		return true
	}
	return false
}

func gitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "-c" || arg == "-C" {
			i++
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		return arg
	}
	return ""
}

func gitHasArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func gitEnvFor(args []string) []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"}
	sub := gitSubcommand(args)
	if sub != "" && gitHasArg(args, "--") && gitLiteralPathspecCommand(sub) {
		env = append(env, "GIT_LITERAL_PATHSPECS=1")
	}
	if sub == "log" || sub == "rev-list" {
		env = append(env, "GIT_LITERAL_PATHSPECS=0", "GIT_NOGLOB_PATHSPECS=0", "GIT_GLOB_PATHSPECS=0")
	}
	return env
}

// spawnGitCmd runs one git process and collects stdout/stderr. The callback is
// invoked from the host-managed process exit handler (already guard-serialized).
func (p *explorerPlugin) spawnGitCmd(root string, args []string, preserve bool, timeout time.Duration, done func(res gitExec)) (pluginapi.ManagedProcess, error) {
	lines := make([]string, 0, 64)
	errLines := make([]string, 0, 8)
	var timer *time.Timer
	var proc pluginapi.ManagedProcess
	spec := pluginapi.ProcessSpec{
		Command:            "git",
		Args:               args,
		CWD:                root,
		Env:                gitEnvFor(args),
		PreserveEmptyLines: preserve,
		OnLines: func(batch []string) {
			lines = append(lines, batch...)
		},
		OnStderrLines: func(batch []string) {
			errLines = append(errLines, batch...)
		},
		OnExit: func(code int, exitErr error) {
			if timer != nil {
				timer.Stop()
			}
			res := gitExec{code: code, out: gitTrimLines(lines), err: gitTrimLines(errLines)}
			if res.err == "" && exitErr != nil && code != 0 {
				res.err = exitErr.Error()
			}
			done(res)
		},
	}
	spawned, err := p.api.SpawnProcess(spec)
	if err != nil {
		return nil, err
	}
	proc = spawned
	if timeout > 0 {
		timer = time.AfterFunc(timeout, func() {
			if proc != nil {
				_ = proc.Close()
			}
		})
	}
	return proc, nil
}

func (p *explorerPlugin) cancelSeq(seq *gitSeq) {
	if seq == nil {
		return
	}
	seq.cancelled = true
	if seq.proc != nil {
		proc := seq.proc
		seq.proc = nil
		// Tear down the abandoned process off the control plane: Process.Close
		// waits out its terminate grace window, which must never block the
		// host's serialized plugin callbacks.
		go func() {
			_ = proc.Close()
		}()
	}
}

func (p *explorerPlugin) startSeq(seq *gitSeq) {
	seq.results = make([]gitExec, len(seq.steps))
	seq.idx = 0
	p.seqStep(seq)
}

func (p *explorerPlugin) seqStep(seq *gitSeq) {
	if seq.cancelled {
		return
	}
	if seq.idx >= len(seq.steps) {
		seq.proc = nil
		if seq.onDone != nil {
			seq.onDone(seq.results, -1)
		}
		return
	}
	i := seq.idx
	step := seq.steps[i]
	proc, err := p.spawnGitCmd(seq.root, step.args, step.preserve, step.timeout, func(res gitExec) {
		if seq.cancelled {
			return
		}
		seq.results[i] = res
		if res.code != 0 && seq.stopOnFail {
			seq.proc = nil
			if seq.onDone != nil {
				seq.onDone(seq.results, i)
			}
			return
		}
		seq.idx++
		p.seqStep(seq)
	})
	if err != nil {
		if seq.cancelled {
			return
		}
		res := gitExec{code: -1, err: err.Error()}
		seq.results[i] = res
		if seq.stopOnFail {
			seq.proc = nil
			if seq.onDone != nil {
				seq.onDone(seq.results, i)
			}
			return
		}
		seq.idx++
		p.seqStep(seq)
		return
	}
	seq.proc = proc
}

// ---------------------------------------------------------------------------
// Git panel state helpers
// ---------------------------------------------------------------------------

func (p *explorerPlugin) gitAvailable() bool {
	return p.gitRoot != "" || p.gbool("available")
}

func (p *explorerPlugin) gitTabActive() bool {
	open, _ := p.open.Get().(bool)
	view, _ := p.activeView.Get().(string)
	return open && view == "git"
}

func (p *explorerPlugin) workspaceGitRoot() string {
	if p.workspace == "" {
		return ""
	}
	dir := filepath.Clean(p.workspace)
	for i := 0; i < 64; i++ {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func (p *explorerPlugin) activeGitRoot() string {
	def := p.workspaceGitRoot()
	p.gitDefaultRoot = def
	if p.gitRepoChosen != "" {
		cand := filepath.Clean(p.gitRepoChosen)
		if info, err := os.Stat(cand); err == nil && info.IsDir() {
			if _, err := os.Stat(filepath.Join(cand, ".git")); err == nil {
				return cand
			}
		}
	}
	if def != "" {
		return def
	}
	// A workspace hub directory without its own repository falls back to the
	// first nested repository so the Git panel and repository switcher still
	// work from a multi-root workspace.
	if p.workspace == "" {
		return ""
	}
	entries, err := os.ReadDir(p.workspace)
	if err != nil {
		return ""
	}
	names := make([]string, 0, 8)
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == ".git" || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		full := filepath.Join(p.workspace, entry.Name())
		if _, err := os.Stat(filepath.Join(full, ".git")); err == nil {
			names = append(names, full)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return filepath.Clean(names[0])
}

func (p *explorerPlugin) setGitNotice(message, kind string) {
	color := explorerTextMuted
	switch kind {
	case "error":
		color = explorerDanger
	case "success":
		color = gitColorAdded
	case "info":
		color = gitColorAccent
	}
	p.gsetStr("notice", truncateGitText(message, 400))
	p.gsetStr("notice_color", color)
}

func (p *explorerPlugin) clearGitNotice() {
	p.gsetStr("notice", "")
	p.gsetStr("notice_color", explorerTextMuted)
}

func (p *explorerPlugin) setGitConfirm(message, label string, run func()) {
	p.pendingRun = run
	p.gsetStr("confirm", truncateGitText(message, 400))
	p.gsetStr("confirm_label", label)
}

func (p *explorerPlugin) clearGitConfirm() {
	p.pendingRun = nil
	p.gsetStr("confirm", "")
	p.gsetStr("confirm_label", "")
}

func (p *explorerPlugin) applyGitPageStyle() {
	if p.gstr("page") == "changes" {
		p.gsetStr("overview_bg", "#202020")
		p.gsetStr("overview_color", explorerTabText)
		p.gsetStr("changes_bg", explorerSelectedBg)
		p.gsetStr("changes_color", explorerTabTextActive)
		return
	}
	p.gsetStr("overview_bg", explorerSelectedBg)
	p.gsetStr("overview_color", explorerTabTextActive)
	p.gsetStr("changes_bg", "#202020")
	p.gsetStr("changes_color", explorerTabText)
}

func (p *explorerPlugin) resetGitPanel() {
	p.clearGitConfirm()
	p.gsetBool("flow_open", false)
	if p.gitListSeq != nil {
		p.cancelSeq(p.gitListSeq)
		p.gitListSeq = nil
	}
	if p.gitDiffSeq != nil {
		p.cancelSeq(p.gitDiffSeq)
		p.gitDiffSeq = nil
	}
	if p.gitTaskSeq != nil {
		p.cancelSeq(p.gitTaskSeq)
		p.gitTaskSeq = nil
	}
	p.gitTasks = nil
	p.gitTaskRunning = false
	p.gitListsLoaded = false
	p.gitBranches = nil
	p.gitTags = nil
	p.gitChanges = nil
	p.gitCommits = nil
	p.gitUnborn = false
	p.gitDetached = false
	p.gitDirty = false
	p.gitHasUpstream = false
	p.gitRemote = ""
	p.gitRemotes = nil
	p.gitRemoteURLs = map[string]string{}
	p.gitRoot = ""
	p.gitDefaultRoot = ""
	p.gitRowsReset()
	p.gsetBool("available", false)
	p.gsetStr("root", "")
	p.gsetStr("branch", "")
	p.gsetStr("head", "")
	p.gsetStr("upstream", "")
	p.gsetStr("sync", "")
	p.gsetStr("summary", "")
	p.gsetRows("staged_changes", []any{})
	p.gsetRows("unstaged_changes", []any{})
	p.gsetRows("staged_tree", []any{})
	p.gsetRows("changed_tree", []any{})
	p.gsetRows("untracked_tree", []any{})
	p.gsetRows("untracked_changes", []any{})
	p.gsetRows("commits", []any{})
	p.gsetRows("branches", []any{})
	p.gsetRows("local_branches", []any{})
	p.gsetRows("remote_branches", []any{})
	p.gsetStr("local_branches_title", "Local (0)")
	p.gsetStr("remote_branches_title", "Remote (0)")
	p.gsetStr("tags_title", "Tags (0)")
	p.gsetRows("tags", []any{})
	p.gsetRows("stashes", []any{})
	p.gsetRows("repos", []any{})
	p.gsetBool("multi_repo", false)
	p.gsetStr("remote_label", "")
	p.gsetStr("staged_title", "Staged changes (0)")
	p.gsetStr("unstaged_title", "Changes (0)")
	p.gsetStr("untracked_title", "Untracked files (0)")
	p.gsetStr("stashes_title", "")
	p.gsetStr("push_label", "Push")
	p.gsetStr("detail", "none")
	p.gsetStr("detail_title", "")
	p.gsetStr("detail_subtitle", "")
	p.gsetStr("detail_body", "")
	p.gsetRows("detail_files", []any{})
	p.gsetStr("detail_files_title", "")
	p.gsetStr("detail_hash", "")
	p.gsetStr("diff_mode", "unified")
	p.gsetStr("diff_title", "")
	p.gsetStr("diff_path", "")
	p.gsetStr("diff_unified", "")
	p.gsetStr("diff_before", "")
	p.gsetStr("diff_after", "")
	p.gsetBool("diff_has_base", false)
	p.gsetBool("diff_from_commit", false)
	p.gsetStr("diff_added", "")
	p.gsetStr("diff_deleted", "")
	p.gsetBool("history_has_more", false)
	p.gsetBool("busy", false)
	p.gsetStr("tag_target", "HEAD")
	p.gsetBool("marker_visible", false)
	p.gsetStr("marker_text", "")
	p.gsetStr("marker_label", "Open Git panel")
	p.gsetStr("marker_color", gitColorAdded)
}

func (p *explorerPlugin) gitRowsReset() {
	p.gitRowSig = map[string]string{}
}

func (p *explorerPlugin) clearGitPanelState() {
	if p.gitRoot == "" && !p.gbool("available") && p.gitListsLoaded {
		return
	}
	if p.gitListSeq != nil {
		p.cancelSeq(p.gitListSeq)
		p.gitListSeq = nil
	}
	if p.gitDiffSeq != nil {
		p.cancelSeq(p.gitDiffSeq)
		p.gitDiffSeq = nil
	}
	p.gitRoot = ""
	p.gitListsLoaded = false
	p.gitBranches = nil
	p.gitTags = nil
	p.gitChanges = nil
	p.gitCommits = nil
	p.gitUnborn = false
	p.gitDetached = false
	p.gitDirty = false
	p.gitHasUpstream = false
	p.gsetBool("available", false)
	p.gsetStr("root", "")
	p.gsetStr("branch", "")
	p.gsetStr("head", "")
	p.gsetStr("upstream", "")
	p.gsetStr("sync", "")
	p.gsetStr("summary", "")
	p.gsetRows("staged_changes", []any{})
	p.gsetRows("unstaged_changes", []any{})
	p.gsetRows("staged_tree", []any{})
	p.gsetRows("changed_tree", []any{})
	p.gsetRows("untracked_tree", []any{})
	p.gsetRows("untracked_changes", []any{})
	p.gsetRows("commits", []any{})
	p.gsetRows("branches", []any{})
	p.gsetRows("local_branches", []any{})
	p.gsetRows("remote_branches", []any{})
	p.gsetStr("local_branches_title", "Local (0)")
	p.gsetStr("remote_branches_title", "Remote (0)")
	p.gsetStr("tags_title", "Tags (0)")
	p.gsetRows("tags", []any{})
	p.gsetRows("stashes", []any{})
	p.gsetRows("repos", []any{})
	p.gsetBool("multi_repo", false)
	p.gsetStr("staged_title", "Staged changes (0)")
	p.gsetStr("unstaged_title", "Changes (0)")
	p.gsetStr("untracked_title", "Untracked files (0)")
	p.gsetStr("stashes_title", "")
	p.gsetStr("remote_label", "")
	p.gsetStr("push_label", "Push")
	p.gsetBool("marker_visible", false)
	p.gsetStr("marker_text", "")
	p.gsetStr("detail", "none")
	p.updateTabs()
}

func pBool(v any) bool {
	b, _ := v.(bool)
	return b
}

// ---------------------------------------------------------------------------
// File editing (adopted from dsh-git-panel file browser)
// ---------------------------------------------------------------------------

func (p *explorerPlugin) registerEditCommands(api pluginapi.HostAPI) {
	api.Command("explorer.edit_file", func(ctx context.Context, args []any) (any, error) {
		if p.activeFile == "" || !p.fileEditable || p.fileTruncated {
			p.editStatus.Set("This file cannot be edited")
			return nil, nil
		}
		p.editing = true
		p.fileEditing.Set(true)
		p.fileReadOnly.Set(false)
		p.editStatus.Set("Editing — save to write changes")
		return nil, nil
	})
	api.Command("explorer.save_file", func(ctx context.Context, args []any) (any, error) {
		if !p.editing || p.activeFile == "" {
			return nil, nil
		}
		content, _ := p.fileContent.Get().(string)
		if len(content) > gitEditMaxBytes {
			p.editStatus.Set("File is too large to save")
			return nil, nil
		}
		if !utf8.ValidString(content) {
			p.editStatus.Set("File is not valid UTF-8")
			return nil, nil
		}
		target := filepath.Clean(p.activeFile)
		mode := os.FileMode(0o644)
		if info, err := os.Stat(target); err == nil {
			mode = info.Mode().Perm()
		}
		tmp := target + ".loomos-save.tmp"
		if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
			p.editStatus.Set("Save failed: " + err.Error())
			return nil, nil
		}
		if err := os.Rename(tmp, target); err != nil {
			_ = os.Remove(tmp)
			p.editStatus.Set("Save failed: " + err.Error())
			return nil, nil
		}
		if info, err := os.Stat(target); err == nil {
			p.fileStamp = fileStampOf(info)
		}
		p.editing = false
		p.fileEditing.Set(false)
		p.fileReadOnly.Set(true)
		p.editStatus.Set("Saved")
		p.loadActiveFile()
		p.requestGitStatus()
		return nil, nil
	})
	api.Command("explorer.cancel_edit", func(ctx context.Context, args []any) (any, error) {
		if !p.editing {
			return nil, nil
		}
		p.resetEditState()
		p.loadActiveFile()
		return nil, nil
	})
	api.Command("explorer.toggle_blame", func(ctx context.Context, args []any) (any, error) {
		if p.activeFile == "" {
			return nil, nil
		}
		visible, _ := p.fileBlameOn.Get().(bool)
		if visible {
			p.fileBlameOn.Set(false)
			p.cancelFileBlame()
			return nil, nil
		}
		p.fileBlameOn.Set(true)
		p.requestFileBlame(p.activeFile)
		return nil, nil
	})
}

func (p *explorerPlugin) cancelFileBlame() {
	p.blameGen++
	if p.blameProc != nil {
		proc := p.blameProc
		p.blameProc = nil
		go func() {
			_ = proc.Close()
		}()
	}
}

func (p *explorerPlugin) requestFileBlame(path string) {
	p.cancelFileBlame()
	gen := p.blameGen
	root := p.workspaceGitRoot()
	if root == "" {
		p.fileBlame.Set("Not a Git repository.")
		return
	}
	rel, err := filepath.Rel(root, filepath.Clean(path))
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		p.fileBlame.Set("File is outside the repository.")
		return
	}
	relSlash := filepath.ToSlash(rel)
	if !gitSafePath(relSlash) {
		p.fileBlame.Set("Unable to load blame for this file.")
		return
	}
	p.fileBlame.Set("Loading blame…")
	proc, spawnErr := p.spawnGitCmd(root, []string{"-c", "core.quotePath=false", "blame", "--line-porcelain", "HEAD", "--", relSlash}, false, gitLocalTimeout, func(res gitExec) {
		if gen != p.blameGen {
			return
		}
		p.blameProc = nil
		if res.code != 0 {
			p.fileBlame.Set("Unable to load blame: " + classifyGitFailure(res))
			return
		}
		if p.activeFile != path {
			return
		}
		p.fileBlame.Set(parseGitBlame(res.out))
	})
	if spawnErr != nil {
		p.fileBlame.Set("Unable to load blame.")
		return
	}
	p.blameProc = proc
}

func clipRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max])
}

func parseGitBlame(out string) string {
	lines := strings.Split(out, "\n")
	result := make([]string, 0, 128)
	sha, author, date := "", "", ""
	for _, line := range lines {
		if strings.HasPrefix(line, "\t") {
			content := strings.TrimPrefix(line, "\t")
			short := sha
			if len(short) > 7 {
				short = short[:7]
			}
			annotation := short + " " + clipRunes(author, 14) + " " + date
			result = append(result, annotation+" | "+content)
			if len(result) >= 4000 {
				result = append(result, "… blame truncated")
				break
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 4 && len(fields[0]) >= 7 && isHexString(fields[0]) {
			sha = fields[0]
			author = ""
			date = ""
			continue
		}
		if strings.HasPrefix(line, "author ") {
			author = strings.TrimPrefix(line, "author ")
		} else if strings.HasPrefix(line, "author-time ") {
			if ts, err := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "author-time ")), 10, 64); err == nil {
				date = time.Unix(ts, 0).Format("2006-01-02")
			}
		}
	}
	if len(result) == 0 {
		return "No blame information available."
	}
	return strings.Join(result, "\n") + "\n"
}

func (p *explorerPlugin) resetEditState() {
	p.editing = false
	p.fileEditing.Set(false)
	p.fileReadOnly.Set(true)
	p.editStatus.Set("")
}

// ---------------------------------------------------------------------------
// Git status parsing and panel snapshot
// ---------------------------------------------------------------------------

type gitHeadInfo struct {
	Branch      string
	Upstream    string
	Ahead       int
	Behind      int
	Unborn      bool
	Detached    bool
	HasUpstream bool
}

type gitChangeEntry struct {
	Path    string
	OldPath string
	Status  string
	Staged  bool
	IsDir   bool
}

type gitBranchInfo struct {
	Name     string
	Ref      string
	Kind     string
	Upstream string
	Track    string
	Remote   string
	Branch   string
	Short    string
	Current  bool
}

type gitTagInfo struct {
	Name  string
	Ref   string
	Short string
}

type gitCommitInfo struct {
	Hash    string
	Short   string
	Subject string
	Author  string
	Date    string
	Refs    string
	Graph   string
	Parents []string
}

type gitWorktreeInfo struct {
	Path   string
	Branch string
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return false
		}
	}
	return true
}

func isHexSearch(s string) bool {
	if len(s) < 7 || len(s) > 64 || !isHexString(s) {
		return false
	}
	return true
}

func parseTrackCount(track, key string) int {
	idx := strings.Index(track, key)
	if idx < 0 {
		return 0
	}
	rest := track[idx+len(key):]
	num := ""
	for _, r := range rest {
		if r >= '0' && r <= '9' {
			num += string(r)
		} else {
			break
		}
	}
	n, _ := strconv.Atoi(num)
	return n
}

func parseGitStatusHeader(line string) gitHeadInfo {
	h := gitHeadInfo{}
	s := strings.TrimSpace(strings.TrimPrefix(line, "## "))
	if strings.HasPrefix(s, "No commits yet on ") {
		h.Unborn = true
		h.Branch = strings.TrimPrefix(s, "No commits yet on ")
		return h
	}
	if strings.HasPrefix(s, "Initial commit on ") {
		h.Unborn = true
		h.Branch = strings.TrimPrefix(s, "Initial commit on ")
		return h
	}
	if strings.HasPrefix(s, "HEAD (no branch)") || s == "HEAD" {
		h.Detached = true
		h.Branch = "HEAD (detached)"
		return h
	}
	track := ""
	if idx := strings.Index(s, " ["); idx >= 0 {
		track = strings.TrimSpace(s[idx+1:])
		track = strings.TrimSuffix(track, "]")
		s = strings.TrimSpace(s[:idx])
	}
	if idx := strings.Index(s, "..."); idx >= 0 {
		h.Branch = s[:idx]
		h.Upstream = s[idx+3:]
		h.HasUpstream = h.Upstream != "" && !strings.Contains(track, "gone")
	} else {
		h.Branch = s
	}
	if strings.Contains(track, "gone") {
		h.HasUpstream = false
	}
	h.Ahead = parseTrackCount(track, "ahead ")
	h.Behind = parseTrackCount(track, "behind ")
	return h
}

func gitStatusChar(ch byte) string {
	switch ch {
	case 'A':
		return "added"
	case 'M':
		return "modified"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "added"
	case 'T':
		return "typechange"
	case 'U':
		return "conflict"
	case '?':
		return "untracked"
	}
	return "modified"
}

func gitStatusGlyph(status string) string {
	switch status {
	case "added":
		return "A"
	case "modified":
		return "M"
	case "deleted":
		return "D"
	case "renamed":
		return "R"
	case "typechange":
		return "T"
	case "conflict":
		return "U"
	case "untracked":
		return "U"
	}
	return "?"
}

func gitStatusColor(status string) string {
	switch status {
	case "added":
		return gitColorAdded
	case "modified", "renamed", "typechange":
		return gitColorModified
	case "deleted":
		return gitColorDeleted
	case "conflict":
		return gitColorConflict
	case "untracked":
		return gitColorUntracked
	}
	return explorerText
}

func parseGitStatusEntries(lines []string) (gitHeadInfo, []gitChangeEntry, map[string]string) {
	hdr := gitHeadInfo{}
	entries := make([]gitChangeEntry, 0, 16)
	byPath := map[string]string{}
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			hdr = parseGitStatusHeader(line)
			continue
		}
		if len(line) < 4 || line[2] != ' ' {
			continue
		}
		x, y := line[0], line[1]
		if x == '!' && y == '!' {
			continue
		}
		raw := line[3:]
		rel := parsePorcelainPath(raw)
		kind := gitStatusKind(line[:2])
		if kind != "" && rel != "" {
			byPath[rel] = kind
		}
		if x == '?' && y == '?' {
			entries = append(entries, gitChangeEntry{Path: rel, Status: "untracked", IsDir: strings.HasSuffix(raw, "/")})
			continue
		}
		if x == 'U' || y == 'U' || (x == 'A' && y == 'A') || (x == 'D' && y == 'D') {
			entries = append(entries, gitChangeEntry{Path: rel, Status: "conflict"})
			continue
		}
		if rel == "" {
			continue
		}
		oldPath := ""
		if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
			if idx := strings.Index(raw, " -> "); idx >= 0 {
				oldPath = parsePorcelainPath(raw[:idx])
			}
		}
		if x != ' ' && x != '?' {
			entries = append(entries, gitChangeEntry{Path: rel, OldPath: oldPath, Status: gitStatusChar(x), Staged: true})
		}
		if y != ' ' && y != '?' {
			entries = append(entries, gitChangeEntry{Path: rel, OldPath: oldPath, Status: gitStatusChar(y), Staged: false})
		}
	}
	return hdr, entries, byPath
}

func (p *explorerPlugin) applyGitStatus(root, out string) {
	lines := strings.Split(out, "\n")
	hdr, entries, relPath := parseGitStatusEntries(lines)
	byPath := map[string]string{}
	for rel, kind := range relPath {
		byPath[filepath.Clean(filepath.Join(root, filepath.FromSlash(rel)))] = kind
	}
	byDir := map[string]string{}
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
	head := gitHeadFingerprint(root)
	headChanged := head != p.gitHead
	statusChanged := !p.gitEnabled || !sameStatusMap(p.statusByPath, byPath) || !sameStatusMap(p.statusByDir, byDir)
	prevDirty := p.gitDirty
	prevBranch := p.gstr("branch")
	activeClean := ""
	if p.activeFile != "" {
		activeClean = filepath.Clean(p.activeFile)
	}
	activeStatusChanged := activeClean != "" && p.statusByPath[activeClean] != byPath[activeClean]
	p.statusByPath = byPath
	p.statusByDir = byDir
	p.gitEnabled = true
	p.gitHead = head

	p.gitRoot = root
	p.gitChanges = entries
	p.gitUnborn = hdr.Unborn
	p.gitDetached = hdr.Detached
	p.gitHasUpstream = hdr.HasUpstream
	p.gitDirty = len(entries) > 0

	headShort := ""
	if !hdr.Unborn {
		if idx := strings.Index(head, "|"); idx >= 0 {
			resolved := head[idx+1:]
			if len(resolved) >= 7 && isHexString(resolved) {
				headShort = resolved[:7]
			}
		}
	}
	branch := hdr.Branch
	if branch == "" {
		branch = "HEAD"
	}
	if hdr.Detached || strings.HasPrefix(branch, "HEAD (no branch)") {
		branch = "HEAD (detached)"
	}
	stagedCount, modifiedCount, untrackedCount, conflictCount := 0, 0, 0, 0
	for _, c := range entries {
		switch {
		case c.Status == "conflict":
			conflictCount++
		case c.Status == "untracked":
			untrackedCount++
		case c.Staged:
			stagedCount++
		default:
			modifiedCount++
		}
	}
	parts := make([]string, 0, 4)
	if conflictCount > 0 {
		parts = append(parts, fmt.Sprintf("%d conflict", conflictCount))
	}
	if stagedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d staged", stagedCount))
	}
	if modifiedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d changed", modifiedCount))
	}
	if untrackedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d untracked", untrackedCount))
	}
	summary := "Working tree clean"
	if len(parts) > 0 {
		summary = fmt.Sprintf("%d files · %s", len(relPath), strings.Join(parts, " · "))
	}
	sync := "No upstream"
	if hdr.HasUpstream {
		if hdr.Ahead == 0 && hdr.Behind == 0 {
			sync = "In sync"
		} else {
			syncParts := make([]string, 0, 2)
			if hdr.Ahead > 0 {
				syncParts = append(syncParts, fmt.Sprintf("Ahead %d", hdr.Ahead))
			}
			if hdr.Behind > 0 {
				syncParts = append(syncParts, fmt.Sprintf("Behind %d", hdr.Behind))
			}
			sync = strings.Join(syncParts, ", ")
		}
	} else if hdr.Detached {
		sync = "Detached HEAD"
	}

	p.gsetBool("available", true)
	p.gsetStr("root", root)
	p.gsetStr("branch", branch)
	p.gsetStr("head", headShort)
	p.gsetStr("upstream", hdr.Upstream)
	p.gsetStr("sync", sync)
	p.gsetStr("summary", summary)
	stagedRows := p.buildChangeRows(entries, true)
	unstagedRows := p.buildChangeRows(entries, false)
	changedRows := make([]any, 0, len(unstagedRows))
	untrackedRows := make([]any, 0, len(unstagedRows))
	for _, raw := range unstagedRows {
		row, _ := raw.(map[string]any)
		status, _ := row["status"].(string)
		if status == "untracked" {
			untrackedRows = append(untrackedRows, raw)
		} else {
			changedRows = append(changedRows, raw)
		}
	}
	p.gsetRows("staged_changes", stagedRows)
	p.gsetRows("unstaged_changes", unstagedRows)
	p.gsetRows("staged_tree", groupChangeRows(stagedRows))
	p.gsetRows("changed_tree", groupChangeRows(changedRows))
	p.gsetRows("untracked_tree", groupChangeRows(untrackedRows))
	p.gsetRows("untracked_changes", untrackedRows)
	p.gsetStr("staged_title", fmt.Sprintf("Staged changes (%d)", len(stagedRows)))
	p.gsetStr("unstaged_title", fmt.Sprintf("Changes (%d)", len(changedRows)))
	p.gsetStr("untracked_title", fmt.Sprintf("Untracked files (%d)", len(untrackedRows)))
	pushLabel := "Push"
	if !hdr.HasUpstream && p.gitRemote != "" {
		pushLabel = "Publish branch"
	}
	p.gsetStr("push_label", pushLabel)

	if root == p.gitDefaultRoot {
		p.updateGitMarker(root, branch, headShort, p.gitDirty)
	}

	if statusChanged || prevDirty != p.gitDirty || prevBranch != branch {
		p.rebuildRows()
		p.refreshFileColor()
		p.updateTabs()
	}
	if activeClean != "" && !p.editing && root == p.gitDefaultRoot && (headChanged || activeStatusChanged) {
		p.loadActiveFile()
	}
	if p.gitTabActive() || headChanged || !p.gitListsLoaded {
		p.requestGitLists()
	}
}

func (p *explorerPlugin) updateGitMarker(root, branch, headShort string, dirty bool) {
	info, err := os.Stat(filepath.Join(root, ".git"))
	linked := err == nil && !info.IsDir()
	repoName := filepath.Base(root)
	text := ""
	if linked {
		text = branch + " (worktree)"
	} else if branch == "HEAD (detached)" {
		tag := "detached"
		if headShort != "" {
			tag += " " + headShort
		}
		text = repoName + " (" + tag + ")"
	} else {
		text = repoName + " (" + branch + ")"
	}
	color := gitColorAdded
	if dirty {
		color = gitColorModified
	}
	p.gsetBool("marker_visible", true)
	p.gsetStr("marker_text", text)
	p.gsetStr("marker_color", color)
	p.gsetStr("marker_label", "Open Git panel")
}

func changeRowColor(e gitChangeEntry) string {
	if e.Staged || e.Status == "untracked" {
		return gitColorAdded
	}
	return gitStatusColor(e.Status)
}

func (p *explorerPlugin) buildChangeRows(entries []gitChangeEntry, wantStaged bool) []any {
	filtered := make([]gitChangeEntry, 0, len(entries))
	for _, e := range entries {
		if e.Staged == wantStaged {
			filtered = append(filtered, e)
		}
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		pi := strings.ToLower(filtered[i].Path)
		pj := strings.ToLower(filtered[j].Path)
		if pi != pj {
			return pi < pj
		}
		return filtered[i].Path < filtered[j].Path
	})
	rows := make([]any, 0, len(filtered))
	for _, e := range filtered {
		side := "unstaged"
		if e.Staged {
			side = "staged"
		}
		discardLabel := ""
		if !e.Staged && e.Status != "conflict" {
			discardLabel = "Discard " + e.Path
		}
		row := map[string]any{
			"path":          e.Path,
			"old_path":      e.OldPath,
			"status":        e.Status,
			"staged":        e.Staged,
			"status_code":   gitStatusGlyph(e.Status),
			"color":         changeRowColor(e),
			"label":         gitStatusGlyph(e.Status) + " " + e.Path,
			"open_label":    "Open change " + e.Path + " (" + side + ")",
			"stage_label":   "Stage " + e.Path,
			"unstage_label": "Unstage " + e.Path,
			"stage_text":    "Stage",
			"unstage_text":  "Unstage",
			"discard_label": discardLabel,
			"discard_text":  "Discard",
			"open_text":     e.Path,
			"file_name":     gitTreeBase(e.Path),
			"is_file":       true,
			"is_folder":     false,
			"can_stage":     !e.Staged,
			"can_unstage":   e.Staged,
			"can_discard":   discardLabel != "",
		}
		rows = append(rows, row)
	}
	return rows
}

func gitTreeBase(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[idx+1:]
	}
	return p
}

func gitTreeDir(p string) string {
	if idx := strings.LastIndex(p, "/"); idx >= 0 {
		return p[:idx]
	}
	return ""
}

// groupChangeRows turns a flat change-row list into a folder-grouped tree:
// files are grouped under their containing directory with a folder header row
// that mirrors the dsh-git-panel change list.
func groupChangeRows(rows []any) []any {
	if len(rows) == 0 {
		return []any{}
	}
	dirs := make([]string, 0, len(rows))
	bases := make([]string, 0, len(rows))
	rowMaps := make([]map[string]any, 0, len(rows))
	for _, raw := range rows {
		row, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		p, _ := row["path"].(string)
		if p == "" {
			continue
		}
		dirs = append(dirs, gitTreeDir(p))
		bases = append(bases, gitTreeBase(p))
		rowMaps = append(rowMaps, row)
	}
	order := make([]int, len(rowMaps))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if dirs[a] != dirs[b] {
			return strings.ToLower(dirs[a]) < strings.ToLower(dirs[b])
		}
		return strings.ToLower(bases[a]) < strings.ToLower(bases[b])
	})
	out := make([]any, 0, len(rowMaps)+4)
	lastDir := "\x00"
	for i := 0; i < len(order); {
		dir := dirs[order[i]]
		j := i
		for j < len(order) && dirs[order[j]] == dir {
			j++
		}
		if dir != "" && dir != lastDir {
			out = append(out, map[string]any{
				"is_folder":    true,
				"is_file":      false,
				"folder_label": dir,
				"folder_count": strconv.Itoa(j - i),
				"path":         "",
				"label":        "Folder " + dir,
			})
			lastDir = dir
		}
		if dir == "" {
			lastDir = ""
		}
		for k := i; k < j; k++ {
			idx := order[k]
			rowMaps[idx]["file_name"] = bases[idx]
			out = append(out, rowMaps[idx])
		}
		i = j
	}
	return out
}

// ---------------------------------------------------------------------------
// Git lists: commits, branches, tags, stashes, remotes, repositories
// ---------------------------------------------------------------------------

func splitRemoteRef(ref string, remotes []string) (string, string) {
	prefix := "refs/remotes/"
	if !strings.HasPrefix(ref, prefix) {
		return "", ""
	}
	rest := strings.TrimPrefix(ref, prefix)
	best := ""
	for _, remote := range remotes {
		if remote == "" {
			continue
		}
		if strings.HasPrefix(rest, remote+"/") && len(remote) > len(best) {
			best = remote
		}
	}
	if best == "" {
		return "", ""
	}
	branch := strings.TrimPrefix(rest, best+"/")
	if branch == "" || !gitSafeBranchName(branch) {
		return "", ""
	}
	return best, branch
}

func shortenDecoration(decoration string) string {
	parts := strings.Split(decoration, ",")
	out := make([]string, 0, len(parts))
	for _, raw := range parts {
		token := strings.TrimSpace(raw)
		if token == "" {
			continue
		}
		token = strings.TrimPrefix(token, "HEAD -> ")
		token = strings.TrimPrefix(token, "refs/heads/")
		token = strings.TrimPrefix(token, "refs/remotes/")
		token = strings.TrimPrefix(token, "refs/tags/")
		token = strings.TrimPrefix(token, "tag: ")
		if token == "HEAD" {
			continue
		}
		out = append(out, token)
	}
	return strings.Join(out, ", ")
}

func parseCommitLines(out string) []gitCommitInfo {
	commits := make([]gitCommitInfo, 0, 64)
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "", 7)
		if len(parts) < 7 || parts[0] == "" {
			continue
		}
		parents := make([]string, 0, 2)
		if strings.TrimSpace(parts[2]) != "" {
			parents = strings.Fields(parts[2])
		}
		date := parts[4]
		if len(date) >= 10 {
			date = date[:10]
		}
		commits = append(commits, gitCommitInfo{
			Hash:    parts[0],
			Short:   parts[1],
			Subject: parts[6],
			Author:  parts[3],
			Date:    date,
			Refs:    shortenDecoration(parts[5]),
			Parents: parents,
		})
	}
	return commits
}

func buildCommitGraph(commits []gitCommitInfo) []string {
	lanes := make([]string, 0, 8)
	prefixes := make([]string, len(commits))
	for i := range commits {
		c := commits[i]
		lane := -1
		for j, h := range lanes {
			if h == c.Hash {
				lane = j
				break
			}
		}
		if lane < 0 {
			lane = len(lanes)
			lanes = append(lanes, c.Hash)
		}
		width := len(lanes)
		var b strings.Builder
		for j := 0; j < width; j++ {
			if j > 0 {
				b.WriteString(" ")
			}
			if j == lane {
				b.WriteString("*")
			} else if lanes[j] != "" {
				b.WriteString("|")
			} else {
				b.WriteString(" ")
			}
		}
		prefixes[i] = b.String()
		if len(c.Parents) > 0 {
			lanes[lane] = c.Parents[0]
		} else {
			lanes[lane] = ""
		}
		if len(c.Parents) > 1 {
			for _, par := range c.Parents[1:] {
				exists := false
				for _, h := range lanes {
					if h == par {
						exists = true
						break
					}
				}
				if exists {
					continue
				}
				placed := false
				for j := range lanes {
					if lanes[j] == "" {
						lanes[j] = par
						placed = true
						break
					}
				}
				if !placed {
					lanes = append(lanes, par)
				}
			}
		}
		for len(lanes) > 0 && lanes[len(lanes)-1] == "" {
			lanes = lanes[:len(lanes)-1]
		}
	}
	return prefixes
}

func (p *explorerPlugin) buildLogArgs() []string {
	limit := p.gitLogLimit
	if limit <= 0 {
		limit = gitDefaultLogLimit
	}
	search := strings.TrimSpace(p.gstr("search"))
	author := strings.TrimSpace(p.gstr("search_author"))
	pathSearch := strings.TrimSpace(p.gstr("search_path"))
	args := []string{"-c", "core.quotePath=false", "log", "--topo-order", "--no-color", "-n", strconv.Itoa(limit),
		"--format=%H%x1f%h%x1f%P%x1f%an%x1f%aI%x1f%D%x1f%s"}
	hexSearch := search != "" && isHexSearch(search)
	if search != "" && !hexSearch {
		args = append(args, "--fixed-strings", "-i", "--grep="+search)
	}
	if author != "" {
		args = append(args, "--author="+author)
	}
	if hexSearch {
		args = append(args, search)
	} else {
		args = append(args, "--branches", "--remotes", "--tags", "HEAD")
		if pathSearch != "" {
			args = append(args, "--", gitEscapePathspec(pathSearch))
		}
	}
	return args
}

func (p *explorerPlugin) requestGitLists() {
	root := p.activeGitRoot()
	if root == "" {
		return
	}
	if p.gitListSeq != nil {
		p.cancelSeq(p.gitListSeq)
		p.gitListSeq = nil
	}
	steps := []gitSeqStep{
		{args: p.buildLogArgs(), timeout: gitLocalTimeout},
		{args: []string{"for-each-ref", "--format=%(refname)%09%(refname:short)%09%(HEAD)%09%(objectname:short)%09%(upstream:short)%09%(upstream:track)%09%(symref)%09%(subject)", "refs/heads", "refs/remotes", "refs/tags"}, timeout: gitLocalTimeout},
		{args: []string{"stash", "list", "--format=%gd%x1f%H%x1f%gs%x1f%cr"}, timeout: gitLocalTimeout},
		{args: []string{"remote", "-v"}, timeout: gitLocalTimeout},
		{args: []string{"worktree", "list", "--porcelain"}, timeout: gitLocalTimeout},
	}
	seq := &gitSeq{root: root, steps: steps, stopOnFail: false}
	seq.onDone = func(results []gitExec, failed int) {
		if seq.cancelled {
			return
		}
		if p.gitListSeq == seq {
			p.gitListSeq = nil
		}
		p.applyGitLists(root, results)
	}
	p.gitListSeq = seq
	p.startSeq(seq)
}

func parseRemoteList(out string) ([]string, map[string]string) {
	names := make([]string, 0, 2)
	urls := map[string]string{}
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := fields[0]
		url := fields[1]
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		if strings.HasSuffix(line, "(fetch)") && urls[name] == "" {
			urls[name] = url
		}
	}
	return names, urls
}

func parseWorktreeList(out string) []gitWorktreeInfo {
	worktrees := make([]gitWorktreeInfo, 0, 4)
	current := gitWorktreeInfo{}
	has := false
	flush := func() {
		if has && current.Path != "" {
			worktrees = append(worktrees, current)
		}
		current = gitWorktreeInfo{}
		has = false
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "worktree ") {
			flush()
			current.Path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			has = true
		} else if strings.HasPrefix(line, "branch ") {
			current.Branch = strings.TrimPrefix(strings.TrimSpace(strings.TrimPrefix(line, "branch ")), "refs/heads/")
		}
	}
	flush()
	return worktrees
}

func (p *explorerPlugin) buildRepoRows(defaultRoot string, worktrees []gitWorktreeInfo) []any {
	rows := make([]any, 0, 6)
	seen := map[string]bool{}
	branches := map[string]string{}
	add := func(path, branch string) {
		path = filepath.Clean(path)
		if path == "" || path == "." || seen[path] {
			return
		}
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			return
		}
		seen[path] = true
		if branch != "" {
			branches[path] = branch
		}
	}
	add(defaultRoot, "")
	for _, wt := range worktrees {
		add(wt.Path, wt.Branch)
	}
	if p.workspace != "" {
		if entries, err := os.ReadDir(p.workspace); err == nil {
			count := 0
			for _, entry := range entries {
				if count >= 24 {
					break
				}
				if !entry.IsDir() || entry.Name() == ".git" || strings.HasPrefix(entry.Name(), ".") {
					continue
				}
				full := filepath.Join(p.workspace, entry.Name())
				if _, err := os.Stat(filepath.Join(full, ".git")); err != nil {
					continue
				}
				add(full, "")
				count++
			}
		}
	}
	currentRoot := p.activeGitRoot()
	for _, path := range sortedRepoPaths(seen) {
		name := filepath.Base(path)
		branch := branches[path]
		label := name
		if branch != "" {
			label = name + " · " + branch
		}
		if path == currentRoot {
			label = label + " (current)"
		}
		color := explorerText
		if path == currentRoot {
			color = gitColorAccent
		}
		rows = append(rows, map[string]any{
			"path":         path,
			"name":         name,
			"label":        label,
			"color":        color,
			"switch_label": "Switch repository " + name,
		})
	}
	return rows
}

func sortedRepoPaths(seen map[string]bool) []string {
	paths := make([]string, 0, len(seen))
	for path := range seen {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

func (p *explorerPlugin) applyGitLists(root string, results []gitExec) {
	if root != p.activeGitRoot() {
		return
	}
	logRes := gitExec{}
	refsRes := gitExec{}
	stashRes := gitExec{}
	remoteRes := gitExec{}
	worktreeRes := gitExec{}
	if len(results) > 0 {
		logRes = results[0]
	}
	if len(results) > 1 {
		refsRes = results[1]
	}
	if len(results) > 2 {
		stashRes = results[2]
	}
	if len(results) > 3 {
		remoteRes = results[3]
	}
	if len(results) > 4 {
		worktreeRes = results[4]
	}
	p.gitRemotes, p.gitRemoteURLs = parseRemoteList(remoteRes.out)
	p.gitRemote = ""
	if len(p.gitRemotes) > 0 {
		p.gitRemote = p.gitRemotes[0]
		for _, name := range p.gitRemotes {
			if name == "origin" {
				p.gitRemote = name
				break
			}
		}
	}
	remoteLabel := "No remote"
	if p.gitRemote != "" {
		url := p.gitRemoteURLs[p.gitRemote]
		remoteLabel = p.gitRemote
		if url != "" {
			remoteLabel = p.gitRemote + " · " + url
		}
	}
	p.gsetStr("remote_label", truncateGitText(remoteLabel, 120))
	pushLabel := p.gstr("push_label")
	if p.gitHasUpstream {
		pushLabel = "Push"
	} else if p.gitRemote != "" {
		pushLabel = "Publish branch"
	}
	p.gsetStr("push_label", pushLabel)

	// Commits
	commits := []gitCommitInfo{}
	if logRes.code == 0 {
		commits = parseCommitLines(logRes.out)
	}
	prefixes := buildCommitGraph(commits)
	commitRows := make([]any, 0, len(commits))
	for i := range commits {
		c := commits[i]
		c.Graph = prefixes[i]
		commits[i] = c
		label := "Commit " + c.Short + " " + c.Subject
		commitRows = append(commitRows, map[string]any{
			"hash":    c.Hash,
			"short":   c.Short,
			"subject": c.Subject,
			"author":  c.Author,
			"date":    c.Date,
			"refs":    c.Refs,
			"graph":   c.Graph,
			"label":   label,
		})
	}
	p.gitCommits = commits
	p.gsetRows("commits", commitRows)
	p.gsetBool("history_has_more", len(commits) >= p.gitLogLimit && p.gitLogLimit > 0)

	// Branches and tags
	branches := make([]gitBranchInfo, 0, 16)
	tags := make([]gitTagInfo, 0, 8)
	for _, line := range strings.Split(refsRes.out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 7 {
			continue
		}
		ref := fields[0]
		short := fields[1]
		headMark := fields[2]
		hashShort := fields[3]
		upstream := fields[4]
		track := fields[5]
		symref := fields[6]
		switch {
		case strings.HasPrefix(ref, "refs/heads/"):
			branches = append(branches, gitBranchInfo{
				Name:     strings.TrimPrefix(ref, "refs/heads/"),
				Ref:      ref,
				Kind:     "local",
				Upstream: upstream,
				Track:    track,
				Short:    hashShort,
				Current:  headMark == "*",
			})
		case strings.HasPrefix(ref, "refs/remotes/"):
			if symref != "" {
				continue
			}
			remote, branch := splitRemoteRef(ref, p.gitRemotes)
			if remote == "" {
				continue
			}
			branches = append(branches, gitBranchInfo{
				Name:   short,
				Ref:    ref,
				Kind:   "remote",
				Remote: remote,
				Branch: branch,
				Short:  hashShort,
			})
		case strings.HasPrefix(ref, "refs/tags/"):
			tags = append(tags, gitTagInfo{
				Name:  strings.TrimPrefix(ref, "refs/tags/"),
				Ref:   ref,
				Short: hashShort,
			})
		}
	}
	sort.SliceStable(branches, func(i, j int) bool {
		a, b := branches[i], branches[j]
		if a.Kind != b.Kind {
			return a.Kind == "local"
		}
		if a.Current != b.Current {
			return a.Current
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	sort.SliceStable(tags, func(i, j int) bool {
		return strings.ToLower(tags[i].Name) < strings.ToLower(tags[j].Name)
	})
	p.gitBranches = branches
	p.gitTags = tags
	branchRows := make([]any, 0, len(branches))
	localRows := make([]any, 0, len(branches))
	remoteRows := make([]any, 0, len(branches))
	for _, b := range branches {
		color := explorerText
		if b.Current {
			color = gitColorAdded
		} else if b.Kind == "remote" {
			color = explorerTextMuted
		}
		headBadge := ""
		if b.Current {
			headBadge = "HEAD"
		}
		track := b.Track
		if b.Kind == "remote" {
			track = b.Remote + "/" + b.Branch
		}
		row := map[string]any{
			"name":         b.Name,
			"ref":          b.Ref,
			"kind":         b.Kind,
			"remote":       b.Remote,
			"branch":       b.Branch,
			"label":        b.Name,
			"color":        color,
			"head_badge":   headBadge,
			"track":        track,
			"switch_label": "Switch to " + b.Name,
			"merge_label":  "Merge " + b.Name + " into current",
			"delete_label": "Delete branch " + b.Name,
			"can_switch":   !b.Current,
			"can_merge":    b.Kind == "local" && !b.Current,
			"can_delete":   !b.Current,
		}
		branchRows = append(branchRows, row)
		if b.Kind == "local" {
			localRows = append(localRows, row)
		} else {
			remoteRows = append(remoteRows, row)
		}
	}
	p.gsetRows("branches", branchRows)
	p.gsetRows("local_branches", localRows)
	p.gsetRows("remote_branches", remoteRows)
	p.gsetStr("local_branches_title", fmt.Sprintf("Local (%d)", len(localRows)))
	p.gsetStr("remote_branches_title", fmt.Sprintf("Remote (%d)", len(remoteRows)))
	tagRows := make([]any, 0, len(tags))
	for _, t := range tags {
		tagRows = append(tagRows, map[string]any{
			"name":         t.Name,
			"ref":          t.Ref,
			"label":        t.Name,
			"color":        gitColorModified,
			"push_label":   "Push tag " + t.Name,
			"delete_label": "Delete tag " + t.Name,
		})
	}
	p.gsetRows("tags", tagRows)
	p.gsetStr("tags_title", fmt.Sprintf("Tags (%d)", len(tagRows)))

	// Stashes
	stashRows := make([]any, 0, 8)
	if stashRes.code == 0 {
		for _, line := range strings.Split(stashRes.out, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			fields := strings.SplitN(line, "", 4)
			if len(fields) < 4 {
				continue
			}
			gd := fields[0]
			idx := 0
			if open := strings.Index(gd, "{"); open >= 0 {
				if close := strings.Index(gd, "}"); close > open {
					idx, _ = strconv.Atoi(gd[open+1 : close])
				}
			}
			label := gd + ": " + fields[2] + " (" + fields[3] + ")"
			stashRows = append(stashRows, map[string]any{
				"index":       idx,
				"sha":         fields[1],
				"label":       label,
				"color":       explorerTextMuted,
				"apply_label": "Apply " + gd,
				"pop_label":   "Pop " + gd,
				"drop_label":  "Drop " + gd,
			})
		}
	}
	p.gsetRows("stashes", stashRows)
	p.gsetStr("stashes_title", fmt.Sprintf("Stashes (%d)", len(stashRows)))

	// Repositories (session repo, worktrees, nested repos)
	worktrees := parseWorktreeList(worktreeRes.out)
	repoRows := p.buildRepoRows(root, worktrees)
	p.gsetRows("repos", repoRows)
	p.gsetBool("multi_repo", len(repoRows) > 1)
	p.gitListsLoaded = true
}

// ---------------------------------------------------------------------------
// Diffs
// ---------------------------------------------------------------------------

type gitDiffSpec struct {
	Kind   string
	Path   string
	Staged bool
	Status string
	Commit string
	Title  string
}

func capGitContent(text string, max int) string {
	if len(text) <= max {
		return text
	}
	cut := text[:max]
	for i := 0; i < 3 && len(cut) > 0 && !utf8.ValidString(cut); i++ {
		cut = cut[:len(cut)-1]
	}
	return cut + "\n… truncated"
}

func buildUntrackedDiff(path, content string) string {
	if content == "" {
		return "--- /dev/null\n+++ b/" + path + "\n"
	}
	trimmed := strings.TrimSuffix(content, "\n")
	lines := strings.Split(trimmed, "\n")
	var b strings.Builder
	b.WriteString("--- /dev/null\n+++ b/")
	b.WriteString(path)
	b.WriteString("\n@@ -0,0 +1,")
	b.WriteString(strconv.Itoa(len(lines)))
	b.WriteString(" @@\n")
	for _, line := range lines {
		b.WriteString("+")
		b.WriteString(line)
		b.WriteString("\n")
	}
	return b.String()
}

func (p *explorerPlugin) startDiffSeq(root string, steps []gitSeqStep, apply func(results []gitExec)) {
	if p.gitDiffSeq != nil {
		p.cancelSeq(p.gitDiffSeq)
		p.gitDiffSeq = nil
	}
	seq := &gitSeq{root: root, steps: steps, stopOnFail: false}
	seq.onDone = func(results []gitExec, failed int) {
		if seq.cancelled {
			return
		}
		if p.gitDiffSeq == seq {
			p.gitDiffSeq = nil
		}
		apply(results)
	}
	p.gitDiffSeq = seq
	p.startSeq(seq)
}

func (p *explorerPlugin) openChangeDiff(path string, staged bool) {
	if !gitSafePath(path) {
		p.setGitNotice("Invalid path.", "error")
		return
	}
	var entry gitChangeEntry
	found := false
	for _, e := range p.gitChanges {
		if e.Path == path && e.Staged == staged {
			entry = e
			found = true
			break
		}
	}
	if !found {
		p.setGitNotice("Change is no longer present. Refresh and try again.", "error")
		return
	}
	root := p.activeGitRoot()
	if root == "" {
		return
	}
	p.gitDetailHash = ""
	p.diffFromCommit = false
	p.gsetBool("diff_from_commit", false)
	p.gsetStr("detail_hash", "")
	p.gsetStr("tag_target", "HEAD")
	p.gsetStr("detail", "diff")
	title := path
	if staged {
		title = path + " · staged"
	} else if entry.Status == "untracked" {
		title = path + " · untracked"
	} else {
		title = path + " · working tree"
	}
	spec := gitDiffSpec{Kind: "change", Path: path, Staged: staged, Status: entry.Status, Title: title}
	p.loadDiffSpec(root, spec)
}

func (p *explorerPlugin) openCommitFileDiff(hash, path string) {
	if !gitSafeRev(hash) || !gitSafePath(path) {
		p.setGitNotice("Invalid commit or path.", "error")
		return
	}
	root := p.activeGitRoot()
	if root == "" {
		return
	}
	short := hash
	if len(short) > 7 {
		short = short[:7]
	}
	p.diffFromCommit = true
	p.gsetBool("diff_from_commit", true)
	p.gsetStr("detail_hash", hash)
	p.gsetStr("detail", "diff")
	title := short + " · " + path
	spec := gitDiffSpec{Kind: "commit", Path: path, Commit: hash, Title: title}
	p.loadDiffSpec(root, spec)
}

func (p *explorerPlugin) loadDiffSpec(root string, spec gitDiffSpec) {
	p.gitDiffSpec = spec
	p.gsetStr("diff_title", spec.Title)
	p.gsetStr("diff_path", spec.Path)
	p.gsetStr("diff_unified", "")
	p.gsetStr("diff_before", "")
	p.gsetStr("diff_after", "")
	p.gsetBool("diff_has_base", false)
	p.gsetStr("diff_added", "")
	p.gsetStr("diff_deleted", "")
	p.gsetStr("diff_mode", "unified")

	if spec.Kind == "change" && !spec.Staged && spec.Status == "untracked" {
		abs := filepath.Join(root, filepath.FromSlash(spec.Path))
		data, truncated, err := readPreview(abs, explorerMaxFileSize)
		if err != nil {
			p.gsetStr("diff_unified", "Unable to read file: "+err.Error())
			return
		}
		if looksBinary(data) {
			p.finishBinaryDiff()
			return
		}
		after := string(data)
		if truncated {
			after = capGitContent(after, gitMaxDiffBytes)
		}
		unified := buildUntrackedDiff(spec.Path, after)
		p.finishDiff(unified, "", after)
		return
	}

	steps := make([]gitSeqStep, 0, 3)
	if spec.Kind == "commit" {
		steps = append(steps,
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "show", "--format=", "--no-renames", "--diff-merges=first-parent", spec.Commit, "--", spec.Path}, preserve: true, timeout: gitDiffTimeout},
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "show", spec.Commit + "^:" + spec.Path}, preserve: true, timeout: gitDiffTimeout},
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "show", spec.Commit + ":" + spec.Path}, preserve: true, timeout: gitDiffTimeout},
		)
	} else if spec.Staged {
		steps = append(steps,
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "diff", "--cached", "--no-color", "--", spec.Path}, preserve: true, timeout: gitDiffTimeout},
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "show", "HEAD:" + spec.Path}, preserve: true, timeout: gitDiffTimeout},
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "show", ":" + spec.Path}, preserve: true, timeout: gitDiffTimeout},
		)
	} else {
		steps = append(steps,
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "diff", "--no-color", "--", spec.Path}, preserve: true, timeout: gitDiffTimeout},
			gitSeqStep{args: []string{"-c", "core.quotePath=false", "show", ":" + spec.Path}, preserve: true, timeout: gitDiffTimeout},
		)
	}
	p.startDiffSeq(root, steps, func(results []gitExec) {
		if p.gitDiffSpec.Path != spec.Path || p.gitDiffSpec.Kind != spec.Kind {
			return
		}
		unified := ""
		before := ""
		after := ""
		if spec.Kind == "commit" {
			if len(results) > 0 && results[0].code == 0 {
				unified = results[0].out
			}
			if len(results) > 1 && results[1].code == 0 {
				before = results[1].out
			}
			if len(results) > 2 && results[2].code == 0 {
				after = results[2].out
			}
		} else if spec.Staged {
			if len(results) > 0 && results[0].code == 0 {
				unified = results[0].out
			}
			if len(results) > 1 && results[1].code == 0 {
				before = results[1].out
			}
			if len(results) > 2 && results[2].code == 0 {
				after = results[2].out
			}
		} else {
			if len(results) > 0 && results[0].code == 0 {
				unified = results[0].out
			}
			if len(results) > 1 && results[1].code == 0 {
				before = results[1].out
			}
			abs := filepath.Join(root, filepath.FromSlash(spec.Path))
			if data, _, err := readPreview(abs, explorerMaxFileSize); err == nil {
				after = string(data)
			}
		}
		if looksBinary([]byte(before)) || looksBinary([]byte(after)) || looksBinary([]byte(unified)) {
			p.finishBinaryDiff()
			return
		}
		p.finishDiff(unified, before, after)
	})
}

func (p *explorerPlugin) finishBinaryDiff() {
	p.gsetStr("diff_unified", "Binary file cannot be displayed.")
	p.gsetStr("diff_before", "")
	p.gsetStr("diff_after", "")
	p.gsetBool("diff_has_base", false)
	p.gsetStr("diff_added", "")
	p.gsetStr("diff_deleted", "")
	p.gsetStr("diff_mode", "unified")
}

func diffLineStats(unified string) (int, int) {
	added, deleted := 0, 0
	for _, line := range strings.Split(unified, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
			continue
		}
		if strings.HasPrefix(line, "+") {
			added++
		} else if strings.HasPrefix(line, "-") {
			deleted++
		}
	}
	return added, deleted
}

func (p *explorerPlugin) finishDiff(unified, before, after string) {
	p.gsetStr("diff_unified", capGitContent(unified, gitMaxDiffBytes))
	p.gsetStr("diff_before", capGitContent(before, gitMaxDiffBytes))
	p.gsetStr("diff_after", capGitContent(after, gitMaxDiffBytes))
	p.gsetBool("diff_has_base", true)
	added, deleted := diffLineStats(unified)
	p.gsetStr("diff_added", fmt.Sprintf("+%d", added))
	p.gsetStr("diff_deleted", fmt.Sprintf("-%d", deleted))
	p.gsetStr("diff_mode", "unified")
}

func (p *explorerPlugin) loadCommitDetail(hash string) {
	if !gitSafeRev(hash) {
		p.setGitNotice("Invalid commit.", "error")
		return
	}
	root := p.activeGitRoot()
	if root == "" {
		return
	}
	short := hash
	if len(short) > 7 {
		short = short[:7]
	}
	title := short
	subtitle := ""
	for _, c := range p.gitCommits {
		if c.Hash == hash {
			title = c.Short + " " + c.Subject
			subtitle = c.Author + " · " + c.Date
			break
		}
	}
	p.gitDetailHash = hash
	p.diffFromCommit = false
	p.gsetBool("diff_from_commit", false)
	p.gsetStr("diff_added", "")
	p.gsetStr("diff_deleted", "")
	p.gsetStr("detail_hash", hash)
	p.gsetStr("detail", "commit")
	p.gsetStr("detail_title", title)
	p.gsetStr("detail_subtitle", subtitle)
	p.gsetStr("detail_files_title", "Loading files…")
	p.gsetRows("detail_files", []any{})
	p.gsetStr("tag_target", "Selected commit "+short)
	p.clearGitConfirm()
	if p.gitDetailSeq != nil {
		p.cancelSeq(p.gitDetailSeq)
		p.gitDetailSeq = nil
	}
	seq := &gitSeq{
		root: root,
		steps: []gitSeqStep{
			{args: []string{"-c", "core.quotePath=false", "show", "--numstat", "--format=", "--no-renames", "--diff-merges=first-parent", hash}, timeout: gitLocalTimeout},
		},
		stopOnFail: true,
	}
	seq.onDone = func(results []gitExec, failed int) {
		if seq.cancelled {
			return
		}
		if p.gitDetailSeq == seq {
			p.gitDetailSeq = nil
		}
		if p.gitDetailHash != hash || p.gstr("detail") != "commit" {
			return
		}
		if failed >= 0 || len(results) == 0 || results[0].code != 0 {
			p.gsetStr("detail_files_title", "Unable to load changed files")
			p.setGitNotice("Unable to load changed files.", "error")
			return
		}
		rows := make([]any, 0, 16)
		for _, line := range strings.Split(results[0].out, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			fields := strings.SplitN(line, "\t", 3)
			if len(fields) < 3 {
				continue
			}
			added, deleted, path := fields[0], fields[1], fields[2]
			stats := ""
			if added == "-" || deleted == "-" {
				stats = "binary"
			} else {
				stats = "+" + added + " -" + deleted
			}
			label := path + " · " + stats
			rows = append(rows, map[string]any{
				"path":       path,
				"label":      label,
				"color":      explorerText,
				"open_label": "View commit file " + path,
			})
		}
		p.gsetRows("detail_files", rows)
		if len(rows) == 0 {
			p.gsetStr("detail_files_title", "No file changes")
		} else {
			p.gsetStr("detail_files_title", fmt.Sprintf("Changed files (%d)", len(rows)))
		}
	}
	p.gitDetailSeq = seq
	p.startSeq(seq)
}

// ---------------------------------------------------------------------------
// Serialized git operations
// ---------------------------------------------------------------------------

type gitTask struct {
	label string
	steps []gitSeqStep
	done  func(ok bool, failed int, results []gitExec)
}

func gitResultAt(results []gitExec, idx int) gitExec {
	if idx >= 0 && idx < len(results) {
		return results[idx]
	}
	return gitExec{code: -1}
}

func (p *explorerPlugin) enqueueGitTask(t *gitTask) {
	if t == nil {
		return
	}
	p.gitTasks = append(p.gitTasks, t)
	if !p.gitTaskRunning {
		p.nextGitTask()
	}
}

func (p *explorerPlugin) nextGitTask() {
	if len(p.gitTasks) == 0 {
		p.gitTaskRunning = false
		p.gsetBool("busy", false)
		return
	}
	t := p.gitTasks[0]
	p.gitTasks = p.gitTasks[1:]
	p.gitTaskRunning = true
	p.gsetBool("busy", true)
	root := p.activeGitRoot()
	if len(t.steps) > 0 {
	}
	if root == "" {
		p.finishGitTask(t, false, 0, []gitExec{{code: -1, err: "Not a Git repository"}})
		return
	}
	seq := &gitSeq{root: root, steps: t.steps, stopOnFail: true}
	seq.onDone = func(results []gitExec, failed int) {
		if seq.cancelled {
			return
		}
		if p.gitTaskSeq == seq {
			p.gitTaskSeq = nil
		}
		p.finishGitTask(t, failed < 0, failed, results)
	}
	p.gitTaskSeq = seq
	p.startSeq(seq)
}

func (p *explorerPlugin) finishGitTask(t *gitTask, ok bool, failed int, results []gitExec) {
	if t.done != nil {
		t.done(ok, failed, results)
	}
	p.refreshAfterGitMutation()
	p.nextGitTask()
}

func (p *explorerPlugin) refreshAfterGitMutation() {
	p.gitState = ""
	p.pollTicks = 0
	p.requestGitStatus()
}

func (p *explorerPlugin) enqueueGitSimple(args []string, timeout time.Duration, successMsg string) {
	t := &gitTask{
		steps: []gitSeqStep{{args: args, timeout: timeout}},
		done: func(ok bool, failed int, results []gitExec) {
			if ok {
				if successMsg != "" {
					p.setGitNotice(successMsg, "success")
				} else {
					p.clearGitNotice()
				}
				return
			}
			p.setGitNotice(classifyGitFailure(gitResultAt(results, failed)), "error")
		},
	}
	p.enqueueGitTask(t)
}

func looksLikeLocalChangesRes(res gitExec) bool {
	combined := strings.ToLower(res.out + "\n" + res.err)
	return strings.Contains(combined, "overwritten by checkout") ||
		strings.Contains(combined, "local changes") ||
		strings.Contains(combined, "would be overwritten") ||
		strings.Contains(combined, "commit your changes or stash them")
}

func looksLikeConflictRes(res gitExec) bool {
	combined := strings.ToLower(res.out + "\n" + res.err)
	return strings.Contains(combined, "conflict") || strings.Contains(combined, "needs merge")
}

func (p *explorerPlugin) enqueueGitAbort(kind string) {
	args := []string{}
	switch kind {
	case "merge":
		args = []string{"merge", "--abort"}
	case "cherry-pick":
		args = []string{"cherry-pick", "--abort"}
	case "revert":
		args = []string{"revert", "--abort"}
	default:
		return
	}
	p.enqueueGitTask(&gitTask{
		steps: []gitSeqStep{{args: args, timeout: gitLocalTimeout}},
		done: func(ok bool, failed int, results []gitExec) {
			_ = ok
			_ = failed
			_ = results
		},
	})
}

func hasLocalBranch(branches []gitBranchInfo, name string) bool {
	for _, b := range branches {
		if b.Kind == "local" && b.Name == name {
			return true
		}
	}
	return false
}

func hasTag(tags []gitTagInfo, name string) bool {
	for _, t := range tags {
		if t.Name == name {
			return true
		}
	}
	return false
}

func (p *explorerPlugin) mainlineBranch() string {
	if hasLocalBranch(p.gitBranches, "main") {
		return "main"
	}
	if hasLocalBranch(p.gitBranches, "master") {
		return "master"
	}
	return ""
}

func (p *explorerPlugin) pushTask(failPrefix string) (*gitTask, bool) {
	if p.gitHasUpstream {
		return &gitTask{
			steps: []gitSeqStep{{args: []string{"push", "--porcelain", "--follow-tags"}, timeout: gitNetworkTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if ok {
					p.setGitNotice("Pushed.", "success")
					return
				}
				p.setGitNotice(failPrefix+classifyGitFailure(gitResultAt(results, failed)), "error")
			},
		}, true
	}
	if p.gitRemote == "" || !gitSafeRemoteName(p.gitRemote) {
		return nil, false
	}
	remote := p.gitRemote
	return &gitTask{
		steps: []gitSeqStep{{args: []string{"push", "--porcelain", "--follow-tags", "-u", remote, "HEAD"}, timeout: gitNetworkTimeout}},
		done: func(ok bool, failed int, results []gitExec) {
			if ok {
				p.setGitNotice("Published branch to "+remote+".", "success")
				return
			}
			p.setGitNotice(failPrefix+classifyGitFailure(gitResultAt(results, failed)), "error")
		},
	}, true
}

// ---------------------------------------------------------------------------
// Command registration and shared panel actions
// ---------------------------------------------------------------------------

func (p *explorerPlugin) registerGitCommands(api pluginapi.HostAPI) {
	api.Command("graph.open", func(ctx context.Context, args []any) (any, error) {
		p.openPanel(ctx)
		p.showGitView(ctx)
		return nil, nil
	})
	api.Command("git.refresh", func(ctx context.Context, args []any) (any, error) {
		p.clearGitNotice()
		p.gitState = ""
		p.pollTicks = 0
		p.gitListsLoaded = false
		p.requestGitStatus()
		return nil, nil
	})
	api.Command("git.clear_notice", func(ctx context.Context, args []any) (any, error) {
		p.clearGitNotice()
		return nil, nil
	})
	api.Command("git.set_page", func(ctx context.Context, args []any) (any, error) {
		page := stringArg(args, 0)
		if page == "history" || page == "branches" {
			page = "overview"
		}
		if page != "overview" && page != "changes" {
			page = "overview"
		}
		p.clearGitConfirm()
		p.clearGitDetailState()
		p.gsetStr("page", page)
		p.applyGitPageStyle()
		if p.gitTabActive() {
			p.requestGitLists()
		}
		return nil, nil
	})
	api.Command("git.toggle_flow", func(ctx context.Context, args []any) (any, error) {
		p.gsetBool("flow_open", !p.gbool("flow_open"))
		return nil, nil
	})
	api.Command("git.select_repo", func(ctx context.Context, args []any) (any, error) {
		path := filepath.Clean(stringArg(args, 0))
		if path == "" || path == "." {
			p.gitRepoChosen = ""
		} else {
			def := p.workspaceGitRoot()
			if def != "" && path == filepath.Clean(def) {
				p.gitRepoChosen = ""
			} else {
				p.gitRepoChosen = path
			}
		}
		p.clearGitConfirm()
		p.clearGitDetailState()
		p.gitListsLoaded = false
		p.gitChanges = nil
		if p.gitListSeq != nil {
			p.cancelSeq(p.gitListSeq)
			p.gitListSeq = nil
		}
		if p.gitTaskSeq != nil {
			p.cancelSeq(p.gitTaskSeq)
			p.gitTaskSeq = nil
		}
		p.gitTasks = nil
		p.gitTaskRunning = false
		p.gsetBool("busy", false)
		p.gsetStr("page", p.gstr("page"))
		p.gsetRows("staged_changes", []any{})
		p.gsetRows("unstaged_changes", []any{})
		p.gsetRows("staged_tree", []any{})
		p.gsetRows("changed_tree", []any{})
		p.gsetRows("untracked_tree", []any{})
		p.gsetRows("untracked_changes", []any{})
		p.gsetRows("commits", []any{})
		p.gsetRows("branches", []any{})
		p.gsetRows("local_branches", []any{})
		p.gsetRows("remote_branches", []any{})
		p.gsetStr("local_branches_title", "Local (0)")
		p.gsetStr("remote_branches_title", "Remote (0)")
		p.gsetStr("tags_title", "Tags (0)")
		p.gsetRows("tags", []any{})
		p.gsetRows("stashes", []any{})
		p.gsetStr("staged_title", "Staged changes (0)")
		p.gsetStr("unstaged_title", "Changes (0)")
		p.gsetStr("untracked_title", "Untracked files (0)")
		p.gsetStr("stashes_title", "")
		p.gitState = ""
		p.pollTicks = 0
		p.requestGitStatus()
		return nil, nil
	})
	api.Command("git.set_diff_mode", func(ctx context.Context, args []any) (any, error) {
		mode := stringArg(args, 0)
		switch mode {
		case "unified", "split", "before", "after":
			p.gsetStr("diff_mode", mode)
		}
		return nil, nil
	})
	api.Command("git.confirm_yes", func(ctx context.Context, args []any) (any, error) {
		run := p.pendingRun
		p.clearGitConfirm()
		if run != nil {
			run()
		}
		return nil, nil
	})
	api.Command("git.confirm_no", func(ctx context.Context, args []any) (any, error) {
		p.clearGitConfirm()
		return nil, nil
	})
	api.Command("git.close_detail", func(ctx context.Context, args []any) (any, error) {
		p.closeGitDetail()
		return nil, nil
	})
	p.registerChangeCommands(api)
	p.registerHistoryCommands(api)
	p.registerBranchCommands(api)
	p.registerFlowCommands(api)
}

func (p *explorerPlugin) openPanel(ctx context.Context) {
	open, _ := p.open.Get().(bool)
	if open {
		return
	}
	p.openPanelWidth(ctx)
	p.open.Set(true)
	p.refreshFromHost(ctx)
	p.startGitPoll()
}

func (p *explorerPlugin) ensureGitLoaded(ctx context.Context) {
	if p.workspace == "" {
		p.syncWorkspaceFromHost(ctx)
	}
	p.clearGitConfirm()
	if p.activeGitRoot() == "" {
		p.clearGitStatus()
		return
	}
	if p.gitProc == nil {
		p.requestGitStatus()
	}
}

func (p *explorerPlugin) clearGitDetailState() {
	if p.gitDiffSeq != nil {
		p.cancelSeq(p.gitDiffSeq)
		p.gitDiffSeq = nil
	}
	if p.gitDetailSeq != nil {
		p.cancelSeq(p.gitDetailSeq)
		p.gitDetailSeq = nil
	}
	p.gitDetailHash = ""
	p.diffFromCommit = false
	p.gsetBool("diff_from_commit", false)
	p.gsetStr("diff_added", "")
	p.gsetStr("diff_deleted", "")
	p.gsetStr("detail", "none")
	p.gsetStr("detail_title", "")
	p.gsetStr("detail_subtitle", "")
	p.gsetStr("detail_body", "")
	p.gsetStr("detail_hash", "")
	p.gsetStr("detail_files_title", "")
	p.gsetRows("detail_files", []any{})
	p.gsetStr("diff_title", "")
	p.gsetStr("diff_path", "")
	p.gsetStr("diff_unified", "")
	p.gsetStr("diff_before", "")
	p.gsetStr("diff_after", "")
	p.gsetBool("diff_has_base", false)
	p.gsetStr("diff_mode", "unified")
	p.gsetStr("tag_target", "HEAD")
}

func (p *explorerPlugin) closeGitDetail() {
	if p.gstr("detail") == "diff" && p.diffFromCommit && p.gitDetailHash != "" {
		p.diffFromCommit = false
		p.gsetBool("diff_from_commit", false)
		p.gsetStr("diff_added", "")
		p.gsetStr("diff_deleted", "")
		if p.gitDiffSeq != nil {
			p.cancelSeq(p.gitDiffSeq)
			p.gitDiffSeq = nil
		}
		p.gsetStr("detail", "commit")
		return
	}
	p.clearGitDetailState()
}

func (p *explorerPlugin) requireGitRoot() bool {
	if p.activeGitRoot() == "" {
		p.setGitNotice("Not a Git repository.", "error")
		return false
	}
	return true
}

func (p *explorerPlugin) setAmend(on bool) {
	p.gsetBool("amend", on)
	if on {
		p.gsetStr("amend_label", "Amend: on")
		p.gsetStr("amend_color", gitColorAccent)
	} else {
		p.gsetStr("amend_label", "Amend")
		p.gsetStr("amend_color", explorerTextMuted)
	}
}

func cleanSuggestedCommit(raw string) string {
	text := strings.TrimSpace(raw)
	if strings.HasPrefix(text, "```") {
		if idx := strings.Index(text, "\n"); idx >= 0 {
			text = text[idx+1:]
		} else {
			text = ""
		}
	}
	if strings.HasSuffix(text, "```") {
		text = strings.TrimSuffix(text, "```")
	}
	text = strings.TrimSpace(text)
	text = strings.Trim(text, "\"")
	return truncateGitText(strings.TrimSpace(text), 4000)
}

func (p *explorerPlugin) startCommit(alsoPush bool) {
	if !p.requireGitRoot() {
		return
	}
	msg := strings.TrimSpace(p.gstr("message"))
	amend := p.gbool("amend")
	if msg == "" && !amend {
		p.setGitNotice("Commit message is empty.", "error")
		return
	}
	args := []string{"commit"}
	if amend {
		args = append(args, "--amend")
	}
	if msg != "" {
		args = append(args, "-m", msg)
	} else if amend {
		args = append(args, "--no-edit")
	}
	t := &gitTask{
		steps: []gitSeqStep{{args: args, timeout: gitLocalTimeout}},
		done: func(ok bool, failed int, results []gitExec) {
			if !ok {
				p.setGitNotice(classifyGitFailure(gitResultAt(results, failed)), "error")
				return
			}
			p.gsetStr("message", "")
			p.setAmend(false)
			if alsoPush {
				p.setGitNotice("Committed.", "success")
				task, can := p.pushTask("Committed, but push failed: ")
				if can {
					p.enqueueGitTask(task)
				} else {
					p.setGitNotice("Committed, but no remote is configured to push.", "error")
				}
				return
			}
			p.setGitNotice("Committed.", "success")
		},
	}
	p.enqueueGitTask(t)
}

func (p *explorerPlugin) removeUntrackedPath(root, rel string) error {
	if !gitSafePath(rel) {
		return fmt.Errorf("unsafe path")
	}
	abs := filepath.Clean(filepath.Join(root, filepath.FromSlash(rel)))
	r, err := filepath.Rel(root, abs)
	if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
		return fmt.Errorf("unsafe path")
	}
	return os.RemoveAll(abs)
}

func (p *explorerPlugin) registerChangeCommands(api pluginapi.HostAPI) {
	api.Command("git.open_change", func(ctx context.Context, args []any) (any, error) {
		path := stringArg(args, 0)
		staged, _ := boolArg(args, 1)
		p.openChangeDiff(path, staged)
		return nil, nil
	})
	api.Command("git.stage", func(ctx context.Context, args []any) (any, error) {
		path := stringArg(args, 0)
		if !gitSafePath(path) {
			p.setGitNotice("Invalid path.", "error")
			return nil, nil
		}
		if !p.requireGitRoot() {
			return nil, nil
		}
		p.enqueueGitSimple([]string{"add", "--", path}, gitLocalTimeout, "")
		return nil, nil
	})
	api.Command("git.unstage", func(ctx context.Context, args []any) (any, error) {
		path := stringArg(args, 0)
		if !gitSafePath(path) {
			p.setGitNotice("Invalid path.", "error")
			return nil, nil
		}
		if !p.requireGitRoot() {
			return nil, nil
		}
		if p.gitUnborn {
			p.enqueueGitSimple([]string{"rm", "--cached", "-r", "--", path}, gitLocalTimeout, "")
		} else {
			p.enqueueGitSimple([]string{"restore", "--staged", "--", path}, gitLocalTimeout, "")
		}
		return nil, nil
	})
	api.Command("git.stage_all", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		p.enqueueGitSimple([]string{"add", "-A"}, gitLocalTimeout, "")
		return nil, nil
	})
	api.Command("git.unstage_all", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		if p.gitUnborn {
			p.enqueueGitSimple([]string{"rm", "--cached", "-r", "--", "."}, gitLocalTimeout, "")
		} else {
			p.enqueueGitSimple([]string{"restore", "--staged", "--", "."}, gitLocalTimeout, "")
		}
		return nil, nil
	})
	api.Command("git.discard", func(ctx context.Context, args []any) (any, error) {
		path := stringArg(args, 0)
		status := stringArg(args, 1)
		if !gitSafePath(path) {
			p.setGitNotice("Invalid path.", "error")
			return nil, nil
		}
		if !p.requireGitRoot() {
			return nil, nil
		}
		root := p.activeGitRoot()
		p.setGitConfirm("Discard changes in "+path+"? This cannot be undone.", "Confirm discard", func() {
			if status == "untracked" {
				if err := p.removeUntrackedPath(root, path); err != nil {
					p.setGitNotice("Discard failed: "+err.Error(), "error")
					return
				}
				p.setGitNotice("Discarded "+path+".", "success")
				p.refreshAfterGitMutation()
				return
			}
			p.enqueueGitSimple([]string{"restore", "--", path}, gitLocalTimeout, "Discarded changes in "+path+".")
		})
		return nil, nil
	})
	api.Command("git.discard_all", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		root := p.activeGitRoot()
		untracked := make([]string, 0, 8)
		for _, e := range p.gitChanges {
			if !e.Staged && e.Status == "untracked" {
				untracked = append(untracked, e.Path)
			}
		}
		p.setGitConfirm("Discard all working tree changes? This cannot be undone.", "Confirm discard all", func() {
			t := &gitTask{
				steps: []gitSeqStep{{args: []string{"restore", "--", "."}, timeout: gitLocalTimeout}},
				done: func(ok bool, failed int, results []gitExec) {
					if !ok {
						p.setGitNotice(classifyGitFailure(gitResultAt(results, failed)), "error")
						return
					}
					for _, rel := range untracked {
						if err := p.removeUntrackedPath(root, rel); err != nil {
							p.setGitNotice("Discard failed: "+err.Error(), "error")
							return
						}
					}
					p.setGitNotice("Discarded all changes.", "success")
				},
			}
			p.enqueueGitTask(t)
		})
		return nil, nil
	})
	api.Command("git.commit", func(ctx context.Context, args []any) (any, error) {
		p.startCommit(false)
		return nil, nil
	})
	api.Command("git.commit_push", func(ctx context.Context, args []any) (any, error) {
		p.startCommit(true)
		return nil, nil
	})
	api.Command("git.toggle_amend", func(ctx context.Context, args []any) (any, error) {
		p.setAmend(!p.gbool("amend"))
		return nil, nil
	})
	api.Command("git.suggest", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		if len(p.gitChanges) == 0 {
			p.setGitNotice("No changes to suggest a commit message for.", "error")
			return nil, nil
		}
		p.setGitNotice("Generating commit message…", "info")
		root := p.activeGitRoot()
		diffArgs := []string{"-c", "core.quotePath=false", "diff", "--no-color", "HEAD"}
		if p.gitUnborn {
			diffArgs = []string{"-c", "core.quotePath=false", "diff", "--no-color", "--cached"}
		}
		steps := []gitSeqStep{
			{args: diffArgs, preserve: true, timeout: gitLocalTimeout},
			{args: []string{"log", "-n", "5", "--format=%s"}, timeout: gitLocalTimeout},
		}
		if p.gitDiffSeq != nil {
			p.cancelSeq(p.gitDiffSeq)
			p.gitDiffSeq = nil
		}
		seq := &gitSeq{root: root, steps: steps, stopOnFail: false}
		seq.onDone = func(results []gitExec, failed int) {
			if seq.cancelled {
				return
			}
			if p.gitDiffSeq == seq {
				p.gitDiffSeq = nil
			}
			diffText := ""
			recent := ""
			if len(results) > 0 && results[0].code == 0 {
				diffText = results[0].out
			}
			if len(results) > 1 && results[1].code == 0 {
				recent = results[1].out
			}
			untracked := make([]string, 0, 4)
			for _, e := range p.gitChanges {
				if !e.Staged && e.Status == "untracked" {
					untracked = append(untracked, e.Path)
				}
			}
			rules := strings.TrimSpace(p.gstr("commit_rules"))
			if kv, kvErr := p.api.KV(); kvErr == nil {
				if rules != "" {
					_ = kv.Set("commit_rules", rules)
				} else {
					_ = kv.Delete("commit_rules")
				}
			}
			if rules == "" {
				rules = "Use imperative mood and a concise subject under 72 characters; add a body when useful."
			}
			prompt := "You are generating a git commit message. Reply with only the commit message, without code fences or commentary.\nCommit writing rules: " + rules + "\n"
			if strings.TrimSpace(recent) != "" {
				prompt += "Recent commit subjects for style:\n" + truncateGitText(recent, 1500) + "\n"
			}
			if len(untracked) > 0 {
				prompt += "Untracked files in the change: " + strings.Join(untracked, ", ") + "\n"
			}
			prompt += "Staged and unstaged diff:\n" + truncateGitText(diffText, 12000)
			go func() {
				raw, err := p.api.ExecCommand(context.Background(), "model.complete", []any{prompt})
				text := ""
				errText := ""
				if err != nil {
					errText = err.Error()
				} else if s, ok := raw.(string); ok {
					text = s
				}
				_, _ = p.api.ExecCommand(context.Background(), "git.suggest_done", []any{text, errText})
			}()
		}
		p.gitDiffSeq = seq
		p.startSeq(seq)
		return nil, nil
	})
	api.Command("git.suggest_done", func(ctx context.Context, args []any) (any, error) {
		errText := stringArg(args, 1)
		if errText != "" {
			p.setGitNotice("Commit message suggestion failed: "+truncateGitText(gitScrubCredentials(errText), 200), "error")
			return nil, nil
		}
		text := cleanSuggestedCommit(stringArg(args, 0))
		if text == "" {
			p.setGitNotice("The model returned an empty commit message.", "error")
			return nil, nil
		}
		p.gsetStr("message", text)
		p.setGitNotice("Commit message suggested.", "success")
		return nil, nil
	})
	api.Command("git.stash_push", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		msg := strings.TrimSpace(p.gstr("stash_message"))
		cmdArgs := []string{"stash", "push"}
		if msg != "" {
			cmdArgs = append(cmdArgs, "-m", msg)
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: cmdArgs, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if !ok {
					p.setGitNotice(classifyGitFailure(gitResultAt(results, failed)), "error")
					return
				}
				p.gsetStr("stash_message", "")
				p.setGitNotice("Stashed changes.", "success")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	stashOp := func(verb string, label string) {
		api.Command("git.stash_"+verb, func(ctx context.Context, args []any) (any, error) {
			idx := intArg(args, 0)
			if idx < 0 || idx > 1000 {
				p.setGitNotice("Invalid stash index.", "error")
				return nil, nil
			}
			ref := "stash@{" + strconv.Itoa(idx) + "}"
			if !p.requireGitRoot() {
				return nil, nil
			}
			if verb == "drop" {
				p.setGitConfirm("Drop "+ref+"? This cannot be undone.", "Confirm drop stash", func() {
					p.enqueueGitSimple([]string{"stash", "drop", ref}, gitLocalTimeout, "Dropped "+ref+".")
				})
				return nil, nil
			}
			p.enqueueGitSimple([]string{"stash", verb, ref}, gitLocalTimeout, label+" "+ref+".")
			return nil, nil
		})
	}
	stashOp("apply", "Applied")
	stashOp("pop", "Popped")
	stashOp("drop", "Dropped")
	api.Command("git.fetch", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		p.enqueueGitSimple([]string{"fetch", "--all", "--prune"}, gitNetworkTimeout, "Fetched remotes.")
		return nil, nil
	})
	api.Command("git.pull", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		p.enqueueGitSimple([]string{"pull", "--ff-only"}, gitNetworkTimeout, "Pulled (fast-forward).")
		return nil, nil
	})
	api.Command("git.pull_merge", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		if !p.gitHasUpstream {
			p.setGitNotice("No upstream branch configured for pull.", "error")
			return nil, nil
		}
		remote := p.gitRemote
		if remote == "" || !gitSafeRemoteName(remote) {
			p.setGitNotice("No remote configured for pull.", "error")
			return nil, nil
		}
		t := &gitTask{
			steps: []gitSeqStep{
				{args: []string{"fetch", remote}, timeout: gitNetworkTimeout},
				{args: []string{"merge", "--no-edit", "@{upstream}"}, timeout: gitLocalTimeout},
			},
			done: func(ok bool, failed int, results []gitExec) {
				if ok {
					p.setGitNotice("Merged upstream changes.", "success")
					return
				}
				res := gitResultAt(results, failed)
				if failed == 1 && looksLikeConflictRes(res) {
					p.enqueueGitAbort("merge")
					p.setGitNotice("Merge conflict; merge aborted.", "error")
					return
				}
				p.setGitNotice("Pull failed: "+classifyGitFailure(res), "error")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.push", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		task, can := p.pushTask("")
		if !can {
			p.setGitNotice("No remote configured to push to.", "error")
			return nil, nil
		}
		p.enqueueGitTask(task)
		return nil, nil
	})
}

func (p *explorerPlugin) selectedCommit() (string, bool) {
	hash := p.gitDetailHash
	if hash == "" || !gitSafeRev(hash) {
		p.setGitNotice("Open a commit first.", "error")
		return "", false
	}
	return hash, true
}

func (p *explorerPlugin) registerHistoryCommands(api pluginapi.HostAPI) {
	api.Command("git.open_commit", func(ctx context.Context, args []any) (any, error) {
		p.loadCommitDetail(stringArg(args, 0))
		return nil, nil
	})
	api.Command("git.open_commit_file", func(ctx context.Context, args []any) (any, error) {
		path := stringArg(args, 0)
		if p.gitDetailHash == "" {
			p.setGitNotice("Open a commit first.", "error")
			return nil, nil
		}
		p.openCommitFileDiff(p.gitDetailHash, path)
		return nil, nil
	})
	api.Command("git.search_refresh", func(ctx context.Context, args []any) (any, error) {
		p.gitLogLimit = gitDefaultLogLimit
		p.clearGitNotice()
		if !p.requireGitRoot() {
			return nil, nil
		}
		p.requestGitLists()
		return nil, nil
	})
	api.Command("git.load_more", func(ctx context.Context, args []any) (any, error) {
		p.gitLogLimit += gitLogStep
		if p.gitLogLimit > 5000 {
			p.gitLogLimit = 5000
		}
		if !p.requireGitRoot() {
			return nil, nil
		}
		p.requestGitLists()
		return nil, nil
	})
	api.Command("git.cherry_pick", func(ctx context.Context, args []any) (any, error) {
		hash, ok := p.selectedCommit()
		if !ok {
			return nil, nil
		}
		short := hash
		if len(short) > 7 {
			short = short[:7]
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: []string{"cherry-pick", hash}, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if ok {
					p.setGitNotice("Cherry-picked "+short+".", "success")
					return
				}
				res := gitResultAt(results, failed)
				if looksLikeConflictRes(res) {
					p.enqueueGitAbort("cherry-pick")
					p.setGitNotice("Cherry-pick conflict; cherry-pick aborted.", "error")
					return
				}
				p.setGitNotice(classifyGitFailure(res), "error")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.revert", func(ctx context.Context, args []any) (any, error) {
		hash, ok := p.selectedCommit()
		if !ok {
			return nil, nil
		}
		short := hash
		if len(short) > 7 {
			short = short[:7]
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: []string{"revert", "--no-edit", hash}, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if ok {
					p.setGitNotice("Reverted "+short+".", "success")
					return
				}
				res := gitResultAt(results, failed)
				if looksLikeConflictRes(res) {
					p.enqueueGitAbort("revert")
					p.setGitNotice("Revert conflict; revert aborted.", "error")
					return
				}
				combined := strings.ToLower(res.out + "\n" + res.err)
				if strings.Contains(combined, "merge but no -m") || strings.Contains(combined, "mainline parent") {
					p.setGitNotice("Cannot revert a merge commit from the panel.", "error")
					return
				}
				p.setGitNotice(classifyGitFailure(res), "error")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.checkout_commit", func(ctx context.Context, args []any) (any, error) {
		hash, ok := p.selectedCommit()
		if !ok {
			return nil, nil
		}
		short := hash
		if len(short) > 7 {
			short = short[:7]
		}
		p.enqueueGitSimple([]string{"checkout", hash, "--"}, gitLocalTimeout, "Checked out "+short+" (detached HEAD).")
		return nil, nil
	})
	api.Command("git.reset", func(ctx context.Context, args []any) (any, error) {
		hash, ok := p.selectedCommit()
		if !ok {
			return nil, nil
		}
		mode := stringArg(args, 0)
		if mode != "soft" && mode != "mixed" && mode != "hard" {
			p.setGitNotice("Invalid reset mode.", "error")
			return nil, nil
		}
		short := hash
		if len(short) > 7 {
			short = short[:7]
		}
		msg := "Reset current branch to " + short + " (" + mode + ")? Staged changes after it are kept."
		if mode == "mixed" {
			msg = "Reset current branch to " + short + " (mixed)? Unstaged changes after it are kept."
		} else if mode == "hard" {
			msg = "Reset current branch to " + short + " (hard)? All uncommitted changes will be lost."
		}
		p.setGitConfirm(msg, "Confirm "+mode+" reset", func() {
			p.enqueueGitSimple([]string{"reset", "--" + mode, hash}, gitLocalTimeout, "Reset ("+mode+") to "+short+".")
		})
		return nil, nil
	})
}

func (p *explorerPlugin) enqueueCheckout(stepsArgs [][]string, label string, stashSwitchArgs [][]string) {
	steps := make([]gitSeqStep, 0, len(stepsArgs))
	for _, a := range stepsArgs {
		steps = append(steps, gitSeqStep{args: a, timeout: gitLocalTimeout})
	}
	t := &gitTask{
		steps: steps,
		done: func(ok bool, failed int, results []gitExec) {
			if ok {
				p.clearGitNotice()
				p.setGitNotice("Switched to "+label+".", "success")
				return
			}
			res := gitResultAt(results, failed)
			if looksLikeLocalChangesRes(res) && len(stashSwitchArgs) > 0 {
				p.setGitConfirm("Local changes block switching to "+label+". Stash them and switch?", "Stash and switch", func() {
					stSteps := make([]gitSeqStep, 0, len(stashSwitchArgs))
					for _, a := range stashSwitchArgs {
						stSteps = append(stSteps, gitSeqStep{args: a, timeout: gitLocalTimeout})
					}
					st := &gitTask{
						steps: stSteps,
						done: func(ok2 bool, failed2 int, results2 []gitExec) {
							if ok2 {
								p.setGitNotice("Stashed changes and switched to "+label+".", "success")
								return
							}
							p.setGitNotice(classifyGitFailure(gitResultAt(results2, failed2)), "error")
						},
					}
					p.enqueueGitTask(st)
				})
				return
			}
			p.setGitNotice(classifyGitFailure(res), "error")
		},
	}
	p.enqueueGitTask(t)
}

func (p *explorerPlugin) registerBranchCommands(api pluginapi.HostAPI) {
	api.Command("git.checkout_branch", func(ctx context.Context, args []any) (any, error) {
		name := stringArg(args, 0)
		kind := stringArg(args, 1)
		remote := stringArg(args, 3)
		branch := stringArg(args, 4)
		if !p.requireGitRoot() {
			return nil, nil
		}
		if kind == "remote" {
			if !gitSafeRemoteName(remote) || !gitSafeBranchName(branch) {
				p.setGitNotice("Invalid remote branch name.", "error")
				return nil, nil
			}
			if hasLocalBranch(p.gitBranches, branch) {
				checkout := []string{"checkout", branch, "--"}
				stash := []string{"stash", "push", "-u", "-m", "loomos: auto-stash before switching to " + branch}
				p.enqueueCheckout([][]string{checkout}, branch, [][]string{stash, checkout})
				return nil, nil
			}
			checkout := []string{"checkout", "-b", branch, "--track", remote + "/" + branch, "--"}
			stash := []string{"stash", "push", "-u", "-m", "loomos: auto-stash before switching to " + branch}
			p.enqueueCheckout([][]string{checkout}, branch, [][]string{stash, checkout})
			return nil, nil
		}
		if !gitSafeBranchName(name) {
			p.setGitNotice("Invalid branch name.", "error")
			return nil, nil
		}
		checkout := []string{"checkout", name, "--"}
		stash := []string{"stash", "push", "-u", "-m", "loomos: auto-stash before switching to " + name}
		p.enqueueCheckout([][]string{checkout}, name, [][]string{stash, checkout})
		return nil, nil
	})
	api.Command("git.branch_create", func(ctx context.Context, args []any) (any, error) {
		createSwitch, _ := boolArg(args, 0)
		if !p.requireGitRoot() {
			return nil, nil
		}
		name := strings.TrimSpace(p.gstr("new_branch"))
		if name == "" {
			p.setGitNotice("Enter a branch name.", "error")
			return nil, nil
		}
		if !gitSafeBranchName(name) {
			p.setGitNotice("Invalid branch name.", "error")
			return nil, nil
		}
		if hasLocalBranch(p.gitBranches, name) {
			p.setGitNotice("Branch "+name+" already exists.", "error")
			return nil, nil
		}
		cmdArgs := []string{"branch", name}
		if createSwitch {
			cmdArgs = []string{"checkout", "-b", name}
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: cmdArgs, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if !ok {
					p.setGitNotice(classifyGitFailure(gitResultAt(results, failed)), "error")
					return
				}
				p.gsetStr("new_branch", "")
				if createSwitch {
					p.setGitNotice("Created and switched to "+name+".", "success")
				} else {
					p.setGitNotice("Created branch "+name+".", "success")
				}
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.branch_merge", func(ctx context.Context, args []any) (any, error) {
		ref := stringArg(args, 0)
		name := stringArg(args, 1)
		if !gitSafeRev(ref) {
			p.setGitNotice("Invalid branch reference.", "error")
			return nil, nil
		}
		if !p.requireGitRoot() {
			return nil, nil
		}
		if name == "" {
			name = ref
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: []string{"merge", "--no-edit", ref}, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if ok {
					p.setGitNotice("Merged "+name+" into the current branch.", "success")
					return
				}
				res := gitResultAt(results, failed)
				if looksLikeConflictRes(res) {
					p.enqueueGitAbort("merge")
					p.setGitNotice("Merge conflict while merging "+name+"; merge aborted.", "error")
					return
				}
				p.setGitNotice(classifyGitFailure(res), "error")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.branch_delete", func(ctx context.Context, args []any) (any, error) {
		kind := stringArg(args, 1)
		name := stringArg(args, 2)
		remote := stringArg(args, 3)
		branch := stringArg(args, 4)
		if !p.requireGitRoot() {
			return nil, nil
		}
		if kind == "remote" {
			if !gitSafeRemoteName(remote) || !gitSafeBranchName(branch) {
				p.setGitNotice("Invalid remote branch.", "error")
				return nil, nil
			}
			p.setGitConfirm("Delete remote branch "+remote+"/"+branch+"?", "Confirm delete remote branch", func() {
				p.enqueueGitSimple([]string{"push", "--delete", remote, "refs/heads/" + branch}, gitNetworkTimeout, "Deleted remote branch "+remote+"/"+branch+".")
			})
			return nil, nil
		}
		if !gitSafeBranchName(name) {
			p.setGitNotice("Invalid branch name.", "error")
			return nil, nil
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: []string{"branch", "-d", name}, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if ok {
					p.setGitNotice("Deleted branch "+name+".", "success")
					return
				}
				res := gitResultAt(results, failed)
				combined := strings.ToLower(res.out + "\n" + res.err)
				if strings.Contains(combined, "is not fully merged") {
					p.setGitConfirm("Branch "+name+" is not fully merged. Force delete it?", "Confirm force delete", func() {
						p.enqueueGitSimple([]string{"branch", "-D", name}, gitLocalTimeout, "Force deleted branch "+name+".")
					})
					return
				}
				p.setGitNotice(classifyGitFailure(res), "error")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.tag_create", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		name := strings.TrimSpace(p.gstr("new_tag"))
		if name == "" {
			p.setGitNotice("Enter a tag name.", "error")
			return nil, nil
		}
		if !gitSafeBranchName(name) {
			p.setGitNotice("Invalid tag name.", "error")
			return nil, nil
		}
		if hasTag(p.gitTags, name) {
			p.setGitNotice("Tag "+name+" already exists.", "error")
			return nil, nil
		}
		message := strings.TrimSpace(p.gstr("new_tag_message"))
		target := p.gitDetailHash
		if target == "" {
			target = "HEAD"
		}
		if target != "HEAD" && !gitSafeRev(target) {
			p.setGitNotice("Invalid tag target.", "error")
			return nil, nil
		}
		cmdArgs := []string{"tag", name, target}
		if message != "" {
			cmdArgs = []string{"tag", "-a", name, "-m", message, target}
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: cmdArgs, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if !ok {
					p.setGitNotice(classifyGitFailure(gitResultAt(results, failed)), "error")
					return
				}
				p.gsetStr("new_tag", "")
				p.gsetStr("new_tag_message", "")
				p.setGitNotice("Created tag "+name+".", "success")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.tag_delete", func(ctx context.Context, args []any) (any, error) {
		name := stringArg(args, 0)
		if !gitSafeBranchName(name) {
			p.setGitNotice("Invalid tag name.", "error")
			return nil, nil
		}
		if !p.requireGitRoot() {
			return nil, nil
		}
		p.setGitConfirm("Delete tag "+name+"?", "Confirm delete tag", func() {
			p.enqueueGitSimple([]string{"tag", "-d", name}, gitLocalTimeout, "Deleted tag "+name+".")
		})
		return nil, nil
	})
	api.Command("git.tag_push", func(ctx context.Context, args []any) (any, error) {
		name := stringArg(args, 0)
		if !gitSafeBranchName(name) {
			p.setGitNotice("Invalid tag name.", "error")
			return nil, nil
		}
		if !p.requireGitRoot() {
			return nil, nil
		}
		remote := p.gitRemote
		if remote == "" || !gitSafeRemoteName(remote) {
			p.setGitNotice("No remote configured to push the tag.", "error")
			return nil, nil
		}
		p.enqueueGitSimple([]string{"push", "--porcelain", remote, "refs/tags/" + name}, gitNetworkTimeout, "Pushed tag "+name+" to "+remote+".")
		return nil, nil
	})
}

func flowKindLabel(kind string) string {
	switch kind {
	case "release":
		return "Release"
	case "hotfix":
		return "Hotfix"
	}
	return "Feature"
}

func (p *explorerPlugin) registerFlowCommands(api pluginapi.HostAPI) {
	api.Command("git.flow_kind", func(ctx context.Context, args []any) (any, error) {
		kind := stringArg(args, 0)
		if kind != "feature" && kind != "release" && kind != "hotfix" {
			return nil, nil
		}
		p.flowKind = kind
		p.gsetStr("flow_kind", kind)
		p.gsetStr("flow_kind_label", flowKindLabel(kind))
		return nil, nil
	})
	api.Command("git.flow_start", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		kind := p.flowKind
		if kind == "" {
			kind = "feature"
		}
		raw := strings.TrimSpace(p.gstr("flow_name"))
		if raw == "" {
			p.setGitNotice("Enter a flow branch name.", "error")
			return nil, nil
		}
		prefix := kind + "/"
		branch := raw
		if !strings.HasPrefix(branch, prefix) {
			branch = prefix + raw
		}
		if !gitSafeBranchName(branch) {
			p.setGitNotice("Invalid branch name.", "error")
			return nil, nil
		}
		if hasLocalBranch(p.gitBranches, branch) {
			p.setGitNotice("Branch "+branch+" already exists.", "error")
			return nil, nil
		}
		mainBase := p.mainlineBranch()
		developExists := hasLocalBranch(p.gitBranches, "develop")
		steps := make([]gitSeqStep, 0, 2)
		baseDesc := ""
		switch kind {
		case "feature":
			baseDesc = "develop"
			if !developExists {
				if mainBase == "" {
					p.setGitNotice("No develop, main or master branch exists.", "error")
					return nil, nil
				}
				steps = append(steps, gitSeqStep{args: []string{"branch", "develop", mainBase}, timeout: gitLocalTimeout})
			}
			steps = append(steps, gitSeqStep{args: []string{"checkout", "-b", branch, "develop", "--"}, timeout: gitLocalTimeout})
		case "release":
			if !developExists {
				p.setGitNotice("The develop branch does not exist.", "error")
				return nil, nil
			}
			baseDesc = "develop"
			steps = append(steps, gitSeqStep{args: []string{"checkout", "-b", branch, "develop", "--"}, timeout: gitLocalTimeout})
		case "hotfix":
			if mainBase == "" {
				p.setGitNotice("No main or master branch exists.", "error")
				return nil, nil
			}
			baseDesc = mainBase
			steps = append(steps, gitSeqStep{args: []string{"checkout", "-b", branch, mainBase, "--"}, timeout: gitLocalTimeout})
		}
		t := &gitTask{
			steps: steps,
			done: func(ok bool, failed int, results []gitExec) {
				if !ok {
					p.setGitNotice("Git Flow start failed: "+classifyGitFailure(gitResultAt(results, failed)), "error")
					return
				}
				p.gsetStr("flow_name", "")
				p.setGitNotice("Started "+branch+" from "+baseDesc+".", "success")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
	api.Command("git.flow_finish", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		branch := p.gstr("branch")
		kind := ""
		flowName := ""
		for _, k := range []string{"feature", "release", "hotfix"} {
			if strings.HasPrefix(branch, k+"/") {
				kind = k
				flowName = strings.TrimPrefix(branch, k+"/")
				break
			}
		}
		if kind == "" || flowName == "" {
			p.setGitNotice("Current branch is not a Git Flow branch (feature/*, release/*, hotfix/*).", "error")
			return nil, nil
		}
		if p.gitDirty {
			p.setGitNotice("Commit or stash changes before finishing a Git Flow branch.", "error")
			return nil, nil
		}
		if !hasLocalBranch(p.gitBranches, "develop") {
			p.setGitNotice("The develop branch does not exist.", "error")
			return nil, nil
		}
		mainBase := p.mainlineBranch()
		steps := make([]gitSeqStep, 0, 6)
		preview := ""
		if kind == "feature" {
			preview = "Finish " + branch + " into develop? Merge, delete branch."
			steps = append(steps,
				gitSeqStep{args: []string{"checkout", "develop", "--"}, timeout: gitLocalTimeout},
				gitSeqStep{args: []string{"merge", "--no-edit", branch}, timeout: gitLocalTimeout},
				gitSeqStep{args: []string{"branch", "-d", branch}, timeout: gitLocalTimeout},
			)
		} else {
			if mainBase == "" {
				p.setGitNotice("No main or master branch exists.", "error")
				return nil, nil
			}
			tag := strings.TrimSpace(p.gstr("flow_tag"))
			if tag == "" {
				tag = "v" + flowName
			}
			if !gitSafeBranchName(tag) {
				p.setGitNotice("Invalid tag name.", "error")
				return nil, nil
			}
			if hasTag(p.gitTags, tag) {
				p.setGitNotice("Tag "+tag+" already exists.", "error")
				return nil, nil
			}
			msgPrefix := "Release "
			if kind == "hotfix" {
				msgPrefix = "Hotfix "
			}
			preview = "Finish " + branch + " into " + mainBase + " with annotated tag " + tag + ", merge back into develop, delete branch?"
			steps = append(steps,
				gitSeqStep{args: []string{"checkout", mainBase, "--"}, timeout: gitLocalTimeout},
				gitSeqStep{args: []string{"merge", "--no-edit", branch}, timeout: gitLocalTimeout},
				gitSeqStep{args: []string{"tag", "-a", tag, "-m", msgPrefix + tag}, timeout: gitLocalTimeout},
				gitSeqStep{args: []string{"checkout", "develop", "--"}, timeout: gitLocalTimeout},
				gitSeqStep{args: []string{"merge", "--no-edit", mainBase}, timeout: gitLocalTimeout},
				gitSeqStep{args: []string{"branch", "-d", branch}, timeout: gitLocalTimeout},
			)
		}
		p.setGitConfirm(preview, "Confirm finish flow", func() {
			t := &gitTask{
				steps: steps,
				done: func(ok bool, failed int, results []gitExec) {
					if ok {
						p.gsetStr("flow_name", "")
						p.gsetStr("flow_tag", "")
						p.setGitNotice("Finished "+branch+".", "success")
						return
					}
					res := gitResultAt(results, failed)
					if failed >= 0 && failed < len(steps) && looksLikeConflictRes(res) {
						args := steps[failed].args
						if len(args) > 0 && args[0] == "merge" {
							p.enqueueGitAbort("merge")
							p.setGitNotice("Git Flow finish hit a merge conflict; merge aborted.", "error")
							return
						}
					}
					p.setGitNotice("Git Flow finish failed: "+classifyGitFailure(res), "error")
				},
			}
			p.enqueueGitTask(t)
		})
		return nil, nil
	})
	api.Command("git.flow_integrate", func(ctx context.Context, args []any) (any, error) {
		if !p.requireGitRoot() {
			return nil, nil
		}
		branch := p.gstr("branch")
		if !strings.HasPrefix(branch, "feature/") {
			p.setGitNotice("Integrate develop is available on feature/* branches.", "error")
			return nil, nil
		}
		if !hasLocalBranch(p.gitBranches, "develop") {
			p.setGitNotice("The develop branch does not exist.", "error")
			return nil, nil
		}
		t := &gitTask{
			steps: []gitSeqStep{{args: []string{"merge", "--no-edit", "develop"}, timeout: gitLocalTimeout}},
			done: func(ok bool, failed int, results []gitExec) {
				if ok {
					p.setGitNotice("Integrated develop into "+branch+".", "success")
					return
				}
				res := gitResultAt(results, failed)
				if looksLikeConflictRes(res) {
					p.enqueueGitAbort("merge")
					p.setGitNotice("Merge conflict while integrating develop; merge aborted.", "error")
					return
				}
				p.setGitNotice(classifyGitFailure(res), "error")
			},
		}
		p.enqueueGitTask(t)
		return nil, nil
	})
}

// ---------------------------------------------------------------------------
// Git panel UI description nodes
// ---------------------------------------------------------------------------

func gitActionButton(id, text, label, command string, args ...any) uidesc.DescNode {
	ref := uidesc.CommandRef{Command: command}
	if len(args) > 0 {
		ref.Args = args
	}
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": text, "label": label, "bg": "#242424", "color": explorerText,
			"hoverBg": explorerSelectedBg, "padding": []int{5, 8}, "radius": 6, "fontSize": 11, "shrink": 0,
		},
		On: map[string]uidesc.CommandRef{"click": ref},
	}
}

func gitHeaderIconButton(id, icon, label, command string) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": "", "label": label, "color": explorerTextMuted, "plain": true, "hoverBg": explorerHoverBg,
			"padding": []int{4, 6}, "radius": 6, "fontSize": 12, "gap": 0, "align": "center", "justify": "center",
		},
		Bind: map[string]string{"color": "signal:theme.muted"},
		On:   map[string]uidesc.CommandRef{"click": {Command: command}},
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

func gitTextInputNode(id, signalName, placeholder, label string, extra map[string]any) uidesc.DescNode {
	props := map[string]any{
		"value": "", "placeholder": placeholder, "label": label,
		"bg": "#1f1f1f", "color": explorerText, "fontSize": 11,
		"padding": []int{4, 6}, "radius": 6, "minWidth": 0,
	}
	for k, v := range extra {
		props[k] = v
	}
	return uidesc.DescNode{
		Type:  uidesc.TypeTextInput,
		ID:    id,
		Props: props,
		Bind:  map[string]string{"value": "signal:" + signalName},
	}
}

func gitMarkerNode() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-marker-show",
		Bind: map[string]string{"when": "signal:git.marker_visible"},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeButton,
				ID:   "git-marker",
				Props: map[string]any{
					"text": "", "label": "Open Git panel", "plain": true, "hoverBg": explorerHoverBg,
					"padding": []int{3, 6}, "radius": 10, "gap": 4, "align": "center", "justify": "start",
					"fontSize": 11, "shrink": 0,
				},
				Bind: map[string]string{"label": "signal:git.marker_label"},
				On:   map[string]uidesc.CommandRef{"click": {Command: "graph.open"}},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeIcon,
						ID:    "git-marker-icon",
						Props: map[string]any{"name": "git-branch", "fontSize": float32(12), "color": gitColorAdded, "shrink": 0},
						Bind:  map[string]string{"color": "signal:git.marker_color"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "git-marker-text",
						Props: map[string]any{"text": "", "color": gitColorAdded, "fontSize": 11, "singleLine": true, "maxWidth": 220, "ellipsis": "…"},
						Bind:  map[string]string{"text": "signal:git.marker_text", "color": "signal:git.marker_color"},
					},
				},
			},
		},
	}
}

func gitPane() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-pane-show",
		Bind: map[string]string{"when": "eq:signal:explorer.active_view=git"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-pane",
				Props: map[string]any{"flex": 1, "minWidth": 0, "minHeight": 0, "gap": 0, "bg": explorerBg},
				Bind:  map[string]string{"bg": "signal:theme.sidebar_bg"},
				Children: []uidesc.DescNode{
					gitHeader(),
					gitNoticeBar(),
					gitConfirmBar(),
					gitUnavailableView(),
					gitAvailableContainer(),
				},
			},
		},
	}
}

func gitTabButton(id, text, label, page, bgSignal, colorSignal string) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": text, "label": label, "bg": explorerSelectedBg, "color": explorerTabTextActive,
			"hoverBg": explorerHoverBg, "padding": []int{5, 12}, "radius": 6, "fontSize": 11,
			"shrink": 0, "align": "center", "justify": "center",
		},
		Bind: map[string]string{"bg": "signal:git." + bgSignal, "color": "signal:git." + colorSignal},
		On:   map[string]uidesc.CommandRef{"click": {Command: "git.set_page", Args: []any{page}}},
	}
}

func gitHeader() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-header",
		Props: map[string]any{"gap": 0},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-header-row",
				Props: map[string]any{"padding": []int{6, 8}, "gap": 6, "align": "center"},
				Children: []uidesc.DescNode{
					gitTabButton("git-tab-overview", "Overview", "Git overview page", "overview", "overview_bg", "overview_color"),
					gitTabButton("git-tab-changes", "Changes", "Git changes page", "changes", "changes_bg", "changes_color"),
					{
						Type:  uidesc.TypeBox,
						ID:    "git-header-spacer",
						Props: map[string]any{"flex": 1, "minWidth": 0},
					},
					{
						Type:  uidesc.TypeIcon,
						ID:    "git-header-icon",
						Props: map[string]any{"name": "git-branch", "fontSize": float32(12), "color": gitColorAccent, "shrink": 0},
						Bind:  map[string]string{"color": "signal:git.marker_color"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "git-header-branch",
						Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "bold": true, "singleLine": true, "ellipsis": "…", "maxWidth": 130, "shrink": 0},
						Bind:  map[string]string{"text": "signal:git.branch", "color": "signal:theme.text"},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "git-header-head-show",
						Bind: map[string]string{"when": "signal:git.head"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "git-header-head",
								Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "shrink": 0, "font": "SF Mono, Menlo, monospace"},
								Bind:  map[string]string{"text": "signal:git.head", "color": "signal:theme.muted"},
							},
						},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "git-header-sync",
						Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "singleLine": true, "ellipsis": "…", "maxWidth": 110, "shrink": 0},
						Bind:  map[string]string{"text": "signal:git.sync", "color": "signal:theme.muted"},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "git-header-busy-show",
						Bind: map[string]string{"when": "signal:git.busy"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "git-header-busy",
								Props: map[string]any{"text": "Running git…", "color": gitColorAccent, "fontSize": 10, "shrink": 0},
							},
						},
					},
					gitHeaderIconButton("git-header-refresh", "refresh", "Refresh git", "git.refresh"),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-repos-show",
				Bind: map[string]string{"when": "signal:git.multi_repo"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeRow,
						ID:    "git-repos-row",
						Props: map[string]any{"padding": []int{0, 8, 6, 8}, "gap": 4, "align": "center", "wrap": true},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "git-repos-label",
								Props: map[string]any{"text": "Repositories:", "color": explorerTextMuted, "fontSize": 10, "shrink": 0},
								Bind:  map[string]string{"color": "signal:theme.muted"},
							},
							{
								Type: uidesc.TypeFor,
								ID:   "git-repos-items",
								Bind: map[string]string{"items": "signal:git.repos"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeButton,
										ID:   "git-repo-row",
										Props: map[string]any{
											"text": "", "label": "", "plain": true, "hoverBg": explorerHoverBg, "padding": []int{3, 6},
											"radius": 6, "fontSize": 10, "color": explorerText,
										},
										Bind: map[string]string{"label": "item:switch_label", "text": "item:label", "color": "item:color"},
										On:   map[string]uidesc.CommandRef{"click": {Command: "git.select_repo", Args: []any{"item:path"}}},
									},
								},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    "git-header-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
		},
	}
}

func gitNoticeBar() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-notice-show",
		Bind: map[string]string{"when": "signal:git.notice"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-notice-row",
				Props: map[string]any{"padding": []int{4, 8}, "gap": 6, "align": "center"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "git-notice-text",
						Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 11, "flex": 1, "minWidth": 0, "selectable": true},
						Bind:  map[string]string{"text": "signal:git.notice", "color": "signal:git.notice_color"},
					},
					gitActionButton("git-notice-dismiss", "Dismiss", "Dismiss notice", "git.clear_notice"),
				},
			},
		},
	}
}

func gitConfirmBar() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-confirm-show",
		Bind: map[string]string{"when": "signal:git.confirm"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-confirm-box",
				Props: map[string]any{"padding": []int{6, 8}, "gap": 4, "bg": "#2b1d1d"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "git-confirm-message",
						Props: map[string]any{"text": "", "color": "#f0c0c0", "fontSize": 11, "selectable": true},
						Bind:  map[string]string{"text": "signal:git.confirm"},
					},
					{
						Type:  uidesc.TypeRow,
						ID:    "git-confirm-actions",
						Props: map[string]any{"gap": 4, "align": "center"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeButton,
								ID:   "git-confirm-yes",
								Props: map[string]any{
									"text": "Confirm", "label": "Confirm action", "bg": explorerDanger, "color": "#ffffff",
									"hoverBg": "#a33c2c", "padding": []int{5, 8}, "radius": 6, "fontSize": 11,
								},
								Bind: map[string]string{"label": "signal:git.confirm_label"},
								On:   map[string]uidesc.CommandRef{"click": {Command: "git.confirm_yes"}},
							},
							gitActionButton("git-confirm-no", "Cancel", "Cancel", "git.confirm_no"),
						},
					},
				},
			},
		},
	}
}

func gitUnavailableView() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-unavailable-show",
		Bind: map[string]string{"when": "not:signal:git.available"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-unavailable",
				Props: map[string]any{"padding": 12, "gap": 8},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "git-unavailable-title",
						Props: map[string]any{"text": "Not a Git repository", "color": explorerText, "fontSize": 12, "bold": true},
						Bind:  map[string]string{"color": "signal:theme.text"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "git-unavailable-hint",
						Props: map[string]any{"text": "Select a workspace folder inside a Git repository to use the Git panel.", "color": explorerTextMuted, "fontSize": 11},
						Bind:  map[string]string{"color": "signal:theme.muted"},
					},
					gitActionButton("git-unavailable-refresh", "Refresh", "Refresh git", "git.refresh"),
				},
			},
		},
	}
}

func gitAvailableContainer() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-available-show",
		Bind: map[string]string{"when": "signal:git.available"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-available",
				Props: map[string]any{"flex": 1, "minHeight": 0, "gap": 0},
				Children: []uidesc.DescNode{
					gitOverviewPage(),
					gitChangesPage(),
				},
			},
		},
	}
}

// ---------------------------------------------------------------------------
// Git Overview page: branches/tags sidebar, commit graph, commit details
// ---------------------------------------------------------------------------

func gitOverviewPage() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-overview-page-show",
		Bind: map[string]string{"when": "eq:signal:git.page=overview"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-overview-page",
				Props: map[string]any{"flex": 1, "minHeight": 0, "minWidth": 0, "gap": 0, "align": "stretch"},
				Children: []uidesc.DescNode{
					gitOverviewSidebar(),
					gitVerticalDivider("git-overview-divider-left"),
					gitOverviewCenter(),
					gitVerticalDivider("git-overview-divider-right"),
					gitOverviewDetail(),
				},
			},
		},
	}
}

func gitVerticalDivider(id string) uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeBox,
		ID:    id,
		Props: map[string]any{"width": 1, "bg": explorerBorder},
		Bind:  map[string]string{"bg": "signal:theme.border"},
	}
}

func gitOverviewSidebar() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-overview-sidebar",
		Props: map[string]any{"width": 210, "minHeight": 0, "gap": 0, "bg": explorerBg},
		Bind:  map[string]string{"bg": "signal:theme.sidebar_bg"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-sidebar-header",
				Props: map[string]any{"padding": []int{6, 8}, "gap": 4, "align": "center"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "git-sidebar-title",
						Props: map[string]any{"text": "Branches / tags", "color": explorerText, "fontSize": 11, "bold": true, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"color": "signal:theme.text"},
					},
					gitActionButton("git-flow-toggle", "Git Flow", "Toggle Git Flow", "git.toggle_flow"),
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    "git-sidebar-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
			{
				Type:  uidesc.TypeScroll,
				ID:    "git-sidebar-scroll",
				Props: map[string]any{"flex": 1, "minHeight": 0},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "git-sidebar-column",
						Props: map[string]any{"gap": 8, "padding": []int{4, 6}},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeShow,
								ID:   "git-flow-section-show",
								Bind: map[string]string{"when": "signal:git.flow_open"},
								Children: []uidesc.DescNode{
									gitFlowSection(),
								},
							},
							gitLocalBranchesSection(),
							gitRemoteBranchesSection(),
							gitTagsSection(),
						},
					},
				},
			},
		},
	}
}

func gitFlowSection() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-flow-section",
		Props: map[string]any{"gap": 4, "padding": 6, "radius": 6, "bg": "#1c1c1c", "border": 1, "borderColor": explorerBorder},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-flow-kind-row",
				Props: map[string]any{"gap": 3, "align": "center", "wrap": true},
				Children: []uidesc.DescNode{
					gitActionButton("git-flow-feature", "Feature", "Feature flow", "git.flow_kind", "feature"),
					gitActionButton("git-flow-release", "Release", "Release flow", "git.flow_kind", "release"),
					gitActionButton("git-flow-hotfix", "Hotfix", "Hotfix flow", "git.flow_kind", "hotfix"),
					{
						Type:  uidesc.TypeText,
						ID:    "git-flow-kind-label",
						Props: map[string]any{"text": "", "color": gitColorAccent, "fontSize": 9, "shrink": 0},
						Bind:  map[string]string{"text": "signal:git.flow_kind_label"},
					},
				},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "git-flow-start-row",
				Props: map[string]any{"gap": 3, "align": "center"},
				Children: []uidesc.DescNode{
					gitTextInputNode("git-flow-name", "git.flow_name", "branch name", "Git Flow branch name", map[string]any{"flex": 1}),
					gitActionButton("git-flow-start", "Start", "Start Git Flow", "git.flow_start"),
				},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "git-flow-finish-row",
				Props: map[string]any{"gap": 3, "align": "center"},
				Children: []uidesc.DescNode{
					gitTextInputNode("git-flow-tag", "git.flow_tag", "tag", "Git Flow finish tag", map[string]any{"flex": 1}),
					gitActionButton("git-flow-finish", "Finish", "Finish Git Flow", "git.flow_finish"),
				},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "git-flow-integrate-row",
				Props: map[string]any{"gap": 3, "align": "center"},
				Children: []uidesc.DescNode{
					gitActionButton("git-flow-integrate", "Integrate develop", "Integrate develop", "git.flow_integrate"),
				},
			},
		},
	}
}

func gitLocalBranchesSection() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-local-branches-section",
		Props: map[string]any{"gap": 2},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "git-local-branches-title",
				Props: map[string]any{"text": "Local (0)", "color": explorerTextMuted, "fontSize": 10, "bold": true},
				Bind:  map[string]string{"text": "signal:git.local_branches_title", "color": "signal:theme.muted"},
			},
			{
				Type: uidesc.TypeFor,
				ID:   "git-local-branch-items",
				Bind: map[string]string{"items": "signal:git.local_branches"},
				Children: []uidesc.DescNode{
					gitBranchRow(),
				},
			},
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-branch-create-section",
				Props: map[string]any{"gap": 3, "padding": []int{2, 4}},
				Children: []uidesc.DescNode{
					gitTextInputNode("git-new-branch", "git.new_branch", "New branch", "New branch name", map[string]any{"flex": 1}),
					{
						Type:  uidesc.TypeRow,
						ID:    "git-branch-create-row",
						Props: map[string]any{"gap": 4, "align": "center"},
						Children: []uidesc.DescNode{
							gitActionButton("git-branch-create", "Create", "Create branch", "git.branch_create", false),
							gitActionButton("git-branch-create-switch", "Create & switch", "Create and switch branch", "git.branch_create", true),
						},
					},
				},
			},
		},
	}
}

func gitRemoteBranchesSection() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-remote-branches-section",
		Props: map[string]any{"gap": 2},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "git-remote-branches-title",
				Props: map[string]any{"text": "Remote (0)", "color": explorerTextMuted, "fontSize": 10, "bold": true},
				Bind:  map[string]string{"text": "signal:git.remote_branches_title", "color": "signal:theme.muted"},
			},
			{
				Type: uidesc.TypeFor,
				ID:   "git-remote-branch-items",
				Bind: map[string]string{"items": "signal:git.remote_branches"},
				Children: []uidesc.DescNode{
					gitBranchRow(),
				},
			},
		},
	}
}

func gitTagsSection() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-tags-section",
		Props: map[string]any{"gap": 2},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "git-tags-title",
				Props: map[string]any{"text": "Tags (0)", "color": explorerTextMuted, "fontSize": 10, "bold": true},
				Bind:  map[string]string{"text": "signal:git.tags_title", "color": "signal:theme.muted"},
			},
			{
				Type: uidesc.TypeFor,
				ID:   "git-tag-items",
				Bind: map[string]string{"items": "signal:git.tags"},
				Children: []uidesc.DescNode{
					gitTagRow(),
				},
			},
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-tag-create-section",
				Props: map[string]any{"gap": 3, "padding": []int{2, 4}},
				Children: []uidesc.DescNode{
					gitTextInputNode("git-new-tag", "git.new_tag", "Tag name", "New tag name", map[string]any{"flex": 1}),
					gitTextInputNode("git-new-tag-message", "git.new_tag_message", "Tag message (optional)", "New tag message", map[string]any{"flex": 1}),
					{
						Type:  uidesc.TypeRow,
						ID:    "git-tag-create-row",
						Props: map[string]any{"gap": 4, "align": "center"},
						Children: []uidesc.DescNode{
							gitActionButton("git-tag-create", "Create tag", "Create tag", "git.tag_create"),
							{
								Type:  uidesc.TypeText,
								ID:    "git-tag-target",
								Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 9, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
								Bind:  map[string]string{"text": "signal:git.tag_target", "color": "signal:theme.muted"},
							},
						},
					},
				},
			},
		},
	}
}

func gitBranchRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-branch-row",
		Props: map[string]any{"gap": 1, "padding": []int{2, 4}, "radius": 4},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-branch-line",
				Props: map[string]any{"gap": 4, "align": "center"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeIcon,
						ID:    "git-branch-icon",
						Props: map[string]any{"name": "git-branch", "fontSize": float32(11), "color": explorerTextMuted, "shrink": 0},
						Bind:  map[string]string{"color": "item:color"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "git-branch-label",
						Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"text": "item:label", "color": "item:color"},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "git-branch-head-show",
						Bind: map[string]string{"when": "item:head_badge"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "git-branch-head-badge",
								Props: map[string]any{"text": "HEAD", "color": gitColorAdded, "fontSize": 8, "bold": true, "bg": "#1f3320", "padding": []int{1, 4}, "radius": 4, "shrink": 0},
								Bind:  map[string]string{"text": "item:head_badge"},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "git-branch-actions",
				Props: map[string]any{"gap": 4, "align": "center", "justify": "end"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeShow,
						ID:   "git-branch-switch-show",
						Bind: map[string]string{"when": "item:can_switch"},
						Children: []uidesc.DescNode{
							gitRowActionButton("git-branch-switch", "Switch", "item:switch_label", "git.checkout_branch", "item:name", "item:kind", "item:ref", "item:remote", "item:branch"),
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "git-branch-merge-show",
						Bind: map[string]string{"when": "item:can_merge"},
						Children: []uidesc.DescNode{
							gitRowActionButton("git-branch-merge", "Merge", "item:merge_label", "git.branch_merge", "item:ref", "item:name"),
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   "git-branch-delete-show",
						Bind: map[string]string{"when": "item:can_delete"},
						Children: []uidesc.DescNode{
							gitRowActionButton("git-branch-delete", "Delete", "item:delete_label", "git.branch_delete", "item:ref", "item:kind", "item:name", "item:remote", "item:branch"),
						},
					},
				},
			},
		},
	}
}

func gitTagRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "git-tag-row",
		Props: map[string]any{"gap": 3, "align": "center", "padding": []int{2, 4}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeIcon,
				ID:    "git-tag-icon",
				Props: map[string]any{"name": "file", "fontSize": float32(10), "color": explorerTextMuted, "shrink": 0},
				Bind:  map[string]string{"color": "item:color"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "git-tag-label",
				Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
				Bind:  map[string]string{"text": "item:label", "color": "item:color"},
			},
			gitRowActionButton("git-tag-push", "Push", "item:push_label", "git.tag_push", "item:name"),
			gitRowActionButton("git-tag-delete", "Delete", "item:delete_label", "git.tag_delete", "item:name"),
		},
	}
}

func gitOverviewCenter() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-overview-center",
		Props: map[string]any{"flex": 1, "minWidth": 0, "minHeight": 0, "gap": 0},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-history-filters",
				Props: map[string]any{"padding": []int{6, 8}, "gap": 4},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeRow,
						ID:    "git-history-filter-row1",
						Props: map[string]any{"gap": 4, "align": "center"},
						Children: []uidesc.DescNode{
							gitTextInputNode("git-search", "git.search", "Search message or hash", "Search history", map[string]any{"flex": 1}),
							gitActionButton("git-search-refresh", "Search", "Search commits", "git.search_refresh"),
							gitHeaderIconButton("git-history-refresh", "refresh", "Refresh history", "git.search_refresh"),
						},
					},
					{
						Type:  uidesc.TypeRow,
						ID:    "git-history-filter-row2",
						Props: map[string]any{"gap": 4, "align": "center"},
						Children: []uidesc.DescNode{
							gitTextInputNode("git-search-author", "git.search_author", "All authors", "Filter history by author", map[string]any{"flex": 1}),
							gitTextInputNode("git-search-path", "git.search_path", "File path", "Filter history by path", map[string]any{"flex": 1}),
						},
					},
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    "git-history-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
			{
				Type:  uidesc.TypeScroll,
				ID:    "git-history-scroll",
				Props: map[string]any{"flex": 1, "minHeight": 0},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "git-history-column",
						Props: map[string]any{"gap": 1, "padding": []int{4, 4}},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeFor,
								ID:   "git-history-items",
								Bind: map[string]string{"items": "signal:git.commits"},
								Children: []uidesc.DescNode{
									gitCommitRow(),
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "git-history-empty-show",
								Bind: map[string]string{"when": "not:signal:git.commits"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "git-history-empty",
										Props: map[string]any{"text": "No commits found.", "color": explorerTextMuted, "fontSize": 11, "padding": 8},
										Bind:  map[string]string{"color": "signal:theme.muted"},
									},
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "git-history-more-show",
								Bind: map[string]string{"when": "signal:git.history_has_more"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeRow,
										ID:    "git-history-more-row",
										Props: map[string]any{"padding": []int{4, 4}, "justify": "center"},
										Children: []uidesc.DescNode{
											gitActionButton("git-history-more", "Load more", "Load more commits", "git.load_more"),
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

func gitCommitRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   "git-commit-row",
		Props: map[string]any{
			"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": explorerHoverBg,
			"padding": []int{3, 4}, "radius": 6, "gap": 5, "align": "center", "justify": "start",
			"fontSize": 11, "flex": 1, "minWidth": 0,
		},
		Bind: map[string]string{"label": "item:label"},
		On:   map[string]uidesc.CommandRef{"click": {Command: "git.open_commit", Args: []any{"item:hash"}}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "git-commit-graph",
				Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 11, "font": "SF Mono, Menlo, monospace", "shrink": 0, "singleLine": true},
				Bind:  map[string]string{"text": "item:graph", "color": "signal:theme.muted"},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-commit-refs-show",
				Bind: map[string]string{"when": "item:refs"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "git-commit-refs",
						Props: map[string]any{"text": "", "color": gitColorAdded, "fontSize": 9, "bg": "#1f3320", "padding": []int{1, 4}, "radius": 4, "maxWidth": 110, "singleLine": true, "ellipsis": "…", "shrink": 0},
						Bind:  map[string]string{"text": "item:refs"},
					},
				},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "git-commit-subject",
				Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "singleLine": true, "ellipsis": "…", "flex": 1, "minWidth": 0},
				Bind:  map[string]string{"text": "item:subject", "color": "signal:theme.text"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "git-commit-short",
				Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "font": "SF Mono, Menlo, monospace", "shrink": 0},
				Bind:  map[string]string{"text": "item:short", "color": "signal:theme.muted"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "git-commit-author",
				Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "singleLine": true, "ellipsis": "…", "maxWidth": 70, "shrink": 0},
				Bind:  map[string]string{"text": "item:author", "color": "signal:theme.muted"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "git-commit-date",
				Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "shrink": 0},
				Bind:  map[string]string{"text": "item:date", "color": "signal:theme.muted"},
			},
		},
	}
}

func gitOverviewDetail() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-overview-detail",
		Props: map[string]any{"width": 290, "minHeight": 0, "minWidth": 0, "gap": 0},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeShow,
				ID:   "git-detail-empty-show",
				Bind: map[string]string{"when": "eq:signal:git.detail=none"},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "git-detail-empty",
						Props: map[string]any{"flex": 1, "minHeight": 0, "align": "center", "justify": "center", "gap": 8, "padding": 16},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeIcon,
								ID:    "git-detail-empty-icon",
								Props: map[string]any{"name": "git-branch", "fontSize": float32(24), "color": explorerTextMuted},
								Bind:  map[string]string{"color": "signal:theme.muted"},
							},
							{
								Type:  uidesc.TypeText,
								ID:    "git-detail-empty-text",
								Props: map[string]any{"text": "Select a commit to view details", "color": explorerTextMuted, "fontSize": 11},
								Bind:  map[string]string{"color": "signal:theme.muted"},
							},
						},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-commit-detail-show",
				Bind: map[string]string{"when": "eq:signal:git.detail=commit"},
				Children: []uidesc.DescNode{
					gitCommitDetailPanel(),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-overview-diff-show",
				Bind: map[string]string{"when": "and:eq:signal:git.detail=diff|signal:git.diff_from_commit"},
				Children: []uidesc.DescNode{
					gitDiffPanel("git-overview-diff"),
				},
			},
		},
	}
}

func gitCommitDetailPanel() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-commit-detail",
		Props: map[string]any{"flex": 1, "minHeight": 0, "minWidth": 0, "gap": 0},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-commit-detail-header",
				Props: map[string]any{"padding": []int{4, 8}, "gap": 6, "align": "center"},
				Children: []uidesc.DescNode{
					gitHeaderIconButton("git-commit-back", "arrow-left", "Back", "git.close_detail"),
					{
						Type:  uidesc.TypeText,
						ID:    "git-commit-detail-title",
						Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "bold": true, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"text": "signal:git.detail_title", "color": "signal:theme.text"},
					},
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    "git-commit-detail-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
			{
				Type:  uidesc.TypeScroll,
				ID:    "git-commit-detail-scroll",
				Props: map[string]any{"flex": 1, "minHeight": 0},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "git-commit-detail-column",
						Props: map[string]any{"gap": 8, "padding": []int{6, 8}},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    "git-commit-detail-subtitle",
								Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "singleLine": true, "ellipsis": "…"},
								Bind:  map[string]string{"text": "signal:git.detail_subtitle", "color": "signal:theme.muted"},
							},
							{
								Type:  uidesc.TypeRow,
								ID:    "git-commit-detail-actions",
								Props: map[string]any{"gap": 4, "align": "center", "wrap": true},
								Children: []uidesc.DescNode{
									gitActionButton("git-commit-cherry-pick", "Cherry-pick", "Cherry-pick commit", "git.cherry_pick"),
									gitActionButton("git-commit-revert", "Revert", "Revert commit", "git.revert"),
									gitActionButton("git-commit-checkout", "Checkout", "Checkout commit", "git.checkout_commit"),
									gitActionButton("git-commit-reset-soft", "Reset soft", "Reset soft", "git.reset", "soft"),
									gitActionButton("git-commit-reset-mixed", "Reset mixed", "Reset mixed", "git.reset", "mixed"),
									gitActionButton("git-commit-reset-hard", "Reset hard", "Reset hard", "git.reset", "hard"),
								},
							},
							{
								Type:  uidesc.TypeText,
								ID:    "git-commit-files-title",
								Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "bold": true},
								Bind:  map[string]string{"text": "signal:git.detail_files_title", "color": "signal:theme.muted"},
							},
							{
								Type: uidesc.TypeFor,
								ID:   "git-commit-files-items",
								Bind: map[string]string{"items": "signal:git.detail_files"},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeButton,
										ID:   "git-commit-file-row",
										Props: map[string]any{
											"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": explorerHoverBg,
											"padding": []int{3, 4}, "radius": 5, "fontSize": 11, "flex": 1, "minWidth": 0,
											"align": "center", "justify": "start",
										},
										Bind: map[string]string{"label": "item:open_label", "text": "item:label", "color": "item:color"},
										On:   map[string]uidesc.CommandRef{"click": {Command: "git.open_commit_file", Args: []any{"item:path"}}},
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

// gitDiffPanel builds the unified/split/before/after diff viewer. The prefix
// keeps element ids and CodeView state distinct between the overview and
// changes pages.
func gitDiffPanel(prefix string) uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    prefix + "-panel",
		Props: map[string]any{"flex": 1, "minHeight": 0, "minWidth": 0, "gap": 0},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    prefix + "-header",
				Props: map[string]any{"padding": []int{4, 8}, "gap": 4, "align": "center", "wrap": true},
				Children: []uidesc.DescNode{
					gitHeaderIconButton(prefix+"-back", "arrow-left", "Back", "git.close_detail"),
					{
						Type:  uidesc.TypeText,
						ID:    prefix + "-title",
						Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "bold": true, "flex": 1, "minWidth": 60, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"text": "signal:git.diff_title", "color": "signal:theme.text"},
					},
					{
						Type: uidesc.TypeShow,
						ID:   prefix + "-added-show",
						Bind: map[string]string{"when": "signal:git.diff_added"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    prefix + "-added",
								Props: map[string]any{"text": "", "color": gitColorAdded, "fontSize": 10, "bold": true, "shrink": 0},
								Bind:  map[string]string{"text": "signal:git.diff_added"},
							},
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   prefix + "-deleted-show",
						Bind: map[string]string{"when": "signal:git.diff_deleted"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeText,
								ID:    prefix + "-deleted",
								Props: map[string]any{"text": "", "color": gitColorDeleted, "fontSize": 10, "bold": true, "shrink": 0},
								Bind:  map[string]string{"text": "signal:git.diff_deleted"},
							},
						},
					},
					gitActionButton(prefix+"-mode-unified", "Unified", "Show unified diff", "git.set_diff_mode", "unified"),
					gitActionButton(prefix+"-mode-split", "Split", "Show split diff", "git.set_diff_mode", "split"),
					gitActionButton(prefix+"-mode-before", "Before", "Show diff before", "git.set_diff_mode", "before"),
					gitActionButton(prefix+"-mode-after", "After", "Show diff after", "git.set_diff_mode", "after"),
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    prefix + "-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
			{
				Type:  uidesc.TypeColumn,
				ID:    prefix + "-body",
				Props: map[string]any{"flex": 1, "minHeight": 0, "gap": 0},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeShow,
						ID:   prefix + "-unified-show",
						Bind: map[string]string{"when": "eq:signal:git.diff_mode=unified"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeCodeView,
								ID:   prefix + "-unified",
								Props: map[string]any{
									"text": "", "path": "view.diff", "key": prefix + "-unified",
									"readOnly": true, "wrap": false, "lineNumbers": true, "label": "Diff (unified)",
									"flex": 1, "minHeight": 0,
								},
								Bind: map[string]string{"text": "signal:git.diff_unified"},
							},
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   prefix + "-before-show",
						Bind: map[string]string{"when": "eq:signal:git.diff_mode=before"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeCodeView,
								ID:   prefix + "-before",
								Props: map[string]any{
									"text": "", "readOnly": true, "wrap": false, "lineNumbers": true, "label": "Diff (before)",
									"flex": 1, "minHeight": 0,
								},
								Bind: map[string]string{"text": "signal:git.diff_before", "path": "signal:git.diff_path", "key": "signal:git.diff_title"},
							},
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   prefix + "-after-show",
						Bind: map[string]string{"when": "eq:signal:git.diff_mode=after"},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeCodeView,
								ID:   prefix + "-after",
								Props: map[string]any{
									"text": "", "readOnly": true, "wrap": false, "lineNumbers": true, "label": "Diff (after)",
									"flex": 1, "minHeight": 0,
								},
								Bind: map[string]string{
									"text": "signal:git.diff_after", "path": "signal:git.diff_path", "key": "signal:git.diff_title",
									"diffBase": "signal:git.diff_before", "diffEnabled": "signal:git.diff_has_base",
								},
							},
						},
					},
					{
						Type: uidesc.TypeShow,
						ID:   prefix + "-split-show",
						Bind: map[string]string{"when": "eq:signal:git.diff_mode=split"},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeSplit,
								ID:    prefix + "-split",
								Props: map[string]any{"flex": 1, "minHeight": 0, "percent": true, "size": 50, "reset": 50, "splitGap": 1},
								Children: []uidesc.DescNode{
									{
										Type: uidesc.TypeCodeView,
										ID:   prefix + "-split-before",
										Props: map[string]any{
											"text": "", "readOnly": true, "wrap": false, "lineNumbers": true, "label": "Diff (split before)",
											"flex": 1, "minHeight": 0, "minWidth": 0,
										},
										Bind: map[string]string{"text": "signal:git.diff_before", "path": "signal:git.diff_path", "key": "signal:git.diff_title"},
									},
									{
										Type: uidesc.TypeCodeView,
										ID:   prefix + "-split-after",
										Props: map[string]any{
											"text": "", "readOnly": true, "wrap": false, "lineNumbers": true, "label": "Diff (split after)",
											"flex": 1, "minHeight": 0, "minWidth": 0,
										},
										Bind: map[string]string{
											"text": "signal:git.diff_after", "path": "signal:git.diff_path", "key": "signal:git.diff_title",
											"diffBase": "signal:git.diff_before", "diffEnabled": "signal:git.diff_has_base",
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

// ---------------------------------------------------------------------------
// Git Changes page: change tree, commit box and diff pane
// ---------------------------------------------------------------------------

func gitChangesPage() uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeShow,
		ID:   "git-changes-page-show",
		Bind: map[string]string{"when": "eq:signal:git.page=changes"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeRow,
				ID:    "git-changes-page",
				Props: map[string]any{"flex": 1, "minHeight": 0, "minWidth": 0, "gap": 0, "align": "stretch"},
				Children: []uidesc.DescNode{
					gitChangesSidebar(),
					gitVerticalDivider("git-changes-divider"),
					{
						Type:  uidesc.TypeColumn,
						ID:    "git-changes-detail",
						Props: map[string]any{"flex": 1, "minWidth": 0, "minHeight": 0, "gap": 0},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeShow,
								ID:   "git-change-empty-show",
								Bind: map[string]string{"when": "eq:signal:git.detail=none"},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "git-change-empty",
										Props: map[string]any{"flex": 1, "minHeight": 0, "align": "center", "justify": "center", "gap": 8, "padding": 16},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeIcon,
												ID:    "git-change-empty-icon",
												Props: map[string]any{"name": "file-text", "fontSize": float32(24), "color": explorerTextMuted},
												Bind:  map[string]string{"color": "signal:theme.muted"},
											},
											{
												Type:  uidesc.TypeText,
												ID:    "git-change-empty-text",
												Props: map[string]any{"text": "Select a changed file to view its diff", "color": explorerTextMuted, "fontSize": 11},
												Bind:  map[string]string{"color": "signal:theme.muted"},
											},
										},
									},
								},
							},
							{
								Type: uidesc.TypeShow,
								ID:   "git-change-diff-show",
								Bind: map[string]string{"when": "and:eq:signal:git.detail=diff|not:signal:git.diff_from_commit"},
								Children: []uidesc.DescNode{
									gitDiffPanel("git-change-diff"),
								},
							},
						},
					},
				},
			},
		},
	}
}

func gitChangesSidebar() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-changes-sidebar",
		Props: map[string]any{"width": 330, "minHeight": 0, "gap": 0, "bg": explorerBg},
		Bind:  map[string]string{"bg": "signal:theme.sidebar_bg"},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-changes-summary",
				Props: map[string]any{"padding": []int{6, 8}, "gap": 2},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "git-changes-summary-text",
						Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "bold": true, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"text": "signal:git.summary", "color": "signal:theme.text"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "git-remote-label",
						Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"text": "signal:git.remote_label", "color": "signal:theme.muted"},
					},
				},
			},
			{
				Type:  uidesc.TypeRow,
				ID:    "git-changes-actions",
				Props: map[string]any{"padding": []int{0, 8, 6, 8}, "gap": 4, "align": "center", "wrap": true},
				Children: []uidesc.DescNode{
					gitActionButton("git-stage-all", "Stage all", "Stage all", "git.stage_all"),
					gitActionButton("git-unstage-all", "Unstage all", "Unstage all", "git.unstage_all"),
					gitActionButton("git-discard-all", "Discard all", "Discard all", "git.discard_all"),
					gitActionButton("git-fetch", "Fetch", "Fetch", "git.fetch"),
					gitActionButton("git-pull", "Pull", "Pull", "git.pull"),
					gitActionButton("git-pull-merge", "Pull merge", "Pull merge", "git.pull_merge"),
					{
						Type: uidesc.TypeButton,
						ID:   "git-push",
						Props: map[string]any{
							"text": "Push", "label": "Push", "bg": "#242424", "color": explorerText,
							"hoverBg": explorerSelectedBg, "padding": []int{5, 8}, "radius": 6, "fontSize": 11, "shrink": 0,
						},
						Bind: map[string]string{"text": "signal:git.push_label"},
						On:   map[string]uidesc.CommandRef{"click": {Command: "git.push"}},
					},
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    "git-changes-sidebar-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
			{
				Type:  uidesc.TypeScroll,
				ID:    "git-changes-scroll",
				Props: map[string]any{"flex": 1, "minHeight": 0},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeColumn,
						ID:    "git-changes-column",
						Props: map[string]any{"gap": 8, "padding": []int{4, 6}},
						Children: []uidesc.DescNode{
							{
								Type:  uidesc.TypeColumn,
								ID:    "git-staged-section",
								Props: map[string]any{"gap": 1},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "git-staged-title",
										Props: map[string]any{"text": "Staged changes (0)", "color": explorerTextMuted, "fontSize": 10, "bold": true, "padding": []int{2, 4}},
										Bind:  map[string]string{"text": "signal:git.staged_title", "color": "signal:theme.muted"},
									},
									{
										Type: uidesc.TypeFor,
										ID:   "git-staged-items",
										Bind: map[string]string{"items": "signal:git.staged_tree"},
										Children: []uidesc.DescNode{
											gitChangeTreeRow(),
										},
									},
								},
							},
							{
								Type:  uidesc.TypeColumn,
								ID:    "git-unstaged-section",
								Props: map[string]any{"gap": 1},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "git-unstaged-title",
										Props: map[string]any{"text": "Changes (0)", "color": explorerTextMuted, "fontSize": 10, "bold": true, "padding": []int{2, 4}},
										Bind:  map[string]string{"text": "signal:git.unstaged_title", "color": "signal:theme.muted"},
									},
									{
										Type: uidesc.TypeFor,
										ID:   "git-unstaged-items",
										Bind: map[string]string{"items": "signal:git.changed_tree"},
										Children: []uidesc.DescNode{
											gitChangeTreeRow(),
										},
									},
								},
							},
							{
								Type:  uidesc.TypeColumn,
								ID:    "git-untracked-section",
								Props: map[string]any{"gap": 1},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeText,
										ID:    "git-untracked-title",
										Props: map[string]any{"text": "Untracked files (0)", "color": explorerTextMuted, "fontSize": 10, "bold": true, "padding": []int{2, 4}},
										Bind:  map[string]string{"text": "signal:git.untracked_title", "color": "signal:theme.muted"},
									},
									{
										Type: uidesc.TypeFor,
										ID:   "git-untracked-items",
										Bind: map[string]string{"items": "signal:git.untracked_tree"},
										Children: []uidesc.DescNode{
											gitChangeTreeRow(),
										},
									},
								},
							},
							{
								Type:  uidesc.TypeColumn,
								ID:    "git-stashes-section-show",
								Props: map[string]any{"gap": 0},
								Children: []uidesc.DescNode{
									{
										Type:  uidesc.TypeColumn,
										ID:    "git-stashes-section",
										Props: map[string]any{"gap": 3},
										Children: []uidesc.DescNode{
											{
												Type:  uidesc.TypeText,
												ID:    "git-stashes-title",
												Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "bold": true, "padding": []int{2, 4}},
												Bind:  map[string]string{"text": "signal:git.stashes_title", "color": "signal:theme.muted"},
											},
											{
												Type:  uidesc.TypeRow,
												ID:    "git-stash-input-row",
												Props: map[string]any{"gap": 4, "align": "center"},
												Children: []uidesc.DescNode{
													gitTextInputNode("git-stash-message", "git.stash_message", "Stash message", "Stash message", map[string]any{"flex": 1}),
													gitActionButton("git-stash-push", "Stash", "Stash changes", "git.stash_push"),
												},
											},
											{
												Type: uidesc.TypeFor,
												ID:   "git-stashes-items",
												Bind: map[string]string{"items": "signal:git.stashes"},
												Children: []uidesc.DescNode{
													gitStashRow(),
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
			{
				Type:  uidesc.TypeBox,
				ID:    "git-changes-bottom-divider",
				Props: map[string]any{"height": 1, "bg": explorerBorder},
				Bind:  map[string]string{"bg": "signal:theme.border"},
			},
			{
				Type:  uidesc.TypeColumn,
				ID:    "git-commit-box",
				Props: map[string]any{"gap": 4, "padding": []int{6, 8}, "bg": "#1b1b1b"},
				Children: []uidesc.DescNode{
					{
						Type: uidesc.TypeTextArea,
						ID:   "git-commit-message",
						Props: map[string]any{
							"value": "", "placeholder": "Commit message", "label": "Commit message",
							"lines": []int{2, 5}, "plain": true, "bg": "#151515", "color": explorerText,
							"fontSize": 11, "padding": []int{5, 6}, "radius": 6, "minHeight": 40,
						},
						Bind: map[string]string{"value": "signal:git.message"},
					},
					{
						Type:  uidesc.TypeRow,
						ID:    "git-commit-actions",
						Props: map[string]any{"gap": 4, "align": "center", "wrap": true},
						Children: []uidesc.DescNode{
							{
								Type: uidesc.TypeButton,
								ID:   "git-amend-toggle",
								Props: map[string]any{
									"text": "Amend", "label": "Amend", "bg": "#1f1f1f", "color": explorerTextMuted,
									"hoverBg": explorerSelectedBg, "padding": []int{5, 8}, "radius": 6, "fontSize": 10,
								},
								Bind: map[string]string{"text": "signal:git.amend_label", "color": "signal:git.amend_color"},
								On:   map[string]uidesc.CommandRef{"click": {Command: "git.toggle_amend"}},
							},
							gitActionButton("git-suggest", "AI Suggest", "Suggest commit message", "git.suggest"),
							{
								Type:  uidesc.TypeBox,
								ID:    "git-commit-spacer",
								Props: map[string]any{"flex": 1, "minWidth": 0},
							},
							{
								Type: uidesc.TypeButton,
								ID:   "git-commit",
								Props: map[string]any{
									"text": "Commit", "label": "Commit", "bg": "#3b6fd4", "color": "#ffffff",
									"hoverBg": "#4a7ee0", "padding": []int{5, 10}, "radius": 6, "fontSize": 11, "bold": true, "shrink": 0,
								},
								On: map[string]uidesc.CommandRef{"click": {Command: "git.commit"}},
							},
							gitActionButton("git-commit-push", "Commit & push", "Commit and push", "git.commit_push"),
						},
					},
					gitTextInputNode("git-commit-rules", "git.commit_rules", "Commit writing rules (optional)", "Commit rules", map[string]any{"fontSize": 10}),
				},
			},
		},
	}
}

func gitChangeTreeRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "git-change-tree-item",
		Props: map[string]any{"gap": 0},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeShow,
				ID:   "git-change-folder-show",
				Bind: map[string]string{"when": "item:is_folder"},
				Children: []uidesc.DescNode{
					gitChangeFolderRow(),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-change-file-show",
				Bind: map[string]string{"when": "item:is_file"},
				Children: []uidesc.DescNode{
					gitChangeFileRow(),
				},
			},
		},
	}
}

func gitChangeFolderRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "git-change-folder-row",
		Props: map[string]any{"gap": 4, "align": "center", "padding": []int{3, 4}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeIcon,
				ID:    "git-change-folder-icon",
				Props: map[string]any{"name": "chevron-down", "fontSize": float32(10), "color": explorerTextMuted, "shrink": 0},
				Bind:  map[string]string{"color": "signal:theme.muted"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "git-change-folder-label",
				Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
				Bind:  map[string]string{"text": "item:folder_label", "color": "signal:theme.text"},
			},
			{
				Type:  uidesc.TypeText,
				ID:    "git-change-folder-count",
				Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 9, "shrink": 0},
				Bind:  map[string]string{"text": "item:folder_count", "color": "signal:theme.muted"},
			},
		},
	}
}

func gitChangeFileRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "git-change-file-row",
		Props: map[string]any{"gap": 2, "align": "center", "padding": []int{2, 4, 2, 12}, "radius": 4},
		Children: []uidesc.DescNode{
			{
				Type: uidesc.TypeButton,
				ID:   "git-change-open",
				Props: map[string]any{
					"text": "", "label": "", "plain": true, "hoverable": true, "hoverBg": explorerHoverBg,
					"padding": []int{2, 3}, "radius": 5, "gap": 4, "align": "center", "justify": "start",
					"fontSize": 11, "flex": 1, "minWidth": 0,
				},
				Bind: map[string]string{"label": "item:open_label"},
				On:   map[string]uidesc.CommandRef{"click": {Command: "git.open_change", Args: []any{"item:path", "item:staged"}}},
				Children: []uidesc.DescNode{
					{
						Type:  uidesc.TypeText,
						ID:    "git-change-file-glyph",
						Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 10, "bold": true, "shrink": 0, "width": 12},
						Bind:  map[string]string{"text": "item:status_code", "color": "item:color"},
					},
					{
						Type:  uidesc.TypeIcon,
						ID:    "git-change-file-icon",
						Props: map[string]any{"name": "file", "fontSize": float32(11), "color": explorerTextMuted, "shrink": 0},
						Bind:  map[string]string{"color": "item:color"},
					},
					{
						Type:  uidesc.TypeText,
						ID:    "git-change-file-name",
						Props: map[string]any{"text": "", "color": explorerText, "fontSize": 11, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
						Bind:  map[string]string{"text": "item:file_name", "color": "signal:theme.text"},
					},
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-change-stage-show",
				Bind: map[string]string{"when": "item:can_stage"},
				Children: []uidesc.DescNode{
					gitRowActionButton("git-change-stage", "Stage", "item:stage_label", "git.stage", "item:path"),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-change-unstage-show",
				Bind: map[string]string{"when": "item:can_unstage"},
				Children: []uidesc.DescNode{
					gitRowActionButton("git-change-unstage", "Unstage", "item:unstage_label", "git.unstage", "item:path"),
				},
			},
			{
				Type: uidesc.TypeShow,
				ID:   "git-change-discard-show",
				Bind: map[string]string{"when": "item:can_discard"},
				Children: []uidesc.DescNode{
					gitRowActionButton("git-change-discard", "Discard", "item:discard_label", "git.discard", "item:path", "item:status"),
				},
			},
		},
	}
}

func gitStashRow() uidesc.DescNode {
	return uidesc.DescNode{
		Type:  uidesc.TypeRow,
		ID:    "git-stash-row",
		Props: map[string]any{"gap": 3, "align": "center", "padding": []int{2, 4}},
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "git-stash-label",
				Props: map[string]any{"text": "", "color": explorerTextMuted, "fontSize": 11, "flex": 1, "minWidth": 0, "singleLine": true, "ellipsis": "…"},
				Bind:  map[string]string{"text": "item:label", "color": "item:color"},
			},
			gitRowActionButton("git-stash-apply", "Apply", "item:apply_label", "git.stash_apply", "item:index"),
			gitRowActionButton("git-stash-pop", "Pop", "item:pop_label", "git.stash_pop", "item:index"),
			gitRowActionButton("git-stash-drop", "Drop", "item:drop_label", "git.stash_drop", "item:index"),
		},
	}
}

func gitRowActionButton(id, text, labelBind, command string, args ...any) uidesc.DescNode {
	return uidesc.DescNode{
		Type: uidesc.TypeButton,
		ID:   id,
		Props: map[string]any{
			"text": text, "label": "", "plain": true, "hoverable": true, "hoverBg": explorerHoverBg,
			"padding": []int{2, 5}, "radius": 5, "fontSize": 9, "color": explorerTextMuted, "shrink": 0,
		},
		Bind: map[string]string{"label": labelBind},
		On:   map[string]uidesc.CommandRef{"click": {Command: command, Args: args}},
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
