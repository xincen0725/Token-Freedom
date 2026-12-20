package vibe_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// frame wraps a payload in the SSE data: spelling.
func frame(payload string) string {
	return "data: " + payload
}

// Legacy test_text_arrives_as_an_array_item_not_a_string, ported.
func TestTextArrivesAsAnArrayItemNotAString(t *testing.T) {
	block := frame(`{"id":"chatcmpl-1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"index":0,"content":[{"type":"text","text":"Hello"}]},"finish_reason":null,"logprobs":null}]}`)
	events := vibe.EventsFromSSE(block)
	if len(events) != 1 || events[0].Type != contracts.EventTypeTextDelta {
		t.Fatalf("events: %+v", events)
	}
	if events[0].Delta == nil || *events[0].Delta != "Hello" {
		t.Errorf("delta: %v", events[0].Delta)
	}
}

// Legacy test_thinking_rides_inside_content_as_its_own_type, ported:
// thinking is a type:"thinking" item whose thinking is a LIST of text
// parts; the OpenAI spelling does not exist on this endpoint.
func TestThinkingRidesInsideContentAsItsOwnType(t *testing.T) {
	block := frame(`{"choices":[{"index":0,"delta":{"index":0,"content":[{"type":"thinking","thinking":[{"type":"text","text":"The"}],"closed":true}]},"finish_reason":null}]}`)
	events := vibe.EventsFromSSE(block)
	if len(events) != 1 || events[0].Type != contracts.EventTypeReasoningDelta {
		t.Fatalf("events: %+v", events)
	}
	if events[0].Delta == nil || *events[0].Delta != "The" {
		t.Errorf("delta: %v", events[0].Delta)
	}
}

// Legacy test_the_last_frame_carries_usage_with_service_tier, ported.
func TestTheLastFrameCarriesUsageWithServiceTier(t *testing.T) {
	block := frame(`{"choices":[{"index":0,"delta":{},"finish_reason":"stop","logprobs":null}],"usage":{"prompt_tokens":15793,"total_tokens":15797,"completion_tokens":4,"prompt_tokens_details":{"cached_tokens":13824},"completion_tokens_details":{"reasoning_tokens":0},"service_tier":"standard"}}`)
	events := vibe.EventsFromSSE(block)
	var usage *contracts.Usage
	for _, event := range events {
		if event.Type == contracts.EventTypeUsage {
			usage = event.Usage
		}
	}
	if usage == nil {
		t.Fatal("no usage event")
	}
	if usage.InputTokens != 15793 {
		t.Errorf("input: %d", usage.InputTokens)
	}
	if usage.CachedTokens != 13824 {
		t.Errorf("cached: %d", usage.CachedTokens)
	}
	if usage.OutputTokens != 4 {
		t.Errorf("output: %d", usage.OutputTokens)
	}
	if usage.UsageCluster != "standard" {
		t.Errorf("cluster: %s", usage.UsageCluster)
	}
}

// Legacy test_done_is_emitted_once_from_the_sentinel_or_the_finish_reason.
func TestDoneIsEmittedOnceFromTheSentinelOrTheFinishReason(t *testing.T) {
	block := strings.Join([]string{
		frame(`{"choices":[{"index":0,"delta":{"content":"x"},"finish_reason":"stop"}]}`),
		"data: [DONE]",
	}, "\n")
	events := vibe.EventsFromSSE(block)
	done := 0
	for _, event := range events {
		if event.Type == contracts.EventTypeDone {
			done++
		}
	}
	if done != 1 {
		t.Errorf("done count: %d", done)
	}
}

// Legacy test_a_bare_done_block_terminates, ported.
func TestABareDoneBlockTerminates(t *testing.T) {
	events := vibe.EventsFromSSE("data: [DONE]")
	if len(events) != 1 || events[0].Type != contracts.EventTypeDone ||
		events[0].FinishReason != "stop" {
		t.Fatalf("events: %+v", events)
	}
}

// The driver splits on blank lines so a frame whose JSON contains a
// newline is still delivered whole, and a trailing usage frame without
// its terminator is flushed.
func TestDriverKeepsFramesWholeAndFlushesTheTail(t *testing.T) {
	driver := vibe.NewDriver()
	body := "data: {\"choices\":[{\"delta\":{\"content\":[{\"type\":\"text\",\"text\":\"line1\\nline2\"}]}}]}\n\n"
	body += "data: {\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}"
	var events []contracts.CanonicalEvent
	events = append(events, driver.Feed(body)...)
	events = append(events, driver.Close()...)
	text := ""
	hasUsage := false
	for _, event := range events {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			text += *event.Delta
		}
		if event.Type == contracts.EventTypeUsage {
			hasUsage = true
		}
	}
	if text != "line1\nline2" {
		t.Errorf("text: %q", text)
	}
	if !hasUsage {
		t.Error("the trailing usage frame was dropped")
	}
}

// A driver whose stream never terminated closes with exactly one done.
func TestDriverClosesUnterminatedStreams(t *testing.T) {
	driver := vibe.NewDriver()
	events := driver.Feed("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n")
	events = append(events, driver.Close()...)
	tail := events[len(events)-1]
	if tail.Type != contracts.EventTypeDone {
		t.Fatalf("tail: %+v", tail)
	}
}
