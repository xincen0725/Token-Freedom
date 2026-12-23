// Package workbuddy — P8 SSE tests. The five cases are the legacy
// test_workbuddy_native.py SSE cases (lines 234-292) ported verbatim; the
// quota, reasoning and credit cases cover the rest of _sse_events.
package workbuddy_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func sseTypes(events []contracts.CanonicalEvent) []contracts.EventType {
	out := []contracts.EventType{}
	for _, event := range events {
		out = append(out, event.Type)
	}
	return out
}

// Plain text chunks and DONE.
func TestSSETextAndDone(t *testing.T) {
	lines := []string{
		`data: {"choices":[{"delta":{"content":"你"}}]}`,
		`data: {"choices":[{"delta":{"content":"好"},"finish_reason":"stop"}]}`,
		"data: [DONE]",
	}
	events := workbuddy.SseEvents(lines, nil, "", 0)
	types := sseTypes(events)
	if len(types) != 3 || types[0] != contracts.EventTypeTextDelta ||
		types[1] != contracts.EventTypeTextDelta || types[2] != contracts.EventTypeDone {
		t.Fatalf("types = %v", types)
	}
	if events[0].Delta == nil || *events[0].Delta != "你" {
		t.Fatalf("first delta = %v", events[0].Delta)
	}
	if events[len(events)-1].FinishReason != "stop" {
		t.Fatalf("finish = %q", events[len(events)-1].FinishReason)
	}
}

// The usage chunk is reported before the done event.
func TestSSEUsageIsReportedBeforeDone(t *testing.T) {
	lines := []string{
		`data: {"choices":[],"usage":{"prompt_tokens":17,"completion_tokens":29}}`,
		"data: [DONE]",
	}
	events := workbuddy.SseEvents(lines, nil, "", 0)
	var usage *contracts.Usage
	for _, event := range events {
		if event.Type == contracts.EventTypeUsage {
			usage = event.Usage
		}
	}
	if usage == nil {
		t.Fatal("no usage event")
	}
	if usage.InputTokens != 17 || usage.OutputTokens != 29 {
		t.Fatalf("usage = %+v", usage)
	}
	if events[len(events)-1].Type != contracts.EventTypeDone {
		t.Fatal("done is not last")
	}
}

// Tool-call deltas carry the id, the name and the argument fragments.
func TestSSEToolCallDeltas(t *testing.T) {
	lines := []string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"city\":\"北京\"}"}}]},"finish_reason":"tool_calls"}]}`,
		"data: [DONE]",
	}
	events := workbuddy.SseEvents(lines, nil, "", 0)
	calls := []contracts.CanonicalEvent{}
	for _, event := range events {
		if event.Type == contracts.EventTypeToolCallDelta {
			calls = append(calls, event)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	first := calls[0].ToolCall
	if first == nil || first.Name == nil || *first.Name != "get_weather" {
		t.Fatalf("first call = %+v", first)
	}
	if first.ID == nil || *first.ID != "call_1" {
		t.Fatalf("first id = %v", first.ID)
	}
	if second := calls[1].ToolCall; second == nil || second.ArgumentsDelta == "" ||
		!containsTextP(second.ArgumentsDelta, "北京") {
		t.Fatalf("second call = %+v", second)
	}
	if events[len(events)-1].FinishReason != "tool_calls" {
		t.Fatalf("finish = %q", events[len(events)-1].FinishReason)
	}
}

// An error frame is relayed as an error event and ends the stream at once.
func TestSSEErrorFrameIsRelayedAsError(t *testing.T) {
	lines := []string{`data: {"error":{"code":"11140","message":"账号存在异常行为"}}`}
	events := workbuddy.SseEvents(lines, nil, "", 0)
	if len(events) != 1 || events[0].Type != contracts.EventTypeError {
		t.Fatalf("events = %+v", events)
	}
	if events[0].Error == nil || events[0].Error.Code != "11140" {
		t.Fatalf("error = %+v", events[0].Error)
	}
	if events[0].Error.Message != "账号存在异常行为" {
		t.Fatalf("message = %q", events[0].Error.Message)
	}
}

// Non-data lines, bad JSON and non-object chunks are skipped.
func TestSSEIgnoresNonDataLinesAndBadJSON(t *testing.T) {
	lines := []string{": keep-alive", "event: message", "data: not-json", "data: [DONE]"}
	events := workbuddy.SseEvents(lines, nil, "", 0)
	types := sseTypes(events)
	if len(types) != 1 || types[0] != contracts.EventTypeDone {
		t.Fatalf("types = %v", types)
	}
}

// A usage chunk's quota block records the model window on the account with
// reset_source upstream.
func TestSSERecordsTheUsageQuotaWindow(t *testing.T) {
	now := 1_800_000_000.0
	account := &workbuddy.AccountFields{UID: "a", ModelQuota: map[string]map[string]any{}}
	lines := []string{
		`data: {"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4,"credit":0,"quota":{"model":"glm-5.3","percent":87,"reset_at":"1796222654"}}}`,
		"data: [DONE]",
	}
	workbuddy.SseEvents(lines, account, "", now)
	entry := account.ModelQuota["glm-5.3"]
	if entry == nil {
		t.Fatalf("no quota row: %v", account.ModelQuota)
	}
	if entry["percent"] != 87.0 || entry["reset_at"] != 1796222654.0 || entry["reset_source"] != "upstream" {
		t.Fatalf("quota = %v", entry)
	}
	// The model name rides on the quota block; the requested model is the fallback.
	account2 := &workbuddy.AccountFields{UID: "b", ModelQuota: map[string]map[string]any{}}
	lines2 := []string{
		`data: {"choices":[],"usage":{"quota":{"percent":50,"reset_at":100}}}`,
		"data: [DONE]",
	}
	workbuddy.SseEvents(lines2, account2, "workbuddy/deepseek-v4.1-flash", now)
	if account2.ModelQuota["deepseek-v4.1-flash"] == nil {
		t.Fatalf("fallback model row missing: %v", account2.ModelQuota)
	}
}

