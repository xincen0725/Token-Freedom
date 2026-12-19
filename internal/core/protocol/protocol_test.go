package protocol_test

import (
	"encoding/json"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/protocol"
)

func mustJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func parseChat(t *testing.T, body any, sessionKey string) contracts.CanonicalRequest {
	t.Helper()
	req, err := protocol.ParseChatRequest(mustJSON(t, body), sessionKey)
	if err != nil {
		t.Fatalf("ParseChatRequest: %v", err)
	}
	return req
}

func expectInvalid(t *testing.T, fn func() error) {
	t.Helper()
	err := fn()
	if err == nil {
		t.Fatal("expected ParseError, got nil")
	}
	if !protocol.IsInvalid(err) {
		t.Fatalf("expected IsInvalid error, got %T: %v", err, err)
	}
}

func TestChatBasic(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "system", "content": "be brief"},
			map[string]any{"role": "user", "content": "hi"},
		},
		"max_tokens":  32,
		"temperature": 0.5,
		"stream":      true,
	}, "")
	if req.Model != "m" {
		t.Errorf("model = %q", req.Model)
	}
	if len(req.Messages) != 2 || req.Messages[0].Role != contracts.RoleSystem || req.Messages[1].Role != contracts.RoleUser {
		t.Fatalf("roles = %+v", req.Messages)
	}
	if req.MaxTokens != 32 {
		t.Errorf("max_tokens = %d", req.MaxTokens)
	}
	if !req.Stream {
		t.Error("stream = false")
	}
	if req.Metadata.Client != "chat.completions" {
		t.Errorf("client = %q", req.Metadata.Client)
	}
}

func TestChatToolsAndToolMessage(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{
					map[string]any{
						"id":   "call_1",
						"type": "function",
						"function": map[string]any{
							"name":      "lookup",
							"arguments": `{"q":"x"}`,
						},
					},
				},
			},
			map[string]any{"role": "tool", "tool_call_id": "call_1", "content": "result"},
		},
		"tools": []any{
			map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        "lookup",
					"description": "look up",
					"parameters":  map[string]any{"type": "object"},
				},
			},
		},
	}, "")
	if req.Messages[1].ToolCalls[0].Function.Name != "lookup" {
		t.Errorf("call name = %q", req.Messages[1].ToolCalls[0].Function.Name)
	}
	if req.Messages[2].ToolCallID != "call_1" {
		t.Errorf("tool_call_id = %q", req.Messages[2].ToolCallID)
	}
	if req.Tools[0].Function.Name != "lookup" {
		t.Errorf("tool name = %q", req.Tools[0].Function.Name)
	}
}

func TestChatToolMessageAllowsEmptyContent(t *testing.T) {
	for _, empty := range []any{"", nil} {
		req := parseChat(t, map[string]any{
			"model": "m",
			"messages": []any{
				map[string]any{"role": "user", "content": "run it"},
				map[string]any{
					"role":    "assistant",
					"content": nil,
					"tool_calls": []any{
						map[string]any{
							"id":   "call_1",
							"type": "function",
							"function": map[string]any{
								"name":      "run",
								"arguments": "{}",
							},
						},
					},
				},
				map[string]any{"role": "tool", "tool_call_id": "call_1", "content": empty},
			},
		}, "")
		if req.Messages[2].Role != contracts.RoleTool {
			t.Errorf("role = %v", req.Messages[2].Role)
		}
		if req.Messages[2].Content == nil || *req.Messages[2].Content != "" {
			t.Errorf("tool content must be empty-not-nil, got %v", req.Messages[2].Content)
		}
	}
}

func TestChatUserMessageNormalisesEmptyContent(t *testing.T) {
	expectInvalid(t, func() error {
		_, err := protocol.ParseChatRequest(mustJSON(t, map[string]any{
			"model":    "m",
			"messages": []any{map[string]any{"role": "user", "content": ""}},
		}), "")
		return err
	})
}

func TestChatRejectsImageURLWithoutScheme(t *testing.T) {
	expectInvalid(t, func() error {
		_, err := protocol.ParseChatRequest(mustJSON(t, map[string]any{
			"model": "m",
			"messages": []any{
				map[string]any{
					"role": "user",
					"content": []any{
						map[string]any{"type": "image_url", "image_url": map[string]any{"url": "x"}},
					},
				},
			},
		}), "")
		return err
	})
}

