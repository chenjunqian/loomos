package agentrt

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	textSegmentTarget = 8192
	textSegmentSoft   = 6144

	ToolFoldBytes        = 4096
	ToolFoldLines        = 40
	ToolPreviewHeadLines = 20
	ToolPreviewTailLines = 20
)

type block struct {
	kind    string
	blockID string
	role    string

	segments    []string
	tail        string
	done        bool
	collapsed   bool
	durationMS  int64
	segmentKind string

	// tool_call
	callID        string
	name          string
	category      string
	toolStatus    string
	args          any
	outputPreview string
	outputFull    string
	blobID        string
	outputBlobRef string
	outputBytes   int64
	totalLines    int
	truncated     bool
	expanded      bool
	diff          any
	outputLoaded  bool

	// interaction
	requestID         string
	interactionKind   string
	title             string
	detail            string
	interactionStatus string
	resolution        string
	options           []map[string]any

	// plan
	steps []any

	// metrics
	metrics map[string]any

	// ext
	extType string
	payload any

	// error/status
	state   string
	message string
	code    string
}

func (b *block) appendText(delta string) {
	if delta == "" {
		return
	}
	b.tail += delta
	for {
		cut := segmentSplitPoint(b.tail)
		if cut <= 0 {
			break
		}
		cut = utf8SafeCut(b.tail, cut)
		if cut <= 0 {
			break
		}
		b.segments = append(b.segments, b.tail[:cut])
		b.tail = b.tail[cut:]
	}
}

func segmentSplitPoint(s string) int {
	if len(s) < textSegmentSoft {
		return -1
	}
	limit := len(s)
	if limit > textSegmentTarget {
		limit = textSegmentTarget
	}
	if idx := strings.LastIndexByte(s[:limit], '\n'); idx+1 >= textSegmentSoft {
		return idx + 1
	}
	if len(s) >= textSegmentTarget {
		return textSegmentTarget
	}
	return -1
}

