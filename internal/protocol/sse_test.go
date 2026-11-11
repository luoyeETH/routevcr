package protocol

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestSSEReaderAndWriterRoundTrip(t *testing.T) {
	largePayload := `{"text":"` + strings.Repeat("x", 90000) + `"}`
	input := strings.Join([]string{
		": heartbeat keepalive",
		"event: message_start",
		"id: evt-1",
		"data: {\"type\":\"message_start\"}",
		"",
		"event: content_block_delta",
		"data: line1",
		"data: line2",
		"",
		"data: " + largePayload,
		"",
		"data: [DONE]",
		"",
	}, "\n")

	reader := NewSSEReader(strings.NewReader(input))
	var events []SSEEvent
	for {
		ev, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("unexpected SSE error: %v", err)
		}
		events = append(events, ev)
	}

	if len(events) != 4 {
		t.Fatalf("expected 4 events, got %d", len(events))
	}
	if events[0].Event != "message_start" || events[0].ID != "evt-1" {
		t.Fatalf("unexpected event 0: %+v", events[0])
	}
	if events[1].Data != "line1\nline2" {
		t.Fatalf("expected multiline data joined, got %q", events[1].Data)
	}
	if events[2].Data != largePayload {
		t.Fatalf("large payload mismatch: got len %d, want %d", len(events[2].Data), len(largePayload))
	}
	if !events[3].IsDone() {
		t.Fatalf("expected [DONE] event, got %+v", events[3])
	}

	var buf bytes.Buffer
	writer := NewSSEWriter(&buf)
	for _, ev := range events {
		if err := writer.WriteEvent(ev); err != nil {
			t.Fatalf("WriteEvent failed: %v", err)
		}
	}

	reReader := NewSSEReader(&buf)
	for i, want := range events {
		got, err := reReader.Next()
		if err != nil {
			t.Fatalf("re-read %d failed: %v", i, err)
		}
		if got != want {
			t.Fatalf("round-trip mismatch at %d: got %+v, want %+v", i, got, want)
		}
	}
}

func TestExtractUsageFromBody(t *testing.T) {
	openaiBody := `{"id":"chatcmpl-1","object":"chat.completion","choices":[],"usage":{"prompt_tokens":120,"completion_tokens":45,"total_tokens":165}}`
	u1 := ExtractUsageFromBody(FormatOpenAI, []byte(openaiBody))
	if u1.InputTokens != 120 || u1.OutputTokens != 45 || u1.TotalTokens != 165 {
		t.Fatalf("unexpected openai usage: %+v", u1)
	}

	anthropicBody := `{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":80,"output_tokens":30}}`
	u2 := ExtractUsageFromBody(FormatAnthropic, []byte(anthropicBody))
	if u2.InputTokens != 80 || u2.OutputTokens != 30 || u2.TotalTokens != 110 {
		t.Fatalf("unexpected anthropic usage: %+v", u2)
	}
}
