package render

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func msgDelta(text string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text}
}

func msgReasoning(text string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &text}
}

func msgDone(reason string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: reason}
}

// frameEvent extracts the "event:" name of one Anthropic SSE frame.
func frameEvent(t *testing.T, frame string) string {
	t.Helper()
	for _, line := range strings.Split(frame, "\n") {
		if strings.HasPrefix(line, "event: ") {
			return strings.TrimPrefix(line, "event: ")
		}
	}
	t.Fatalf("frame has no event line: %q", frame)
	return ""
}

// frameData decodes the data: JSON object of one Anthropic SSE frame.
func frameData(t *testing.T, frame string) map[string]any {
	t.Helper()
	for _, line := range strings.Split(frame, "\n") {
		if strings.HasPrefix(line, "data: ") {
			var out map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &out); err != nil {
				t.Fatalf("frame data is not JSON: %v (%q)", err, frame)
			}
			return out
		}
	}
	t.Fatalf("frame has no data line: %q", frame)
	return nil
}

// TestMessagesStreamWriterShapes pins the Anthropic Messages wire grammar
// oracle-pinned from legacy render_messages_stream: message_start first
// (content [] and null stop_reason), block events as the deltas arrive, then
// block stops, message_delta with stop reason+usage and message_stop.
func TestMessagesStreamWriterShapes(t *testing.T) {
	t.Run("plain text turn", func(t *testing.T) {
		writer := NewMessagesStreamWriter("glm-5.2")
		if got := len(writer.Frames()); got != 1 {
			t.Fatalf("announcement must exist up front: %d frames", got)
		}
		start := frameData(t, writer.Frames()[0])
		if frameEvent(t, writer.Frames()[0]) != "message_start" || start["type"] != "message_start" {
			t.Fatalf("first frame is not message_start: %s", writer.Frames()[0])
		}
		message := start["message"].(map[string]any)
		id, _ := message["id"].(string)
		if !strings.HasPrefix(id, "msg_") || len(id) != len("msg_")+32 {
			t.Fatalf("message id = %q, want msg_ + 32 hex", id)
		}
		if message["role"] != "assistant" || message["model"] != "glm-5.2" || message["type"] != "message" {
			t.Fatalf("message = %#v", message)
		}
		if content, ok := message["content"].([]any); !ok || len(content) != 0 {
			t.Fatalf("content = %#v, want []", message["content"])
		}
		if message["stop_reason"] != nil {
			t.Fatalf("stop_reason = %#v, want null", message["stop_reason"])
		}
		usage := message["usage"].(map[string]any)
		if usage["input_tokens"] != float64(0) || usage["output_tokens"] != float64(0) || len(usage) != 2 {
			t.Fatalf("message_start usage = %#v", usage)
		}

		if frames := writer.Feed(msgDelta("hello"), "glm-5.2"); len(frames) != 2 {
			t.Fatalf("first delta frames = %d, want block start + delta", len(frames))
		}
		blockStart := frameData(t, writer.Frames()[1])
		if frameEvent(t, writer.Frames()[1]) != "content_block_start" || blockStart["index"] != float64(0) ||
			blockStart["content_block"].(map[string]any)["type"] != "text" {
			t.Fatalf("block start = %#v", blockStart)
		}
		delta := frameData(t, writer.Frames()[2])
		body := delta["delta"].(map[string]any)
		if delta["index"] != float64(0) || body["type"] != "text_delta" || body["text"] != "hello" {
			t.Fatalf("delta = %#v", delta)
		}
		if frames := writer.Feed(msgDelta(" world"), "glm-5.2"); len(frames) != 1 {
			t.Fatalf("second delta must be one frame, got %d", len(frames))
		}
		if frames := writer.Feed(msgDone("stop"), "glm-5.2"); len(frames) != 0 {
			t.Fatalf("done event renders no frame of its own, got %d", len(frames))
		}
		closing := writer.Close("glm-5.2")
		if len(closing) != 3 {
			t.Fatalf("closing frames = %d, want block stop + message_delta + message_stop", len(closing))
		}
		stop := frameData(t, closing[0])
		if frameEvent(t, closing[0]) != "content_block_stop" || stop["index"] != float64(0) {
			t.Fatalf("block stop = %#v", stop)
		}
		md := frameData(t, closing[1])
		if frameEvent(t, closing[1]) != "message_delta" || md["delta"].(map[string]any)["stop_reason"] != "stop" {
			t.Fatalf("message_delta = %#v", md)
		}
		usage = md["usage"].(map[string]any)
		if usage["input_tokens"] != float64(0) || usage["output_tokens"] != float64(0) || usage["source"] != "estimated" {
			t.Fatalf("message_delta usage = %#v, want estimated zeroes", usage)
		}
		if frameEvent(t, closing[2]) != "message_stop" || frameData(t, closing[2])["type"] != "message_stop" {
			t.Fatalf("last frame is not message_stop: %s", closing[2])
		}
		if len(writer.Close("glm-5.2")) != 0 {
			t.Fatal("Close must be idempotent")
		}
		if len(writer.Feed(msgDelta("late"), "glm-5.2")) != 0 {
			t.Fatal("no frames may be fed after Close")
		}
	})

	t.Run("no done event defaults to end_turn", func(t *testing.T) {
		writer := NewMessagesStreamWriter("m")
		writer.Feed(msgDelta("hi"), "m")
		closing := writer.Close("m")
		if frameData(t, closing[1])["delta"].(map[string]any)["stop_reason"] != "end_turn" {
			t.Fatalf("default stop reason = %#v, want end_turn", frameData(t, closing[1]))
		}
	})

	t.Run("thinking block closes before the text block opens", func(t *testing.T) {
		writer := NewMessagesStreamWriter("m")
		writer.Feed(msgReasoning("hmm"), "m")
		writer.Feed(msgDelta("answer"), "m")
		writer.Feed(msgDone("stop"), "m")
		writer.Close("m")
		frames := writer.Frames()
		events := make([]string, len(frames))
		for i, frame := range frames {
			events[i] = frameEvent(t, frame)
		}
		want := []string{"message_start", "content_block_start", "content_block_delta", "content_block_stop", "content_block_start", "content_block_delta", "content_block_stop", "message_delta", "message_stop"}
		if strings.Join(events, ",") != strings.Join(want, ",") {
			t.Fatalf("events = %v, want %v", events, want)
		}
		think := frameData(t, frames[1])
		if think["index"] != float64(0) || think["content_block"].(map[string]any)["type"] != "thinking" {
			t.Fatalf("thinking start = %#v", think)
		}
		thinkDelta := frameData(t, frames[2])
		if thinkDelta["delta"].(map[string]any)["type"] != "thinking_delta" || thinkDelta["delta"].(map[string]any)["thinking"] != "hmm" {
			t.Fatalf("thinking delta = %#v", thinkDelta)
		}
		text := frameData(t, frames[4])
		if text["index"] != float64(1) || text["content_block"].(map[string]any)["type"] != "text" {
			t.Fatalf("text start = %#v", text)
		}
		if stop := frameData(t, frames[7]); stop["delta"].(map[string]any)["stop_reason"] != "stop" {
			t.Fatalf("stop reason from done: %#v", stop)
		}
	})

	t.Run("thinking only turn still gets a text block", func(t *testing.T) {
		writer := NewMessagesStreamWriter("m")
		writer.Feed(msgReasoning("only think"), "m")
		closing := writer.Close("m")
		// stop thinking, empty text start, empty text stop, message_delta, message_stop
		if len(closing) != 5 {
			t.Fatalf("closing frames = %d, want 5", len(closing))
		}
		if frameData(t, closing[1])["content_block"].(map[string]any)["type"] != "text" || frameData(t, closing[1])["index"] != float64(1) {
			t.Fatalf("empty text block = %#v", frameData(t, closing[1]))
		}
		if frameData(t, closing[3])["delta"].(map[string]any)["stop_reason"] != "end_turn" {
			t.Fatalf("thinking-only stop reason = %#v", frameData(t, closing[3]))
		}
	})

	t.Run("empty turn", func(t *testing.T) {
		frames := RenderMessagesStream(nil, "m")
		want := []string{"message_start", "content_block_start", "content_block_stop", "message_delta", "message_stop"}
		if len(frames) != len(want) {
			t.Fatalf("empty turn frames = %d, want %d: %v", len(frames), len(want), frames)
		}
		for i, frame := range frames {
			if frameEvent(t, frame) != want[i] {
				t.Fatalf("frame %d = %s, want %s", i, frameEvent(t, frame), want[i])
			}
		}
		if frameData(t, frames[3])["delta"].(map[string]any)["stop_reason"] != "end_turn" {
			t.Fatalf("empty turn stop = %#v", frameData(t, frames[3]))
		}
	})

	t.Run("tool call turn", func(t *testing.T) {
		id := "call_1"
		name := "lookup"
		writer := NewMessagesStreamWriter("m")
		writer.Feed(contracts.CanonicalEvent{Type: contracts.EventTypeToolCallDelta, ToolCall: &contracts.ToolCallDelta{Index: 0, ID: &id, Name: &name, ArgumentsDelta: `{"q":1}`}}, "m")
		writer.Feed(msgDone("tool_calls"), "m")
		closing := writer.Close("m")
		frames := writer.Frames()
		start := frameData(t, frames[1])
		block := start["content_block"].(map[string]any)
		if block["type"] != "tool_use" || block["id"] != "call_1" || block["name"] != "lookup" {
			t.Fatalf("tool_use block = %#v", block)
		}
		if input, ok := block["input"].(map[string]any); !ok || len(input) != 0 {
			t.Fatalf("tool_use input must be {}: %#v", block["input"])
		}
		delta := frameData(t, frames[2])
		if delta["delta"].(map[string]any)["type"] != "input_json_delta" || delta["delta"].(map[string]any)["partial_json"] != `{"q":1}` {
			t.Fatalf("input_json_delta = %#v", delta)
		}
		if frameData(t, closing[1])["delta"].(map[string]any)["stop_reason"] != "tool_use" {
			t.Fatalf("tool turn stop reason = %#v", frameData(t, closing[1]))
		}
	})

	t.Run("anonymous tool call gets toolu id and synthetic name", func(t *testing.T) {
		writer := NewMessagesStreamWriter("m")
		writer.Feed(contracts.CanonicalEvent{Type: contracts.EventTypeToolCallDelta, ToolCall: &contracts.ToolCallDelta{Index: 2, ArgumentsDelta: "{}"}}, "m")
		block := frameData(t, writer.Frames()[1])["content_block"].(map[string]any)
		if id := block["id"].(string); !strings.HasPrefix(id, "toolu_") || len(id) != len("toolu_")+32 {
			t.Fatalf("anonymous tool id = %q", id)
		}
		if block["name"] != syntheticCallName(2) {
			t.Fatalf("anonymous tool name = %v, want %s", block["name"], syntheticCallName(2))
		}
		if frameData(t, writer.Frames()[2])["delta"].(map[string]any)["partial_json"] != "{}" {
			t.Fatalf("first delta dropped: %#v", writer.Frames())
		}
	})

	t.Run("promised tool_use without a block answers end_turn", func(t *testing.T) {
		writer := NewMessagesStreamWriter("m")
		writer.Feed(msgDelta("plain"), "m")
		writer.Feed(msgDone("tool_use"), "m")
		closing := writer.Close("m")
		if frameData(t, closing[1])["delta"].(map[string]any)["stop_reason"] != "end_turn" {
			t.Fatalf("stop reason = %#v, want end_turn", frameData(t, closing[1]))
		}
	})

	t.Run("usage and finish reason carried from events", func(t *testing.T) {
		writer := NewMessagesStreamWriter("m")
		writer.Feed(msgDelta("x"), "m")
		writer.Feed(contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: &contracts.Usage{InputTokens: 7, OutputTokens: 3, Source: "upstream"}}, "m")
		writer.Feed(msgDone("length"), "m")
		closing := writer.Close("m")
		md := frameData(t, closing[1])
		if md["delta"].(map[string]any)["stop_reason"] != "length" {
			t.Fatalf("stop = %#v", md["delta"])
		}
		usage := md["usage"].(map[string]any)
		if usage["input_tokens"] != float64(7) || usage["output_tokens"] != float64(3) || usage["source"] != "upstream" {
			t.Fatalf("usage = %#v", usage)
		}
	})

	t.Run("error event closes with anthropic error frame and no tail", func(t *testing.T) {
		writer := NewMessagesStreamWriter("m")
		writer.Feed(msgDelta("partial"), "m")
		frames := writer.Feed(contracts.CanonicalEvent{Type: contracts.EventTypeError, Error: &contracts.EventError{Code: "upstream_5xx", Message: "boom", Retryable: true}}, "m")
		if len(frames) != 1 || frameEvent(t, frames[0]) != "error" {
			t.Fatalf("error frames = %v", frames)
		}
		payload := frameData(t, frames[0])
		errBody := payload["error"].(map[string]any)
		if errBody["type"] != "api_error" || errBody["message"] != "boom" || len(errBody) != 2 {
			t.Fatalf("error body = %#v", errBody)
		}
		if !writer.Closed() {
			t.Fatal("error frame must close the writer")
		}
		if len(writer.Close("m")) != 0 || len(writer.Feed(msgDelta("late"), "m")) != 0 {
			t.Fatal("nothing may follow the error frame")
		}
	})

	t.Run("error as first event emits only the error after message_start", func(t *testing.T) {
		// Legacy render_messages_stream yields message_start before reading
		// any event, so the buffered writer emits exactly two frames here.
		frames := RenderMessagesStream([]contracts.CanonicalEvent{{Type: contracts.EventTypeError, Error: &contracts.EventError{Code: "x", Message: "first"}}}, "m")
		if len(frames) != 2 || frameEvent(t, frames[0]) != "message_start" || frameEvent(t, frames[1]) != "error" {
			t.Fatalf("frames = %v", frames)
		}
	})
}