func utf8SafeCut(s string, cut int) int {
	if cut <= 0 || cut >= len(s) {
		return cut
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return cut
}

func (b *block) fullText() string {
	if len(b.segments) == 0 {
		return b.tail
	}
	var sb strings.Builder
	for _, seg := range b.segments {
		sb.WriteString(seg)
	}
	sb.WriteString(b.tail)
	return sb.String()
}

func interactionBlockKey(requestID string) string {
	if requestID == "" {
		return "interaction:"
	}
	return "interaction:" + requestID
}

func safeBlobID(callID string) string {
	var b strings.Builder
	for _, r := range callID {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		b.WriteString("blob")
	}
	return b.String() + ".log"
}

func countContentLines(s string) int {
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

func headTailPreview(s string, headN, tailN int) string {
	lines := countContentLines(s)
	if lines <= headN+tailN {
		return s
	}
	head := firstLines(s, headN)
	tail := lastLines(s, tailN)
	omitted := lines - headN - tailN
	return head + fmt.Sprintf("\n... (%d lines omitted) ...\n", omitted) + tail
}

func firstLines(s string, n int) string {
	if n <= 0 {
		return ""
	}
	pos := 0
	for i := 0; i < n; i++ {
		idx := strings.IndexByte(s[pos:], '\n')
		if idx < 0 {
			return s
		}
		pos += idx + 1
	}
	return strings.TrimSuffix(s[:pos], "\n")
}

func lastLines(s string, n int) string {
	if n <= 0 {
		return ""
	}
	end := len(s)
	if strings.HasSuffix(s, "\n") {
		end--
	}
	if end < 0 {
		return ""
	}
	pos := end
	for i := 0; i < n; i++ {
		idx := strings.LastIndexByte(s[:pos], '\n')
		if idx < 0 {
			return s[:end]
		}
		pos = idx
	}
	if pos < len(s) && s[pos] == '\n' {
		pos++
	}
	return s[pos:end]
}

func (st *sessionState) findBlockLocked(id string) *block {
	if id == "" {
		return nil
	}
	if b := st.blockByID[id]; b != nil {
		return b
	}
	if b := st.blockByID["interaction:"+id]; b != nil {
		return b
	}
	if b := st.blockByID["text:"+id]; b != nil {
		return b
	}
	if b := st.blockByID["thought:"+id]; b != nil {
		return b
	}
	if b := st.blockByID["ext:"+id]; b != nil {
		return b
	}
	for _, b := range st.blocks {
		if b.callID != "" && b.callID == id {
			return b
		}
		if b.requestID != "" && b.requestID == id {
			return b
		}
		if b.blockID == id {
			return b
		}
	}
	return nil
}

func (st *sessionState) ensureTextBlockLocked(kind, blockID, role string) *block {
	if blockID == "" {
		if st.turnID != "" {
			blockID = st.turnID + ":" + kind + ":" + role
		} else {
			blockID = kind + ":" + role
		}
	}
	key := kind + ":" + blockID
	if b := st.blockByID[key]; b != nil {
		return b
	}
	b := &block{kind: kind, blockID: blockID, role: role, collapsed: kind == "thought"}
	st.blocks = append(st.blocks, b)
	st.blockByID[key] = b
	return b
}

func (st *sessionState) ensureBlockLocked(key, kind, blockID string) *block {
	if b := st.blockByID[key]; b != nil {
		return b
	}
	b := &block{
		kind:      kind,
		blockID:   blockID,
		collapsed: kind == "thought" || kind == "tool_call" || kind == "plan" || kind == "ext",
	}
	st.blocks = append(st.blocks, b)
	st.blockByID[key] = b
	return b
}

func (r *Runtime) applyToolOutputLocked(sessionID string, b *block, content string, appendMode bool) {
	if appendMode {
		content = b.outputPreview + content
	}
	totalBytes := len(content)
	totalLines := countContentLines(content)
	b.outputBytes = int64(totalBytes)
	b.totalLines = totalLines
	if totalBytes > ToolFoldBytes || totalLines > ToolFoldLines {
		b.truncated = true
		b.outputPreview = headTailPreview(content, ToolPreviewHeadLines, ToolPreviewTailLines)
		b.blobID = safeBlobID(b.callID)
		b.outputBlobRef = b.blobID
		if r.store != nil {
			r.syncProviders()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = r.store.PutBlob(ctx, sessionID, b.blobID, []byte(content))
			cancel()
		}
	} else {
		b.truncated = false
		b.outputPreview = content
		b.blobID = ""
		b.outputBlobRef = ""
	}
	b.outputLoaded = true
}

func (r *Runtime) projectBlocksLocked(st *sessionState, windowed bool) []map[string]any {
	turns := r.projectTurnsLocked(st)
	total := 0
	for _, turn := range turns {
		total += len(turn)
	}
	all := make([]map[string]any, 0, total)
	for _, turn := range turns {
		all = append(all, turn...)
	}
	if windowed {
		win := st.window
		if win <= 0 {
			win = r.windowBlocks
		}
		if len(all) > win {
			all = all[len(all)-win:]
		}
	}
	return all
}

func (r *Runtime) projectTurnsLocked(st *sessionState) [][]map[string]any {
	if len(st.blocks) == 0 {
		return nil
	}
	var blockTurns [][]*block
	var cur []*block
	for _, b := range st.blocks {
		if b.kind == "text" && b.role == "user" && len(cur) > 0 {
			blockTurns = append(blockTurns, cur)
			cur = nil
		}
		cur = append(cur, b)
	}
	if len(cur) > 0 {
		blockTurns = append(blockTurns, cur)
	}

	inProgress := st.status == "running" || st.status == "waiting_interaction" || st.status == "cancelling"
	out := make([][]map[string]any, 0, len(blockTurns))
	for ti, turnBlocks := range blockTurns {
		isLast := ti == len(blockTurns)-1
		completed := !isLast || !inProgress
		if !completed {
			items := make([]map[string]any, 0, len(turnBlocks))
			for _, b := range turnBlocks {
				items = append(items, projectBlock(st, b)...)
			}
			out = append(out, items)
			continue
		}

		startIdx := 0
		turnKey := fmt.Sprintf("turn:%d", ti)
		var items []map[string]any
		if len(turnBlocks) > 0 && turnBlocks[0].kind == "text" && turnBlocks[0].role == "user" {
			turnKey = "turn:" + turnBlocks[0].blockID
			items = append(items, projectBlock(st, turnBlocks[0])...)
			startIdx = 1
		}

		finalTextIdx := -1
		for i := len(turnBlocks) - 1; i >= startIdx; i-- {
			b := turnBlocks[i]
			if b.kind == "text" && b.role != "user" && strings.TrimSpace(b.fullText()) != "" {
				finalTextIdx = i
				break
			}
		}

		thoughts, tools, notes, plans, resolved, notices := 0, 0, 0, 0, 0, 0
		for i := startIdx; i < len(turnBlocks); i++ {
			b := turnBlocks[i]
			if i == finalTextIdx || b.kind == "error" || b.kind == "metrics" {
				continue
			}
			if b.kind == "interaction" && isPendingInteraction(b) {
				continue
			}
			switch b.kind {
			case "thought":
				thoughts++
			case "tool_call":
				tools++
			case "text":
				if b.role != "user" && strings.TrimSpace(b.fullText()) != "" {
					notes++
				}
			case "plan":
				plans++
			case "interaction":
				resolved++
			case "ext":
				notices++
			}
		}

		totalSteps := thoughts + tools + notes + plans + resolved + notices
		if totalSteps == 0 {
			for i := startIdx; i < len(turnBlocks); i++ {
				items = append(items, projectBlock(st, turnBlocks[i])...)
			}
			out = append(out, items)
			continue
		}

		expanded := st.turnExpanded != nil && st.turnExpanded[turnKey]
		summary := turnSummaryText(thoughts, tools, notes, plans, resolved, notices)
		items = append(items, map[string]any{
			"kind":            "turn_summary",
			"block_id":        turnKey,
			"turn_key":        turnKey,
			"is_turn_summary": true,
			"is_collapsed":    !expanded,
			"expanded":        expanded,
			"step_count":      totalSteps,
			"summary_text":    summary,
			"header_text":     turnSummaryHeader(!expanded, summary),
			"text":            summary,
			"session_id":      st.rec.ID,
			"turn_folded":     false,
		})

		for i := startIdx; i < len(turnBlocks); i++ {
			b := turnBlocks[i]
			projected := projectBlock(st, b)
			keepVisible := i == finalTextIdx || b.kind == "error" || (b.kind == "interaction" && isPendingInteraction(b))
			if !keepVisible && b.kind != "metrics" {
				for _, m := range projected {
					if b.kind == "text" && b.role != "user" {
						m["is_intermediate"] = true
					}
					m["turn_folded"] = !expanded
				}
			}
			items = append(items, projected...)
		}
		out = append(out, items)
	}
	return out
}

func isPendingInteraction(b *block) bool {
	return b.interactionStatus == "" || b.interactionStatus == "pending"
}

func projectBlock(st *sessionState, b *block) []map[string]any {
	switch b.kind {
	case "text", "thought":
		out := make([]map[string]any, 0, len(b.segments)+1)
		for i, seg := range b.segments {
			out = append(out, textBlockMap(st, b, seg, b.blockID+"#seg_"+strconv.Itoa(i), i, true))
		}
		if b.tail != "" || len(b.segments) == 0 {
			out = append(out, textBlockMap(st, b, b.tail, b.blockID+"#seg_"+strconv.Itoa(len(b.segments)), len(b.segments), b.done))
		}
		return out
	case "tool_call":
		outputText := b.outputPreview
		expandLabel := "Expand output"
		if b.expanded {
			if b.outputFull != "" {
				outputText = b.outputFull
			}
			expandLabel = "Collapse output"
		}
		argsText := formatToolArgs(b.name, b.args)
		diffText := formatToolDiff(b.diff)
		return []map[string]any{{
			"kind":            "tool_call",
			"block_id":        b.blockID,
			"call_id":         b.callID,
			"name":            b.name,
			"category":        b.category,
			"status":          b.toolStatus,
			"args":            b.args,
			"args_text":       argsText,
			"has_args":        argsText != "",
			"output_preview":  b.outputPreview,
			"output_text":     outputText,
			"output_full":     b.outputFull,
			"output_blob_ref": b.outputBlobRef,
			"output_bytes":    b.outputBytes,
			"total_lines":     b.totalLines,
			"truncated":       b.truncated,
			"expanded":        b.expanded,
			"collapsed":       b.collapsed,
			"is_collapsed":    b.collapsed,
			"expand_label":    expandLabel,
			"has_output":      b.outputPreview != "" || b.outputFull != "",
			"diff":            b.diff,
			"diff_text":       diffText,
			"has_diff":        diffText != "",
			"header_text":     toolHeaderText(b),
			"text":            toolSummary(b),
			"is_tool":         true,
			"turn_folded":     false,
			"session_id":      st.rec.ID,
		}}
	case "interaction":
		opts := make([]any, len(b.options))
		for i, opt := range b.options {
			cp := make(map[string]any, len(opt)+1)
			for k, v := range opt {
				cp[k] = v
			}
			cp["request_id"] = b.requestID
			cp["session_id"] = st.rec.ID
			opts[i] = cp
		}
		freeText := b.interactionKind == "input" || b.interactionKind == "editor" || b.interactionKind == "text"
		return []map[string]any{{
			"kind":             "interaction",
			"block_id":         b.blockID,
			"request_id":       b.requestID,
			"interaction_kind": b.interactionKind,
			"title":            b.title,
			"detail":           b.detail,
			"options":          opts,
			"has_options":      len(opts) > 0,
			"free_text":        freeText,
			"allow_cancel":     true,
			"status":           b.interactionStatus,
			"is_pending":       isPendingInteraction(b),
			"summary_text":     interactionSummary(b),
			"resolution":       b.resolution,
			"text":             b.title,
			"is_interaction":   true,
			"turn_folded":      false,
			"session_id":       st.rec.ID,
		}}
	case "plan":
		return []map[string]any{{
			"kind":         "plan",
			"block_id":     b.blockID,
			"steps":        b.steps,
			"steps_text":   planText(b.steps),
			"header_text":  planHeaderText(b),
			"collapsed":    b.collapsed,
			"is_collapsed": b.collapsed,
			"text":         planText(b.steps),
			"is_plan":      true,
			"turn_folded":  false,
			"session_id":   st.rec.ID,
		}}
	case "metrics":
		m := make(map[string]any, len(b.metrics)+6)
		for k, v := range b.metrics {
			m[k] = v
		}
		m["kind"] = "metrics"
		m["block_id"] = b.blockID
		m["text"] = metricsText(b.metrics)
		m["is_metrics"] = true
		m["hide_inline"] = true
		m["turn_folded"] = true
		m["session_id"] = st.rec.ID
		return []map[string]any{m}
	case "ext":
		payloadJSON := ""
		if b.payload != nil {
			if data, err := json.Marshal(b.payload); err == nil {
				payloadJSON = string(data)
			}
		}
		if payloadJSON == "" {
			payloadJSON = fmt.Sprint(b.payload)
		}
		message := extMessage(b.payload)
		extTitle, extDetail := extTitleAndDetail(b.extType, b.payload)
		chevron := "▾"
		if b.collapsed {
			chevron = "▸"
		}
		return []map[string]any{{
			"kind":            "ext",
			"block_id":        b.blockID,
			"ext_type":        b.extType,
			"ext_title":       extTitle,
			"header_text":     chevron + " " + extTitle,
			"ext_detail":      extDetail,
			"has_ext_detail":  extDetail != "",
			"payload":         b.payload,
			"payload_json":    payloadJSON,
			"ext_message":     message,
			"has_ext_message": message != "",
			"text":            b.extType,
			"collapsed":       b.collapsed,
			"is_collapsed":    b.collapsed,
			"is_ext":          true,
			"turn_folded":     false,
			"session_id":      st.rec.ID,
		}}
	case "error":
		return []map[string]any{{
			"kind":        "error",
			"block_id":    b.blockID,
			"state":       firstNonEmpty(b.state, "error"),
			"message":     b.message,
			"code":        b.code,
			"text":        b.message,
			"is_error":    true,
			"turn_folded": false,
			"session_id":  st.rec.ID,
		}}
	}
	return nil
}

func textBlockMap(st *sessionState, b *block, text, blockID string, segIdx int, final bool) map[string]any {
	isUser := b.role == "user"
	isAssistant := b.role == "assistant" || b.role == "agent" || b.role == ""
	m := map[string]any{
		"kind":             b.kind,
		"block_id":         blockID,
		"logical_id":       b.blockID,
		"role":             b.role,
		"text":             text,
		"done":             b.done,
		"final":            final,
		"collapsed":        b.collapsed,
		"is_collapsed":     b.collapsed,
		"expanded":         !b.collapsed,
		"duration_ms":      b.durationMS,
		"is_text":          b.kind == "text",
		"is_user":          b.kind == "text" && isUser,
		"is_agent":         b.kind == "text" && isAssistant && !isUser,
		"is_assistant":     b.kind == "text" && isAssistant && !isUser,
		"is_thought":       b.kind == "thought",
		"is_first_segment": segIdx == 0,
		"is_intermediate":  false,
		"turn_folded":      false,
		"segmented":        len(b.segments) > 0,
		"session_id":       st.rec.ID,
	}
	if b.kind == "thought" {
		m["header_text"] = thoughtHeaderText(b)
	}
	return m
}

func thoughtHeaderText(b *block) string {
	chevron := "▾"
	if b.collapsed {
		chevron = "▸"
	}
	label := "Thought"
	if !b.done {
		label = "Thinking"
	}
	if b.durationMS > 0 {
		label = fmt.Sprintf("%s (%.1fs)", label, float64(b.durationMS)/1000.0)
	}
	if b.collapsed {
		if snippet := oneLineSnippet(b.fullText(), 72); snippet != "" {
			return chevron + " " + label + " · " + snippet
		}
	}
	return chevron + " " + label
}

func toolHeaderText(b *block) string {
	chevron := "▾"
	if b.collapsed {
		chevron = "▸"
	}
	status := strings.ToLower(strings.TrimSpace(b.toolStatus))
	glyph := "✓"
	suffix := ""
	switch status {
	case "", "pending", "preparing", "running":
		glyph = "⟳"
		suffix = " (running)"
	case "error", "failed":
		glyph = "✗"
		suffix = " (error)"
	default:
		if b.totalLines > 0 {
			suffix = fmt.Sprintf(" (%d lines)", b.totalLines)
		}
	}
	name := firstNonEmpty(b.name, b.callID, "tool")
	parts := []string{chevron, glyph, name}
	if target := toolArgPreview(b.name, b.args); target != "" {
		parts = append(parts, target)
	}
	return strings.Join(parts, " ") + suffix
}

func toolArgPreview(name string, args any) string {
	m, ok := args.(map[string]any)
	if !ok || len(m) == 0 {
		if s, ok := args.(string); ok {
			return oneLineSnippet(s, 60)
		}
		return ""
	}
	lower := strings.ToLower(name)
	switch {
	case strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || strings.Contains(lower, "exec"):
		if v := firstMapString(m, "command", "cmd"); v != "" {
			return oneLineSnippet(v, 64)
		}
	case strings.Contains(lower, "read") || strings.Contains(lower, "edit") || strings.Contains(lower, "write") || strings.Contains(lower, "file"):
		if v := firstMapString(m, "path", "file_path", "filePath", "file"); v != "" {
			return oneLineSnippet(v, 64)
		}
	case strings.Contains(lower, "grep") || strings.Contains(lower, "search") || strings.Contains(lower, "glob") || strings.Contains(lower, "find"):
		if v := firstMapString(m, "pattern", "query", "glob"); v != "" {
			return oneLineSnippet(v, 64)
		}
	}
	for _, key := range []string{"command", "cmd", "path", "file_path", "filePath", "file", "pattern", "query", "url"} {
		if v := firstMapString(m, key); v != "" {
			return oneLineSnippet(v, 64)
		}
	}
	return ""
}

func formatToolArgs(name string, args any) string {
	if args == nil {
		return ""
	}
	if s, ok := args.(string); ok {
		return strings.TrimSpace(s)
	}
	m, ok := args.(map[string]any)
	if !ok {
		return strings.TrimSpace(fmt.Sprint(args))
	}
	if len(m) == 0 {
		return ""
	}
	lower := strings.ToLower(name)
	if strings.Contains(lower, "bash") || strings.Contains(lower, "shell") || strings.Contains(lower, "exec") {
		if cmd := firstMapString(m, "command", "cmd"); cmd != "" {
			lines := []string{"$ " + cmd}
			for _, k := range sortedKeys(m) {
				if k == "command" || k == "cmd" {
					continue
				}
				lines = append(lines, fmt.Sprintf("%s: %s", k, formatCompactValue(m[k])))
			}
			return strings.Join(lines, "\n")
		}
	}
	lines := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		lines = append(lines, fmt.Sprintf("%s: %s", k, formatCompactValue(m[k])))
	}
	return strings.Join(lines, "\n")
}

func formatCompactValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if data, err := json.MarshalIndent(v, "", "  "); err == nil {
		return string(data)
	}
	return fmt.Sprint(v)
}

