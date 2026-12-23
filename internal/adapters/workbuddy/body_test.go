// Package workbuddy — P8 body-builder tests. The system-prompt, sampling
// and protocol cases port test_workbuddy_native.py lines 197-226 and
// test_workbuddy_protocol.py lines 39-83 verbatim; the assembly-order cases
// cover the rest of _body.
package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func textMessage(role contracts.Role, content string) contracts.Message {
	return contracts.Message{Role: role, Content: &content}
}

func bodyRequest() contracts.CanonicalRequest {
	return contracts.CanonicalRequest{
		Model:    "deepseek-v4.1-flash",
		Messages: []contracts.Message{textMessage(contracts.RoleUser, "hi")},
		Stream:   true,
	}
}

func deepseekEntry() map[string]any {
	return map[string]any{"context_window": 1_000_000.0, "max_output_tokens": 393_216.0}
}

// A missing system prompt is injected as the default leading row.
func TestBodyInjectsASystemPromptWhenMissing(t *testing.T) {
	body, err := workbuddy.BuildBody(bodyRequest(), workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	messages := body["messages"].([]any)
	first := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != workbuddy.DefaultSystemPrompt {
		t.Fatalf("first = %v", first)
	}
	if messages[1].(map[string]any)["role"] != "user" {
		t.Fatalf("messages[1] = %v", messages[1])
	}
	if body["stream"] != true {
		t.Fatalf("stream = %v", body["stream"])
	}
	options := body["stream_options"].(map[string]any)
	if options["include_usage"] != true {
		t.Fatalf("stream_options = %v", options)
	}
}

// An existing system prompt is not duplicated.
func TestBodyDoesNotDuplicateAnExistingSystemPrompt(t *testing.T) {
	request := bodyRequest()
	request.Messages = []contracts.Message{
		textMessage(contracts.RoleSystem, "自定义系统提示"),
		textMessage(contracts.RoleUser, "hi"),
	}
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	messages := body["messages"].([]any)
	if messages[0].(map[string]any)["content"] != "自定义系统提示" {
		t.Fatalf("first = %v", messages[0])
	}
	if len(messages) != 2 {
		t.Fatalf("len = %d, want 2", len(messages))
	}
}

// Sampling fields ride through.
func TestBodyPassesSamplingFields(t *testing.T) {
	request := bodyRequest()
	request.MaxTokens = 64
	temperature := 0.3
	topP := 0.9
	request.Temperature = &temperature
	request.TopP = &topP
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["max_tokens"] != 64 {
		t.Fatalf("max_tokens = %v", body["max_tokens"])
	}
	if body["temperature"] != 0.3 || body["top_p"] != 0.9 {
		t.Fatalf("sampling = %v/%v", body["temperature"], body["top_p"])
	}
}

// response_format is forwarded.
func TestResponseFormatIsForwarded(t *testing.T) {
	request := bodyRequest()
	request.ResponseFormat = map[string]any{"type": "json_object"}
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	format := body["response_format"].(map[string]any)
	if format["type"] != "json_object" {
		t.Fatalf("response_format = %v", format)
	}
}

// parallel_tool_calls is only sent next to a tools array.
func TestParallelToolCallsNeedsTools(t *testing.T) {
	request := bodyRequest()
	request.Tools = []contracts.ToolDefinition{{
		Type: "function",
		Function: contracts.FunctionDefinition{
			Name: "Bash", Parameters: map[string]any{"type": "object"},
		},
	}}
	parallel := false
	request.ParallelToolCalls = &parallel
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["parallel_tool_calls"] != false {
		t.Fatalf("parallel_tool_calls = %v", body["parallel_tool_calls"])
	}
	// Without tools the field is not sent even when the client named it.
	without := bodyRequest()
	without.ParallelToolCalls = &parallel
	body, err = workbuddy.BuildBody(without, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if _, has := body["parallel_tool_calls"]; has {
		t.Fatal("parallel_tool_calls was sent without tools")
	}
}

// max_tokens defaults to the catalogue cap when the caller named none.
func TestMaxTokensDefaultsToTheCatalogueCap(t *testing.T) {
	body, err := workbuddy.BuildBody(bodyRequest(), workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["max_tokens"] != 393_216 {
		t.Fatalf("max_tokens = %v, want 393216", body["max_tokens"])
	}
}

// GPT-family max_tokens is clamped to sixteen.
func TestGPTMaxTokensIsClampedToSixteen(t *testing.T) {
	request := bodyRequest()
	request.Model = "gpt-6-luna"
	request.MaxTokens = 1
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["max_tokens"] != 16 {
		t.Fatalf("max_tokens = %v, want 16", body["max_tokens"])
	}
}

// An oversized prompt is rejected before the upstream.
func TestAnOversizedPromptIsRejectedBeforeTheUpstream(t *testing.T) {
	// deepseek-v4.1-flash has the widest window in the catalogue: 1M tokens in,
	// 393k out. At 0.6 token per Chinese character, 1.8M characters is ~1.08M
	// tokens.
	huge := strings.Repeat("字", 1_800_000)
	request := bodyRequest()
	request.Messages = []contracts.Message{textMessage(contracts.RoleUser, huge)}
	_, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err == nil {
		t.Fatal("the oversized prompt was accepted")
	}
	bodyErr, ok := err.(*workbuddy.BodyError)
	if !ok {
		t.Fatalf("err = %T, want *BodyError", err)
	}
	if bodyErr.Code != "context_too_long" {
		t.Fatalf("code = %q, want context_too_long", bodyErr.Code)
	}
	if !strings.Contains(bodyErr.Message, "1000000") {
		t.Fatalf("message = %q, want the 1000000 limit", bodyErr.Message)
	}
}

// An illegal image for a text-only model is refused before building.
func TestAnImageOnATextOnlyModelIsRefused(t *testing.T) {
	request := bodyRequest()
	request.Model = "glm-5.3"
	request.Messages = []contracts.Message{{
		Role: contracts.RoleUser, Content: strPtrT("看图"),
		Images: []contracts.ImageRef{{URL: "https://x/1.png"}},
	}}
	_, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err == nil {
		t.Fatal("the image was accepted on a text-only model")
	}
	bodyErr, ok := err.(*workbuddy.BodyError)
	if !ok || bodyErr.Code != "image_not_supported" {
		t.Fatalf("err = %v", err)
	}
}

// The operator prompt is applied with the chosen mode.
func TestTheOperatorPromptIsAppliedWithTheChosenMode(t *testing.T) {
	request := bodyRequest()
	request.Messages = []contracts.Message{
		textMessage(contracts.RoleSystem, "客户端提示"),
		textMessage(contracts.RoleUser, "hi"),
	}
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{
		Prompt: "运营提示", PromptMode: "append", CatalogEntry: deepseekEntry(),
	})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	first := body["messages"].([]any)[0].(map[string]any)
	if first["role"] != "system" || !strings.HasPrefix(first["content"].(string), "运营提示") {
		t.Fatalf("first = %v", first)
	}
	if !strings.Contains(first["content"].(string), "客户端提示") {
		t.Fatalf("first = %v, want the client prompt merged", first)
	}
}

// A rescue stage rewrites only the system prompt (it runs after the
// mandatory leading system row is added, so strip_system removes that one
// too — the upstream channel check is what the stage exists to bypass).
func TestARescueStageRewritesOnlyTheSystemPrompt(t *testing.T) {
	request := bodyRequest()
	request.Messages = []contracts.Message{
		textMessage(contracts.RoleSystem, "第一段\n\n第二段"),
		textMessage(contracts.RoleUser, "hi"),
	}
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{
		Stage: "strip_system", CatalogEntry: deepseekEntry(),
	})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	messages := body["messages"].([]any)
	for _, row := range messages {
		if row.(map[string]any)["role"] == "system" {
			t.Fatalf("a system row survived strip_system: %v", row)
		}
	}
	if len(messages) != 1 || messages[0].(map[string]any)["role"] != "user" {
		t.Fatalf("messages = %v, want just the user row", messages)
	}
}

// The thinking fields ride through only when the client asked for a level.
func TestTheThinkingFieldsRideThroughWhenRequested(t *testing.T) {
	request := bodyRequest()
	request.Thinking = contracts.ThinkingHigh
	request.Metadata.ReasoningRequested = true
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %v", body["reasoning_effort"])
	}
	thinking := body["thinking"].(map[string]any)
	if thinking["type"] != "enabled" {
		t.Fatalf("thinking = %v", thinking)
	}
	// Not requested: the fields stay off the body.
	unrequested := bodyRequest()
	unrequested.Thinking = contracts.ThinkingHigh
	body, err = workbuddy.BuildBody(unrequested, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if _, has := body["reasoning_effort"]; has {
		t.Fatal("reasoning_effort was sent without a client-requested level")
	}
}

// Tools are cleaned and filtered before they ride on the body.
func TestToolsAreCleanedAndFiltered(t *testing.T) {
	request := bodyRequest()
	request.Tools = []contracts.ToolDefinition{
		{Type: "function", Function: contracts.FunctionDefinition{
			Name: "read", Parameters: map[string]any{"$schema": "x", "type": "object"},
		}},
		{Type: "function", Function: contracts.FunctionDefinition{Name: "mcp.bad"}},
	}
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	tools := body["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %d, want 1 (the dotted name dropped)", len(tools))
	}
	params := tools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if _, has := params["$schema"]; has {
		t.Fatal("$schema survived into the body")
	}
}

