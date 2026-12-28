// Package codearts — P6 eighth-slice addition: the SSE block parser
// and the whole-stream driver (legacy providers/codearts_native.py
// lines 1339-1461). Includes the business error dressed as a terminator
// and the upstream_model self-report on every chunk.
package codearts

import (
	"encoding/json"
	"fmt"
	"strings"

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
			// The business error is classified through the legacy chat-edge
			// classifier: only PoolBusy and RateLimited are transient.
			failure := ClassifyError(200, data)
			retryable := failure.Kind == "pool_busy" || failure.Kind == "rate_limited"
			rawMessage := ""
			if value, present := data["error_msg"]; present && pyTruthyC(value) {
				rawMessage = pyStrC(value)
			}
			events = append(events, contracts.CanonicalEvent{
				Type: contracts.EventTypeError,
				Error: &contracts.EventError{
					Code:      code,
					Message:   rawMessage,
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
					Type: contracts.EventTypeUsage, Usage: usage, UpstreamModel: reported,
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
				events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &reasoning, UpstreamModel: reported})
			} else if reasoning, ok := delta["reasoning"].(string); ok && reasoning != "" {
				events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &reasoning, UpstreamModel: reported})
			}
			if text, ok := delta["content"].(string); ok && text != "" {
				events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text, UpstreamModel: reported})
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
			continue
		}

		if usage := ParseUsage(data["usage"]); usage != nil {
			events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
		}
	}
	return events
}

// Driver ports the legacy _events generator: Split the byte stream on a
// blank line, translate each block, HOLD BACK every DONE and deliver
// exactly one at Close carrying the last finish reason (or "stop").
//
// The upstream sends finish_reason on the last content chunk, then a
// usage-only chunk, then data:[DONE]. Releasing the first DONE as it
// arrives would end the renderer before the usage frame travels.
type Driver struct {
	buffer   string
	finish   string
	finished bool
}

func NewDriver() *Driver { return &Driver{} }

// Feed accepts one transport chunk (or the whole body) and returns the
// non-DONE events it completed; DONE frames only update the held finish
// reason.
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
		if strings.TrimSpace(block) == "" {
			continue
		}
		for _, event := range EventsFromSSE(block) {
			if event.Type == contracts.EventTypeDone {
				if event.FinishReason != "" {
					d.finish = event.FinishReason
				}
				continue
			}
			events = append(events, event)
		}
	}
	return events
}

// Close flushes a trailing partial block, then emits the single held DONE.
func (d *Driver) Close() []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	if strings.TrimSpace(d.buffer) != "" {
		for _, event := range EventsFromSSE(d.buffer) {
			if event.Type == contracts.EventTypeDone {
				if event.FinishReason != "" {
					d.finish = event.FinishReason
				}
				continue
			}
			events = append(events, event)
		}
	}
	d.buffer = ""
	finish := d.finish
	if finish == "" {
		finish = "stop"
	}
	d.finished = true
	events = append(events, contracts.CanonicalEvent{
		Type: contracts.EventTypeDone, FinishReason: finish,
	})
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

// SameModel ports _same_model: the upstream may append a dated suffix
// ("-1017", "-20250929") to the requested id. Case and such a purely
// numeric trailing suffix are ignored; any other difference is a
// substitution.
func SameModel(first, requested string) bool {
	return sameModelImpl(first, requested)
}

func sameModelImpl(a, b string) bool {
	return normalizeModel(a) == normalizeModel(b)
}

func normalizeModel(name string) string {
	text := strings.ToLower(strings.TrimSpace(name))
	head, tail, found := strings.Cut(text, "-")
	if !found {
		return text
	}
	lastDash := strings.LastIndex(text, "-")
	head = text[:lastDash]
	tail = text[lastDash+1:]
	if head == "" || tail == "" {
		return text
	}
	for _, r := range tail {
		if r < '0' || r > '9' {
			return text
		}
	}
	return head
}

// CheckedError is the typed failure from the checked generator; Code is
// empty_stream or model_substituted (legacy UpstreamError.code).
type CheckedError struct {
	Code    string
	Message string
}

func (e *CheckedError) Error() string { return e.Message }

// CheckedEvents ports _checked_events. It sits between the SSE
// generator and the caller to catch two silent failures:
//
//   - a turn that ends with no content frames at all (HTTP 200, sometimes
//     only "[DONE]") is almost always an unknown or wrongly-cased model
//     id; the upstream does not answer 404;
//   - a first reported model that does not match the requested one is a
//     silent substitution. The operator is told which id actually served.
//
// The returned slice is the prefix accepted before the failure; an ERROR
// frame counts as content (saw_content turns true), matching legacy.
func CheckedEvents(events []contracts.CanonicalEvent, requested string) ([]contracts.CanonicalEvent, *CheckedError) {
	kept := []contracts.CanonicalEvent{}
	sawContent := false
	firstModel := ""
	for _, event := range events {
		if event.Type == contracts.EventTypeDone {
			if !sawContent {
				return kept, &CheckedError{Code: "empty_stream", Message: fmt.Sprintf(
					"codearts: 模型 '%s' 返回了 HTTP 200 但没有任何内容帧（未知模型 id 或大小写不符时上游就这样，不报 404）", requested)}
			}
			kept = append(kept, event)
			return kept, nil
		}
		sawContent = true
		seen := event.UpstreamModel
		if seen != "" && firstModel == "" {
			firstModel = seen
			if !sameModelImpl(firstModel, requested) {
				return kept, &CheckedError{Code: "model_substituted", Message: fmt.Sprintf(
					"codearts: 请求 '%s' 但上游实际用 '%s' 服务（静默模型替换）。该条目可能未上架或未定价，换一个 model_id 原串重试", requested, firstModel)}
			}
		}
		kept = append(kept, event)
	}
	return kept, nil
}
