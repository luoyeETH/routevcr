package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOpenAIRequestToAnthropicWithTools(t *testing.T) {
	oaiReq := `{
		"model": "fast-alias",
		"stream": true,
		"max_tokens": 512,
		"stop": ["END"],
		"messages": [
			{"role": "system", "content": "You are a concise engineer."},
			{"role": "user", "content": "Check Tokyo weather."},
			{"role": "assistant", "content": "", "tool_calls": [
				{"id": "call_1", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\":\"Tokyo\"}"}}
			]},
			{"role": "tool", "tool_call_id": "call_1", "content": "{\"temp_c\":18}"}
		],
		"tools": [{
			"type": "function",
			"function": {
				"name": "get_weather",
				"description": "Lookup weather",
				"parameters": {"type": "object", "properties": {"city": {"type": "string"}}}
			}
		}],
		"tool_choice": "auto"
	}`

	antBytes, err := OpenAIRequestToAnthropic([]byte(oaiReq), "claude-3-5-sonnet-20241022")
	if err != nil {
		t.Fatalf("OpenAIRequestToAnthropic failed: %v", err)
	}

	var ant AnthropicMessagesRequest
	if err := json.Unmarshal(antBytes, &ant); err != nil {
		t.Fatalf("unmarshal translated anthropic req: %v", err)
	}

	if ant.Model != "claude-3-5-sonnet-20241022" {
		t.Fatalf("expected rewritten model, got %q", ant.Model)
	}
	if ExtractTextContent(ant.System) != "You are a concise engineer." {
		t.Fatalf("unexpected system prompt: %s", ant.System)
	}
	if len(ant.Messages) != 3 {
		t.Fatalf("expected 3 messages (user, assistant tool_use, user tool_result), got %d", len(ant.Messages))
	}
	if len(ant.Tools) != 1 || ant.Tools[0].Name != "get_weather" {
		t.Fatalf("unexpected anthropic tools: %+v", ant.Tools)
	}

	// Verify tool_use in assistant message
	var assistantBlocks []AnthropicContentBlock
	if err := json.Unmarshal(ant.Messages[1].Content, &assistantBlocks); err != nil {
		t.Fatalf("unmarshal assistant blocks: %v", err)
	}
	if len(assistantBlocks) != 1 || assistantBlocks[0].Type != "tool_use" || assistantBlocks[0].ID != "call_1" {
		t.Fatalf("unexpected assistant blocks: %+v", assistantBlocks)
	}

	// Verify tool_result in user message
	var toolResBlocks []AnthropicContentBlock
	if err := json.Unmarshal(ant.Messages[2].Content, &toolResBlocks); err != nil {
		t.Fatalf("unmarshal tool_result blocks: %v", err)
	}
	if len(toolResBlocks) != 1 || toolResBlocks[0].Type != "tool_result" || toolResBlocks[0].ToolUseID != "call_1" {
		t.Fatalf("unexpected tool_result blocks: %+v", toolResBlocks)
	}
}