func formatToolDiff(diff any) string {
	if diff == nil {
		return ""
	}
	if s, ok := diff.(string); ok {
		return strings.TrimSpace(s)
	}
	if data, err := json.MarshalIndent(diff, "", "  "); err == nil {
		return string(data)
	}
	return strings.TrimSpace(fmt.Sprint(diff))
}

func planHeaderText(b *block) string {
	chevron := "▾"
	if b.collapsed {
		chevron = "▸"
	}
	total := len(b.steps)
	done := 0
	for _, raw := range b.steps {
		if m, ok := raw.(map[string]any); ok {
			status, _ := m["status"].(string)
			if strings.EqualFold(status, "done") || strings.EqualFold(status, "completed") {
				done++
			}
		}
	}
	if total == 0 {
		return chevron + " Plan"
	}
	return fmt.Sprintf("%s Plan (%d/%d done)", chevron, done, total)
}

func interactionSummary(b *block) string {
	title := firstNonEmpty(b.title, "Interaction")
	status := strings.ToLower(strings.TrimSpace(b.interactionStatus))
	glyph := "✓"
	if status == "cancelled" || status == "denied" {
		glyph = "✗"
	}
	if b.resolution != "" {
		return fmt.Sprintf("%s %s · %s", glyph, title, b.resolution)
	}
	if status != "" && status != "pending" {
		return fmt.Sprintf("%s %s (%s)", glyph, title, status)
	}
	return glyph + " " + title
}

