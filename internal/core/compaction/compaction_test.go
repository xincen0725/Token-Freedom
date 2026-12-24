package compaction_test

import (
	"os"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/compaction"
)

func summaryNote() string {
	return "## 目标\n把并发修好。\n\n" +
		"## 约束与偏好\n无\n\n" +
		"## 已完成工作\n无\n\n" +
		"## 当前状态\n无\n\n" +
		"## 阻塞项\n无\n\n" +
		"## 关键决策\n无\n\n" +
		"## 待处理的用户请求\n无\n\n" +
		"## 核心上下文与已验证命令\n无"
}

// historyWithUserTurns: bulk, then two real user turns, then a verbatim tail
// of exactly eight messages so the two real turns fall inside the span.
func historyWithUserTurns() []any {
	rows := []any{}
	for index := 0; index < 10; index++ {
		rows = append(rows,
			map[string]any{"role": "user", "content": "填充第" + itoa(index) + "轮" + strings.Repeat("x", 900)},
			map[string]any{"role": "assistant", "content": "收到第" + itoa(index) + "轮" + strings.Repeat("y", 900)},
		)
	}
	rows = append(rows,
		map[string]any{"role": "user", "content": "别动 8800，那是熊总在用的。"},
		map[string]any{"role": "assistant", "content": "明白。"},
		map[string]any{"role": "user", "content": "先把 P1-2 做完，再做 amd key。"},
		map[string]any{"role": "assistant", "content": "好。"},
	)
	for index := 0; index < 4; index++ {
		rows = append(rows,
			map[string]any{"role": "user", "content": "继续第" + itoa(index) + "轮" + strings.Repeat("z", 900)},
			map[string]any{"role": "assistant", "content": "好的第" + itoa(index) + "轮" + strings.Repeat("w", 900)},
		)
	}
	return rows
}

func noteText(t *testing.T, kept []any) string {
	t.Helper()
	for _, row := range kept {
		object, ok := row.(map[string]any)
		if !ok {
			continue
		}
		if content, isString := object["content"].(string); isString && strings.Contains(content, "更早的对话") {
			return content
		}
	}
	t.Fatalf("no handoff note in %d message(s)", len(kept))
	return ""
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	out := ""
	for value > 0 {
		out = string(rune('0'+value%10)) + out
		value /= 10
	}
	return out
}

func TestTheUserTurnsAreReproducedCharacterForCharacter(t *testing.T) {
	rows := historyWithUserTurns()
	kept, info := compaction.SummariseHistory(rows, func([]map[string]any) (string, error) {
		return summaryNote(), nil
	}, compaction.SummariseOptions{BudgetTokens: 1_000, TriggerRatio: 1.0})
	if info["triggered"] != true {
		t.Fatalf("triggered = %v", info["triggered"])
	}
	note := noteText(t, kept)
	if !strings.Contains(note, "别动 8800，那是熊总在用的。") {
		t.Fatalf("user's first turn lost: %s", note)
	}
	if !strings.Contains(note, "先把 P1-2 做完，再做 amd key。") {
		t.Fatalf("user's second turn lost: %s", note)
	}
	if info["verbatim_turns"] != 3 {
		t.Fatalf("verbatim_turns = %v, want 3", info["verbatim_turns"])
	}
	if strings.Index(note, "别动 8800") > strings.Index(note, "先把 P1-2 做完") {
		t.Fatal("quotes out of order: oldest should come first")
	}
}

func TestOnlyTheMostRecentUserTurnsAreQuoted(t *testing.T) {
	rows := []any{}
	for index := 0; index < 20; index++ {
		rows = append(rows, map[string]any{"role": "user", "content": "第" + itoa(index) + "轮" + strings.Repeat("x", 900)})
	}
	rows = append(rows, map[string]any{"role": "assistant", "content": "ok"})
	quotes := compaction.UserTurns(rows, 3)
	if len(quotes) != 3 {
		t.Fatalf("quotes = %d, want 3", len(quotes))
	}
	if !strings.HasPrefix(quotes[0], "第17轮") {
		t.Fatalf("quotes[0] = %q", quotes[0][:12])
	}
	if !strings.HasPrefix(quotes[2], "第19轮") {
		t.Fatalf("quotes[-1] = %q", quotes[2][:12])
	}
}