// Reasoning deltas and the credit field ride through; cached_tokens falls
// back through its alternative spellings.
func TestSSEReasoningCreditAndCacheFallbacks(t *testing.T) {
	lines := []string{
		`data: {"choices":[{"delta":{"reasoning_content":"想"}}]}`,
		`data: {"choices":[{"delta":{"content":"答"}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"cached_tokens":4,"prompt_cache_hit_tokens":7,"credit":0.25,"completion_tokens_details":{"reasoning_tokens":3}}}`,
		"data: [DONE]",
	}
	events := workbuddy.SseEvents(lines, nil, "", 0)
	var reasoning, text *string
	var usage *contracts.Usage
	for _, event := range events {
		switch event.Type {
		case contracts.EventTypeReasoningDelta:
			reasoning = event.Delta
		case contracts.EventTypeTextDelta:
			text = event.Delta
		case contracts.EventTypeUsage:
			usage = event.Usage
		}
	}
	if reasoning == nil || *reasoning != "想" {
		t.Fatalf("reasoning = %v", reasoning)
	}
	if text == nil || *text != "答" {
		t.Fatalf("text = %v", text)
	}
	if usage == nil {
		t.Fatal("no usage")
	}
	if usage.CachedTokens != 4 {
		t.Fatalf("cached = %d, want the primary spelling 4", usage.CachedTokens)
	}
	if usage.ReasoningTokens != 3 {
		t.Fatalf("reasoning tokens = %d", usage.ReasoningTokens)
	}
	if usage.Credits == nil || *usage.Credits != 0.25 {
		t.Fatalf("credits = %v", usage.Credits)
	}
}

// A stream with no DONE still terminates with a done event (the loop ends
// on exhaustion), and an empty stream yields just that event.
func TestAnEmptyStreamStillEndsWithDone(t *testing.T) {
	events := workbuddy.SseEvents(nil, nil, "", 0)
	if len(events) != 1 || events[0].Type != contracts.EventTypeDone {
		t.Fatalf("events = %+v", events)
	}
	if events[0].FinishReason != "stop" {
		t.Fatalf("finish = %q", events[0].FinishReason)
	}
}

func containsTextP(haystack, needle string) bool {
	for start := 0; start+len(needle) <= len(haystack); start++ {
		if haystack[start:start+len(needle)] == needle {
			return true
		}
	}
	return false
}
