package trae_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/trae"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TestDiffAgainstLegacy replays the frozen inputs the legacy gateway ran
// (fixtures/module6b_expected_trae.json) and compares devices, flattening,
// image notes, queue parsing, usage, history answer and flags. Skips when the
// local-only fixture is absent.
func TestDiffAgainstLegacy(t *testing.T) {
	fixture := filepath.Join(traeRepoRoot(), "fixtures", "module6b_expected_trae.json")
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Skipf("legacy trae fixture not present (local-only): %v", err)
	}
	var expected struct {
		IsPaid      []bool           `json:"is_paid"`
		Device      [][]string       `json:"device"`
		Flatten     string           `json:"flatten"`
		FlattenTool string           `json:"flatten_tool"`
		ImageNotes  []string         `json:"image_notes"`
		Cap         []string         `json:"cap"`
		Queue       [][]any          `json:"queue"`
		Query       []map[string]any `json:"query"`
		Usage       map[string]any   `json:"usage"`
		History     string           `json:"history"`
		Truthy      []bool           `json:"truthy"`
	}
	if err := json.Unmarshal(raw, &expected); err != nil {
		t.Fatalf("fixture decode: %v", err)
	}

	paidInputs := []string{"kimi-k3__max", "kimi-k3__dev", "kimi-k3"}
	for i, input := range paidInputs {
		if got := trae.IsPaidVariant(input); got != expected.IsPaid[i] {
			t.Errorf("is_paid %q: got %v", input, got)
		}
	}

	deviceID, machineID := trae.DeviceIdentity("some-uid")
	if deviceID != expected.Device[0][0] || machineID != expected.Device[0][1] {
		t.Errorf("derived device mismatch:\n got %s %s\nwant %v", deviceID, machineID, expected.Device[0])
	}
	legacyDevice, legacyMachine := trae.DeviceIdentity(trae.LegacyUID)
	if legacyDevice != expected.Device[1][0] || legacyMachine != expected.Device[1][1] {
		t.Errorf("legacy device mismatch")
	}

	flatten := trae.FlattenMessages([]contracts.Message{
		{Role: contracts.RoleSystem, Content: strPtr("be terse")},
		{Role: contracts.RoleUser, Content: strPtr("first")},
		{Role: contracts.RoleAssistant, Content: strPtr("reply")},
		{Role: contracts.RoleUser, Content: strPtr("second")},
	}, nil, false)
	if flatten != expected.Flatten {
		t.Errorf("flatten:\n got %q\nwant %q", flatten, expected.Flatten)
	}

	flattenTool := trae.FlattenMessages([]contracts.Message{
		{Role: contracts.RoleAssistant, Content: strPtr("rminfo"),
			ToolCalls: []contracts.ToolCall{{ID: "call-1", Function: contracts.FunctionCall{Name: "lookup", Arguments: `{"q":"x"}`}}}},
		{Role: contracts.RoleTool, Content: strPtr("answer"), ToolCallID: "call-1"},
		{Role: contracts.RoleUser, Content: strPtr("next")},
	}, nil, false)
	if flattenTool != expected.FlattenTool {
		t.Errorf("flatten_tool:\n got %q\nwant %q", flattenTool, expected.FlattenTool)
	}

	noteInputs := []struct {
		url      string
		uploaded bool
	}{{"not://a", false}, {"https://x.example/p.png", false}, {"https://x.example/p.png", true}}
	for i, in := range noteInputs {
		if got := trae.ImageNote(in.url, in.uploaded); got != expected.ImageNotes[i] {
			t.Errorf("image_note %d:\n got %q\nwant %q", i, got, expected.ImageNotes[i])
		}
	}

	if got := trae.CapBlock(stringsRepeat("a", 200), 100); got != expected.Cap[0] {
		t.Errorf("cap:\n got %q\nwant %q", got, expected.Cap[0])
	}

	if position, queueID := trae.QueueFrame(`{"data":{"position":3,"queue_id":"q-9"}}`); position != 3 || queueID != "q-9" {
		t.Errorf("queue mismatch")
	}
	if position, _ := trae.QueueFrame("not json"); position != 0 {
		t.Error("garbage queue must be 0")
	}

	rawQuery, _ := json.Marshal(trae.QueryParts("hi", []string{"img-1"}))
	rawWant, _ := json.Marshal(expected.Query)
	if string(rawQuery) != string(rawWant) {
		t.Errorf("query:\n got %s\nwant %s", rawQuery, rawWant)
	}

	usage := trae.UsageFromEvent(map[string]any{
		"usage": map[string]any{
			"prompt_tokens":               100.0,
			"completion_tokens":           50.0,
			"cache_read_input_tokens":     20.0,
			"cache_creation_input_tokens": 5.0,
			"reasoning_tokens":            30.0,
			"cluster":                     "normal_context",
			"credits":                     1.25,
		},
	})
	if usage == nil || usage.InputTokens != 100 || usage.OutputTokens != 50 ||
		usage.CachedTokens != 20 || usage.CacheWriteTokens != 5 ||
		usage.ReasoningTokens != 30 || usage.UsageCluster != "normal_context" ||
		usage.Credits == nil || *usage.Credits != 1.25 {
		t.Errorf("usage = %+v", usage)
	}

	historyPayload, _ := json.Marshal(map[string]any{
		"history_data": map[string]any{
			"messages": `{"raw_messages":[{"role":"user","content":[{"type":"text","text":"q"}]},{"role":"assistant","content":[{"type":"text","text":"final answer"}]}]}`,
		},
	})
	if got := trae.HistoryAnswer(string(historyPayload)); got != expected.History {
		t.Errorf("history = %q, want %q", got, expected.History)
	}

	truthyInputs := []any{"1", "0", true, false, "yes", "no"}
	for i, input := range truthyInputs {
		if got := trae.TruthyFlag(input); got != expected.Truthy[i] {
			t.Errorf("truthy %v: got %v, want %v", input, got, expected.Truthy[i])
		}
	}
}

func stringsRepeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}

func traeRepoRoot() string {
	wd, _ := os.Getwd()
	for {
		if _, err := os.Stat(filepath.Join(wd, "go.mod")); err == nil {
			return wd
		}
		parent := filepath.Dir(wd)
		if parent == wd {
			return "."
		}
		wd = parent
	}
}
