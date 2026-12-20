package minimax

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func strP(text string) *string { return &text }

func TestFinishReasonVocab(t *testing.T) {
	cases := map[string]string{
		"end_turn":      "stop",
		"stop_sequence": "stop",
		"tool_use":      "tool_calls",
		"max_tokens":    "length",
		"weird_reason":  "weird_reason",
		"":              "",
	}
	for input, want := range cases {
		if got := FinishReason(input); got != want {
			t.Errorf("FinishReason(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPlaceholderText(t *testing.T) {
	if !IsPlaceholder("null") || !IsPlaceholder("  None ") || !IsPlaceholder("undefined") {
		t.Fatal("serialised empty values must be placeholders")
	}
	if IsPlaceholder("the word null inside a sentence") {
		t.Fatal("prose mentioning null must survive")
	}
}

func TestModelCanDisableThinking(t *testing.T) {
	if ModelCanDisableThinking("MiniMax-M3.1-Flash") || ModelCanDisableThinking("MiniMax-M4") {
		t.Fatal("forced-on models must refuse disable")
	}
	if !ModelCanDisableThinking("MiniMax-M3") || !ModelCanDisableThinking("unknown-model") {
		t.Fatal("switchable/unknown models must allow disable")
	}
}

func TestThinkingFields(t *testing.T) {
	off := ThinkingFields(contracts.ThinkingOff, true)
	if off["thinking"].(map[string]any)["type"] != "disabled" {
		t.Fatalf("off on switchable = %v", off)
	}
	forced := ThinkingFields(contracts.ThinkingOff, false)
	if forced["thinking"].(map[string]any)["type"] != "adaptive" {
		t.Fatalf("off on forced = %v", forced)
	}
	high := ThinkingFields(contracts.ThinkingHigh, true)
	if high["output_config"].(map[string]any)["effort"] != "high" {
		t.Fatalf("high tier = %v", high)
	}
	unknown := ThinkingFields(contracts.ThinkingMedium, true)
	if _, found := unknown["output_config"]; found != true {
		t.Fatal("medium tier must ride in output_config")
	}
}

func TestAnthropicTools(t *testing.T) {
	tools := AnthropicTools([]contracts.ToolDefinition{
		{Type: "function", Function: contracts.FunctionDefinition{
			Name: "lookup", Description: "look things up",
			Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
		}},
		{Type: "function", Function: contracts.FunctionDefinition{Name: ""}},
		{Type: "function", Function: contracts.FunctionDefinition{Name: "bare"}},
	})
	if len(tools) != 2 {
		t.Fatalf("tools = %d", len(tools))
	}
	schema := tools[0]["input_schema"].(map[string]any)
	if schema["type"] != "object" {
		t.Fatalf("input_schema = %v", schema)
	}
	if tools[0]["description"] != "look things up" {
		t.Fatal("description lost")
	}
	if bare := tools[1]["input_schema"].(map[string]any); bare["type"] != "object" {
		t.Fatalf("bare schema default = %v", bare)
	}
}

func TestBuildBody(t *testing.T) {
	request := contracts.CanonicalRequest{
		Model: "MiniMax-M3",
		Messages: []contracts.Message{
			{Role: contracts.RoleSystem, Content: strP("be terse")},
			{Role: contracts.RoleUser, Content: strP("first")},
			{Role: contracts.RoleAssistant, Content: strP(""),
				ToolCalls: []contracts.ToolCall{{ID: "call-1", Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}}}},
			{Role: contracts.RoleTool, Content: strP("answer"), ToolCallID: "call-1"},
			{Role: contracts.RoleUser, Content: strP("second")},
		},
		MaxTokens:   200000,
		Temperature: floatPtr(0.7),
		TopP:        floatPtr(0.9),
		Stop:        []string{"END"},
		Thinking:    contracts.ThinkingHigh,
		Tools: []contracts.ToolDefinition{
			{Type: "function", Function: contracts.FunctionDefinition{
				Name: "lookup", Description: "look things up",
				Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		},
	}
	body := BuildBody(request, nil)
	if body["model"] != "MiniMax-M3" {
		t.Fatalf("model = %v", body["model"])
	}
	if body["max_tokens"] != MaxOutputCeiling {
		t.Fatalf("max_tokens = %v, want clip", body["max_tokens"])
	}
	if body["stream"] != true {
		t.Fatal("stream must be forced true")
	}
	system := body["system"].([]any)
	if len(system) != 1 || system[0].(map[string]any)["text"] != "be terse" {
		t.Fatalf("system = %v", system)
	}
	messages := body["messages"].([]map[string]any)
	if len(messages) != 4 {
		t.Fatalf("messages = %d", len(messages))
	}
	// tool result folded into one user turn
	if messages[2]["role"] != "user" && messages[2]["content"] == nil {
		t.Fatalf("tool result turn = %v", messages[2])
	}
	if assistant := messages[1]; assistant["role"] != "assistant" {
		t.Fatalf("assistant turn = %v", assistant)
	}
	if body["stop_sequences"] == nil {
		t.Fatal("stop_sequences lost")
	}
	if body["tools"] == nil {
		t.Fatal("tools lost")
	}
	if body["output_config"].(map[string]any)["effort"] != "high" {
		t.Fatalf("output_config = %v", body["output_config"])
	}
}

func TestBuildBodyDefaultsAndForcedThinking(t *testing.T) {
	request := contracts.CanonicalRequest{
		Model:    "MiniMax-M3.1-Flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strP("hi")}},
		Thinking: contracts.ThinkingOff,
	}
	body := BuildBody(request, nil)
	if body["max_tokens"] != DefaultMaxTokens {
		t.Fatalf("default max_tokens = %v", body["max_tokens"])
	}
	if body["thinking"].(map[string]any)["type"] != "adaptive" {
		t.Fatalf("forced model off must upgrade: %v", body["thinking"])
	}
	empty := contracts.CanonicalRequest{Model: "m", Thinking: contracts.ThinkingOff}
	body = BuildBody(empty, nil)
	messages := body["messages"].([]map[string]any)
	if len(messages) != 1 || messages[0]["role"] != "user" {
		t.Fatalf("empty turns = %v", messages)
	}
}

func TestEventsFromSSE(t *testing.T) {
	index := NewToolIndex()
	events := EventsFromSSE("content_block_start", map[string]any{
		"type": "content_block_start", "index": float64(1),
		"content_block": map[string]any{"type": "tool_use", "id": "tu-1", "name": "lookup"},
	}, index)
	if len(events) != 1 || events[0].ToolCall == nil {
		t.Fatalf("block start = %+v", events)
	}
	if events[0].ToolCall.Index != 0 || *events[0].ToolCall.Name != "lookup" {
		t.Fatalf("tool call = %+v", events[0].ToolCall)
	}
	text := EventsFromSSE("content_block_delta", map[string]any{
		"type": "content_block_delta", "index": float64(2),
		"delta": map[string]any{"type": "text_delta", "text": "hi"},
	}, index)
	if len(text) != 1 || *text[0].Delta != "hi" {
		t.Fatalf("text = %+v", text)
	}
	empty := EventsFromSSE("content_block_delta", map[string]any{
		"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": ""},
	}, index)
	if len(empty) != 0 {
		t.Fatal("empty delta must emit nothing")
	}
	nullText := EventsFromSSE("content_block_delta", map[string]any{
		"type": "content_block_delta", "delta": map[string]any{"type": "text_delta", "text": "null"},
	}, index)
	if len(nullText) != 0 {
		t.Fatal("literal null text is not prose")
	}
	done := EventsFromSSE("message_delta", map[string]any{
		"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"},
		"usage": map[string]any{"input_tokens": float64(10), "cache_read_input_tokens": float64(3),
			"cache_creation_input_tokens": float64(2), "output_tokens": float64(12),
			"output_tokens_details": map[string]any{"thinking_tokens": float64(29)}},
	}, index)
	if len(done) != 2 {
		t.Fatalf("message_delta = %+v", done)
	}
	usage := done[0].Usage
	if usage.InputTokens != 15 || usage.CachedTokens != 3 || usage.ReasoningTokens != 29 {
		t.Fatalf("usage = %+v", usage)
	}
	if done[1].FinishReason != "tool_calls" {
		t.Fatalf("finish = %q", done[1].FinishReason)
	}
	errEvents := EventsFromSSE("error", map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "overloaded", "message": "upstream busy"},
	}, index)
	if len(errEvents) != 1 || errEvents[0].Error == nil || errEvents[0].Error.Retryable {
		t.Fatalf("error = %+v", errEvents)
	}
}

