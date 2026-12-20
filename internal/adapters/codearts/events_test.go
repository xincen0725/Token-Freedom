package codearts_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Legacy test_an_error_dressed_as_a_terminator_is_an_error, ported —
// error_code with no choices must NOT read as a clean empty end.
func TestAnErrorDressedAsATerminatorIsAnError(t *testing.T) {
	block := "data: {\"text\":\"[DONE]\",\"error_code\":\"InferHub.ModelArts.81011.403\",\"error_msg\":\"content filtered\"}"
	events := codearts.EventsFromSSE(block)
	found := false
	for _, event := range events {
		if event.Type == contracts.EventTypeError && event.Error != nil &&
			event.Error.Code == "InferHub.ModelArts.81011.403" {
			found = true
		}
	}
	if !found {
		t.Fatalf("error lost: %+v", events)
	}
	tail := events[len(events)-1]
	if tail.Type != contracts.EventTypeDone || tail.FinishReason != "error" {
		t.Errorf("tail: %+v", tail)
	}
}

// Legacy test_the_usage_chunk_keeps_the_cached_and_reasoning_split,
// ported.
func TestTheUsageChunkKeepsTheCachedAndReasoningSplit(t *testing.T) {
	block := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":20,\"prompt_tokens_details\":{\"cached_tokens\":60},\"completion_tokens_details\":{\"reasoning_tokens\":5}}}"
	events := codearts.EventsFromSSE(block)
	var usage *contracts.Usage
	for _, event := range events {
		if event.Type == contracts.EventTypeUsage {
			usage = event.Usage
		}
	}
	if usage == nil {
		t.Fatal("no usage")
	}
	if usage.InputTokens != 100 || usage.CachedTokens != 60 ||
		usage.OutputTokens != 20 || usage.ReasoningTokens != 5 {
		t.Errorf("usage: %+v", usage)
	}
}

// Legacy test_content_and_reasoning_in_one_frame_both_survive, ported.
func TestContentAndReasoningInOneFrameBothSurvive(t *testing.T) {
	block := "data: {\"choices\":[{\"delta\":{\"content\":\"answer\",\"reasoning_content\":\"think\"},\"finish_reason\":\"stop\"}]}"
	events := codearts.EventsFromSSE(block)
	text, reasoning := "", ""
	for _, event := range events {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			text += *event.Delta
		}
		if event.Type == contracts.EventTypeReasoningDelta && event.Delta != nil {
			reasoning += *event.Delta
		}
	}
	if text != "answer" || reasoning != "think" {
		t.Errorf("text=%q reasoning=%q", text, reasoning)
	}
}

// Legacy test_the_stream_emits_exactly_one_done, ported: finish_reason
// frame + usage frame + [DONE] sentinel = one done.
func TestTheStreamEmitsExactlyOneDone(t *testing.T) {
	block := strings.Join([]string{
		"data: {\"choices\":[{\"delta\":{\"content\":\"x\"},\"finish_reason\":\"stop\"}]}",
		"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}",
		"data: [DONE]",
	}, "\n")
	events := codearts.EventsFromSSE(block)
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

// Legacy test_an_empty_payload_line_is_ignored and
// test_a_trailing_partial_block_is_flushed, both ported.
func TestEmptyPayloadIgnoredAndTrailingBlockFlushed(t *testing.T) {
	driver := codearts.NewDriver()
	body := "data: \n\n"
	body += "data: {\"choices\":[{\"delta\":{\"content\":\"tail\"}}]}"
	var events []contracts.CanonicalEvent
	events = append(events, driver.Feed(body)...)
	events = append(events, driver.Close()...)
	text := ""
	for _, event := range events {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			text += *event.Delta
		}
	}
	if text != "tail" {
		t.Errorf("text: %q", text)
	}
	if events[len(events)-1].Type != contracts.EventTypeDone {
		t.Errorf("tail event: %+v", events[len(events)-1])
	}
}

// Malformed JSON drops the line without raising, on the driver too.
func TestMalformedJSONDoesNotRaise(t *testing.T) {
	driver := codearts.NewDriver()
	var events []contracts.CanonicalEvent
	events = append(events, driver.Feed("data: {not json\n\n")...)
	events = append(events, driver.Close()...)
	if len(events) != 1 || events[0].Type != contracts.EventTypeDone {
		t.Errorf("events: %+v", events)
	}
}
