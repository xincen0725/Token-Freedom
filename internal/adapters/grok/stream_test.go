package grok_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// The full responses stream: an output_item.added announcement at
// output_index 1, its argument delta, text, then completed with usage.
const fixedGrokStream = `event: response.output_item.added
data: {"type":"response.output_item.added","output_index":1,"item":{"type":"function_call","call_id":"call-1","name":"read_file"}}

event: response.function_call_arguments.delta
data: {"type":"response.function_call_arguments.delta","item_id":"call-1","output_index":1,"delta":"{\"path\":"}

event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"done!"}

event: response.completed
data: {"type":"response.completed","response":{"usage":{"input_tokens":10,"output_tokens":5}}}
`

// The renumbering rule: upstream output_index 1 becomes dense index 0.
func TestDriverRenumbersToolCallsDensely(t *testing.T) {
	driver := grok.NewDriver()
	var events []contracts.CanonicalEvent
	events = append(events, driver.Feed(fixedGrokStream)...)
	events = append(events, driver.Close()...)
	saw := []contracts.ToolCallDelta{}
	for _, event := range events {
		if event.Type == contracts.EventTypeToolCallDelta {
			saw = append(saw, *event.ToolCall)
		}
	}
	if len(saw) != 2 {
		t.Fatalf("tool deltas: %d", len(saw))
	}
	if saw[0].Index != 0 || saw[1].Index != 0 {
		t.Errorf("indices: %d and %d, want 0/0", saw[0].Index, saw[1].Index)
	}
}

// A stream that never sends completed/failed still closes with exactly
// one done.
func TestDriverClosesAnUnterminatedStream(t *testing.T) {
	driver := grok.NewDriver()
	events := driver.Feed("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n")
	events = append(events, driver.Close()...)
	if got := events[len(events)-1].Type; got != contracts.EventTypeDone {
		t.Fatalf("tail: %v", got)
	}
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

// A trailing block that is COMPLETE JSON without a final blank line is
// flushed rather than dropped — the usage frame is exactly this shape.
// (A truncated frame stays unparseable on both sides and yields nothing,
// which is the legacy behaviour too.)
func TestDriverFlushesATrailingPartialBlock(t *testing.T) {
	driver := grok.NewDriver()
	var events []contracts.CanonicalEvent
	events = append(events, driver.Feed("event: response.output_text.delta\ndata: {\"delta\":\"x\"}\n\n")...)
	// No blank line after the completed frame.
	events = append(events, driver.Feed("event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":2}}}")...)
	events = append(events, driver.Close()...)
	hasUsage := false
	hasDone := false
	for _, event := range events {
		if event.Type == contracts.EventTypeUsage {
			hasUsage = true
		}
		if event.Type == contracts.EventTypeDone {
			hasDone = true
		}
	}
	if !hasUsage || !hasDone {
		t.Errorf("usage=%v done=%v", hasUsage, hasDone)
	}
}

// Renewed tool indices must not leak between turns.
func TestDriverSeatsDoNotLeakBetweenTurns(t *testing.T) {
	first := grok.NewDriver()
	firstSeats := first.Seats
	second := grok.NewDriver()
	if firstSeats == second.Seats {
		t.Error("seats must be per driver")
	}
}

// The [DONE] marker and malformed frames produce no events.
func TestDriverIgnoresDoneMarkersAndBadJSON(t *testing.T) {
	driver := grok.NewDriver()
	var events []contracts.CanonicalEvent
	events = append(events, driver.Feed("data: [DONE]\n\n")...)
	events = append(events, driver.Feed("data: {not json\n\n")...)
	if len(events) != 0 {
		t.Errorf("unexpected events: %v", events)
	}
}

var _ = strings.TrimSpace
