// Package workbuddy — P8 history-repair tests. The thirteen Repair and
// guard-empty-text cases port test_workbuddy_history.py lines 14-206
// verbatim; the reasoning backfill/mirror and batch-repair cases cover the
// rest of workbuddy_history.py.
package workbuddy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func callRow(callID, name string) map[string]any {
	return map[string]any{
		"id": callID, "type": "function",
		"function": map[string]any{"name": name, "arguments": "{}"},
	}
}

// A result with no preceding call has nothing to attach to.
func TestOrphanToolRowIsDropped(t *testing.T) {
	messages := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "x"},
	}
	out, stats := workbuddy.Repair(messages)
	if stats.OrphanResults != 1 {
		t.Fatalf("orphan_results = %d, want 1", stats.OrphanResults)
	}
	if len(out) != 1 || out[0].(map[string]any)["role"] != "user" {
		t.Fatalf("out = %v", out)
	}
}

// A missing result gets a placeholder.
func TestMissingResultGetsAPlaceholder(t *testing.T) {
	messages := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "tool_calls": []any{callRow("c1", "f")}},
	}
	out, stats := workbuddy.Repair(messages)
	if stats.MissingResults != 1 {
		t.Fatalf("missing_results = %d, want 1", stats.MissingResults)
	}
	last := out[len(out)-1].(map[string]any)
	if last["role"] != "tool" || last["tool_call_id"] != "c1" || last["content"] != workbuddy.MissingToolResult {
		t.Fatalf("last = %v", last)
	}
}

// A duplicate call id keeps the first.
func TestDuplicateCallIDKeepsTheFirst(t *testing.T) {
	messages := []any{
		map[string]any{"role": "assistant", "tool_calls": []any{callRow("c1", "f"), callRow("c1", "g")}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
	}
	out, stats := workbuddy.Repair(messages)
	if stats.DuplicateIDs != 1 {
		t.Fatalf("duplicate_ids = %d, want 1", stats.DuplicateIDs)
	}
	first := out[0].(map[string]any)["tool_calls"].([]any)
	if len(first) != 1 {
		t.Fatalf("calls = %d, want 1", len(first))
	}
	name := first[0].(map[string]any)["function"].(map[string]any)["name"]
	if name != "f" {
		t.Fatalf("name = %v, want f", name)
	}
	if stats.MissingResults != 0 {
		t.Fatalf("missing_results = %d, want 0", stats.MissingResults)
	}
}

// A complete pair is untouched and the stats are all zero.
func TestCompletePairIsUntouched(t *testing.T) {
	messages := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "tool_calls": []any{callRow("c1", "f")}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
		map[string]any{"role": "assistant", "content": "done"},
	}
	out, stats := workbuddy.Repair(messages)
	if len(out) != len(messages) {
		t.Fatalf("out length = %d, want %d", len(out), len(messages))
	}
	if stats != (workbuddy.RepairStats{}) {
		t.Fatalf("stats = %+v, want zero", stats)
	}
	if out[0].(map[string]any)["content"] != "hi" || out[3].(map[string]any)["content"] != "done" {
		t.Fatalf("rows changed: %v", out)
	}
}

// The placeholder goes after the real results, never before them.
func TestExistingResultKeepsItsPosition(t *testing.T) {
	messages := []any{
		map[string]any{"role": "assistant", "tool_calls": []any{callRow("c1", "f"), callRow("c2", "g")}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "first"},
	}
	out, stats := workbuddy.Repair(messages)
	if out[1].(map[string]any)["tool_call_id"] != "c1" {
		t.Fatalf("out[1] = %v", out[1])
	}
	second := out[2].(map[string]any)
	if second["tool_call_id"] != "c2" || second["content"] != workbuddy.MissingToolResult {
		t.Fatalf("out[2] = %v", second)
	}
	if stats.MissingResults != 1 {
		t.Fatalf("missing_results = %d, want 1", stats.MissingResults)
	}
}

// Non-dict rows pass through.
func TestNonDictRowsPassThrough(t *testing.T) {
	out, stats := workbuddy.Repair([]any{"raw", map[string]any{"role": "user", "content": "x"}})
	if out[0] != "raw" {
		t.Fatalf("out[0] = %v", out[0])
	}
	if stats.OrphanResults != 0 {
		t.Fatalf("orphan_results = %d, want 0", stats.OrphanResults)
	}
}

// An empty history is safe.
func TestEmptyHistoryIsSafe(t *testing.T) {
	out, stats := workbuddy.Repair([]any{})
	if len(out) != 0 || stats != (workbuddy.RepairStats{}) {
		t.Fatalf("out=%v stats=%+v", out, stats)
	}
}