// TestMessagesStreamWriterMatchesLegendBufferedShape pins the Go buffered
// RenderMessagesStream against the legacy oracle bytes (fixed ids/timestamps
// aside): 5 frames for an empty turn, 9 for reason+text, 4 for a tool call.
func TestMessagesStreamWriterMatchesLegacyBufferedShape(t *testing.T) {
	if got := len(RenderMessagesStream([]contracts.CanonicalEvent{msgDelta("")}, "m")); got != 5 {
		t.Fatalf("empty-delta turn frames = %d, want 5", got)
	}
	if got := len(RenderMessagesStream([]contracts.CanonicalEvent{{Type: contracts.EventTypeUsage, Usage: &contracts.Usage{InputTokens: 1, OutputTokens: 1}}}, "m")); got != 5 {
		t.Fatalf("usage-only turn frames = %d, want 5", got)
	}
	usageOnly := RenderMessagesStream([]contracts.CanonicalEvent{{Type: contracts.EventTypeUsage, Usage: &contracts.Usage{InputTokens: 9, OutputTokens: 4, Source: "upstream"}}}, "m")
	if md := frameData(t, usageOnly[3]); md["usage"].(map[string]any)["input_tokens"] != float64(9) || md["usage"].(map[string]any)["source"] != "upstream" {
		t.Fatalf("usage-only usage = %#v", md["usage"])
	}
}

// TestMarshalDocumentIsCompactUnescapedJSON pins the buffered document body
// shape: compact, non-ASCII kept literal (legacy JSONResponse ensure_ascii
// off through the Go encoder), keys sorted, no trailing newline.
func TestMarshalDocumentIsCompactUnescapedJSON(t *testing.T) {
	text, err := MarshalDocument(map[string]any{"b": "<tag>&", "a": "中文", "n": 3})
	if err != nil {
		t.Fatal(err)
	}
	if text != `{"a":"中文","b":"<tag>&","n":3}` {
		t.Fatalf("document = %q", text)
	}
	if strings.Contains(text, "\n") || strings.Contains(text, `\u`) {
		t.Fatalf("document must be one compact line without \\u escapes: %q", text)
	}
	if _, err := MarshalDocument(func() {}); err == nil {
		t.Fatal("unencodable value must error")
	}
}
