package vcr

import (
	"net/http"
	"testing"
)

func BenchmarkCanonicalizeRequest(b *testing.B) {
	canon := NewCanonicalizer([]string{"X-Tenant"}, nil, []string{"user", "request_id"})
	hdr := make(http.Header)
	hdr.Set("Authorization", "Bearer sk-bench")
	hdr.Set("X-Tenant", "bench")
	body := []byte(`{"model":"gpt-4o-mini","stream":true,"user":"u1","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"summarize logs"}]}`)

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = canon.Canonicalize("POST", "/v1/chat/completions", hdr, body)
	}
}
