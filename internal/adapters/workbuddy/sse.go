// Package workbuddy — P8 SSE slice: standard OpenAI SSE -> canonical events
// (legacy providers/workbuddy_native.py _sse_events lines 3508-3612).
//
// The upstream sends "data: {chunk}" lines and terminates with
// "data: [DONE]"; there is no envelope to unpack (that is Orca's quirk, not
// this one).
package workbuddy

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// SseEvents processes one SSE line stream into canonical events.
//
// account may be nil; when it is present, a usage chunk's quota block
// records that model's window on the account (the usage block is the
// upstream speaking: reset_source "upstream"). model is the requested model
// used when the quota block names none.
//
// An error frame is relayed as an ERROR event and returns at once — the
// stream has no usage and no DONE after a refusal. Bad JSON, non-object
// chunks and non-data lines are skipped; [DONE] ends the loop and emits the
// terminal done event.
func SseEvents(lines []string, account *AccountFields, model string, now float64) []contracts.CanonicalEvent {
	events := []contracts.CanonicalEvent{}
	var usage *contracts.Usage
	finishReason := "stop"
	for _, line := range lines {
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(line[5:])
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		chunk, ok := decodeChunk(payload)
		if !ok {
			continue
		}
		if errorNode, ok := chunk["error"].(map[string]any); ok {
			code := strOr(errorNode["code"], "upstream_error")
			message := strOr(errorNode["message"], "upstream error")
			retryable, _ := errorNode["retryable"].(bool)
			events = append(events, contracts.CanonicalEvent{
				Type:  contracts.EventTypeError,
				Error: &contracts.EventError{Code: code, Message: message, Retryable: retryable},
			})
			return events
		}
		if reported, ok := chunk["usage"].(map[string]any); ok {
			if quota, ok := reported["quota"].(map[string]any); ok && account != nil {
				quotaModel := strOr(quota["model"], model)
				percent, percentOK := numericOrZero(quota["percent"])
				resetAt, resetOK := numericOrZero(quota["reset_at"])
				if percentOK && resetOK {
					recordQuotaWindow(account, BareModelName(quotaModel), percent, resetAt)
				}
			}
			details, _ := reported["prompt_tokens_details"].(map[string]any)
			credit, creditOK := reported["credit"].(float64)
			var credits *float64
			if creditOK {
				value := credit
				credits = &value
			}
			usage = &contracts.Usage{
				InputTokens:  intFromAny(reported["prompt_tokens"]),
				OutputTokens: intFromAny(reported["completion_tokens"]),
				CachedTokens: firstIntFromAny(reported["cached_tokens"], reported["prompt_cache_hit_tokens"],
					reported["cache_read_input_tokens"], objFieldAny(details, "cached_tokens")),
				ReasoningTokens: intFromAny(objFieldAny(reported["completion_tokens_details"], "reasoning_tokens")),
				Credits:         credits,
			}
		}
		if choices, ok := chunk["choices"].([]any); ok {
			for _, rawChoice := range choices {
				choice, ok := rawChoice.(map[string]any)
				if !ok {
					continue
				}
				if reason, ok := choice["finish_reason"].(string); ok && reason != "" {
					finishReason = reason
				} else if number, ok := choice["finish_reason"].(float64); ok {
					finishReason = strconv.FormatFloat(number, 'f', -1, 64)
				}
				delta, ok := choice["delta"].(map[string]any)
				if !ok {
					continue
				}
				if reasoning, ok := delta["reasoning_content"].(string); ok && reasoning != "" {
					value := reasoning
					events = append(events, contracts.CanonicalEvent{
						Type: contracts.EventTypeReasoningDelta, Delta: &value,
					})
				}
				if text, ok := delta["content"].(string); ok && text != "" {
					value := text
					events = append(events, contracts.CanonicalEvent{
						Type: contracts.EventTypeTextDelta, Delta: &value,
					})
				}
				if calls, ok := delta["tool_calls"].([]any); ok {
					for _, rawCall := range calls {
						call, ok := rawCall.(map[string]any)
						if !ok {
							continue
						}
						function, _ := call["function"].(map[string]any)
						index := intFromAny(call["index"])
						delta := &contracts.ToolCallDelta{
							Index:          index,
							ID:             stringPtrOrNil(call["id"]),
							Name:           stringPtrOrNil(objFieldAny(function, "name")),
							ArgumentsDelta: strOr(objFieldAny(function, "arguments"), ""),
						}
						events = append(events, contracts.CanonicalEvent{
							Type: contracts.EventTypeToolCallDelta, ToolCall: delta,
						})
					}
				}
			}
		}
	}
	if usage != nil {
		events = append(events, contracts.CanonicalEvent{
			Type: contracts.EventTypeUsage, Usage: usage,
		})
	}
	events = append(events, contracts.CanonicalEvent{
		Type: contracts.EventTypeDone, FinishReason: finishReason,
	})
	return events
}

// recordQuotaWindow stores the model window the usage block reported.
func recordQuotaWindow(account *AccountFields, name string, percent, resetAt float64) {
	if account.ModelQuota == nil {
		account.ModelQuota = map[string]map[string]any{}
	}
	account.ModelQuota[name] = map[string]any{
		"percent": percent, "reset_at": resetAt, "reset_source": "upstream",
	}
}

func decodeChunk(payload string) (map[string]any, bool) {
	var chunk map[string]any
	if json.Unmarshal([]byte(payload), &chunk) != nil {
		return nil, false
	}
	if chunk == nil {
		return nil, false
	}
	return chunk, true
}

// numericOrZero mirrors the legacy float(quota.get(key) or 0) inside a
// try/except: nil and the empty string collapse to zero, a numeric string
// parses, and an unparseable string reports "not a number" so the caller
// skips the assignment exactly as the except clause did.
func numericOrZero(value any) (float64, bool) {
	switch typed := value.(type) {
	case nil:
		return 0, true
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case string:
		if strings.TrimSpace(typed) == "" {
			return 0, true
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return parsed, err == nil
	}
	return 0, false
}

func intFromAny(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		if err == nil {
			return parsed
		}
	}
	return 0
}

func firstIntFromAny(values ...any) int {
	for _, value := range values {
		if value == nil {
			continue
		}
		if number := intFromAny(value); number != 0 {
			return number
		}
	}
	return 0
}

func objFieldAny(container any, key string) any {
	object, ok := container.(map[string]any)
	if !ok {
		return nil
	}
	return object[key]
}

func stringPtrOrNil(value any) *string {
	if text, ok := value.(string); ok && text != "" {
		return &text
	}
	return nil
}
