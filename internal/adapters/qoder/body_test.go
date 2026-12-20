package qoder_test

import (
	"encoding/json"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/qoder"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Legacy test_build_body_overwrites_ids_and_model, ported 1:1 against
// the shipped catalogue (load_catalog()).
func TestBuildBodyOverwritesIDsAndModel(t *testing.T) {
	account := testAccount()
	request := contracts.CanonicalRequest{
		Model:  "Qwen3.8-Flash",
		Stream: true,
		Messages: []contracts.Message{
			{Role: contracts.RoleSystem, Content: strPq("be brief")},
			{Role: contracts.RoleUser, Content: strPq("hi")},
		},
	}
	catalog := qoder.LoadCatalog("")
	body, modelKey := qoder.BuildBody(request, account, catalog, nil, nil)
	if modelKey != "qfmodel" {
		t.Errorf("model key: %s", modelKey)
	}
	if body["stream"] != true {
		t.Errorf("stream: %v", body["stream"])
	}
	if body["agent_id"] != "agent_common" {
		t.Errorf("agent_id: %v", body["agent_id"])
	}
	if body["request_id"] == nil || body["session_id"] == nil {
		t.Errorf("request/session ids blank")
	}
	config, _ := body["model_config"].(map[string]any)
	if config["key"] != "qfmodel" {
		t.Errorf("model_config.key: %v", config["key"])
	}
	if config["display_name"] != "Qwen3.8-Flash" {
		t.Errorf("model_config.display_name: %v", config["display_name"])
	}
	messages, _ := body["messages"].([]any)
	if len(messages) < 2 {
		t.Fatalf("messages: %d", len(messages))
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" {
		t.Errorf("messages[0].role: %v", first["role"])
	}
	last, _ := messages[len(messages)-1].(map[string]any)
	if last["content"] != "hi" {
		t.Errorf("last content: %v", last["content"])
	}
	context, _ := body["chat_context"].(map[string]any)
	textBlock, _ := context["text"].(map[string]any)
	if textBlock["text"] != "hi" {
		t.Errorf("chat_context.text.text: %v", textBlock["text"])
	}
}

// Legacy test_model_key_resolves_display_name_and_default, ported 1:1.
func TestModelKeyResolvesDisplayNameAndDefault(t *testing.T) {
	catalog := qoder.LoadCatalog("")
	if got := qoder.ModelKeyFor("Qwen3.8-Flash", catalog); got != "qfmodel" {
		t.Errorf("display name: %s", got)
	}
	if got := qoder.ModelKeyFor("qfmodel", catalog); got != "qfmodel" {
		t.Errorf("alias key: %s", got)
	}
	if got := qoder.ModelKeyFor("Qwen3.8-Max", catalog); got != "qmodel_38max" {
		t.Errorf("max display name: %s", got)
	}
	fallback := qoder.ModelKeyFor("no-such-model", catalog)
	if _, ok := catalog[fallback]; !ok {
		t.Errorf("fallback %q not in catalog", fallback)
	}
}

// Legacy test_tools_are_sent_with_strict_false, ported 1:1.
func TestToolsAreSentWithStrictFalse(t *testing.T) {
	account := testAccount()
	request := contracts.CanonicalRequest{
		Model:    "Qwen3.8-Flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPq("hi")}},
		Tools: []contracts.ToolDefinition{
			qoderTool("WebFetch", "fetch pages", nil),
		},
	}
	body, _ := qoder.BuildBody(request, account, qoder.LoadCatalog(""), nil, nil)
	tools, _ := body["tools"].([]map[string]any)
	if len(tools) != 1 {
		t.Fatalf("tools: %d", len(tools))
	}
	function, _ := tools[0]["function"].(map[string]any)
	if function["strict"] != false {
		t.Errorf("strict: %v", function["strict"])
	}
}

// Legacy test_a_tool_without_parameters_gets_the_empty_object_schema,
// ported 1:1.
func TestAToolWithoutParametersGetsTheEmptyObjectSchema(t *testing.T) {
	account := testAccount()
	request := contracts.CanonicalRequest{
		Model:    "Qwen3.8-Flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPq("hi")}},
		Tools: []contracts.ToolDefinition{
			{Type: "function", Function: contracts.FunctionDefinition{Name: "Ping", Description: "d"}},
		},
	}
	body, _ := qoder.BuildBody(request, account, qoder.LoadCatalog(""), nil, nil)
	tools, _ := body["tools"].([]map[string]any)
	function, _ := tools[0]["function"].(map[string]any)
	parameters := function["parameters"]
	want := map[string]any{"type": "object", "properties": map[string]any{}}
	if !jsonEqual(parameters, want) {
		t.Errorf("parameters: %v", parameters)
	}
}

// Legacy test_a_tool_with_an_illegal_name_is_dropped, ported 1:1.
func TestAToolWithAnIllegalNameIsDropped(t *testing.T) {
	account := testAccount()
	request := contracts.CanonicalRequest{
		Model:    "Qwen3.8-Flash",
		Messages: []contracts.Message{{Role: contracts.RoleUser, Content: strPq("hi")}},
		Tools: []contracts.ToolDefinition{
			qoderTool("good_tool", "", nil),
			qoderTool("bad tool!", "", nil),
		},
	}
	body, _ := qoder.BuildBody(request, account, qoder.LoadCatalog(""), nil, nil)
	tools, _ := body["tools"].([]map[string]any)
	if len(tools) != 1 {
		t.Fatalf("tools after drop: %d", len(tools))
	}
	function, _ := tools[0]["function"].(map[string]any)
	if function["name"] != "good_tool" {
		t.Errorf("name: %v", function["name"])
	}
}

func qoderTool(name, description string, parameters map[string]any) contracts.ToolDefinition {
	return contracts.ToolDefinition{
		Type: "function",
		Function: contracts.FunctionDefinition{
			Name: name, Description: description, Parameters: parameters,
		},
	}
}

func strPq(text string) *string { return &text }

func jsonEqual(got, want any) bool {
	gotRaw, _ := json.Marshal(got)
	wantRaw, _ := json.Marshal(want)
	return string(gotRaw) == string(wantRaw)
}
