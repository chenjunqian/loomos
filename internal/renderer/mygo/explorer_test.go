package renderer_test

import (
	"context"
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

func splitterCenters(tt *ui.Tester) []float32 {
	var xs []float32
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleSplitter && info.Bounds.W > 0 && info.Bounds.H > 0 {
			xs = append(xs, info.Bounds.X+info.Bounds.W/2)
		}
	}
	return xs
}

func nearPx(got, want, tolerance float32) bool {
	d := got - want
	if d < 0 {
		d = -d
	}
	return d <= tolerance
}

func signalNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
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

	// The sidebar opens at 20% of the window width.
	dividers := splitterCenters(tt)
	if len(dividers) != 1 {
		t.Fatalf("splitters before opening explorer = %v, want 1", dividers)
	}
	if !nearPx(dividers[0], 1280*0.2, 3) {
		t.Fatalf("initial sidebar width = %v, want 20%% of 1280 = 256", dividers[0])
	}

	// Drag the divider between session history and chat to the right.
	tt.Press(dividers[0], 300)
	tt.Move(330, 300)
	tt.Frame()
	tt.Release(330, 300)
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	if !nearPx(dividers[0], 330, 8) {
		t.Fatalf("sidebar divider after drag = %v, want near 330", dividers[0])
	}
	sidebarWidth := dividers[0]
	sidebarShare, _ := h.SignalValue("shell.sidebar_width")
	if got, ok := sidebarShare.(float64); !ok || got < 24 || got > 28 {
		t.Fatalf("sidebar share after drag = %#v, want near 25.8%%", sidebarShare)
	}

	// Opening the explorer uses the session history width by default.
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("a.txt") })
	dividers = splitterCenters(tt)
	if len(dividers) != 2 {
		t.Fatalf("splitters after opening explorer = %v, want 2", dividers)
	}
	explorerWidth := float32(1280) - dividers[1]
	if !nearPx(explorerWidth, sidebarWidth, 6) {
		t.Fatalf("default explorer width = %v, want sidebar width %v (dividers=%v)", explorerWidth, sidebarWidth, dividers)
	}

	// Drag the divider between chat and explorer to the left to widen it.
	tt.Press(dividers[1], 300)
	tt.Move(dividers[1]-70, 300)
	tt.Frame()
	tt.Release(dividers[1]-70, 300)
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	widened := float32(1280) - dividers[1]
	if !nearPx(widened, sidebarWidth+70, 10) {
		t.Fatalf("explorer width after drag = %v, want about %v", widened, sidebarWidth+70)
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
	dividers = splitterCenters(tt)
	if got := float32(1280) - dividers[1]; !nearPx(got, widened, 3) {
		t.Fatalf("explorer width after reopen = %v, want %v", got, widened)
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

	// Dragging below the minimum clamps the session history at 120 DIPs.
	dividers := splitterCenters(tt)
	tt.Press(dividers[0], 300)
	tt.Move(20, 300)
	tt.Frame()
	tt.Release(20, 300)
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	minWidth := dividers[0]
	if !nearPx(minWidth, 120, 6) {
		t.Fatalf("sidebar width after dragging below min = %v, want ~120", minWidth)
	}

	// First explorer open matches the current sidebar width.
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		centers := splitterCenters(tt)
		if len(centers) != 2 {
			return false
		}
		return nearPx(float32(1280)-centers[1], minWidth, 6)
	})
}

