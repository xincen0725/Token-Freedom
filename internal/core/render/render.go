// Package render maps canonical event streams onto the three public wire
// shapes. The renderers never inspect platform payloads; every field is
// pinned by the legacy behaviour contract (legacy tests/test_render.py).
package render

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// finishReasonAliases maps upstream finish_reason values onto the OpenAI
// vocabulary; unknown values pass through (and collect normalizes empty
// values to stop).
var finishReasonAliases = map[string]string{
	"model_length":                  "length",
	"max_tokens":                    "length",
	"model_context_window_exceeded": "length",
	"end_turn":                      "stop",
	"stop_sequence":                 "stop",
	"tool_use":                      "tool_calls",
	"function_call":                 "tool_calls",
	"completed":                     "stop",
	"max_output_tokens":             "length",
}

// NormalizeFinishReason maps an upstream finish reason onto the OpenAI
// vocabulary. Empty values become "stop" (an ended turn is closer to a
// normal ending than to a truncation).
func NormalizeFinishReason(value string) string {
	if value == "" {
		return "stop"
	}
	if alias, ok := finishReasonAliases[value]; ok {
		return alias
	}
	return value
}

var callSeq atomic.Uint64

// syntheticCallID builds the same shape upstreams emit: "call_" + 24 hex
// chars. The sequence is process-global so ids are unique across responses.
func syntheticCallID(index int) string {
	seq := callSeq.Add(1)
	stamp := uint64(time.Now().UnixMilli())
	mixed := (stamp ^ (seq * 0x9E3779B1)) & 0xFFFFFFFFFFFF
	return fmt.Sprintf("call_%012x%012x", mixed, seq)
}

// syntheticCallName is deliberately not a plausible tool name: inventing a
// name cannot be safe, it selects which tool runs.
func syntheticCallName(index int) string { return fmt.Sprintf("tool_%d", index) }

// CollectedToolCall is one completed tool call assembled from deltas.
type CollectedToolCall struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

// CollectedResult is the canonical outcome of a non-streaming turn.
type CollectedResult struct {
	Text         string
	Usage        Usage
	FinishReason string
	ToolCalls    []CollectedToolCall
	Reasoning    string
}

func (r CollectedResult) HasToolCalls() bool { return len(r.ToolCalls) > 0 }

// Usage is the canonical usage shape; renderer helpers take contracts.Usage
// directly (re-exported here for callers reading only render).
type Usage = contracts.Usage

// UpstreamError surfaces a pre-stream or mid-stream upstream failure: the
// classified gateway envelope (status/code/type/message) plus the
// retryable flag legacy carried on the event.
type UpstreamError struct {
	Status    int
	Type      string
	Code      string
	Message   string
	Retryable bool
	// APIError points at the full classified envelope when one exists.
	APIError *classify.APIError
}

func (e *UpstreamError) Error() string { return e.Message }

// apiErrorForEvent maps a canonical error event to its gateway error
// through the legacy _EVENT_CODES table (unknown codes -> 502 with the
// original code preserved).
func apiErrorForEvent(code, message string) error {
	classified := classify.APIErrorForEvent(code, message)
	return &UpstreamError{
		Status:    classified.Status,
		Type:      classified.Type,
		Code:      classified.Code,
		Message:   classified.Message,
		Retryable: code == "upstream_5xx" || code == "quota_exhausted" || classified.Status == 429 || classified.Status >= 500,
		APIError:  classified,
	}
}

// sseFrame mirrors legacy _sse: compact JSON (no spaces, non-ASCII escaped
// by Go's default marshal — legacy used ensure_ascii=False, see note), an
// optional event: line, then the terminating blank line.
func sseFrame(data any, event string) string {
	if s, ok := data.(string); ok {
		prefix := ""
		if event != "" {
			prefix = "event: " + event + "\n"
		}
		return prefix + "data: " + s + "\n\n"
	}
	raw, err := json.Marshal(data)
	if err != nil {
		raw = []byte("null")
	}
	prefix := ""
	if event != "" {
		prefix = "event: " + event + "\n"
	}
	return prefix + "data: " + string(raw) + "\n\n"
}

