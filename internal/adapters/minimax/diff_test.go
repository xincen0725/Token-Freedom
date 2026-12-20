package minimax_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func minimaxRepoRoot() string {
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

func strPtr(text string) *string { return &text }

func TestDiffAgainstLegacyMinimax(t *testing.T) {
	fixture := filepath.Join(minimaxRepoRoot(), "fixtures", "module5a_expected_minimax.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Catalog        []map[string]any `json:"catalog"`
		BodySwitchable map[string]any   `json:"body_switchable"`
		BodyForced     map[string]any   `json:"body_forced"`
		SSE            []map[string]any `json:"sse"`
		Error          []map[string]any `json:"error"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// catalog — rows keyed by id because Python dicts keep insertion order
	// while Go maps iterate random; the set and content must match exactly.
	gotCatalog := minimax.CatalogRows(catalogPayload(t))
	if len(gotCatalog) != len(expected.Catalog) {
		t.Fatalf("catalog rows: got %d, want %d", len(gotCatalog), len(expected.Catalog))
	}
	gotByID := map[string]map[string]any{}
	for _, row := range gotCatalog {
		gotByID[asText(row["id"])] = row
	}
	for index, wantRow := range expected.Catalog {
		gotRow, found := gotByID[asText(wantRow["id"])]
		if !found {
			t.Errorf("catalog: missing row %v", wantRow["id"])
			continue
		}
		if !reflect.DeepEqual(normalizeNum(gotRow), normalizeNum(fmtAny(wantRow))) {
			t.Errorf("catalog row %s:\n go: %s\npy: %s",
				wantRow["id"], view(gotRow), view(wantRow))
		}
		_ = index
	}

	// body_switchable
	request := contracts.CanonicalRequest{
		Model: "MiniMax-M3",
		Messages: []contracts.Message{
			{Role: contracts.RoleSystem, Content: strPtr("be terse")},
			{Role: contracts.RoleUser, Content: strPtr("first")},
			{Role: contracts.RoleAssistant, Content: strPtr(""),
				ToolCalls: []contracts.ToolCall{{ID: "call-1", Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}}}},
			{Role: contracts.RoleTool, Content: strPtr("answer"), ToolCallID: "call-1"},
			{Role: contracts.RoleUser, Content: strPtr("second")},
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
	gotBody := minimax.BuildBody(request, nil)
	if !reflect.DeepEqual(normalizeNum(gotBody), normalizeNum(fmtAny(expected.BodySwitchable))) {
		t.Errorf("body_switchable:\n go: %s\npy: %s", view(gotBody), view(expected.BodySwitchable))
	}

	// body_forced
	forced := contracts.CanonicalRequest{
		Model:    "MiniMax-M3.1-Flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPtr("hi")}},
		Thinking: contracts.ThinkingOff,
	}
	gotForced := minimax.BuildBody(forced, nil)
	if !reflect.DeepEqual(normalizeNum(gotForced), normalizeNum(fmtAny(expected.BodyForced))) {
		t.Errorf("body_forced:\n go: %s\npy: %s", view(gotForced), view(expected.BodyForced))
	}

	// sse battery
	index := minimax.NewToolIndex()
	gotSSE := []map[string]any{}
	frames := []struct {
		event   string
		payload map[string]any
	}{
		{"content_block_start", map[string]any{"type": "content_block_start", "index": float64(0), "content_block": map[string]any{"type": "thinking", "thinking": ""}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(0), "delta": map[string]any{"type": "thinking_delta", "thinking": "We need answer"}}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": float64(1), "content_block": map[string]any{"type": "tool_use", "id": "tu-1", "name": "lookup"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(1), "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"q":`}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(2), "delta": map[string]any{"type": "text_delta", "text": "通了"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(3), "delta": map[string]any{"type": "text_delta", "text": "null"}}},
		{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"},
			"usage": map[string]any{"input_tokens": float64(10), "cache_read_input_tokens": float64(3),
				"cache_creation_input_tokens": float64(2), "output_tokens": float64(12),
				"output_tokens_details": map[string]any{"thinking_tokens": float64(29)}}}},
	}
	for _, frame := range frames {
		for _, event := range minimax.EventsFromSSE(frame.event, frame.payload, index) {
			gotSSE = append(gotSSE, project(event))
		}
	}
	compareEventRows(t, "sse", gotSSE, expected.SSE)

	// error battery
	gotErr := []map[string]any{}
	for _, event := range minimax.EventsFromSSE("error", map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "overloaded", "message": "upstream busy"},
	}, index) {
		gotErr = append(gotErr, project(event))
	}
	compareEventRows(t, "error", gotErr, expected.Error)
}

func catalogPayload(t *testing.T) map[string]any {
	t.Helper()
	return map[string]any{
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
					"m-vision": map[string]any{
						"modalities": map[string]any{
							"input":  []any{"text", "image", "video"},
							"output": []any{"text"},
						},
						"limit":                  map[string]any{"context": float64(512000), "output": float64(128000)},
						"context_window_options": []any{float64(512000), float64(1000000)},
						"tool_call":              true,
					},
				},
			},
		}},
	}
}

func project(event contracts.CanonicalEvent) map[string]any {
	row := map[string]any{"type": string(event.Type)}
	if event.Delta != nil {
		row["delta"] = *event.Delta
	}
	if event.FinishReason != "" {
		row["finish_reason"] = event.FinishReason
	}
	if event.Usage != nil {
		row["usage"] = map[string]any{"input": event.Usage.InputTokens, "output": event.Usage.OutputTokens}
	}
	if event.ToolCall != nil {
		call := map[string]any{
			"index":           event.ToolCall.Index,
			"arguments_delta": event.ToolCall.ArgumentsDelta,
		}
		if event.ToolCall.ID != nil {
			call["id"] = *event.ToolCall.ID
		} else {
			call["id"] = nil
		}
		if event.ToolCall.Name != nil {
			call["name"] = *event.ToolCall.Name
		} else {
			call["name"] = nil
		}
		row["tool_call"] = call
	}
	if event.Error != nil {
		row["error"] = map[string]any{"code": event.Error.Code, "message": event.Error.Message}
	}
	return row
}

func compareEventRows(t *testing.T, label string, got, want []map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s rows: got %d, want %d\n go: %s\npy: %s", label, len(got), len(want), view(got), view(want))
	}
	for index := range want {
		if !reflect.DeepEqual(normalizeNum(got[index]), normalizeNum(fmtAny(want[index]))) {
			t.Errorf("%s [%d]:\n go: %s\npy: %s", label, index, view(got[index]), view(want[index]))
		}
	}
}

// normalizeNum unifies the two JSON worlds: Python's absent values are
// nulls and its ints arrive as float64, Go's missing numeric is 0 of type
// int. Everything numeric becomes float64, nil becomes 0.
func normalizeNum(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range typed {
			out[key] = normalizeNum(item)
		}
		return out
	case []any:
		out := []any{}
		for _, item := range typed {
			out = append(out, normalizeNum(item))
		}
		return out
	case []string:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = item
		}
		return out
	case []map[string]any:
		out := []any{}
		for _, item := range typed {
			out = append(out, normalizeNum(item))
		}
		return out
	case nil:
		return float64(0)
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case float64:
		return typed
	case float32:
		return float64(typed)
	}
	return value
}

func fmtAny(value any) map[string]any { return value.(map[string]any) }

func view(value any) string {
	raw, _ := json.Marshal(normalizeNum(value))
	return string(raw)
}

func floatPtr(value float64) *float64 { return &value }

func asText(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
