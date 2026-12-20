package zcode_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestDiffAgainstLegacyZcode replays the frozen legacy outputs
// (fixtures/module5d_expected_zcode.json): token estimates, thinking
// subtraction, argument parsing, message conversion + pairing repairs,
// tools, effort fields, stop reasons and the Anthropic SSE event mapper.
func TestDiffAgainstLegacyZcode(t *testing.T) {
	fixture := filepath.Join(zcodeRepoRoot(), "fixtures", "module5d_expected_zcode.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Estimates map[string]int `json:"estimates"`
		Thinking  map[string]int `json:"thinking"`
		Arguments map[string]any `json:"arguments"`
		Converted map[string]struct {
			System   string           `json:"system"`
			Messages []map[string]any `json:"messages"`
		} `json:"converted"`
		Tools  map[string][]map[string]any `json:"tools"`
		Effort map[string]map[string]any   `json:"effort"`
		Stop   map[string]string           `json:"stop"`
		SSE    []map[string]any            `json:"sse"`
		Error  []map[string]any            `json:"error"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// estimates
	estimateInputs := map[string]string{
		"empty": "", "latin36": stringsRepeat("a", 36),
		"mixed": "测试mixed text 123", "cjk_only": "中文测试",
	}
	for name, want := range expected.Estimates {
		if got := zcode.EstimateTokens(estimateInputs[name]); got != want {
			t.Errorf("estimate %s: got %d, want %d", name, got, want)
		}
	}

	// thinking subtraction
	thinkingInputs := map[string]struct {
		output  int
		visible string
	}{
		"positive":       {100, "visible answer"},
		"never_negative": {3, "a very long visible answer"},
		"zero_output":    {0, "something"},
	}
	for name, want := range expected.Thinking {
		in := thinkingInputs[name]
		if got := zcode.ThinkingTokens(in.output, in.visible); got != want {
			t.Errorf("thinking %s: got %d, want %d", name, got, want)
		}
	}

	// arguments
	argumentInputs := map[string]string{
		"empty": "", "object": `{"a": 1, "b": "x"}`,
		"broken": "not json", "list": "[1, 2]",
	}
	for name, want := range expected.Arguments {
		got := zcode.ParseArguments(argumentInputs[name])
		wantMap := asMap(want, name)
		if name == "list" || name == "broken" || name == "empty" {
			if wantMap == nil && len(got) == 0 {
				continue
			}
			if wantMap != nil && !reflect.DeepEqual(normValues(got), normValues(wantMap)) {
				t.Errorf("arguments %s:\n go: %s\npy: %s", name, jsonView(got), jsonView(want))
			}
			continue
		}
		if !reflect.DeepEqual(normValues(got), normValues(wantMap)) {
			t.Errorf("arguments %s:\n go: %s\npy: %s", name, jsonView(got), jsonView(want))
		}
	}

	// converted messages
	convertedInputs := map[string][]contracts.Message{
		"basic": {
			{Role: contracts.RoleSystem, Content: strP("be terse")},
			{Role: contracts.RoleUser, Content: strP("first")},
			{Role: contracts.RoleAssistant, Content: strP("reply")},
			{Role: contracts.RoleUser, Content: strP("second")},
		},
		"tool_pairing": {
			{Role: contracts.RoleAssistant, Content: strP(""),
				ToolCalls: []contracts.ToolCall{
					{ID: "call-1", Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}},
					{ID: "call-2", Function: contracts.FunctionCall{Name: "fetch", Arguments: "{}"}},
				}},
			{Role: contracts.RoleTool, Content: strP("answer"), ToolCallID: "call-1"},
		},
		"orphan_result": {
			{Role: contracts.RoleUser, Content: strP("question")},
			{Role: contracts.RoleTool, Content: strP("orphan"), ToolCallID: "missing-1"},
		},
		"leading_assistant": {
			{Role: contracts.RoleAssistant, Content: strP("stale reply")},
			{Role: contracts.RoleUser, Content: strP("real question")},
		},
	}
	for name, want := range expected.Converted {
		messages, system := zcode.ToAnthropicMessages(convertedInputs[name])
		if system != want.System {
			t.Errorf("converted %s system: got %q, want %q", name, system, want.System)
		}
		if !reflect.DeepEqual(normValues(messages), normValues(want.Messages)) {
			t.Errorf("converted %s:\n go: %s\npy: %s", name, jsonView(messages), jsonView(want.Messages))
		}
	}

	// tools
	toolsInputs := map[string][]contracts.ToolDefinition{
		"valid": {
			{Type: "function", Function: contracts.FunctionDefinition{
				Name: "read_file", Description: "read a file",
				Parameters: map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
			}},
			{Type: "function", Function: contracts.FunctionDefinition{
				Name: stringsRepeat("n", 70), Description: "too long",
				Parameters: map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		},
	}
	for name, want := range expected.Tools {
		got := zcode.ToAnthropicTools(toolsInputs[name])
		if !reflect.DeepEqual(normValues(got), normValues(want)) {
			t.Errorf("tools %s:\n go: %s\npy: %s", name, jsonView(got), jsonView(want))
		}
	}

	// effort fields
	for name, want := range expected.Effort {
		level := contracts.ThinkingLevel(name)
		got := zcode.ThinkingFields(level)
		if len(want) == 0 && len(got) == 0 {
			continue
		}
		if !reflect.DeepEqual(normValues(got), normValues(want)) {
			t.Errorf("effort %s:\n go: %s\npy: %s", name, jsonView(got), jsonView(want))
		}
	}

	// stop reasons — exercise StopReason on the message_delta frame the
	// stream driver feeds it.
	for name, want := range expected.Stop {
		got := zcode.StopReason(map[string]any{
			"type": "message_delta", "delta": map[string]any{"stop_reason": name},
		})
		if got != want {
			t.Errorf("stop %s: got %q, want %q", name, got, want)
		}
	}

	// SSE battery
	index := zcode.NewToolIndex()
	gotSSE := []map[string]any{}
	sseFrames := []struct {
		event   string
		payload map[string]any
	}{
		{"content_block_start", map[string]any{"type": "content_block_start", "index": float64(1), "content_block": map[string]any{"type": "thinking", "thinking": ""}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(1), "delta": map[string]any{"type": "thinking_delta", "thinking": "We need answer"}}},
		{"content_block_start", map[string]any{"type": "content_block_start", "index": float64(2), "content_block": map[string]any{"type": "tool_use", "id": "tu-1", "name": "lookup"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(2), "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"q":`}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(3), "delta": map[string]any{"type": "text_delta", "text": "通了"}}},
		{"content_block_delta", map[string]any{"type": "content_block_delta", "index": float64(4), "delta": map[string]any{"type": "signature_delta", "signature": "sig-blob"}}},
		{"message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"},
			"usage": map[string]any{"input_tokens": float64(10), "cache_read_input_tokens": float64(3),
				"cache_creation_input_tokens": float64(2), "output_tokens": float64(12)}}},
	}
	for _, frame := range sseFrames {
		for _, event := range zcode.EventsFromAnthropic(frame.event, frame.payload, index) {
			gotSSE = append(gotSSE, project(event))
		}
	}
	compareRows(t, "sse", gotSSE, expected.SSE)

	gotErr := []map[string]any{}
	for _, event := range zcode.EventsFromAnthropic("error", map[string]any{
		"type":  "error",
		"error": map[string]any{"type": "overloaded_error", "message": "upstream busy"},
	}, index) {
		gotErr = append(gotErr, project(event))
	}
	compareRows(t, "error", gotErr, expected.Error)
}