func TestSidePanelsScaleWithWindowWidth(t *testing.T) {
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
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		centers := splitterCenters(tt)
		return len(centers) == 2 && tt.HasText("a.txt")
	})

	check := func(windowW float32, wantSidebar, wantExplorer float32) {
		t.Helper()
		tt.SetSize(int(windowW), 720)
		tt.Frame()
		tt.Frame()
		centers := splitterCenters(tt)
		if len(centers) != 2 {
			t.Fatalf("window %.0f: splitters = %v, want 2", windowW, centers)
		}
		sidebar := centers[0]
		explorer := windowW - centers[1]
		if !nearPx(sidebar, wantSidebar, 6) {
			t.Fatalf("window %.0f: sidebar width = %v, want %v", windowW, sidebar, wantSidebar)
		}
		if !nearPx(explorer, wantExplorer, 6) {
			t.Fatalf("window %.0f: explorer width = %v, want %v", windowW, explorer, wantExplorer)
		}
	}

	// Both side panels keep the same share of the window at every size.
	// On small windows the default is floored at 240 DIPs (the previous
	// default width), capped at 25% of the window so the chat stays usable.
	check(960, 240, 240)
	check(1280, 256, 256)
	check(1920, 384, 384)
	check(2560, 512, 512)
	check(560, 140, 140)
	// Percentages are kept as shares; window resizing never converts them
	// into pixels or bumps the page structure.
	sidebarShare, _ := h.SignalValue("shell.sidebar_width")
	if got, ok := signalNumber(sidebarShare); !ok || !nearPx(float32(got), 20, 0.5) {
		t.Fatalf("sidebar share after resizes = %#v, want 20", sidebarShare)
	}
	explorerShare, _ := h.SignalValue("explorer.width")
	if got, ok := signalNumber(explorerShare); !ok || !nearPx(float32(got), 20, 0.5) {
		t.Fatalf("explorer share after resizes = %#v, want 20", explorerShare)
	}

	// A sidebar drag and collapse change the content room, but the explorer
	// stays a 20% share of the whole window width.
	tt.SetSize(1280, 720)
	tt.Frame()
	tt.Frame()
	dividers := splitterCenters(tt)
	tt.Press(dividers[0], 300)
	tt.Move(400, 300)
	tt.Frame()
	tt.Release(400, 300)
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	if !nearPx(dividers[0], 400, 8) {
		t.Fatalf("sidebar width after drag at 1280 = %v, want ~400", dividers[0])
	}
	if got := float32(1280) - dividers[1]; !nearPx(got, 1280*0.2, 8) {
		t.Fatalf("explorer width after sidebar drag = %v, want 20%% of 1280 = 256", got)
	}
	if _, err := h.ExecCommand(context.Background(), "shell.toggle_sidebar", nil); err != nil {
		t.Fatalf("collapse sidebar: %v", err)
	}
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	if !nearPx(dividers[0], 56, 5) {
		t.Fatalf("collapsed sidebar width = %v, want 56", dividers[0])
	}
	if got := float32(1280) - dividers[1]; !nearPx(got, 1280*0.2, 8) {
		t.Fatalf("explorer width with sidebar collapsed = %v, want 20%% of 1280 = 256", got)
	}
}

func TestSidebarDefaultFloorPreservesLaunchWidthAndAllowsDragOverride(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "a.txt"), "a\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		centers := splitterCenters(tt)
		return len(centers) == 2 && tt.HasText("a.txt")
	})
	dividers := splitterCenters(tt)
	if !nearPx(dividers[0], 240, 6) || !nearPx(float32(960)-dividers[1], 240, 6) {
		t.Fatalf("default panels at 960 = %v and %v, want 240 each", dividers[0], 960-dividers[1])
	}

	// The default floor does not stop dragging the sidebar down to firstMin.
	tt.Press(dividers[0], 300)
	tt.Move(120, 300)
	tt.Frame()
	tt.Release(120, 300)
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	if !nearPx(dividers[0], 120, 8) {
		t.Fatalf("sidebar width after dragging below floor = %v, want ~120", dividers[0])
	}
	if got := float32(960) - dividers[1]; !nearPx(got, 240, 8) {
		t.Fatalf("explorer width after sidebar drag at 960 = %v, want floored default 240", got)
	}

	// Double-clicking the divider resets the sidebar back to the floored default.
	tt.ClickAt(dividers[0], 300)
	tt.ClickAt(dividers[0], 300)
	tt.Frame()
	tt.Frame()
	if got := splitterCenters(tt)[0]; !nearPx(got, 240, 6) {
		t.Fatalf("sidebar width after reset = %v, want floored default 240", got)
	}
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
		share, _ := h.SignalValue("explorer.width")
		got, ok := signalNumber(share)
		return open == true && ok && nearPx(float32(got), 20, 0.5)
	})
	dividers := splitterCenters(tt)
	if len(dividers) != 2 || !nearPx(float32(1920)-dividers[1], dividers[0], 6) {
		t.Fatalf("initial side panels = %v, want equal widths (sidebar ~384)", dividers)
	}
	if err := tt.Click("Collapse file explorer"); err != nil {
		t.Fatalf("collapse explorer: %v", err)
	}
	tt.Frame()

	// Resize the sidebar while explorer stayed at its initial width setting.
	dividers = splitterCenters(tt)
	tt.Press(dividers[0], 400)
	tt.Move(500, 400)
	tt.Frame()
	tt.Release(500, 400)
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	sidebarWidth := dividers[0]
	if !nearPx(sidebarWidth, 500, 8) {
		t.Fatalf("sidebar width after drag = %v, want ~500", sidebarWidth)
	}

	// Reopening without manual explorer resize syncs to the new sidebar width.
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("reopen explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		centers := splitterCenters(tt)
		if len(centers) != 2 {
			return false
		}
		return nearPx(float32(1920)-centers[1], sidebarWidth, 6)
	})

	// In a large/fullscreen window the explorer widens far past the old 640 cap.
	dividers = splitterCenters(tt)
	tt.Press(dividers[1], 400)
	tt.Move(dividers[1]-500, 400)
	tt.Frame()
	tt.Release(dividers[1]-500, 400)
	tt.Frame()
	tt.Frame()
	dividers = splitterCenters(tt)
	explorerWidth := float32(1920) - dividers[1]
	if explorerWidth <= 640 {
		t.Fatalf("explorer width after widening = %v, want > 640 (dividers=%v)", explorerWidth, dividers)
	}
}

