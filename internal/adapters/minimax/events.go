package minimax

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ToolIndex maps upstream content-block indexes to dense tool_calls
// indexes, exactly like the legacy _ToolIndex: Anthropic numbers every
// content block, the OpenAI shape numbers tool calls from 0.
type ToolIndex struct {
	byBlock map[int]int
	Count   int
}

// NewToolIndex builds an empty index.
func NewToolIndex() *ToolIndex {
	return &ToolIndex{byBlock: map[int]int{}}
}

// Of returns the dense index for a content-block index, minting one for
// never-seen blocks.
func (t *ToolIndex) Of(block int) int {
	if index, ok := t.byBlock[block]; ok {
		return index
	}
	index := t.Count
	t.byBlock[block] = index
	t.Count++
	return index
}

// BuildBody maps a canonical request onto the Anthropic Messages body:
// system parts collected to a block array, tool results folded into the
// preceding user turn, assistant tool_use blocks kept with their prose,
// stop sequences to stop_sequences, tools to input_schema, thinking and
// output_config per the model switch.
func BuildBody(request contracts.CanonicalRequest, messages []contracts.Message) map[string]any {
	if messages == nil {
		messages = request.Messages
	}
	systemParts := []string{}
	blocksOut := []map[string]any{}
	for _, message := range messages {
		rawRole := string(message.Role)
		if rawRole == "" {
			rawRole = "user"
		}
		text := ""
		if message.Content != nil {
			text = *message.Content
		}
		switch rawRole {
		case "system":
			systemParts = append(systemParts, text)
			continue
		case "tool":
			block := ToolResultBlock(message)
			if canAppendToolResult(blocksOut) {
				blocksOut[len(blocksOut)-1]["content"] =
					append(blocksOut[len(blocksOut)-1]["content"].([]any), block)
			} else {
				blocksOut = append(blocksOut, map[string]any{"role": "user", "content": []any{block}})
			}
			continue
		case "assistant":
			toolBlocks := ToolUseBlocks(message)
			if len(toolBlocks) > 0 {
				contentBlocks := []any{}
				if text != "" {
					contentBlocks = append(contentBlocks, map[string]any{"type": "text", "text": text})
				}
				for _, toolBlock := range toolBlocks {
					contentBlocks = append(contentBlocks, toolBlock)
				}
				blocksOut = append(blocksOut, map[string]any{"role": "assistant", "content": contentBlocks})
				continue
			}
		}
		blocksOut = append(blocksOut, map[string]any{"role": rawRole, "content": text})
	}

	maxTokens := request.MaxTokens
	if maxTokens == 0 {
		maxTokens = DefaultMaxTokens
	}
	if maxTokens > MaxOutputCeiling {
		maxTokens = MaxOutputCeiling
	}
	if len(blocksOut) == 0 {
		blocksOut = []map[string]any{{"role": "user", "content": ""}}
	}
	body := map[string]any{
		"model":      request.Model,
		"max_tokens": maxTokens,
		"stream":     true,
		"messages":   blocksOut,
	}
	if len(systemParts) > 0 {
		parts := []any{}
		for _, part := range systemParts {
			if part != "" {
				parts = append(parts, map[string]any{"type": "text", "text": part})
			}
		}
		if len(parts) > 0 {
			body["system"] = parts
		}
	}
	if request.Temperature != nil {
		body["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		body["top_p"] = *request.TopP
	}
	if len(request.Stop) > 0 {
		body["stop_sequences"] = request.Stop
	}
	tools := AnthropicTools(request.Tools)
	if len(tools) > 0 {
		body["tools"] = tools
	}
	for key, value := range ThinkingFields(request.Thinking, ModelCanDisableThinking(request.Model)) {
		body[key] = value
	}
	return body
}

// canAppendToolResult reports whether the last emitted block is a user turn
// made purely of tool_result blocks, the case Anthropic wants merged.
func canAppendToolResult(blocksOut []map[string]any) bool {
	if len(blocksOut) == 0 {
		return false
	}
	last := blocksOut[len(blocksOut)-1]
	if last["role"] != "user" {
		return false
	}
	content, ok := last["content"].([]any)
	if !ok || len(content) == 0 {
		return false
	}
	for _, item := range content {
		block, ok := item.(map[string]any)
		if !ok || block["type"] != "tool_result" {
			return false
		}
	}
	return true
}

// EventsFromSSE translates one Anthropic SSE payload into canonical events
// (legacy events_from_sse): content_block_start opens a tool call,
// text/thinking deltas stream prose and reasoning, input_json parts stream
// arguments, message_delta closes with usage + finish, error is terminal
// and never retryable.
func EventsFromSSE(event string, payload map[string]any, tools *ToolIndex) []contracts.CanonicalEvent {
	indexOf := tools
	if indexOf == nil {
		indexOf = NewToolIndex()
	}
	kind := asString(payload["type"])
	if kind == "" {
		kind = event
	}
	switch kind {
	case "content_block_start":
		block, _ := payload["content_block"].(map[string]any)
		if block != nil && block["type"] == "tool_use" {
			name := asString(block["name"])
			id := asString(block["id"])
			return []contracts.CanonicalEvent{{
				Type: contracts.EventTypeToolCallDelta,
				ToolCall: &contracts.ToolCallDelta{
					Index:          indexOf.Of(int(int64Value(payload["index"]))),
					ID:             &id,
					Name:           &name,
					ArgumentsDelta: "",
				},
			}}
		}
		return nil
	case "content_block_delta":
		delta, _ := payload["delta"].(map[string]any)
		if delta == nil {
			return nil
		}
		switch asString(delta["type"]) {
		case "text_delta":
			text := asString(delta["text"])
			if text == "" || IsPlaceholder(text) {
				return nil
			}
			return []contracts.CanonicalEvent{contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text}}
		case "thinking_delta":
			thought := asString(delta["thinking"])
			if thought == "" {
				return nil
			}
			return []contracts.CanonicalEvent{contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &thought}}
		case "input_json_delta":
			arguments := asString(delta["partial_json"])
			return []contracts.CanonicalEvent{{
				Type: contracts.EventTypeToolCallDelta,
				ToolCall: &contracts.ToolCallDelta{
					Index:          indexOf.Of(int(int64Value(payload["index"]))),
					ArgumentsDelta: arguments,
				},
			}}
		}
		return nil
	case "message_delta":
		delta, _ := payload["delta"].(map[string]any)
		out := []contracts.CanonicalEvent{}
		if usage := UsageFrom(payload["usage"]); usage != nil {
			out = append(out, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
		}
		stop := ""
		if delta != nil {
			stop = FinishReason(delta["stop_reason"])
		}
		if stop != "" {
			out = append(out, contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: stop})
		}
		return out
	case "error":
		errorBlock, _ := payload["error"].(map[string]any)
		message := "minimax stream error"
		code := "upstream_error"
		if errorBlock != nil {
			if typed := asString(errorBlock["message"]); typed != "" {
				message = typed
			}
			if typed := asString(errorBlock["type"]); typed != "" {
				code = typed
			}
		}
		// An in-stream error is terminal: retrying would duplicate whatever
		// text already reached the caller.
		return []contracts.CanonicalEvent{{
			Type: contracts.EventTypeError,
			Error: &contracts.EventError{
				Code: code, Message: message, Retryable: false,
			},
		}}
	}
	return nil
}

