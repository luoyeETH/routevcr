package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// RewriteRequestModel updates the top-level "model" field of a JSON request payload
// while preserving all other fields untouched.
func RewriteRequestModel(rawBody []byte, newModel string) ([]byte, error) {
	if newModel == "" {
		return rawBody, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &obj); err != nil {
		return nil, fmt.Errorf("decode request json for model rewrite: %w", err)
	}
	encoded, err := json.Marshal(newModel)
	if err != nil {
		return nil, err
	}
	obj["model"] = encoded
	return json.Marshal(obj)
}

// OpenAIRequestToAnthropic converts an OpenAI Chat Completions payload into an
// Anthropic Messages payload, preserving system prompts, tools, and multi-turn tool calls.
func OpenAIRequestToAnthropic(rawBody []byte, modelOverride string) ([]byte, error) {
	var req OpenAIChatRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		return nil, fmt.Errorf("decode openai request: %w", err)
	}

	model := req.Model
	if modelOverride != "" {
		model = modelOverride
	}
	maxTokens := req.MaxTokens
	if req.MaxCompletionTokens > 0 {
		maxTokens = req.MaxCompletionTokens
	}
	if maxTokens <= 0 {
		maxTokens = 4096
	}

	var systemParts []string
	var antMsgs []AnthropicMessage

	appendUserBlocks := func(blocks []AnthropicContentBlock) {
		if len(blocks) == 0 {
			return
		}
		// Merge adjacent user turns (such as consecutive tool_result messages).
		if len(antMsgs) > 0 && antMsgs[len(antMsgs)-1].Role == "user" {
			var existing []AnthropicContentBlock
			if err := json.Unmarshal(antMsgs[len(antMsgs)-1].Content, &existing); err == nil {
				existing = append(existing, blocks...)
				raw, _ := json.Marshal(existing)
				antMsgs[len(antMsgs)-1].Content = raw
				return
			}
			prevText := ExtractTextContent(antMsgs[len(antMsgs)-1].Content)
			merged := make([]AnthropicContentBlock, 0, len(blocks)+1)
			if prevText != "" {
				merged = append(merged, AnthropicContentBlock{Type: "text", Text: prevText})
			}
			merged = append(merged, blocks...)
			raw, _ := json.Marshal(merged)
			antMsgs[len(antMsgs)-1].Content = raw
			return
		}
		raw, _ := json.Marshal(blocks)
		antMsgs = append(antMsgs, AnthropicMessage{Role: "user", Content: raw})
	}

	for _, msg := range req.Messages {
		role := strings.ToLower(msg.Role)
		switch role {
		case "system", "developer":
			if text := ExtractTextContent(msg.Content); text != "" {
				systemParts = append(systemParts, text)
			}
		case "tool":
			contentStr := ExtractTextContent(msg.Content)
			rawContent, _ := json.Marshal(contentStr)
			appendUserBlocks([]AnthropicContentBlock{{
				Type:      "tool_result",
				ToolUseID: msg.ToolCallID,
				Content:   rawContent,
			}})
		case "assistant":
			var blocks []AnthropicContentBlock
			if text := ExtractTextContent(msg.Content); text != "" {
				blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: text})
			}
			for _, tc := range msg.ToolCalls {
				inputRaw := json.RawMessage(`{}`)
				if strings.TrimSpace(tc.Function.Arguments) != "" {
					if json.Valid([]byte(tc.Function.Arguments)) {
						inputRaw = json.RawMessage(tc.Function.Arguments)
					} else {
						encoded, _ := json.Marshal(map[string]string{"raw": tc.Function.Arguments})
						inputRaw = encoded
					}
				}
				blocks = append(blocks, AnthropicContentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Function.Name,
					Input: inputRaw,
				})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: ""})
			}
			raw, _ := json.Marshal(blocks)
			antMsgs = append(antMsgs, AnthropicMessage{Role: "assistant", Content: raw})
		default:
			text := ExtractTextContent(msg.Content)
			appendUserBlocks([]AnthropicContentBlock{{Type: "text", Text: text}})
		}
	}

	out := AnthropicMessagesRequest{
		Model:       model,
		MaxTokens:   maxTokens,
		Messages:    antMsgs,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		Stream:      req.Stream,
	}

	if len(systemParts) > 0 {
		sysRaw, _ := json.Marshal(strings.Join(systemParts, "\n\n"))
		out.System = sysRaw
	}

	if len(req.Stop) > 0 {
		var single string
		if err := json.Unmarshal(req.Stop, &single); err == nil && single != "" {
			out.StopSequences = []string{single}
		} else {
			var multi []string
			if err := json.Unmarshal(req.Stop, &multi); err == nil {
				out.StopSequences = multi
			}
		}
	}

	for _, tool := range req.Tools {
		schema := tool.Function.Parameters
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out.Tools = append(out.Tools, AnthropicTool{
			Name:        tool.Function.Name,
			Description: tool.Function.Description,
			InputSchema: schema,
		})
	}

	if len(req.ToolChoice) > 0 {
		out.ToolChoice = translateOpenAIToolChoice(req.ToolChoice)
	}

	return json.Marshal(out)
}

