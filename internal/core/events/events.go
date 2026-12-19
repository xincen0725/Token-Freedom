// Package events translates one OpenAI chat.completion.chunk into the
// canonical event stream (legacy providers/client.py events_from_chunk and
// friends; P2 module #7, part 1).
package events

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ShortRetryAfter is the ceiling at which a 429's own wait is a momentary
// capacity blip rather than an exhausted budget: waiting it out on the same
// key beats spending a second key on the same shared concurrency limit.
const ShortRetryAfter = 15.0

// MaxShortWaits is how many short waits one request may absorb before it
// starts rotating keys.
const MaxShortWaits = 2

// RetryAfterSeconds reads the upstream's own "come back in N seconds".
// Only the delta-seconds form is read: the HTTP-date form would mean
// trusting a remote clock, and a skewed date yields a wait of zero or hours.
func RetryAfterSeconds(headers map[string]string) *float64 {
	if headers == nil {
		return nil
	}
	raw := strings.TrimSpace(headers["retry-after"])
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value <= 0 {
		return nil
	}
	return &value
}

// UpstreamMessage digs the upstream's own words out of its error envelope:
// {"error":{"message":...}}, {"detail":{"error":{...}}}, plain text.
func UpstreamMessage(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return ""
	}
	payload, ok := decodeObject([]byte(text))
	if !ok {
		return capLast(text, 300)
	}
	for _, node := range []map[string]any{payload, objField(payload, "error"), objField(payload, "detail")} {
		if node == nil {
			continue
		}
		for _, field := range []string{"message", "msg", "detail"} {
			if value, found := node[field].(string); found && value != "" {
				return capLast(strings.TrimSpace(value), 300)
			}
		}
		if nested := objField(node, "error"); nested != nil {
			if value, found := nested["message"].(string); found && value != "" {
				return capLast(strings.TrimSpace(value), 300)
			}
		}
	}
	return capLast(text, 300)
}

// HumanWait turns a raw second count into something an operator can read:
// "45 秒", "12 分钟", "3.2 小时", "2 天".
func HumanWait(seconds float64) string {
	value := math.Max(0.0, seconds)
	if value < 90 {
		rounded := math.RoundToEven(value)
		if rounded < 1 {
			rounded = 1
		}
		return fmt.Sprintf("%d 秒", int(rounded))
	}
	minutes := value / 60
	if minutes < 90 {
		return fmt.Sprintf("%d 分钟", int(math.RoundToEven(minutes)))
	}
	hours := minutes / 60
	if hours < 48 {
		whole := math.RoundToEven(hours)
		if math.Abs(hours-whole) < 0.05 {
			return fmt.Sprintf("%d 小时", int(whole))
		}
		return fmt.Sprintf("%.1f 小时", hours)
	}
	days := hours / 24
	whole := math.RoundToEven(days)
	if math.Abs(days-whole) < 0.05 {
		return fmt.Sprintf("%d 天", int(whole))
	}
	return fmt.Sprintf("%.1f 天", days)
}

// NoCapacityMessage is the refusal text when no key can serve: the pool's
// arithmetic plus the upstream's own reason, whatever request recorded it.
func NoCapacityMessage(wait float64, lastErrorDetail, poolReason string) string {
	head := fmt.Sprintf("所有密钥都在冷却中，最快 %s后可用", HumanWait(wait))
	detail := strings.TrimSpace(lastErrorDetail)
	if detail == "" {
		detail = strings.TrimSpace(poolReason)
	}
	if detail == "" {
		return head
	}
	return fmt.Sprintf("%s；上游原话：%s", head, capLast(detail, 300))
}

// JoinURL joins a provider base URL and a path without duplicating /v1.
func JoinURL(baseURL, path string) string {
	base := strings.TrimRight(baseURL, "/")
	target := path
	if !strings.HasPrefix(target, "/") {
		target = "/" + target
	}
	if strings.HasSuffix(base, "/v1") && strings.HasPrefix(target, "/v1/") {
		target = target[3:]
	}
	return base + target
}

// OriginURL returns scheme + host + port of a provider base URL, the place
// /health lives.
func OriginURL(baseURL string) string {
	scheme := "http"
	rest := baseURL
	if index := strings.Index(baseURL, "://"); index >= 0 {
		scheme = baseURL[:index]
		rest = baseURL[index+3:]
	}
	host := rest
	if index := strings.IndexAny(host, "/"); index >= 0 {
		host = host[:index]
	}
	return scheme + "://" + host
}

// UsageFromChunk translates one chunk's usage block.
func UsageFromChunk(usage map[string]any) *contracts.Usage {
	if usage == nil {
		return nil
	}
	details, _ := usage["prompt_tokens_details"].(map[string]any)
	completion, _ := usage["completion_tokens_details"].(map[string]any)
	return &contracts.Usage{
		InputTokens:     intOf(usage["prompt_tokens"]),
		OutputTokens:    intOf(usage["completion_tokens"]),
		CachedTokens:    intOf(details["cached_tokens"]),
		ReasoningTokens: intOf(completion["reasoning_tokens"]),
		Source:          "upstream",
	}
}