// UsageFrom maps an Anthropic usage block to the canonical Usage:
// input_tokens excludes cache reads, so both cache numbers are added back
// and the reasoning share lifted out of output_tokens_details.
func UsageFrom(raw any) *contracts.Usage {
	dict, ok := raw.(map[string]any)
	if !ok || len(dict) == 0 {
		return nil
	}
	inputTokens := intValue(dict["input_tokens"])
	cacheRead := intValue(dict["cache_read_input_tokens"])
	cacheWrite := intValue(dict["cache_creation_input_tokens"])
	outputTokens := intValue(dict["output_tokens"])
	thinking := 0
	if details, ok := dict["output_tokens_details"].(map[string]any); ok {
		thinking = intValue(details["thinking_tokens"])
	}
	return &contracts.Usage{
		InputTokens:      inputTokens + cacheRead + cacheWrite,
		OutputTokens:     outputTokens,
		CachedTokens:     cacheRead,
		CacheWriteTokens: cacheWrite,
		ReasoningTokens:  thinking,
	}
}

// int64Value converts loose numeric payload values to int64.
func int64Value(value any) int64 {
	switch typed := value.(type) {
	case float64:
		return int64(typed)
	case int:
		return int64(typed)
	case int64:
		return typed
	case string:
		return int64(intValue(typed))
	}
	return 0
}
