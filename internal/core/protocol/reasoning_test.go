package protocol_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/protocol"
)

func TestChatKeepsAssistantReasoningContent(t *testing.T) {
	request := parseChat(t, map[string]any{
		"model": "DeepSeek-V4.1-Flash",
		"messages": []any{
			map[string]any{"role": "user", "content": "先分析再回答"},
			map[string]any{"role": "assistant", "content": "第一步先查日志", "reasoning_content": "用户要求先分析，我决定先查日志。"},
			map[string]any{"role": "assistant", "content": "第二步", "reasoning": "来自 reasoning 拼写"},
			map[string]any{"role": "assistant", "content": "第三步", "reasoning_content": "", "reasoning": "空串回退到 reasoning"},
			map[string]any{"role": "assistant", "content": "第四步", "reasoning_content": "优先", "reasoning": "次选"},
			map[string]any{"role": "assistant", "content": "第五步"},
			map[string]any{"role": "system", "content": "系统", "reasoning_content": "不应挂在系统消息"},
		},
	}, "")

	want := map[int]string{
		1: "用户要求先分析，我决定先查日志。",
		2: "来自 reasoning 拼写",
		3: "空串回退到 reasoning",
		4: "优先",
		5: "",
		6: "",
	}
	for index, expected := range want {
		if got := request.Messages[index].ReasoningContent; got != expected {
			t.Errorf("messages[%d].ReasoningContent = %q, want %q", index, got, expected)
		}
	}
}

func TestResponsesKeepsAssistantReasoning(t *testing.T) {
	raw := mustJSON(t, map[string]any{
		"model": "DeepSeek-V4.1-Flash",
		"input": []any{
			map[string]any{"role": "user", "content": "先分析"},
			map[string]any{"type": "message", "role": "assistant", "content": "步骤一", "reasoning_content": "rc 优先"},
			map[string]any{"type": "message", "role": "assistant", "content": "步骤二", "reasoning": "reasoning 拼写"},
			map[string]any{"type": "message", "role": "assistant", "content": "步骤三", "reasoning_content": "rc", "reasoning": "r"},
			map[string]any{"type": "message", "role": "assistant", "content": "步骤四"},
			// Python `raw or` keeps a truthy non-string first value before the
			// isinstance check, so the second key is not consulted.
			map[string]any{"type": "message", "role": "assistant", "content": "步骤五", "reasoning_content": 5, "reasoning": "r"},
		},
	})
	request, err := protocol.ParseResponsesRequest(raw, "")
	if err != nil {
		t.Fatalf("ParseResponsesRequest: %v", err)
	}
	if len(request.Messages) != 6 {
		t.Fatalf("messages = %d, want 6", len(request.Messages))
	}
	wants := []string{"", "rc 优先", "reasoning 拼写", "rc", "", ""}
	for index, expected := range wants {
		if got := request.Messages[index].ReasoningContent; got != expected {
			t.Errorf("messages[%d].ReasoningContent = %q, want %q", index, got, expected)
		}
	}
}
