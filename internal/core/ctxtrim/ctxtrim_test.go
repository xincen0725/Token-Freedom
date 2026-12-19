package ctxtrim

import (
	"strings"
	"testing"
)

func TestEstimateTextMatchesPublishedRatio(t *testing.T) {
	cases := map[string]int{
		"":                      0,
		"hello world 123":       5, // 15 chars * 0.3 = 4.5 -> ceil 5
		"你好世界":                  3, // 4 cjk * 0.6 = 2.4 -> ceil 3
		"The 快速 brown 狐狸 jumps": 8, // 16 other*0.3 + 4 cjk*0.6 = 7.2 -> ceil 8
	}
	for input, want := range cases {
		if got := EstimateText(input); got != want {
			t.Errorf("EstimateText(%q) = %d, want %d", input, got, want)
		}
	}
	if got := EstimateText(nil); got != 0 {
		t.Errorf("EstimateText(nil) = %d, want 0", got)
	}
	if got := EstimateText(12345); got != 2 { // "12345" -> 5*0.3=1.5 -> 2
		t.Errorf("EstimateText(int) = %d, want 2", got)
	}
}

func TestEstimateMessagesCountsShapes(t *testing.T) {
	if got := EstimateMessages(nil); got != 0 {
		t.Errorf("empty = %d, want 0", got)
	}
	single := []map[string]any{{"role": "user", "content": "hi"}}
	want := 4 + EstimateText("user") + EstimateText("hi")
	if got := EstimateMessages(single); got != want {
		t.Errorf("single = %d, want %d", got, want)
	}
	cjk := []map[string]any{{"role": "user", "content": "你好"}}
	want = 4 + EstimateText("user") + EstimateText("你好")
	if got := EstimateMessages(cjk); got != want {
		t.Errorf("cjk = %d, want %d", got, want)
	}
	withImage := []map[string]any{{"role": "assistant", "content": []any{
		map[string]any{"type": "text", "text": "a"},
		map[string]any{"type": "image_url", "image_url": map[string]any{"url": "x"}},
	}}}
	// 4 (overhead) + 3 ("assistant"*0.3) + 2 ("text") + 1 ("a") + 1500 (image).
	want = 4 + 3 + 2 + 1 + imageTokens
	if got := EstimateMessages(withImage); got != want {
		t.Errorf("image = %d, want %d", got, want)
	}
	withCalls := []map[string]any{{"role": "assistant", "tool_calls": []any{
		map[string]any{"function": map[string]any{"name": "lookup", "arguments": `{"q":1}`}},
	}}}
	want = 4 + EstimateText("assistant") + EstimateText("lookup") + EstimateText(`{"q":1}`) + msgOverhead
	if got := EstimateMessages(withCalls); got != want {
		t.Errorf("tool_calls = %d, want %d", got, want)
	}
}

func TestCapTextTruncatesAndMarks(t *testing.T) {
	text := strings.Repeat("x", 100)
	capped, changed := CapText(text, 1200)
	if changed || capped != text {
		t.Fatalf("short text touched: changed=%v", changed)
	}
	capped, changed = CapText(text, 40)
	if !changed {
		t.Fatalf("long text not cut")
	}
	if !strings.Contains(capped, "已压缩") || !strings.Contains(capped, "原文 100 字符") {
		t.Fatalf("marker missing: %q", capped)
	}
}

func TestCapTextCutsOnCharacterBoundaries(t *testing.T) {
	// The marker carries CJK; the cut must land on rune boundaries.
	text := strings.Repeat("你好", 1000)
	capped, changed := CapText(text, 60)
	if !changed {
		t.Fatalf("long cjk text not cut")
	}
	marker := strings.ReplaceAll(Marker, "%d", "2000")
	keep := 60 - len([]rune(marker))
	if string([]rune(capped)[:keep]) != string([]rune(text)[:keep]) {
		t.Fatalf("kept prefix wrong")
	}
}

func TestCompressPassProtectsRolesAndWindow(t *testing.T) {
	content := strings.Repeat("x", 2000)
	messages := []map[string]any{
		{"role": "system", "content": content},
		{"role": "user", "content": content},
		{"role": "developer", "content": content},
		{"role": "user", "content": content},
	}
	// protected_from=3: the last (index 3) is protected; the first three
	// are protected by role except index 1.
	out, changed, compressed := CompressPass(messages, 3, 100)
	if !changed || compressed != 1 {
		t.Fatalf("changed=%v compressed=%d, want one user row compressed", changed, compressed)
	}
	if out[1] == nil || Str(out[1]["content"]) == Str(messages[1]["content"]) {
		t.Fatalf("index 1 must be a clone with new content, not the original")
	}
	for _, index := range []int{0, 2, 3} {
		if Str(out[index]["content"]) != Str(messages[index]["content"]) {
			t.Fatalf("row %d not passed through identically", index)
		}
	}
}

