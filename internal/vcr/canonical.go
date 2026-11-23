package vcr

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
)

// CanonicalRequest holds the normalized request representation and its deterministic key.
type CanonicalRequest struct {
	Key           string            `json:"key"`
	SHA256        string            `json:"sha256"`
	Method        string            `json:"method"`
	Path          string            `json:"path"`
	Headers       map[string]string `json:"headers,omitempty"`
	CanonicalBody json.RawMessage   `json:"body"`
}

// Canonicalizer deterministically normalizes LLM HTTP requests for VCR matching,
// stripping credentials, volatile IDs, and key-order noise before hashing.
type Canonicalizer struct {
	stripHeaders map[string]struct{}
	matchHeaders map[string]struct{}
	stripFields  map[string]struct{}
}

// NewCanonicalizer builds a request canonicalizer from header/field rules.
func NewCanonicalizer(matchHeaders, stripHeaders, stripJSONFields []string) *Canonicalizer {
	c := &Canonicalizer{
		stripHeaders: make(map[string]struct{}),
		matchHeaders: make(map[string]struct{}),
		stripFields:  make(map[string]struct{}),
	}
	// Always protect sensitive credentials regardless of user config.
	mandatoryStrip := []string{
		"authorization",
		"x-api-key",
		"cookie",
		"proxy-authorization",
		"x-routevcr-key",
		"x-routevcr-session",
		"x-routevcr-fault",
		"x-request-id",
	}
	for _, h := range mandatoryStrip {
		c.stripHeaders[h] = struct{}{}
	}
	for _, h := range stripHeaders {
		if n := strings.ToLower(strings.TrimSpace(h)); n != "" {
			c.stripHeaders[n] = struct{}{}
		}
	}
	for _, h := range matchHeaders {
		if n := strings.ToLower(strings.TrimSpace(h)); n != "" {
			c.matchHeaders[n] = struct{}{}
		}
	}
	for _, f := range stripJSONFields {
		if n := strings.TrimSpace(f); n != "" {
			c.stripFields[n] = struct{}{}
		}
	}
	return c
}

// Canonicalize produces a deterministic key and sanitized canonical representation.
func (c *Canonicalizer) Canonicalize(method, path string, headers http.Header, body []byte) CanonicalRequest {
	normMethod := strings.ToUpper(strings.TrimSpace(method))
	normPath := strings.TrimRight(strings.TrimSpace(path), "/")
	if normPath == "" {
		normPath = "/"
	}

	normHeaders := make(map[string]string)
	if len(c.matchHeaders) > 0 && headers != nil {
		for k, vals := range headers {
			lk := strings.ToLower(k)
			if _, stripped := c.stripHeaders[lk]; stripped {
				continue
			}
			if _, wanted := c.matchHeaders[lk]; !wanted {
				continue
			}
			cp := append([]string(nil), vals...)
			sort.Strings(cp)
			normHeaders[lk] = strings.Join(cp, ",")
		}
	}

	canonBody := c.canonicalizeBody(body)

	envelope := struct {
		Method  string            `json:"method"`
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers,omitempty"`
		Body    json.RawMessage   `json:"body"`
	}{
		Method:  normMethod,
		Path:    normPath,
		Headers: normHeaders,
		Body:    canonBody,
	}
	encoded, _ := json.Marshal(envelope)
	sum := sha256.Sum256(encoded)
	fullHex := hex.EncodeToString(sum[:])

	return CanonicalRequest{
		Key:           fullHex[:32],
		SHA256:        fullHex,
		Method:        normMethod,
		Path:          normPath,
		Headers:       normHeaders,
		CanonicalBody: canonBody,
	}
}

func (c *Canonicalizer) canonicalizeBody(body []byte) json.RawMessage {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return json.RawMessage(`{}`)
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		// Non-JSON payload fallback: store as JSON string.
		b, _ := json.Marshal(string(trimmed))
		return b
	}

	cleaned := c.stripVolatile(parsed)
	out, err := json.Marshal(cleaned)
	if err != nil {
		return trimmed
	}
	return out
}

func (c *Canonicalizer) stripVolatile(v any) any {
	switch node := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(node))
		for k, val := range node {
			if _, strip := c.stripFields[k]; strip {
				continue
			}
			out[k] = c.stripVolatile(val)
		}
		return out
	case []any:
		out := make([]any, len(node))
		for i, item := range node {
			out[i] = c.stripVolatile(item)
		}
		return out
	default:
		return v
	}
}
