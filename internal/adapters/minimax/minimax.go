// Package minimax ports the MiniMax Code native adapter wire-shape pure
// functions (legacy providers/minimax_native.py): catalogue flattening,
// canonical -> Anthropic Messages body, and Anthropic SSE -> canonical
// events. The transport/login/check-in surfaces stay out of this package;
// these functions are the replayable core the golden samples pin.
package minimax

import (
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Wire constants carried over verbatim from the legacy adapter.
const (
	// AnthropicVersion is the header the upstream expects.
	AnthropicVersion = "2023-06-01"
	// DefaultMaxTokens matches the legacy body fallback.
	DefaultMaxTokens = 8192
	// MaxOutputCeiling clips callers above the upstream's 128K output cap.
	MaxOutputCeiling = 128000
	// PlaceholderAPIKey is the literal client-issued "credential", not secret.
	PlaceholderAPIKey = "sk-xxx"
)

// FinishReason maps an Anthropic stop_reason to the canonical vocabulary
// (legacy _FINISH_REASONS): tool_use stays tool_calls on purpose — the
// renderer downgrades it later only when no block ever opened.
var finishReasons = map[string]string{
	"end_turn":      "stop",
	"stop_sequence": "stop",
	"tool_use":      "tool_calls",
	"max_tokens":    "length",
}

// FinishReason maps the raw stop_reason, passthrough for unknown values,
// empty for absent ones.
func FinishReason(raw any) string {
	value := asString(raw)
	if value == "" {
		return ""
	}
	if mapped, ok := finishReasons[value]; ok {
		return mapped
	}
	return value
}

// Placeholder marks a text delta that is a serialised empty value rather
// than prose (legacy _PLACEHOLDER_TEXT): upstream sent the literal string
// "null" as if it were text.
var placeholders = map[string]bool{"null": true, "None": true, "undefined": true}

// IsPlaceholder reports whether the whole text is a serialised empty value.
func IsPlaceholder(text string) bool {
	return placeholders[stringsTrimSpace(text)]
}

// EffortByTier is the canonical tier -> upstream output_config.effort
// spelling (legacy EFFORT_BY_TIER).
var EffortByTier = map[string]string{
	"low":    "low",
	"medium": "medium",
	"high":   "high",
	"xhigh":  "xhigh",
	"max":    "max",
}

// ForcedThinkingModels are the models whose thinking cannot be switched
// off (catalogue mode=forced_on): asking them for disabled answers 400.
var ForcedThinkingModels = map[string]bool{
	"MiniMax-M3.1-Flash": true,
	"MiniMax-M4":         true,
}

// ModelCanDisableThinking answers whether the model's switch has an off
// position. Unknown models default to true: a wrong false would silently
// ignore a caller's explicit off, a wrong true fails loudly once.
func ModelCanDisableThinking(model string) bool {
	return !ForcedThinkingModels[model]
}

// ThinkingFields renders thinking + output_config from the canonical tier.
// off on a switchable model means disabled; off on a forced-on model is
// upgraded to adaptive. The tier rides in output_config.effort.
func ThinkingFields(level contracts.ThinkingLevel, canDisable bool) map[string]any {
	name := string(level)
	if name == "" {
		name = "off"
	}
	if (name == "off" || name == "none") && canDisable {
		return map[string]any{"thinking": map[string]any{"type": "disabled"}}
	}
	fields := map[string]any{"thinking": map[string]any{"type": "adaptive"}}
	if effort, ok := EffortByTier[name]; ok {
		fields["output_config"] = map[string]any{"effort": effort}
	}
	return fields
}

// AnthropicTools converts OpenAI tools to the Anthropic input_schema form.
// An empty schema falls back to the object default exactly like the
// legacy converter.
func AnthropicTools(tools []contracts.ToolDefinition) []map[string]any {
	out := []map[string]any{}
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			continue
		}
		name := tool.Function.Name
		if name == "" {
			continue
		}
		schema := tool.Function.Parameters
		if len(schema) == 0 {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		entry := map[string]any{"name": name, "input_schema": schema}
		if tool.Function.Description != "" {
			entry["description"] = tool.Function.Description
		}
		out = append(out, entry)
	}
	return out
}

// ToolUseBlocks converts an assistant message's tool_calls into Anthropic
// tool_use blocks. Unparseable argument strings become {} (never an error).
func ToolUseBlocks(message contracts.Message) []map[string]any {
	blocks := []map[string]any{}
	for _, call := range message.ToolCalls {
		name := call.Function.Name
		if name == "" {
			continue
		}
		parsed := parseArgumentsAny(call.Function.Arguments)
		blocks = append(blocks, map[string]any{
			"type":  "tool_use",
			"id":    call.ID,
			"name":  name,
			"input": parsed,
		})
	}
	return blocks
}

// ToolResultBlock converts one tool message into a tool_result block.
// is_error stays absent: the contract has no error flag, and inventing one
// would mislabel a result that merely says "error".
func ToolResultBlock(message contracts.Message) map[string]any {
	text := ""
	if message.Content != nil {
		text = *message.Content
	}
	return map[string]any{
		"type":        "tool_result",
		"tool_use_id": message.ToolCallID,
		"content":     text,
	}
}

func parseArgumentsAny(raw string) any {
	if raw == "" {
		return map[string]any{}
	}
	var result any
	if err := jsonUnmarshal([]byte(raw), &result); err == nil {
		if result == nil {
			return map[string]any{}
		}
		return result
	}
	return map[string]any{}
}