// tool_choice "none" removes the tool table itself.
func TestToolChoiceNoneRemovesTheToolTable(t *testing.T) {
	request := bodyRequest()
	request.Tools = []contracts.ToolDefinition{{Type: "function", Function: contracts.FunctionDefinition{Name: "read"}}}
	request.ToolChoice = "none"
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if _, has := body["tools"]; has {
		t.Fatal("tools were sent despite tool_choice none")
	}
}

// The compaction hook runs after the leading system row and rescue stage.
func TestTheCompactionHookRunsLate(t *testing.T) {
	request := bodyRequest()
	request.Messages = []contracts.Message{
		textMessage(contracts.RoleSystem, "第一段\n\n第二段"),
		textMessage(contracts.RoleUser, "hi"),
	}
	request.Thinking = contracts.ThinkingOff
	sawStage := false
	hook := func(messages []any, contextWindow, maxOutputTokens int) []any {
		for _, row := range messages {
			if object, ok := row.(map[string]any); ok {
				if content, ok := object["content"].(string); ok && content == "第一段" {
					sawStage = true
				}
			}
		}
		return messages
	}
	_, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{
		Stage: "split_system", CatalogEntry: deepseekEntry(), Compress: hook,
	})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if !sawStage {
		t.Fatal("the compaction hook ran before the rescue stage")
	}
}