func TestAnthropicRequestToOpenAIWithTools(t *testing.T) {
	antReq := `{
		"model": "claude-3-5-sonnet-20241022",
		"max_tokens": 256,
		"system": "Be precise.",
		"messages": [
			{"role": "user", "content": "Get balance"},
			{"role": "assistant", "content": [
				{"type": "text", "text": "Checking now."},
				{"type": "tool_use", "id": "toolu_9", "name": "get_balance", "input": {"account": "main"}}
			]},
			{"role": "user", "content": [
				{"type": "tool_result", "tool_use_id": "toolu_9", "content": "$42.00"}
			]}
		],
		"tools": [{
			"name": "get_balance",
			"description": "Read balance",
			"input_schema": {"type": "object"}
		}],
		"tool_choice": {"type": "tool", "name": "get_balance"}
	}`

	oaiBytes, err := AnthropicRequestToOpenAI([]byte(antReq), "gpt-4o-mini")
	if err != nil {
		t.Fatalf("AnthropicRequestToOpenAI failed: %v", err)
	}

	var oai OpenAIChatRequest
	if err := json.Unmarshal(oaiBytes, &oai); err != nil {
		t.Fatalf("unmarshal openai req: %v", err)
	}
	if oai.Model != "gpt-4o-mini" {
		t.Fatalf("expected gpt-4o-mini, got %q", oai.Model)
	}
	if len(oai.Messages) != 4 {
		t.Fatalf("expected 4 messages (system, user, assistant, tool), got %d", len(oai.Messages))
	}
	if oai.Messages[2].Role != "assistant" || len(oai.Messages[2].ToolCalls) != 1 {
		t.Fatalf("expected assistant tool_calls, got %+v", oai.Messages[2])
	}
	if oai.Messages[3].Role != "tool" || oai.Messages[3].ToolCallID != "toolu_9" {
		t.Fatalf("expected tool message, got %+v", oai.Messages[3])
	}
	if !strings.Contains(string(oai.ToolChoice), `"get_balance"`) {
		t.Fatalf("unexpected tool_choice: %s", oai.ToolChoice)
	}
}

func TestNonStreamingResponseTranslations(t *testing.T) {
	antResp := `{
		"id": "msg_abc",
		"type": "message",
		"role": "assistant",
		"model": "claude-3-5-sonnet-20241022",
		"stop_reason": "tool_use",
		"content": [
			{"type": "text", "text": "Calling tool."},
			{"type": "tool_use", "id": "toolu_1", "name": "lookup", "input": {"q": "go"}}
		],
		"usage": {"input_tokens": 50, "output_tokens": 20}
	}`

	oaiBytes, usage, err := AnthropicResponseToOpenAI([]byte(antResp), "")
	if err != nil {
		t.Fatalf("AnthropicResponseToOpenAI failed: %v", err)
	}
	if usage.TotalTokens != 70 {
		t.Fatalf("expected 70 total tokens, got %+v", usage)
	}

	var oai OpenAIChatResponse
	if err := json.Unmarshal(oaiBytes, &oai); err != nil {
		t.Fatal(err)
	}
	if oai.Choices[0].FinishReason != "tool_calls" {
		t.Fatalf("expected finish_reason tool_calls, got %q", oai.Choices[0].FinishReason)
	}
	if len(oai.Choices[0].Message.ToolCalls) != 1 || oai.Choices[0].Message.ToolCalls[0].Function.Name != "lookup" {
		t.Fatalf("unexpected tool calls: %+v", oai.Choices[0].Message.ToolCalls)
	}

	// Translate back to Anthropic and verify symmetry.
	antRoundTrip, usage2, err := OpenAIResponseToAnthropic(oaiBytes, "")
	if err != nil {
		t.Fatalf("OpenAIResponseToAnthropic failed: %v", err)
	}
	if usage2.InputTokens != 50 || usage2.OutputTokens != 20 {
		t.Fatalf("round-trip usage mismatch: %+v", usage2)
	}
	var ant2 AnthropicMessagesResponse
	if err := json.Unmarshal(antRoundTrip, &ant2); err != nil {
		t.Fatal(err)
	}
	if ant2.StopReason != "tool_use" || len(ant2.Content) != 2 {
		t.Fatalf("unexpected round-trip anthropic response: %+v", ant2)
	}
}

