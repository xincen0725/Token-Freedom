package orca_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Legacy test_build_body_reuses_given_conversation_id, ported.
func TestBuildBodyReusesGivenConversationID(t *testing.T) {
	body := orca.BuildBody(
		[]contracts.Message{{Role: contracts.RoleUser, Content: ptr("hi")}},
		"TokenHub/kimi-k3", true, nil,
		"cid-fixed", "", "", "", 0, "", nil, "",
	)
	if body["conversationId"] != "cid-fixed" {
		t.Errorf("conversationId: %v", body["conversationId"])
	}
}

func ptr(text string) *string { return &text }

// The ACP envelope is a COMPACT JSON string (no space after : or ,) —
// the fingerprint difference is load-bearing.
func TestACPEnvelopeIsCompact(t *testing.T) {
	envelope := orca.ACPPrompt("hi")
	if strings.Contains(envelope, ": ") || strings.Contains(envelope, ", ") {
		t.Errorf("envelope must be compact: %s", envelope)
	}
	if !strings.Contains(envelope, `{"type":"text","text":"hi"}`) {
		t.Errorf("prompt item shape: %s", envelope)
	}
	var value map[string]any
	if err := json.Unmarshal([]byte(envelope), &value); err != nil {
		t.Fatalf("envelope is a JSON string: %v", err)
	}
	if value["_format"] != "acp-prompt" {
		t.Errorf("_format: %v", value["_format"])
	}
}

// input.id is a BARE uuid — an "in-" prefix answers
// [ERROR]: [LLM_ERROR]: Invalid inputId.
func TestInputIDIsABareUUID(t *testing.T) {
	body := orca.BuildBody(
		[]contracts.Message{{Role: contracts.RoleUser, Content: ptr("hi")}},
		"m", true, nil, "cid-1", "", "", "", 0, "", nil, "",
	)
	input, _ := body["input"].(map[string]any)
	id, _ := input["id"].(string)
	if strings.HasPrefix(id, "in-") {
		t.Errorf("input id must be bare: %s", id)
	}
	if len(id) != 36 {
		t.Errorf("input id shape: %s", id)
	}
	if input["type"] != "start" {
		t.Errorf("input type: %v", input["type"])
	}
	history, _ := input["historyMessages"].([]any)
	if history == nil || len(history) != 0 {
		t.Errorf("historyMessages must be an empty list: %v", input["historyMessages"])
	}
}

// user.setting is the desktop client's exact field set; hideToolMessage
// true, multimodal true, enableThinking false (thinking rides
// modelDesc.kwargs), and tool names published under the bridge server.
func TestSettingIsTheDesktopShape(t *testing.T) {
	setting := orca.Setting("m", nil, 0, "", []string{"list_dir"}, "dsh-tools")
	if setting["enableThinking"] != false {
		t.Errorf("enableThinking must stay false: %v", setting["enableThinking"])
	}
	if setting["hideToolMessage"] != true {
		t.Errorf("hideToolMessage: %v", setting["hideToolMessage"])
	}
	if setting["multimodal"] != true {
		t.Errorf("multimodal: %v", setting["multimodal"])
	}
	selected, _ := setting["selectedUITools"].(map[string]any)
	if selected["dsh-tools"] == nil {
		t.Errorf("bridge server must publish the tools: %v", setting["selectedUITools"])
	}
	desc, _ := setting["modelDesc"].(map[string]any)
	kwargs, _ := desc["kwargs"].(map[string]any)
	thinking, _ := kwargs["thinking"].(map[string]any)
	if thinking["type"] != "enabled" {
		t.Errorf("default thinking: %v", thinking)
	}
}

// SplitPrompt ports the last-user-turn rule: the last user turn is the
// question, everything before it is context, tool results are context.
func TestSplitPromptLastUserTurnIsTheQuestion(t *testing.T) {
	messages := []contracts.Message{
		{Role: contracts.RoleUser, Content: ptr("context question")},
		{Role: contracts.RoleAssistant, Content: ptr("context answer")},
		{Role: contracts.RoleTool, Content: ptr("file contents"), ToolCallID: "call-1"},
		{Role: contracts.RoleUser, Content: ptr("the real question")},
	}
	prompt := orca.SplitPrompt(messages)
	if prompt.Current != "the real question" {
		t.Errorf("current: %s", prompt.Current)
	}
	if !strings.Contains(prompt.Transcript, "[tool result call-1]") {
		t.Errorf("tool result must be context: %s", prompt.Transcript)
	}
	if !strings.Contains(prompt.Transcript, "context question") {
		t.Errorf("earlier turns must be context: %s", prompt.Transcript)
	}
}

// The transcript wrapper fences the context; the ACP envelope wraps the
// final text. A single user turn has no history, so the transcript fence
// appears only once an earlier turn exists.
func TestPromptTextFencedAndEnveloped(t *testing.T) {
	messages := []contracts.Message{
		{Role: contracts.RoleSystem, Content: ptr("be brief")},
		{Role: contracts.RoleUser, Content: ptr("first")},
		{Role: contracts.RoleAssistant, Content: ptr("ok")},
		{Role: contracts.RoleUser, Content: ptr("hi")},
	}
	prompt := orca.SplitPrompt(messages)
	text := prompt.Text()
	if !strings.HasPrefix(text, "[system instructions") {
		t.Errorf("system fence missing: %s", text)
	}
	if !strings.Contains(text, "[earlier in this conversation]") {
		t.Errorf("transcript fence missing: %s", text)
	}
	body := orca.BuildBody(messages, "m", true, nil, "cid", "", "", "", 0, "", nil, "")
	input, _ := body["input"].(map[string]any)
	envelope, _ := input["input"].(string)
	if !strings.Contains(envelope, "acp-prompt") {
		t.Errorf("envelope missing: %s", envelope)
	}
}
