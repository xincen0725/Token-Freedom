package render

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// uuidHex returns a 32-char lowercase hex id (uuid4 shape), used for
// completion/message/response/block ids exactly like legacy uuid4().hex.
func uuidHex() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failure is unrecoverable; fall back to a clock stamp
		// so streams never crash on a machine without entropy.
		return hex.EncodeToString([]byte(time.Now().String()))[:32]
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return hex.EncodeToString(b[:])
}

func unixNow() int64 { return time.Now().Unix() }

// marshalJSON renders compact JSON without HTML escaping, matching legacy
// json.dumps(ensure_ascii=False, separators=(",", ":")). Map keys are sorted
// (Go semantics) — a different order than the legacy dict literal order but
// semantically identical and deterministic across runs.
func marshalJSON(v any) string {
	var buf jsonBuffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "null"
	}
	out := buf.Bytes()
	if n := len(out); n > 0 && out[n-1] == '\n' {
		return string(out[:n-1])
	}
	return string(out)
}

type jsonBuffer []byte

func (b *jsonBuffer) Write(p []byte) (int, error) {
	*b = append(*b, p...)
	return len(p), nil
}

func (b jsonBuffer) Bytes() []byte { return []byte(b) }

// RenderChatStream emits the OpenAI chat.completions SSE frames for a slice
// of canonical events. The frame sequence is pinned by legacy
// render_chat_stream (announcement/repair rules preserved verbatim).
func RenderChatStream(events []contracts.CanonicalEvent, model string) []string {
	completionID := "chatcmpl-" + uuidHex()
	created := unixNow()
	var frames []string
	emit := func(v any) { frames = append(frames, sseFrameJSON(v, "")) }

	emit(map[string]any{
		"id":      completionID,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []any{
			map[string]any{"index": 0, "delta": map[string]any{"role": "assistant"}, "finish_reason": nil},
		},
	})

	finishReason := "stop"
	var usage *contracts.Usage
	sawToolCalls := false
	announced := map[int]string{}
	unnamed := map[int]string{}
	named := map[int]bool{}

	for _, event := range events {
		switch event.Type {
		case contracts.EventTypeTextDelta:
			if event.Delta != nil && *event.Delta != "" {
				emit(map[string]any{
					"id":      completionID,
					"object":  "chat.completion.chunk",
					"created": created,
					"model":   model,
					"choices": []any{
						map[string]any{"index": 0, "delta": map[string]any{"content": *event.Delta}, "finish_reason": nil},
					},
				})
			}
		case contracts.EventTypeReasoningDelta:
			if event.Delta != nil && *event.Delta != "" {
				emit(map[string]any{
					"id":      completionID,
					"object":  "chat.completion.chunk",
					"created": created,
					"model":   model,
					"choices": []any{
						map[string]any{"index": 0, "delta": map[string]any{"reasoning_content": *event.Delta}, "finish_reason": nil},
					},
				})
			}
		case contracts.EventTypeToolCallDelta:
			if event.ToolCall == nil {
				continue
			}
			delta := event.ToolCall
			sawToolCalls = true
			callDelta := map[string]any{
				"index":    delta.Index,
				"type":     "function",
				"function": map[string]any{"arguments": delta.ArgumentsDelta},
			}
			seen, wasSeen := announced[delta.Index]
			if delta.ID != nil && *delta.ID != "" {
				callDelta["id"] = *delta.ID
				if !wasSeen {
					announced[delta.Index] = *delta.ID
				}
			} else if !wasSeen && (delta.Name != nil || delta.ArgumentsDelta != "") {
				fresh := syntheticCallID(delta.Index)
				announced[delta.Index] = fresh
				callDelta["id"] = fresh
			} else {
				_ = seen
			}
			if delta.Name != nil && *delta.Name != "" {
				callDelta["function"].(map[string]any)["name"] = *delta.Name
				named[delta.Index] = true
			} else if !wasSeen && delta.ArgumentsDelta == "" {
				callDelta["function"].(map[string]any)["name"] = syntheticCallName(delta.Index)
				named[delta.Index] = true
			} else if !named[delta.Index] {
				unnamed[delta.Index] = syntheticCallName(delta.Index)
			}
			emit(map[string]any{
				"id":      completionID,
				"object":  "chat.completion.chunk",
				"created": created,
				"model":   model,
				"choices": []any{
					map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{callDelta}}, "finish_reason": nil},
				},
			})
		case contracts.EventTypeUsage:
			usage = event.Usage
		case contracts.EventTypeError:
			if event.Error != nil {
				emit(map[string]any{"error": map[string]any{
					"code":      event.Error.Code,
					"message":   event.Error.Message,
					"retryable": event.Error.Retryable,
				}})
				frames = append(frames, "data: [DONE]\n\n")
				return frames
			}
		case contracts.EventTypeDone:
			finishReason = NormalizeFinishReason(event.FinishReason)
		}
	}

	if sawToolCalls && finishReason == "stop" {
		finishReason = "tool_calls"
	}
	// The mirror case: a finish reason promising a call while none was sent.
	if (finishReason == "tool_calls" || finishReason == "tool_use") && !sawToolCalls {
		finishReason = "stop"
	}
	for index, name := range unnamed {
		if named[index] {
			continue
		}
		emit(map[string]any{
			"id":      completionID,
			"object":  "chat.completion.chunk",
			"created": created,
			"model":   model,
			"choices": []any{
				map[string]any{
					"index": 0,
					"delta": map[string]any{
						"tool_calls": []any{
							map[string]any{
								"index":    index,
								"type":     "function",
								"function": map[string]any{"name": name, "arguments": ""},
							},
						},
					},
					"finish_reason": nil,
				},
			},
		})
	}
	final := map[string]any{
		"id":      completionID,
		"object":  "chat.completion.chunk",
		"created": created,
		"model":   model,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finishReason}},
	}
	if usage != nil {
		final["usage"] = chatUsage(*usage)
	}
	emit(final)
	frames = append(frames, "data: [DONE]\n\n")
	return frames
}

