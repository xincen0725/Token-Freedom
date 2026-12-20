package grok_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestDiffAgainstLegacyGrok replays the frozen legacy outputs
// (fixtures/module5e_expected_grok.json): effort mapping, /responses
// bodies, usage, tool-call detection, tool index and SSE mapping.
// NOTE: grok has no recorded golden sample yet (the diff generator
// builds its own battery); a golden sample joins when one is recorded.
func TestDiffAgainstLegacyGrok(t *testing.T) {
	fixture := filepath.Join(grokRepoRoot(), "fixtures", "module5e_expected_grok.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Efforts     map[string]string           `json:"efforts"`
		Body        map[string]any              `json:"body"`
		ImageBody   map[string]any              `json:"image_body"`
		Usage       map[string]map[string]any   `json:"usage"`
		HasToolCall map[string]bool             `json:"has_tool_call"`
		ToolIndex   map[string]int              `json:"tool_index"`
		SSE         map[string][]map[string]any `json:"sse"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// efforts
	effortLevels := map[string]contracts.ThinkingLevel{
		"off": contracts.ThinkingOff, "minimal": contracts.ThinkingMinimal,
		"low": contracts.ThinkingLow, "medium": contracts.ThinkingMedium,
		"high": contracts.ThinkingHigh, "max": contracts.ThinkingMax,
	}
	for name, want := range expected.Efforts {
		if got := grok.ReasoningEffort(effortLevels[name]); got != want {
			t.Errorf("effort %s: got %q, want %q", name, got, want)
		}
	}

	// body
	request := contracts.CanonicalRequest{
		Model: "grok-code-fast-1",
		Messages: []contracts.Message{
			{Role: contracts.RoleSystem, Content: strP("be terse")},
			{Role: contracts.RoleUser, Content: strP("first")},
			{Role: contracts.RoleAssistant, Content: strP("reply"),
				ToolCalls: []contracts.ToolCall{{ID: "call-1", Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}}}},
			{Role: contracts.RoleTool, Content: strP("answer"), ToolCallID: "call-1"},
			{Role: contracts.RoleUser, Content: strP("second")},
		},
		Tools: []contracts.ToolDefinition{
			{Type: "function", Function: contracts.FunctionDefinition{
				Name: "lookup", Description: "look things up",
				Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		},
		ToolChoice:        map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}},
		ParallelToolCalls: boolP(false),
		MaxTokens:         4096,
		Temperature:       fP(0.7),
		TopP:              fP(0.9),
		Thinking:          contracts.ThinkingHigh,
		ResponseFormat:    map[string]any{"type": "json_object"},
	}
	gotBody := grok.BuildBody(request, nil)
	if !reflect.DeepEqual(normValues(gotBody), normValues(expected.Body)) {
		t.Errorf("body:\n go: %s\npy: %s", jsonView(gotBody), jsonView(expected.Body))
	}

	// image body
	imageRequest := contracts.CanonicalRequest{
		Model: "m",
		Messages: []contracts.Message{{
			Role: contracts.RoleUser, Content: strP("look at this"),
			Images: []contracts.ImageRef{
				{URL: "https://x.example/p.png", Detail: "auto"},
				{URL: "data:image/png;base64,AAAA", Detail: "high"},
				{URL: "file:///tmp/local.png"},
			},
		}},
	}
	gotImage := grok.BuildBody(imageRequest, nil)
	if !reflect.DeepEqual(normValues(gotImage), normValues(expected.ImageBody)) {
		t.Errorf("image_body:\n go: %s\npy: %s", jsonView(gotImage), jsonView(expected.ImageBody))
	}

	// usage
	gotFull := grok.UsageFrom(map[string]any{
		"input_tokens": float64(10), "output_tokens": float64(20),
		"input_tokens_details":  map[string]any{"cached_tokens": float64(3)},
		"output_tokens_details": map[string]any{"reasoning_tokens": float64(4)},
		"total_tokens":          float64(9999),
	})
	wantFull := expected.Usage["full"]
	if gotFull == nil || wantFull == nil {
		t.Fatalf("usage full nil mismatch: got %v want %v", gotFull, wantFull)
	}
	if int(normAny(wantFull["input"]).(float64)) != gotFull.InputTokens ||
		int(normAny(wantFull["output"]).(float64)) != gotFull.OutputTokens ||
		int(normAny(wantFull["cached"]).(float64)) != gotFull.CachedTokens ||
		int(normAny(wantFull["reasoning"]).(float64)) != gotFull.ReasoningTokens {
		t.Errorf("usage full:\n go: %+v\npy: %s", gotFull, jsonView(wantFull))
	}
	if gotMissing := grok.UsageFrom(map[string]any{"total_tokens": float64(5)}); gotMissing != nil {
		t.Errorf("usage missing: got %+v, want nil", gotMissing)
	}

	// has_tool_call
	if got := grok.HasToolCall(map[string]any{"output": []any{map[string]any{"type": "function_call"}}}); got != expected.HasToolCall["yes"] {
		t.Errorf("has_tool_call yes: got %v", got)
	}
	if got := grok.HasToolCall(map[string]any{"output": []any{map[string]any{"type": "message"}}}); got != expected.HasToolCall["no"] {
		t.Errorf("has_tool_call no: got %v", got)
	}
	if got := grok.HasToolCall(map[string]any{}); got != expected.HasToolCall["nil"] {
		t.Errorf("has_tool_call nil: got %v", got)
	}

	// tool index
	for name, want := range expected.ToolIndex {
		var input map[string]any
		switch name {
		case "output":
			input = map[string]any{"output_index": float64(2)}
		case "fallback":
			input = map[string]any{"index": float64(3)}
		case "absent":
			input = map[string]any{}
		}
		if got := grok.ToolIndex(input); got != want {
			t.Errorf("tool_index %s: got %d, want %d", name, got, want)
		}
	}

	// sse
	sseInputs := map[string]string{
		"text_delta":        "event: response.output_text.delta\ndata: {\"delta\":\"通了\"}\n\n",
		"reasoning_delta":   "event: response.reasoning_text.delta\ndata: {\"delta\":\"think\"}\n\n",
		"output_item_added": "event: response.output_item.added\ndata: {\"item\":{\"type\":\"function_call\",\"call_id\":\"c1\",\"name\":\"lookup\",\"arguments\":\"\"},\"output_index\":1}\n\n",
		"arguments_delta":   "event: response.function_call_arguments.delta\ndata: {\"delta\":\"{\\\"q\\\":\",\"item_id\":\"c1\"}\n\n",
		"completed_tool":    "event: response.completed\ndata: {\"response\":{\"output\":[{\"type\":\"function_call\",\"call_id\":\"c1\"}],\"usage\":{\"input_tokens\":5,\"output_tokens\":6}}}\n\n",
		"completed_plain":   "event: response.completed\ndata: {\"response\":{\"output\":[{\"type\":\"message\"}],\"usage\":{\"input_tokens\":5,\"output_tokens\":6}}}\n\n",
		"failed":            "event: response.failed\ndata: {\"error\":{\"message\":\"boom\"}}\n\n",
	}
	for name, want := range expected.SSE {
		got := projectSSE(grok.EventsFromSSE(sseInputs[name]))
		if !reflect.DeepEqual(normValues(got), normValues(want)) {
			t.Errorf("sse %s:\n go: %s\npy: %s", name, jsonView(got), jsonView(want))
		}
	}
}

func projectSSE(events []contracts.CanonicalEvent) []map[string]any {
	rows := []map[string]any{}
	for _, event := range events {
		row := map[string]any{"type": string(event.Type)}
		if event.Delta != nil {
			row["delta"] = *event.Delta
		}
		if event.FinishReason != "" {
			row["finish_reason"] = event.FinishReason
		}
		if event.ToolCall != nil {
			call := map[string]any{
				"index": event.ToolCall.Index, "arguments_delta": event.ToolCall.ArgumentsDelta,
			}
			call["id"] = nil
			if event.ToolCall.ID != nil {
				call["id"] = *event.ToolCall.ID
			}
			call["name"] = nil
			if event.ToolCall.Name != nil {
				call["name"] = *event.ToolCall.Name
			}
			row["tool_call"] = call
		}
		if event.Usage != nil {
			row["usage"] = map[string]any{
				"input": event.Usage.InputTokens, "output": event.Usage.OutputTokens,
				"cached": event.Usage.CachedTokens, "reasoning": event.Usage.ReasoningTokens,
			}
		}
		if event.Error != nil {
			row["error"] = map[string]any{"code": event.Error.Code, "message": event.Error.Message}
		}
		rows = append(rows, row)
	}
	return rows
}

func strP(text string) *string { return &text }

func boolP(value bool) *bool { return &value }

func fP(value float64) *float64 { return &value }

func normValues(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		if len(typed) == 0 {
			return nil
		}
		out := map[string]any{}
		for key, item := range typed {
			out[key] = normValues(item)
		}
		return out
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case []string:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = item
		}
		return out
	case nil:
		return nil
	case int:
		return float64(typed)
	}
	return value
}

func normAny(value any) any { return normValues(value) }

func jsonView(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func grokRepoRoot() string {
	dir, err := os.Getwd()
	if err != nil {
		return "."
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "."
		}
		dir = parent
	}
}