func turnSummaryText(thoughts, tools, notes, plans, resolved, notices int) string {
	parts := make([]string, 0, 6)
	if thoughts > 0 {
		parts = append(parts, pluralCount(thoughts, "thought", "thoughts"))
	}
	if tools > 0 {
		parts = append(parts, pluralCount(tools, "tool", "tools"))
	}
	if notes > 0 {
		parts = append(parts, pluralCount(notes, "note", "notes"))
	}
	if plans > 0 {
		parts = append(parts, pluralCount(plans, "plan", "plans"))
	}
	if resolved > 0 {
		parts = append(parts, pluralCount(resolved, "approval", "approvals"))
	}
	if notices > 0 {
		parts = append(parts, pluralCount(notices, "event", "events"))
	}
	return strings.Join(parts, " · ")
}

func turnSummaryHeader(collapsed bool, summary string) string {
	if collapsed {
		return "▸ " + summary
	}
	return "▾ Hide details · " + summary
}

func pluralCount(n int, singular, plural string) string {
	if n == 1 {
		return "1 " + singular
	}
	return fmt.Sprintf("%d %s", n, plural)
}

func oneLineSnippet(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" || maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func firstMapString(m map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := m[key]; ok && v != nil {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func extTitleAndDetail(extType string, payload any) (string, string) {
	m, isMap := payload.(map[string]any)
	switch extType {
	case "ext.pi.notify":
		msg := extMessage(payload)
		if msg != "" {
			return msg, ""
		}
		return "Notification", ""
	case "ext.pi.compact":
		if isMap {
			before, hasBefore := payloadInt64(m, "tokensBefore")
			after, hasAfter := payloadInt64(m, "estimatedTokensAfter")
			summary := firstMapString(m, "summary")
			title := "Context compacted"
			if hasBefore && hasAfter {
				title = fmt.Sprintf("Context compacted (%d → %d tokens)", before, after)
			}
			return title, summary
		}
		return "Context compacted", ""
	case "ext.pi.compaction":
		if isMap {
			phase := firstMapString(m, "phase")
			reason := firstMapString(m, "reason")
			errMsg := firstMapString(m, "errorMessage")
			title := "Compaction"
			if phase != "" {
				title = "Compaction " + phase
			}
			if reason != "" {
				title += " (" + reason + ")"
			}
			return title, errMsg
		}
		return "Compaction", ""
	case "ext.pi.retry":
		if isMap {
			event := firstMapString(m, "event")
			attempt, hasAttempt := payloadInt64(m, "attempt")
			maxAttempts, hasMax := payloadInt64(m, "maxAttempts")
			title := "Retrying"
			if event != "" {
				title = strings.ReplaceAll(event, "_", " ")
			}
			if hasAttempt && hasMax {
				title = fmt.Sprintf("%s (%d/%d)", title, attempt, maxAttempts)
			}
			detail := firstMapString(m, "errorMessage", "finalError", "reason")
			return title, detail
		}
		return "Retry", ""
	case "ext.pi.fork":
		return "Session forked", extMessage(payload)
	case "ext.pi.clone":
		return "Session cloned", extMessage(payload)
	case "ext.pi.export_html":
		if isMap {
			if out := firstMapString(m, "outputPath", "path"); out != "" {
				return "Exported HTML", out
			}
		}
		return "Exported HTML", ""
	}
	title := strings.TrimPrefix(extType, "ext.")
	title = strings.ReplaceAll(title, ".", " ")
	title = strings.ReplaceAll(title, "_", " ")
	if title == "" {
		title = "Event"
	}
	if msg := extMessage(payload); msg != "" {
		return title + " · " + oneLineSnippet(msg, 64), ""
	}
	if isMap && len(m) > 0 {
		lines := make([]string, 0, len(m))
		for _, k := range sortedKeys(m) {
			lines = append(lines, fmt.Sprintf("%s: %s", k, formatCompactValue(m[k])))
		}
		return title, strings.Join(lines, "\n")
	}
	if payload != nil {
		if s := strings.TrimSpace(fmt.Sprint(payload)); s != "" {
			return title, s
		}
	}
	return title, ""
}

