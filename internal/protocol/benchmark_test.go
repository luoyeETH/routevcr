package protocol

import "testing"

var benchOpenAIRequest = []byte(`{
	"model": "gpt-4o-mini",
	"stream": true,
	"max_tokens": 512,
	"messages": [
		{"role": "system", "content": "You are a systems engineer."},
		{"role": "user", "content": "Check gateway health and report latency."}
	],
	"tools": [{
		"type": "function",
		"function": {
			"name": "get_health",
			"description": "Query gateway health",
			"parameters": {"type": "object", "properties": {"region": {"type": "string"}}}
		}
	}]
}`)

func BenchmarkOpenAIRequestToAnthropic(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := OpenAIRequestToAnthropic(benchOpenAIRequest, "claude-3-5-sonnet-20241022"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSSETranslateAnthropicToOpenAI(b *testing.B) {
	frames := []SSEEvent{
		{Event: "message_start", Data: `{"type":"message_start","message":{"id":"msg_1","model":"claude-3-5-sonnet-20241022","usage":{"input_tokens":42,"output_tokens":1}}}`},
		{Event: "content_block_start", Data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`},
		{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`},
		{Event: "message_delta", Data: `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}`},
		{Event: "message_stop", Data: `{"type":"message_stop"}`},
	}

	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		tr := NewAnthropicToOpenAIStreamTranslator("claude-3-5-sonnet-20241022")
		for _, f := range frames {
			if _, err := tr.TranslateEvent(f); err != nil {
				b.Fatal(err)
			}
		}
		_ = tr.Flush()
	}
}
