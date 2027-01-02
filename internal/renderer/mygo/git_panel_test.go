package renderer_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	renderer "loomos/internal/renderer/mygo"
)

func execGitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func configureGitUser(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "config", "user.email", "test@example.com")
	runGit(t, dir, "config", "user.name", "Test")
}

func openGitTab(t *testing.T, h interface {
	SetSignalValue(string, any) error
	SignalValue(string) (any, bool)
	Navigate(string)
}, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click("Open file explorer"); err != nil {
		t.Fatalf("open explorer: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Git tab") })
	if err := tt.Click("Git tab"); err != nil {
		t.Fatalf("click Git tab: %v", err)
	}
	waitFor(t, tt, func() bool {
		avail, ok := h.SignalValue("git.available")
		return ok && avail == true && tt.HasText("Git overview page") && tt.HasText("Toggle Git Flow") && len(signalRows(t, h, "git.branches")) >= 1
	})
}

func openGitChanges(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if err := tt.Click("Git changes page"); err != nil {
		t.Fatalf("open git changes page: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Stage all") })
}

func gitRemoteHead(t *testing.T, dir string) string {
	t.Helper()
	out, err := execGitOutput(dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(out)
}

func TestExplorerGitRemotePushFetchPull(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	remoteDir := t.TempDir()
	runGit(t, remoteDir, "init", "--bare", "-b", "main")

	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	configureGitUser(t, dir)
	writeTestFile(t, filepath.Join(dir, "a.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
	runGit(t, dir, "remote", "add", "origin", remoteDir)

	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	openGitTab(t, h, tt)
	openGitChanges(t, tt)
	waitFor(t, tt, func() bool {
		label, _ := h.SignalValue("git.push_label")
		return label == "Publish branch" && tt.HasText("Publish branch")
	})

	// Publishing a branch without an upstream pushes it and sets tracking.
	if err := tt.Click("Push"); err != nil {
		t.Fatalf("publish click: %v", err)
	}
	waitForWithin(t, tt, 6*time.Second, func() bool {
		upstream, _ := h.SignalValue("git.upstream")
		sync, _ := h.SignalValue("git.sync")
		return upstream == "origin/main" && sync == "In sync"
	})
	localHead := gitRemoteHead(t, dir)
	remoteRef, err := execGitOutput(remoteDir, "rev-parse", "refs/heads/main")
	if err != nil || strings.TrimSpace(remoteRef) != localHead {
		t.Fatalf("remote main = %q err=%v, want %s", remoteRef, err, localHead)
	}

	// Commit & push in one action.
	writeTestFile(t, filepath.Join(dir, "b.txt"), "two\n")
	if _, err := h.ExecCommand(context.Background(), "git.refresh", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool {
		return rowField(signalRows(t, h, "git.unstaged_changes"), "path", "b.txt") != nil && tt.HasText("Stage all")
	})
	if err := tt.Click("Stage all"); err != nil {
		t.Fatalf("stage all: %v", err)
	}
	waitFor(t, tt, func() bool { return len(signalRows(t, h, "git.staged_changes")) == 1 })
	if err := h.SetSignalValue("git.message", "second commit"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Commit and push"); err != nil {
		t.Fatalf("commit and push: %v", err)
	}
	waitForWithin(t, tt, 6*time.Second, func() bool {
		commits := signalRows(t, h, "git.commits")
		remoteRef, _ := execGitOutput(remoteDir, "rev-parse", "refs/heads/main")
		return len(commits) >= 2 && commits[0]["subject"] == "second commit" && strings.TrimSpace(remoteRef) == gitRemoteHead(t, dir) && tt.HasText("Pushed.")
	})
	waitFor(t, tt, func() bool { return tt.HasText("Fetch") })

	// A commit pushed from another clone shows up after Fetch and Pull.
	parent := t.TempDir()
	runGit(t, parent, "clone", remoteDir, "clone")
	cloneDir := filepath.Join(parent, "clone")
	writeTestFile(t, filepath.Join(cloneDir, "remote.txt"), "from clone\n")
	runGit(t, cloneDir, "add", ".")
	runGit(t, cloneDir, "commit", "-m", "remote commit")
	runGit(t, cloneDir, "push", "origin", "main")

	if err := tt.Click("Fetch"); err != nil {
		t.Fatalf("fetch: %v", err)
	}
	waitForWithin(t, tt, 6*time.Second, func() bool {
		sync, _ := h.SignalValue("git.sync")
		return sync == "Behind 1"
	})
	if err := tt.Click("Pull"); err != nil {
		t.Fatalf("pull: %v", err)
	}
	waitForWithin(t, tt, 6*time.Second, func() bool {
		sync, _ := h.SignalValue("git.sync")
		data, err := os.ReadFile(filepath.Join(dir, "remote.txt"))
		return sync == "In sync" && err == nil && string(data) == "from clone\n"
	})
}

func TestExplorerGitFlowFeatureAndRelease(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	configureGitUser(t, dir)
	writeTestFile(t, filepath.Join(dir, "a.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
	runGit(t, dir, "branch", "develop")

	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	openGitTab(t, h, tt)
	if err := tt.Click("Toggle Git Flow"); err != nil {
		t.Fatalf("toggle Git Flow: %v", err)
	}
	waitFor(t, tt, func() bool {
		return len(signalRows(t, h, "git.branches")) >= 2 && tt.HasText("Start Git Flow")
	})

	if err := h.SetSignalValue("git.flow_name", "payment"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Start Git Flow"); err != nil {
		t.Fatalf("start flow: %v", err)
	}
	waitFor(t, tt, func() bool {
		branch, _ := h.SignalValue("git.branch")
		return branch == "feature/payment" && rowField(signalRows(t, h, "git.branches"), "name", "feature/payment") != nil
	})
	writeTestFile(t, filepath.Join(dir, "feature.txt"), "feature\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feature work")
	if _, err := h.ExecCommand(context.Background(), "git.refresh", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool {
		summary, _ := h.SignalValue("git.summary")
		return summary == "Working tree clean"
	})
	if err := tt.Click("Finish Git Flow"); err != nil {
		t.Fatalf("finish flow: %v", err)
	}
	waitFor(t, tt, func() bool {
		confirm, _ := h.SignalValue("git.confirm")
		s, _ := confirm.(string)
		return strings.Contains(s, "Finish feature/payment into develop")
	})
	labelValue, _ := h.SignalValue("git.confirm_label")
	label, _ := labelValue.(string)
	if err := tt.Click(label); err != nil {
		t.Fatalf("confirm finish feature: %v", err)
	}
	waitForWithin(t, tt, 6*time.Second, func() bool {
		branch, _ := h.SignalValue("git.branch")
		develop := rowField(signalRows(t, h, "git.branches"), "name", "develop")
		return branch == "develop" && rowField(signalRows(t, h, "git.branches"), "name", "feature/payment") == nil && develop != nil && develop["head_badge"] == "HEAD"
	})

	// Release flow with an annotated tag on the main line.
	if err := tt.Click("Release flow"); err != nil {
		t.Fatalf("release kind: %v", err)
	}
	if err := h.SetSignalValue("git.flow_name", "1.0.0"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool {
		kind, _ := h.SignalValue("git.flow_kind")
		return kind == "release"
	})
	if err := tt.Click("Start Git Flow"); err != nil {
		t.Fatalf("start release: %v", err)
	}
	waitFor(t, tt, func() bool {
		branch, _ := h.SignalValue("git.branch")
		return branch == "release/1.0.0"
	})
	writeTestFile(t, filepath.Join(dir, "release.txt"), "release\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "release prep")
	if _, err := h.ExecCommand(context.Background(), "git.refresh", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, tt, func() bool {
		summary, _ := h.SignalValue("git.summary")
		return summary == "Working tree clean"
	})
	if err := h.SetSignalValue("git.flow_tag", "v1.0.0"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Finish Git Flow"); err != nil {
		t.Fatalf("finish release: %v", err)
	}
	waitFor(t, tt, func() bool {
		confirm, _ := h.SignalValue("git.confirm")
		s, _ := confirm.(string)
		return strings.Contains(s, "annotated tag v1.0.0")
	})
	labelValue, _ = h.SignalValue("git.confirm_label")
	label, _ = labelValue.(string)
	if err := tt.Click(label); err != nil {
		t.Fatalf("confirm finish release: %v", err)
	}
	waitForWithin(t, tt, 6*time.Second, func() bool {
		branch, _ := h.SignalValue("git.branch")
		return branch == "develop" && rowField(signalRows(t, h, "git.tags"), "name", "v1.0.0") != nil &&
			rowField(signalRows(t, h, "git.branches"), "name", "release/1.0.0") == nil
	})
	if _, err := execGitOutput(dir, "rev-parse", "v1.0.0"); err != nil {
		t.Fatalf("release tag missing: %v", err)
	}
	mainLog, err := execGitOutput(dir, "log", "--format=%s", "main")
	if err != nil || !strings.Contains(mainLog, "release prep") {
		t.Fatalf("release commit missing from main: %v log=%q", err, mainLog)
	}
}

func TestExplorerGitHistorySearchAndActions(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	configureGitUser(t, dir)
	writeTestFile(t, filepath.Join(dir, "a.txt"), "a\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
	writeTestFile(t, filepath.Join(dir, "b.txt"), "b\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "fix bug")
	writeTestFile(t, filepath.Join(dir, "c.txt"), "c\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "feat search")
	runGit(t, dir, "checkout", "-b", "topic")
	writeTestFile(t, filepath.Join(dir, "d.txt"), "d\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "topic change")
	runGit(t, dir, "checkout", "main")

	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	openGitTab(t, h, tt)
	waitFor(t, tt, func() bool {
		return len(signalRows(t, h, "git.commits")) >= 4 && tt.HasText("Search commits")
	})

	if err := h.SetSignalValue("git.search", "fix bug"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Search commits"); err != nil {
		t.Fatalf("search commits: %v", err)
	}
	waitFor(t, tt, func() bool {
		commits := signalRows(t, h, "git.commits")
		return len(commits) == 1 && commits[0]["subject"] == "fix bug"
	})
	if err := h.SetSignalValue("git.search", ""); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("git.search_path", "b.txt"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Search commits"); err != nil {
		t.Fatalf("search path: %v", err)
	}
	waitFor(t, tt, func() bool {
		commits := signalRows(t, h, "git.commits")
		return len(commits) == 1 && commits[0]["subject"] == "fix bug"
	})
	if err := h.SetSignalValue("git.search_path", ""); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Search commits"); err != nil {
		t.Fatalf("clear search: %v", err)
	}
	waitFor(t, tt, func() bool { return len(signalRows(t, h, "git.commits")) >= 4 })

	// Cherry-pick the topic commit onto main.
	commits := signalRows(t, h, "git.commits")
	topic := rowField(commits, "subject", "topic change")
	if topic == nil {
		t.Fatalf("topic commit missing: %#v", commits)
	}
	topicLabel, _ := topic["label"].(string)
	waitFor(t, tt, func() bool { return tt.HasText(topicLabel) })
	if err := tt.Click(topicLabel); err != nil {
		t.Fatalf("open topic commit: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "commit" && tt.HasText("Cherry-pick commit")
	})
	if err := tt.Click("Cherry-pick commit"); err != nil {
		t.Fatalf("cherry-pick: %v", err)
	}
	waitForWithin(t, tt, 5*time.Second, func() bool {
		if _, err := os.Stat(filepath.Join(dir, "d.txt")); err != nil {
			return false
		}
		commits := signalRows(t, h, "git.commits")
		if len(commits) == 0 {
			return false
		}
		subject, _ := commits[0]["subject"].(string)
		refs, _ := commits[0]["refs"].(string)
		return subject == "topic change" && strings.Contains(refs, "main")
	})
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("back from cherry-pick detail: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "none" && tt.HasText("Search commits")
	})

	// Revert the "fix bug" commit.
	commits = signalRows(t, h, "git.commits")
	fixCommit := rowField(commits, "subject", "fix bug")
	if fixCommit == nil {
		t.Fatalf("fix bug commit missing")
	}
	fixLabel, _ := fixCommit["label"].(string)
	waitFor(t, tt, func() bool { return tt.HasText(fixLabel) })
	if err := tt.Click(fixLabel); err != nil {
		t.Fatalf("open fix commit: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "commit" && tt.HasText("Revert commit")
	})
	if err := tt.Click("Revert commit"); err != nil {
		t.Fatalf("revert: %v", err)
	}
	waitForWithin(t, tt, 5*time.Second, func() bool {
		commits := signalRows(t, h, "git.commits")
		if len(commits) < 5 {
			return false
		}
		subject, _ := commits[0]["subject"].(string)
		return strings.Contains(subject, "Revert")
	})
	if err := tt.Click("Back"); err != nil {
		t.Fatalf("back from revert detail: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "none"
	})

	// Reset asks for confirmation and Cancel leaves the branch untouched.
	headBefore := gitRemoteHead(t, dir)
	commits = signalRows(t, h, "git.commits")
	initial := rowField(commits, "subject", "initial")
	if initial == nil {
		t.Fatalf("initial commit missing")
	}
	initialLabel, _ := initial["label"].(string)
	waitFor(t, tt, func() bool { return tt.HasText(initialLabel) })
	if err := tt.Click(initialLabel); err != nil {
		t.Fatalf("open initial commit: %v", err)
	}
	waitFor(t, tt, func() bool {
		detail, _ := h.SignalValue("git.detail")
		return detail == "commit" && tt.HasText("Reset soft")
	})
	if err := tt.Click("Reset soft"); err != nil {
		t.Fatalf("reset soft click: %v", err)
	}
	waitFor(t, tt, func() bool {
		confirm, _ := h.SignalValue("git.confirm")
		s, _ := confirm.(string)
		return strings.Contains(s, "Reset current branch") && tt.HasText("Cancel")
	})
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel reset: %v", err)
	}
	waitFor(t, tt, func() bool {
		confirm, _ := h.SignalValue("git.confirm")
		return confirm == ""
	})
	if got := gitRemoteHead(t, dir); got != headBefore {
		t.Fatalf("HEAD changed after cancel: %s != %s", got, headBefore)
	}

	// Detached checkout and switching back to main.
	if err := tt.Click("Checkout commit"); err != nil {
		t.Fatalf("checkout commit: %v", err)
	}
	waitForWithin(t, tt, 5*time.Second, func() bool {
		branch, _ := h.SignalValue("git.branch")
		return branch == "HEAD (detached)"
	})
	waitFor(t, tt, func() bool {
		return rowField(signalRows(t, h, "git.branches"), "name", "main") != nil && tt.HasText("Switch to main")
	})
	if err := tt.Click("Switch to main"); err != nil {
		t.Fatalf("switch to main: %v", err)
	}
	waitForWithin(t, tt, 5*time.Second, func() bool {
		branch, _ := h.SignalValue("git.branch")
		return branch == "main"
	})
}

func TestExplorerGitMarkerAndFileEditing(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	configureGitUser(t, dir)
	writeTestFile(t, filepath.Join(dir, "notes.txt"), "hello\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")

	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Emit("workspace.changed", map[string]any{"path": dir})
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	waitForWithin(t, tt, 5*time.Second, func() bool {
		visible, _ := h.SignalValue("git.marker_visible")
		text, _ := h.SignalValue("git.marker_text")
		s, _ := text.(string)
		return visible == true && strings.Contains(s, "(main)") && tt.HasText("Open Git panel")
	})

	// Clicking the composer marker opens the explorer on the Git tab.
	if err := tt.Click("Open Git panel"); err != nil {
		t.Fatalf("click marker: %v", err)
	}
	waitFor(t, tt, func() bool {
		open, _ := h.SignalValue("explorer.open")
		view, _ := h.SignalValue("explorer.active_view")
		return open == true && view == "git" && tt.HasText("Git changes page")
	})

	// File editing in the explorer viewer.
	if err := tt.Click("Explorer tab"); err != nil {
		t.Fatalf("Explorer tab: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("notes.txt") })
	if err := tt.Click("notes.txt"); err != nil {
		t.Fatalf("open notes.txt: %v", err)
	}
	waitFor(t, tt, func() bool {
		info, ok := tt.Access("File content")
		return ok && strings.Contains(info.Value, "hello") && tt.HasText("Edit file")
	})
	if err := tt.Click("Edit file"); err != nil {
		t.Fatalf("Edit file: %v", err)
	}
	waitFor(t, tt, func() bool {
		ro, _ := h.SignalValue("explorer.file_read_only")
		info, ok := tt.Access("File content")
		return ro == false && ok && !info.ReadOnly && tt.HasText("Save file")
	})
	if err := h.SetSignalValue("explorer.file_content", "edited\n"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Save file"); err != nil {
		t.Fatalf("Save file: %v", err)
	}
	waitFor(t, tt, func() bool {
		data, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
		ro, _ := h.SignalValue("explorer.file_read_only")
		return err == nil && string(data) == "edited\n" && ro == true && tt.HasText("Saved")
	})

	// Cancel edit reloads the saved content.
	tt.Frame()
	if err := tt.Click("Edit file"); err != nil {
		t.Fatalf("Edit file again: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Cancel edit") })
	if err := h.SetSignalValue("explorer.file_content", "draft\n"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("Cancel edit"); err != nil {
		t.Fatalf("Cancel edit: %v", err)
	}
	waitFor(t, tt, func() bool {
		content, _ := h.SignalValue("explorer.file_content")
		data, err := os.ReadFile(filepath.Join(dir, "notes.txt"))
		return content == "edited\n" && err == nil && string(data) == "edited\n"
	})

	// Blame view annotates each line from HEAD and can be toggled off again.
	waitFor(t, tt, func() bool { return tt.HasText("Show blame") })
	if err := tt.Click("Show blame"); err != nil {
		t.Fatalf("Show blame: %v", err)
	}
	waitFor(t, tt, func() bool {
		visible, _ := h.SignalValue("explorer.file_blame_visible")
		value, _ := h.SignalValue("explorer.file_blame")
		text, _ := value.(string)
		return visible == true && strings.Contains(text, "Test") && strings.Contains(text, "hello") && tt.HasText("Hide blame")
	})
	if err := tt.Click("Hide blame"); err != nil {
		t.Fatalf("Hide blame: %v", err)
	}
	waitFor(t, tt, func() bool {
		visible, _ := h.SignalValue("explorer.file_blame_visible")
		_, ok := tt.Access("File content")
		return visible == false && ok && tt.HasText("Show blame")
	})

	// Outside a repository the Git tab reports that no repository is available.
	plainDir := t.TempDir()
	if err := h.SetSignalValue("workspace.active", plainDir); err != nil {
		t.Fatal(err)
	}
	h.Emit("workspace.changed", map[string]any{"path": plainDir})
	waitForWithin(t, tt, 5*time.Second, func() bool {
		avail, _ := h.SignalValue("git.available")
		return avail == false
	})
	if err := tt.Click("Git tab"); err != nil {
		t.Fatalf("click Git tab outside repo: %v", err)
	}
	waitFor(t, tt, func() bool { return tt.HasText("Not a Git repository") })
}

func TestExplorerGitSuggestCommitMessage(t *testing.T) {
	h, _ := setup(t, "shell", "model-echo", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	configureGitUser(t, dir)
	writeTestFile(t, filepath.Join(dir, "a.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
	writeTestFile(t, filepath.Join(dir, "a.txt"), "two\n")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	openGitTab(t, h, tt)
	openGitChanges(t, tt)
	waitFor(t, tt, func() bool {
		return len(signalRows(t, h, "git.unstaged_changes")) == 1 && tt.HasText("Suggest commit message")
	})
	if err := tt.Click("Suggest commit message"); err != nil {
		t.Fatalf("suggest: %v", err)
	}
	waitForWithin(t, tt, 5*time.Second, func() bool {
		msg, _ := h.SignalValue("git.message")
		s, _ := msg.(string)
		return strings.TrimSpace(s) != ""
	})
}

func TestExplorerGitTabWidthWidensAndRestores(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	writeTestFile(t, filepath.Join(dir, "a.txt"), "one\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "initial")
	if err := h.SetSignalValue("workspace.active", dir); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	openGitTab(t, h, tt)
	waitFor(t, tt, func() bool {
		share, _ := h.SignalValue("explorer.width")
		return signalNumberCheck(share) > 55
	})
	if err := tt.Click("Explorer tab"); err != nil {
		t.Fatalf("Explorer tab: %v", err)
	}
	waitFor(t, tt, func() bool {
		share, _ := h.SignalValue("explorer.width")
		return signalNumberCheck(share) < 25
	})
}

func signalNumberCheck(v any) float64 {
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

func TestExplorerGitMultiRepoSwitcher(t *testing.T) {
	h, _ := setup(t, "shell", "agent", "explorer")
	hub := t.TempDir()
	repoA := filepath.Join(hub, "alpha")
	repoB := filepath.Join(hub, "beta")
	for _, repo := range []string{repoA, repoB} {
		if err := os.MkdirAll(repo, 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, repo, "init", "-b", "main")
		writeTestFile(t, filepath.Join(repo, "file.txt"), "x\n")
		runGit(t, repo, "add", ".")
		runGit(t, repo, "commit", "-m", "init "+filepath.Base(repo))
	}
	runGit(t, repoB, "branch", "feature-beta")

	if err := h.SetSignalValue("workspace.active", hub); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 1600, 1000)
	tt.Frame()
	openGitTab(t, h, tt)
	waitFor(t, tt, func() bool {
		multi, _ := h.SignalValue("git.multi_repo")
		return multi == true && len(signalRows(t, h, "git.repos")) == 2 && tt.HasText("Switch repository beta")
	})
	rootA, _ := h.SignalValue("git.root")
	if rootA != filepath.Clean(repoA) {
		t.Fatalf("initial git.root = %#v, want %s", rootA, repoA)
	}
	if err := tt.Click("Switch repository beta"); err != nil {
		t.Fatalf("switch repository: %v", err)
	}
	waitFor(t, tt, func() bool {
		root, _ := h.SignalValue("git.root")
		return root == filepath.Clean(repoB) && rowField(signalRows(t, h, "git.branches"), "name", "feature-beta") != nil
	})
}
