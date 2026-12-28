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
	blobID        string
	outputBlobRef string
	outputBytes   int64
	totalLines    int
	truncated     bool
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
	for _, b := range st.blocks {
		if b.kind == "tool_call" && (b.callID == id || b.blockID == id) {
			return b
		}
		if b.kind == "interaction" && b.requestID == id {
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
	b := &block{kind: kind, blockID: blockID}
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
	all := make([]map[string]any, 0, len(st.blocks))
	for _, b := range st.blocks {
		all = append(all, projectBlock(st, b)...)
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

func projectBlock(st *sessionState, b *block) []map[string]any {
	switch b.kind {
	case "text", "thought":
		out := make([]map[string]any, 0, len(b.segments)+1)
		for i, seg := range b.segments {
			out = append(out, textBlockMap(b, seg, b.blockID+"#seg_"+strconv.Itoa(i), true))
		}
		if b.tail != "" || len(b.segments) == 0 {
			out = append(out, textBlockMap(b, b.tail, b.blockID+"#seg_"+strconv.Itoa(len(b.segments)), b.done))
		}
		return out
	case "tool_call":
		return []map[string]any{{
			"kind":            "tool_call",
			"block_id":        b.blockID,
			"call_id":         b.callID,
			"name":            b.name,
			"category":        b.category,
			"status":          b.toolStatus,
			"args":            b.args,
			"output_preview":  b.outputPreview,
			"output_blob_ref": b.outputBlobRef,
			"output_bytes":    b.outputBytes,
			"total_lines":     b.totalLines,
			"truncated":       b.truncated,
			"diff":            b.diff,
			"text":            toolSummary(b),
			"is_tool":         true,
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
		return []map[string]any{{
			"kind":             "interaction",
			"block_id":         b.blockID,
			"request_id":       b.requestID,
			"interaction_kind": b.interactionKind,
			"title":            b.title,
			"detail":           b.detail,
			"options":          opts,
			"status":           b.interactionStatus,
			"resolution":       b.resolution,
			"text":             b.title,
			"is_interaction":   true,
			"session_id":       st.rec.ID,
		}}
	case "plan":
		return []map[string]any{{
			"kind":       "plan",
			"block_id":   b.blockID,
			"steps":      b.steps,
			"steps_text": planText(b.steps),
			"text":       planText(b.steps),
			"is_plan":    true,
			"session_id": st.rec.ID,
		}}
	case "metrics":
		m := make(map[string]any, len(b.metrics)+4)
		for k, v := range b.metrics {
			m[k] = v
		}
		m["kind"] = "metrics"
		m["block_id"] = b.blockID
		m["text"] = metricsText(b.metrics)
		m["is_metrics"] = true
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
		return []map[string]any{{
			"kind":         "ext",
			"block_id":     b.blockID,
			"ext_type":     b.extType,
			"payload":      b.payload,
			"payload_json": payloadJSON,
			"text":         b.extType,
			"collapsed":    true,
			"is_ext":       true,
			"session_id":   st.rec.ID,
		}}
	case "error":
		return []map[string]any{{
			"kind":       "error",
			"block_id":   b.blockID,
			"state":      firstNonEmpty(b.state, "error"),
			"message":    b.message,
			"code":       b.code,
			"text":       b.message,
			"is_error":   true,
			"session_id": st.rec.ID,
		}}
	}
	return nil
}

func textBlockMap(b *block, text, blockID string, final bool) map[string]any {
	isUser := b.role == "user"
	isAssistant := b.role == "assistant" || b.role == "agent" || b.role == ""
	return map[string]any{
		"kind":         b.kind,
		"block_id":     blockID,
		"logical_id":   b.blockID,
		"role":         b.role,
		"text":         text,
		"done":         b.done,
		"final":        final,
		"collapsed":    b.collapsed,
		"duration_ms":  b.durationMS,
		"is_text":      b.kind == "text",
		"is_user":      b.kind == "text" && isUser,
		"is_agent":     b.kind == "text" && isAssistant && !isUser,
		"is_assistant": b.kind == "text" && isAssistant && !isUser,
		"is_thought":   b.kind == "thought",
		"segmented":    len(b.segments) > 0,
	}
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
	return strings.Join(parts, " · ")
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
