package loopguard

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func callMessage(callID, name, arguments string) contracts.Message {
	return contracts.Message{
		Role: contracts.RoleAssistant,
		ToolCalls: []contracts.ToolCall{{
			ID: callID, Type: "function",
			Function: contracts.FunctionCall{Name: name, Arguments: arguments},
		}},
	}
}

func resultMessage(callID, content string) contracts.Message {
	return contracts.Message{Role: contracts.RoleTool, Content: &content, ToolCallID: callID}
}

type roundInput struct{ name, arguments, result string }

func roundsOf(pairs []roundInput) []contracts.Message {
	text := "审查这个项目并写报告"
	out := []contracts.Message{{Role: contracts.RoleUser, Content: &text}}
	for index, pair := range pairs {
		callID := "call_" + string(rune('0'+index))
		out = append(out, callMessage(callID, pair.name, pair.arguments), resultMessage(callID, pair.result))
	}
	return out
}

func repeatRounds(pair roundInput, times int) []contracts.Message {
	pairs := make([]roundInput, times)
	for index := range pairs {
		pairs[index] = pair
	}
	return roundsOf(pairs)
}

func inspectDefault(messages []contracts.Message) Verdict {
	return Inspect(messages, DefaultWindow, DefaultRepeat, DefaultExempt)
}

func requestWith(messages []contracts.Message) contracts.CanonicalRequest {
	return contracts.CanonicalRequest{Model: "zai-glm-5-3-flash-vibe-free", Messages: messages}
}

func TestThreeIdenticalRoundsInWindowAreDetected(t *testing.T) {
	messages := roundsOf([]roundInput{
		{"read", `{"file_path":"a.ts"}`, "alpha"},
		{"read", `{"file_path":"b.ts"}`, "beta"},
		{"read", `{"file_path":"c.ts"}`, "gamma"},
		{"read", `{"file_path":"a.ts"}`, "alpha"},
		{"read", `{"file_path":"b.ts"}`, "beta"},
		{"read", `{"file_path":"a.ts"}`, "alpha"},
	})
	verdict := inspectDefault(messages)
	if !verdict.Detected() || verdict.Kind != "soft" || verdict.Tool != "read" || verdict.Count != 3 {
		t.Fatalf("verdict = %+v", verdict)
	}
	if verdict.Window != 20 {
		t.Fatalf("window = %d, want 20", verdict.Window)
	}
}

func TestRotationWithoutThirdHitIsNotDetected(t *testing.T) {
	messages := roundsOf([]roundInput{
		{"read", `{"file_path":"a.ts"}`, "alpha"},
		{"read", `{"file_path":"b.ts"}`, "beta"},
		{"read", `{"file_path":"c.ts"}`, "gamma"},
		{"read", `{"file_path":"a.ts"}`, "alpha"},
		{"read", `{"file_path":"b.ts"}`, "beta"},
	})
	if inspectDefault(messages).Detected() {
		t.Fatal("two hits must not trigger the guard")
	}
}

func TestSameCallWithDifferentResultIsNotALoop(t *testing.T) {
	messages := roundsOf([]roundInput{
		{"read", `{"file_path":"a.ts"}`, "v1"},
		{"read", `{"file_path":"a.ts"}`, "v2"},
		{"read", `{"file_path":"a.ts"}`, "v3"},
	})
	if inspectDefault(messages).Detected() {
		t.Fatal("changed result must not count as a repeat")
	}
}

func TestArgumentKeyOrderDoesNotMatter(t *testing.T) {
	messages := roundsOf([]roundInput{
		{"grep", `{"pattern":"x","path":"src"}`, "found 3"},
		{"grep", `{"path":"src","pattern":"x"}`, "found 3"},
		{"grep", `{"pattern":"x", "path":"src"}`, "found 3"},
	})
	if !inspectDefault(messages).Detected() {
		t.Fatal("key order/whitespace must not hide a repeat")
	}
}

func TestFailuresAreNotCountedAsALoop(t *testing.T) {
	messages := repeatRounds(roundInput{"shell", `{"command":"npm test"}`, "Error: boom\nExit Code: 1\n"}, 5)
	if inspectDefault(messages).Detected() {
		t.Fatal("failing commands are legitimate retries")
	}
}