func signalRows(t *testing.T, h interface{ SignalValue(string) (any, bool) }, name string) []map[string]any {
	t.Helper()
	value, ok := h.SignalValue(name)
	if !ok {
		return nil
	}
	raw, _ := value.([]any)
	rows := make([]map[string]any, 0, len(raw))
	for _, entry := range raw {
		row, _ := entry.(map[string]any)
		if row != nil {
			rows = append(rows, row)
		}
	}
	return rows
}

func rowField(rows []map[string]any, key, want string) map[string]any {
	for _, row := range rows {
		if got, _ := row[key].(string); got == want {
			return row
		}
	}
	return nil
}

func TestExplorerGitTabChangesAndCommit(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init commit")
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "two\n")
	writeTestFile(t, filepath.Join(dir, "newfile.txt"), "new\n")
	runGit(t, dir, "add", "newfile.txt")
	writeTestFile(t, filepath.Join(dir, "untracked.txt"), "untracked\n")

	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("click open explorer: %v", err)
	}
	waitFor(t, tt, func() bool {
		return tt.HasText("tracked.txt") && tt.HasText("Git")
	})
	tabsValue, _ := h.SignalValue("explorer.tabs")
	tabs, _ := tabsValue.([]any)
	if len(tabs) < 2 {
		t.Fatalf("explorer.tabs = %#v, want Explorer and Git tabs", tabsValue)
	}
	first, _ := tabs[0].(map[string]any)
	second, _ := tabs[1].(map[string]any)
	if title, _ := first["title"].(string); title != "Explorer" {
		t.Fatalf("first tab = %#v, want Explorer", first)
	}
	if title, _ := second["title"].(string); title != "Git" {
		t.Fatalf("second tab = %#v, want Git", second)
	}

	if err := tt.Click("Git tab"); err != nil {
		t.Fatalf("click Git tab: %v", err)
	}
	waitFor(t, tt, func() bool {
		available, _ := h.SignalValue("git.available")
		return available == true && tt.HasText("Git overview page")
	})
	if err := tt.Click("Git changes page"); err != nil {
		t.Fatalf("click Git changes page: %v", err)
	}
	waitFor(t, tt, func() bool {
		available, _ := h.SignalValue("git.available")
		staged := signalRows(t, h, "git.staged_changes")
		unstaged := signalRows(t, h, "git.unstaged_changes")
		return available == true && len(staged) == 1 && len(unstaged) == 2 && tt.HasText("Staged changes (1)")
	})
	if branch, _ := h.SignalValue("git.branch"); branch != "main" {
		t.Fatalf("git.branch = %#v, want main", branch)
	}

	// Opening a change shows its unified diff and side views.
	if err := tt.Click("Open change tracked.txt (unstaged)"); err != nil {
		t.Fatalf("open change: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		unified, _ := h.SignalValue("git.diff_unified")
		s, _ := unified.(string)
		return detail == "diff" && strings.Contains(s, "-one") && strings.Contains(s, "+two") && tt.HasText("Diff (unified)")
	})
	if err := tt.Click("Show diff after"); err != nil {
		t.Fatalf("show after: %v", err)
	}
	waitFor(t, tt, func() bool {
		mode, _ := h.SignalValue("git.diff_mode")
		info, ok := tt.Access("Diff (after)")
		return mode == "after" && ok && strings.Contains(info.Value, "two")
	})
	if err := tt.Click("Show diff before"); err != nil {
		t.Fatalf("show before: %v", err)
	}
	waitFor(t, tt, func() bool {
		mode, _ := h.SignalValue("git.diff_mode")
		info, ok := tt.Access("Diff (before)")
		return mode == "before" && ok && strings.Contains(info.Value, "one")
	})
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("back from diff: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "none" && tt.HasText("Staged changes (1)")
	})

	// Staging, committing and amending.
	if err := tt.Click("Stage untracked.txt"); err != nil {
		t.Fatalf("stage untracked: %v", err)
	}
	waitFor(t, tt, func() bool {
		return len(signalRows(t, h, "git.staged_changes")) == 2 && tt.HasText("Staged changes (2)")
	})
	if err := tt.Click("Stage all"); err != nil {
		t.Fatalf("stage all: %v", err)
	}
	waitFor(t, tt, func() bool {
		return len(signalRows(t, h, "git.staged_changes")) == 3 && len(signalRows(t, h, "git.unstaged_changes")) == 0 && tt.HasText("Staged changes (3)")
	})
	if err := h.SetSignalValue("git.message", "test: commit changes"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Commit"); err != nil {
		t.Fatalf("commit: %v", err)
	}
	waitFor(t, tt, func() bool {
		summary, _ := h.SignalValue("git.summary")
		msg, _ := h.SignalValue("git.message")
		commits := signalRows(t, h, "git.commits")
		return summary == "Working tree clean" && msg == "" && len(commits) >= 2 && commits[0]["subject"] == "test: commit changes"
	})

	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "three\n")
	waitForWithin(t, tt, 5*time.Second, func() bool {
		return len(signalRows(t, h, "git.unstaged_changes")) == 1
	})
	if err := tt.Click("Stage all"); err != nil {
		t.Fatalf("stage all amend: %v", err)
	}
	waitFor(t, tt, func() bool { return len(signalRows(t, h, "git.staged_changes")) == 1 })
	if err := tt.Click("Amend"); err != nil {
		t.Fatalf("toggle amend: %v", err)
	}
	if err := h.SetSignalValue("git.message", "test: amended commit"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Commit"); err != nil {
		t.Fatalf("commit amend: %v", err)
	}
	waitFor(t, tt, func() bool {
		commits := signalRows(t, h, "git.commits")
		return len(commits) == 2 && commits[0]["subject"] == "test: amended commit"
	})

	// Discarding a working-tree change asks for confirmation first.
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "discard me\n")
	waitForWithin(t, tt, 5*time.Second, func() bool {
		return rowField(signalRows(t, h, "git.unstaged_changes"), "path", "tracked.txt") != nil && tt.HasText("Discard tracked.txt")
	})
	if err := tt.Click("Discard tracked.txt"); err != nil {
		t.Fatalf("discard click: %v", err)
	}
	waitFor(t, tt, func() bool {
		confirm, _ := h.SignalValue("git.confirm")
		s, _ := confirm.(string)
		return strings.Contains(s, "Discard changes in tracked.txt")
	})
	data, err := os.ReadFile(filepath.Join(dir, "tracked.txt"))
	if err != nil || string(data) != "discard me\n" {
		t.Fatalf("discard ran before confirmation: %q err=%v", string(data), err)
	}
	labelValue, _ := h.SignalValue("git.confirm_label")
	label, _ := labelValue.(string)
	if err := tt.Click(label); err != nil {
		t.Fatalf("confirm discard (%q): %v", label, err)
	}
	waitFor(t, tt, func() bool {
		data, readErr := os.ReadFile(filepath.Join(dir, "tracked.txt"))
		return readErr == nil && string(data) == "three\n" && len(signalRows(t, h, "git.unstaged_changes")) == 0
	})

	// Stash push, apply and drop.
	writeTestFile(t, filepath.Join(dir, "tracked.txt"), "stash me\n")
	waitForWithin(t, tt, 5*time.Second, func() bool { return len(signalRows(t, h, "git.unstaged_changes")) == 1 })
	if err := h.SetSignalValue("git.stash_message", "wip stash"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Stash changes"); err != nil {
		t.Fatalf("stash push: %v", err)
	}
	waitFor(t, tt, func() bool {
		stashes := signalRows(t, h, "git.stashes")
		status, _ := h.SignalValue("git.summary")
		return len(stashes) == 1 && status == "Working tree clean" && tt.HasText("Stashes (1)")
	})
	if err := tt.Click("Apply stash@{0}"); err != nil {
		t.Fatalf("stash apply: %v", err)
	}
	waitFor(t, tt, func() bool {
		return rowField(signalRows(t, h, "git.unstaged_changes"), "path", "tracked.txt") != nil && tt.HasText("Open change tracked.txt (unstaged)")
	})
	if err := tt.Click("Drop stash@{0}"); err != nil {
		t.Fatalf("stash drop: %v", err)
	}
	waitFor(t, tt, func() bool {
		confirm, _ := h.SignalValue("git.confirm")
		s, _ := confirm.(string)
		return strings.Contains(s, "Drop stash@{0}")
	})
	labelValue, _ = h.SignalValue("git.confirm_label")
	label, _ = labelValue.(string)
	if err := tt.Click(label); err != nil {
		t.Fatalf("confirm drop stash (%q): %v", label, err)
	}
	waitFor(t, tt, func() bool { return len(signalRows(t, h, "git.stashes")) == 0 })

	// Overview page: commit graph, commit detail, file diff and back navigation.
	if err := tt.Click("Git overview page"); err != nil {
		t.Fatalf("Git overview page: %v", err)
	}
	waitFor(t, tt, func() bool {
		commits := signalRows(t, h, "git.commits")
		return len(commits) >= 2 && tt.HasText("test: amended commit")
	})
	commits := signalRows(t, h, "git.commits")
	firstLabel, _ := commits[0]["label"].(string)
	if err := tt.Click(firstLabel); err != nil {
		t.Fatalf("open commit %q: %v", firstLabel, err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		files := signalRows(t, h, "git.detail_files")
		return detail == "commit" && len(files) > 0
	})
	files := signalRows(t, h, "git.detail_files")
	trackedRow := rowField(files, "path", "tracked.txt")
	if trackedRow == nil {
		t.Fatalf("tracked.txt missing from commit files: %#v", files)
	}
	fileLabel, _ := trackedRow["open_label"].(string)
	waitFor(t, tt, func() bool { return tt.HasText(fileLabel) })
	if err := tt.Click(fileLabel); err != nil {
		t.Fatalf("open commit file %q: %v", fileLabel, err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		unified, _ := h.SignalValue("git.diff_unified")
		s, _ := unified.(string)
		return detail == "diff" && strings.Contains(s, "three") && tt.HasText("Show unified diff")
	})
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("back to commit: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "commit"
	})
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("back from commit: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "none"
	})

	// Tags and branches in the overview sidebar.
	if err := tt.Click("Git overview page"); err != nil {
		t.Fatalf("Git overview page: %v", err)
	}
	waitFor(t, tt, func() bool { return len(signalRows(t, h, "git.branches")) >= 1 })
	if err := h.SetSignalValue("git.new_tag", "v0.1.0"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Create tag"); err != nil {
		t.Fatalf("create tag: %v", err)
	}
	waitFor(t, tt, func() bool {
		return rowField(signalRows(t, h, "git.tags"), "name", "v0.1.0") != nil && tt.HasText("Delete tag v0.1.0")
	})
	if err := tt.Click("Delete tag v0.1.0"); err != nil {
		t.Fatalf("delete tag click: %v", err)
	}
	waitFor(t, tt, func() bool {
		confirm, _ := h.SignalValue("git.confirm")
		s, _ := confirm.(string)
		return strings.Contains(s, "Delete tag v0.1.0")
	})
	labelValue, _ = h.SignalValue("git.confirm_label")
	label, _ = labelValue.(string)
	if err := tt.Click(label); err != nil {
		t.Fatalf("confirm delete tag: %v", err)
	}
	waitFor(t, tt, func() bool { return len(signalRows(t, h, "git.tags")) == 0 })

	if err := h.SetSignalValue("git.new_branch", "feature/demo"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Create and switch branch"); err != nil {
		t.Fatalf("create and switch branch: %v", err)
	}
	waitFor(t, tt, func() bool {
		branch, _ := h.SignalValue("git.branch")
		row := rowField(signalRows(t, h, "git.branches"), "name", "feature/demo")
		return branch == "feature/demo" && row != nil && row["head_badge"] == "HEAD" && tt.HasText("feature/demo") && tt.HasText("Switch to main")
	})
	if err := tt.Click("Switch to main"); err != nil {
		t.Fatalf("switch to main: %v", err)
	}
	waitFor(t, tt, func() bool {
		branch, _ := h.SignalValue("git.branch")
		return branch == "main" && tt.HasText("Delete branch feature/demo")
	})
	if err := tt.Click("Delete branch feature/demo"); err != nil {
		t.Fatalf("delete branch click: %v", err)
	}
	waitFor(t, tt, func() bool {
		return rowField(signalRows(t, h, "git.branches"), "name", "feature/demo") == nil
	})
}
