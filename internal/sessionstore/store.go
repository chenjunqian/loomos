// Package sessionstore implements the host-owned local session ledger:
// index.json, append-only events.jsonl and oversized blob storage. Third-party
// plugins can replace persistence through SessionStoreProvider and
// SessionSearchProvider.
package sessionstore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"loomos/internal/pluginapi"
)

// Aliases keep the ledger types available from this package as well as the
// plugin API boundary.
type (
	SessionRecord         = pluginapi.SessionRecord
	SessionMetrics        = pluginapi.SessionMetrics
	AgentEvent            = pluginapi.AgentEvent
	SessionStoreProvider  = pluginapi.SessionStoreProvider
	SessionSearchProvider = pluginapi.SessionSearchProvider
	SessionSearchHit      = pluginapi.SessionSearchHit
)

// Store owns one sessions directory. All file writes are atomic or append-only
// and safe for concurrent callers.
type Store struct {
	root string

	mu       sync.RWMutex
	cache    []SessionRecord
	cacheSet bool
	provider pluginapi.SessionStoreProvider
	search   pluginapi.SessionSearchProvider
	fileMu   sync.Mutex
}

// New creates a session store rooted at dir (for example $LOOMOS_HOME/sessions).
func New(dir string) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, fmt.Errorf("session store directory must not be empty")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("create session store: %w", err)
	}
	return &Store{root: abs}, nil
}

// Open is an alias for New.
func Open(dir string) (*Store, error) { return New(dir) }

// NewStore is an alias for New.
func NewStore(dir string) (*Store, error) { return New(dir) }

// DefaultRoot returns the sessions directory for a LOOMOS_HOME root.
func DefaultRoot(home string) string {
	return filepath.Join(home, "sessions")
}

// Root returns the store directory.
func (s *Store) Root() string { return s.root }

// SetStoreProvider installs (or clears) the session persistence provider.
func (s *Store) SetStoreProvider(p pluginapi.SessionStoreProvider) {
	s.mu.Lock()
	s.provider = p
	s.mu.Unlock()
}

// SetSearchProvider installs (or clears) the session search provider.
func (s *Store) SetSearchProvider(p pluginapi.SessionSearchProvider) {
	s.mu.Lock()
	s.search = p
	s.mu.Unlock()
}

func (s *Store) storeProvider() pluginapi.SessionStoreProvider {
	s.mu.RLock()
	p := s.provider
	s.mu.RUnlock()
	return p
}

func (s *Store) searchProvider() pluginapi.SessionSearchProvider {
	s.mu.RLock()
	p := s.search
	s.mu.RUnlock()
	return p
}

func validateSegment(kind, value string) error {
	if value == "" {
		return fmt.Errorf("%s must not be empty", kind)
	}
	if value == "." || value == ".." || strings.ContainsAny(value, "/\\\x00") {
		return fmt.Errorf("invalid %s %q", kind, value)
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return fmt.Errorf("invalid %s %q", kind, value)
	}
	return nil
}

func (s *Store) indexPath() string { return filepath.Join(s.root, "index.json") }

// LoadIndex returns all session records. A provider that additionally
// implements LoadIndex(ctx) ([]SessionRecord, error) supplies them; otherwise
// the default file or the last SaveIndex snapshot is used.
func (s *Store) LoadIndex(ctx context.Context) ([]SessionRecord, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if p := s.storeProvider(); p != nil {
		if loader, ok := p.(interface {
			LoadIndex(context.Context) ([]SessionRecord, error)
		}); ok {
			return loader.LoadIndex(ctx)
		}
		s.mu.RLock()
		if s.cacheSet {
			out := append([]SessionRecord(nil), s.cache...)
			s.mu.RUnlock()
			return out, nil
		}
		s.mu.RUnlock()
	}
	data, err := os.ReadFile(s.indexPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []SessionRecord{}, nil
		}
		return nil, fmt.Errorf("read session index: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return []SessionRecord{}, nil
	}
	var records []SessionRecord
	if err := json.Unmarshal(data, &records); err != nil {
		return nil, fmt.Errorf("parse session index: %w", err)
	}
	if records == nil {
		records = []SessionRecord{}
	}
	s.mu.Lock()
	s.cache = append([]SessionRecord(nil), records...)
	s.cacheSet = true
	s.mu.Unlock()
	return records, nil
}