// A zero-length text part is 400/11151 upstream; a space is nothing.
func TestGuardEmptyTextFillsRealParts(t *testing.T) {
	messages := []any{map[string]any{
		"role": "user",
		"content": []any{
			map[string]any{"type": "text", "text": ""},
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "x"}},
		},
	}}
	if filled := workbuddy.GuardEmptyText(messages); filled != 1 {
		t.Fatalf("filled = %d, want 1", filled)
	}
	parts := messages[0].(map[string]any)["content"].([]any)
	if parts[0].(map[string]any)["text"] != " " {
		t.Fatalf("text = %v, want a space", parts[0].(map[string]any)["text"])
	}
}

// The upstream parses a string body starting with "[" as a part list.
func TestGuardEmptyTextFillsSniffedJSONStrings(t *testing.T) {
	messages := []any{map[string]any{"role": "tool", "content": `[{"type":"text","text":""}]`}}
	if filled := workbuddy.GuardEmptyText(messages); filled != 1 {
		t.Fatalf("filled = %d, want 1", filled)
	}
	content := messages[0].(map[string]any)["content"].(string)
	var parsed []any
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		t.Fatalf("content = %q: %v", content, err)
	}
	if parsed[0].(map[string]any)["text"] != " " {
		t.Fatalf("text = %v, want a space", parsed[0].(map[string]any)["text"])
	}
}

// Normal text is left alone.
func TestGuardEmptyTextLeavesNormalTextAlone(t *testing.T) {
	messages := []any{map[string]any{"role": "user", "content": "hello"}}
	if filled := workbuddy.GuardEmptyText(messages); filled != 0 {
		t.Fatalf("filled = %d, want 0", filled)
	}
	if messages[0].(map[string]any)["content"] != "hello" {
		t.Fatalf("content changed")
	}
}

// A Chinese tool name in the history rejects the whole request; renaming
// keeps the call/result pairing intact, which dropping would not.
func TestIllegalCallNameIsRenamedNotDropped(t *testing.T) {
	messages := []any{
		map[string]any{"role": "user", "content": "go"},
		map[string]any{
			"role": "assistant", "content": nil,
			"tool_calls": []any{callRow("c1", "中文工具")},
		},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
	}
	out, stats := workbuddy.Repair(messages)
	if stats.RenamedCalls != 1 {
		t.Fatalf("renamed_calls = %d, want 1", stats.RenamedCalls)
	}
	call := out[1].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)
	if call["function"].(map[string]any)["name"] != workbuddy.UnsendableToolName {
		t.Fatalf("name = %v", call["function"])
	}
	if call["id"] != "c1" {
		t.Fatalf("id = %v, want c1", call["id"])
	}
	if len(out) != 3 {
		t.Fatalf("len = %d, want 3", len(out))
	}
}

// Legal call names are untouched.
func TestLegalCallNamesAreUntouched(t *testing.T) {
	messages := []any{
		map[string]any{
			"role": "assistant", "content": nil,
			"tool_calls": []any{callRow("c1", "bash"), callRow("c2", "read_file")},
		},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "a"},
		map[string]any{"role": "tool", "tool_call_id": "c2", "content": "b"},
	}
	out, stats := workbuddy.Repair(messages)
	if stats.RenamedCalls != 0 {
		t.Fatalf("renamed_calls = %d, want 0", stats.RenamedCalls)
	}
	calls := out[0].(map[string]any)["tool_calls"].([]any)
	names := []string{}
	for _, rawCall := range calls {
		names = append(names, rawCall.(map[string]any)["function"].(map[string]any)["name"].(string))
	}
	if len(names) != 2 || names[0] != "bash" || names[1] != "read_file" {
		t.Fatalf("names = %v", names)
	}
}

// An overlong call name is renamed.
func TestOverlongCallNameIsRenamed(t *testing.T) {
	messages := []any{
		map[string]any{
			"role": "assistant", "content": nil,
			"tool_calls": []any{callRow("c1", strings.Repeat("a", 70))},
		},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
	}
	out, stats := workbuddy.Repair(messages)
	if stats.RenamedCalls != 1 {
		t.Fatalf("renamed_calls = %d, want 1", stats.RenamedCalls)
	}
	name := out[0].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["name"]
	if name != workbuddy.UnsendableToolName {
		t.Fatalf("name = %v", name)
	}
}

// deepseek models with thinking on need reasoning_content backfilled; a
// disabled thinking or another model does not.
func TestReasoningBackfillDependsOnModelAndThinking(t *testing.T) {
	rows := []any{
		map[string]any{"role": "assistant", "content": "x"},
		map[string]any{"role": "assistant", "content": "y", "reasoning_content": "kept"},
	}
	if touched := workbuddy.BackfillReasoning(rows, "deepseek-v4.1-flash", nil); touched != 1 {
		t.Fatalf("touched = %d, want 1 (only the row without the field)", touched)
	}
	if rows[0].(map[string]any)["reasoning_content"] != "" {
		t.Fatalf("backfilled = %v, want an empty string", rows[0].(map[string]any)["reasoning_content"])
	}
	if rows[1].(map[string]any)["reasoning_content"] != "kept" {
		t.Fatal("an existing reasoning_content was overwritten")
	}
	// Another model needs nothing.
	other := []any{map[string]any{"role": "assistant", "content": "x"}}
	if touched := workbuddy.BackfillReasoning(other, "glm-5.3", nil); touched != 0 {
		t.Fatalf("glm touched = %d, want 0", touched)
	}
	// Thinking disabled: no backfill.
	disabled := []any{map[string]any{"role": "assistant", "content": "x"}}
	if touched := workbuddy.BackfillReasoning(disabled, "deepseek-v4.1-flash", map[string]any{"type": "disabled"}); touched != 0 {
		t.Fatalf("disabled touched = %d, want 0", touched)
	}
	// A bare boolean thinking=false also skips.
	if touched := workbuddy.BackfillReasoning(disabled, "deepseek-v4.1-flash", false); touched != 0 {
		t.Fatalf("boolean false touched = %d, want 0", touched)
	}
}

