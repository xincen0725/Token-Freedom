package workshop

import (
	"strings"
	"testing"
)

func row(role string, fields map[string]any) map[string]any {
	out := map[string]any{"role": role}
	for key, value := range fields {
		out[key] = value
	}
	return out
}

func callRow(id, name, args string) map[string]any {
	return map[string]any{
		"id":   id,
		"type": "function",
		"function": map[string]any{
			"name":      name,
			"arguments": args,
		},
	}
}

// -- repair ----------------------------------------------------------------
// test_sidecar.py test_orphan_tool_result_is_dropped_before_upstream:
// a tool row answering nothing is dropped; the "user" turns stay.

func TestOrphanToolResultIsDropped(t *testing.T) {
	rows := []map[string]any{
		row("user", map[string]any{"content": "ls"}),
		row("tool", map[string]any{"tool_call_id": "c9", "content": "a.txt"}),
		row("user", map[string]any{"content": "continue"}),
	}
	out, stats := Repair(rows)
	roles := make([]string, 0, len(out))
	for _, entry := range out {
		roles = append(roles, entry["role"].(string))
	}
	if len(roles) != 2 || roles[0] != "user" || roles[1] != "user" {
		t.Fatalf("roles = %v, want [user user]", roles)
	}
	if stats.OrphanResults != 1 {
		t.Fatalf("orphan count = %d", stats.OrphanResults)
	}
}

func TestCompletePairIsLeftAlone(t *testing.T) {
	rows := []map[string]any{
		row("user", map[string]any{"content": "ls"}),
		row("assistant", map[string]any{"content": nil, "tool_calls": []any{callRow("c1", "bash", "{}")}}),
		row("tool", map[string]any{"tool_call_id": "c1", "content": "a.txt"}),
	}
	out, stats := Repair(rows)
	roles := make([]string, 0, len(out))
	for _, entry := range out {
		roles = append(roles, entry["role"].(string))
	}
	if strings.Join(roles, ",") != "user,assistant,tool" {
		t.Fatalf("roles = %v", roles)
	}
	if out[1]["tool_calls"] == nil {
		t.Fatalf("tool_calls dropped from the assistant row")
	}
	if stats.MissingResults != 0 || stats.OrphanResults != 0 || stats.DuplicateIDs != 0 {
		t.Fatalf("stats dirty: %+v", stats)
	}
}

func TestMissingResultGetsPlaceholder(t *testing.T) {
	rows := []map[string]any{
		row("user", map[string]any{"content": "go"}),
		row("assistant", map[string]any{"content": nil, "tool_calls": []any{callRow("c2", "lookup", `{}`)}}),
		row("user", map[string]any{"content": "next turn"}),
	}
	out, stats := Repair(rows)
	if stats.MissingResults != 1 {
		t.Fatalf("missing count = %d", stats.MissingResults)
	}
	// The placeholder goes right after the assistant row, before the user.
	if len(out) != 4 {
		t.Fatalf("len = %d, want 4", len(out))
	}
	placeholder := out[2]
	if placeholder["role"] != "tool" || placeholder["tool_call_id"] != "c2" || placeholder["content"] != MissingResult {
		t.Fatalf("placeholder wrong: %+v", placeholder)
	}
	if placeholder["content"] != "(tool result unavailable)" {
		t.Fatalf("placeholder text = %v", placeholder["content"])
	}
}

func TestDuplicateCallIDKeepsTheFirst(t *testing.T) {
	rows := []map[string]any{
		row("assistant", map[string]any{"tool_calls": []any{callRow("c1", "a", "{}"), callRow("c1", "b", "{}")}}),
		row("tool", map[string]any{"tool_call_id": "c1", "content": "ok"}),
	}
	out, stats := Repair(rows)
	if stats.DuplicateIDs != 1 {
		t.Fatalf("duplicate count = %d", stats.DuplicateIDs)
	}
	if len(out) != 2 {
		t.Fatalf("len = %d", len(out))
	}
	calls := out[0]["tool_calls"].([]map[string]any)
	if len(calls) != 1 {
		t.Fatalf("calls kept = %d", len(calls))
	}
	if calls[0]["function"].(map[string]any)["name"] != "a" {
		t.Fatalf("first occurrence not kept: %+v", calls[0])
	}
}

// -- sanitise --------------------------------------------------------------

func TestUnsendableNameIsReplacedNotDropped(t *testing.T) {
	rows := []map[string]any{
		row("assistant", map[string]any{"tool_calls": []any{callRow("c1", "中文工具", "{}")}}),
	}
	touched := SanitiseCallNames(rows)
	if touched != 1 {
		t.Fatalf("touched = %d", touched)
	}
	calls := rows[0]["tool_calls"].([]any)
	name := calls[0].(map[string]any)["function"].(map[string]any)["name"]
	if name != UnsendableName {
		t.Fatalf("name = %v, want %s", name, UnsendableName)
	}
}