func toolSummary(b *block) string {
	status := b.toolStatus
	if status == "" {
		status = "pending"
	}
	label := b.name
	if label == "" {
		label = b.callID
	}
	if b.outputPreview != "" {
		return fmt.Sprintf("%s [%s]\n%s", label, status, b.outputPreview)
	}
	return fmt.Sprintf("%s [%s]", label, status)
}

func planText(steps []any) string {
	if len(steps) == 0 {
		return ""
	}
	var b strings.Builder
	for i, raw := range steps {
		if i > 0 {
			b.WriteByte('\n')
		}
		m, ok := raw.(map[string]any)
		if !ok {
			fmt.Fprintf(&b, "- %v", raw)
			continue
		}
		status, _ := m["status"].(string)
		title, _ := m["title"].(string)
		if title == "" {
			title, _ = m["step"].(string)
		}
		if status == "" {
			status = "pending"
		}
		fmt.Fprintf(&b, "[%s] %s", status, title)
	}
	return b.String()
}

func metricsText(m map[string]any) string {
	parts := make([]string, 0, 4)
	if model, ok := m["model"].(string); ok && model != "" {
		parts = append(parts, model)
	}
	if in, ok := m["input_tokens"]; ok {
		parts = append(parts, fmt.Sprintf("in %v", in))
	}
	if out, ok := m["output_tokens"]; ok {
		parts = append(parts, fmt.Sprintf("out %v", out))
	}
	if cached, ok := m["cached_tokens"]; ok {
		parts = append(parts, fmt.Sprintf("cached %v", cached))
	}
	if cost, ok := m["cost"]; ok {
		parts = append(parts, fmt.Sprintf("$%.4f", toFloat(cost)))
	}
	if used, ok := m["context_used"]; ok {
		if max, ok2 := m["context_max"]; ok2 {
			parts = append(parts, fmt.Sprintf("ctx %v/%v", used, max))
		}
	} else if max, ok := m["context_max"]; ok {
		parts = append(parts, fmt.Sprintf("ctx %v", max))
	}
	return strings.Join(parts, " · ")
}