func TestInjectedContextIsNotQuotedBackAsAUserTurn(t *testing.T) {
	rows := []any{
		map[string]any{"role": "user", "content": `<system-reminder data-role="user-context"># 身份\n我是 Alaric。</system-reminder>`},
		map[string]any{"role": "user", "content": "真正的话"},
	}
	quotes := compaction.UserTurns(rows, 3)
	if len(quotes) != 1 || quotes[0] != "真正的话" {
		t.Fatalf("quotes = %v", quotes)
	}
}

func TestAnAssistantTurnIsNeverQuotedAsTheUser(t *testing.T) {
	rows := []any{
		map[string]any{"role": "user", "content": "用户说的"},
		map[string]any{"role": "assistant", "content": "助手说的"},
	}
	quotes := compaction.UserTurns(rows, 3)
	if len(quotes) != 1 || quotes[0] != "用户说的" {
		t.Fatalf("quotes = %v", quotes)
	}
}

func TestAVeryLongTurnIsCutAndPointsAtTheSnapshot(t *testing.T) {
	rows := []any{map[string]any{"role": "user", "content": "看这个报错：" + strings.Repeat("z", 10_000)}}
	quotes := compaction.UserTurns(rows, 3)
	if len(quotes) != 1 {
		t.Fatalf("quotes = %d", len(quotes))
	}
	if !strings.HasPrefix(quotes[0], "看这个报错：") {
		t.Fatalf("quote = %q", quotes[0][:12])
	}
	if len([]rune(quotes[0])) >= 2_500 {
		t.Fatalf("quote length = %d", len([]rune(quotes[0])))
	}
	if !strings.Contains(quotes[0], "快照路径") {
		t.Fatalf("quote = %q", quotes[0])
	}
}

func TestThreePastedLogsCannotOutgrowTheSummaryTheyAccompany(t *testing.T) {
	rows := []any{}
	for index := 0; index < 3; index++ {
		rows = append(rows, map[string]any{"role": "user", "content": "第" + itoa(index) + "条：" + strings.Repeat("z", 10_000)})
	}
	quotes := compaction.UserTurns(rows, 3)
	total := 0
	for _, text := range quotes {
		total += len([]rune(text))
	}
	if total > compaction.VerbatimTotalChars+200 {
		t.Fatalf("total = %d chars", total)
	}
	if !strings.HasPrefix(quotes[len(quotes)-1], "第2条：") {
		t.Fatalf("newest quote = %q", quotes[len(quotes)-1][:10])
	}
	if len(quotes) > 3 {
		t.Fatalf("quotes = %d", len(quotes))
	}
}

func TestTheNewestInstructionGetsTheBudgetBeforeAnOlderLog(t *testing.T) {
	rows := []any{
		map[string]any{"role": "user", "content": "旧的一大段日志：" + strings.Repeat("z", 2_900)},
		map[string]any{"role": "user", "content": "新的一句话：别动 8800。"},
	}
	quotes := compaction.UserTurns(rows, 3)
	if quotes[len(quotes)-1] != "新的一句话：别动 8800。" {
		t.Fatalf("newest quote = %q", quotes[len(quotes)-1])
	}
	total := 0
	for _, text := range quotes {
		total += len([]rune(text))
	}
	if total > compaction.VerbatimTotalChars+200 {
		t.Fatalf("total = %d", total)
	}
}

func TestTheSnapshotHoldsEveryMessageIncludingTheSummarisedSpan(t *testing.T) {
	rows := historyWithUserTurns()
	dir := t.TempDir()
	kept, info := compaction.SummariseHistory(rows, func([]map[string]any) (string, error) {
		return summaryNote(), nil
	}, compaction.SummariseOptions{BudgetTokens: 1_000, TriggerRatio: 1.0, SnapshotDir: dir})
	if info["triggered"] != true {
		t.Fatalf("triggered = %v", info["triggered"])
	}
	snapshot, _ := info["snapshot"].(string)
	if snapshot == "" {
		t.Fatal("no snapshot path")
	}
	raw, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	body := string(raw)
	users, assistants := 0, 0
	for _, row := range rows {
		object := row.(map[string]any)
		if object["role"] == "user" {
			users++
		}
		if object["role"] == "assistant" {
			assistants++
		}
	}
	if strings.Count(body, "[user]") != users {
		t.Fatalf("snapshot [user] count = %d, want %d", strings.Count(body, "[user]"), users)
	}
	if strings.Count(body, "[assistant]") != assistants {
		t.Fatalf("snapshot [assistant] count = %d, want %d", strings.Count(body, "[assistant]"), assistants)
	}
	if strings.Index(body, "填充第0轮") > strings.Index(body, "填充第9轮") {
		t.Fatal("snapshot out of order")
	}
	if !strings.Contains(body, "别动 8800，那是熊总在用的。") {
		t.Fatal("snapshot lost the user turn")
	}
	if !strings.Contains(noteText(t, kept), snapshot) {
		t.Fatal("note does not point at the snapshot")
	}
}