func TestAnthropicToOpenAIStreamTranslation(t *testing.T) {
	tr := NewAnthropicToOpenAIStreamTranslator("claude-3-5-sonnet-20241022")
	inputs := []SSEEvent{
		{Event: "message_start", Data: `{"type":"message_start","message":{"id":"msg_77","model":"claude-3-5-sonnet-20241022","usage":{"input_tokens":42,"output_tokens":1}}}`},
		{Event: "content_block_start", Data: `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
		{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hello "}}`},
		{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"world"}}`},
		{Event: "content_block_start", Data: `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_5","name":"search","input":{}}}`},
		{Event: "content_block_delta", Data: `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"vcr\"}"}}`},
		{Event: "message_delta", Data: `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":19}}`},
		{Event: "message_stop", Data: `{"type":"message_stop"}`},
	}

	var emitted []SSEEvent
	for _, in := range inputs {
		evs, err := tr.TranslateEvent(in)
		if err != nil {
			t.Fatalf("TranslateEvent error: %v", err)
		}
		emitted = append(emitted, evs...)
	}
	emitted = append(emitted, tr.Flush()...)

	var text strings.Builder
	var toolArgs strings.Builder
	var toolName string
	var finishReason string
	var sawDone bool

	for _, ev := range emitted {
		if ev.IsDone() {
			sawDone = true
			continue
		}
		var chunk OpenAIChatChunk
		if err := json.Unmarshal([]byte(ev.Data), &chunk); err != nil {
			t.Fatalf("invalid openai chunk %q: %v", ev.Data, err)
		}
		if len(chunk.Choices) > 0 {
			c := chunk.Choices[0]
			text.WriteString(c.Delta.Content)
			for _, tc := range c.Delta.ToolCalls {
				if tc.Function.Name != "" {
					toolName = tc.Function.Name
				}
				toolArgs.WriteString(tc.Function.Arguments)
			}
			if c.FinishReason != nil {
				finishReason = *c.FinishReason
			}
		}
	}

	if text.String() != "Hello world" {
		t.Fatalf("expected 'Hello world', got %q", text.String())
	}
	if toolName != "search" || toolArgs.String() != `{"q":"vcr"}` {
		t.Fatalf("unexpected translated tool call: name=%q args=%q", toolName, toolArgs.String())
	}
	if finishReason != "tool_calls" || !sawDone {
		t.Fatalf("expected finish_reason=tool_calls and [DONE], got %q, done=%v", finishReason, sawDone)
	}
	if u := tr.Usage(); u.InputTokens != 42 || u.OutputTokens != 19 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}

func TestOpenAIToAnthropicStreamTranslation(t *testing.T) {
	tr := NewOpenAIToAnthropicStreamTranslator("gpt-4o-mini")
	inputs := []SSEEvent{
		{Data: `{"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"role":"assistant","content":"Hi "},"finish_reason":null}]}`},
		{Data: `{"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_9","type":"function","function":{"name":"ping","arguments":"{\"host\":"}}]},"finish_reason":null}]}`},
		{Data: `{"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"local\"}"}}]},"finish_reason":null}]}`},
		{Data: `{"id":"chatcmpl-9","object":"chat.completion.chunk","model":"gpt-4o-mini","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":30,"completion_tokens":12,"total_tokens":42}}`},
		{Data: `[DONE]`},
	}

	var emitted []SSEEvent
	for _, in := range inputs {
		evs, err := tr.TranslateEvent(in)
		if err != nil {
			t.Fatalf("TranslateEvent error: %v", err)
		}
		emitted = append(emitted, evs...)
	}

	var eventNames []string
	var text strings.Builder
	var partialJSON strings.Builder
	for _, ev := range emitted {
		eventNames = append(eventNames, ev.Event)
		var ae AnthropicStreamEvent
		if err := json.Unmarshal([]byte(ev.Data), &ae); err != nil {
			t.Fatalf("invalid anthropic chunk: %v", err)
		}
		if ae.Delta != nil {
			text.WriteString(ae.Delta.Text)
			partialJSON.WriteString(ae.Delta.PartialJSON)
		}
	}

	if text.String() != "Hi " {
		t.Fatalf("expected 'Hi ', got %q", text.String())
	}
	if partialJSON.String() != `{"host":"local"}` {
		t.Fatalf("unexpected partial JSON: %q", partialJSON.String())
	}
	if len(eventNames) == 0 || eventNames[0] != "message_start" || eventNames[len(eventNames)-1] != "message_stop" {
		t.Fatalf("unexpected anthropic event lifecycle: %v", eventNames)
	}
	if u := tr.Usage(); u.InputTokens != 30 || u.OutputTokens != 12 {
		t.Fatalf("unexpected usage: %+v", u)
	}
}
