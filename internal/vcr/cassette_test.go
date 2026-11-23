package vcr

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/luoyeETH/routevcr/internal/protocol"
)

func TestCanonicalizerDeterministicAndRedactsSecrets(t *testing.T) {
	canon := NewCanonicalizer([]string{"X-Tenant"}, []string{"X-Trace-Time"}, []string{"user", "request_id"})

	h1 := make(http.Header)
	h1.Set("Authorization", "Bearer sk-secret-111")
	h1.Set("X-Api-Key", "ant-secret-111")
	h1.Set("X-Request-Id", "req-aaa")
	h1.Set("X-Tenant", "acme")
	body1 := `{"stream":true,"model":"gpt-4o-mini","user":"alice","messages":[{"role":"user","content":"hi"}]}`

	h2 := make(http.Header)
	h2.Set("Authorization", "Bearer sk-different-999")
	h2.Set("X-Api-Key", "ant-different-999")
	h2.Set("X-Request-Id", "req-bbb")
	h2.Set("X-Tenant", "acme")
	// Different key ordering + different volatile `user` & `request_id`
	body2 := `{"messages":[{"content":"hi","role":"user"}],"request_id":"999","model":"gpt-4o-mini","user":"bob","stream":true}`

	r1 := canon.Canonicalize("POST", "/v1/chat/completions", h1, []byte(body1))
	r2 := canon.Canonicalize("post", "/v1/chat/completions/", h2, []byte(body2))

	if r1.Key != r2.Key {
		t.Fatalf("expected identical canonical keys, got %s vs %s", r1.Key, r2.Key)
	}
	if _, hasAuth := r1.Headers["authorization"]; hasAuth {
		t.Fatalf("authorization header leaked into canonical request")
	}
	if strings.Contains(string(r1.CanonicalBody), "alice") {
		t.Fatalf("volatile 'user' field was not stripped: %s", r1.CanonicalBody)
	}

	// Changing a matched header or semantic body changes the key.
	h3 := h2.Clone()
	h3.Set("X-Tenant", "other-tenant")
	r3 := canon.Canonicalize("POST", "/v1/chat/completions", h3, []byte(body2))
	if r3.Key == r1.Key {
		t.Fatalf("expected different key when matched header changes")
	}
}

func TestCassetteStoreRoundTripAndTraversalGuard(t *testing.T) {
	store := NewStore(t.TempDir())
	canon := NewCanonicalizer(nil, nil, []string{"user"})
	req := canon.Canonicalize("POST", "/v1/chat/completions", nil, []byte(`{"model":"gpt-4o-mini","stream":true}`))

	c := &Cassette{
		Key:      req.Key,
		SHA256:   req.SHA256,
		Provider: "openai-primary",
		Model:    "gpt-4o-mini",
		Request: RecordedRequest{
			Method: req.Method,
			Path:   req.Path,
			Body:   req.CanonicalBody,
		},
		Response: RecordedResponse{
			Status:  200,
			Headers: map[string]string{"Content-Type": "text/event-stream"},
			IsSSE:   true,
			Chunks: []RecordedChunk{
				{DeltaMS: 12, Data: `{"choices":[{"delta":{"content":"hi"}}]}`},
				{DeltaMS: 5, Data: `[DONE]`},
			},
			Usage: protocol.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
		},
	}

	if err := store.Save(c); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := store.Load(req.Key)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Provider != "openai-primary" || len(loaded.Response.Chunks) != 2 {
		t.Fatalf("unexpected loaded cassette: %+v", loaded)
	}

	list, err := store.List()
	if err != nil || len(list) != 1 || list[0].ChunkCount != 2 {
		t.Fatalf("unexpected cassette list: %+v err=%v", list, err)
	}

	// Export JSONL smoke check.
	var buf bytes.Buffer
	if err := store.ExportJSONL(&buf); err != nil {
		t.Fatalf("ExportJSONL failed: %v", err)
	}
	var decoded Cassette
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &decoded); err != nil {
		t.Fatalf("invalid JSONL export: %v", err)
	}

	// Path traversal attempt must fail with ErrInvalidCassetteKey.
	if _, err := store.Load("../../etc/passwd"); !errors.Is(err, ErrInvalidCassetteKey) {
		t.Fatalf("expected ErrInvalidCassetteKey for traversal key, got %v", err)
	}
}
