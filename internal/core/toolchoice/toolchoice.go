// Package toolchoice ports providers/tool_choice.py: tool_choice across
// protocols. OpenAI clients send "none"/"auto"/"required"/nested-name;
// Anthropic uses {"type":"auto"|"any"|"tool","name":...}.
package toolchoice

import "strings"

// Mode resolves the choice to none/auto/required/function/"".
func Mode(choice any) string {
	switch typed := choice.(type) {
	case nil:
		return ""
	case string:
		value := strings.ToLower(strings.TrimSpace(typed))
		if value == "none" || value == "auto" || value == "required" {
			return value
		}
		return ""
	case map[string]any:
		kind := strings.ToLower(strings.TrimSpace(stringOr(typed["type"], "")))
		if kind == "function" || kind == "tool" {
			return "function"
		}
	}
	return ""
}

// FunctionName reads the named function out of the choice.
func FunctionName(choice any) string {
	dict, ok := choice.(map[string]any)
	if !ok {
		return ""
	}
	if function, ok := dict["function"].(map[string]any); ok {
		if name, ok := function["name"].(string); ok && name != "" {
			return name
		}
	}
	return stringOr(dict["name"], "")
}

// AllowsTools reports whether the choice permits tools at all.
func AllowsTools(choice any) bool {
	return Mode(choice) != "none"
}

// Anthropic maps an OpenAI choice onto the Anthropic Messages shape.
func Anthropic(choice any) map[string]any {
	switch Mode(choice) {
	case "auto":
		return map[string]any{"type": "auto"}
	case "required":
		return map[string]any{"type": "any"}
	case "function":
		if name := FunctionName(choice); name != "" {
			return map[string]any{"type": "tool", "name": name}
		}
	}
	return nil
}

func stringOr(value any, fallback string) string {
	if text, ok := value.(string); ok && text != "" {
		return text
	}
	return fallback
}
