package compaction_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/compaction"
)

// toolHeavy builds a transcript whose every turn is a call plus its result.
func toolHeavy(rounds int) []any {
	rows := []any{
		map[string]any{"role": "system", "content": "sys"},
		map[string]any{"role": "user", "content": "start"},
	}
	for i := 0; i < rounds; i++ {
		rows = append(rows,
			map[string]any{
				"role": "assistant", "content": nil,
				"tool_calls": []any{map[string]any{
					"id": fmt.Sprintf("c%d", i), "type": "function",
					"function": map[string]any{"name": "bash", "arguments": "{}"},
				}},
			},
			map[string]any{"role": "tool", "tool_call_id": fmt.Sprintf("c%d", i), "content": fmt.Sprintf("r%d", i)},
			map[string]any{"role": "user", "content": fmt.Sprintf("u%d", i)},
		)
	}
	return rows
}

// orphans are tool ids answered in the tail whose call went into the span.
func orphans(span, tail []any) map[string]bool {
	tailIDs := map[string]bool{}
	for _, row := range tail {
		object, ok := row.(map[string]any)
		if !ok || object["role"] != "tool" {
			continue
		}
		if id, ok := object["tool_call_id"].(string); ok && id != "" {
			tailIDs[id] = true
		}
	}
	spanIDs := map[string]bool{}
	for _, row := range span {
		object, ok := row.(map[string]any)
		if !ok {
			continue
		}
		calls, _ := object["tool_calls"].([]any)
		for _, call := range calls {
			entry, _ := call.(map[string]any)
			if entry == nil {
				continue
			}
			if id, ok := entry["id"].(string); ok && id != "" {
				spanIDs[id] = true
			}
		}
	}
	out := map[string]bool{}
	for id := range tailIDs {
		if spanIDs[id] {
			out[id] = true
		}
	}
	return out
}

func TestEveryKeepLastAvoidsOrphaningAResult(t *testing.T) {
	messages := toolHeavy(6)
	for keep := 1; keep < len(messages)+2; keep++ {
		_, span, tail := compaction.SplitProtected(messages, keep)
		if bad := orphans(span, tail); len(bad) != 0 {
			t.Fatalf("keep_last=%d left an orphan tool result in the tail: %v", keep, bad)
		}
	}
}

func TestTailNeverStartsWithAToolRow(t *testing.T) {
	messages := toolHeavy(6)
	for keep := 1; keep < len(messages)+2; keep++ {
		_, _, tail := compaction.SplitProtected(messages, keep)
		if len(tail) == 0 {
			continue
		}
		if object, ok := tail[0].(map[string]any); ok && object["role"] == "tool" {
			t.Fatalf("keep_last=%d starts the tail on a tool row", keep)
		}
	}
}

func TestNoContentIsLostByMovingTheBoundary(t *testing.T) {
	messages := toolHeavy(6)
	for keep := 1; keep < len(messages)+2; keep++ {
		head, span, tail := compaction.SplitProtected(messages, keep)
		rebuilt := append(append(append([]any{}, head...), span...), tail...)
		if len(rebuilt) != len(messages) {
			t.Fatalf("keep_last=%d row count = %d, want %d", keep, len(rebuilt), len(messages))
		}
		for index := range messages {
			object, ok := messages[index].(map[string]any)
			other, okOther := rebuilt[index].(map[string]any)
			if !ok || !okOther || object["role"] != other["role"] || object["content"] != other["content"] {
				t.Fatalf("keep_last=%d row %d changed", keep, index)
			}
		}
	}
}

func TestATranscriptWithoutToolsStillSplitsOnCount(t *testing.T) {
	messages := []any{map[string]any{"role": "system", "content": "s"}}
	for i := 0; i < 20; i++ {
		role := "user"
		if i%2 != 0 {
			role = "assistant"
		}
		messages = append(messages, map[string]any{"role": role, "content": fmt.Sprintf("m%d", i)})
	}
	head, span, tail := compaction.SplitProtected(messages, 8)
	if len(head) != 1 || len(tail) != 8 {
		t.Fatalf("head=%d tail=%d, want 1/8", len(head), len(tail))
	}
	if len(span) != len(messages)-len(head)-len(tail) {
		t.Fatalf("span = %d", len(span))
	}
}

// A summary longer than what it replaced is a net loss: the history comes back
// unchanged and the reason says no_gain.
func TestASummaryWithNoGainLeavesTheHistoryAlone(t *testing.T) {
	rows := []any{}
	for index := 0; index < 12; index++ {
		rows = append(rows, map[string]any{"role": "user", "content": "短" + itoa(index)})
	}
	kept, info := compaction.SummariseHistory(rows, func([]map[string]any) (string, error) {
		return strings.Repeat("长摘要", 5_000), nil
	}, compaction.SummariseOptions{BudgetTokens: 1, TriggerRatio: 1.0})
	if info["triggered"] != false || info["reason"] != "no_gain" {
		t.Fatalf("info = %v", info)
	}
	if len(kept) != len(rows) {
		t.Fatalf("history changed on no_gain: %d vs %d", len(kept), len(rows))
	}
}

