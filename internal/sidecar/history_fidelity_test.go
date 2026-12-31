package sidecar

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func TestSidecarSendsImagesAsMultimodalParts(t *testing.T) {
	request := testRequest()
	request.Messages = []contracts.Message{
		{
			Role:    contracts.RoleUser,
			Content: strP("看这张截图里的报错码"),
			Images: []contracts.ImageRef{
				{URL: "https://example.com/a.png"},
				{URL: "data:image/png;base64,AAAA", Detail: "high"},
			},
		},
		{Role: contracts.RoleUser, Images: []contracts.ImageRef{{URL: "https://example.com/b.png"}}},
		{Role: contracts.RoleUser, Content: strP("纯文本")},
	}
	body := ToOpenAIBody(request, nil)
	messages := body["messages"].([]map[string]any)

	first, ok := messages[0]["content"].([]any)
	if !ok || len(first) != 3 {
		t.Fatalf("first content = %#v, want 3 parts", messages[0]["content"])
	}
	textPart := first[0].(map[string]any)
	if textPart["type"] != "text" || textPart["text"] != "看这张截图里的报错码" {
		t.Fatalf("text part = %#v", textPart)
	}
	imagePart := first[1].(map[string]any)
	if imagePart["type"] != "image_url" {
		t.Fatalf("image part type = %v", imagePart["type"])
	}
	imageURL := imagePart["image_url"].(map[string]any)
	if imageURL["url"] != "https://example.com/a.png" || imageURL["detail"] != "auto" {
		t.Fatalf("image_url = %#v", imageURL)
	}
	highPart := first[2].(map[string]any)["image_url"].(map[string]any)
	if highPart["detail"] != "high" {
		t.Fatalf("detail = %v, want high", highPart["detail"])
	}

	second, ok := messages[1]["content"].([]any)
	if !ok || len(second) != 1 {
		t.Fatalf("image-only content = %#v, want one image part with no text part", messages[1]["content"])
	}
	if messages[2]["content"] != "纯文本" {
		t.Fatalf("text-only content = %#v, want plain string", messages[2]["content"])
	}
	raw, _ := json.Marshal(body)
	if !strings.Contains(string(raw), "https://example.com") {
		t.Fatalf("image urls lost: %s", raw)
	}
}

func TestSidecarNeverUploadsLocalFileImages(t *testing.T) {
	request := testRequest()
	request.Messages = []contracts.Message{
		{
			Role:    contracts.RoleUser,
			Content: strP("看这个"),
			Images:  []contracts.ImageRef{{URL: "file:///D:/private/key.png"}},
		},
		{
			Role:   contracts.RoleUser,
			Images: []contracts.ImageRef{{URL: "file:///D:/private/only.png"}},
		},
	}
	body := ToOpenAIBody(request, nil)
	messages := body["messages"].([]map[string]any)
	if messages[0]["content"] != "看这个" {
		t.Fatalf("text with skipped image = %#v", messages[0]["content"])
	}
	placeholder, ok := messages[1]["content"].(string)
	if !ok || placeholder == "" {
		t.Fatalf("image-only skipped turn content = %#v, want non-empty placeholder", messages[1]["content"])
	}
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), "file:") || strings.Contains(string(raw), "D:/private") {
		t.Fatalf("local file path leaked: %s", raw)
	}
}

func TestSidecarForwardsReasoningAndMirrorsForGLMNamespace(t *testing.T) {
	request := testRequest()
	request.Model = "z-ai/glm-5.3-flash"
	request.Messages = []contracts.Message{
		{Role: contracts.RoleUser, Content: strP("先分析再回答")},
		{
			Role:             contracts.RoleAssistant,
			Content:          strP("第一步先查日志"),
			ReasoningContent: "用户要求先分析，我决定先查日志。",
		},
		{Role: contracts.RoleUser, Content: strP("结果呢？")},
	}
	body := ToOpenAIBody(request, nil)
	messages := body["messages"].([]map[string]any)
	if messages[1]["reasoning_content"] != "用户要求先分析，我决定先查日志。" {
		t.Fatalf("reasoning_content = %#v", messages[1]["reasoning_content"])
	}
	if messages[1]["reasoning"] != "用户要求先分析，我决定先查日志。" {
		t.Fatalf("reasoning mirror = %#v", messages[1]["reasoning"])
	}
	if _, present := messages[2]["reasoning_content"]; present {
		t.Fatalf("non-assistant row gained reasoning_content: %#v", messages[2])
	}
}

func TestSidecarNeverInventsReasoningPlaceholders(t *testing.T) {
	request := testRequest()
	request.Model = "deepseek-ai/DeepSeek-V4.1-Flash-1017"
	request.Thinking = contracts.ThinkingMax
	request.Messages = []contracts.Message{
		{Role: contracts.RoleUser, Content: strP("hi")},
		{Role: contracts.RoleAssistant, Content: strP("hello")},
	}
	body := ToOpenAIBody(request, nil)
	assistant := body["messages"].([]map[string]any)[1]
	if _, present := assistant["reasoning_content"]; present {
		t.Fatalf("invented reasoning_content: %#v", assistant)
	}
	if _, present := assistant["reasoning"]; present {
		t.Fatalf("invented reasoning: %#v", assistant)
	}
}