// RenderMessagesStream emits the Anthropic messages SSE frames for a slice
// of canonical events, pinned by legacy render_messages_stream. Note the
// finish_reason vocabulary here is Anthropic's own (end_turn/tool_use/...),
// not the normalized OpenAI set.
func RenderMessagesStream(events []contracts.CanonicalEvent, model string) []string {
	messageID := "msg_" + uuidHex()
	var frames []string
	emit := func(v any, event string) { frames = append(frames, sseFrameJSON(v, event)) }

	emit(map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":          messageID,
			"type":        "message",
			"role":        "assistant",
			"model":       model,
			"content":     []any{},
			"stop_reason": nil,
			"usage":       map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	}, "message_start")

	nextIndex := 0
	textIndex := -1
	thinkIndex := -1
	thinkClosed := false
	toolBlocks := map[int]int{}
	var usage *contracts.Usage
	finishReason := "end_turn"

	for _, event := range events {
		switch event.Type {
		case contracts.EventTypeReasoningDelta:
			if event.Delta == nil || *event.Delta == "" {
				continue
			}
			if thinkIndex == -1 {
				thinkIndex = nextIndex
				nextIndex++
				emit(map[string]any{
					"type":          "content_block_start",
					"index":         thinkIndex,
					"content_block": map[string]any{"type": "thinking", "thinking": ""},
				}, "content_block_start")
			}
			emit(map[string]any{
				"type":  "content_block_delta",
				"index": thinkIndex,
				"delta": map[string]any{"type": "thinking_delta", "thinking": *event.Delta},
			}, "content_block_delta")
		case contracts.EventTypeTextDelta:
			if event.Delta == nil || *event.Delta == "" {
				continue
			}
			if textIndex == -1 {
				if thinkIndex != -1 && !thinkClosed {
					thinkClosed = true
					emit(map[string]any{"type": "content_block_stop", "index": thinkIndex}, "content_block_stop")
				}
				textIndex = nextIndex
				nextIndex++
				emit(map[string]any{
					"type":          "content_block_start",
					"index":         textIndex,
					"content_block": map[string]any{"type": "text", "text": ""},
				}, "content_block_start")
			}
			emit(map[string]any{
				"type":  "content_block_delta",
				"index": textIndex,
				"delta": map[string]any{"type": "text_delta", "text": *event.Delta},
			}, "content_block_delta")
		case contracts.EventTypeToolCallDelta:
			if event.ToolCall == nil {
				continue
			}
			delta := event.ToolCall
			if _, ok := toolBlocks[delta.Index]; !ok {
				blockIndex := nextIndex
				nextIndex++
				toolBlocks[delta.Index] = blockIndex
				id := "toolu_" + uuidHex()
				if delta.ID != nil && *delta.ID != "" {
					id = *delta.ID
				}
				name := syntheticCallName(delta.Index)
				if delta.Name != nil && *delta.Name != "" {
					name = *delta.Name
				}
				emit(map[string]any{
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
				emit(map[string]any{
					"type":  "content_block_delta",
					"index": toolBlocks[delta.Index],
					"delta": map[string]any{"type": "input_json_delta", "partial_json": delta.ArgumentsDelta},
				}, "content_block_delta")
			}
		case contracts.EventTypeUsage:
			usage = event.Usage
		case contracts.EventTypeError:
			if event.Error != nil {
				emit(map[string]any{
					"type":  "error",
					"error": map[string]any{"type": "api_error", "message": event.Error.Message},
				}, "error")
				return frames
			}
		case contracts.EventTypeDone:
			if event.FinishReason != "" {
				finishReason = event.FinishReason
			} else {
				finishReason = "end_turn"
			}
		}
	}

	if textIndex == -1 && len(toolBlocks) == 0 {
		if thinkIndex != -1 && !thinkClosed {
			thinkClosed = true
			emit(map[string]any{"type": "content_block_stop", "index": thinkIndex}, "content_block_stop")
		}
		emit(map[string]any{
			"type":          "content_block_start",
			"index":         nextIndex,
			"content_block": map[string]any{"type": "text", "text": ""},
		}, "content_block_start")
		emit(map[string]any{"type": "content_block_stop", "index": nextIndex}, "content_block_stop")
	} else {
		if thinkIndex != -1 && !thinkClosed {
			thinkClosed = true
			emit(map[string]any{"type": "content_block_stop", "index": thinkIndex}, "content_block_stop")
		}
		if textIndex != -1 {
			emit(map[string]any{"type": "content_block_stop", "index": textIndex}, "content_block_stop")
		}
		for _, blockIndex := range sortedToolBlockIndexes(toolBlocks) {
			emit(map[string]any{"type": "content_block_stop", "index": blockIndex}, "content_block_stop")
		}
	}

	stopReason := "end_turn"
	if len(toolBlocks) > 0 {
		stopReason = "tool_use"
	} else {
		stopReason = finishReason
	}
	if stopReason == "tool_use" && len(toolBlocks) == 0 {
		stopReason = "end_turn"
	}
	// Legacy renders `usage or Usage(source="estimated")`: a nil usage event
	// still reports estimated zeroes with the source marker.
	fallback := contracts.Usage{Source: "estimated"}
	if usage != nil {
		fallback = *usage
	}
	emit(map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason},
		"usage": messagesUsage(fallback),
	}, "message_delta")
	emit(map[string]any{"type": "message_stop"}, "message_stop")
	return frames
}