func TestLegalNamesStay(t *testing.T) {
	for _, name := range []string{"bash", "read_file", "a-b_c9", strings.Repeat("x", 64)} {
		rows := []map[string]any{
			row("assistant", map[string]any{"tool_calls": []any{callRow("c1", name, "{}")}}),
		}
		if touched := SanitiseCallNames(rows); touched != 0 {
			t.Fatalf("%q touched %d rows", name, touched)
		}
	}
	// 65 chars breaks the {1,64} bound.
	long := strings.Repeat("x", 65)
	rows := []map[string]any{
		row("assistant", map[string]any{"tool_calls": []any{callRow("c1", long, "{}")}}),
	}
	if touched := SanitiseCallNames(rows); touched != 1 {
		t.Fatalf("65-char name not renamed")
	}
}

// -- reasoning backfill ----------------------------------------------------

func TestDeepSeekBackfillReadsTheThreeThinkingShapes(t *testing.T) {
	rows := []map[string]any{
		row("assistant", map[string]any{"content": "x"}),
		row("user", map[string]any{"content": "y"}),
	}
	// Unset thinking: the DeepSeek default is thinking on.
	if touched := BackfillReasoning(rows, "deepseek-chat", nil); touched != 1 {
		t.Fatalf("unset: touched = %d", touched)
	}
	if rows[0]["reasoning_content"] != "" {
		t.Fatalf("placeholder not empty: %v", rows[0]["reasoning_content"])
	}
	rows = []map[string]any{
		row("assistant", map[string]any{"content": "x"}),
	}
	if touched := BackfillReasoning(rows, "deepseek-reasoner", true); touched != 1 {
		t.Fatalf("bare true: touched = %d", touched)
	}
	rows = []map[string]any{
		row("assistant", map[string]any{"content": "x"}),
	}
	if touched := BackfillReasoning(rows, "deepseek-chat", map[string]any{"type": "disabled"}); touched != 0 {
		t.Fatalf("disabled: touched = %d", touched)
	}
	rows = []map[string]any{
		row("assistant", map[string]any{"content": "x"}),
	}
	if touched := BackfillReasoning(rows, "deepseek-chat", map[string]any{"type": "enabled"}); touched != 1 {
		t.Fatalf("enabled: touched = %d", touched)
	}
	// A non-matching model is never touched.
	rows = []map[string]any{
		row("assistant", map[string]any{"content": "x"}),
	}
	if touched := BackfillReasoning(rows, "kimi-k2", nil); touched != 0 {
		t.Fatalf("non-deepseek: touched = %d", touched)
	}
	if wants := WantsReasoningBackfill("DeepSeek-V3", nil); !wants {
		t.Fatalf("case-insensitive prefix failed")
	}
}

func TestExistingReasoningContentIsNeverOverwritten(t *testing.T) {
	rows := []map[string]any{
		row("assistant", map[string]any{"content": "x", "reasoning_content": "real trace"}),
	}
	if touched := BackfillReasoning(rows, "deepseek-chat", nil); touched != 0 {
		t.Fatalf("existing trace replaced")
	}
	if rows[0]["reasoning_content"] != "real trace" {
		t.Fatalf("trace changed: %v", rows[0]["reasoning_content"])
	}
}

// -- guard empty text ------------------------------------------------------

func TestGuardEmptyTextFillsEveryBearing(t *testing.T) {
	rows := []map[string]any{
		row("user", map[string]any{
			"content": []any{map[string]any{"type": "text", "text": ""}},
		}),
		row("user", map[string]any{
			"content": []any{map[string]any{"type": "text", "text": nil}},
		}),
		row("user", map[string]any{
			"content": `[{"type":"text","text":""},{"type":"text","text":"ok"}]`,
		}),
		row("tool", map[string]any{"content": "plain"}),
		row("tool", map[string]any{"content": `not json [`}),
	}
	filled := GuardEmptyText(rows)
	if filled != 3 {
		t.Fatalf("filled = %d, want 3", filled)
	}
	parts := rows[0]["content"].([]any)
	if parts[0].(map[string]any)["text"] != EmptyTextFill {
		t.Fatalf("list part not filled: %+v", parts[0])
	}
	rewritten := rows[2]["content"].(string)
	if !strings.Contains(rewritten, `" "`) || !strings.Contains(rewritten, `"ok"`) {
		t.Fatalf("string part list not rewritten: %s", rewritten)
	}
	if rows[3]["content"] != "plain" || rows[4]["content"] != `not json [` {
		t.Fatalf("non-part rows touched")
	}
}