// SaveIndex atomically writes the session index. The provider, when present,
// receives the records instead of the default file.
func (s *Store) SaveIndex(ctx context.Context, records []SessionRecord) error {
	if ctx == nil {
		ctx = context.Background()
	}
	copied := make([]SessionRecord, len(records))
	copy(copied, records)
	s.mu.Lock()
	s.cache = copied
	s.cacheSet = true
	s.mu.Unlock()
	if p := s.storeProvider(); p != nil {
		return p.SaveIndex(ctx, copied)
	}
	data, err := json.MarshalIndent(copied, "", "  ")
	if err != nil {
		return fmt.Errorf("encode session index: %w", err)
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return atomicWriteFile(s.indexPath(), data, 0o644)
}

func atomicWriteFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func (s *Store) eventsPath(sessionID string) (string, error) {
	if err := validateSegment("session id", sessionID); err != nil {
		return "", err
	}
	return filepath.Join(s.root, sessionID, "events.jsonl"), nil
}

// AppendEvents appends normalized events to <sessionID>/events.jsonl.
func (s *Store) AppendEvents(ctx context.Context, sessionID string, events []AgentEvent) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSegment("session id", sessionID); err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	if p := s.storeProvider(); p != nil {
		return p.AppendEvents(ctx, sessionID, events)
	}
	path, err := s.eventsPath(sessionID)
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, ev := range events {
		ev.SessionID = sessionID
		line, err := json.Marshal(ev)
		if err != nil {
			return fmt.Errorf("encode session event: %w", err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open events log: %w", err)
	}
	if _, err := f.WriteString(b.String()); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// LoadEvents reads a slice of events starting at offset. A limit <= 0 returns
// all remaining events.
func (s *Store) LoadEvents(ctx context.Context, sessionID string, offset int, limit int) ([]AgentEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSegment("session id", sessionID); err != nil {
		return nil, err
	}
	if p := s.storeProvider(); p != nil {
		return p.LoadEvents(ctx, sessionID, offset, limit)
	}
	path, err := s.eventsPath(sessionID)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []AgentEvent{}, nil
		}
		return nil, fmt.Errorf("open events log: %w", err)
	}
	defer f.Close()
	if offset < 0 {
		offset = 0
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	out := []AgentEvent{}
	idx := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if idx < offset {
			idx++
			continue
		}
		if limit > 0 && len(out) >= limit {
			break
		}
		var ev AgentEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("parse session event %d: %w", idx, err)
		}
		out = append(out, ev)
		idx++
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) blobPath(sessionID, blobID string) (string, error) {
	if err := validateSegment("session id", sessionID); err != nil {
		return "", err
	}
	if err := validateSegment("blob id", blobID); err != nil {
		return "", err
	}
	return filepath.Join(s.root, sessionID, "blobs", blobID), nil
}

// PutBlob stores an oversized payload under <sessionID>/blobs/<blobID>.
func (s *Store) PutBlob(ctx context.Context, sessionID string, blobID string, data []byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	path, err := s.blobPath(sessionID, blobID)
	if err != nil {
		return err
	}
	if p := s.storeProvider(); p != nil {
		return p.PutBlob(ctx, sessionID, blobID, data)
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	return atomicWriteFile(path, data, 0o644)
}

// ReadBlob reads [offset, offset+limit) from a stored blob. A limit <= 0 reads
// through the end of the blob.
func (s *Store) ReadBlob(ctx context.Context, sessionID string, blobID string, offset int64, limit int64) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	path, err := s.blobPath(sessionID, blobID)
	if err != nil {
		return nil, err
	}
	if p := s.storeProvider(); p != nil {
		return p.ReadBlob(ctx, sessionID, blobID, offset, limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open blob %s: %w", blobID, err)
	}
	defer f.Close()
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	}
	if limit <= 0 {
		return io.ReadAll(f)
	}
	buf := make([]byte, limit)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

// ClearEvents deletes the persisted event log and blobs for one session while
// keeping its record in the session index. Providers may implement
// ClearEvents(context.Context, string) error to support this as well.
func (s *Store) ClearEvents(ctx context.Context, sessionID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSegment("session id", sessionID); err != nil {
		return err
	}
	if p := s.storeProvider(); p != nil {
		if clearer, ok := p.(interface {
			ClearEvents(context.Context, string) error
		}); ok {
			return clearer.ClearEvents(ctx, sessionID)
		}
		return nil
	}
	path, err := s.eventsPath(sessionID)
	if err != nil {
		return err
	}
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove events log: %w", err)
	}
	if err := os.RemoveAll(filepath.Join(s.root, sessionID, "blobs")); err != nil {
		return fmt.Errorf("remove session blobs: %w", err)
	}
	return nil
}

// DeleteSession removes one session directory or delegates to the provider.
func (s *Store) DeleteSession(ctx context.Context, sessionID string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validateSegment("session id", sessionID); err != nil {
		return err
	}
	if p := s.storeProvider(); p != nil {
		return p.DeleteSession(ctx, sessionID)
	}
	s.fileMu.Lock()
	err := os.RemoveAll(filepath.Join(s.root, sessionID))
	s.fileMu.Unlock()
	if err != nil {
		return err
	}
	records, err := s.LoadIndex(ctx)
	if err != nil {
		return err
	}
	filtered := make([]SessionRecord, 0, len(records))
	for _, rec := range records {
		if rec.ID != sessionID {
			filtered = append(filtered, rec)
		}
	}
	return s.SaveIndex(ctx, filtered)
}

// Search finds sessions by substring. A registered SessionSearchProvider takes
// precedence.
func (s *Store) Search(ctx context.Context, query string, limit int) ([]SessionSearchHit, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 20
	}
	if p := s.searchProvider(); p != nil {
		return p.Search(ctx, query, limit)
	}
	records, err := s.LoadIndex(ctx)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(query))
	hits := make([]SessionSearchHit, 0)
	for _, rec := range records {
		hay := strings.ToLower(rec.ID + " " + rec.Title + " " + rec.Workspace + " " + rec.CWD)
		if q != "" && !strings.Contains(hay, q) {
			continue
		}
		score := 1.0
		if q != "" && strings.Contains(strings.ToLower(rec.Title), q) {
			score = 2.0
		}
		hits = append(hits, SessionSearchHit{SessionID: rec.ID, Title: rec.Title, Score: score})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}
