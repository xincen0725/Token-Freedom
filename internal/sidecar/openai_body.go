// Package sidecar: the canonical -> OpenAI chat-completions body encoder
// (legacy providers/client.py to_openai_body + _repaired_messages).
package sidecar

import (
	"strings"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// MessagePayload serialises one canonical message the OpenAI way: images as
// multimodal content parts (text first, image_url after; local file: URIs are
// never read or uploaded), a replayed assistant reasoning_content when the
// caller supplied one, and plain string/null content for text-only rows so
// upstream prefix caches stay unchanged.
//
// Content is emitted as a plain string (or nil) rather than the IR's *string:
// every downstream consumer of the body — the compressors, the repair pass,
// the summary builder — type-asserts the string shape, and a *string there
// would read as "no text" and silently disable compaction.
func MessagePayload(message contracts.Message) map[string]any {
	parts := []any{}
	for _, image := range message.Images {
		url := strings.TrimSpace(image.URL)
		// ``file:`` names a file on the gateway's own disk. Sidecar endpoints
		// fetch http(s)/data URIs and reading server paths into an external
		// vendor's request would upload files the operator never meant to share.
		if url == "" || strings.HasPrefix(url, "file:") {
			continue
		}
		detail := image.Detail
		if detail == "" {
			detail = "auto"
		}
		parts = append(parts, map[string]any{
			"type":      "image_url",
			"image_url": map[string]any{"url": url, "detail": detail},
		})
	}
	var content any
	if len(parts) > 0 {
		blocks := make([]any, 0, len(parts)+1)
		if message.Content != nil && *message.Content != "" {
			blocks = append(blocks, map[string]any{"type": "text", "text": *message.Content})
		}
		blocks = append(blocks, parts...)
		content = blocks
	} else if len(message.Images) > 0 && message.Content == nil && message.Role != contracts.RoleAssistant {
		// Every image was skipped (local file: URI) and there was no text:
		// keep content non-null for upstream schema validators.
		content = "[image omitted]"
	} else if message.Content != nil {
		content = *message.Content
	}
	payload := map[string]any{
		"role":    string(message.Role),
		"content": content,
	}
	if message.Name != "" {
		payload["name"] = message.Name
	}
	if message.ToolCallID != "" {
		payload["tool_call_id"] = message.ToolCallID
	}
	if len(message.ToolCalls) > 0 {
		// []any (not []map) keeps the row in the JSON-decoded shape the
		// history repair chain and the compaction passes type-assert.
		calls := make([]any, 0, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			calls = append(calls, map[string]any{
				"id":   call.ID,
				"type": "function",
				"function": map[string]any{
					"name":      call.Function.Name,
					"arguments": call.Function.Arguments,
				},
			})
		}
		payload["tool_calls"] = calls
	}
	if message.Role == contracts.RoleAssistant && message.ReasoningContent != "" {
		payload["reasoning_content"] = message.ReasoningContent
	}
	return payload
}

// ToOpenAIBody renders an OpenAI chat completions body (streaming, with
// usage included). spec, when the provider declares one, spells the
// reasoning tier the endpoint's way; without it the canonical name is sent.
func ToOpenAIBody(request contracts.CanonicalRequest, spec *ModelSpec) map[string]any {
	messages := make([]map[string]any, 0, len(request.Messages))
	for _, message := range request.Messages {
		messages = append(messages, MessagePayload(message))
	}
	body := map[string]any{
		"model":          request.Model,
		"messages":       RepairRows(messages, request.Model),
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if len(request.Tools) > 0 {
		tools := make([]map[string]any, 0, len(request.Tools))
		for _, tool := range request.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        tool.Function.Name,
					"description": tool.Function.Description,
					"parameters":  tool.Function.Parameters,
				},
			})
		}
		body["tools"] = tools
	}
	if request.MaxTokens != 0 {
		body["max_tokens"] = request.MaxTokens
	}
	if request.Temperature != nil {
		body["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		body["top_p"] = *request.TopP
	}
	if len(request.Stop) > 0 {
		body["stop"] = request.Stop
	}
	if len(request.ResponseFormat) > 0 {
		body["response_format"] = request.ResponseFormat
	}
	if request.ParallelToolCalls != nil {
		body["parallel_tool_calls"] = *request.ParallelToolCalls
	}
	if request.ToolChoice != nil {
		body["tool_choice"] = request.ToolChoice
	}
	if level := request.Thinking; level != contracts.ThinkingOff && level != "" {
		wire := string(level)
		if spec != nil {
			resolved, declared := spec.WireEffort(string(level))
			if !declared {
				return body
			}
			wire = resolved
		}
		body["reasoning_effort"] = wire
	}
	return body
}

// RepairRows runs the generic history-repair chain the native adapters use
// (legacy providers/client.py _repaired_messages): merge adjacent parallel
// tool calls, reorder early tool results, repack notice-separated result
// blocks, pairing repair, fill empty text parts, then mirror the caller's
// reasoning_content into the endpoint's reasoning spelling when the bare
// model belongs to a family that expects it (GLM/Kimi etc.). Running only the
// pairing pass dropped out-of-order or notice-separated results as orphans.
func RepairRows(rows []map[string]any, model string) []map[string]any {
	list := make([]any, len(rows))
	for index, row := range rows {
		list[index] = row
	}
	list, _ = workbuddy.MergeAdjacentToolCalls(list)
	list, _ = workbuddy.ReorderEarlyToolResults(list)
	list, _ = workbuddy.RepackToolResultBlocks(list)
	list, _ = workbuddy.Repair(list)
	workbuddy.GuardEmptyText(list)
	bare := strings.TrimSpace(model)
	if slash := strings.LastIndex(bare, "/"); slash >= 0 {
		bare = bare[slash+1:]
	}
	workbuddy.MirrorReasoning(list, bare)
	out := make([]map[string]any, 0, len(list))
	for _, row := range list {
		if object, ok := row.(map[string]any); ok {
			out = append(out, object)
		}
	}
	return out
}