func project(event contracts.CanonicalEvent) map[string]any {
	row := map[string]any{"type": string(event.Type)}
	if event.Delta != nil {
		row["delta"] = *event.Delta
	}
	if event.ToolCall != nil {
		call := map[string]any{
			"index":           event.ToolCall.Index,
			"arguments_delta": event.ToolCall.ArgumentsDelta,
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
			"input":  event.Usage.InputTokens,
			"output": event.Usage.OutputTokens,
			"cached": event.Usage.CachedTokens,
		}
	}
	if event.Error != nil {
		row["error"] = map[string]any{
			"code":      event.Error.Code,
			"message":   event.Error.Message,
			"retryable": event.Error.Retryable,
		}
	}
	return row
}

func compareRows(t *testing.T, label string, got, want []map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s rows: got %d, want %d\n go: %s\npy: %s", label, len(got), len(want), jsonView(got), jsonView(want))
	}
	for index := range want {
		if !reflect.DeepEqual(normValues(got[index]), normValues(want[index])) {
			t.Errorf("%s [%d]:\n go: %s\npy: %s", label, index, jsonView(got[index]), jsonView(want[index]))
		}
	}
}

func asMap(value any, name string) map[string]any {
	if value == nil {
		return nil
	}
	out, _ := value.(map[string]any)
	return out
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func strP(text string) *string { return &text }

func stringsRepeat(text string, count int) string {
	out := ""
	for range count {
		out += text
	}
	return out
}

// normValues unifies JSON worlds: empty maps become nil, empty strings
// stay empty (fixture depends on ""), ints become float64.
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
	case int64:
		return float64(typed)
	}
	return value
}

func jsonView(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func zcodeRepoRoot() string {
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
