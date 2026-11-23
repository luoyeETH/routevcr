package vcr

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/luoyeETH/routevcr/internal/protocol"
)

var (
	// ErrCassetteNotFound indicates no matching recorded cassette exists for a request key.
	ErrCassetteNotFound = errors.New("vcr cassette not found")
	// ErrInvalidCassetteKey indicates a malformed or unsafe cassette identifier.
	ErrInvalidCassetteKey = errors.New("invalid cassette key")
)

// RecordedChunk captures a single SSE frame and its inter-chunk timing delta.
type RecordedChunk struct {
	DeltaMS int64  `json:"delta_ms"`
	Event   string `json:"event,omitempty"`
	Data    string `json:"data"`
	ID      string `json:"id,omitempty"`
}

// RecordedRequest stores the sanitized canonical request metadata inside a cassette.
type RecordedRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body"`
}

// RecordedResponse stores the recorded non-streaming body or SSE chunk sequence.
type RecordedResponse struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	IsSSE   bool              `json:"is_sse"`
	Body    json.RawMessage   `json:"body,omitempty"`
	RawBody string            `json:"raw_body,omitempty"`
	Chunks  []RecordedChunk   `json:"chunks,omitempty"`
	Usage   protocol.Usage    `json:"usage"`
}

// Cassette is the human-readable deterministic record/replay artifact stored on disk.
type Cassette struct {
	Version    string           `json:"version"`
	Key        string           `json:"key"`
	SHA256     string           `json:"sha256"`
	RecordedAt time.Time        `json:"recorded_at"`
	Provider   string           `json:"provider"`
	Model      string           `json:"model"`
	Request    RecordedRequest  `json:"request"`
	Response   RecordedResponse `json:"response"`
}

// CassetteSummary provides compact metadata for CLI listings and inspector UI tables.
type CassetteSummary struct {
	Key        string    `json:"key"`
	Path       string    `json:"path"`
	Provider   string    `json:"provider"`
	Model      string    `json:"model"`
	IsSSE      bool      `json:"is_sse"`
	Status     int       `json:"status"`
	ChunkCount int       `json:"chunk_count"`
	TotalTok   int64     `json:"total_tokens"`
	RecordedAt time.Time `json:"recorded_at"`
	SizeBytes  int64     `json:"size_bytes"`
}

// Store persists and retrieves human-readable JSON cassettes safely on disk.
type Store struct {
	dir string
	mu  sync.RWMutex
}

// NewStore initializes a cassette store rooted at dir.
func NewStore(dir string) *Store {
	if dir == "" {
		dir = "./cassettes"
	}
	return &Store{dir: dir}
}

// Dir returns the filesystem root directory of the store.
func (s *Store) Dir() string {
	return s.dir
}

// Save writes a cassette atomically (temp file + rename) with clean indented JSON.
func (s *Store) Save(c *Cassette) error {
	if c == nil || !isValidCassetteKey(c.Key) {
		return ErrInvalidCassetteKey
	}
	if c.Version == "" {
		c.Version = "1"
	}
	if c.RecordedAt.IsZero() {
		c.RecordedAt = time.Now().UTC()
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return fmt.Errorf("create cassette dir: %w", err)
	}

	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal cassette: %w", err)
	}
	data = append(data, '\n')

	target := filepath.Join(s.dir, c.Key+".json")
	tmpFile, err := os.CreateTemp(s.dir, c.Key+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp cassette: %w", err)
	}
	tmpName := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write temp cassette: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close temp cassette: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("commit cassette %s: %w", c.Key, err)
	}
	return nil
}

// Load retrieves a recorded cassette by its canonical key.
func (s *Store) Load(key string) (*Cassette, error) {
	if !isValidCassetteKey(key) {
		return nil, ErrInvalidCassetteKey
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	path := filepath.Join(s.dir, key+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrCassetteNotFound
		}
		return nil, fmt.Errorf("read cassette %s: %w", key, err)
	}

	var c Cassette
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("decode cassette %s: %w", key, err)
	}
	return &c, nil
}

// List enumerates all cassettes sorted by recorded_at descending (newest first).
func (s *Store) List() ([]CassetteSummary, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []CassetteSummary{}, nil
		}
		return nil, fmt.Errorf("read cassette dir: %w", err)
	}

	out := make([]CassetteSummary, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		key := strings.TrimSuffix(entry.Name(), ".json")
		if !isValidCassetteKey(key) {
			continue
		}
		fullPath := filepath.Join(s.dir, entry.Name())
		data, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var c Cassette
		if err := json.Unmarshal(data, &c); err != nil {
			continue
		}
		out = append(out, CassetteSummary{
			Key:        c.Key,
			Path:       c.Request.Path,
			Provider:   c.Provider,
			Model:      c.Model,
			IsSSE:      c.Response.IsSSE,
			Status:     c.Response.Status,
			ChunkCount: len(c.Response.Chunks),
			TotalTok:   c.Response.Usage.TotalTokens,
			RecordedAt: c.RecordedAt,
			SizeBytes:  int64(len(data)),
		})
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].RecordedAt.Equal(out[j].RecordedAt) {
			return out[i].RecordedAt.After(out[j].RecordedAt)
		}
		return out[i].Key < out[j].Key
	})
	return out, nil
}

// Delete removes a cassette from disk.
func (s *Store) Delete(key string) error {
	if !isValidCassetteKey(key) {
		return ErrInvalidCassetteKey
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := os.Remove(filepath.Join(s.dir, key+".json"))
	if errors.Is(err, os.ErrNotExist) {
		return ErrCassetteNotFound
	}
	return err
}

// ExportJSONL writes all stored cassettes as single-line JSONL records to w.
func (s *Store) ExportJSONL(w io.Writer) error {
	summaries, err := s.List()
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	for _, sum := range summaries {
		c, err := s.Load(sum.Key)
		if err != nil {
			return err
		}
		if err := enc.Encode(c); err != nil {
			return err
		}
	}
	return nil
}

func isValidCassetteKey(key string) bool {
	if len(key) < 16 || len(key) > 64 {
		return false
	}
	for i := 0; i < len(key); i++ {
		ch := key[i]
		isHex := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')
		if !isHex {
			return false
		}
	}
	return true
}