func TestWaitAndPollToolsAreExempt(t *testing.T) {
	if inspectDefault(repeatRounds(roundInput{"wait_agent", `{"timeout_ms":600000}`, "no change"}, 6)).Detected() {
		t.Fatal("wait_agent must be exempt")
	}
	if inspectDefault(repeatRounds(roundInput{"Wait_Agent", "{}", "still waiting"}, 6)).Detected() {
		t.Fatal("Wait_Agent must be exempt case-insensitively")
	}
}

func TestLoopBeforeLastUserMessageIsForgotten(t *testing.T) {
	old := repeatRounds(roundInput{"read", `{"file_path":"a.ts"}`, "alpha"}, 4)
	turn := "换个任务"
	messages := append([]contracts.Message{}, old...)
	messages = append(messages, contracts.Message{Role: contracts.RoleUser, Content: &turn})
	messages = append(messages, roundsOf([]roundInput{{"read", `{"file_path":"a.ts"}`, "alpha"}})...)
	if inspectDefault(messages).Detected() {
		t.Fatal("history before the last user turn must be ignored")
	}
}

func TestDoubledThresholdTurnsTheNudgeFirm(t *testing.T) {
	verdict := inspectDefault(repeatRounds(roundInput{"read", `{"file_path":"a.ts"}`, "alpha"}, 6))
	if verdict.Kind != "hard" || verdict.Count != 6 {
		t.Fatalf("verdict = %+v", verdict)
	}
}

func TestZeroWindowOrRepeatDisablesJudgement(t *testing.T) {
	messages := repeatRounds(roundInput{"read", `{"file_path":"a.ts"}`, "alpha"}, 6)
	if Inspect(messages, 0, DefaultRepeat, DefaultExempt).Detected() {
		t.Fatal("window 0 must disable")
	}
	if Inspect(messages, DefaultWindow, 0, DefaultExempt).Detected() {
		t.Fatal("repeat 0 must disable")
	}
}

func TestNudgeAppendedToLastToolResultOnly(t *testing.T) {
	messages := repeatRounds(roundInput{"read", `{"file_path":"a.ts"}`, "alpha"}, 3)
	originalLast := *messages[len(messages)-1].Content
	updated, verdict := Apply(requestWith(messages), DefaultWindow, DefaultRepeat, DefaultExempt)
	if !verdict.Detected() {
		t.Fatal("expected verdict")
	}
	last := updated.Messages[len(updated.Messages)-1]
	if last.Role != contracts.RoleTool || !strings.HasPrefix(last.Text(), originalLast) || !strings.Contains(last.Text(), Marker) {
		t.Fatalf("last message = %q", last.Text())
	}
	if updated.Messages[2].Text() != "alpha" || updated.Messages[4].Text() != "alpha" {
		t.Fatal("earlier results were rewritten")
	}
	if messages[len(messages)-1].Text() != originalLast {
		t.Fatal("input request was mutated")
	}
}

func TestSecondPassDoesNotAppendSecondCopy(t *testing.T) {
	messages := repeatRounds(roundInput{"read", `{"file_path":"a.ts"}`, "alpha"}, 3)
	once, _ := Apply(requestWith(messages), DefaultWindow, DefaultRepeat, DefaultExempt)
	if got := strings.Count(once.Messages[len(once.Messages)-1].Text(), Marker); got != 3 {
		t.Fatalf("marker count after first pass = %d, want 3", got)
	}
	twice, verdict := Apply(once, DefaultWindow, DefaultRepeat, DefaultExempt)
	if verdict.Detected() {
		t.Fatalf("second pass verdict = %+v", verdict)
	}
	if strings.Count(twice.Messages[len(twice.Messages)-1].Text(), Marker) != 3 {
		t.Fatal("second pass appended another copy")
	}
	if &twice.Messages[0] != &once.Messages[0] {
		t.Fatal("second pass must return the request untouched")
	}
}

