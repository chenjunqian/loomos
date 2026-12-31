package renderer_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"loomos/internal/agentrt"
	renderer "loomos/internal/renderer/mygo"
	"loomos/internal/sessionstore"
)

func scrollFollowTimeline(count int) []any {
	items := make([]any, 0, count)
	for i := 0; i < count; i++ {
		isUser := i%2 == 0
		role := "assistant"
		if isUser {
			role = "user"
		}
		items = append(items, map[string]any{
			"kind":         "text",
			"block_id":     fmt.Sprintf("scroll-follow-%d", i),
			"role":         role,
			"text":         fmt.Sprintf("Scroll follow message %d", i),
			"is_text":      true,
			"is_user":      isUser,
			"is_agent":     !isUser,
			"is_final":     false,
			"final":        true,
			"done":         true,
			"is_assistant": !isUser,
		})
	}
	return items
}

func scrollFollowVisible(tt *ui.Tester, text string) bool {
	info, ok := tt.Access(text)
	return ok && info.Bounds.W > 0 && info.Bounds.H > 0
}

func TestSessionHistoryFollowsLatestMessageUntilUserScrolls(t *testing.T) {
	h, _ := setup(t, "shell", "model-echo", "agent")
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)

	if err := h.SetSignalValue("agent.empty", false); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("agent.timeline", scrollFollowTimeline(40)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Frame()
	if tt.FramePending() {
		t.Fatal("auto-follow keeps requesting frames while idle at the latest message")
	}

	latest := "Scroll follow message 39"
	if !scrollFollowVisible(tt, latest) {
		t.Fatalf("latest message is not visible initially; texts tail=%q", tailTexts(tt.Texts(), 8))
	}
	if scrollFollowVisible(tt, "Scroll follow message 0") {
		t.Fatal("oldest message should be scrolled out of view initially")
	}

	// Scrolling away from the end disables auto-follow.
	tt.Scroll(650, 300, 0, -300)
	tt.Frame()
	if scrollFollowVisible(tt, latest) {
		t.Fatal("latest message still visible after scrolling up")
	}
	items := scrollFollowTimeline(41)
	if err := h.SetSignalValue("agent.timeline", items); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	next := "Scroll follow message 40"
	if scrollFollowVisible(tt, next) {
		t.Fatal("auto-follow should be disabled after user scrolls up")
	}

	// Scrolling back down to the latest message enables auto-follow again.
	tt.Scroll(650, 300, 0, 20000)
	tt.Frame()
	if !scrollFollowVisible(tt, next) {
		t.Fatal("latest message not visible after scrolling to the end")
	}
	items = append(items, scrollFollowTimeline(42)[41:]...)
	if err := h.SetSignalValue("agent.timeline", items); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !scrollFollowVisible(tt, "Scroll follow message 41") {
		t.Fatal("auto-follow did not resume after scrolling back to the latest message")
	}
	if tt.FramePending() {
		t.Fatal("auto-follow keeps requesting frames after settling at the latest message")
	}
}

func TestSessionHistoryAutoFollowResetsOnSessionSwitchAndResize(t *testing.T) {
	h, _ := setup(t, "shell", "model-echo", "agent")
	dir := t.TempDir()
	h.SetStateRoot(dir)
	store, err := sessionstore.New(sessionstore.DefaultRoot(dir))
	if err != nil {
		t.Fatal(err)
	}
	rt := agentrt.New(h, store, agentrt.Options{ProjectorInterval: 5 * time.Millisecond})
	t.Cleanup(rt.Close)
	recA, err := rt.NewSession("Session A", dir, "test.ui")
	if err != nil {
		t.Fatal(err)
	}
	recB, err := rt.NewSession("Session B", dir, "test.ui")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.SwitchSession(recA.ID); err != nil {
		t.Fatal(err)
	}
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)

	if err := h.SetSignalValue("agent.empty", false); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("agent.timeline", scrollFollowTimeline(40)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()

	// Scroll away in the old session.
	tt.Scroll(650, 300, 0, -300)
	tt.Frame()
	if scrollFollowVisible(tt, "Scroll follow message 39") {
		t.Fatal("latest message still visible after scrolling up")
	}

	// Switching sessions resets follow and shows the new session's latest message.
	if _, err := rt.SwitchSession(recB.ID); err != nil {
		t.Fatal(err)
	}
	if active, _ := h.SignalValue("agent.active.session"); active != recB.ID {
		t.Fatalf("agent.active.session = %#v, want %q", active, recB.ID)
	}
	if err := h.SetSignalValue("agent.timeline", scrollFollowTimeline(55)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !scrollFollowVisible(tt, "Scroll follow message 54") {
		t.Fatal("new session did not scroll to its latest message")
	}

	// Shrinking the viewport while pinned keeps the latest message visible.
	tt.SetSize(960, 400)
	tt.Frame()
	if !scrollFollowVisible(tt, "Scroll follow message 54") {
		t.Fatal("latest message not visible after resize while pinned")
	}
	if tt.FramePending() {
		t.Fatal("auto-follow keeps requesting frames after resize settles")
	}
}

func TestSessionHistoryFollowsWhenComposerShrinksViewport(t *testing.T) {
	h, _ := setup(t, "shell", "model-echo", "agent")
	h.Navigate("agent")
	r := renderer.New(h)
	tt := ui.NewTester(r.View, 960, 640)

	if err := h.SetSignalValue("agent.empty", false); err != nil {
		t.Fatal(err)
	}
	if err := h.SetSignalValue("agent.timeline", scrollFollowTimeline(40)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !scrollFollowVisible(tt, "Scroll follow message 39") {
		t.Fatal("latest message not visible initially")
	}

	// Grow the composer inside the fixed-size window, shrinking the history
	// viewport without any history scroll or window resize.
	before, ok := tt.Find("Agent composer")
	if !ok {
		t.Fatalf("agent composer not found; texts=%q", tt.Texts())
	}
	draft := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight"
	if err := h.SetSignalValue("agent.draft", draft); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	after, ok := tt.Find("Agent composer")
	if !ok {
		t.Fatalf("agent composer not found after draft; texts=%q", tt.Texts())
	}
	if after.H <= before.H+10 {
		t.Fatalf("composer height %v -> %v, expected it to grow", before.H, after.H)
	}
	if !scrollFollowVisible(tt, "Scroll follow message 39") {
		t.Fatal("latest message not visible after composer grew")
	}

	// New messages keep following in the smaller viewport.
	if err := h.SetSignalValue("agent.timeline", scrollFollowTimeline(41)); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !scrollFollowVisible(tt, "Scroll follow message 40") {
		t.Fatal("auto-follow stopped after composer grew")
	}
	if tt.FramePending() {
		t.Fatal("auto-follow keeps requesting frames after composer growth settles")
	}
}

func tailTexts(texts []string, n int) []string {
	if len(texts) > n {
		return texts[len(texts)-n:]
	}
	return texts
}