func translateOpenAIToolChoice(raw json.RawMessage) json.RawMessage {
	var strChoice string
	if err := json.Unmarshal(raw, &strChoice); err == nil {
		switch strChoice {
		case "auto":
			return json.RawMessage(`{"type":"auto"}`)
		case "required":
			return json.RawMessage(`{"type":"any"}`)
		default:
			return nil
		}
	}
	var obj struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && obj.Function.Name != "" {
		b, _ := json.Marshal(map[string]string{"type": "tool", "name": obj.Function.Name})
		return b
	}
	return nil
}

// AnthropicRequestToOpenAI converts an Anthropic Messages payload into an
// OpenAI Chat Completions payload.
func AnthropicRequestToOpenAI(rawBody []byte, modelOverride string) ([]byte, error) {
	var req AnthropicMessagesRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		return nil, fmt.Errorf("decode anthropic request: %w", err)
	}

	model := req.Model
	if modelOverride != "" {
		model = modelOverride
	}

	var msgs []OpenAIMessage
	if sys := ExtractTextContent(req.System); sys != "" {
		sysRaw, _ := json.Marshal(sys)
		msgs = append(msgs, OpenAIMessage{Role: "system", Content: sysRaw})
	}

	for _, m := range req.Messages {
		var blocks []AnthropicContentBlock
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			// Plain string content.
			text := ExtractTextContent(m.Content)
			rawText, _ := json.Marshal(text)
			msgs = append(msgs, OpenAIMessage{Role: m.Role, Content: rawText})
			continue
		}

		if m.Role == "assistant" {
			var textParts []string
			var toolCalls []OpenAIToolCall
			for _, b := range blocks {
				switch b.Type {
				case "text":
					if b.Text != "" {
						textParts = append(textParts, b.Text)
					}
				case "tool_use":
					args := "{}"
					if len(b.Input) > 0 {
						args = string(b.Input)
					}
					toolCalls = append(toolCalls, OpenAIToolCall{
						ID:   b.ID,
						Type: "function",
						Function: OpenAIToolCallFunction{
							Name:      b.Name,
							Arguments: args,
						},
					})
				}
			}
			var contentRaw json.RawMessage
			if len(textParts) > 0 {
				contentRaw, _ = json.Marshal(strings.Join(textParts, "\n"))
			}
			msgs = append(msgs, OpenAIMessage{
				Role:      "assistant",
				Content:   contentRaw,
				ToolCalls: toolCalls,
			})
			continue
		}

		// User message may carry tool_result blocks and/or text blocks.
		var userTexts []string
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				resText := ExtractTextContent(b.Content)
				rawRes, _ := json.Marshal(resText)
				msgs = append(msgs, OpenAIMessage{
					Role:       "tool",
					ToolCallID: b.ToolUseID,
					Content:    rawRes,
				})
			case "text":
				if b.Text != "" {
					userTexts = append(userTexts, b.Text)
				}
			}
		}
		if len(userTexts) > 0 {
			rawText, _ := json.Marshal(strings.Join(userTexts, "\n"))
			msgs = append(msgs, OpenAIMessage{Role: "user", Content: rawText})
		}
	}

	out := OpenAIChatRequest{
		Model:       model,
		Messages:    msgs,
		MaxTokens:   req.MaxTokens,
		Temperature: req.Temperature,
		TopP:        req.TopP,
		Stream:      req.Stream,
	}

	if req.Stream {
		out.StreamOptions = json.RawMessage(`{"include_usage":true}`)
	}
	if len(req.StopSequences) > 0 {
		stopRaw, _ := json.Marshal(req.StopSequences)
		out.Stop = stopRaw
	}
	for _, t := range req.Tools {
		out.Tools = append(out.Tools, OpenAITool{
			Type: "function",
			Function: OpenAIToolFunction{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.InputSchema,
			},
		})
	}
	if len(req.ToolChoice) > 0 {
		out.ToolChoice = translateAnthropicToolChoice(req.ToolChoice)
	}

	return json.Marshal(out)
}

