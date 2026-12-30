package render

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ResponsesStreamWriter renders a live OpenAI Responses (POST /v1/responses)
// SSE stream frame by frame, using the exact grammar RenderResponsesStream
// pins: response.created first, then output item / text / function-call
// events as canonical events arrive, then the closing item.done frames and
// response.completed. The buffered RenderResponsesStream collects the same
// output out of this writer, so the live and buffered paths cannot diverge.
//
// An ERROR event renders response.failed and closes the stream (no closing
// frames, no response.completed), exactly like legacy render_responses_stream's
// early return. The stream is announced up front like the Messages writer:
// legacy render_responses_stream yields response.created before pulling the
// first event, and the route's prefetch turns a pre-stream failure into a
// real HTTP error before any of these frames are written.
type ResponsesStreamWriter struct {
	responseID string
	created    int64
	frames     []string

	nextIndex int
	textItem  *textItemState
	toolItems map[int]*toolItemState
	usage     *contracts.Usage
	closed    bool
}

// NewResponsesStreamWriter seeds the response.created frame.
func NewResponsesStreamWriter(model string) *ResponsesStreamWriter {
	writer := &ResponsesStreamWriter{
		responseID: "resp_" + uuidHex(),
		created:    unixNow(),
		toolItems:  map[int]*toolItemState{},
	}
	writer.emit(map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id":         writer.responseID,
			"object":     "response",
			"created_at": writer.created,
			"status":     "in_progress",
			"model":      model,
			"output":     []any{},
		},
	}, "response.created")
	return writer
}

// Feed appends one canonical event to the stream and returns the frames it
// produced, in order.
func (w *ResponsesStreamWriter) Feed(event contracts.CanonicalEvent, model string) []string {
	if w.closed {
		return nil
	}
	start := len(w.frames)
	switch event.Type {
	case contracts.EventTypeTextDelta:
		if event.Delta == nil || *event.Delta == "" {
			return nil
		}
		if w.textItem == nil {
			itemID := "msg_" + uuidHex()
			w.textItem = &textItemState{ID: itemID, OutputIndex: w.nextIndex}
			w.nextIndex++
			w.emit(map[string]any{
				"type":         "response.output_item.added",
				"output_index": w.textItem.OutputIndex,
				"item": map[string]any{
					"id":      itemID,
					"type":    "message",
					"role":    "assistant",
					"content": []any{},
				},
			}, "response.output_item.added")
			w.emit(map[string]any{
				"type":          "response.content_part.added",
				"item_id":       itemID,
				"output_index":  w.textItem.OutputIndex,
				"content_index": 0,
				"part":          map[string]any{"type": "output_text", "text": ""},
			}, "response.content_part.added")
		}
		w.textItem.Chunks = append(w.textItem.Chunks, *event.Delta)
		w.emit(map[string]any{
			"type":          "response.output_text.delta",
			"item_id":       w.textItem.ID,
			"output_index":  w.textItem.OutputIndex,
			"content_index": 0,
			"delta":         *event.Delta,
		}, "response.output_text.delta")
	case contracts.EventTypeToolCallDelta:
		if event.ToolCall == nil {
			return nil
		}
		delta := event.ToolCall
		if _, ok := w.toolItems[delta.Index]; !ok {
			itemID := "fc_" + uuidHex()
			item := &toolItemState{ID: itemID, OutputIndex: w.nextIndex}
			// call_id falls back to the item id; name to the synthetic one.
			if delta.ID != nil && *delta.ID != "" {
				item.CallID = *delta.ID
			} else {
				item.CallID = itemID
			}
			if delta.Name != nil && *delta.Name != "" {
				item.Name = *delta.Name
			} else {
				item.Name = syntheticCallName(delta.Index)
			}
			w.toolItems[delta.Index] = item
			w.nextIndex++
			w.emit(map[string]any{
				"type":         "response.output_item.added",
				"output_index": item.OutputIndex,
				"item": map[string]any{
					"id":        itemID,
					"type":      "function_call",
					"call_id":   item.CallID,
					"name":      item.Name,
					"arguments": "",
				},
			}, "response.output_item.added")
		}
		entry := w.toolItems[delta.Index]
		entry.Arguments += delta.ArgumentsDelta
		if delta.ArgumentsDelta != "" {
			w.emit(map[string]any{
				"type":         "response.function_call_arguments.delta",
				"item_id":      entry.ID,
				"output_index": entry.OutputIndex,
				"delta":        delta.ArgumentsDelta,
			}, "response.function_call_arguments.delta")
		}
	case contracts.EventTypeUsage:
		w.usage = event.Usage
	case contracts.EventTypeError:
		if event.Error != nil {
			w.emit(map[string]any{
				"type": "response.failed",
				"response": map[string]any{
					"id":     w.responseID,
					"object": "response",
					"status": "failed",
					"error": map[string]any{
						"code":    event.Error.Code,
						"message": event.Error.Message,
					},
				},
			}, "response.failed")
			w.closed = true
		}
	}
	// Reasoning deltas and Done carry no Responses frames of their own; only
	// the presence of the event matters to the chat and messages writers.
	return w.since(start)
}

