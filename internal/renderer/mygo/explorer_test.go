package renderer_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/uidesc"
)

func TestExplorerPanelTreeAndFileTabs(t *testing.T) {
	h, l := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("workspace.active_name", filepath.Base(dir)); err != nil {
		t.Fatal(err)
	}

	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()
	if tt.HasText("Explorer") {
		t.Fatal("explorer panel should start collapsed")
	}
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("README.md") && tt.HasText("src")
	})
	if tt.HasText("main.go") {
		t.Fatal("folders should default to collapsed")
	}
	if tt.HasText("Explorer") == false {
		t.Fatal("explorer tab title missing")
	}

	rowsValue, _ := h.SignalValue("explorer.rows")
	rows, _ := rowsValue.([]any)
	var srcRow map[string]any
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if name, _ := row["name"].(string); name == "src" {
			srcRow = row
		}
	}
	if srcRow == nil {
		t.Fatalf("src row missing from explorer.rows: %#v", rowsValue)
	}
	if icon, _ := srcRow["icon"].(string); icon != "folder" {
		t.Fatalf("src icon = %#v, want folder", srcRow["icon"])
	}
	if color, _ := srcRow["color"].(string); color != "#d4d4d4" {
		t.Fatalf("non-git src color = %#v, want default", srcRow["color"])
	}

	// Expanding a folder reveals its children.
	if err := tt.Click("src"); err != nil {
		t.Fatalf("click src: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("main.go") })

	// Clicking a file opens it in a new tab with its content.
	if err := tt.Click("main.go"); err != nil {
		t.Fatalf("click main.go: %v", err)
	}
	waitFor(t, tt, func() bool {
		info, ok := tt.Access("File content")
		return ok && strings.Contains(info.Value, "package main") && info.Bounds.W > 0 && info.Bounds.H > 0 && tt.HasText("Explorer")
	})
	if got, _ := h.SignalValue("explorer.file_path"); got != "src/main.go" {
		t.Fatalf("explorer.file_path = %#v, want src/main.go", got)
	}
	if diff, _ := h.SignalValue("explorer.file_diff"); diff != false {
		t.Fatalf("explorer.file_diff = %#v, want false for non-git workspace", diff)
	}
	if path, _ := h.SignalValue("explorer.active_tab"); path != filepath.Join(dir, "src", "main.go") {
		t.Fatalf("active tab = %#v", path)
	}

	// Returning to the Explorer tab preserves the expanded folder.
	if err := tt.Click("Explorer tab"); err != nil {
		t.Fatalf("click Explorer tab: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("README.md") && tt.HasText("main.go")
	})

	// Collapsing hides descendants again while the file tab keeps its title.
	if err := tt.Click("src"); err != nil {
		t.Fatalf("click src collapse: %v", err)
	}
	waitFor(t, tt, func() bool {
		value, _ := h.SignalValue("explorer.rows")
		rows, _ := value.([]any)
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			if name, _ := row["name"].(string); name == "main.go" {
				return false
			}
		}
		return true
	})

	// Closing the active file tab returns to the tree.
	if err := tt.Click("README.md"); err != nil {
		t.Fatalf("click README.md: %v", err)
	}
	waitFor(t, tt, func() bool {
		info, ok := tt.Access("File content")
		return ok && strings.Contains(info.Value, "# Readme")
	})
	if err := tt.Click("Close README.md"); err != nil {
		t.Fatalf("click close README.md: %v", err)
	}
	waitFor(t, tt, func() bool {
		info, ok := tt.Access("File content")
		return ok && strings.Contains(info.Value, "package main") && !tt.HasText("Close README.md")
	})
	if err := tt.Click("Close main.go"); err != nil {
		t.Fatalf("click close main.go: %v", err)
	}
	waitFor(t, tt, func() bool {
		_, hasEditor := tt.Access("File content")
		return tt.HasText("README.md") && !hasEditor
	})

	// The header toggle collapses the panel.
	if err := tt.Click("Collapse file explorer"); err != nil {
		t.Fatalf("click collapse explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return !tt.HasText("Explorer") })
	if open, _ := h.SignalValue("explorer.open"); open != false {
		t.Fatalf("explorer.open = %#v, want false", open)
	}

	// Unloading the explorer plugin removes its panel and signals.
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("reopen explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Explorer") })
	if err := l.Unload("explorer"); err != nil {
		t.Fatalf("Unload(explorer) = %v", err)
	}
	tt.Frame()
	if tt.HasText("Explorer") {
		t.Fatal("explorer panel still rendered after plugin unload")
	}
	if _, ok := h.SignalValue("explorer.rows"); ok {
		t.Fatal("explorer.rows still registered after plugin unload")
	}
}

