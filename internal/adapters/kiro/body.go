package kiro

import (
	"crypto/rand"
	"encoding/json"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// TextOf flattens a content field (string, *string or content-block list) to
// plain text — the legacy _text_of rule: strings pass through, blocks of
// type text and bare strings concatenate.
func TextOf(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	if ps, ok := content.(*string); ok {
		if ps == nil {
			return ""
		}
		return *ps
	}
	blocks, ok := content.([]any)
	if !ok {
		return ""
	}
	parts := []string{}
	for _, block := range blocks {
		switch t := block.(type) {
		case string:
			parts = append(parts, t)
		case map[string]any:
			if t["type"] == "text" {
				parts = append(parts, asStrKiro(t["text"]))
			}
		}
	}
	return strings.Join(parts, "")
}

// SystemOf joins the request's system messages with "\n\n".
func SystemOf(request *contracts.CanonicalRequest) string {
	parts := []string{}
	for _, message := range request.Messages {
		if message.Role == contracts.RoleSystem {
			if text := TextOf(message.Content); text != "" {
				parts = append(parts, text)
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// UpstreamModelName is the public id -> runtime id mapping (identity for
// kiro: the catalogue records runtime ids verbatim).
func UpstreamModelName(model string) string { return model }

// AssistantToolUses converts OpenAI tool_calls to runtime toolUses; a
// malformed argument string is kept raw (the caller's bug to see).
func AssistantToolUses(message contracts.Message) []map[string]any {
	uses := []map[string]any{}
	for _, call := range message.ToolCalls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			continue
		}
		raw := call.Function.Arguments
		var parsed any = raw
		if raw != "" {
			var decoded any
			if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
				parsed = decoded
			} else {
				parsed = raw
			}
		} else {
			parsed = map[string]any{}
		}
		uses = append(uses, map[string]any{
			"name":      name,
			"toolUseId": call.ID,
			"input":     parsed,
		})
	}
	return uses
}

// ToolSpecs maps canonical tool definitions to the runtime's
// toolSpecification shape (inputSchema wrapped under "json").
func ToolSpecs(request *contracts.CanonicalRequest) []map[string]any {
	specs := []map[string]any{}
	for _, tool := range request.Tools {
		specs = append(specs, map[string]any{
			"toolSpec": map[string]any{
				"name":        tool.Function.Name,
				"description": tool.Function.Description,
				"inputSchema": map[string]any{"json": tool.Function.Parameters},
			},
		})
	}
	return specs
}

// BuildBody renders the generateAssistantResponse body from a canonical
// request. conversationID, when empty, is filled with a fresh uuid.
//
// The shape rules are the measured ones: profileArn rides at the top level;
// currentMessage is the last user turn; history excludes the current turn by
// identity; every user turn names a model; the system prompt is prepended to
// the current user turn and editorState is never sent.
func BuildBody(request *contracts.CanonicalRequest, account *Account, conversationID string) map[string]any {
	modelName := UpstreamModelName(request.Model)
	history := []map[string]any{}
	for _, message := range request.Messages {
		switch message.Role {
		case contracts.RoleSystem:
			continue
		case contracts.RoleUser:
			history = append(history, map[string]any{
				"userInputMessage": map[string]any{
					"content": TextOf(message.Content),
					"modelId": modelName,
					"origin":  "AI_EDITOR",
				},
			})
		case contracts.RoleTool:
			attachToolResult(&history, TextOf(message.Content))
		case contracts.RoleAssistant:
			entry := map[string]any{
				"assistantResponseMessage": map[string]any{
					"content": TextOf(message.Content),
				},
			}
			if calls := AssistantToolUses(message); len(calls) > 0 {
				entry["assistantResponseMessage"].(map[string]any)["toolUses"] = calls
			}
			history = append(history, entry)
		}
	}

	currentIndex := lastUserIndex(history)
	if currentIndex == -1 {
		history = append(history, map[string]any{
			"userInputMessage": map[string]any{
				"content": "", "modelId": modelName, "origin": "AI_EDITOR",
			},
		})
		currentIndex = len(history) - 1
	}
	current := history[currentIndex]["userInputMessage"].(map[string]any)
	if asStrKiro(current["modelId"]) == "" {
		current["modelId"] = modelName
	}
	system := SystemOf(request)
	if system != "" {
		context, _ := current["userInputMessageContext"].(map[string]any)
		if context == nil {
			context = map[string]any{}
			current["userInputMessageContext"] = context
		}
		delete(context, "editorState") // measured 400 REQUEST_BODY_INVALID
		current["content"] = system + "\n\n" + asStrKiro(current["content"])
	}
	if specs := ToolSpecs(request); len(specs) > 0 {
		context, _ := current["userInputMessageContext"].(map[string]any)
		if context == nil {
			context = map[string]any{}
			current["userInputMessageContext"] = context
		}
		context["tools"] = specs
	}

	bodyHistory := make([]map[string]any, 0, len(history)-1)
	for index, turn := range history {
		if index != currentIndex {
			bodyHistory = append(bodyHistory, turn)
		}
	}
	body := map[string]any{
		"profileArn": account.ProfileARN,
		"conversationState": map[string]any{
			"chatTriggerType": "MANUAL",
			"conversationId":  firstNonEmpty(conversationID, uuidHex()),
			"currentMessage":  history[currentIndex],
			"history":         bodyHistory,
		},
	}
	// Backstop: every user turn must name a model, or the runtime rejects the
	// whole request with "Invalid model ID".
	for _, turn := range history {
		userInput, ok := turn["userInputMessage"].(map[string]any)
		if ok && asStrKiro(userInput["modelId"]) == "" {
			userInput["modelId"] = modelName
		}
	}
	return body
}

// attachToolResult folds a tool result into an accumulated pending user turn
// (upstream has no standalone tool turn).
func attachToolResult(history *[]map[string]any, content string) {
	turn := map[string]any{
		"userInputMessage": map[string]any{
			"content": "",
			"origin":  "AI_EDITOR",
			"userInputMessageContext": map[string]any{
				"toolResults": []any{content},
			},
		},
	}
	*history = append(*history, turn)
}

func lastUserIndex(history []map[string]any) int {
	for index := len(history) - 1; index >= 0; index-- {
		if _, ok := history[index]["userInputMessage"]; ok {
			return index
		}
	}
	return -1
}

func asStrKiro(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case *string:
		if t == nil {
			return ""
		}
		return *t
	default:
		return ""
	}
}

// uuidHex returns a uuid4-shaped hex string for the conversation id.
func uuidHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 32)
	for i, v := range b {
		out[i*2] = hexDigits[v>>4]
		out[i*2+1] = hexDigits[v&0x0f]
	}
	return string(out)
}
