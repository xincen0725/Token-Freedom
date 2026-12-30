package render

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// MessagesStreamWriter renders a live Anthropic Messages (POST /v1/messages)
// SSE stream frame by frame, using the exact grammar RenderMessagesStream
// pins: message_start first, then content block events as canonical events
// arrive, then the closing block stops, message_delta and message_stop. The
// buffered RenderMessagesStream collects the same output out of this writer,
// so the live and buffered paths cannot diverge.
//
// The stream is announced up front (unlike the chat writer, which the route
// sink may hold back): legacy render_messages_stream yields message_start
// before pulling the first event, and the route's _prefetch_first turns a
// pre-stream failure into a real HTTP error before any of these frames are
// written.
type MessagesStreamWriter struct {
	messageID string
	frames    []string

	nextIndex   int
	textIndex   int
	thinkIndex  int
	thinkClosed bool
	toolBlocks  map[int]int
	usage       *contracts.Usage
	finish      string
	closed      bool
}

// NewMessagesStreamWriter seeds the message_start frame.
func NewMessagesStreamWriter(model string) *MessagesStreamWriter {
	writer := &MessagesStreamWriter{
		messageID:  "msg_" + uuidHex(),
		textIndex:  -1,
		thinkIndex: -1,
		toolBlocks: map[int]int{},
		finish:     "end_turn",
	}
	writer.emit(map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":          writer.messageID,
			"type":        "message",
			"role":        "assistant",
			"model":       model,
			"content":     []any{},
			"stop_reason": nil,
			"usage":       map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	}, "message_start")
	return writer
}

// Feed appends one canonical event to the stream and returns the frames it
// produced, in order. An ERROR event emits the Anthropic error frame and
// closes the stream (no message_delta/message_stop after an error, exactly
// like legacy render_messages_stream's early return).
func (w *MessagesStreamWriter) Feed(event contracts.CanonicalEvent, model string) []string {
	if w.closed {
		return nil
	}
	start := len(w.frames)
	switch event.Type {
	case contracts.EventTypeReasoningDelta:
		if event.Delta == nil || *event.Delta == "" {
			return nil
		}
		if w.thinkIndex == -1 {
			w.thinkIndex = w.nextIndex
			w.nextIndex++
			w.emit(map[string]any{
				"type":          "content_block_start",
				"index":         w.thinkIndex,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			}, "content_block_start")
		}
		w.emit(map[string]any{
			"type":  "content_block_delta",
			"index": w.thinkIndex,
			"delta": map[string]any{"type": "thinking_delta", "thinking": *event.Delta},
		}, "content_block_delta")
	case contracts.EventTypeTextDelta:
		if event.Delta == nil || *event.Delta == "" {
			return nil
		}
		if w.textIndex == -1 {
			// Anthropic requires the thinking block to close before the
			// answer block opens.
			if w.thinkIndex != -1 && !w.thinkClosed {
				w.thinkClosed = true
				w.emit(map[string]any{"type": "content_block_stop", "index": w.thinkIndex}, "content_block_stop")
			}
			w.textIndex = w.nextIndex
			w.nextIndex++
			w.emit(map[string]any{
				"type":          "content_block_start",
				"index":         w.textIndex,
				"content_block": map[string]any{"type": "text", "text": ""},
			}, "content_block_start")
		}
		w.emit(map[string]any{
			"type":  "content_block_delta",
			"index": w.textIndex,
			"delta": map[string]any{"type": "text_delta", "text": *event.Delta},
		}, "content_block_delta")
	case contracts.EventTypeToolCallDelta:
		if event.ToolCall == nil {
			return nil
		}
		delta := event.ToolCall
		if _, ok := w.toolBlocks[delta.Index]; !ok {
			blockIndex := w.nextIndex
			w.nextIndex++
			w.toolBlocks[delta.Index] = blockIndex
			id := "toolu_" + uuidHex()
			if delta.ID != nil && *delta.ID != "" {
				id = *delta.ID
			}
			name := syntheticCallName(delta.Index)
			if delta.Name != nil && *delta.Name != "" {
				name = *delta.Name
			}
			w.emit(map[string]any{
				"type":  "content_block_start",
				"index": blockIndex,
				"content_block": map[string]any{
					"type":  "tool_use",
					"id":    id,
					"name":  name,
					"input": map[string]any{},
				},
			}, "content_block_start")
		}
		if delta.ArgumentsDelta != "" {
			w.emit(map[string]any{
				"type":  "content_block_delta",
				"index": w.toolBlocks[delta.Index],
				"delta": map[string]any{"type": "input_json_delta", "partial_json": delta.ArgumentsDelta},
			}, "content_block_delta")
		}
	case contracts.EventTypeUsage:
		w.usage = event.Usage
	case contracts.EventTypeError:
		if event.Error != nil {
			w.emit(map[string]any{
				"type":  "error",
				"error": map[string]any{"type": "api_error", "message": event.Error.Message},
			}, "error")
			w.closed = true
		}
	case contracts.EventTypeDone:
		if event.FinishReason != "" {
			w.finish = event.FinishReason
		} else {
			w.finish = "end_turn"
		}
	}
	return w.since(start)
}