// RenderResponsesStream emits the OpenAI responses SSE frames for a slice of
// canonical events, pinned by legacy render_responses_stream.
func RenderResponsesStream(events []contracts.CanonicalEvent, model string) []string {
	responseID := "resp_" + uuidHex()
	created := unixNow()
	var frames []string
	emit := func(v any, event string) { frames = append(frames, sseFrameJSON(v, event)) }

	emit(map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id":         responseID,
			"object":     "response",
			"created_at": created,
			"status":     "in_progress",
			"model":      model,
			"output":     []any{},
		},
	}, "response.created")

	nextIndex := 0
	var textItem *textItemState
	toolItems := map[int]*toolItemState{}
	var usage *contracts.Usage

	for _, event := range events {
		switch event.Type {
		case contracts.EventTypeTextDelta:
			if event.Delta == nil || *event.Delta == "" {
				continue
			}
			if textItem == nil {
				itemID := "msg_" + uuidHex()
				textItem = &textItemState{ID: itemID, OutputIndex: nextIndex}
				nextIndex++
				emit(map[string]any{
					"type":         "response.output_item.added",
					"output_index": textItem.OutputIndex,
					"item": map[string]any{
						"id":      itemID,
						"type":    "message",
						"role":    "assistant",
						"content": []any{},
					},
				}, "response.output_item.added")
				emit(map[string]any{
					"type":          "response.content_part.added",
					"item_id":       itemID,
					"output_index":  textItem.OutputIndex,
					"content_index": 0,
					"part":          map[string]any{"type": "output_text", "text": ""},
				}, "response.content_part.added")
			}
			textItem.Chunks = append(textItem.Chunks, *event.Delta)
			emit(map[string]any{
				"type":          "response.output_text.delta",
				"item_id":       textItem.ID,
				"output_index":  textItem.OutputIndex,
				"content_index": 0,
				"delta":         *event.Delta,
			}, "response.output_text.delta")
		case contracts.EventTypeToolCallDelta:
			if event.ToolCall == nil {
				continue
			}
			delta := event.ToolCall
			if _, ok := toolItems[delta.Index]; !ok {
				itemID := "fc_" + uuidHex()
				item := &toolItemState{ID: itemID, OutputIndex: nextIndex}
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
				toolItems[delta.Index] = item
				nextIndex++
				emit(map[string]any{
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
			entry := toolItems[delta.Index]
			entry.Arguments += delta.ArgumentsDelta
			if delta.ArgumentsDelta != "" {
				emit(map[string]any{
					"type":         "response.function_call_arguments.delta",
					"item_id":      entry.ID,
					"output_index": entry.OutputIndex,
					"delta":        delta.ArgumentsDelta,
				}, "response.function_call_arguments.delta")
			}
		case contracts.EventTypeUsage:
			usage = event.Usage
		case contracts.EventTypeError:
			if event.Error != nil {
				emit(map[string]any{
					"type": "response.failed",
					"response": map[string]any{
						"id":     responseID,
						"object": "response",
						"status": "failed",
						"error": map[string]any{
							"code":    event.Error.Code,
							"message": event.Error.Message,
						},
					},
				}, "response.failed")
				return frames
			}
		}
	}

	var finalItems []any
	if textItem != nil {
		text := joinStrings(textItem.Chunks)
		emit(map[string]any{
			"type":          "response.output_text.done",
			"item_id":       textItem.ID,
			"output_index":  textItem.OutputIndex,
			"content_index": 0,
			"text":          text,
		}, "response.output_text.done")
		emit(map[string]any{
			"type":          "response.content_part.done",
			"item_id":       textItem.ID,
			"output_index":  textItem.OutputIndex,
			"content_index": 0,
			"part":          map[string]any{"type": "output_text", "text": text},
		}, "response.content_part.done")
		item := map[string]any{
			"id":      textItem.ID,
			"type":    "message",
			"role":    "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": text}},
		}
		emit(map[string]any{
			"type":         "response.output_item.done",
			"output_index": textItem.OutputIndex,
			"item":         item,
		}, "response.output_item.done")
		finalItems = append(finalItems, item)
	}

	for _, entry := range sortedToolItems(toolItems) {
		emit(map[string]any{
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
		emit(map[string]any{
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
	if usage != nil {
		fallback = *usage
	}
	emit(map[string]any{
		"type": "response.completed",
		"response": map[string]any{
			"id":         responseID,
			"object":     "response",
			"created_at": created,
			"status":     "completed",
			"model":      model,
			"output":     finalItems,
			"usage":      responsesUsage(fallback),
		},
	}, "response.completed")
	return frames
}

type textItemState struct {
	ID          string
	OutputIndex int
	Chunks      []string
}

type toolItemState struct {
	ID          string
	OutputIndex int
	CallID      string
	Name        string
	Arguments   string
}

func joinStrings(parts []string) string {
	out := ""
	for _, p := range parts {
		out += p
	}
	return out
}

func sortedToolBlockIndexes(toolBlocks map[int]int) []int {
	out := make([]int, 0, len(toolBlocks))
	for _, v := range toolBlocks {
		out = append(out, v)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func sortedToolItems(items map[int]*toolItemState) []*toolItemState {
	out := make([]*toolItemState, 0, len(items))
	for _, v := range items {
		out = append(out, v)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].OutputIndex < out[j-1].OutputIndex; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func sseFrameJSON(v any, event string) string {
	prefix := ""
	if event != "" {
		prefix = "event: " + event + "\n"
	}
	return prefix + "data: " + marshalJSON(v) + "\n\n"
}
