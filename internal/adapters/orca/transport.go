// Package orca — P6 direct-slice addition: the /assistant/chat request
// body (legacy vendor/orca2api protocol_orca.py lines 999-1230).
package orca

import (
	"encoding/json"
	"fmt"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/orca2api"
)

// Prompt wrapper constants, verbatim from protocol_orca.py.
const (
	SystemOpen      = "[system instructions, higher priority than the conversation]\n"
	SystemClose     = "\n[end of system instructions]\n\n"
	TranscriptOpen  = "[earlier in this conversation]\n"
	TranscriptClose = "\n[end of earlier conversation]\n\n"
	EmptyPrompt     = "(no content was given; ask briefly what is needed)"
)

// UpstreamError is the shared failure envelope (zcode alias).
type UpstreamError = zcode.UpstreamError

// Prompt is a chat message list split the way the upstream wants it.
type Prompt struct {
	System     string
	Transcript string
	Current    string
}

// Text is the single string that goes in input.input.
func (p Prompt) Text() string {
	parts := []string{}
	if p.System != "" {
		parts = append(parts, SystemOpen+p.System+SystemClose)
	}
	if p.Transcript != "" {
		parts = append(parts, TranscriptOpen+p.Transcript+TranscriptClose)
	}
	parts = append(parts, orDefault(p.Current, EmptyPrompt))
	out := ""
	for _, part := range parts {
		out += part
	}
	return out
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// textOf flattens a message content: image parts become the literal
// "[image]" — the upstream has no image field, and spelling it out is the
// only way the model can be told something was attached.
func textOf(message contracts.Message) string {
	return message.Text()
}

// SplitPrompt splits the canonical list into system / transcript /
// current: system+developer to the head; the LAST user turn is the
// question; tool results stay context as their own turns; an earlier
// assistant's tool_calls fold to "[called tool]" lines.
func SplitPrompt(messages []contracts.Message) Prompt {
	systems := []string{}
	turns := [][2]string{}
	for _, message := range messages {
		role := string(message.Role)
		text := trimSpace(textOf(message))
		switch role {
		case "system", "developer":
			if text != "" {
				systems = append(systems, text)
			}
			continue
		case "tool":
			if text != "" {
				turns = append(turns, [2]string{"tool", "[tool result " + message.ToolCallID + "]\n" + text})
			}
			continue
		case "assistant":
			if text != "" {
				turns = append(turns, [2]string{"assistant", text})
			}
			made := []string{}
			for _, call := range message.ToolCalls {
				name := call.Function.Name
				if name == "" {
					name = "tool"
				}
				args := call.Function.Arguments
				made = append(made, fmt.Sprintf("%s(%s)", name, args))
			}
			if len(made) > 0 {
				turns = append(turns, [2]string{"assistant", "[called tool]\n" + joinLines(made)})
			}
			continue
		}
		turns = append(turns, [2]string{"user", text})
	}
	// the last user turn is the question; the rest is context
	lastUser := -1
	for index := len(turns) - 1; index >= 0; index-- {
		if turns[index][0] == "user" {
			lastUser = index
			break
		}
	}
	var current string
	var history [][2]string
	if lastUser < 0 {
		if len(turns) > 0 {
			current = turns[len(turns)-1][1]
			history = turns[:len(turns)-1]
		}
	} else {
		current = turns[lastUser][1]
		history = turns[:lastUser]
	}
	lines := []string{}
	for _, turn := range history {
		text := trimSpace(turn[1])
		if text != "" {
			lines = append(lines, turn[0]+": "+text)
		}
	}
	historyTexts := map[string]bool{}
	for _, turn := range history {
		historyTexts[trimSpace(turn[1])] = true
	}
	for _, turn := range turns {
		text := trimSpace(turn[1])
		if turn[0] == "assistant" && startsWith(text, "[called tool]") && !historyTexts[text] {
			lines = append(lines, "assistant: "+text)
		}
	}
	for _, turn := range turns {
		text := trimSpace(turn[1])
		if turn[0] == "tool" && text != "" {
			lines = append(lines, text)
		}
	}
	return Prompt{
		System:     joinNonEmpty(systems, "\n\n"),
		Transcript: joinLines(lines),
		Current:    current,
	}
}

func trimSpace(text string) string {
	start, end := 0, len(text)
	for start < end && isSpace(text[start]) {
		start++
	}
	for end > start && isSpace(text[end-1]) {
		end--
	}
	return text[start:end]
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

func startsWith(text, prefix string) bool {
	return len(text) >= len(prefix) && text[:len(prefix)] == prefix
}

func joinLines(lines []string) string {
	out := ""
	for index, line := range lines {
		if index > 0 {
			out += "\n"
		}
		out += line
	}
	return out
}

func joinNonEmpty(parts []string, joiner string) string {
	out := ""
	written := 0
	for _, part := range parts {
		if part == "" {
			continue
		}
		if written > 0 {
			out += joiner
		}
		out += part
		written++
	}
	return out
}

// ModelDesc is setting.modelDesc: output controls ride here, and
// thinking is switched by kwargs.thinking rather than the top-level
// enableThinking flag. max_tokens is forwarded unclamped and unread —
// the upstream ignores it outright.
func ModelDesc(maxTokens int, reasoningEffort string, enabled bool) map[string]any {
	kwargs := map[string]any{
		"thinking": map[string]any{"type": map[bool]string{true: "enabled", false: "disabled"}[enabled]},
	}
	if reasoningEffort != "" {
		kwargs["reasoning_effort"] = reasoningEffort
	}
	if maxTokens > 0 {
		kwargs["max_tokens"] = maxTokens
	}
	return map[string]any{"kwargs": kwargs}
}

// Setting is user.setting exactly as the desktop client sends it.
// tool_names publishes the caller's tools under ui_server so a "type:ui"
// envelope is a registered call rather than an unknown one.
func Setting(model string, enableThinking *bool, maxTokens int, reasoningEffort string, toolNames []string, uiServer string) map[string]any {
	uiTools := []string{}
	for _, name := range toolNames {
		if name != "" {
			uiTools = append(uiTools, name)
		}
	}
	server := uiServer
	if server == "" {
		server = orca2api.BridgeServer
	}
	bridge := map[string]any{}
	if len(uiTools) > 0 {
		bridge[server] = uiTools
	}
	enabled := true
	if enableThinking != nil {
		enabled = *enableThinking
	}
	return map[string]any{
		"model": model,
		// Thinking rides in modelDesc.kwargs; this flag stays false so
		// the two never disagree.
		"enableThinking":             false,
		"language":                   "zh",
		"multimodal":                 true,
		"tools":                      []any{},
		"mcpServers":                 []any{},
		"uiServers":                  uiServers(uiTools, server),
		"approvedTools":              []any{},
		"approvedMCPTools":           []any{},
		"enableAutoSubtaskExecution": false,
		"env":                        []any{},
		"extra":                      map[string]any{},
		"selectedMCPTools":           map[string]any{},
		"selectedUITools":            bridge,
		"a2a":                        map[string]any{},
		"hideToolMessage":            true,
		"isNormalToolMessageIgnored": false,
		"modelDesc":                  ModelDesc(maxTokens, reasoningEffort, enabled),
	}
}

func uiServers(tools []string, server string) []any {
	if len(tools) == 0 {
		return []any{}
	}
	return []any{server}
}

// ACPPrompt wraps plain text in the ACP envelope the upstream parses,
// compact JSON exactly as the captured client body. The key ORDER is
// part of the bytes (capture: _format, version, prompt; item: type,
// text), so it is assembled by hand rather than through a map marshal,
// which sorts keys alphabetically.
func ACPPrompt(prompt string) string {
	return `{"_format":"acp-prompt","version":1,"prompt":[{"type":"text","text":` +
		jsonString(prompt) + `}]}`
}

func jsonString(text string) string {
	raw, err := json.Marshal(text)
	if err != nil {
		return `""`
	}
	return string(raw)
}

// BuildBody is the body /assistant/chat accepts. input.id is a BARE
// uuid (an "in-" prefix answers Invalid inputId); historyMessages is
// always [] (entries are echoed back verbatim at the head of the
// answer).
func BuildBody(
	messages []contracts.Message,
	model string,
	stream bool,
	enableThinking *bool,
	conversationID string,
	userID string,
	inputID string,
	emphasisPrompt string,
	maxTokens int,
	reasoningEffort string,
	toolNames []string,
	uiServer string,
) map[string]any {
	prompt := SplitPrompt(messages)
	cid := conversationID
	if cid == "" {
		cid = "cid-" + uuid4()
	}
	id := inputID
	if id == "" {
		id = uuid4()
	}
	return map[string]any{
		"conversationId": cid,
		"user": map[string]any{
			"id":      orDefault(userID, "orca2api"),
			"setting": Setting(model, enableThinking, maxTokens, reasoningEffort, toolNames, uiServer),
		},
		"input": map[string]any{
			"id":              id,
			"type":            "start",
			"input":           ACPPrompt(prompt.Text()),
			"emphasisPrompt":  emphasisPrompt,
			"files":           []any{},
			"historyMessages": []any{},
		},
		"stream": stream,
	}
}

func uuid4() string {
	return zcode.UUIDv4()
}