// Empty stop entries are dropped; a bare list still rides.
func TestStopEntriesAreCleaned(t *testing.T) {
	request := bodyRequest()
	request.Stop = []string{"", "END"}
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	stops := body["stop"].([]string)
	if len(stops) != 1 || stops[0] != "END" {
		t.Fatalf("stop = %v", stops)
	}
	// All-empty stop is dropped entirely.
	empty := bodyRequest()
	empty.Stop = []string{""}
	body, err = workbuddy.BuildBody(empty, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	if _, has := body["stop"]; has {
		t.Fatal("an all-empty stop was sent")
	}
}

// A broken tool pairing in the incoming history is repaired on the way out.
func TestBrokenPairingIsRepairedOnTheWayOut(t *testing.T) {
	request := bodyRequest()
	request.Messages = []contracts.Message{
		textMessage(contracts.RoleUser, "hi"),
		{Role: contracts.RoleTool, ToolCallID: "c1", Content: strPtrT("orphan")},
	}
	body, err := workbuddy.BuildBody(request, workbuddy.BodyOptions{CatalogEntry: deepseekEntry()})
	if err != nil {
		t.Fatalf("BuildBody: %v", err)
	}
	messages := body["messages"].([]any)
	for _, row := range messages {
		if row.(map[string]any)["role"] == "tool" {
			t.Fatalf("the orphan tool row survived: %v", row)
		}
	}
	if len(messages) != 2 {
		t.Fatalf("len = %d, want 2", len(messages))
	}
}

func strPtrT(text string) *string { return &text }
