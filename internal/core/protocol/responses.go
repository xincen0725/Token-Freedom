package protocol

import (
	"strconv"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ParseResponsesRequest maps an OpenAI responses body onto the canonical
// request, mirroring legacy _responses_input/_responses_tools.
func ParseResponsesRequest(data map[string]any, sessionKey string) (contracts.CanonicalRequest, error) {
	model, err := requireModel(data)
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	var messages []contracts.Message
	if instructions, ok := data["instructions"].(string); ok && instructions != "" {
		messages = append(messages, contracts.Message{
			Role:    contracts.RoleSystem,
			Content: &instructions,
		})
	} else if data["instructions"] != nil {
		return contracts.CanonicalRequest{}, fail("instructions must be a string")
	}

	input, err := responsesInput(data["input"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}
	messages = append(messages, input...)

	tools, err := responsesTools(data["tools"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	stream, err := asBool(data, "stream")
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	reasoning, _ := data["reasoning"].(map[string]any)
	effort := any(nil)
	if reasoning != nil {
		effort = reasoning["effort"]
	}

	metadata := map[string]any{}
	if m, ok := data["metadata"].(map[string]any); ok {
		metadata = m
	}

	sessionID := sessionKey
	if sessionID == "" {
		sessionID = bodySessionKey(data)
	}

	maxTokens := 0
	if v, ok := numValue(data["max_output_tokens"]); ok && v > 0 {
		maxTokens = int(v)
	}

	return buildRequest(contracts.CanonicalRequest{
		Model:       model,
		Messages:    messages,
		Tools:       tools,
		Stream:      stream,
		Thinking:    thinkingFromEffort(effort),
		MaxTokens:   maxTokens,
		Temperature: optionalFloat(data["temperature"]),
		TopP:        optionalFloat(data["top_p"]),
		Metadata: contracts.RequestMetadata{
			User:               userID(metadata),
			Client:             "openai.responses",
			SessionID:          sessionID,
			ReasoningRequested: reasoning != nil && hasKey(reasoning, "effort"),
		},
	})
}

// responsesContent accepts the string, array-of-parts or nil forms.
func responsesContent(raw any) (string, []contracts.ImageRef, error) {
	switch v := raw.(type) {
	case string:
		return v, nil, nil
	case []any:
		return contentParts(v, "input.content")
	case nil:
		return "", nil, nil
	default:
		return "", nil, fail("input content must be a string or array")
	}
}

func responsesInput(raw any) ([]contracts.Message, error) {
	if s, ok := raw.(string); ok {
		return []contracts.Message{{Role: contracts.RoleUser, Content: &s}}, nil
	}
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, fail("input must be a string or a non-empty array")
	}
	var messages []contracts.Message
	for index, item := range items {
		switch v := item.(type) {
		case string:
			messages = append(messages, contracts.Message{Role: contracts.RoleUser, Content: &v})
			continue
		case map[string]any:
			switch v["type"] {
			case "function_call":
				name, _ := v["name"].(string)
				if name == "" {
					return nil, fail("function_call requires name")
				}
				args, err := toolArguments(v["arguments"], "function_call.arguments")
				if err != nil {
					return nil, err
				}
				if args == "" {
					args = "{}"
				}
				callID, _ := v["call_id"].(string)
				if callID == "" {
					callID = "call_" + strconv.Itoa(index)
				}
				messages = append(messages, contracts.Message{
					Role: contracts.RoleAssistant,
					ToolCalls: []contracts.ToolCall{{
						ID:   callID,
						Type: "function",
						Function: contracts.FunctionCall{
							Name:      name,
							Arguments: args,
						},
					}},
				})
			case "function_call_output":
				callID, _ := v["call_id"].(string)
				if callID == "" {
					return nil, fail("function_call_output requires call_id")
				}
				text, _, err := responsesContent(v["output"])
				if err != nil {
					return nil, err
				}
				messages = append(messages, contracts.Message{
					Role:       contracts.RoleTool,
					Content:    &text,
					ToolCallID: callID,
				})
			case "message", nil:
				// Shapeless message items fall here when input items carry
				// role without type (legacy accepts {"role":..., "content":...}).
				role, _ := v["role"].(string)
				if role == "developer" {
					role = "system"
				}
				if role != "system" && role != "user" && role != "assistant" {
					return nil, fail("input[%d].role is invalid", index)
				}
				text, images, err := responsesContent(v["content"])
				if err != nil {
					return nil, err
				}
				var contentPtr *string
				if text != "" {
					contentPtr = &text
				}
				message := contracts.Message{
					Role:    contracts.Role(role),
					Content: contentPtr,
					Images:  images,
				}
				if role == "assistant" {
					// Legacy: raw_reasoning = item.get("reasoning_content") or
					// item.get("reasoning"); kept only when it is a non-empty
					// string. The `or` picks the first truthy value before the
					// isinstance check, so a non-string truthy spelling does
					// not fall through to the other key.
					rawReasoning := v["reasoning_content"]
					if !pyTruthyResponse(rawReasoning) {
						rawReasoning = v["reasoning"]
					}
					if reasoning, ok := rawReasoning.(string); ok && reasoning != "" {
						message.ReasoningContent = reasoning
					}
				}
				messages = append(messages, message)
			default:
				return nil, fail("unsupported input item: %q", v["type"])
			}
		default:
			return nil, fail("input[%d] must be an object", index)
		}
	}
	return messages, nil
}

// pyTruthyResponse mirrors Python truthiness for decoded JSON values, used
// where the legacy expression is `a or b` (reasoning_content or reasoning).
func pyTruthyResponse(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case []any:
		return len(typed) > 0
	case map[string]any:
		return len(typed) > 0
	}
	return true
}

// responsesTools mirrors legacy _responses_tools (type defaulted to function).
func responsesTools(raw any) ([]contracts.ToolDefinition, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fail("tools must be an array")
	}
	var tools []contracts.ToolDefinition
	for index, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fail("tools[%d] must be an object", index)
		}
		if t, _ := obj["type"].(string); t != "" && t != "function" {
			return nil, fail("tools[%d] type %q is not supported", index, t)
		}
		name, _ := obj["name"].(string)
		if name == "" {
			return nil, fail("tools[%d].name is required", index)
		}
		parameters, _ := obj["parameters"].(map[string]any)
		if parameters == nil {
			parameters = map[string]any{}
		}
		description, _ := obj["description"].(string)
		tools = append(tools, contracts.ToolDefinition{
			Type: "function",
			Function: contracts.FunctionDefinition{
				Name:        name,
				Description: description,
				Parameters:  parameters,
			},
		})
	}
	if len(tools) == 0 {
		return nil, nil
	}
	return tools, nil
}
