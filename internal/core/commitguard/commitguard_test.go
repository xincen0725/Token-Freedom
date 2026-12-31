package commitguard

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func textEvent(delta string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &delta}
}

func toolCallEvent() contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeToolCallDelta, ToolCall: &contracts.ToolCallDelta{Index: 0, ArgumentsDelta: "{}"}}
}

func observeText(guard *StreamGuard, text string) {
	for index := 0; index < len(text); index += 4 {
		end := index + 4
		if end > len(text) {
			end = len(text)
		}
		guard.Observe(textEvent(text[index:end]))
	}
}

func TestChineseCommitmentsAreCaught(t *testing.T) {
	for _, text := range []string{
		"我已只读核对完成，现在写成正式任务单并投递。",
		"好的，我继续完成测试、格式化和完整门禁。",
		"现在去做。",
		"接下来我开始执行重构。",
	} {
		if !LooksLikeUncommitted(text) {
			t.Errorf("missed commitment: %q", text)
		}
	}
}

func TestEnglishCommitmentsAreCaught(t *testing.T) {
	for _, text := range []string{
		"Let me now run the tests.",
		"I will proceed to implement the fix.",
		"I'll create the file now.",
	} {
		if !LooksLikeUncommitted(text) {
			t.Errorf("missed commitment: %q", text)
		}
	}
}

func TestCompletedReportsAreNotCaught(t *testing.T) {
	for _, text := range []string{
		"已完成全部修改并通过测试。",
		"I've completed the implementation.",
		"文件已执行完毕。",
	} {
		if LooksLikeUncommitted(text) {
			t.Errorf("completed report flagged: %q", text)
		}
	}
}

func TestOffersAwaitingConfirmationAreNotCaught(t *testing.T) {
	for _, text := range []string{
		"文件已执行完毕，等你确认后我再继续。",
		"Shall I proceed with the deployment?",
		"Want me to create the file?",
	} {
		if LooksLikeUncommitted(text) {
			t.Errorf("offer flagged: %q", text)
		}
	}
}

func TestOrdinaryTextIsNotCaught(t *testing.T) {
	for _, text := range []string{"", "   ", "1 + 1 = 2", "现在几点了？"} {
		if LooksLikeUncommitted(text) {
			t.Errorf("ordinary text flagged: %q", text)
		}
	}
}

func TestJudgementReadsOnlyTheTail(t *testing.T) {
	if !LooksLikeUncommitted(strings.Repeat("x", 500) + "现在去做。") {
		t.Fatal("padding in front hid the commitment")
	}
	// A stale negative phrase outside the last 400 characters must not block
	// the commitment in the tail.
	if !LooksLikeUncommitted("已完成" + strings.Repeat("x", 500) + "现在去做。") {
		t.Fatal("stale negative phrase blocked the tail commitment")
	}
	// A negative phrase inside the tail still suppresses.
	if LooksLikeUncommitted(strings.Repeat("x", 500) + "已完成，现在去做。") {
		t.Fatal("negative phrase inside the tail must suppress")
	}
}

func TestNudgeDemandsToolCallNotAnotherPlan(t *testing.T) {
	if !strings.Contains(Nudge, "工具调用") {
		t.Fatalf("nudge = %q", Nudge)
	}
}

func TestFollowUpRecordsEmptyTurnAndAppendsNudge(t *testing.T) {
	user := "修复这个 bug 并跑测试"
	request := contracts.CanonicalRequest{
		Model: "DeepSeek-V4.1-Flash",
		Messages: []contracts.Message{
			{Role: contracts.RoleUser, Content: &user},
		},
		Tools:  []contracts.ToolDefinition{{Type: "function", Function: contracts.FunctionDefinition{Name: "shell"}}},
		Stream: true,
	}
	followUp := BuildFollowUp(request, "我继续完成测试。")
	if len(followUp.Messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(followUp.Messages))
	}
	roles := []contracts.Role{followUp.Messages[0].Role, followUp.Messages[1].Role, followUp.Messages[2].Role}
	if roles[0] != contracts.RoleUser || roles[1] != contracts.RoleAssistant || roles[2] != contracts.RoleUser {
		t.Fatalf("roles = %v", roles)
	}
	if followUp.Messages[1].Text() != "我继续完成测试。" {
		t.Fatalf("empty turn = %q", followUp.Messages[1].Text())
	}
	if !strings.Contains(followUp.Messages[2].Text(), Nudge) {
		t.Fatalf("nudge missing: %q", followUp.Messages[2].Text())
	}
	if followUp.Model != request.Model || len(followUp.Tools) != len(request.Tools) || followUp.Stream != request.Stream {
		t.Fatalf("carried fields changed: %+v", followUp)
	}
	// The input request keeps its original history.
	if len(request.Messages) != 1 {
		t.Fatalf("input request mutated: %d messages", len(request.Messages))
	}
}

func TestUncommittedTurnIsReissuedOnce(t *testing.T) {
	guard := NewStreamGuard(1)
	observeText(guard, "好的，我继续完成测试。")
	guard.Observe(contracts.CanonicalEvent{Type: contracts.EventTypeUsage})
	guard.Observe(contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: "stop"})

	request := contracts.CanonicalRequest{Model: "m"}
	followUp, ok := guard.FollowUp(request)
	if !ok {
		t.Fatal("uncommitted turn was not reissued")
	}
	if len(followUp.Messages) != 2 || followUp.Messages[0].Text() != "好的，我继续完成测试。" {
		t.Fatalf("follow-up = %+v", followUp.Messages)
	}
	if !strings.Contains(guard.Text(), "我继续完成测试") {
		t.Fatalf("joined text = %q", guard.Text())
	}
}

func TestTurnWithToolCallsIsNeverReissued(t *testing.T) {
	guard := NewStreamGuard(1)
	observeText(guard, "开始执行。")
	guard.Observe(toolCallEvent())
	guard.Observe(contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: "tool_calls"})
	if _, ok := guard.FollowUp(contracts.CanonicalRequest{Model: "m"}); ok {
		t.Fatal("tool-call turn was reissued")
	}
}

func TestCapOfZeroDisablesContinuation(t *testing.T) {
	guard := NewStreamGuard(0)
	observeText(guard, "现在去做。")
	if _, ok := guard.FollowUp(contracts.CanonicalRequest{Model: "m"}); ok {
		t.Fatal("cap 0 still reissued")
	}
}

func TestPlainAnswerIsNeverReissued(t *testing.T) {
	guard := NewStreamGuard(1)
	observeText(guard, "答案是 4。")
	if _, ok := guard.FollowUp(contracts.CanonicalRequest{Model: "m"}); ok {
		t.Fatal("plain answer was reissued")
	}
}

func TestNilGuardAndEmptyDeltasAreSafe(t *testing.T) {
	var nilGuard *StreamGuard
	nilGuard.Observe(textEvent("现在去做。"))
	if _, ok := nilGuard.FollowUp(contracts.CanonicalRequest{Model: "m"}); ok {
		t.Fatal("nil guard reissued")
	}
	if nilGuard.Text() != "" {
		t.Fatal("nil guard text")
	}

	guard := NewStreamGuard(1)
	empty := ""
	guard.Observe(contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &empty})
	guard.Observe(contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta})
	if _, ok := guard.FollowUp(contracts.CanonicalRequest{Model: "m"}); ok {
		t.Fatal("empty deltas reissued")
	}
}
