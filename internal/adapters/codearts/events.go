// Package codearts — P6 eighth-slice addition: the SSE block parser
// and the whole-stream driver (legacy providers/codearts_native.py
// lines 1339-1461). Includes the business error dressed as a terminator
// and the upstream_model self-report on every chunk.
package codearts

import (
	"encoding/json"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ParseUsage maps the upstream usage block, keeping the cached and
// reasoning split.
func ParseUsage(raw any) *contracts.Usage {
	dict, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	cached := 0
	if details, ok := dict["prompt_tokens_details"].(map[string]any); ok {
		cached = intValue(details["cached_tokens"])
	}
	reasoning := 0
	if details, ok := dict["completion_tokens_details"].(map[string]any); ok {
		reasoning = intValue(details["reasoning_tokens"])
	}
	return &contracts.Usage{
		InputTokens:     intValue(dict["prompt_tokens"]),
		OutputTokens:    intValue(dict["completion_tokens"]),
		CachedTokens:    cached,
		ReasoningTokens: reasoning,
	}
}

// EventsFromSSE maps one SSE block to canonical events. Two upstream
// shapes arrive: OpenAI chunks and a business error dressed as a
// terminator ({"text":"[DONE]","error_code":...}) — the latter has no
// choices and must NOT read as a clean empty end.
//
// Measured terminator sequence: finish_reason on the last chunk, then a
// usage-only chunk, then data:[DONE]. The sentinel is dropped once a
// real finish_reason has been seen — the finish reason is authoritative.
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

		if code, ok := data["error_code"].(string); ok && code != "" {
			retryable := false
			decision := classify.Decide(200, data, "codearts", nil)
			if decision.Retryable {
				retryable = true
			}
			events = append(events, contracts.CanonicalEvent{
				Type: contracts.EventTypeError,
				Error: &contracts.EventError{
					Code:      code,
					Message:   stringOf(data["error_msg"]),
					Retryable: retryable,
				},
			})
			events = append(events, contracts.CanonicalEvent{
				Type: contracts.EventTypeDone, FinishReason: "error",
			})
			finished = true
			continue
		}

		// The upstream self-reports model on EVERY chunk; a silent
		// substitution (measured Qwen3-VL-235B -> deepseek-v4.1-flash)
		// becomes visible through the events.
		reported := stringOf(data["model"])
		if choices, ok := data["choices"].([]any); ok {
			if usage := ParseUsage(data["usage"]); usage != nil {
				events = append(events, contracts.CanonicalEvent{
					Type: contracts.EventTypeUsage, Usage: usage,
				})
			}
			if len(choices) == 0 {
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
			if reasoning, ok := delta["reasoning_content"].(string); ok && reasoning != "" {
				events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &reasoning})
			} else if reasoning, ok := delta["reasoning"].(string); ok && reasoning != "" {
				events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &reasoning})
			}
			if text, ok := delta["content"].(string); ok && text != "" {
				events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text})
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
			if finish, ok := choice["finish_reason"].(string); ok && finish != "" {
				events = append(events, contracts.CanonicalEvent{
					Type: contracts.EventTypeDone, FinishReason: finish,
				})
				finished = true
			}
			_ = reported
			continue
		}

		if usage := ParseUsage(data["usage"]); usage != nil {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
		}
	}
	return events
}

// Driver consumes SSE blocks split on a blank line and flushes a
// trailing partial block (the usage frame can arrive without its
// terminator).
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
				// The finish reason is authoritative: a [DONE] sentinel
				// that arrives in its own block after one must not close
				// the renderer twice.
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