// mirror_reasoning copies reasoning_content into reasoning for the families
// whose upstream reads that spelling, never overwriting an existing value.
func TestMirrorReasoningCopiesTheAlternateSpelling(t *testing.T) {
	rows := []any{
		map[string]any{"role": "assistant", "content": "x", "reasoning_content": "trace"},
		map[string]any{"role": "assistant", "content": "y", "reasoning_content": "trace2", "reasoning": "own"},
		map[string]any{"role": "user", "content": "z", "reasoning_content": "trace"},
	}
	if touched := workbuddy.MirrorReasoning(rows, "glm-5.3"); touched != 1 {
		t.Fatalf("touched = %d, want 1", touched)
	}
	if rows[0].(map[string]any)["reasoning"] != "trace" {
		t.Fatalf("reasoning = %v, want trace", rows[0].(map[string]any)["reasoning"])
	}
	if rows[1].(map[string]any)["reasoning"] != "own" {
		t.Fatal("an existing reasoning was overwritten")
	}
	if _, has := rows[2].(map[string]any)["reasoning"]; has {
		t.Fatal("a user row was mirrored")
	}
	// A non-mirror family is untouched.
	fresh := []any{map[string]any{"role": "assistant", "reasoning_content": "t"}}
	if touched := workbuddy.MirrorReasoning(fresh, "deepseek-v4.1-flash"); touched != 0 {
		t.Fatalf("deepseek touched = %d, want 0", touched)
	}
}

// Back-to-back assistant tool_calls rows merge into one.
func TestMergeAdjacentToolCallsMergesTheBatch(t *testing.T) {
	messages := []any{
		map[string]any{"role": "user", "content": "hi"},
		map[string]any{"role": "assistant", "content": "a", "tool_calls": []any{callRow("c1", "f")}},
		map[string]any{"role": "assistant", "content": "b", "tool_calls": []any{callRow("c2", "g")}},
	}
	out, changed := workbuddy.MergeAdjacentToolCalls(messages)
	if !changed {
		t.Fatal("no merge reported")
	}
	if len(out) != 2 {
		t.Fatalf("len = %d, want 2", len(out))
	}
	merged := out[1].(map[string]any)
	calls := merged["tool_calls"].([]any)
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	if merged["content"] != "a\nb" {
		t.Fatalf("content = %v, want a\\nb", merged["content"])
	}
}

// A tool result that precedes its call moves behind the assistant batch.
func TestReorderEarlyToolResultsMovesTheResultBehindTheCall(t *testing.T) {
	messages := []any{
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "ok"},
		map[string]any{"role": "assistant", "tool_calls": []any{callRow("c1", "f")}},
	}
	out, changed := workbuddy.ReorderEarlyToolResults(messages)
	if !changed {
		t.Fatal("no reorder reported")
	}
	if out[0].(map[string]any)["role"] != "assistant" {
		t.Fatalf("out[0] = %v, want the assistant row first", out[0])
	}
	if out[1].(map[string]any)["role"] != "tool" {
		t.Fatalf("out[1] = %v, want the tool row behind its call", out[1])
	}
}

// A notice between two parallel results moves behind the whole batch.
func TestRepackToolResultBlocksMovesIntrudersBehind(t *testing.T) {
	messages := []any{
		map[string]any{"role": "assistant", "tool_calls": []any{callRow("c1", "f"), callRow("c2", "g")}},
		map[string]any{"role": "tool", "tool_call_id": "c1", "content": "a"},
		map[string]any{"role": "user", "content": "notice"},
		map[string]any{"role": "tool", "tool_call_id": "c2", "content": "b"},
	}
	out, changed := workbuddy.RepackToolResultBlocks(messages)
	if !changed {
		t.Fatal("no repack reported")
	}
	if out[1].(map[string]any)["tool_call_id"] != "c1" {
		t.Fatalf("out[1] = %v", out[1])
	}
	if out[2].(map[string]any)["tool_call_id"] != "c2" {
		t.Fatalf("out[2] = %v, want the second result adjacent to the first", out[2])
	}
	if out[3].(map[string]any)["role"] != "user" {
		t.Fatalf("out[3] = %v, want the intruder moved behind the batch", out[3])
	}
}
