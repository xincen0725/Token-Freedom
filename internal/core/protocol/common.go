// Package protocol parses the three public wire formats into the canonical
// IR. Every shape check below is pinned by the legacy behaviour contract
// (legacy tests/test_protocols.py, 653 lines, P2 baseline green).
package protocol

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

type ParseError struct{ msg string }

func (e *ParseError) Error() string { return e.msg }

func fail(format string, args ...any) error {
	return &ParseError{fmt.Sprintf(format, args...)}
}

// IsInvalid reports whether err is a client-side wire rejection (4xx class)
// as opposed to any other failure.
func IsInvalid(err error) bool {
	_, ok := err.(*ParseError)
	return ok
}

func requireDict(v any) (map[string]any, error) {
	if m, ok := v.(map[string]any); ok {
		return m, nil
	}
	return nil, fail("request body must be a JSON object")
}

func requireModel(body map[string]any) (string, error) {
	model, ok := body["model"].(string)
	if !ok || strings.TrimSpace(model) == "" {
		return "", fail("model is required")
	}
	return strings.TrimSpace(model), nil
}

// SessionKeyFromHeaders mirrors the legacy precedence list, most specific
// first; x-request-id is deliberately absent (changes per turn).
var sessionHeaders = []string{
	"x-session-affinity",
	"x-conversation-id",
	"conversation-id",
	"x-session-id",
	"session-id",
	"x-client-request-id",
}

func SessionKeyFromHeaders(headers map[string]string) string {
	for _, name := range sessionHeaders {
		for key, value := range headers {
			if !strings.EqualFold(key, name) {
				continue
			}
			if text := strings.TrimSpace(value); text != "" {
				return text
			}
		}
	}
	return ""
}

