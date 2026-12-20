package zcode

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// StreamDriver replays the legacy _stream run loop over one Anthropic SSE
// response: it feeds every frame through the production parser with one
// tool index, tracks the finish reason, lifts thinking tokens out of the
// output subtraction, short-circuits on error, and closes the turn with a
// done event. The thinking replay cache is NOT ported yet (gap noted in
// RE-ASSETS-MAP).
type StreamDriver struct {
	index         *ToolIndex
	finishReason  string
	sawContent    bool
	thinkingParts []string
	answerParts   []string
	toolArgParts  []string
	redactedData  string
	sentUsage     bool
	emittedDone   bool
}

// NewStreamDriver builds a driver for one turn.
func NewStreamDriver() *StreamDriver {
	return &StreamDriver{
		index:        NewToolIndex(),
		finishReason: "stop",
	}
}

// Feed processes one (event, payload) frame and returns the canonical
// events to emit, in order. The message_start usage, content deltas,
// message_delta finish collection and the error terminal all follow the
// legacy loop.
func (d *StreamDriver) Feed(event string, payload map[string]any) []contracts.CanonicalEvent {
	// The usage on message_start is gated on input_tokens truthiness,
	// mirroring the legacy loop; cache reads/writes fold into input.
	if payload != nil && payload["type"] == "message_start" {
		message, _ := payload["message"].(map[string]any)
		if message != nil {
			if usage, ok := message["usage"].(map[string]any); ok {
				if numberOrNil(usage["input_tokens"]) > 0 {
					cacheRead := intOf(usage["cache_read_input_tokens"])
					cacheWrite := intOf(usage["cache_creation_input_tokens"])
					out := &contracts.Usage{
						InputTokens:  intOf(usage["input_tokens"]) + cacheRead + cacheWrite,
						OutputTokens: intOf(usage["output_tokens"]),
						CachedTokens: cacheRead,
					}
					d.sentUsage = true
					return []contracts.CanonicalEvent{{Type: contracts.EventTypeUsage, Usage: out}}
				}
			}
		}
		return nil
	}
	if payload != nil && payload["type"] == "message_delta" {
		if reason := StopReason(payload); reason != "" {
			d.finishReason = reason
		}
	}
	// Parts accumulation (thinking signature kept only transiently; the
	// redacted data is captured for future replay once ported).
	if payload != nil && payload["type"] == "content_block_start" {
		if block, ok := payload["content_block"].(map[string]any); ok && block["type"] == "redacted_thinking" {
			if data, ok := block["data"].(string); ok {
				d.redactedData = data
			}
		}
	}
	if payload != nil && payload["type"] == "content_block_delta" {
		if delta, ok := payload["delta"].(map[string]any); ok {
			switch delta["type"] {
			case "thinking_delta":
				d.thinkingParts = append(d.thinkingParts, stringOf(delta["thinking"]))
			case "text_delta":
				d.answerParts = append(d.answerParts, stringOf(delta["text"]))
			case "input_json_delta":
				d.toolArgParts = append(d.toolArgParts, stringOf(delta["partial_json"]))
			}
		}
	}

	events := EventsFromAnthropic(event, payload, d.index)
	out := []contracts.CanonicalEvent{}
	for _, event := range events {
		switch event.Type {
		case contracts.EventTypeTextDelta, contracts.EventTypeReasoningDelta,
			contracts.EventTypeToolCallDelta:
			d.sawContent = true
		case contracts.EventTypeUsage:
			if event.Usage != nil && event.Usage.OutputTokens > 0 {
				visible := joinParts(d.answerParts) + joinParts(d.toolArgParts)
				thinking := ThinkingTokens(event.Usage.OutputTokens, visible)
				if thinking > 0 {
					event.Usage.ReasoningTokens = thinking
				}
			}
		}
		out = append(out, event)
	}
	return out
}

// Close emits the turn end: an error when nothing arrived, or the done
// event with the accumulated finish reason.
func (d *StreamDriver) Close() []contracts.CanonicalEvent {
	if d.emittedDone {
		return nil
	}
	d.emittedDone = true
	if !d.sawContent {
		return []contracts.CanonicalEvent{{
			Type: contracts.EventTypeError,
			Error: &contracts.EventError{
				Code:      "upstream_empty_answer",
				Message:   "zcode returned no text, reasoning or tool call",
				Retryable: true,
			},
		}}
	}
	return []contracts.CanonicalEvent{{
		Type:         contracts.EventTypeDone,
		FinishReason: d.finishReason,
	}}
}

// RedactedThinking exposes the captured opaque block for a future replay
// cache; the caller stores it if it implements one.
func (d *StreamDriver) RedactedThinking() string { return d.redactedData }

func joinParts(parts []string) string {
	out := ""
	for _, part := range parts {
		out += part
	}
	return out
}

func numberOrNil(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case string:
		return float64(intOf(typed))
	}
	return 0
}