// EventsFromChunk translates one chat.completion.chunk into canonical
// events and the reported finish reason.
func EventsFromChunk(payload map[string]any) ([]contracts.CanonicalEvent, string) {
	var list []contracts.CanonicalEvent
	finishReason := ""
	if usage := UsageFromChunk(asObject(payload["usage"])); usage != nil {
		list = append(list, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
	}
	choices, _ := payload["choices"].([]any)
	if len(choices) == 0 {
		return list, finishReason
	}
	choice, _ := choices[0].(map[string]any)
	if choice == nil {
		return list, finishReason
	}
	delta, _ := choice["delta"].(map[string]any)
	if delta == nil {
		delta = map[string]any{}
	}
	reasoning := firstString(delta["reasoning_content"], delta["reasoning"])
	if reasoning != "" {
		list = append(list, textEvent(contracts.EventTypeReasoningDelta, reasoning))
	}
	if content, ok := delta["content"].(string); ok && content != "" {
		list = append(list, textEvent(contracts.EventTypeTextDelta, content))
	}
	for _, raw := range sliceOf(delta["tool_calls"]) {
		call, _ := raw.(map[string]any)
		if call == nil {
			continue
		}
		function, _ := call["function"].(map[string]any)
		if function == nil {
			function = map[string]any{}
		}
		id, _ := call["id"].(string)
		name, _ := function["name"].(string)
		arguments, _ := function["arguments"].(string)
		list = append(list, contracts.CanonicalEvent{
			Type: contracts.EventTypeToolCallDelta,
			ToolCall: &contracts.ToolCallDelta{
				Index:          intOf(call["index"]),
				ID:             strPtrIf(id),
				Name:           strPtrIf(name),
				ArgumentsDelta: arguments,
			},
		})
	}
	if reason, ok := choice["finish_reason"].(string); ok {
		finishReason = reason
	}
	return list, finishReason
}

// ParseOpenAIResponse renders one non-streaming chat completion into the
// canonical event sequence (text, usage, done).
func ParseOpenAIResponse(payload map[string]any) []contracts.CanonicalEvent {
	if message := asObject(payload["message"]); message != nil {
		if text, ok := message["content"].(string); ok && text != "" {
			return []contracts.CanonicalEvent{
				textEvent(contracts.EventTypeTextDelta, text),
				canonicalDone("stop"),
			}
		}
	}
	if choices, ok := payload["choices"].([]any); ok && len(choices) > 0 {
		choice, _ := choices[0].(map[string]any)
		if choice != nil {
			message := asObject(choice["message"])
			text := ""
			if message != nil {
				if value, ok := message["content"].(string); ok {
					text = value
				}
			}
			if text == "" {
				if value, ok := choice["text"].(string); ok {
					text = value
				}
			}
			var list []contracts.CanonicalEvent
			if usage := UsageFromChunk(asObject(payload["usage"])); usage != nil {
				list = append(list, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
			}
			if text != "" {
				list = append(list, textEvent(contracts.EventTypeTextDelta, text))
			}
			reason, _ := choice["finish_reason"].(string)
			return append(list, canonicalDone(reason))
		}
	}
	return []contracts.CanonicalEvent{canonicalDone("stop")}
}

// -- helpers ---------------------------------------------------------------

var resetStampPattern = regexp.MustCompile(`(?i)resets?\s+at\s+(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2}))?\s*(?:UTC|GMT|Z)`)

// ResetSecondsFromBody returns seconds until the reset stamp an error body
// states in words, when it states a parseable one in the future.
func ResetSecondsFromBody(body []byte, now func() float64) *float64 {
	if body == nil {
		return nil
	}
	match := resetStampPattern.FindStringSubmatch(string(body))
	if match == nil {
		return nil
	}
	year := atoi(match[1])
	month := atoi(match[2])
	day := atoi(match[3])
	hour := atoi(match[4])
	minute := atoi(match[5])
	second := 0
	if match[6] != "" {
		second = atoi(match[6])
	}
	if year < 1970 || year > 2200 || month < 1 || month > 12 || day < 1 || day > 31 {
		return nil
	}
	if hour < 0 || hour > 23 || minute < 0 || minute > 59 || second < 0 || second > 59 {
		return nil
	}
	stamp := utcUnix(year, month, day, hour, minute, second)
	if stamp == 0 {
		return nil
	}
	wait := float64(stamp) - now()
	if wait > 0 {
		return &wait
	}
	return nil
}

func utcUnix(year, month, day, hour, minute, second int) int64 {
	t := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	// A real day-of-month only (e.g. 02-30 rolls over, which the legacy
	// datetime constructor refused outright).
	if t.Day() != day {
		return 0
	}
	return t.Unix()
}

func atoi(text string) int {
	value, _ := strconv.Atoi(text)
	return value
}

func intOf(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case string:
		number, err := strconv.Atoi(typed)
		if err != nil {
			return 0
		}
		return number
	}
	return 0
}

func strPtrIf(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func textEvent(kind contracts.EventType, delta string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: kind, Delta: &delta}
}

func canonicalDone(reason string) contracts.CanonicalEvent {
	if reason == "" {
		reason = "stop"
	}
	return contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: reason}
}

func firstString(values ...any) string {
	for _, value := range values {
		if text, ok := value.(string); ok && text != "" {
			return text
		}
	}
	return ""
}

func asObject(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func objField(object map[string]any, field string) map[string]any {
	if object == nil {
		return nil
	}
	value, _ := object[field].(map[string]any)
	return value
}

func sliceOf(value any) []any {
	list, _ := value.([]any)
	return list
}

func decodeObject(raw []byte) (map[string]any, bool) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, false
	}
	return payload, true
}

func capLast(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max])
}