func bodySessionKey(data map[string]any) string {
	for _, name := range []string{"conversation_id", "session_id"} {
		if v, ok := data[name].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if metadata, ok := data["metadata"].(map[string]any); ok {
		for _, name := range []string{"conversation_id", "session_id"} {
			if v, ok := metadata[name].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return ""
}

// thinkingFromEffort maps OpenAI reasoning_effort onto the canonical tier;
// unknown spellings stay OFF.
func thinkingFromEffort(effort any) contracts.ThinkingLevel {
	s, ok := effort.(string)
	if !ok {
		return contracts.ThinkingOff
	}
	name := strings.ToLower(strings.TrimSpace(s))
	if contracts.ValidThinkingLevel(name) {
		return contracts.ThinkingLevel(name)
	}
	return contracts.ThinkingOff
}

func asBool(body map[string]any, key string) (bool, error) {
	v, ok := body[key]
	if !ok || v == nil {
		return false, nil
	}
	b, isBool := v.(bool)
	if !isBool {
		return false, fail("%s must be a boolean", key)
	}
	return b, nil
}

// contentParts splits a wire content value into text and images, the same
// split legacy _content_parts performs. A string passes through as plain text;
// nil (assistant tool-call turns send content:null) is empty.
func contentParts(value any, param string) (string, []contracts.ImageRef, error) {
	if s, ok := value.(string); ok {
		return s, nil, nil
	}
	if value == nil {
		return "", nil, nil
	}
	parts, ok := value.([]any)
	if !ok {
		return "", nil, fail("%s must be a string or an array", param)
	}
	var chunks []string
	var images []contracts.ImageRef
	for index, part := range parts {
		switch p := part.(type) {
		case string:
			chunks = append(chunks, p)
			continue
		case map[string]any:
			partType, _ := p["type"].(string)
			switch partType {
			case "text", "input_text", "output_text":
				text, isStr := p["text"].(string)
				if !isStr {
					return "", nil, fail("%s[%d].text must be a string", param, index)
				}
				chunks = append(chunks, text)
			case "image_url", "input_image", "image":
				img, err := imageRef(p, param, index)
				if err != nil {
					return "", nil, err
				}
				images = append(images, img)
			default:
				return "", nil, fail("unsupported content part: %q", partType)
			}
		default:
			return "", nil, fail("%s[%d] must be an object", param, index)
		}
	}
	return strings.Join(chunks, ""), images, nil
}

// imageRef accepts the three shapes clients actually send for one image.
func imageRef(part map[string]any, param string, index int) (contracts.ImageRef, error) {
	raw := part["image_url"]
	if raw == nil {
		raw = part["url"]
	}
	if raw == nil {
		raw = part["source"]
	}
	detail, _ := part["detail"].(string)
	if detail == "" {
		detail = "auto"
	}
	if source, ok := raw.(map[string]any); ok {
		// Anthropic: {"type":"image","source":{"type":"base64","media_type":..,"data":..}}
		if source["type"] == "base64" {
			if data, isStr := source["data"].(string); isStr && data != "" {
				media, _ := source["media_type"].(string)
				if media == "" {
					media = "image/png"
				}
				return contracts.ImageRef{
					URL:    fmt.Sprintf("data:%s;base64,%s", media, data),
					Detail: detail,
				}, nil
			}
		}
		raw = source["url"]
	}
	url, isStr := raw.(string)
	if !isStr || strings.TrimSpace(url) == "" {
		return contracts.ImageRef{}, fail("%s[%d] image has no url", param, index)
	}
	url = strings.TrimSpace(url)
	// Legacy ImageRef validator: the URL must be a data: URI, an http(s) URL
	// or a file: URI; anything else (a bare relative name like "x") is a 400.
	if !strings.HasPrefix(url, "data:") &&
		!strings.HasPrefix(url, "http://") &&
		!strings.HasPrefix(url, "https://") &&
		!strings.HasPrefix(url, "file:") {
		return contracts.ImageRef{}, fail("%s[%d] image url must be a data: URI, an http(s) URL, or a file: URI", param, index)
	}
	return contracts.ImageRef{URL: url, Detail: detail}, nil
}

// chatTools parses the OpenAI-shaped tools array (type:"function" only).
func chatTools(raw any) ([]contracts.ToolDefinition, error) {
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
		function, ok := obj["function"].(map[string]any)
		if !ok {
			return nil, fail("tools[%d].function is required", index)
		}
		name, _ := function["name"].(string)
		if name == "" {
			return nil, fail("tools[%d].function.name is required", index)
		}
		parameters, _ := function["parameters"].(map[string]any)
		if parameters == nil {
			parameters = map[string]any{}
		}
		description, _ := function["description"].(string)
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

// orcaUIServer returns the uiServer key the client published its tools under.
func orcaUIServer(data map[string]any) string {
	user, ok := data["user"].(map[string]any)
	if !ok {
		return ""
	}
	setting, ok := user["setting"].(map[string]any)
	if !ok {
		return ""
	}
	if selected, ok := setting["selectedUITools"].(map[string]any); ok {
		for key, names := range selected {
			if nameList, isList := names.([]any); isList && key != "" && len(nameList) > 0 {
				return key
			}
		}
	}
	if servers, ok := setting["uiServers"].([]any); ok {
		for _, s := range servers {
			if name, isStr := s.(string); isStr && name != "" {
				return name
			}
		}
	}
	return ""
}

// orcaUITools recovers tool names an OrcaTerm client sent in user.setting
// (no schema available — parameters stay empty, honestly).
func orcaUITools(data map[string]any) []contracts.ToolDefinition {
	user, ok := data["user"].(map[string]any)
	if !ok {
		return nil
	}
	setting, ok := user["setting"].(map[string]any)
	if !ok {
		return nil
	}
	selected, ok := setting["selectedUITools"].(map[string]any)
	if !ok {
		return nil
	}
	var tools []contracts.ToolDefinition
	seen := map[string]bool{}
	for _, namesRaw := range selected {
		names, isList := namesRaw.([]any)
		if !isList {
			continue
		}
		for _, n := range names {
			name, isStr := n.(string)
			if !isStr {
				continue
			}
			key := strings.TrimSpace(name)
			if key == "" || seen[key] {
				continue
			}
			seen[key] = true
			tools = append(tools, contracts.ToolDefinition{
				Type: "function",
				Function: contracts.FunctionDefinition{
					Name:       key,
					Parameters: map[string]any{},
				},
			})
		}
	}
	if len(tools) == 0 {
		return nil
	}
	return tools
}

// userIdentity reads the canonical user string, accepting the object form.
func userIdentity(raw any) string {
	if s, ok := raw.(string); ok {
		return s
	}
	if obj, ok := raw.(map[string]any); ok {
		if id, isStr := obj["id"].(string); isStr && id != "" {
			return id
		}
	}
	return ""
}

// toolArguments accepts a JSON string or an object (compacted via json.Marshal).
func toolArguments(value any, param string) (string, error) {
	switch v := value.(type) {
	case string:
		return v, nil
	case map[string]any:
		raw, err := json.Marshal(v)
		if err != nil {
			return "", fail("%s must be a JSON string or object", param)
		}
		return string(raw), nil
	default:
		return "", fail("%s must be a JSON string or object", param)
	}
}

func buildRequest(req contracts.CanonicalRequest) (contracts.CanonicalRequest, error) {
	if err := req.Validate(); err != nil {
		return contracts.CanonicalRequest{}, fail("%s", err)
	}
	return req, nil
}