func TestUsageAbsentIsNil(t *testing.T) {
	if UsageFrom(nil) != nil || UsageFrom(map[string]any{}) != nil {
		t.Fatal("absent usage must be nil, not zero")
	}
}

func TestCatalogRows(t *testing.T) {
	payload := map[string]any{
		"providers": []any{map[string]any{
			"providerId": "minimax",
			"config": map[string]any{
				"models": map[string]any{
					"MiniMax-M3": map[string]any{
						"reasoning": true,
						"thinking_config": map[string]any{
							"mode": "switchable", "default_value": "true",
						},
					},
					"MiniMax-M3.1-Flash": map[string]any{
						"reasoning":       true,
						"effort_options":  []any{"default", "low", "medium", "high", "xhigh", "max"},
						"thinking_config": map[string]any{"mode": "forced_on"},
					},
				},
			},
		}},
	}
	rows := CatalogRows(payload)
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	m3 := rows[0]
	if m3["can_disable_thinking"] != true || m3["default_thinking_on"] != true {
		t.Fatalf("m3 = %v", m3)
	}
	efforts := m3["reasoning_efforts"].([]any)
	if len(efforts) != 0 {
		t.Fatalf("m3 efforts = %v", efforts)
	}
	flash := rows[1]
	if flash["can_disable_thinking"] != false || flash["default_thinking_on"] != true {
		t.Fatalf("flash = %v", flash)
	}
	if len(flash["reasoning_efforts"].([]any)) != 6 {
		t.Fatalf("flash efforts = %v", flash["reasoning_efforts"])
	}
	if len(CatalogRows(map[string]any{})) != 0 {
		t.Fatal("empty payload must yield zero rows")
	}
}

func floatPtr(value float64) *float64 { return &value }
