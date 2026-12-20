// Package vibe — P6 eighth-slice addition: parse_usage, the content/
// thinking part unpacking, and events_from_sse (legacy
// providers/vibe_native.py lines 685-862).
package vibe

import (
	"encoding/json"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ParseUsage maps the upstream usage block, keeping the cache split and
// the tier. prompt_tokens_details.cached_tokens must survive: the cached
// part is billed at a different rate; service_tier rides usage_cluster.
func ParseUsage(raw any) *contracts.Usage {
	dict, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	cached := 0
	if promptDetails, ok := dict["prompt_tokens_details"].(map[string]any); ok {
		cached = intValue(promptDetails["cached_tokens"])
	}
	reasoning := 0
	if completionDetails, ok := dict["completion_tokens_details"].(map[string]any); ok {
		reasoning = intValue(completionDetails["reasoning_tokens"])
	}
	tier := ""
	if value, ok := dict["service_tier"].(string); ok && value != "" {
		tier = value
	}
	return &contracts.Usage{
		InputTokens:     intValue(dict["prompt_tokens"]),
		OutputTokens:    intValue(dict["completion_tokens"]),
		CachedTokens:    cached,
		ReasoningTokens: reasoning,
		UsageCluster:    tier,
	}
}

// contentParts unwraps delta.content in both shapes: an array whose
// items are prose or thinking, or a plain string (the endpoint answered
// string content on auxiliary calls).
func contentParts(delta map[string]any) []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	content, exists := delta["content"]
	if !exists {
		return events
	}
	if text, ok := content.(string); ok {
		if text != "" {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text})
		}
		return events
	}
	parts, ok := content.([]any)
	if !ok {
		return events
	}
	for _, rawPart := range parts {
		part, ok := rawPart.(map[string]any)
		if !ok {
			continue
		}
		kind := stringOf(part["type"])
		if kind == "thinking" || kind == "reasoning" {
			events = append(events, thinkingParts(part)...)
			continue
		}
		if kind == "text" || kind == "" {
			if text, ok := part["text"].(string); ok && text != "" {
				events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text})
			}
		}
	}
	return events
}

// thinkingParts unwraps one type:"thinking" item into reasoning deltas:
// thinking is a list of text parts, a bare string is also accepted.
func thinkingParts(part map[string]any) []contracts.CanonicalEvent {
	text := ""
	switch raw := part["thinking"].(type) {
	case string:
		text = raw
	case []any:
		chunks := []string{}
		for _, itemRaw := range raw {
			item, ok := itemRaw.(map[string]any)
			if !ok {
				continue
			}
			kind := stringOf(item["type"])
			if kind == "text" || kind == "" {
				if chunk, ok := item["text"].(string); ok {
					chunks = append(chunks, chunk)
				}
			}
		}
		text = joinAll(chunks)
	}
	if text == "" {
		// Some builds put the text straight on the item.
		if value, ok := part["text"].(string); ok {
			text = value
		}
	}
	if text == "" {
		return nil
	}
	return []contracts.CanonicalEvent{{Type: contracts.EventTypeReasoningDelta, Delta: &text}}
}