func TestNothingAppendedWhenLastMessageIsNotToolResult(t *testing.T) {
	messages := repeatRounds(roundInput{"read", `{"file_path":"a.ts"}`, "alpha"}, 3)
	text := "继续核对"
	messages = append(messages, contracts.Message{Role: contracts.RoleAssistant, Content: &text})
	request := requestWith(messages)
	updated, verdict := Apply(request, DefaultWindow, DefaultRepeat, DefaultExempt)
	if !verdict.Detected() {
		t.Fatal("verdict must still report the loop")
	}
	if updated.Messages[len(updated.Messages)-1].Text() != text {
		t.Fatalf("last message rewritten: %q", updated.Messages[len(updated.Messages)-1].Text())
	}
	if &updated.Messages[0] != &request.Messages[0] {
		t.Fatal("request must be returned untouched")
	}
}

func TestHardNudgeSaysSo(t *testing.T) {
	messages := repeatRounds(roundInput{"read", `{"file_path":"a.ts"}`, "alpha"}, 6)
	updated, verdict := Apply(requestWith(messages), DefaultWindow, DefaultRepeat, DefaultExempt)
	if verdict.Kind != "hard" {
		t.Fatalf("verdict = %+v", verdict)
	}
	if !strings.Contains(updated.Messages[len(updated.Messages)-1].Text(), "继续重复只会消耗上下文") {
		t.Fatalf("hard nudge missing: %q", updated.Messages[len(updated.Messages)-1].Text())
	}
}

func TestNudgeNamesToolCountAndWindow(t *testing.T) {
	messages := repeatRounds(roundInput{"grep", `{"pattern":"localStorage"}`, "Found 42 matches"}, 3)
	updated, _ := Apply(requestWith(messages), DefaultWindow, DefaultRepeat, DefaultExempt)
	text := updated.Messages[len(updated.Messages)-1].Text()
	for _, want := range []string{"grep", "3", "20"} {
		if !strings.Contains(text, want) {
			t.Fatalf("nudge missing %q: %s", want, text)
		}
	}
}

func TestNudgeTextMatchesLegacyOracle(t *testing.T) {
	softExpected := "[gateway loop guard] 这个工具调用（read）及其结果在最近 20 次调用中已出现 3 次，内容完全相同。\n" +
		"[gateway loop guard] 不要再次调用它：证据已经在上面的上下文里，请直接用它推进任务（修改文件、运行命令、给出结论）。\n" +
		"[gateway loop guard] 如果确实需要新信息，请换一个文件、换一个范围或换一个工具；如果这是刻意轮询，请说明在等什么、间隔多久。"
	hardExpected := strings.Replace(softExpected, "已出现 3 次", "已出现 6 次", 1) + "\n" +
		"[gateway loop guard] 重复次数已达到 6（阈值 6）：继续重复只会消耗上下文，不会带来新信息。"

	softVerdict := Verdict{Kind: "soft", Tool: "read", Count: 3, Window: 20}
	if got := text(softVerdict, 3); got != softExpected {
		t.Fatalf("soft text mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, softExpected)
	}
	hardVerdict := Verdict{Kind: "hard", Tool: "read", Count: 6, Window: 20}
	if got := text(hardVerdict, 3); got != hardExpected {
		t.Fatalf("hard text mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, hardExpected)
	}
	unknownTool := Verdict{Kind: "soft", Count: 3, Window: 20}
	if !strings.Contains(text(unknownTool, 3), "（tool）") {
		t.Fatal("missing tool placeholder")
	}
}

func TestFailureReceiptDetectionMatchesLegacyOracle(t *testing.T) {
	cases := []struct {
		content string
		want    bool
	}{
		{"Exit Code: 1\n", true},
		{"Exit Code: 0\n", false},
		{"Stderr: (empty)\n", false},
		{"Stderr: (empty) x\n", false},
		{"Stderr:  boom\n", true},
		{"Stderr:boom\n", false},
		{"Traceback (most recent call last):\n", true},
		{"Error: x\n", true},
		{"Error:  x\n", false},
		{"ERROR: x", true},
		{"Exception: x", true},
		{"FATAL:x", false},
		{"  Error: x", false},
		{"all good\nExit Code: 12\n", true},
		{"Exit Code: 1x\n", false},
		{"Exception: \n", false},
	}
	for _, item := range cases {
		if got := looksLikeFailure(item.content); got != item.want {
			t.Errorf("looksLikeFailure(%q) = %v, want %v", item.content, got, item.want)
		}
	}
}
