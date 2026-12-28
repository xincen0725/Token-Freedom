package render

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ChatStreamWriter renders a live chat.completions SSE stream token by
// token, using the exact same chunk grammar RenderChatStream pins: the
// announcement frame first, then one data frame per canonical event, then
// the final usage/terminator. Live callers write each Feed result as it
// arrives; the buffered RenderChatStream collects the same output out of
// this same writer, so the two paths cannot diverge.
type ChatStreamWriter struct {
	completionID string
	created      int64
	frames       []string
	// the tool-call repair state shared with the buffered grammar.
	announced map[int]string
	unnamed   map[int]string
	named     map[int]bool
	sawCalls  bool
	usage     *contracts.Usage
	// finish is the normalized finish reason carried by the last Done event
	// (empty stream = "stop", the legacy default).
	finish string
	// sawDone records a Done event; closed records that the closing frames
	// (or the error short-circuit) were already rendered.
	sawDone bool
	closed  bool
}

// NewChatStreamWriter seeds the announcement frame exactly like the
// buffered renderer's first emit.
func NewChatStreamWriter(model string) *ChatStreamWriter {
	completionID := "chatcmpl-" + uuidHex()
	writer := &ChatStreamWriter{
		completionID: completionID,
		created:      unixNow(),
		announced:    map[int]string{},
		unnamed:      map[int]string{},
		named:        map[int]bool{},
		finish:       "stop",
	}
	writer.emit(map[string]any{
		"id":      completionID,
		"object":  "chat.completion.chunk",
		"created": writer.created,
		"model":   model,
		"choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil},
		},
	})
	return writer
}

// Feed appends one canonical event to the stream; the frames it produced
// are returned in order and should be written immediately by live callers.
func (w *ChatStreamWriter) Feed(event contracts.CanonicalEvent, model string) []string {
	start := len(w.frames)
	switch event.Type {
	case contracts.EventTypeTextDelta:
		if event.Delta != nil && *event.Delta != "" {
			w.emit(map[string]any{
				"id":      w.completionID,
				"object":  "chat.completion.chunk",
				"created": w.created,
				"model":   model,
				"choices": []any{
					map[string]any{"index": 0, "delta": map[string]any{"content": *event.Delta}, "finish_reason": nil},
				},
			})
		}
	case contracts.EventTypeReasoningDelta:
		if event.Delta != nil && *event.Delta != "" {
			w.emit(map[string]any{
				"id":      w.completionID,
				"object":  "chat.completion.chunk",
				"created": w.created,
				"model":   model,
				"choices": []any{
					map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": *event.Delta}, "finish_reason": nil},
				},
			})
		}
	case contracts.EventTypeToolCallDelta:
		if event.ToolCall == nil {
			return w.since(start)
		}
		delta := event.ToolCall
		w.sawCalls = true
		callDelta := map[string]any{
			"index":    delta.Index,
			"type":     "function",
			"function": map[string]any{"arguments": delta.ArgumentsDelta},
		}
		_, wasSeen := w.announced[delta.Index]
		if delta.ID != nil && *delta.ID != "" {
			callDelta["id"] = *delta.ID
			if !wasSeen {
				w.announced[delta.Index] = *delta.ID
			}
		} else if !wasSeen && (delta.Name != nil || delta.ArgumentsDelta != "") {
			fresh := syntheticCallID(delta.Index)
			w.announced[delta.Index] = fresh
			callDelta["id"] = fresh
		}
		if delta.Name != nil && *delta.Name != "" {
			callDelta["function"].(map[string]any)["name"] = *delta.Name
			w.named[delta.Index] = true
		} else if !wasSeen && delta.ArgumentsDelta == "" {
			callDelta["function"].(map[string]any)["name"] = syntheticCallName(delta.Index)
			w.named[delta.Index] = true
		} else if !w.named[delta.Index] {
			w.unnamed[delta.Index] = syntheticCallName(delta.Index)
		}
		w.emit(map[string]any{
			"id":      w.completionID,
			"object":  "chat.completion.chunk",
			"created": w.created,
			"model":   model,
			"choices": []any{
				map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{callDelta}}, "finish_reason": nil},
			},
		})
	case contracts.EventTypeUsage:
		w.usage = event.Usage
	case contracts.EventTypeError:
		if event.Error != nil {
			w.emit(map[string]any{"error": map[string]any{
				"code":      event.Error.Code,
				"message":   event.Error.Message,
				"retryable": event.Error.Retryable,
			}})
			w.frames = append(w.frames, "data: [DONE]\n\n")
			w.closed = true
		}
	case contracts.EventTypeDone:
		w.sawDone = true
		w.finish = NormalizeFinishReason(event.FinishReason)
	}
	return w.since(start)
}

// Frames returns every frame rendered so far, announcement included.
func (w *ChatStreamWriter) Frames() []string { return w.frames }

// Closed reports whether the closing frames were rendered (Close called or
// an error short-circuit fired).
func (w *ChatStreamWriter) Closed() bool { return w.closed }

// Close renders the closing frames — unnamed tool-call repairs, the final
// chunk with usage, and the bare [DONE] — mirroring the buffered renderer's
// tail. It is idempotent: a second Close yields nothing.
func (w *ChatStreamWriter) Close(model string) []string {
	if w.closed {
		return nil
	}
	w.closed = true
	start := len(w.frames)
	finishReason := w.finish
	if w.sawCalls && finishReason == "stop" {
		finishReason = "tool_calls"
	}
	// The mirror case: a finish reason promising a call while none was sent.
	if (finishReason == "tool_calls" || finishReason == "tool_use") && !w.sawCalls {
		finishReason = "stop"
	}
	for index, name := range w.unnamed {
		if w.named[index] {
			continue
		}
		w.emit(map[string]any{
			"id":      w.completionID,
			"object":  "chat.completion.chunk",
			"created": w.created,
			"model":   model,
			"choices": []any{map[string]any{
				"index": 0,
				"delta": map[string]any{
					"tool_calls": []any{
						map[string]any{
							"index": index, "type": "function",
							"function": map[string]any{"name": name, "arguments": ""},
						},
					},
				},
				"finish_reason": nil,
			}},
		})
	}
	final := map[string]any{
		"id":      w.completionID,
		"object":  "chat.completion.chunk",
		"created": w.created,
		"model":   model,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finishReason}},
	}
	if w.usage != nil {
		final["usage"] = chatUsage(*w.usage)
	}
	w.emit(final)
	w.frames = append(w.frames, "data: [DONE]\n\n")
	return w.frames[start:]
}

func (w *ChatStreamWriter) emit(payload map[string]any) {
	w.frames = append(w.frames, sseFrameJSON(payload, ""))
}

// ErrorEventFrame renders the one-frame SSE error that ends a stream
// already in progress: login's render_chat_stream emits
// {"error":{"code":...,"message":...,"retryable":...}} followed by the
// [DONE] terminator (the writer's own error path appends both).
func ErrorEventFrame(code, message string, retryable bool) string {
	return sseFrameJSON(map[string]any{"error": map[string]any{
		"code": code, "message": message, "retryable": retryable,
	}}, "") + "data: [DONE]\n\n"
}

// since returns the frames appended since start.
func (w *ChatStreamWriter) since(start int) []string {
	if start >= len(w.frames) {
		return nil
	}
	out := make([]string, len(w.frames)-start)
	copy(out, w.frames[start:])
	return out
}