func TestWithoutASnapshotDirNoPathIsPromised(t *testing.T) {
	rows := historyWithUserTurns()
	kept, info := compaction.SummariseHistory(rows, func([]map[string]any) (string, error) {
		return summaryNote(), nil
	}, compaction.SummariseOptions{BudgetTokens: 1_000, TriggerRatio: 1.0})
	if info["triggered"] != true {
		t.Fatalf("triggered = %v", info["triggered"])
	}
	if _, present := info["snapshot"]; present {
		t.Fatal("snapshot key present without a snapshot dir")
	}
	if strings.Contains(noteText(t, kept), "压缩前的完整历史") {
		t.Fatal("note promises a snapshot that was never written")
	}
}

func TestTheHostHeadingIsNotOneOfTheEightSections(t *testing.T) {
	for _, section := range compaction.Sections {
		if strings.Contains(compaction.HostNoteHeading, section.Label) {
			t.Fatalf("host heading collides with section %q", section.Label)
		}
	}
}

func TestAHistoryWithNoUserTurnStillGetsACleanNote(t *testing.T) {
	rows := []any{map[string]any{"role": "tool", "content": strings.Repeat("x", 2_000), "tool_call_id": "c1"}}
	quotes := compaction.UserTurns(rows, 3)
	if len(quotes) != 0 {
		t.Fatalf("quotes = %v", quotes)
	}
	note := compaction.BuildSummaryMessage("摘要", 100, quotes, "")
	if strings.Contains(note["content"].(string), compaction.HostNoteHeading) {
		t.Fatal("empty host heading added")
	}
}

func TestTheNoteStillRidesInsideTheProtectedEnvelope(t *testing.T) {
	note := compaction.BuildSummaryMessage("摘要", 100, []string{"原话"}, "/tmp/x.history.txt")
	content := note["content"].(string)
	if !strings.HasPrefix(content, compaction.SummaryEnvelopeOpen) {
		t.Fatalf("content = %q", content[:40])
	}
	if !strings.HasSuffix(strings.TrimRight(content, " \t\r\n"), compaction.SummaryEnvelopeClose) {
		t.Fatalf("content tail = %q", content[len(content)-40:])
	}
	if note["role"] != "user" {
		t.Fatalf("role = %v", note["role"])
	}
}