// collect drains an event stream into a CollectedResult, applying the same
// repair rules as legacy collect (blank tool-call ids/names filled once at
// the source; tool calls force finish_reason tool_calls).
func collect(events []contracts.CanonicalEvent) (CollectedResult, error) {
	// NOTE: events are materialized; the Go layer converts streaming deltas
	// as they arrive, so callers pass slices of the canonical events.
	var chunks []string
	var think []string
	usage := Usage{Source: "estimated"}
	finishReason := "stop"
	calls := map[int]*CollectedToolCall{}

	for _, event := range events {
		switch event.Type {
		case contracts.EventTypeTextDelta:
			if event.Delta != nil && *event.Delta != "" {
				chunks = append(chunks, *event.Delta)
			}
		case contracts.EventTypeReasoningDelta:
			if event.Delta != nil && *event.Delta != "" {
				think = append(think, *event.Delta)
			}
		case contracts.EventTypeToolCallDelta:
			if event.ToolCall == nil {
				continue
			}
			delta := event.ToolCall
			entry, ok := calls[delta.Index]
			if !ok {
				entry = &CollectedToolCall{Index: delta.Index}
				calls[delta.Index] = entry
			}
			if delta.ID != nil && *delta.ID != "" {
				entry.ID = *delta.ID
			}
			if delta.Name != nil && *delta.Name != "" {
				entry.Name = *delta.Name
			}
			entry.Arguments += delta.ArgumentsDelta
		case contracts.EventTypeUsage:
			usage = usageFromEvent(event)
		case contracts.EventTypeError:
			if event.Error != nil {
				return CollectedResult{}, apiErrorForEvent(event.Error.Code, event.Error.Message)
			}
		case contracts.EventTypeDone:
			finishReason = NormalizeFinishReason(event.FinishReason)
		}
	}

	toolCalls := make([]CollectedToolCall, 0, len(calls))
	for _, entry := range calls {
		if entry.ID == "" {
			entry.ID = syntheticCallID(entry.Index)
		}
		if entry.Name == "" {
			entry.Name = syntheticCallName(entry.Index)
		}
		toolCalls = append(toolCalls, *entry)
	}
	sortToolCalls(toolCalls)
	if len(toolCalls) > 0 && finishReason == "stop" {
		finishReason = "tool_calls"
	}
	return CollectedResult{
		Text:         join(chunks),
		Usage:        usage,
		FinishReason: finishReason,
		ToolCalls:    toolCalls,
		Reasoning:    join(think),
	}, nil
}

func usageFromEvent(event contracts.CanonicalEvent) Usage {
	u := event.Usage
	if u == nil {
		return Usage{Source: "estimated"}
	}
	return Usage{
		InputTokens:        u.InputTokens,
		OutputTokens:       u.OutputTokens,
		ReasoningTokens:    u.ReasoningTokens,
		Credits:            u.Credits,
		CreditUnit:         u.CreditUnit,
		ContextUsedPercent: u.ContextUsedPercent,
		Source:             u.Source,
	}
}

func join(parts []string) string {
	out := ""
	for _, p := range parts {
		out += p
	}
	return out
}

func sortToolCalls(calls []CollectedToolCall) {
	// insertion sort keeps the tiny slices stable without importing sort.
	for i := 1; i < len(calls); i++ {
		for j := i; j > 0 && calls[j].Index < calls[j-1].Index; j-- {
			calls[j], calls[j-1] = calls[j-1], calls[j]
		}
	}
}

// creditFields adds the non-token billing keys, omitted when the upstream
// sent none (openai clients ignore unknown usage members).
func creditFields(u Usage) map[string]any {
	extra := map[string]any{}
	if u.Credits != nil {
		extra["credits"] = *u.Credits
		if u.CreditUnit != "" {
			extra["credit_unit"] = u.CreditUnit
		}
	}
	if u.ContextUsedPercent != nil {
		extra["context_used_percent"] = *u.ContextUsedPercent
	}
	if u.Source != "" {
		extra["source"] = u.Source
	}
	return extra
}

func chatUsage(u Usage) map[string]any {
	out := map[string]any{
		"prompt_tokens":     u.InputTokens,
		"completion_tokens": u.OutputTokens,
		"total_tokens":      u.InputTokens + u.OutputTokens,
	}
	for k, v := range creditFields(u) {
		out[k] = v
	}
	return out
}

func messagesUsage(u Usage) map[string]any {
	out := map[string]any{
		"input_tokens":  u.InputTokens,
		"output_tokens": u.OutputTokens,
	}
	for k, v := range creditFields(u) {
		out[k] = v
	}
	return out
}

func responsesUsage(u Usage) map[string]any {
	out := map[string]any{
		"input_tokens":  u.InputTokens,
		"output_tokens": u.OutputTokens,
		"total_tokens":  u.InputTokens + u.OutputTokens,
	}
	for k, v := range creditFields(u) {
		out[k] = v
	}
	return out
}

// argumentsObject parses a tool arguments string back into an object for the
// Anthropic wire shape (unparseable or non-object input becomes {}).
func argumentsObject(arguments string) map[string]any {
	if arguments == "" {
		arguments = "{}"
	}
	var parsed any
	if err := json.Unmarshal([]byte(arguments), &parsed); err != nil {
		return map[string]any{}
	}
	if obj, ok := parsed.(map[string]any); ok {
		return obj
	}
	return map[string]any{}
}