func TestChatRequiresModelAndMessages(t *testing.T) {
	expectInvalid(t, func() error {
		_, err := protocol.ParseChatRequest(mustJSON(t, map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}), "")
		return err
	})
	expectInvalid(t, func() error {
		_, err := protocol.ParseChatRequest(mustJSON(t, map[string]any{
			"model":    "m",
			"messages": []any{},
		}), "")
		return err
	})
}

func TestStreamMustBeBoolean(t *testing.T) {
	expectInvalid(t, func() error {
		_, err := protocol.ParseChatRequest(mustJSON(t, map[string]any{
			"model":    "m",
			"stream":   "false",
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		}), "")
		return err
	})
}

func TestChatRequestAcceptsImageParts(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model": "qoder/GLM-5.3",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "这是什么？"},
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/png;base64,AAA"}},
				},
			},
		},
	}, "")
	m := req.Messages[0]
	if m.Text() != "这是什么？" {
		t.Errorf("text = %q", m.Text())
	}
	if len(m.Images) != 1 || !hasPrefix(m.Images[0].URL, "data:image/png") {
		t.Errorf("images = %+v", m.Images)
	}
}

func hasPrefix(s, prefix string) bool {
	return len(s) >= len(prefix) && s[:len(prefix)] == prefix
}

func TestAnthropicImageBlockBecomesDataURI(t *testing.T) {
	data := mustJSON(t, map[string]any{
		"model":      "qoder/GLM-5.3",
		"max_tokens": 16,
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "看图"},
					map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": "image/jpeg",
							"data":       "AAA",
						},
					},
				},
			},
		},
	})
	req, err := protocol.ParseMessagesRequest(data, "")
	if err != nil {
		t.Fatalf("ParseMessagesRequest: %v", err)
	}
	m := req.Messages[0]
	if len(m.Images) != 1 || m.Images[0].URL != "data:image/jpeg;base64,AAA" {
		t.Errorf("images = %+v", m.Images)
	}
}

func TestSessionKeyFromAffinityHeaderWins(t *testing.T) {
	got := protocol.SessionKeyFromHeaders(map[string]string{
		"x-session-affinity": "aff-1",
		"x-session-id":       "sess-1",
		"x-request-id":       "req-1",
	})
	if got != "aff-1" {
		t.Errorf("session key = %q", got)
	}
}

func TestSessionKeyIgnoresPerTurnRequestID(t *testing.T) {
	if got := protocol.SessionKeyFromHeaders(map[string]string{"x-request-id": "req-1"}); got != "" {
		t.Errorf("session key = %q, want empty", got)
	}
}

func TestHeaderSessionKeyOverridesBody(t *testing.T) {
	body := map[string]any{
		"model":           "m",
		"messages":        []any{map[string]any{"role": "user", "content": "hi"}},
		"conversation_id": "body",
	}
	req, err := protocol.ParseChatRequest(mustJSON(t, body), "header")
	if err != nil {
		t.Fatalf("ParseChatRequest: %v", err)
	}
	if req.Metadata.SessionID != "header" {
		t.Errorf("session_id = %q", req.Metadata.SessionID)
	}
}

func TestDeveloperRoleIsReadAsSystem(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model": "m",
		"messages": []any{
			map[string]any{"role": "developer", "content": "be terse"},
			map[string]any{"role": "user", "content": "hi"},
		},
	}, "")
	if req.Messages[0].Role != contracts.RoleSystem || req.Messages[0].Text() != "be terse" {
		t.Errorf("developer message = %+v", req.Messages[0])
	}
}

func TestMessagesParseBlocksAndTools(t *testing.T) {
	req, err := protocol.ParseMessagesRequest(mustJSON(t, map[string]any{
		"model":      "m",
		"max_tokens": 64,
		"system":     []any{map[string]any{"type": "text", "text": "be brief"}},
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "hi"},
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "call_1",
						"content":     []any{map[string]any{"type": "text", "text": "42"}},
					},
				},
			},
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "ok"},
					map[string]any{
						"type":  "tool_use",
						"id":    "call_1",
						"name":  "lookup",
						"input": map[string]any{"q": "x"},
					},
				},
			},
		},
		"tools": []any{
			map[string]any{
				"name":         "lookup",
				"description":  "look up",
				"input_schema": map[string]any{"type": "object"},
			},
		},
		"thinking": map[string]any{"type": "enabled", "budget_tokens": 1024},
		"stream":   true,
	}), "")
	if err != nil {
		t.Fatalf("ParseMessagesRequest: %v", err)
	}
	roles := []contracts.Role{req.Messages[0].Role, req.Messages[1].Role, req.Messages[2].Role, req.Messages[3].Role}
	want := []contracts.Role{contracts.RoleSystem, contracts.RoleUser, contracts.RoleTool, contracts.RoleAssistant}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles = %v", roles)
		}
	}
	if req.Messages[2].ToolCallID != "call_1" {
		t.Errorf("tool_call_id = %q", req.Messages[2].ToolCallID)
	}
	if req.Messages[3].ToolCalls[0].Function.Name != "lookup" {
		t.Errorf("call name = %q", req.Messages[3].ToolCalls[0].Function.Name)
	}
	if req.Thinking != contracts.ThinkingMedium {
		t.Errorf("thinking = %v", req.Thinking)
	}
}