// Frames returns every frame rendered so far, message_start included.
func (w *MessagesStreamWriter) Frames() []string { return w.frames }

// Closed reports whether the closing frames (Close) or the error
// short-circuit already ended the stream.
func (w *MessagesStreamWriter) Closed() bool { return w.closed }

// Close renders the tail: block stops, message_delta with the stop reason
// and usage, and message_stop. It is idempotent and yields nothing after an
// error frame.
func (w *MessagesStreamWriter) Close(model string) []string {
	if w.closed {
		return nil
	}
	w.closed = true
	start := len(w.frames)
	if w.textIndex == -1 && len(w.toolBlocks) == 0 {
		if w.thinkIndex != -1 && !w.thinkClosed {
			w.thinkClosed = true
			w.emit(map[string]any{"type": "content_block_stop", "index": w.thinkIndex}, "content_block_stop")
		}
		w.emit(map[string]any{
			"type":          "content_block_start",
			"index":         w.nextIndex,
			"content_block": map[string]any{"type": "text", "text": ""},
		}, "content_block_start")
		w.emit(map[string]any{"type": "content_block_stop", "index": w.nextIndex}, "content_block_stop")
	} else {
		if w.thinkIndex != -1 && !w.thinkClosed {
			w.thinkClosed = true
			w.emit(map[string]any{"type": "content_block_stop", "index": w.thinkIndex}, "content_block_stop")
		}
		if w.textIndex != -1 {
			w.emit(map[string]any{"type": "content_block_stop", "index": w.textIndex}, "content_block_stop")
		}
		for _, blockIndex := range sortedToolBlockIndexes(w.toolBlocks) {
			w.emit(map[string]any{"type": "content_block_stop", "index": blockIndex}, "content_block_stop")
		}
	}
	stopReason := "end_turn"
	if len(w.toolBlocks) > 0 {
		stopReason = "tool_use"
	} else {
		stopReason = w.finish
	}
	if stopReason == "tool_use" && len(w.toolBlocks) == 0 {
		stopReason = "end_turn"
	}
	// Legacy renders `usage or Usage(source="estimated")`: a nil usage event
	// still reports estimated zeroes with the source marker.
	fallback := contracts.Usage{Source: "estimated"}
	if w.usage != nil {
		fallback = *w.usage
	}
	w.emit(map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason},
		"usage": messagesUsage(fallback),
	}, "message_delta")
	w.emit(map[string]any{"type": "message_stop"}, "message_stop")
	return w.since(start)
}

func (w *MessagesStreamWriter) emit(payload map[string]any, event string) {
	w.frames = append(w.frames, sseFrameJSON(payload, event))
}

func (w *MessagesStreamWriter) since(start int) []string {
	if start >= len(w.frames) {
		return nil
	}
	out := make([]string, len(w.frames)-start)
	copy(out, w.frames[start:])
	return out
}
