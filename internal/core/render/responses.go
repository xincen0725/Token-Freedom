package render

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Collect is the Go-facing collect: it drains a slice of canonical events
// (adapters materialize provider frames into this slice, then pass it to the
// renderers). The repair rules match legacy collect.
func Collect(events []contracts.CanonicalEvent) (CollectedResult, error) {
	return collect(events)
}

// ChatCompletionResponse renders a non-streaming OpenAI chat completion from
// a CollectedResult (legacy chat_completion_response).
func ChatCompletionResponse(model string, result CollectedResult) map[string]any {
	message := map[string]any{
		"role":    "assistant",
		"content": result.Text,
	}
	if result.Reasoning != "" {
		message["reasoning_content"] = result.Reasoning
	}
	if len(result.ToolCalls) > 0 {
		calls := make([]any, 0, len(result.ToolCalls))
		for _, call := range result.ToolCalls {
			id := call.ID
			if id == "" {
				id = syntheticCallID(call.Index)
			}
			args := call.Arguments
			if args == "" {
				args = "{}"
			}
			calls = append(calls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      call.Name,
					"arguments": args,
				},
			})
		}
		message["tool_calls"] = calls
	}
	finishReason := "tool_calls"
	if len(result.ToolCalls) == 0 {
		finishReason = result.FinishReason
	}
	return map[string]any{
		"id":      "chatcmpl-" + uuidHex(),
		"object":  "chat.completion",
		"created": unixNow(),
		"model":   model,
		"choices": []any{
			map[string]any{
				"index":         0,
				"message":       message,
				"finish_reason": finishReason,
			},
		},
		"usage": chatUsage(result.Usage),
	}
}

// MessagesResponse renders a non-streaming Anthropic message (legacy
// messages_response). Tool input is parsed back into an object here.
func MessagesResponse(model string, result CollectedResult) map[string]any {
	content := []any{}
	if result.Reasoning != "" {
		content = append(content, map[string]any{"type": "thinking", "thinking": result.Reasoning})
	}
	if result.Text != "" {
		content = append(content, map[string]any{"type": "text", "text": result.Text})
	}
	for _, call := range result.ToolCalls {
		id := call.ID
		if id == "" {
			id = "toolu_" + uuidHex()
		}
		content = append(content, map[string]any{
			"type":  "tool_use",
			"id":    id,
			"name":  call.Name,
			"input": argumentsObject(call.Arguments),
		})
	}
	stopReason := "end_turn"
	if len(result.ToolCalls) > 0 {
		stopReason = "tool_use"
	} else if result.FinishReason != "" {
		stopReason = result.FinishReason
	}
	return map[string]any{
		"id":          "msg_" + uuidHex(),
		"type":        "message",
		"role":        "assistant",
		"model":       model,
		"content":     content,
		"stop_reason": stopReason,
		"usage":       messagesUsage(result.Usage),
	}
}

// ResponsesResponse renders a non-streaming OpenAI responses object (legacy
// responses_response).
func ResponsesResponse(model string, result CollectedResult) map[string]any {
	output := []any{}
	if result.Text != "" {
		output = append(output, map[string]any{
			"id":      "msg_" + uuidHex(),
			"type":    "message",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": result.Text}},
		})
	}
	for _, call := range result.ToolCalls {
		id := call.ID
		if id == "" {
			id = syntheticCallID(call.Index)
		}
		args := call.Arguments
		if args == "" {
			args = "{}"
		}
		output = append(output, map[string]any{
			"id":        "fc_" + uuidHex(),
			"type":      "function_call",
			"call_id":   id,
			"name":      call.Name,
			"arguments": args,
		})
	}
	return map[string]any{
		"id":         "resp_" + uuidHex(),
		"object":     "response",
		"created_at": unixNow(),
		"status":     "completed",
		"model":      model,
		"output":     output,
		"usage":      responsesUsage(result.Usage),
	}
}
