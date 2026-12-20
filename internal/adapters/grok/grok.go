// Package grok ports the Grok Build native adapter's wire-shape pure
// functions (legacy providers/grok_native.py): canonical request ->
// /responses body and one Responses SSE block -> canonical events. The
// login/account surfaces stay out; these functions are the replayable
// core the golden sample will pin once one is recorded.
package grok

import (
	"encoding/json"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// effortByThinking maps the gateway tier scale to the four tiers the
// upstream advertises (high is its default).
var effortByThinking = map[string]string{
	"off":     "",
	"minimal": "low",
	"low":     "low",
	"medium":  "medium",
	"high":    "high",
	"max":     "xhigh",
}

// ReasoningEffort maps one thinking level to the /responses effort
// spelling; unknown tiers send nothing.
func ReasoningEffort(thinking contracts.ThinkingLevel) string {
	return effortByThinking[strings.ToLower(strings.TrimSpace(string(thinking)))]
}

// ResponsesTools maps OpenAI tools to the Responses flat shape
// {"type":"function","name":...,"parameters":...}.
func ResponsesTools(tools []contracts.ToolDefinition) []map[string]any {
	rows := []map[string]any{}
	for _, tool := range tools {
		function := tool.Function
		name := strings.TrimSpace(function.Name)
		if name == "" {
			continue
		}
		parameters := function.Parameters
		if len(parameters) == 0 {
			parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		rows = append(rows, map[string]any{
			"type": "function", "name": name,
			"description": function.Description, "parameters": parameters,
		})
	}
	return rows
}

// ResponsesToolChoice maps an OpenAI tool_choice to the Responses
// spelling: a string passes through, a named function becomes
// {"type":"function","name":...}.
func ResponsesToolChoice(choice any) any {
	switch typed := choice.(type) {
	case nil:
		return nil
	case string:
		return typed
	case map[string]any:
		if function, ok := typed["function"].(map[string]any); ok {
			if name, ok := function["name"].(string); ok {
				return map[string]any{"type": "function", "name": name}
			}
		}
		if name, ok := typed["name"].(string); ok {
			return map[string]any{"type": "function", "name": name}
		}
	}
	return nil
}

// ResponsesInput maps canonical messages to the /responses input array.
// Tool results are their own output type, images become input_image
// parts (URL is a *string* here), and skipped images get an explicit
// note so the model never reads a dropped image as "nothing sent".
func ResponsesInput(messages []contracts.Message) []map[string]any {
	rows := []map[string]any{}
	for _, message := range messages {
		content := ""
		if message.Content != nil {
			content = *message.Content
		}
		switch message.Role {
		case contracts.RoleSystem:
			rows = append(rows, map[string]any{"role": "system", "content": content})
			continue
		case contracts.RoleTool:
			rows = append(rows, map[string]any{
				"type":    "function_call_output",
				"call_id": message.ToolCallID, "output": content,
			})
			continue
		case contracts.RoleAssistant:
			if content != "" {
				rows = append(rows, map[string]any{"role": "assistant", "content": content})
			}
			for _, call := range message.ToolCalls {
				rows = append(rows, map[string]any{
					"type": "function_call", "call_id": call.ID,
					"name":      call.Function.Name,
					"arguments": orEmpty(call.Function.Arguments),
				})
			}
			continue
		}
		// user: images ride alongside the text when any forward.
		forwarded := ImageParts(message.Images)
		if len(forwarded) > 0 {
			parts := []map[string]any{}
			if content != "" {
				parts = append(parts, map[string]any{"type": "input_text", "text": content})
			}
			parts = append(parts, forwarded...)
			rows = append(rows, map[string]any{"role": "user", "content": parts})
			continue
		}
		if len(message.Images) > 0 {
			note := strings.TrimSpace(content + "\n\n[此处原有 " + itoa(len(message.Images)) + " 张图片，当前通道未转发]")
			rows = append(rows, map[string]any{"role": "user", "content": note})
			continue
		}
		rows = append(rows, map[string]any{"role": "user", "content": content})
	}
	return rows
}

// ImageParts maps ImageRefs to input_image parts: only data: and
// http(s) URLs forward; a file: URI names a path on this gateway's
// filesystem and is reported as skipped rather than read.
func ImageParts(images []contracts.ImageRef) []map[string]any {
	parts := []map[string]any{}
	for _, image := range images {
		url := strings.TrimSpace(image.URL)
		if url == "" {
			continue
		}
		if strings.HasPrefix(url, "data:") || strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
			part := map[string]any{"type": "input_image", "image_url": url}
			detail := strings.TrimSpace(image.Detail)
			if detail != "" && detail != "auto" {
				part["detail"] = detail
			}
			parts = append(parts, part)
		}
	}
	return parts
}

// BuildBody maps a canonical request onto a /responses body. The CLI
// forces include_usage — without it the turn produces no usage at all.
func BuildBody(request contracts.CanonicalRequest, messages []contracts.Message) map[string]any {
	if messages == nil {
		messages = request.Messages
	}
	body := map[string]any{
		"model": request.Model, "input": ResponsesInput(messages),
		"stream": true, "store": false, "include_usage": true,
	}
	tools := ResponsesTools(request.Tools)
	if len(tools) > 0 {
		body["tools"] = tools
		if choice := ResponsesToolChoice(request.ToolChoice); choice != nil {
			body["tool_choice"] = choice
		}
		if request.ParallelToolCalls != nil {
			body["parallel_tool_calls"] = *request.ParallelToolCalls
		}
	}
	if request.MaxTokens != 0 {
		// Responses spells the output budget max_output_tokens; sending
		// max_tokens is silently ignored.
		body["max_output_tokens"] = request.MaxTokens
	}
	if request.Temperature != nil {
		body["temperature"] = *request.Temperature
	}
	if request.TopP != nil {
		body["top_p"] = *request.TopP
	}
	if effort := ReasoningEffort(request.Thinking); effort != "" {
		body["reasoning"] = map[string]any{"effort": effort}
	}
	if request.ResponseFormat != nil {
		body["text"] = map[string]any{"format": request.ResponseFormat}
	}
	return body
}

// UsageFrom maps a Responses usage block to the canonical Usage.
// total_tokens is deliberately not read: the CLI overwrites it with the
// live context length, so it is not the upstream figure and cannot be
// used for billing — the ledger is built from input + output instead.
func UsageFrom(raw any) *contracts.Usage {
	dict, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	input, hasInput := toNumber(dict["input_tokens"])
	output, hasOutput := toNumber(dict["output_tokens"])
	if !hasInput && !hasOutput {
		return nil
	}
	cached := 0
	if details, ok := dict["input_tokens_details"].(map[string]any); ok {
		cached = int(numberOrZero(details["cached_tokens"]))
	}
	reasoning := 0
	if details, ok := dict["output_tokens_details"].(map[string]any); ok {
		reasoning = int(numberOrZero(details["reasoning_tokens"]))
	}
	return &contracts.Usage{
		InputTokens:     int(input),
		OutputTokens:    int(output),
		CachedTokens:    cached,
		ReasoningTokens: reasoning,
	}
}

// HasToolCall reports whether the finished response produced a function
// call — finish_reason must say tool_calls when it did, or the caller
// concludes the turn ended normally and never runs the tool.
func HasToolCall(response map[string]any) bool {
	output, ok := response["output"].([]any)
	if !ok {
		return false
	}
	for _, item := range output {
		if dict, ok := item.(map[string]any); ok && dict["type"] == "function_call" {
			return true
		}
	}
	return false
}

// ToolIndex reads the upstream's own output item index. Deliberately not
// the index the gateway publishes: Responses numbers every output item
// and a reasoning item occupies slot 0, so the first function call can
// arrive as output_index 1; OpenAI clients aggregate by dense 0-based
// index. The published dense index lives in the stream driver.
func ToolIndex(data map[string]any) int {
	for _, key := range []string{"output_index", "index"} {
		if value, ok := toNumber(data[key]); ok && value >= 0 {
			return int(value)
		}
	}
	return 0
}

// EventsFromSSE maps one Responses SSE block to canonical events. Only
// frames that carry payload are read; everything else is acknowledged
// and dropped.
func EventsFromSSE(chunk string) []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	name := ""
	payload := ""
	for _, line := range strings.Split(chunk, "\n") {
		if strings.HasPrefix(line, "event:") {
			name = strings.TrimSpace(line[6:])
		} else if strings.HasPrefix(line, "data:") {
			payload += strings.TrimSpace(line[5:])
		}
	}
	if payload == "" || payload == "[DONE]" {
		return events
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		return events
	}

	kind := name
	if kind == "" {
		if value, ok := data["type"].(string); ok {
			kind = value
		}
	}

	if strings.HasSuffix(kind, "output_text.delta") || kind == "response.output_text.delta" {
		if text, ok := data["delta"].(string); ok && text != "" {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text})
		}
		return events
	}
	if strings.HasSuffix(kind, "reasoning_text.delta") || strings.HasSuffix(kind, "reasoning.delta") {
		if text, ok := data["delta"].(string); ok && text != "" {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &text})
		}
		return events
	}
	if kind == "response.output_item.added" {
		item, _ := data["item"].(map[string]any)
		if item != nil && item["type"] == "function_call" {
			callID := firstString(item["call_id"], item["id"])
			callName := firstString(item["name"])
			index := ToolIndex(data)
			var idPtr, namePtr *string
			if callID != "" {
				idPtr = &callID
			}
			if callName != "" {
				namePtr = &callName
			}
			events = append(events, contracts.CanonicalEvent{
				Type: contracts.EventTypeToolCallDelta,
				ToolCall: &contracts.ToolCallDelta{
					Index: index, ID: idPtr, Name: namePtr, ArgumentsDelta: "",
				},
			})
		}
		return events
	}
	if strings.HasSuffix(kind, "function_call_arguments.delta") {
		if delta, ok := data["delta"].(string); ok && delta != "" {
			itemID := firstString(data["item_id"])
			events = append(events, contracts.CanonicalEvent{
				Type: contracts.EventTypeToolCallDelta,
				ToolCall: &contracts.ToolCallDelta{
					Index: ToolIndex(data), ArgumentsDelta: delta,
				},
			})
			_ = itemID
		}
		return events
	}
	if kind == "response.completed" || kind == "response.incomplete" || kind == "response.done" {
		response, _ := data["response"].(map[string]any)
		if response == nil {
			response = map[string]any{}
		}
		if usage := UsageFrom(response["usage"]); usage != nil {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
		}
		finish := "stop"
		if HasToolCall(response) {
			finish = "tool_calls"
		}
		events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: finish})
		return events
	}
	if kind == "response.failed" || kind == "error" {
		detail := any(data["error"])
		if detail == nil {
			detail = data["message"]
		}
		if detail == nil {
			detail = "grok turn failed"
		}
		message := ""
		switch typed := detail.(type) {
		case string:
			message = typed
		case map[string]any:
			if inner, ok := typed["message"].(string); ok {
				message = inner
			} else {
				raw, _ := json.Marshal(typed)
				message = string(raw)
			}
		default:
			message = "grok turn failed"
		}
		if len([]rune(message)) > 500 {
			message = string([]rune(message)[:500])
		}
		events = append(events, contracts.CanonicalEvent{
			Type: contracts.EventTypeError,
			Error: &contracts.EventError{
				Code: "upstream_error", Message: message, Retryable: false,
			},
		})
		return events
	}
	return events
}

func orEmpty(value string) string {
	if value == "" {
		return "{}"
	}
	return value
}

func firstString(values ...any) string {
	for _, value := range values {
		if text, ok := value.(string); ok && text != "" {
			return text
		}
	}
	return ""
}

func toNumber(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	}
	return 0, false
}

func numberOrZero(value any) float64 {
	number, _ := toNumber(value)
	return number
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
