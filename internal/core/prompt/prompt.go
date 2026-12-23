// Package prompt ports the operator-level system prompt, applied to outbound
// conversations only (legacy core/prompt.py lines 1-115).
//
// Three modes:
//
//   - passthrough (default) — byte-for-byte no-op. Whatever the client sent
//     is what the upstream sees.
//   - append — the operator prompt goes first, the client's own system text
//     follows it. Keeping the operator text at the head means the upstream's
//     first-message check and any prefix caching both see a stable opening.
//   - replace — the client's system / developer rows are dropped and only
//     the operator prompt remains.
//
// Two rules that are easy to get wrong:
//
//  1. Empty prompt is not a no-op in append/replace: it falls back to
//     DefaultPrompt. An operator who switches the mode on expects the
//     gateway to actually inject something; silently doing nothing would
//     look like the switch is broken.
//  2. Internal requests are never touched. Daily-activity, keep-alive and
//     check-in calls are the gateway talking to the upstream as itself;
//     injecting a house style there would change the fingerprint of exactly
//     the requests that must look like the official client. This package has
//     no notion of "internal", so the caller must not call it for those
//     paths.
package prompt

import "strings"

// PromptModes: fixed values; anything else is treated as passthrough.
var PromptModes = []string{"passthrough", "append", "replace"}

// DefaultPrompt is used when the mode is append/replace but the operator left
// the box empty.
const DefaultPrompt = "You are a helpful AI assistant."

// MaxPromptChars is 64 KiB. A prompt longer than this is almost certainly a
// paste accident, and sending it would eat the context budget of every
// request.
const MaxPromptChars = 64 * 1024

// ClampPrompt trims and caps an operator prompt at MaxPromptChars.
func ClampPrompt(text any) string {
	value := ""
	if text != nil {
		if typed, ok := text.(string); ok {
			value = typed
		} else {
			value = stringifyPrompt(text)
		}
	}
	value = strings.TrimSpace(value)
	if len(value) > MaxPromptChars {
		return value[:MaxPromptChars]
	}
	return value
}

func stringifyPrompt(value any) string {
	if value == nil {
		return ""
	}
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func isSystemRow(row any) bool {
	object, ok := row.(map[string]any)
	if !ok {
		return false
	}
	role, _ := object["role"].(string)
	return role == "system" || role == "developer"
}

// textOf flattens a system row's content to text (string or text blocks).
func textOf(row any) string {
	object, ok := row.(map[string]any)
	if !ok {
		return ""
	}
	content := object["content"]
	if text, isString := content.(string); isString {
		return text
	}
	if blocks, isList := content.([]any); isList {
		parts := []string{}
		for _, rawBlock := range blocks {
			block, isBlock := rawBlock.(map[string]any)
			if !isBlock || block["type"] != "text" {
				continue
			}
			text := ""
			if value, ok := block["text"]; ok && value != nil {
				if typed, isString := value.(string); isString {
					text = typed
				} else {
					text = stringifyPrompt(value)
				}
			}
			parts = append(parts, text)
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// ApplyPrompt returns (messages, action).
//
// action is one of "passthrough" / "appended" / "replaced" / "inserted" so
// the caller can log it.
func ApplyPrompt(messages []any, systemPrompt string, mode string) ([]any, string) {
	chosen := strings.ToLower(strings.TrimSpace(mode))
	isKnown := false
	for _, candidate := range PromptModes {
		if candidate == chosen {
			isKnown = true
			break
		}
	}
	if !isKnown || chosen == "passthrough" {
		return messages, "passthrough"
	}
	text := ClampPrompt(systemPrompt)
	if text == "" {
		text = DefaultPrompt
	}

	if chosen == "replace" {
		out := []any{}
		placed := false
		for _, row := range messages {
			if isSystemRow(row) {
				if placed {
					continue // collapse extra system rows
				}
				copied := map[string]any{}
				object := row.(map[string]any)
				for key, value := range object {
					copied[key] = value
				}
				copied["role"] = "system"
				copied["content"] = text
				out = append(out, copied)
				placed = true
				continue
			}
			out = append(out, row)
		}
		if placed {
			return out, "replaced"
		}
		return append([]any{map[string]any{"role": "system", "content": text}}, out...), "inserted"
	}

	// append: operator text first, then whatever the client sent.
	clientParts := []string{}
	rest := []any{}
	for _, row := range messages {
		if isSystemRow(row) {
			piece := strings.TrimSpace(textOf(row))
			if piece != "" {
				clientParts = append(clientParts, piece)
			}
			continue
		}
		rest = append(rest, row)
	}
	merged := text
	if len(clientParts) > 0 {
		merged = text + "\n\n" + strings.Join(clientParts, "\n\n")
	}
	out := append([]any{map[string]any{"role": "system", "content": merged}}, rest...)
	return out, "appended"
}
