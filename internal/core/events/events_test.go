package events

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// -- _human_wait: the legacy printed-refusal words --------------------------
// Pinned by test_keypool.py test_human_wait_contract. Python round() is
// banker's rounding; keep the same boundaries.

func TestHumanWaitSecondsBand(t *testing.T) {
	cases := map[float64]string{
		7:      "7 秒",
		44.4:   "44 秒",
		44.6:   "45 秒",
		89.4:   "89 秒",
		89.6:   "90 秒",
		90.0:   "2 分钟",
		660:    "11 分钟",
		3599.9: "60 分钟",
		// 90 minutes exactly falls out of the minutes band (the "< 90"
		// comparison): 1.5 h, and 0.5-away keeps the decimal form.
		5400:       "1.5 小时",
		3.2 * 3600: "3.2 小时",
		86400:      "24 小时",
		// 86401 s is 24.0003 h: within 0.05 of the whole, whole form wins.
		86401:      "24 小时",
		25 * 86400: "25 天",
		2163555:    "25 天",
		0.4:        "1 秒",
	}
	for input, want := range cases {
		if got := HumanWait(input); got != want {
			t.Errorf("HumanWait(%v) = %q, want %q", input, got, want)
		}
	}
}

func TestHumanWaitWholeHourAndDayShortForms(t *testing.T) {
	cases := map[float64]string{
		// An exact whole hour inside the hours band keeps the integer form.
		3600:        "60 分钟",
		47.5 * 3600: "47.5 小时",
		// 48 h rolls into days: 2 exact.
		48 * 3600: "2 天",
		50 * 3600: "2.1 天",
		// Negative input clamps at zero.
		-5: "1 秒",
	}
	for input, want := range cases {
		if got := HumanWait(input); got != want {
			t.Errorf("HumanWait(%v) = %q, want %q", input, got, want)
		}
	}
}

// -- retry-after: seconds only ----------------------------------------------

func TestRetryAfterSecondsReadsDeltaFormOnly(t *testing.T) {
	cases := []struct {
		headers map[string]string
		want    *float64
	}{
		{map[string]string{"retry-after": "7"}, f64p(7)},
		{map[string]string{"retry-after": "0"}, nil},
		{map[string]string{"retry-after": "-3"}, nil},
		{map[string]string{"retry-after": "garbage"}, nil},
		{map[string]string{}, nil},
		{map[string]string{"retry-after": "Wed, 21 Oct 2026 07:28:00 GMT"}, nil},
		{nil, nil},
	}
	for _, test := range cases {
		got := RetryAfterSeconds(test.headers)
		if test.want == nil {
			if got != nil {
				t.Errorf("RetryAfterSeconds(%v) = %v, want nil", test.headers, *got)
			}
			continue
		}
		if got == nil || *got != *test.want {
			t.Errorf("RetryAfterSeconds(%v) = %v, want %v", test.headers, got, *test.want)
		}
	}
}

func TestUpstreamMessageDigsEveryEnvelope(t *testing.T) {
	cases := map[string]string{
		`{"error":{"message":"bad key"}}`:                     "bad key",
		`{"detail":{"error":{"message":"at capacity. bye"}}}`: "at capacity. bye",
		`plain text body`:             "plain text body",
		``:                            "",
		`{"message":"plain message"}`: "plain message",
		`{"error":{"error":{"message":"nested"}}}`: "nested",
		`{"error":{"detail":"detail wins"}}`:       "detail wins",
	}
	for body, want := range cases {
		if got := UpstreamMessage([]byte(body)); got != want {
			t.Errorf("UpstreamMessage(%q) = %q, want %q", body, got, want)
		}
	}
}

// -- URL joining ------------------------------------------------------------

func TestJoinURLDoesNotDuplicateV1(t *testing.T) {
	if got := JoinURL("http://127.0.0.1:8788/v1", "/v1/models"); got != "http://127.0.0.1:8788/v1/models" {
		t.Errorf("v1 dedupe failed: %s", got)
	}
	if got := OriginURL("http://127.0.0.1:8788/v1") + "/health"; got != "http://127.0.0.1:8788/health" {
		t.Errorf("origin join failed: %s", got)
	}
	if got := JoinURL("http://127.0.0.1:8788", "/v1/models"); got != "http://127.0.0.1:8788/v1/models" {
		t.Errorf("plain join failed: %s", got)
	}
	if got := JoinURL("http://127.0.0.1:8788/v1", "models"); got != "http://127.0.0.1:8788/v1/models" {
		t.Errorf("relative path join failed: %s", got)
	}
	if got := JoinURL("http://127.0.0.1:8788/v1", "/health"); got != "http://127.0.0.1:8788/v1/health" {
		t.Errorf("non-v1 path join failed: %s", got)
	}
}

// -- chunk translation ------------------------------------------------------

