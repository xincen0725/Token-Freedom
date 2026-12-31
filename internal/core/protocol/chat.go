package protocol

import (
	"strconv"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ParseChatRequest maps an OpenAI chat.completions body onto the canonical
// request. All shape enforcement matches legacy _chat_messages/parse_chat_request.
func ParseChatRequest(data map[string]any, sessionKey string) (contracts.CanonicalRequest, error) {
	model, err := requireModel(data)
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	messages, err := chatMessages(data["messages"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	tools, err := chatTools(data["tools"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}
	if tools == nil {
		tools = orcaUITools(data)
	}

	stream, err := asBool(data, "stream")
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	stop, err := parseStop(data["stop"])
	if err != nil {
		return contracts.CanonicalRequest{}, err
	}

	maxTokens := legacyMaxTokens(data)
	// max_completion_tokens is what current OpenAI SDKs send; the upstream
	// only knows max_tokens, so read both spellings here.
	if completion, ok := numValue(data["max_completion_tokens"]); ok && maxTokens == 0 {
		maxTokens = int(completion)
	}

	temperature := optionalFloat(data["temperature"])
	topP := optionalFloat(data["top_p"])

	responseFormat := map[string]any(nil)
	if rf, ok := data["response_format"].(map[string]any); ok {
		responseFormat = rf
	}

	var parallelToolCalls *bool
	if _, present := data["parallel_tool_calls"]; present {
		if b, ok := data["parallel_tool_calls"].(bool); ok {
			parallelToolCalls = &b
		} else if data["parallel_tool_calls"] != nil {
			return contracts.CanonicalRequest{}, fail("parallel_tool_calls must be a boolean")
		}
	}

	sessionID := sessionKey
	if sessionID == "" {
		sessionID = bodySessionKey(data)
	}

	req := contracts.CanonicalRequest{
		Model:             model,
		Messages:          messages,
		Tools:             tools,
		Stream:            stream,
		Thinking:          thinkingFromEffort(data["reasoning_effort"]),
		MaxTokens:         maxTokens,
		Temperature:       temperature,
		TopP:              topP,
		Stop:              stop,
		ResponseFormat:    responseFormat,
		ParallelToolCalls: parallelToolCalls,
		ToolChoice:        data["tool_choice"],
		Metadata: contracts.RequestMetadata{
			User:               userIdentity(data["user"]),
			Client:             "chat.completions",
			SessionID:          sessionID,
			ReasoningRequested: hasKey(data, "reasoning_effort"),
			UIServer:           orcaUIServer(data),
		},
	}
	return buildRequest(req)
}

func hasKey(m map[string]any, key string) bool {
	_, ok := m[key]
	return ok
}

func legacyMaxTokens(data map[string]any) int {
	if v, ok := numValue(data["max_tokens"]); ok && v > 0 {
		return int(v)
	}
	return 0
}

func optionalFloat(v any) *float64 {
	f, ok := numValue(v)
	if !ok {
		return nil
	}
	out := f
	return &out
}

func numValue(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	default:
		return 0, false
	}
}

func parseStop(raw any) ([]string, error) {
	switch v := raw.(type) {
	case string:
		return []string{v}, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fail("stop must be a string or array")
			}
			out = append(out, s)
		}
		return out, nil
	case nil:
		return nil, nil
	default:
		return nil, fail("stop must be a string or array")
	}
}

// chatMessages mirrors legacy _chat_messages: role folding (developer→system),
// tool_call shape checks, and the empty-content rule that keeps "" for tool
// results but normalises other roles' "" into nil.
func chatMessages(raw any) ([]contracts.Message, error) {
	items, ok := raw.([]any)
	if !ok || len(items) == 0 {
		return nil, fail("messages must be a non-empty array")
	}
	messages := make([]contracts.Message, 0, len(items))
	for index, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fail("messages[%d] must be an object", index)
		}
		role, _ := obj["role"].(string)
		// OpenAI's newer developer role is the same thing as system.
		if role == "developer" {
			role = "system"
		}
		switch role {
		case "system", "user", "assistant", "tool":
		default:
			return nil, fail("messages[%d].role is invalid", index)
		}

		content, images, err := contentParts(obj["content"], "messages["+strconv.Itoa(index)+"].content")
		if err != nil {
			return nil, err
		}

		var toolCalls []contracts.ToolCall
		if obj["tool_calls"] != nil {
			if role != "assistant" {
				return nil, fail("tool_calls are only valid on assistant messages")
			}
			callItems, ok := obj["tool_calls"].([]any)
			if !ok {
				return nil, fail("tool_calls must be an array")
			}
			for callIndex, callRaw := range callItems {
				call, ok := callRaw.(map[string]any)
				if !ok {
					return nil, fail("tool_calls entries must be objects")
				}
				function, ok := call["function"].(map[string]any)
				if !ok {
					return nil, fail("tool_calls[].function is required")
				}
				name, _ := function["name"].(string)
				if name == "" {
					return nil, fail("tool_calls[].function.name is required")
				}
				args, err := toolArguments(function["arguments"], "tool_calls[].function.arguments")
				if err != nil {
					return nil, err
				}
				if args == "" {
					args = "{}"
				}
				id, _ := call["id"].(string)
				if id == "" {
					id = "call_" + strconv.Itoa(index) + "_" + strconv.Itoa(callIndex)
				}
				toolCalls = append(toolCalls, contracts.ToolCall{
					ID:   id,
					Type: "function",
					Function: contracts.FunctionCall{
						Name:      name,
						Arguments: args,
					},
				})
			}
		}

		if role == "tool" {
			toolCallID, _ := obj["tool_call_id"].(string)
			if toolCallID == "" {
				return nil, fail("tool messages require tool_call_id")
			}
			// An empty tool result is a real outcome, not "no content".
			messages = append(messages, contracts.Message{
				Role:       contracts.RoleTool,
				Content:    &content,
				ToolCallID: toolCallID,
			})
			continue
		}

		var contentPtr *string
		if content != "" {
			contentPtr = &content
		}
		message := contracts.Message{
			Role:    contracts.Role(role),
			Content: contentPtr,
			Images:  images,
		}
		if role == "assistant" {
			// Clients spell the replayed reasoning either reasoning_content
			// (DeepSeek/dsh) or reasoning (OpenRouter/GLM); first non-empty
			// string wins.
			for _, key := range []string{"reasoning_content", "reasoning"} {
				if candidate, ok := obj[key].(string); ok && candidate != "" {
					message.ReasoningContent = candidate
					break
				}
			}
		}
		if name, _ := obj["name"].(string); name != "" {
			message.Name = name
		}
		if len(toolCalls) > 0 {
			message.ToolCalls = toolCalls
		}
		messages = append(messages, message)
	}
	return messages, nil
}