func TestMessagesRejectsImage(t *testing.T) {
	expectInvalid(t, func() error {
		_, err := protocol.ParseMessagesRequest(mustJSON(t, map[string]any{
			"model": "m",
			"messages": []any{
				map[string]any{
					"role":    "user",
					"content": []any{map[string]any{"type": "image", "source": map[string]any{}}},
				},
			},
		}), "")
		return err
	})
}

func TestResponsesParseItems(t *testing.T) {
	req, err := protocol.ParseResponsesRequest(mustJSON(t, map[string]any{
		"model":        "m",
		"instructions": "be brief",
		"input": []any{
			map[string]any{
				"type":    "message",
				"role":    "user",
				"content": []any{map[string]any{"type": "input_text", "text": "hi"}},
			},
			map[string]any{"type": "function_call", "call_id": "call_1", "name": "lookup", "arguments": `{"q":"x"}`},
			map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "42"},
		},
		"tools": []any{
			map[string]any{"type": "function", "name": "lookup", "parameters": map[string]any{"type": "object"}},
		},
		"max_output_tokens": 32,
		"reasoning":         map[string]any{"effort": "high"},
		"stream":            true,
	}), "")
	if err != nil {
		t.Fatalf("ParseResponsesRequest: %v", err)
	}
	roles := []contracts.Role{req.Messages[0].Role, req.Messages[1].Role, req.Messages[2].Role, req.Messages[3].Role}
	want := []contracts.Role{contracts.RoleSystem, contracts.RoleUser, contracts.RoleAssistant, contracts.RoleTool}
	for i := range want {
		if roles[i] != want[i] {
			t.Fatalf("roles = %v", roles)
		}
	}
	if req.Messages[2].ToolCalls[0].ID != "call_1" || req.Messages[3].ToolCallID != "call_1" {
		t.Errorf("call ids = %+v / %q", req.Messages[2].ToolCalls, req.Messages[3].ToolCallID)
	}
	if req.MaxTokens != 32 {
		t.Errorf("max_tokens = %d", req.MaxTokens)
	}
	if req.Thinking != contracts.ThinkingHigh {
		t.Errorf("thinking = %v", req.Thinking)
	}
}

func TestResponsesStringInput(t *testing.T) {
	req, err := protocol.ParseResponsesRequest(mustJSON(t, map[string]any{
		"model": "m",
		"input": "hello",
	}), "")
	if err != nil {
		t.Fatalf("ParseResponsesRequest: %v", err)
	}
	if len(req.Messages) != 1 || req.Messages[0].Text() != "hello" {
		t.Errorf("messages = %+v", req.Messages)
	}
}

func TestResponsesRejectsUnknownItem(t *testing.T) {
	expectInvalid(t, func() error {
		_, err := protocol.ParseResponsesRequest(mustJSON(t, map[string]any{
			"model": "m",
			"input": []any{map[string]any{"type": "web_search_call"}},
		}), "")
		return err
	})
}

func TestResponsesInputImagePart(t *testing.T) {
	req, err := protocol.ParseResponsesRequest(mustJSON(t, map[string]any{
		"model": "qoder/GLM-5.3",
		"input": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "input_text", "text": "看图"},
					map[string]any{"type": "input_image", "image_url": "https://example.com/a.png"},
				},
			},
		},
	}), "")
	if err != nil {
		t.Fatalf("ParseResponsesRequest: %v", err)
	}
	m := req.Messages[0]
	if m.Text() != "看图" || len(m.Images) != 1 || m.Images[0].URL != "https://example.com/a.png" {
		t.Errorf("message = %+v", m)
	}
}