// Frames returns every frame rendered so far, response.created included.
func (w *ResponsesStreamWriter) Frames() []string { return w.frames }

// Closed reports whether the error short-circuit or Close already ended the
// stream.
func (w *ResponsesStreamWriter) Closed() bool { return w.closed }

// Close renders the tail: the item closers (output_text.done,
// content_part.done, function_call_arguments.done, output_item.done), an
// empty assistant message when nothing was produced, and response.completed.
// It is idempotent and yields nothing after an error frame.
func (w *ResponsesStreamWriter) Close(model string) []string {
	if w.closed {
		return nil
	}
	w.closed = true
	start := len(w.frames)

	var finalItems []any
	if w.textItem != nil {
		text := joinStrings(w.textItem.Chunks)
		w.emit(map[string]any{
			"type":          "response.output_text.done",
			"item_id":       w.textItem.ID,
			"output_index":  w.textItem.OutputIndex,
			"content_index": 0,
			"text":          text,
		}, "response.output_text.done")
		w.emit(map[string]any{
			"type":          "response.content_part.done",
			"item_id":       w.textItem.ID,
			"output_index":  w.textItem.OutputIndex,
			"content_index": 0,
			"part":          map[string]any{"type": "output_text", "text": text},
		}, "response.content_part.done")
		item := map[string]any{
			"id":      w.textItem.ID,
			"type":    "message",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": text}},
		}
		w.emit(map[string]any{
			"type":         "response.output_item.done",
			"output_index": w.textItem.OutputIndex,
			"item":         item,
		}, "response.output_item.done")
		finalItems = append(finalItems, item)
	}

	for _, entry := range sortedToolItems(w.toolItems) {
		w.emit(map[string]any{
			"type":         "response.function_call_arguments.done",
			"item_id":      entry.ID,
			"output_index": entry.OutputIndex,
			"arguments":    entry.Arguments,
		}, "response.function_call_arguments.done")
		item := map[string]any{
			"id":        entry.ID,
			"type":      "function_call",
			"call_id":   entry.CallID,
			"name":      entry.Name,
			"arguments": entry.Arguments,
		}
		w.emit(map[string]any{
			"type":         "response.output_item.done",
			"output_index": entry.OutputIndex,
			"item":         item,
		}, "response.output_item.done")
		finalItems = append(finalItems, item)
	}

	if len(finalItems) == 0 {
		finalItems = append(finalItems, map[string]any{
			"id":      "msg_" + uuidHex(),
			"type":    "message",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": ""}},
		})
	}

	fallback := contracts.Usage{Source: "estimated"}
	if w.usage != nil {
		fallback = *w.usage
	}
	w.emit(map[string]any{
		"type": "response.completed",
		"response": map[string]any{
			"id":         w.responseID,
			"object":     "response",
			"created_at": w.created,
			"status":     "completed",
			"model":      model,
			"output":     finalItems,
			"usage":      responsesUsage(fallback),
		},
	}, "response.completed")
	return w.since(start)
}

func (w *ResponsesStreamWriter) emit(payload map[string]any, event string) {
	w.frames = append(w.frames, sseFrameJSON(payload, event))
}

func (w *ResponsesStreamWriter) since(start int) []string {
	if start >= len(w.frames) {
		return nil
	}
	out := make([]string, len(w.frames)-start)
	copy(out, w.frames[start:])
	return out
}