func TestExplorerGitStatusColors(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "one\n")
	writeTestFile(t, filepath.Join(dir, "sub", "mod.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")

	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "two\n")
	writeTestFile(t, filepath.Join(dir, "sub", "mod.txt"), "two\n")
	writeTestFile(t, filepath.Join(dir, "newfile.txt"), "new\n")
	runGit(t, dir, "add", "newfile.txt")
	writeTestFile(t, filepath.Join(dir, "untracked.txt"), "untracked\n")

	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		if !tt.HasText("tracked.txt") || !tt.HasText("newfile.txt") || !tt.HasText("untracked.txt") {
			return false
		}
		value, _ := h.SignalValue("explorer.rows")
		rows, _ := value.([]any)
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			if name, _ := row["name"].(string); name == "tracked.txt" {
				color, _ := row["color"].(string)
				return color == "#e2c08d"
			}
		}
		return false
	})

	rowsValue, _ := h.SignalValue("explorer.rows")
	rows, _ := rowsValue.([]any)
	byName := map[string]map[string]any{}
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if name, _ := row["name"].(string); name != "" {
			byName[name] = row
		}
	}
	checkColor := func(name, want string) {
		t.Helper()
		row := byName[name]
		if row == nil {
			t.Fatalf("row %q missing: %#v", name, rowsValue)
		}
		if got, _ := row["color"].(string); got != want {
			t.Fatalf("%s color = %#v, want %q", name, row["color"], want)
		}
	}
	checkColor("tracked.txt", "#e2c08d")
	checkColor("newfile.txt", "#81b88b")
	checkColor("untracked.txt", "#8c8c8c")
	// A folder takes the strongest status among its descendants.
	checkColor("sub", "#e2c08d")

	if err := tt.Click("sub"); err != nil {
		t.Fatalf("click sub: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("mod.txt") })
	rowsValue, _ = h.SignalValue("explorer.rows")
	rows, _ = rowsValue.([]any)
	for _, raw := range rows {
		row, _ := raw.(map[string]any)
		if name, _ := row["name"].(string); name == "mod.txt" {
			if got, _ := row["color"].(string); got != "#e2c08d" {
				t.Fatalf("mod.txt color = %#v, want modified orange", row["color"])
			}
			return
		}
	}
	t.Fatalf("mod.txt row missing: %#v", rowsValue)
}

func TestExplorerRefreshesOnWorkspaceChange(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dirA := t.TempDir()
	dirB := t.TempDir()
	writeTestFile(t, filepath.Join(dirA, "alpha.txt"), "alpha\n")
	writeTestFile(t, filepath.Join(dirB, "beta.txt"), "beta\n")
	if err := h.SetSignalValue("workspace.active", dirA); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("alpha.txt") })

	if err := h.SetSignalValue("workspace.active", dirB); err != nil {
		t.Fatal(err)
	}
	h.Emit("workspace.changed", map[string]any{"path": dirB})
	waitFor(t, tt, func() bool {
		return tt.HasText("beta.txt") && !tt.HasText("alpha.txt")
	})
}

func TestTextFontAndSelectableStyleProps(t *testing.T) {
	tree := uidesc.DescNode{
		Type: uidesc.TypeColumn,
		ID:   "font-test-root",
		Children: []uidesc.DescNode{
			{
				Type:  uidesc.TypeText,
				ID:    "font-test-text",
				Props: map[string]any{"text": "mono text", "font": "SF Mono, Menlo, monospace", "selectable": true, "fontSize": 12},
			},
		},
	}
	r := renderer.NewStatic(tree)
	tt := ui.NewTester(r.View, 300, 120)
	tt.Frame()
	if !tt.HasText("mono text") {
		t.Fatalf("styled text not rendered; texts=%q", tt.Texts())
	}
}