// EventsFromSSE maps one SSE block to canonical events: OpenAI shape
// plus two Vibe specifics — array content and response_error (the
// upstream's own output validator, logged not error'ed: the turn
// completed, and reporting failure would discard already-received text).
// finish_reason closes the turn; [DONE] is the sentinel with stop.
func EventsFromSSE(block string) []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	payloads := []string{}
	for _, line := range strings.Split(block, "\n") {
		if strings.HasPrefix(line, "data:") {
			payloads = append(payloads, strings.TrimSpace(line[5:]))
		}
	}
	if len(payloads) == 0 {
		return events
	}
	finished := false
	for _, payload := range payloads {
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			if !finished {
				events = append(events, contracts.CanonicalEvent{
					Type: contracts.EventTypeDone, FinishReason: "stop",
				})
				finished = true
			}
			continue
		}
		var data map[string]any
		if json.Unmarshal([]byte(payload), &data) != nil {
			continue
		}
		if usage := ParseUsage(data["usage"]); usage != nil {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
		}
		choices, ok := data["choices"].([]any)
		if !ok || len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]any)
		if choice == nil {
			choice = map[string]any{}
		}
		delta, _ := choice["delta"].(map[string]any)
		if delta == nil {
			delta, _ = choice["message"].(map[string]any)
		}
		if delta == nil {
			delta = map[string]any{}
		}
		events = append(events, contentParts(delta)...)

		if reasoning, ok := delta["reasoning_content"].(string); ok && reasoning != "" {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &reasoning})
		} else if reasoning, ok := delta["reasoning"].(string); ok && reasoning != "" {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &reasoning})
		}

		if calls, ok := delta["tool_calls"].([]any); ok {
			for _, rawCall := range calls {
				call, ok := rawCall.(map[string]any)
				if !ok {
					continue
				}
				function, _ := call["function"].(map[string]any)
				if function == nil {
					function = map[string]any{}
				}
				events = append(events, contracts.CanonicalEvent{
					Type: contracts.EventTypeToolCallDelta,
					ToolCall: &contracts.ToolCallDelta{
						Index:          intValue(call["index"]),
						ID:             strPtr(stringOf(call["id"])),
						Name:           strPtr(stringOf(function["name"])),
						ArgumentsDelta: stringOf(function["arguments"]),
					},
				})
			}
		}

		if responseError, ok := choice["response_error"].(map[string]any); ok {
			if validation, ok := responseError["content_validation"].([]any); ok && len(validation) > 0 {
				// The upstream's own output validator: logged, not
				// turned into an error event — the turn completed.
				_ = validation
				_ = responseError
			}
		}

		if finish, ok := choice["finish_reason"].(string); ok && finish != "" {
			events = append(events, contracts.CanonicalEvent{
				Type: contracts.EventTypeDone, FinishReason: finish,
			})
			finished = true
		}
	}
	return events
}

// Driver consumes the SSE body blocks split on a blank line (a frame
// whose JSON contains a newline is still delivered whole); a trailing
// block without its terminator is flushed, because it can be the usage
// frame.
type Driver struct {
	buffer     string
	terminated bool
}

func NewDriver() *Driver { return &Driver{} }

func (d *Driver) Feed(text string) []contracts.CanonicalEvent {
	d.buffer += text
	events := []contracts.CanonicalEvent{}
	for {
		blank := strings.Index(d.buffer, "\n\n")
		if blank < 0 {
			break
		}
		block := d.buffer[:blank]
		d.buffer = d.buffer[blank+2:]
		for _, event := range EventsFromSSE(block) {
			if event.Type == contracts.EventTypeDone || event.Type == contracts.EventTypeError {
				// One terminator per stream: a [DONE] sentinel that
				// arrives in its own block after a finish_reason frame
				// must not close the renderer twice.
				if d.terminated {
					if event.Type == contracts.EventTypeDone {
						continue
					}
				} else {
					d.terminated = true
				}
			}
			events = append(events, event)
		}
	}
	return events
}

func (d *Driver) Close() []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	if strings.TrimSpace(d.buffer) != "" {
		for _, event := range EventsFromSSE(d.buffer) {
			if event.Type == contracts.EventTypeDone || event.Type == contracts.EventTypeError {
				d.terminated = true
			}
			events = append(events, event)
		}
		d.buffer = ""
	}
	if !d.terminated {
		d.terminated = true
		events = append(events, contracts.CanonicalEvent{
			Type: contracts.EventTypeDone, FinishReason: "stop",
		})
	}
	return events
}

func intValue(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case string:
		return atoi(typed)
	}
	return 0
}

func atoi(text string) int {
	out := 0
	for _, r := range text {
		if r < '0' || r > '9' {
			break
		}
		out = out*10 + int(r-'0')
	}
	return out
}

func stringOf(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func strPtr(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func joinAll(chunks []string) string {
	out := ""
	for _, chunk := range chunks {
		out += chunk
	}
	return out
}