func TestImageOnlyMessageIsAllowed(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model": "qoder/GLM-5.3",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://x/a.png"}},
				},
			},
		},
	}, "")
	if req.Messages[0].Content != nil {
		t.Errorf("content = %v, want nil", req.Messages[0].Content)
	}
	if len(req.Messages[0].Images) != 1 {
		t.Errorf("images = %+v", req.Messages[0].Images)
	}
}

func TestReasoningEffortMaxIsKept(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":            "orca/deepseek-v4-pro",
		"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
		"reasoning_effort": "max",
	}, "")
	if req.Thinking != contracts.ThinkingMax {
		t.Errorf("thinking = %v", req.Thinking)
	}
}

func TestReasoningEffortUnknownFallsBackToOff(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":            "orca/deepseek-v4-pro",
		"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
		"reasoning_effort": "turbo",
	}, "")
	if req.Thinking != contracts.ThinkingOff {
		t.Errorf("thinking = %v", req.Thinking)
	}
}

func TestOrcatermBodyDeclaresItsToolsInTheUserSetting(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "orca/kimi-k3",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools":    []any{},
		"user": map[string]any{
			"id": "u-1",
			"setting": map[string]any{
				"selectedUITools": map[string]any{
					"ui-tools-orcaterm-explorer": []any{"execute_terminal_command", "remote_read"},
				},
			},
		},
	}, "")
	var names []string
	for _, tool := range req.Tools {
		names = append(names, tool.Function.Name)
	}
	if len(names) != 2 || names[0] != "execute_terminal_command" || names[1] != "remote_read" {
		t.Errorf("tool names = %v", names)
	}
}

func TestTheOrcatermFallbackNeverInventsParameters(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "orca/kimi-k3",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"user": map[string]any{
			"setting": map[string]any{
				"selectedUITools": map[string]any{"s": []any{"remote_write"}},
			},
		},
	}, "")
	if req.Tools == nil || len(req.Tools[0].Function.Parameters) != 0 {
		t.Errorf("tools = %+v, want one with empty parameters", req.Tools)
	}
}

func TestAnExplicitToolsArrayStillWinsOverTheSetting(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"tools": []any{
			map[string]any{"type": "function", "function": map[string]any{"name": "Bash", "parameters": map[string]any{}}},
		},
		"user": map[string]any{"setting": map[string]any{"selectedUITools": map[string]any{"s": []any{"remote_read"}}}},
	}, "")
	if len(req.Tools) != 1 || req.Tools[0].Function.Name != "Bash" {
		t.Errorf("tools = %+v", req.Tools)
	}
}

func TestAnOrcatermUserObjectDoesNotBreakTheRequest(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"user":     map[string]any{"id": "u-9", "setting": map[string]any{"selectedUITools": map[string]any{}}},
	}, "")
	if req.Metadata.User != "u-9" {
		t.Errorf("user = %q", req.Metadata.User)
	}
}

func TestASettingsDictIsNotMistakenForAUserID(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"user":     map[string]any{"setting": map[string]any{"selectedUITools": map[string]any{}}},
	}, "")
	if req.Metadata.User != "" {
		t.Errorf("user = %q, want empty", req.Metadata.User)
	}
}

func TestTheUIServerKeyIsReadFromTheSelectedUIToolsKey(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "orca/kimi-k3",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"user": map[string]any{
			"setting": map[string]any{
				"selectedUITools": map[string]any{"ui-tools-workbuddy-local": []any{"Bash"}},
			},
		},
	}, "")
	if req.Metadata.UIServer != "ui-tools-workbuddy-local" {
		t.Errorf("ui_server = %q", req.Metadata.UIServer)
	}
	if len(req.Tools) != 1 || req.Tools[0].Function.Name != "Bash" {
		t.Errorf("tools = %+v", req.Tools)
	}
}

func TestTheUIServerFallsBackToTheFlatUIServersList(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		"user": map[string]any{
			"setting": map[string]any{
				"uiServers":       []any{"ui-tools-alpha"},
				"selectedUITools": map[string]any{},
			},
		},
	}, "")
	if req.Metadata.UIServer != "ui-tools-alpha" {
		t.Errorf("ui_server = %q", req.Metadata.UIServer)
	}
}

func TestAnOpenAICallerNamesNoUIServer(t *testing.T) {
	req := parseChat(t, map[string]any{
		"model":    "m",
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}, "")
	if req.Metadata.UIServer != "" {
		t.Errorf("ui_server = %q", req.Metadata.UIServer)
	}
}