func TestCompressPassProtectsInstructionCarriers(t *testing.T) {
	instruction := ` 和 <system-reminder data-role="user-context">身份文件</system-reminder> 尾巴 ` + strings.Repeat("y", 2000)
	messages := []map[string]any{
		{"role": "user", "content": instruction},
		{"role": "user", "content": strings.Repeat("z", 2000)},
	}
	// No verbatim window: both rows are in scope, but the marker saves row 0.
	out, changed, compressed := CompressPass(messages, 2, 100)
	if !changed || compressed != 1 {
		t.Fatalf("changed=%v compressed=%d", changed, compressed)
	}
	if Str(out[0]["content"]) != Str(messages[0]["content"]) {
		t.Fatalf("instruction carrier was touched")
	}
}

func TestCompressPassLeavesNonStringContent(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": []any{map[string]any{"type": "text", "text": "x"}}},
		{"role": "user", "content": strings.Repeat("w", 500)},
	}
	_, changed, compressed := CompressPass(messages, 2, 100)
	if !changed || compressed != 1 {
		t.Fatalf("changed=%v compressed=%d", changed, compressed)
	}
}

func TestCompressHistoryEmptyAndBelowTrigger(t *testing.T) {
	out, stats := CompressHistory(nil, 12000, KeepLast, PerMsgChars, TriggerRatio)
	if len(out) != 0 {
		t.Fatalf("empty returned %d rows", len(out))
	}
	if triggered, _ := stats["triggered"].(bool); triggered {
		t.Fatalf("empty triggered")
	}
	short := []map[string]any{{"role": "user", "content": "hi"}}
	out, stats = CompressHistory(short, 12000, KeepLast, PerMsgChars, TriggerRatio)
	if len(out) != 1 || Str(out[0]["content"]) != Str(short[0]["content"]) {
		t.Fatalf("below-trigger history changed")
	}
	if triggered, _ := stats["triggered"].(bool); triggered {
		t.Fatalf("below-trigger triggered")
	}
}

func TestCompressHistoryTightensUntilBudgetMet(t *testing.T) {
	messages := make([]map[string]any, 0, 30)
	for index := 0; index < 30; index++ {
		messages = append(messages, map[string]any{"role": "user", "content": strings.Repeat("x", 4000)})
	}
	out, stats := CompressHistory(messages, 12000, KeepLast, PerMsgChars, 1.0)
	if len(out) != 30 {
		t.Fatalf("compress dropped rows: %d", len(out))
	}
	triggered, _ := stats["triggered"].(bool)
	if !triggered {
		t.Fatalf("not triggered")
	}
	after, _ := stats["after_tokens_est"].(int)
	if after > 12000 {
		t.Fatalf("budget not met: after=%d", after)
	}
	// The last 8 stay verbatim.
	for index := len(out) - 8; index < len(out); index++ {
		if out[index] == nil || !strings.HasPrefix(Str(out[index]["content"]), "x") {
			t.Fatalf("recent window not verbatim at %d", index)
		}
		if index >= len(out)-8 {
			if capped := Str(out[index]["content"]); capped != messages[index]["content"] {
				t.Fatalf("recent row %d changed: len %d", index, len(capped))
			}
		}
	}
}

func TestCompressHistoryKeepsPairingRoles(t *testing.T) {
	messages := []map[string]any{
		{"role": "user", "content": strings.Repeat("u", 3000)},
		{"role": "assistant", "content": strings.Repeat("a", 3000)},
		{"role": "tool", "content": strings.Repeat("t", 3000)},
		{"role": "user", "content": "tail"},
	}
	// KeepLast=8 with only 4 rows keeps everything verbatim (legacy window
	// arithmetic: cut = max(0, len-keep)); a 2-row tail leaves the old pair
	// compressible and the recent pair verbatim.
	out, stats := CompressHistory(messages, 2000, 2, PerMsgChars, 1.0)
	if len(out) != 4 {
		t.Fatalf("dropped rows: %d", len(out))
	}
	if triggered, _ := stats["triggered"].(bool); !triggered {
		t.Fatalf("not triggered")
	}
	// The compacted rows keep their roles and order: pairing survives.
	for index := range out {
		if Str(out[index]["role"]) != Str(messages[index]["role"]) {
			t.Fatalf("row %d role changed: %q", index, Str(out[index]["role"]))
		}
	}
}

func Str(value any) string {
	text, _ := value.(string)
	return text
}
