package qoder_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestDiffAgainstLegacyQoder replays the frozen legacy outputs
// (fixtures/module5c_expected_qoder.json): custom base64, derived ids,
// sorted-compact JSON, envelope lines, queue signals and chunk mapping.
func TestDiffAgainstLegacyQoder(t *testing.T) {
	fixture := filepath.Join(qoderRepoRoot(), "fixtures", "module5c_expected_qoder.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("local-only fixture absent: %v", err)
	}
	var expected struct {
		Encode   map[string]string           `json:"encode"`
		Derived  map[string]string           `json:"derived"`
		Compact  []string                    `json:"compact"`
		Envelope map[string][]any            `json:"envelope"`
		Queue    map[string]map[string]any   `json:"queue"`
		Chunks   map[string][]map[string]any `json:"chunks"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	// encode
	encodeInputs := [][]byte{[]byte(""), []byte("hi"), []byte("{}"), []byte("hello world, test 123")}
	for index, want := range expected.Encode {
		at := parseInt(index)
		if got := qoder.Encode(encodeInputs[at]); got != want {
			t.Errorf("encode [%d]: got %q, want %q", at, got, want)
		}
	}

	// derived
	if got := qoder.DeriveID("user-123", "device"); got != expected.Derived["id"] {
		t.Errorf("derive id: got %q, want %q", got, expected.Derived["id"])
	}
	if got := qoder.DeriveID("", "device"); got != expected.Derived["id_anon"] {
		t.Errorf("derive id anon: got %q, want %q", got, expected.Derived["id_anon"])
	}
	if got := qoder.DeriveMachineToken("user-123"); got != expected.Derived["machine_token"] {
		t.Errorf("machine token: got %q, want %q", got, expected.Derived["machine_token"])
	}
	if got := qoder.DeriveMachineType("user-123"); got != expected.Derived["machine_type"] {
		t.Errorf("machine type: got %q, want %q", got, expected.Derived["machine_type"])
	}
	if got := qoder.MachineHostname("user-123"); got != expected.Derived["hostname"] {
		t.Errorf("hostname: got %q, want %q", got, expected.Derived["hostname"])
	}

	// sorted compact
	compactInputs := []map[string]any{
		{"b": float64(1), "a": "x", "c": nil},
		{"单词": "值", "z": float64(2)},
	}
	for index, want := range expected.Compact {
		if got := string(qoder.JSONSortedCompact(compactInputs[index])); got != want {
			t.Errorf("compact [%d]: got %q, want %q", index, got, want)
		}
	}

	// envelope lines
	envelopeInputs := map[string]string{
		"plain":         `data:{"headers":{},"body":"{\"choices\":[]}","statusCodeValue":200}`,
		"comment":       ": keepalive",
		"status_string": `data:{"body":"{}","statusCodeValue":"200"}`,
		"not_json":      "data:this is not json",
	}
	for name, want := range expected.Envelope {
		status, body := qoder.ParseEnvelopeLine(envelopeInputs[name])
		wantStatus := floatAsInt(normAny(want[0]))
		wantBody := floatOrEmpty(normAny(want[1]))
		if status != wantStatus || body != wantBody {
			t.Errorf("envelope %s: got (%d, %q), want (%d, %q)",
				name, status, body, wantStatus, wantBody)
		}
	}

	// queue signals
	queueInputs := map[string]string{
		"nested_10605": `{"code":"403","message":"{\"code\":\"10605\",\"message\":\"{\\\"isQueued\\\":true,\\\"retryAfterSeconds\\\":60}\"}"}`,
		"p4_risk":      `{"message":"{\"isQueued\":true,\"queueType\":\"p4\",\"serviceAvailable\":true,\"retryAfterSeconds\":\"5\"}"}`,
		"p3_ordinary":  `{"isQueued":true,"queueType":"p3","retryAfterSeconds":30}`,
		"not_queue":    `{"code":"500","message":"boom"}`,
		"clamp_low":    `{"isQueued":true,"retryAfterSeconds":0}`,
		"clamp_high":   `{"isQueued":true,"retryAfterSeconds":999}`,
	}
	for name, want := range expected.Queue {
		signal := qoder.QueueSignalFrom(queueInputs[name])
		if want == nil {
			if signal != nil {
				t.Errorf("queue %s: got non-nil, want nil", name)
			}
			continue
		}
		if signal == nil {
			t.Errorf("queue %s: got nil, want signal", name)
			continue
		}
		wantType := floatOrEmpty(normAny(want["queue_type"]))
		wantService, _ := normAny(want["service"]).(bool)
		wantWait := floatAsInt(normAny(want["wait"]))
		wantRisk, _ := normAny(want["risk"]).(bool)
		if signal.QueueType != wantType || signal.ServiceAvailable != wantService ||
			signal.WaitSeconds != wantWait || signal.IsRiskControl() != wantRisk {
			t.Errorf("queue %s: got %+v, want (%q, %v, %d, risk %v)",
				name, signal, wantType, wantService, wantWait, wantRisk)
		}
	}

	// chunks
	chunkInputs := map[string]map[string]any{
		"text_reasoning": {
			"choices": []any{map[string]any{"delta": map[string]any{"reasoning_content": "think", "content": "answer"}}},
		},
		"tool_fragments": {
			"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
				map[string]any{"index": float64(1), "id": "call-1", "function": map[string]any{"name": "lookup", "arguments": `{"q":`}},
				map[string]any{"index": nil, "function": map[string]any{"arguments": "}"}},
			}}}},
		},
		"usage_full": {
			"usage": map[string]any{
				"prompt_tokens": float64(10), "completion_tokens": float64(20),
				"cached_tokens": float64(3), "reasoning_tokens": float64(4),
				"credits": "12.5",
			},
		},
		"usage_details": {
			"usage": map[string]any{
				"prompt_tokens": float64(1), "completion_tokens": float64(2),
				"prompt_tokens_details":     map[string]any{"cached_tokens": float64(7)},
				"completion_tokens_details": map[string]any{"reasoning_tokens": float64(8)},
				"billing":                   map[string]any{"credits": float64(9)},
			},
		},
	}
	for name, want := range expected.Chunks {
		got := projectChunks(qoder.ChunkToEvents(chunkInputs[name]))
		if !reflect.DeepEqual(normValues(got), normValues(want)) {
			t.Errorf("chunks %s:\n go: %s\npy: %s", name, jsonView(got), jsonView(want))
		}
	}
}

func projectChunks(events []contracts.CanonicalEvent) []map[string]any {
	rows := []map[string]any{}
	for _, event := range events {
		row := map[string]any{"type": string(event.Type)}
		if event.Delta != nil {
			row["delta"] = *event.Delta
		}
		if event.ToolCall != nil {
			call := map[string]any{
				"index":           event.ToolCall.Index,
				"id":              deref(event.ToolCall.ID),
				"name":            deref(event.ToolCall.Name),
				"arguments_delta": event.ToolCall.ArgumentsDelta,
			}
			row["tool_call"] = call
		}
		if event.Usage != nil {
			credits := any(nil)
			if event.Usage.Credits != nil {
				credits = *event.Usage.Credits
			}
			row["usage"] = map[string]any{
				"input": event.Usage.InputTokens, "output": event.Usage.OutputTokens,
				"cached": event.Usage.CachedTokens, "reasoning": event.Usage.ReasoningTokens,
				"credits": credits, "source": event.Usage.Source,
			}
		}
		rows = append(rows, row)
	}
	return rows
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func normValues(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := map[string]any{}
		for key, item := range typed {
			out[key] = normValues(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case []map[string]any:
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = normValues(item)
		}
		return out
	case nil:
		return nil
	case string:
		if typed == "" {
			return nil
		}
		return typed
	case int:
		return float64(typed)
	}
	return value
}

func normAny(value any) any { return normValues(value) }

func floatAsInt(value any) int {
	if number, ok := value.(float64); ok {
		return int(number)
	}
	return 0
}

func floatOrEmpty(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func jsonView(value any) string {
	raw, _ := json.Marshal(value)
	return string(raw)
}

func parseInt(text string) int {
	value := 0
	for _, r := range text {
		value = value*10 + int(r-'0')
	}
	return value
}

func qoderRepoRoot() string {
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
