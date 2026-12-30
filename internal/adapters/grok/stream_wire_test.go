package grok_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// scriptedTransport answers every Do with one fixed SSE body.
type scriptedTransport struct {
	body   string
	status int
	calls  int
}

func (s *scriptedTransport) Do(method, url string, headers map[string]string, body []byte) (*grok.Response, error) {
	s.calls++
	status := s.status
	if status == 0 {
		status = 200
	}
	return &grok.Response{StatusCode: status, Body: []byte(s.body)}, nil
}

func collectClientStream(t *testing.T, transport *scriptedTransport) []contracts.CanonicalEvent {
	t.Helper()
	client := &grok.Client{
		Account:   grok.Account{UID: "u1", AccessToken: "at", Enabled: true},
		Transport: transport,
	}
	var events []contracts.CanonicalEvent
	if err := client.Stream(contracts.CanonicalRequest{Model: "grok-4.7"}, func(event contracts.CanonicalEvent) error {
		events = append(events, event)
		return nil
	}); err != nil {
		t.Fatalf("stream: %v", err)
	}
	return events
}

func toolDeltas(events []contracts.CanonicalEvent) []contracts.ToolCallDelta {
	out := []contracts.ToolCallDelta{}
	for _, event := range events {
		if event.Type == contracts.EventTypeToolCallDelta && event.ToolCall != nil {
			out = append(out, *event.ToolCall)
		}
	}
	return out
}

// Legacy test_a_reasoning_item_does_not_push_the_tool_call_to_index_one:
// the only call arrives at upstream output_index 1 (a reasoning item took
// slot 0) and must reach the caller at dense index 0.
func TestGrokStreamRenumbersReasoningOffsetToolCallToZero(t *testing.T) {
	body := strings.Join([]string{
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":1,\"item\":{\"type\":\"function_call\",\"id\":\"fc_1\",\"call_id\":\"call-1\",\"name\":\"get_weather\"}}",
		"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_1\",\"output_index\":1,\"delta\":\"{\\\"city\\\":\\\"Beijing\\\"}\"}",
	}, "\n\n") + "\n\n"
	events := collectClientStream(t, &scriptedTransport{body: body})
	calls := toolDeltas(events)
	if len(calls) != 2 {
		t.Fatalf("tool deltas: %d (%+v)", len(calls), calls)
	}
	if calls[0].Index != 0 || calls[1].Index != 0 {
		t.Fatalf("indices = %d/%d, want 0/0", calls[0].Index, calls[1].Index)
	}
	if calls[0].Name == nil || *calls[0].Name != "get_weather" {
		t.Errorf("name: %+v", calls[0].Name)
	}
	if calls[1].ArgumentsDelta != `{"city":"Beijing"}` {
		t.Errorf("arguments: %q", calls[1].ArgumentsDelta)
	}
	// The turn still terminates with exactly one done.
	if got := events[len(events)-1].Type; got != contracts.EventTypeDone {
		t.Errorf("tail = %v", got)
	}
}

// Legacy test_two_calls_in_one_turn_keep_their_order_and_stay_dense.
func TestGrokStreamKeepsTwoToolCallsDenseAndOrdered(t *testing.T) {
	body := strings.Join([]string{
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":1,\"item\":{\"type\":\"function_call\",\"id\":\"fc_a\",\"call_id\":\"call-a\",\"name\":\"a\"}}",
		"event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":2,\"item\":{\"type\":\"function_call\",\"id\":\"fc_b\",\"call_id\":\"call-b\",\"name\":\"b\"}}",
		"event: response.function_call_arguments.delta\ndata: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_b\",\"output_index\":2,\"delta\":\"{}\"}",
	}, "\n\n") + "\n\n"
	calls := toolDeltas(collectClientStream(t, &scriptedTransport{body: body}))
	if len(calls) != 3 {
		t.Fatalf("tool deltas: %d", len(calls))
	}
	if calls[0].Index != 0 || calls[1].Index != 1 || calls[2].Index != 1 {
		t.Fatalf("indices = %d/%d/%d, want 0/1/1", calls[0].Index, calls[1].Index, calls[2].Index)
	}
	if *calls[0].Name != "a" || *calls[1].Name != "b" {
		t.Fatalf("names: %v %v", *calls[0].Name, *calls[1].Name)
	}
}

// Seats are per turn: a second turn against the same client starts its own
// mapping and still yields dense zero-based indices.
func TestGrokStreamSeatsDoNotLeakBetweenTurns(t *testing.T) {
	body := "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":3,\"item\":{\"type\":\"function_call\",\"id\":\"fc_x\",\"call_id\":\"call-x\",\"name\":\"x\"}}\n\n"
	transport := &scriptedTransport{body: body}
	first := toolDeltas(collectClientStream(t, transport))
	second := toolDeltas(collectClientStream(t, transport))
	if len(first) != 1 || len(second) != 1 || first[0].Index != 0 || second[0].Index != 0 {
		t.Fatalf("per-turn seats: first=%+v second=%+v", first, second)
	}
	if transport.calls != 2 {
		t.Fatalf("calls = %d", transport.calls)
	}
}

// A trailing frame without its blank line is still delivered, and an
// upstream that never sends completed gets the one fallback done marker.
func TestGrokStreamFlushesTrailingFrameAndClosesWithOneDone(t *testing.T) {
	body := "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n" +
		"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":7,\"output_tokens\":2}}}"
	events := collectClientStream(t, &scriptedTransport{body: body})
	text, usage, done := 0, 0, 0
	for _, event := range events {
		switch event.Type {
		case contracts.EventTypeTextDelta:
			text++
		case contracts.EventTypeUsage:
			usage++
		case contracts.EventTypeDone:
			done++
		}
	}
	if text != 1 || usage != 1 || done != 1 {
		t.Fatalf("text=%d usage=%d done=%d (%+v)", text, usage, done, events)
	}

	unterminated := collectClientStream(t, &scriptedTransport{body: "event: response.output_text.delta\ndata: {\"delta\":\"hi\"}\n\n"})
	done = 0
	for _, event := range unterminated {
		if event.Type == contracts.EventTypeDone {
			done++
		}
	}
	if done != 1 {
		t.Fatalf("unterminated stream done count = %d", done)
	}
}
