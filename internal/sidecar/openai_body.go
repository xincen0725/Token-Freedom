// Package sidecar: the canonical -> OpenAI chat-completions body encoder
// (legacy providers/client.py to_openai_body + _repaired_messages).
package sidecar

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/workshop"
)

// MessagePayload serialises one canonical message the OpenAI way.
//
// Content is emitted as a plain string (or nil) rather than the IR's *string:
// every downstream consumer of the body — the compressors, the repair pass,
// the summary builder — type-asserts the string shape, and a *string there
// would read as "no text" and silently disable compaction.
func MessagePayload(message contracts.Message) map[string]any {
	var content any
	if message.Content != nil {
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
		calls := make([]map[string]any, 0, len(message.ToolCalls))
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
		"messages":       RepairRows(messages),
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

// RepairRows runs the one shared pairing repair (workshop) over raw rows.
func RepairRows(rows []map[string]any) []map[string]any {
	repaired, _ := workshop.Repair(rows)
	return repaired
}