func TestCodeViewNodeExposesStructuredViewerAPI(t *testing.T) {
	tree := uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "codeview-test-root",
		Props: map[string]any{"fill": true},
		Children: []uidesc.DescNode{{
			Type: uidesc.TypeCodeView,
			ID:   "codeview-test-node",
			Props: map[string]any{
				"text":        "package main\n\nfunc main() {}\n",
				"path":        "main.go",
				"readOnly":    true,
				"lineNumbers": true,
				"label":       "API code view",
				"diffBase":    "package main\n",
				"diffEnabled": true,
				"flex":        1,
				"minHeight":   0,
			},
		}},
	}
	r := renderer.NewStatic(tree)
	tt := ui.NewTester(r.View, 640, 360)
	tt.Frame()
	info, ok := tt.Access("API code view")
	if !ok {
		t.Fatalf("code view not accessible; texts=%q", tt.Texts())
	}
	if !info.ReadOnly {
		t.Fatal("code view default/readOnly API did not report read-only")
	}
	if !strings.Contains(info.Value, "func main()") {
		t.Fatalf("code view value = %q, want file content", info.Value)
	}
	if info.Bounds.W <= 0 || info.Bounds.H <= 0 {
		t.Fatalf("code view bounds = %+v, want visible area", info.Bounds)
	}
}

func TestExplorerFileDiffBaseFromGit(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init")
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "two\n")
	writeTestFile(t, filepath.Join(dir, "untracked.txt"), "new\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("tracked.txt") && tt.HasText("untracked.txt")
	})
	if err := tt.Click("tracked.txt"); err != nil {
		t.Fatalf("click tracked.txt: %v", err)
	}
	waitFor(t, tt, func() bool {
		diff, _ := h.SignalValue("explorer.file_diff")
		base, _ := h.SignalValue("explorer.file_base")
		info, ok := tt.Access("File content")
		return diff == true && base == "one\n" && ok && strings.Contains(info.Value, "two")
	})
	if err := tt.Click("Explorer tab"); err != nil {
		t.Fatalf("click Explorer tab: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("untracked.txt") })
	if err := tt.Click("untracked.txt"); err != nil {
		t.Fatalf("click untracked.txt: %v", err)
	}
	waitFor(t, tt, func() bool {
		diff, _ := h.SignalValue("explorer.file_diff")
		base, _ := h.SignalValue("explorer.file_base")
		info, ok := tt.Access("File content")
		return diff == true && base == "" && ok && strings.Contains(info.Value, "new")
	})
}

func TestExplorerFileDiffBasePreservesBlankLines(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init")
	committed := "one\n\ntwo\n\nthree\n"
	writeTestFile(t, filepath.Join(dir, "notes.txt"), committed)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")
	writeTestFile(t, filepath.Join(dir, "notes.txt"), "one\n\nchanged\n\nthree\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("notes.txt") })
	if err := tt.Click("notes.txt"); err != nil {
		t.Fatalf("click notes.txt: %v", err)
	}
	waitFor(t, tt, func() bool {
		diff, _ := h.SignalValue("explorer.file_diff")
		base, _ := h.SignalValue("explorer.file_base")
		return diff == true && base == committed
	})
}

func TestExplorerFileDiffRefreshesAfterCommit(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init")
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "two\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("tracked.txt") })
	if err := tt.Click("tracked.txt"); err != nil {
		t.Fatalf("click tracked.txt: %v", err)
	}
	waitFor(t, tt, func() bool {
		diff, _ := h.SignalValue("explorer.file_diff")
		base, _ := h.SignalValue("explorer.file_base")
		return diff == true && base == "one\n"
	})
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "second")

	// Reopening the file must recompute the base from the new HEAD instead of
	// reusing the pre-commit snapshot.
	if err := tt.Click("Explorer tab"); err != nil {
		t.Fatalf("click Explorer tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("tracked.txt"); err != nil {
		t.Fatalf("click tracked.txt again: %v", err)
	}
	waitFor(t, tt, func() bool {
		content, _ := h.SignalValue("explorer.file_content")
		base, _ := h.SignalValue("explorer.file_base")
		diff, _ := h.SignalValue("explorer.file_diff")
		return content == "two\n" && base == "two\n" && diff == true
	})

	// A commit while the file stays open refreshes the tree status and the
	// gutter base without a manual reload.
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "three\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "third")
	waitForWithin(t, tt, 5*time.Second, func() bool {
		content, _ := h.SignalValue("explorer.file_content")
		base, _ := h.SignalValue("explorer.file_base")
		if content != "three\n" || base != "three\n" {
			return false
		}
		rowsValue, _ := h.SignalValue("explorer.rows")
		rows, _ := rowsValue.([]any)
		for _, raw := range rows {
			row, _ := raw.(map[string]any)
			if name, _ := row["name"].(string); name == "tracked.txt" {
				color, _ := row["color"].(string)
				return color == "#d4d4d4"
			}
		}
		return false
	})
}

func waitForWithin(t *testing.T, tt *ui.Tester, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	tt.Frame()
	if !cond() {
		t.Fatalf("condition not met within %v; texts=%q", timeout, tt.Texts())
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, fmt.Sprint(string(out)))
	}
}

func TestExplorerLargeFileTruncatesSafely(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	line := "0123456789abcdef0123456789abcdef\n"
	big := strings.Repeat(line, 12000)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("big.txt") })
	if err := tt.Click("big.txt"); err != nil {
		t.Fatalf("click big.txt: %v", err)
	}
	waitFor(t, tt, func() bool {
		value, _ := h.SignalValue("explorer.file_meta")
		meta, _ := value.(string)
		return strings.Contains(meta, "truncated")
	})
	if tt.HasText("Unable to render UI") {
		t.Fatalf("large file produced a render error; texts=%q", tt.Texts())
	}
	value, _ := h.SignalValue("explorer.file_content")
	content, _ := value.(string)
	if len(content) == 0 || len(content) > 300*1024 {
		t.Fatalf("truncated viewer content length = %d", len(content))
	}
}

