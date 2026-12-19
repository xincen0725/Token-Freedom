package protocol

import (
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ParseMessagesRequest maps an Anthropic messages body onto the canonical
// request. Legacy behaviour (legacy _messages_system/_messages_tools/
// _messages_messages) is pinned verbatim.
func ParseMessagesRequest(data map[string]any, sessionKey string) (contracts.CanonicalRequest, error) {
	model, err := requireModel(data)
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	var messages []contracts.Message
	system, err := messagesSystem(data["system"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}
	if system != "" {
		messages = append(messages, contracts.Message{
			Role:    contracts.RoleSystem,
			Content: &system,
		})
	}
	rest, err := messagesMessages(data["messages"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}
	messages = append(messages, rest...)

	tools, err := messagesTools(data["tools"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	stream, err := asBool(data, "stream")
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	thinking := contracts.ThinkingOff
	if t, ok := data["thinking"].(map[string]any); ok && t["type"] == "enabled" {
		thinking = contracts.ThinkingMedium
	}

	stop, err := messagesStop(data["stop_sequences"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	metadata := map[string]any{}
	if m, ok := data["metadata"].(map[string]any); ok {
		metadata = m
	}

	sessionID := sessionKey
	if sessionID == "" {
		sessionID = bodySessionKey(data)
	}

	return buildRequest(contracts.CanonicalRequest{
		Model:       model,
		Messages:    messages,
		Tools:       tools,
		Stream:      stream,
		Thinking:    thinking,
		MaxTokens:   legacyMaxTokens(data),
		Temperature: optionalFloat(data["temperature"]),
		TopP:        optionalFloat(data["top_p"]),
		Stop:        stop,
		Metadata: contracts.RequestMetadata{
			User:               userID(metadata),
			Client:             "anthropic.messages",
			SessionID:          sessionID,
			ReasoningRequested: hasKey(data, "thinking"),
		},
	})
}

func userID(metadata map[string]any) string {
	if id, ok := metadata["user_id"].(string); ok {
		return id
	}
	return ""
}

// messagesSystem accepts either a string or an array of text blocks.
func messagesSystem(raw any) (string, error) {
	switch v := raw.(type) {
	case nil:
		return "", nil
	case string:
		return v, nil
	case []any:
		text, images, err := contentParts(v, "system")
		if err != nil {
			return "", err
		}
		if len(images) > 0 {
			return "", fail("system does not accept images")
		}
		return text, nil
	default:
		return "", fail("system must be a string or an array of text blocks")
	}
}

// messagesTools parses the Anthropic tool shape (name + input_schema).
func messagesTools(raw any) ([]contracts.ToolDefinition, error) {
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
		name, _ := obj["name"].(string)
		if name == "" {
			return nil, fail("tools[%d].name is required", index)
		}
		schema, _ := obj["input_schema"].(map[string]any)
		if schema == nil {
			schema = map[string]any{}
		}
		description, _ := obj["description"].(string)
		tools = append(tools, contracts.ToolDefinition{
			Type: "function",
			Function: contracts.FunctionDefinition{
				Name:        name,
				Description: description,
				Parameters:  schema,
			},
		})
	}
	if len(tools) == 0 {
		return nil, nil
	}
	return tools, nil
}

func messagesStop(raw any) ([]string, error) {
	if raw == nil {
		return nil, nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fail("stop_sequences must be an array")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, fail("stop_sequences must be an array")
		}
		out = append(out, s)
	}
	return out, nil
}

// messagesMessages expands Anthropic content blocks (text / tool_use /
// tool_result / image) into canonical messages. A user message carrying
// tool_results splits: the user message keeps text/images, results become
// their own tool messages.
func messagesMessages(raw any) ([]contracts.Message, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, fail("messages must be a non-empty array")
	}
	var result []contracts.Message
	for index, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fail("messages[%d] must be an object", index)
		}
		role, _ := obj["role"].(string)
		if role != "user" && role != "assistant" {
			return nil, fail("messages[%d].role must be user or assistant", index)
		}

		if content, isStr := obj["content"].(string); isStr {
			result = append(result, contracts.Message{
				Role:    contracts.Role(role),
				Content: &content,
			})
			continue
		}

		blocks, ok := obj["content"].([]any)
		if !ok {
			return nil, fail("messages[%d].content must be string or array", index)
		}

		var textParts []string
		var images []contracts.ImageRef
		var toolCalls []contracts.ToolCall
		var toolResults []contracts.Message
		for blockIndex, blockRaw := range blocks {
			block, ok := blockRaw.(map[string]any)
			if !ok {
				return nil, fail("messages[%d].content[%d] invalid", index, blockIndex)
			}
			switch block["type"] {
			case "text":
				text, isStr := block["text"].(string)
				if !isStr {
					return nil, fail("text block requires text")
				}
				textParts = append(textParts, text)
			case "tool_use":
				name, _ := block["name"].(string)
				if name == "" {
					return nil, fail("tool_use requires name")
				}
				args, err := toolArguments(block["input"], "tool_use.input")
				if err != nil {
					return nil, err
				}
				id, _ := block["id"].(string)
				toolCalls = append(toolCalls, contracts.ToolCall{
					ID:   id,
					Type: "function",
					Function: contracts.FunctionCall{
						Name:      name,
						Arguments: args,
					},
				})
			case "tool_result":
				toolUseID, _ := block["tool_use_id"].(string)
				if toolUseID == "" {
					return nil, fail("tool_result requires tool_use_id")
				}
				resultText, imagesFound, err := contentParts(block["content"], "tool_result.content")
				if err != nil {
					return nil, err
				}
				if len(imagesFound) > 0 {
					return nil, fail("tool_result.content does not accept images")
				}
				toolResults = append(toolResults, contracts.Message{
					Role:       contracts.RoleTool,
					Content:    &resultText,
					ToolCallID: toolUseID,
				})
			case "image":
				img, err := imageRef(block, "", blockIndex)
				if err != nil {
					return nil, err
				}
				images = append(images, img)
			case "document":
				return nil, fail("document content is not supported")
			default:
				return nil, fail("unsupported content block: %q", block["type"])
			}
		}

		text := strings.Join(textParts, "")
		if role == "assistant" {
			if text == "" && len(toolCalls) == 0 {
				return nil, fail("assistant message has no content")
			}
			var contentPtr *string
			if text != "" {
				contentPtr = &text
			}
			result = append(result, contracts.Message{
				Role:      contracts.RoleAssistant,
				Content:   contentPtr,
				ToolCalls: toolCalls,
				Images:    images,
			})
			continue
		}

		// user role
		if text != "" || len(images) > 0 {
			var contentPtr *string
			if text != "" {
				contentPtr = &text
			}
			result = append(result, contracts.Message{
				Role:    contracts.RoleUser,
				Content: contentPtr,
				Images:  images,
			})
		}
		result = append(result, toolResults...)
		if text == "" && len(images) == 0 && len(toolResults) == 0 {
			return nil, fail("user message has no content")
		}
	}
	return result, nil
}