func toFloat(v any) float64 {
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

func extMessage(payload any) string {
	m, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	for _, key := range []string{"message", "statusText", "title", "text"} {
		if v, ok := m[key]; ok && v != nil {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	if lines, ok := m["widgetLines"].([]any); ok && len(lines) > 0 {
		return fmt.Sprint(lines...)
	}
	if widgetKey, ok := m["widgetKey"].(string); ok && widgetKey != "" {
		return widgetKey
	}
	if key, ok := m["statusKey"].(string); ok && key != "" {
		return key
	}
	if phase, ok := m["phase"].(string); ok && phase != "" {
		return "compaction " + phase
	}
	if event, ok := m["event"].(string); ok && event != "" {
		return event
	}
	return ""
}

// ExpandToolOutput pages a folded tool output blob from disk.
func (r *Runtime) ExpandToolOutput(ctx context.Context, sessionID, callID string, offset, limit int) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	var st *sessionState
	if sessionID != "" {
		var err error
		st, err = r.getSession(sessionID)
		if err != nil {
			return nil, err
		}
	} else {
		r.mu.Lock()
		for _, candidate := range r.sessions {
			candidate.mu.Lock()
			b := candidate.findBlockLocked(callID)
			found := b != nil && b.kind == "tool_call"
			candidate.mu.Unlock()
			if found {
				st = candidate
				break
			}
		}
		r.mu.Unlock()
		if st == nil {
			if active, err := r.activeSession(); err == nil {
				st = active
			}
		}
	}
	if st == nil {
		return nil, fmt.Errorf("no session for tool call %q", callID)
	}
	if err := r.ensureLoaded(st); err != nil {
		return nil, err
	}
	st.mu.Lock()
	b := st.findBlockLocked(callID)
	if b == nil || b.kind != "tool_call" {
		st.mu.Unlock()
		return nil, fmt.Errorf("tool call %q not found", callID)
	}
	blobID := b.blobID
	preview := b.outputPreview
	totalLines := b.totalLines
	truncated := b.truncated
	bytesTotal := b.outputBytes
	blobRef := b.outputBlobRef
	sid := st.rec.ID
	st.mu.Unlock()
	if !truncated || blobID == "" {
		lines := strings.Split(strings.TrimSuffix(preview, "\n"), "\n")
		start := offset
		if start > len(lines) {
			start = len(lines)
		}
		end := start + limit
		if end > len(lines) {
			end = len(lines)
		}
		content := strings.Join(lines[start:end], "\n")
		return map[string]any{
			"call_id":      callID,
			"content":      content,
			"offset":       offset,
			"limit":        limit,
			"total_lines":  totalLines,
			"output_bytes": bytesTotal,
			"truncated":    false,
			"blob_ref":     blobRef,
			"eof":          end >= len(lines),
		}, nil
	}
	if r.store == nil {
		return nil, fmt.Errorf("blob store unavailable")
	}
	r.syncProviders()
	content, total, eof, err := r.readBlobLineRange(ctx, sid, blobID, offset, limit, totalLines)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"call_id":      callID,
		"content":      content,
		"offset":       offset,
		"limit":        limit,
		"total_lines":  total,
		"output_bytes": bytesTotal,
		"truncated":    true,
		"blob_ref":     blobRef,
		"eof":          eof,
	}, nil
}

type blobChunkReader struct {
	ctx   context.Context
	store interface {
		ReadBlob(context.Context, string, string, int64, int64) ([]byte, error)
	}
	sessionID string
	blobID    string
	offset    int64
	chunk     int64
	buf       []byte
	eof       bool
}

func (br *blobChunkReader) Read(p []byte) (int, error) {
	if len(br.buf) == 0 {
		if br.eof {
			return 0, io.EOF
		}
		chunk, err := br.store.ReadBlob(br.ctx, br.sessionID, br.blobID, br.offset, br.chunk)
		if err != nil {
			return 0, err
		}
		if len(chunk) == 0 {
			br.eof = true
			return 0, io.EOF
		}
		br.offset += int64(len(chunk))
		br.buf = chunk
		if int64(len(chunk)) < br.chunk {
			// Keep the shorter buffer; EOF is detected on the next read.
		}
	}
	n := copy(p, br.buf)
	br.buf = br.buf[n:]
	return n, nil
}

func (r *Runtime) readBlobLineRange(ctx context.Context, sessionID, blobID string, offset, limit, knownTotal int) (string, int, bool, error) {
	br := &blobChunkReader{ctx: ctx, store: r.store, sessionID: sessionID, blobID: blobID, chunk: 64 * 1024}
	scanner := bufio.NewScanner(br)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var selected []string
	lineIdx := 0
	total := 0
	for scanner.Scan() {
		if lineIdx >= offset && lineIdx < offset+limit {
			selected = append(selected, scanner.Text())
		}
		lineIdx++
		total++
	}
	if err := scanner.Err(); err != nil {
		return "", total, false, err
	}
	if total == 0 && knownTotal > 0 {
		total = knownTotal
	}
	end := offset + len(selected)
	eof := end >= total
	return strings.Join(selected, "\n"), total, eof, nil
}

// helper used by stats/tests
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