func TestSidebarAndExplorerDividersResize(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "a.txt"), "a\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()

	// Drag the divider between session history and chat to the right.
	tt.Press(240, 300)
	tt.Move(300, 300)
	tt.Frame()
	tt.Release(300, 300)
	tt.Frame()
	tt.Frame()
	sidebarWidth, _ := h.SignalValue("shell.sidebar_width")
	gotSidebar, ok := sidebarWidth.(float64)
	if !ok || gotSidebar < 280 || gotSidebar > 320 {
		t.Fatalf("sidebar width after drag = %#v, want near 300", sidebarWidth)
	}

	// Opening the explorer uses the session history width by default.
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("a.txt") })
	explorerWidth, _ := h.SignalValue("explorer.width")
	gotExplorer, ok := explorerWidth.(float64)
	if !ok || gotExplorer != gotSidebar {
		t.Fatalf("default explorer width = %#v, want sidebar width %v", explorerWidth, gotSidebar)
	}

	// Drag the divider between chat and explorer to the left to widen it.
	dividerX := float32(1280 - gotExplorer)
	tt.Press(dividerX, 300)
	tt.Move(dividerX-70, 300)
	tt.Frame()
	tt.Release(dividerX-70, 300)
	tt.Frame()
	tt.Frame()
	explorerWidth, _ = h.SignalValue("explorer.width")
	gotExplorer, ok = explorerWidth.(float64)
	if !ok || gotExplorer < gotSidebar+40 || gotExplorer > gotSidebar+100 {
		t.Fatalf("explorer width after drag = %#v, want about %v", explorerWidth, gotSidebar+70)
	}

	// Both widths survive closing and reopening the panel.
	if err := tt.Click("Collapse file explorer"); err != nil {
		t.Fatalf("click collapse explorer: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click reopen explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("a.txt") })
	explorerWidth, _ = h.SignalValue("explorer.width")
	if got, _ := explorerWidth.(float64); got != gotExplorer {
		t.Fatalf("explorer width after reopen = %#v, want %v", explorerWidth, gotExplorer)
	}
}

func TestCodeViewDiffBaseRendersGutterChangeColors(t *testing.T) {
	tree := uidesc.DescNode{
		Type:  uidesc.TypeColumn,
		ID:    "diffbase-test-root",
		Props: map[string]any{"fill": true},
		Children: []uidesc.DescNode{{
			Type: uidesc.TypeCodeView,
			ID:   "diffbase-test-view",
			Props: map[string]any{
				"text":        "one\nchanged\nthree\nfour\n",
				"path":        "notes.txt",
				"diffBase":    "one\ntwo\nthree\n",
				"diffEnabled": true,
				"label":       "Diff base test",
				"flex":        1,
			},
		}},
	}
	r := renderer.NewStatic(tree)
	tt := ui.NewTester(r.View, 500, 300)
	tt.Frame()
	img := tt.Image()
	if img == nil {
		t.Fatal("no rendered image")
	}
	green, amber := 0, 0
	b := img.Bounds()
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < 80 && x < b.Dx(); x++ {
			r16, g16, b16, _ := img.At(x, y).RGBA()
			r, g, bb := int(r16>>8), int(g16>>8), int(b16>>8)
			if g > 140 && g > r+30 && g > bb+20 {
				green++
			}
			if r > 180 && g > 150 && bb < 180 && r > bb+40 && g > bb+20 {
				amber++
			}
		}
	}
	if green == 0 {
		t.Fatalf("no added-line gutter color found (green=%d amber=%d)", green, amber)
	}
	if amber == 0 {
		t.Fatalf("no modified-line gutter color found (green=%d amber=%d)", green, amber)
	}
}

