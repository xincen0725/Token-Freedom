package vibe_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/vibe"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// accountFixture mirrors the legacy _account fixture.
func accountFixture(idToken string) vibe.Account {
	return vibe.Account{
		UID:         "u1",
		AccessToken: "ory_at_token",
		IDToken:     idToken,
		OrgID:       "org-1",
		WorkspaceID: "ws-1",
		Enabled:     true,
	}
}

func strPv(text string) *string { return &text }

// Legacy rule: the id_token, not the access_token, is the bearer. The
// access_token is an opaque ory_at_ handle the edge refuses with 401.
func TestTheIDTokenNotTheAccessTokenIsTheBearer(t *testing.T) {
	head := vibe.Headers(accountFixture("signed-id-token"))
	if head["authorization"] != "Bearer signed-id-token" {
		t.Errorf("authorization: %s", head["authorization"])
	}
}

// Legacy rule: both tenant headers are mandatory — their absence answers
// 401 "Invalid API Key" which reads like an expired token and is not.
func TestTheTwoTenantHeadersAreMandatory(t *testing.T) {
	head := vibe.Headers(accountFixture("tok"))
	if head["x-external-organization-id"] != "org-1" {
		t.Errorf("org: %s", head["x-external-organization-id"])
	}
	if head["x-external-workspace-id"] != "ws-1" {
		t.Errorf("workspace: %s", head["x-external-workspace-id"])
	}
}

// An account with a token but no org cannot serve a turn at all.
func TestAnAccountWithATokenButNoOrgIsUnusable(t *testing.T) {
	account := accountFixture("tok")
	if !account.Usable() {
		t.Error("full account must be usable")
	}
	account.OrgID = ""
	if account.Usable() {
		t.Error("missing org must be unusable")
	}
	account = accountFixture("tok")
	account.WorkspaceID = ""
	if account.Usable() {
		t.Error("missing workspace must be unusable")
	}
	account = accountFixture("")
	account.AccessToken = ""
	if account.Usable() {
		t.Error("no token must be unusable")
	}
	account = accountFixture("tok")
	account.Enabled = false
	if account.Usable() {
		t.Error("disabled account must be unusable")
	}
}

func requestFixture() contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:  "zai-glm-5-3-flash-vibe-free",
		Stream: true,
		Messages: []contracts.Message{
			{Role: contracts.RoleUser, Content: strPv("hi")},
		},
	}
}

// Legacy test_the_body_carries_metadata_and_never_a_string_content_wrapper.
func TestTheBodyCarriesMetadataAndNeverAStringContentWrapper(t *testing.T) {
	body := vibe.BuildBody(requestFixture(), nil)
	if body["stream"] != true {
		t.Errorf("stream: %v", body["stream"])
	}
	if body["model"] != "zai-glm-5-3-flash-vibe-free" {
		t.Errorf("model: %v", body["model"])
	}
	messages, ok := body["messages"].([]map[string]any)
	if !ok || len(messages) == 0 || messages[0]["role"] != "user" {
		t.Fatalf("messages: %v", body["messages"])
	}
	metadata, _ := body["metadata"].(map[string]any)
	if metadata["call_source"] != "vibe_code" {
		t.Errorf("call_source: %v", metadata["call_source"])
	}
}

// Legacy test_tool_results_keep_the_upstream_tool_call_id — the tool
// row's payload keeps tool_call_id verbatim.
func TestToolResultsKeepTheUpstreamToolCallID(t *testing.T) {
	request := contracts.CanonicalRequest{
		Model: "m",
		Messages: []contracts.Message{
			{Role: contracts.RoleUser, Content: strPv("read it")},
			{Role: contracts.RoleAssistant, Content: strPv(""), ToolCalls: []contracts.ToolCall{
				{ID: "chatcmpl-tool-abc", Type: "function", Function: contracts.FunctionCall{Name: "read_file", Arguments: "{}"}},
			}},
			{Role: contracts.RoleTool, Content: strPv(`{"content":"x"}`), ToolCallID: "chatcmpl-tool-abc", Name: "read_file"},
		},
		Tools: []contracts.ToolDefinition{
			{Type: "function", Function: contracts.FunctionDefinition{Name: "read_file", Description: "", Parameters: map[string]any{}}},
		},
	}
	body := vibe.BuildBody(request, nil)
	messages, _ := body["messages"].([]map[string]any)
	if len(messages) != 3 {
		t.Fatalf("messages: %d", len(messages))
	}
	toolRow := messages[2]
	if toolRow["tool_call_id"] != "chatcmpl-tool-abc" {
		t.Errorf("tool_call_id: %v", toolRow["tool_call_id"])
	}
	if toolRow["name"] != "read_file" {
		t.Errorf("name: %v", toolRow["name"])
	}
}

// Legacy test_parallel_tool_calls_is_sent_only_with_tools.
func TestParallelToolCallsIsSentOnlyWithTools(t *testing.T) {
	plain := vibe.BuildBody(requestFixture(), nil)
	if _, ok := plain["parallel_tool_calls"]; ok {
		t.Error("parallel_tool_calls must not ride without tools")
	}
	request := requestFixture()
	request.Tools = []contracts.ToolDefinition{
		{Type: "function", Function: contracts.FunctionDefinition{Name: "x", Description: "", Parameters: map[string]any{}}},
	}
	withTools := vibe.BuildBody(request, nil)
	if withTools["parallel_tool_calls"] != true {
		t.Errorf("parallel_tool_calls: %v", withTools["parallel_tool_calls"])
	}
}

// Legacy test_thinking_off_sends_no_reasoning_effort.
func TestThinkingOffSendsNoReasoningEffort(t *testing.T) {
	off := requestFixture()
	off.Thinking = contracts.ThinkingOff
	if _, ok := vibe.BuildBody(off, nil)["reasoning_effort"]; ok {
		t.Error("off must omit reasoning_effort")
	}
	high := requestFixture()
	high.Thinking = contracts.ThinkingHigh
	if vibe.BuildBody(high, nil)["reasoning_effort"] != "high" {
		t.Errorf("high: %v", vibe.BuildBody(high, nil)["reasoning_effort"])
	}
}