func translateAnthropicToolChoice(raw json.RawMessage) json.RawMessage {
	var tc struct {
		Type string `json:"type"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &tc); err != nil {
		return nil
	}
	switch tc.Type {
	case "auto":
		return json.RawMessage(`"auto"`)
	case "any":
		return json.RawMessage(`"required"`)
	case "tool":
		if tc.Name != "" {
			b, _ := json.Marshal(map[string]any{
				"type":     "function",
				"function": map[string]string{"name": tc.Name},
			})
			return b
		}
	}
	return nil
}

// AnthropicResponseToOpenAI converts a non-streaming Anthropic Messages response
// into an OpenAI Chat Completions response along with normalized token usage.
func AnthropicResponseToOpenAI(rawBody []byte, modelOverride string) ([]byte, Usage, error) {
	var ant AnthropicMessagesResponse
	if err := json.Unmarshal(rawBody, &ant); err != nil {
		return nil, Usage{}, fmt.Errorf("decode anthropic response: %w", err)
	}

	var textParts []string
	var toolCalls []OpenAIToolCall
	for _, b := range ant.Content {
		switch b.Type {
		case "text":
			textParts = append(textParts, b.Text)
		case "tool_use":
			args := "{}"
			if len(b.Input) > 0 {
				args = string(b.Input)
			}
			toolCalls = append(toolCalls, OpenAIToolCall{
				ID:   b.ID,
				Type: "function",
				Function: OpenAIToolCallFunction{
					Name:      b.Name,
					Arguments: args,
				},
			})
		}
	}

	var contentRaw json.RawMessage
	if len(textParts) > 0 {
		contentRaw, _ = json.Marshal(strings.Join(textParts, ""))
	} else if len(toolCalls) == 0 {
		contentRaw = json.RawMessage(`""`)
	} else {
		contentRaw = json.RawMessage(`null`)
	}

	model := ant.Model
	if modelOverride != "" {
		model = modelOverride
	}
	id := ant.ID
	if id == "" {
		id = fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano())
	} else if !strings.HasPrefix(id, "chatcmpl-") {
		id = "chatcmpl-" + id
	}

	usage := Usage{
		InputTokens:  ant.Usage.InputTokens,
		OutputTokens: ant.Usage.OutputTokens,
		TotalTokens:  ant.Usage.InputTokens + ant.Usage.OutputTokens,
	}

	resp := OpenAIChatResponse{
		ID:      id,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []OpenAIChoice{{
			Index: 0,
			Message: OpenAIMessage{
				Role:      "assistant",
				Content:   contentRaw,
				ToolCalls: toolCalls,
			},
			FinishReason: mapAnthropicStopReason(ant.StopReason),
		}},
		Usage: &OpenAIUsage{
			PromptTokens:     usage.InputTokens,
			CompletionTokens: usage.OutputTokens,
			TotalTokens:      usage.TotalTokens,
		},
	}

	out, err := json.Marshal(resp)
	return out, usage, err
}

// OpenAIResponseToAnthropic converts a non-streaming OpenAI Chat Completions
// response into an Anthropic Messages response along with normalized token usage.
func OpenAIResponseToAnthropic(rawBody []byte, modelOverride string) ([]byte, Usage, error) {
	var oai OpenAIChatResponse
	if err := json.Unmarshal(rawBody, &oai); err != nil {
		return nil, Usage{}, fmt.Errorf("decode openai response: %w", err)
	}

	var blocks []AnthropicContentBlock
	stopReason := "end_turn"
	if len(oai.Choices) > 0 {
		choice := oai.Choices[0]
		if text := ExtractTextContent(choice.Message.Content); text != "" {
			blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: text})
		}
		for _, tc := range choice.Message.ToolCalls {
			inputRaw := json.RawMessage(`{}`)
			if strings.TrimSpace(tc.Function.Arguments) != "" && json.Valid([]byte(tc.Function.Arguments)) {
				inputRaw = json.RawMessage(tc.Function.Arguments)
			}
			blocks = append(blocks, AnthropicContentBlock{
				Type:  "tool_use",
				ID:    tc.ID,
				Name:  tc.Function.Name,
				Input: inputRaw,
			})
		}
		stopReason = mapOpenAIFinishReason(choice.FinishReason)
	}
	if len(blocks) == 0 {
		blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: ""})
	}

	model := oai.Model
	if modelOverride != "" {
		model = modelOverride
	}
	id := oai.ID
	if id == "" {
		id = fmt.Sprintf("msg_%d", time.Now().UnixNano())
	} else if !strings.HasPrefix(id, "msg_") {
		id = "msg_" + strings.TrimPrefix(id, "chatcmpl-")
	}

	var usage Usage
	if oai.Usage != nil {
		usage.InputTokens = oai.Usage.PromptTokens
		usage.OutputTokens = oai.Usage.CompletionTokens
		usage.TotalTokens = oai.Usage.TotalTokens
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.InputTokens + usage.OutputTokens
		}
	}

	resp := AnthropicMessagesResponse{
		ID:         id,
		Type:       "message",
		Role:       "assistant",
		Content:    blocks,
		Model:      model,
		StopReason: stopReason,
		Usage: AnthropicUsage{
			InputTokens:  usage.InputTokens,
			OutputTokens: usage.OutputTokens,
		},
	}
	out, err := json.Marshal(resp)
	return out, usage, err
}

func mapAnthropicStopReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "":
		return "stop"
	case "max_tokens":
		return "length"
	case "tool_use":
		return "tool_calls"
	default:
		return "stop"
	}
}

func mapOpenAIFinishReason(reason string) string {
	switch reason {
	case "stop", "":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "tool_calls", "function_call":
		return "tool_use"
	default:
		return "end_turn"
	}
}

// --- Stateful Streaming SSE Translators ---

// StreamTranslator incrementally translates upstream SSE events into downstream
// SSE events while tracking token usage.
type StreamTranslator interface {
	TranslateEvent(ev SSEEvent) ([]SSEEvent, error)
	Flush() []SSEEvent
	Usage() Usage
}

// PassthroughStreamTracker passes SSE events through unchanged while extracting usage.
type PassthroughStreamTracker struct {
	format Format
	usage  Usage
	chars  int64
}

// NewPassthroughStreamTracker tracks token usage for same-protocol SSE streams.
func NewPassthroughStreamTracker(format Format) *PassthroughStreamTracker {
	return &PassthroughStreamTracker{format: format}
}

func (p *PassthroughStreamTracker) TranslateEvent(ev SSEEvent) ([]SSEEvent, error) {
	if !ev.IsDone() && strings.TrimSpace(ev.Data) != "" {
		switch p.format {
		case FormatOpenAI:
			var chunk OpenAIChatChunk
			if err := json.Unmarshal([]byte(ev.Data), &chunk); err == nil {
				if chunk.Usage != nil {
					p.usage.InputTokens = chunk.Usage.PromptTokens
					p.usage.OutputTokens = chunk.Usage.CompletionTokens
					p.usage.TotalTokens = chunk.Usage.TotalTokens
					if p.usage.TotalTokens == 0 {
						p.usage.TotalTokens = p.usage.InputTokens + p.usage.OutputTokens
					}
				}
				for _, c := range chunk.Choices {
					p.chars += int64(len(c.Delta.Content))
					for _, tc := range c.Delta.ToolCalls {
						p.chars += int64(len(tc.Function.Name) + len(tc.Function.Arguments))
					}
				}
			}
		case FormatAnthropic:
			var ae AnthropicStreamEvent
			if err := json.Unmarshal([]byte(ev.Data), &ae); err == nil {
				if ae.Message != nil {
					p.usage.InputTokens = ae.Message.Usage.InputTokens
					if ae.Message.Usage.OutputTokens > p.usage.OutputTokens {
						p.usage.OutputTokens = ae.Message.Usage.OutputTokens
					}
				}
				if ae.Usage != nil {
					if ae.Usage.InputTokens > 0 {
						p.usage.InputTokens = ae.Usage.InputTokens
					}
					if ae.Usage.OutputTokens > 0 {
						p.usage.OutputTokens = ae.Usage.OutputTokens
					}
				}
				if ae.Delta != nil {
					p.chars += int64(len(ae.Delta.Text) + len(ae.Delta.PartialJSON))
				}
				p.usage.TotalTokens = p.usage.InputTokens + p.usage.OutputTokens
			}
		}
	}
	return []SSEEvent{ev}, nil
}

func (p *PassthroughStreamTracker) Flush() []SSEEvent { return nil }

func (p *PassthroughStreamTracker) Usage() Usage {
	u := p.usage
	if u.OutputTokens == 0 && p.chars > 0 {
		u.OutputTokens = (p.chars + 3) / 4
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	return u
}

// AnthropicToOpenAIStreamTranslator translates Anthropic SSE events into OpenAI
// Chat Completion streaming chunks (including streaming tool_use -> tool_calls).
type AnthropicToOpenAIStreamTranslator struct {
	id            string
	model         string
	created       int64
	usage         Usage
	toolBlockMap  map[int]int
	nextToolIndex int
	sentDone      bool
	outputChars   int64
}

// NewAnthropicToOpenAIStreamTranslator constructs a stateful Anthropic -> OpenAI SSE translator.
func NewAnthropicToOpenAIStreamTranslator(modelFallback string) *AnthropicToOpenAIStreamTranslator {
	return &AnthropicToOpenAIStreamTranslator{
		id:           fmt.Sprintf("chatcmpl-%d", time.Now().UnixNano()),
		model:        modelFallback,
		created:      time.Now().Unix(),
		toolBlockMap: make(map[int]int),
	}
}

func (t *AnthropicToOpenAIStreamTranslator) TranslateEvent(ev SSEEvent) ([]SSEEvent, error) {
	if strings.TrimSpace(ev.Data) == "" {
		return nil, nil
	}
	var ae AnthropicStreamEvent
	if err := json.Unmarshal([]byte(ev.Data), &ae); err != nil {
		return nil, nil
	}
	eventType := ae.Type
	if eventType == "" {
		eventType = ev.Event
	}

	switch eventType {
	case "message_start":
		if ae.Message != nil {
			if ae.Message.ID != "" {
				t.id = "chatcmpl-" + ae.Message.ID
			}
			if ae.Message.Model != "" {
				t.model = ae.Message.Model
			}
			t.usage.InputTokens = ae.Message.Usage.InputTokens
			t.usage.OutputTokens = ae.Message.Usage.OutputTokens
			t.usage.TotalTokens = t.usage.InputTokens + t.usage.OutputTokens
		}
		chunk := t.makeChunk(OpenAIChunkDelta{Role: "assistant"}, nil, nil)
		return []SSEEvent{chunk}, nil

	case "content_block_start":
		if ae.ContentBlock != nil && ae.ContentBlock.Type == "tool_use" {
			toolIdx := t.nextToolIndex
			t.nextToolIndex++
			t.toolBlockMap[ae.Index] = toolIdx
			idxCopy := toolIdx
			chunk := t.makeChunk(OpenAIChunkDelta{
				ToolCalls: []OpenAIToolCall{{
					Index: &idxCopy,
					ID:    ae.ContentBlock.ID,
					Type:  "function",
					Function: OpenAIToolCallFunction{
						Name:      ae.ContentBlock.Name,
						Arguments: "",
					},
				}},
			}, nil, nil)
			return []SSEEvent{chunk}, nil
		}
		return nil, nil

	case "content_block_delta":
		if ae.Delta == nil {
			return nil, nil
		}
		switch ae.Delta.Type {
		case "text_delta":
			if ae.Delta.Text == "" {
				return nil, nil
			}
			t.outputChars += int64(len(ae.Delta.Text))
			return []SSEEvent{t.makeChunk(OpenAIChunkDelta{Content: ae.Delta.Text}, nil, nil)}, nil
		case "input_json_delta":
			toolIdx, ok := t.toolBlockMap[ae.Index]
			if !ok {
				toolIdx = t.nextToolIndex
				t.nextToolIndex++
				t.toolBlockMap[ae.Index] = toolIdx
			}
			t.outputChars += int64(len(ae.Delta.PartialJSON))
			idxCopy := toolIdx
			return []SSEEvent{t.makeChunk(OpenAIChunkDelta{
				ToolCalls: []OpenAIToolCall{{
					Index: &idxCopy,
					Function: OpenAIToolCallFunction{
						Arguments: ae.Delta.PartialJSON,
					},
				}},
			}, nil, nil)}, nil
		}
		return nil, nil

	case "message_delta":
		if ae.Usage != nil {
			if ae.Usage.InputTokens > 0 {
				t.usage.InputTokens = ae.Usage.InputTokens
			}
			if ae.Usage.OutputTokens > 0 {
				t.usage.OutputTokens = ae.Usage.OutputTokens
			}
			t.usage.TotalTokens = t.usage.InputTokens + t.usage.OutputTokens
		}
		reason := "stop"
		if ae.Delta != nil && ae.Delta.StopReason != "" {
			reason = mapAnthropicStopReason(ae.Delta.StopReason)
		}
		u := &OpenAIUsage{
			PromptTokens:     t.usage.InputTokens,
			CompletionTokens: t.usage.OutputTokens,
			TotalTokens:      t.usage.TotalTokens,
		}
		return []SSEEvent{t.makeChunk(OpenAIChunkDelta{}, &reason, u)}, nil

	case "message_stop":
		if t.sentDone {
			return nil, nil
		}
		t.sentDone = true
		return []SSEEvent{{Data: "[DONE]"}}, nil

	case "error":
		msg := "upstream anthropic stream error"
		if ae.Error != nil && ae.Error.Message != "" {
			msg = ae.Error.Message
		}
		return []SSEEvent{{Data: string(FormatErrorJSON(FormatOpenAI, "upstream_error", "stream_error", msg))}}, nil

	default:
		return nil, nil
	}
}

func (t *AnthropicToOpenAIStreamTranslator) Flush() []SSEEvent {
	if t.sentDone {
		return nil
	}
	t.sentDone = true
	return []SSEEvent{{Data: "[DONE]"}}
}

func (t *AnthropicToOpenAIStreamTranslator) Usage() Usage {
	u := t.usage
	if u.OutputTokens == 0 && t.outputChars > 0 {
		u.OutputTokens = (t.outputChars + 3) / 4
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	return u
}

func (t *AnthropicToOpenAIStreamTranslator) makeChunk(delta OpenAIChunkDelta, finish *string, usage *OpenAIUsage) SSEEvent {
	c := OpenAIChatChunk{
		ID:      t.id,
		Object:  "chat.completion.chunk",
		Created: t.created,
		Model:   t.model,
		Choices: []OpenAIChunkChoice{{
			Index:        0,
			Delta:        delta,
			FinishReason: finish,
		}},
		Usage: usage,
	}
	b, _ := json.Marshal(c)
	return SSEEvent{Data: string(b)}
}

// OpenAIToAnthropicStreamTranslator translates OpenAI Chat Completion SSE chunks
// into Anthropic Messages streaming events.
type OpenAIToAnthropicStreamTranslator struct {
	id            string
	model         string
	started       bool
	finished      bool
	nextBlockIdx  int
	textBlockIdx  int
	toolBlockMap  map[int]int
	openBlocks    []int
	stopReason    string
	usage         Usage
	outputChars   int64
}

// NewOpenAIToAnthropicStreamTranslator constructs a stateful OpenAI -> Anthropic SSE translator.
func NewOpenAIToAnthropicStreamTranslator(modelFallback string) *OpenAIToAnthropicStreamTranslator {
	return &OpenAIToAnthropicStreamTranslator{
		id:           fmt.Sprintf("msg_%d", time.Now().UnixNano()),
		model:        modelFallback,
		textBlockIdx: -1,
		toolBlockMap: make(map[int]int),
		stopReason:   "end_turn",
	}
}

func (t *OpenAIToAnthropicStreamTranslator) TranslateEvent(ev SSEEvent) ([]SSEEvent, error) {
	if ev.IsDone() {
		return t.finalize(), nil
	}
	if strings.TrimSpace(ev.Data) == "" {
		return nil, nil
	}

	var chunk OpenAIChatChunk
	if err := json.Unmarshal([]byte(ev.Data), &chunk); err != nil {
		return nil, nil
	}

	var out []SSEEvent
	if chunk.ID != "" {
		t.id = "msg_" + strings.TrimPrefix(chunk.ID, "chatcmpl-")
	}
	if chunk.Model != "" {
		t.model = chunk.Model
	}
	if chunk.Usage != nil {
		t.usage.InputTokens = chunk.Usage.PromptTokens
		t.usage.OutputTokens = chunk.Usage.CompletionTokens
		t.usage.TotalTokens = chunk.Usage.TotalTokens
		if t.usage.TotalTokens == 0 {
			t.usage.TotalTokens = t.usage.InputTokens + t.usage.OutputTokens
		}
	}

	if !t.started {
		t.started = true
		out = append(out, t.makeAnthropicEvent("message_start", AnthropicStreamEvent{
			Type: "message_start",
			Message: &AnthropicMessagesResponse{
				ID:      t.id,
				Type:    "message",
				Role:    "assistant",
				Content: []AnthropicContentBlock{},
				Model:   t.model,
				Usage:   AnthropicUsage{InputTokens: t.usage.InputTokens},
			},
		}))
	}

	if len(chunk.Choices) == 0 {
		return out, nil
	}
	choice := chunk.Choices[0]

	if choice.Delta.Content != "" {
		if t.textBlockIdx < 0 {
			t.textBlockIdx = t.nextBlockIdx
			t.nextBlockIdx++
			t.openBlocks = append(t.openBlocks, t.textBlockIdx)
			out = append(out, t.makeAnthropicEvent("content_block_start", AnthropicStreamEvent{
				Type:         "content_block_start",
				Index:        t.textBlockIdx,
				ContentBlock: &AnthropicContentBlock{Type: "text", Text: ""},
			}))
		}
		t.outputChars += int64(len(choice.Delta.Content))
		out = append(out, t.makeAnthropicEvent("content_block_delta", AnthropicStreamEvent{
			Type:  "content_block_delta",
			Index: t.textBlockIdx,
			Delta: &AnthropicDelta{Type: "text_delta", Text: choice.Delta.Content},
		}))
	}

	for _, tc := range choice.Delta.ToolCalls {
		tcKey := 0
		if tc.Index != nil {
			tcKey = *tc.Index
		}
		blockIdx, exists := t.toolBlockMap[tcKey]
		if !exists {
			blockIdx = t.nextBlockIdx
			t.nextBlockIdx++
			t.toolBlockMap[tcKey] = blockIdx
			t.openBlocks = append(t.openBlocks, blockIdx)
			id := tc.ID
			if id == "" {
				id = fmt.Sprintf("toolu_%d", blockIdx)
			}
			out = append(out, t.makeAnthropicEvent("content_block_start", AnthropicStreamEvent{
				Type:  "content_block_start",
				Index: blockIdx,
				ContentBlock: &AnthropicContentBlock{
					Type:  "tool_use",
					ID:    id,
					Name:  tc.Function.Name,
					Input: json.RawMessage(`{}`),
				},
			}))
		}
		if tc.Function.Arguments != "" {
			t.outputChars += int64(len(tc.Function.Arguments))
			out = append(out, t.makeAnthropicEvent("content_block_delta", AnthropicStreamEvent{
				Type:  "content_block_delta",
				Index: blockIdx,
				Delta: &AnthropicDelta{Type: "input_json_delta", PartialJSON: tc.Function.Arguments},
			}))
		}
	}

	if choice.FinishReason != nil && *choice.FinishReason != "" {
		t.stopReason = mapOpenAIFinishReason(*choice.FinishReason)
	}

	return out, nil
}

func (t *OpenAIToAnthropicStreamTranslator) Flush() []SSEEvent {
	return t.finalize()
}

func (t *OpenAIToAnthropicStreamTranslator) finalize() []SSEEvent {
	if t.finished {
		return nil
	}
	t.finished = true
	var out []SSEEvent
	if !t.started {
		t.started = true
		out = append(out, t.makeAnthropicEvent("message_start", AnthropicStreamEvent{
			Type: "message_start",
			Message: &AnthropicMessagesResponse{
				ID:      t.id,
				Type:    "message",
				Role:    "assistant",
				Content: []AnthropicContentBlock{},
				Model:   t.model,
			},
		}))
	}
	for _, idx := range t.openBlocks {
		out = append(out, t.makeAnthropicEvent("content_block_stop", AnthropicStreamEvent{
			Type:  "content_block_stop",
			Index: idx,
		}))
	}
	t.openBlocks = nil

	u := t.Usage()
	out = append(out, t.makeAnthropicEvent("message_delta", AnthropicStreamEvent{
		Type:  "message_delta",
		Delta: &AnthropicDelta{StopReason: t.stopReason},
		Usage: &AnthropicUsage{OutputTokens: u.OutputTokens},
	}))
	out = append(out, t.makeAnthropicEvent("message_stop", AnthropicStreamEvent{
		Type: "message_stop",
	}))
	return out
}

func (t *OpenAIToAnthropicStreamTranslator) Usage() Usage {
	u := t.usage
	if u.OutputTokens == 0 && t.outputChars > 0 {
		u.OutputTokens = (t.outputChars + 3) / 4
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	return u
}

func (t *OpenAIToAnthropicStreamTranslator) makeAnthropicEvent(eventName string, payload AnthropicStreamEvent) SSEEvent {
	b, _ := json.Marshal(payload)
	return SSEEvent{Event: eventName, Data: string(b)}
}