func TestSidebarMinWidthAndExplorerFirstOpenWidth(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "a.txt"), "a\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1280, 720)
	tt.Frame()

	// Dragging below half the default width clamps at 120.
	tt.Press(240, 300)
	tt.Move(20, 300)
	tt.Frame()
	tt.Release(20, 300)
	tt.Frame()
	tt.Frame()
	raw, _ := h.SignalValue("shell.sidebar_width")
	minWidth, ok := raw.(float64)
	if !ok || minWidth < 119 || minWidth > 122 {
		t.Fatalf("sidebar width after dragging below min = %#v, want ~120", raw)
	}

	// First explorer open matches the current sidebar width.
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		rawExplorer, _ := h.SignalValue("explorer.width")
		got, ok := rawExplorer.(float64)
		return ok && got == minWidth
	})
}

func TestExplorerResyncsOnReopenAndWidensInLargeWindow(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "a.txt"), "a\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1920, 1080)
	tt.Frame()

	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("explorer.open")
		width, _ := h.SignalValue("explorer.width")
		return open == true && width == float64(240)
	})
	if err := tt.Click("Collapse file explorer"); err != nil {
		t.Fatalf("collapse explorer: %v", err)
	}
	tt.Frame()

	// Resize the sidebar while explorer stayed at its initial width setting.
	tt.Press(240, 400)
	tt.Move(400, 400)
	tt.Frame()
	tt.Release(400, 400)
	tt.Frame()
	tt.Frame()
	rawSidebar, _ := h.SignalValue("shell.sidebar_width")
	sidebarWidth, _ := rawSidebar.(float64)
	if sidebarWidth < 390 || sidebarWidth > 410 {
		t.Fatalf("sidebar width after drag = %#v, want ~400", rawSidebar)
	}

	// Reopening without manual explorer resize syncs to the new sidebar width.
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("reopen explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		raw, _ := h.SignalValue("explorer.width")
		width, _ := raw.(float64)
		return width == sidebarWidth
	})

	// In a large/fullscreen window the explorer widens far past the old 640 cap.
	divider := float32(1920) - float32(sidebarWidth)
	tt.Press(divider, 400)
	tt.Move(divider-500, 400)
	tt.Frame()
	tt.Release(divider-500, 400)
	tt.Frame()
	tt.Frame()
	rawExplorer, _ := h.SignalValue("explorer.width")
	explorerWidth, _ := rawExplorer.(float64)
	if explorerWidth <= 640 {
		t.Fatalf("explorer width after widening = %#v, want > 640", rawExplorer)
	}
}