func TestSidecarReordersEarlyToolResultsInsteadOfDeleting(t *testing.T) {
	request := testRequest()
	request.Messages = []contracts.Message{
		{Role: contracts.RoleUser, Content: strP("读 a.py")},
		{Role: contracts.RoleTool, Content: strP("print('real output')"), ToolCallID: "call_1"},
		{Role: contracts.RoleAssistant, ToolCalls: []contracts.ToolCall{{
			ID: "call_1", Type: "function",
			Function: contracts.FunctionCall{Name: "read_file", Arguments: `{"p":"a.py"}`},
		}}},
		{Role: contracts.RoleUser, Content: strP("接着改")},
	}
	rows := ToOpenAIBody(request, nil)["messages"].([]map[string]any)
	contents := make([]string, 0, len(rows))
	roles := make([]string, 0, len(rows))
	for _, row := range rows {
		roles = append(roles, row["role"].(string))
		if text, ok := row["content"].(string); ok {
			contents = append(contents, text)
		}
	}
	joined := strings.Join(contents, "|")
	if !strings.Contains(joined, "print('real output')") {
		t.Fatalf("real tool output was dropped: roles=%v contents=%v", roles, contents)
	}
	assistantIndex, toolIndex := indexOf(roles, "assistant"), indexOf(roles, "tool")
	if assistantIndex < 0 || toolIndex != assistantIndex+1 {
		t.Fatalf("roles = %v, want tool right after assistant", roles)
	}
}

func TestSidecarRepacksNoticeBetweenCallAndResult(t *testing.T) {
	request := testRequest()
	request.Messages = []contracts.Message{
		{Role: contracts.RoleAssistant, ToolCalls: []contracts.ToolCall{{
			ID: "call_9", Type: "function",
			Function: contracts.FunctionCall{Name: "grep", Arguments: `{"q":"foo"}`},
		}}},
		{Role: contracts.RoleUser, Content: strP("[系统提示] 文件已更新")},
		{Role: contracts.RoleTool, Content: strP("a.py:1: foo"), ToolCallID: "call_9"},
	}
	rows := ToOpenAIBody(request, nil)["messages"].([]map[string]any)
	roles := make([]string, 0, len(rows))
	toolContents := []string{}
	for _, row := range rows {
		roles = append(roles, row["role"].(string))
		if row["role"] == "tool" {
			toolContents = append(toolContents, row["content"].(string))
		}
	}
	assistantIndex, toolIndex := indexOf(roles, "assistant"), indexOf(roles, "tool")
	if assistantIndex < 0 || toolIndex != assistantIndex+1 {
		t.Fatalf("roles = %v, want tool right after assistant", roles)
	}
	if len(toolContents) != 1 || toolContents[0] != "a.py:1: foo" {
		t.Fatalf("tool contents = %v", toolContents)
	}
}

func TestSidecarMergesAdjacentParallelToolCalls(t *testing.T) {
	request := testRequest()
	request.Messages = []contracts.Message{
		{
			Role:             contracts.RoleAssistant,
			ReasoningContent: "并行读两个文件",
			ToolCalls: []contracts.ToolCall{{
				ID: "c1", Type: "function",
				Function: contracts.FunctionCall{Name: "read", Arguments: "{}"},
			}},
		},
		{
			Role: contracts.RoleAssistant,
			ToolCalls: []contracts.ToolCall{{
				ID: "c2", Type: "function",
				Function: contracts.FunctionCall{Name: "read", Arguments: "{}"},
			}},
		},
		{Role: contracts.RoleTool, Content: strP("one"), ToolCallID: "c1"},
		{Role: contracts.RoleTool, Content: strP("two"), ToolCallID: "c2"},
	}
	rows := ToOpenAIBody(request, nil)["messages"].([]map[string]any)
	roles := make([]string, 0, len(rows))
	for _, row := range rows {
		roles = append(roles, row["role"].(string))
	}
	if strings.Join(roles, ",") != "assistant,tool,tool" {
		t.Fatalf("roles = %v", roles)
	}
	calls := rows[0]["tool_calls"].([]any)
	if len(calls) != 2 || calls[0].(map[string]any)["id"] != "c1" || calls[1].(map[string]any)["id"] != "c2" {
		t.Fatalf("merged calls = %#v", calls)
	}
	if rows[0]["reasoning_content"] != "并行读两个文件" {
		t.Fatalf("reasoning_content lost in merge: %#v", rows[0])
	}
}

func indexOf(items []string, target string) int {
	for index, item := range items {
		if item == target {
			return index
		}
	}
	return -1
}