func TestEventsFromChunkTextAndUsage(t *testing.T) {
	eventsList, reason := EventsFromChunk(map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{"content": "he"}, "finish_reason": nil}},
		"usage":   nil,
	})
	if len(eventsList) != 1 || eventsList[0].Type != contracts.EventTypeTextDelta || eventsList[0].Delta == nil || *eventsList[0].Delta != "he" {
		t.Fatalf("text chunk mistranslated: %+v", eventsList)
	}
	if reason != "" {
		t.Fatalf("reason = %q, want empty", reason)
	}

	eventsList, reason = EventsFromChunk(map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{}, "finish_reason": "stop"}},
		"usage": map[string]any{
			"prompt_tokens":             float64(10),
			"completion_tokens":         float64(3),
			"prompt_tokens_details":     map[string]any{"cached_tokens": float64(4)},
			"completion_tokens_details": map[string]any{"reasoning_tokens": float64(2)},
		},
	})
	if len(eventsList) != 1 || eventsList[0].Type != contracts.EventTypeUsage {
		t.Fatalf("usage chunk mistranslated: %+v", eventsList)
	}
	usage := eventsList[0].Usage
	if usage.InputTokens != 10 || usage.OutputTokens != 3 || usage.CachedTokens != 4 || usage.ReasoningTokens != 2 {
		t.Fatalf("usage fields wrong: %+v", usage)
	}
	if usage.Source != "upstream" {
		t.Fatalf("usage source = %q, want upstream", usage.Source)
	}
	if reason != "stop" {
		t.Fatalf("reason = %q, want stop", reason)
	}
}

func TestEventsFromChunkReasoningAndTools(t *testing.T) {
	eventsList, reason := EventsFromChunk(map[string]any{
		"choices": []any{map[string]any{
			"delta": map[string]any{
				"reasoning_content": "think",
				"tool_calls": []any{map[string]any{
					"index":    float64(0),
					"id":       "call_9",
					"function": map[string]any{"name": "lookup", "arguments": "{"},
				}},
			},
		}},
	})
	var sawReasoning, sawTool bool
	var call *contracts.ToolCallDelta
	for _, event := range eventsList {
		switch event.Type {
		case contracts.EventTypeReasoningDelta:
			sawReasoning = true
		case contracts.EventTypeToolCallDelta:
			sawTool = true
			call = event.ToolCall
		}
	}
	if !sawReasoning || !sawTool {
		t.Fatalf("missing event kinds: %+v", eventsList)
	}
	if call == nil || call.ID == nil || *call.ID != "call_9" || call.Name == nil || *call.Name != "lookup" || call.ArgumentsDelta != "{" {
		t.Fatalf("tool call delta wrong: %+v", call)
	}
	if reason != "" {
		t.Fatalf("reason = %q, want empty", reason)
	}
}

func TestEventsFromChunkReasoningAlias(t *testing.T) {
	// The "reasoning" alias is read when reasoning_content is absent.
	eventsList, _ := EventsFromChunk(map[string]any{
		"choices": []any{map[string]any{"delta": map[string]any{"reasoning": "r1"}}},
	})
	if len(eventsList) != 1 || eventsList[0].Type != contracts.EventTypeReasoningDelta {
		t.Fatalf("alias chunk mistranslated: %+v", eventsList)
	}
}

// -- reset stamp from body --------------------------------------------------

func TestResetSecondsFromBodyReadsStatedStamp(t *testing.T) {
	now := func() float64 { return 1733616000.0 } // fixed instant
	wait := ResetSecondsFromBody([]byte("It resets at 2026-12-08 16:00 UTC"), now)
	if wait == nil {
		t.Fatalf("stamp not read")
	}
	// 2026-12-08T16:00Z - the fixed instant; a future stamp reads positive.
	if *wait <= 0 {
		t.Fatalf("wait = %v, want positive", *wait)
	}

	if wait := ResetSecondsFromBody([]byte("no stamp here"), now); wait != nil {
		t.Fatalf("no-stamp body: got %v", *wait)
	}
	if wait := ResetSecondsFromBody([]byte("resets at 2020-01-01 00:00 UTC"), now); wait != nil {
		t.Fatalf("past stamp: got %v", *wait)
	}
	if wait := ResetSecondsFromBody([]byte("resets at 2026-02-30 10:00 UTC"), now); wait != nil {
		t.Fatalf("invalid day: got %v", *wait)
	}
	if wait := ResetSecondsFromBody(nil, now); wait != nil {
		t.Fatalf("nil body: got %v", *wait)
	}
}

func TestResetSecondsFromBodyAcceptsBothSpellings(t *testing.T) {
	now := func() float64 { return 0.0 }
	// Both "resets at 2099-01-02T03:04:05Z" and the spaced form; both in the future.
	for _, body := range []string{
		"resets at 2099-01-02T03:04:05Z",
		"budget resets AT 2099-01-02 03:04 GMT, sorry",
	} {
		if wait := ResetSecondsFromBody([]byte(body), now); wait == nil || *wait <= 0 {
			t.Errorf("spelling %q: got %v", body, wait)
		}
	}
}

// -- the pool refusal -------------------------------------------------------

func TestNoCapacityMessageCarriesTheUpstreamsWords(t *testing.T) {
	message := NoCapacityMessage(61.0, "", "Model is at capacity. Please retry.")
	if !contains(message, "所有密钥都在冷却中") || !contains(message, "at capacity") {
		t.Fatalf("message = %q", message)
	}
	message = NoCapacityMessage(25.0, "会话过期", "")
	if !contains(message, "会话过期") {
		t.Fatalf("last-error detail missing: %q", message)
	}
	message = NoCapacityMessage(2163555.0, "", "")
	if !contains(message, "25 天") {
		t.Fatalf("long wait not humanised: %q", message)
	}
}

func f64p(value float64) *float64 { return &value }

func contains(text, part string) bool {
	return len(text) >= len(part) && (text == part || indexOf(text, part) >= 0)
}

func indexOf(text, part string) int {
	for i := 0; i+len(part) <= len(text); i++ {
		if text[i:i+len(part)] == part {
			return i
		}
	}
	return -1
}