func TestTheSnapshotWriteNeverRaisesOnABadDirectory(t *testing.T) {
	dir := t.TempDir()
	blocker := dir + "/not-a-dir"
	if err := os.WriteFile(blocker, []byte("occupied"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	if got := compaction.WriteHistorySnapshot([]any{map[string]any{"role": "user", "content": "x"}}, blocker+"/sub", ""); got != "" {
		t.Fatalf("snapshot path = %q, want empty on failure", got)
	}
}

func spanFixture() []any {
	return []any{
		map[string]any{"role": "user", "content": "第一条原话"},
		map[string]any{"role": "assistant", "content": "收到"},
		map[string]any{"role": "user", "content": "第二条原话"},
	}
}

func TestTheSpanIsResentUnchangedWhenItFits(t *testing.T) {
	span := spanFixture()
	rows := compaction.SummaryMessages(span, compaction.Transcript(span, 10_000))
	if len(rows) != len(span)+1 {
		t.Fatalf("rows = %d, want %d", len(rows), len(span)+1)
	}
	for index, row := range span {
		object := row.(map[string]any)
		if rows[index]["content"] != object["content"] || rows[index]["role"] != object["role"] {
			t.Fatalf("row %d changed: %v", index, rows[index])
		}
	}
}

func TestTheInstructionComesLastSoTheCachedPrefixCanEndThere(t *testing.T) {
	span := spanFixture()
	rows := compaction.SummaryMessages(span, compaction.Transcript(span, 10_000))
	if rows[len(rows)-1]["role"] != "user" {
		t.Fatalf("last role = %v", rows[len(rows)-1]["role"])
	}
	if !strings.Contains(rows[len(rows)-1]["content"].(string), compaction.Prompt) {
		t.Fatal("instruction missing from the last row")
	}
	if len(rows) != len(span)+1 {
		t.Fatalf("rows = %d", len(rows))
	}
}

func TestTheInstructionIsNeverPrepended(t *testing.T) {
	span := spanFixture()
	rows := compaction.SummaryMessages(span, compaction.Transcript(span, 10_000))
	first := span[0].(map[string]any)
	if rows[0]["content"] != first["content"] {
		t.Fatalf("first row changed: %v", rows[0])
	}
	if strings.Contains(rows[0]["content"].(string), compaction.Prompt) {
		t.Fatal("instruction prepended")
	}
}

func TestAToolCallSurvivesTheTripToTheSummariser(t *testing.T) {
	span := []any{map[string]any{
		"role": "tool", "content": "文件内容", "tool_call_id": "call_1", "name": "read_file",
	}}
	rows := compaction.SummaryMessages(span, compaction.Transcript(span, 10_000))
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2 (verbatim tool row + instruction)", len(rows))
	}
	if rows[0]["tool_call_id"] != "call_1" || rows[0]["name"] != "read_file" || rows[0]["role"] != "tool" {
		t.Fatalf("tool row lost fields: %v", rows[0])
	}
}

func TestAnAssistantTurnKeepsItsToolCalls(t *testing.T) {
	calls := []any{map[string]any{
		"id": "call_1", "type": "function",
		"function": map[string]any{"name": "read_file"},
	}}
	span := []any{map[string]any{"role": "assistant", "content": "", "tool_calls": calls}}
	rows := compaction.SummaryMessages(span, compaction.Transcript(span, 10_000))
	if len(rows) != 2 {
		t.Fatalf("rows = %d", len(rows))
	}
	keptCalls, _ := rows[0]["tool_calls"].([]any)
	if len(keptCalls) != 1 {
		t.Fatalf("tool_calls = %v", rows[0]["tool_calls"])
	}
}

func TestAnOversizedSpanFallsBackToTheRenderedTranscript(t *testing.T) {
	span := []any{map[string]any{"role": "user", "content": strings.Repeat("x", compaction.MaxInputChars+1)}}
	transcript := compaction.Transcript(span, compaction.MaxInputChars)
	rows := compaction.SummaryMessages(span, transcript)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if !strings.HasSuffix(rows[0]["content"].(string), compaction.Prompt) {
		t.Fatal("rendered transcript does not end with the prompt")
	}
}

func TestARowThatWouldBeTrimmedForcesTheRenderedShape(t *testing.T) {
	span := []any{map[string]any{"role": "user", "content": strings.Repeat("y", compaction.MaxInputMsgChars+1)}}
	transcript := compaction.Transcript(span, compaction.MaxInputChars)
	rows := compaction.SummaryMessages(span, transcript)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
}

func TestANonDictRowForcesTheRenderedShape(t *testing.T) {
	span := []any{map[string]any{"role": "user", "content": "原话"}, "not-a-dict"}
	rows := compaction.SummaryMessages(span, "原话\n\nnot-a-dict")
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
}

func TestManyMerelyLongRowsStillFallBack(t *testing.T) {
	perRow := compaction.MaxInputMsgChars - 100
	count := compaction.MaxInputChars/perRow + 2
	span := []any{}
	for index := 0; index < count; index++ {
		span = append(span, map[string]any{"role": "user", "content": strings.Repeat("w", perRow)})
	}
	transcript := compaction.Transcript(span, compaction.MaxInputChars)
	rows := compaction.SummaryMessages(span, transcript)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1 (sent an over-budget span verbatim)", len(rows))
	}
	if !strings.HasSuffix(rows[0]["content"].(string), compaction.Prompt) {
		t.Fatal("rendered shape missing prompt tail")
	}
}