// A failed summariser leaves the history unchanged (the operator's choice: a
// summary that could not be produced must not silently become a truncation).
func TestAFailedSummariserReturnsTheHistoryUnchanged(t *testing.T) {
	rows := historyWithUserTurns()
	kept, info := compaction.SummariseHistory(rows, func([]map[string]any) (string, error) {
		return "", fmt.Errorf("boom")
	}, compaction.SummariseOptions{BudgetTokens: 1_000, TriggerRatio: 1.0})
	if info["triggered"] != false {
		t.Fatalf("triggered = %v", info["triggered"])
	}
	reason, _ := info["reason"].(string)
	if !strings.HasPrefix(reason, "ask_failed:") {
		t.Fatalf("reason = %q", reason)
	}
	if len(kept) != len(rows) {
		t.Fatalf("history changed: %d vs %d", len(kept), len(rows))
	}
}

// Below the trigger the history passes through untouched with below_trigger.
func TestBelowTheTriggerTheHistoryPassesThrough(t *testing.T) {
	rows := []any{map[string]any{"role": "user", "content": "hi"}}
	kept, info := compaction.SummariseHistory(rows, func([]map[string]any) (string, error) {
		t.Fatal("summariser must not be called below the trigger")
		return "", nil
	}, compaction.SummariseOptions{BudgetTokens: 12_000, TriggerRatio: 1.0})
	if info["reason"] != "below_trigger" {
		t.Fatalf("reason = %v", info["reason"])
	}
	if len(kept) != 1 {
		t.Fatalf("kept = %d", len(kept))
	}
}

// SummariseHistory keeps the protected head, replaces the span with exactly
// one note, and keeps the verbatim tail.
func TestSummariseHistoryReplacesTheSpanWithOneNote(t *testing.T) {
	rows := historyWithUserTurns()
	kept, info := compaction.SummariseHistory(rows, func(askRows []map[string]any) (string, error) {
		last := askRows[len(askRows)-1]
		if last["role"] != "user" || !strings.Contains(last["content"].(string), compaction.Prompt) {
			t.Fatalf("summariser instruction not last: %v", last)
		}
		return summaryNote(), nil
	}, compaction.SummariseOptions{BudgetTokens: 1_000, TriggerRatio: 1.0})
	if info["triggered"] != true || info["reason"] != "ok" {
		t.Fatalf("info = %v", info)
	}
	notes := 0
	for _, row := range kept {
		object := row.(map[string]any)
		if content, ok := object["content"].(string); ok && strings.Contains(content, "更早的对话") {
			notes++
			if object["role"] != "user" {
				t.Fatalf("note role = %v", object["role"])
			}
		}
	}
	if notes != 1 {
		t.Fatalf("notes = %d, want 1", notes)
	}
	if len(kept) < 9 {
		t.Fatalf("tail lost: kept %d rows", len(kept))
	}
	// The newest eight rows are kept byte for byte.
	for index := 1; index <= 8; index++ {
		got := kept[len(kept)-index].(map[string]any)
		want := rows[len(rows)-index].(map[string]any)
		if got["content"] != want["content"] {
			t.Fatalf("tail row -%d changed", index)
		}
	}
	if info["sections_found"] != 8 {
		t.Fatalf("sections_found = %v, want 8", info["sections_found"])
	}
}

func TestSectionNamesFoundCountsTheEightLabels(t *testing.T) {
	if got := compaction.SectionNamesFound(summaryNote()); got != 8 {
		t.Fatalf("sections = %d, want 8", got)
	}
	if got := compaction.SectionNamesFound("自由格式的摘要，没有任何板块。"); got != 0 {
		t.Fatalf("sections = %d, want 0", got)
	}
	if got := compaction.SectionNamesFound("## 目标\n修好\n\n### 关键决策\n选 A"); got != 2 {
		t.Fatalf("sections = %d, want 2", got)
	}
}

func TestAnOversizedSummaryIsTruncated(t *testing.T) {
	rows := historyWithUserTurns()
	kept, info := compaction.SummariseHistory(rows, func([]map[string]any) (string, error) {
		return "## 目标\n" + strings.Repeat("长", compaction.MaxSummaryChars), nil
	}, compaction.SummariseOptions{BudgetTokens: 1_000, TriggerRatio: 1.0})
	_ = kept
	if info["summary_truncated"] != true {
		t.Fatalf("summary_truncated = %v", info["summary_truncated"])
	}
	// The truncation marker is appended after the cut, so the reported count is
	// the cap plus the marker in runes (legacy counts len(summary) after the cut).
	markerRunes := len([]rune("\n…[交接单已截断]"))
	if got, _ := info["summary_chars"].(int); got != compaction.MaxSummaryChars+markerRunes {
		t.Fatalf("summary_chars = %v, want cap + marker (%d)", info["summary_chars"], compaction.MaxSummaryChars+markerRunes)
	}
}
