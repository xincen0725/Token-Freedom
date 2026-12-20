// Package zcode ports the ZCode native adapter's wire-shape pure
// functions (legacy providers/zcode_native.py): token estimation, image
// blocks, canonical -> Anthropic messages with Anthropic pairing repairs,
// tools, effort mapping and Anthropic SSE -> canonical events. The stream
// driver that accumulates parts and emits the final done lives in the
// client surface; this package carries the replayable pure functions.
package zcode

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ImageSuffixes maps local file extensions to media types (legacy
// workbuddy_native.IMAGE_SUFFIXES).
var ImageSuffixes = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
	".bmp":  "image/bmp",
}

// cjkRE spans the CJK blocks the legacy estimator counts (U+4E00-9FFF +
// U+3400-4DBF).
var cjkRE = regexp.MustCompile("[\u4e00-\u9fff\u3400-\u4dbf]")

// EstimateTokens mirrors the WorkBuddy-shared estimator: one token per
// CJK char, one per 3.6 latin chars. Only for filling usage the upstream
// never reports; never for truncation.
func EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	cjk := len(cjkRE.FindAllString(text, -1))
	other := len([]rune(text)) - cjk
	otherTokens := int(float64(other) / 3.6)
	if otherTokens < 1 {
		otherTokens = 1
	}
	return cjk + otherTokens
}

// ThinkingTokens is the subtraction arithmetic that stays tied to the
// upstream number: Anthropic counts thinking inside output_tokens and
// reports no separate field. Never negative.
func ThinkingTokens(outputTokens int, visible string) int {
	estimated := EstimateTokens(visible)
	if outputTokens-estimated < 0 {
		return 0
	}
	return outputTokens - estimated
}

// ImageBlock converts one ImageRef into the Anthropic image block shape.
// data: URIs stream through; file: URIs are read here because forwarding
// a file:// URL would hand the upstream a path it cannot open; any other
// URL becomes a remote url source.
func ImageBlock(image contracts.ImageRef) map[string]any {
	raw := image.URL
	if raw == "" {
		return nil
	}
	if strings.HasPrefix(raw, "data:") {
		header, _, data := strings.Cut(raw, ",")
		media := header[5:]
		if semi := strings.Index(media, ";"); semi >= 0 {
			media = media[:semi]
		}
		if media == "" {
			media = "image/png"
		}
		return map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "base64", "media_type": media, "data": data},
		}
	}
	if strings.HasPrefix(raw, "file:") {
		path, err := fileURIToPath(raw)
		if err != nil {
			return nil
		}
		media := ImageSuffixes[strings.ToLower(filepath.Ext(path))]
		if media == "" {
			return nil
		}
		bytes, err := os.ReadFile(path)
		if err != nil || len(bytes) == 0 {
			return nil
		}
		encoded := base64.StdEncoding.EncodeToString(bytes)
		return map[string]any{
			"type":   "image",
			"source": map[string]any{"type": "base64", "media_type": media, "data": encoded},
		}
	}
	return map[string]any{"type": "image", "source": map[string]any{"type": "url", "url": raw}}
}

func fileURIToPath(uri string) (string, error) {
	parsed, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "file" {
		return "", os.ErrInvalid
	}
	if parsed.Host != "" && parsed.Host != "localhost" {
		return "", os.ErrInvalid
	}
	path := parsed.Path
	if os.PathSeparator == '\\' && len(path) >= 3 && path[0] == '/' {
		if path[2] == ':' || (path[1] >= 'A' && path[1] <= 'Z' && path[2] == ':') {
			path = path[1:]
		}
	}
	if os.PathSeparator == '\\' {
		path = strings.ReplaceAll(path, "/", "\\")
	}
	return path, nil
}

// ParseArguments decodes a tool arguments string; non-object or
// unparseable input becomes {}.
func ParseArguments(raw string) map[string]any {
	if raw == "" {
		return map[string]any{}
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return map[string]any{}
	}
	if dict, ok := value.(map[string]any); ok {
		return dict
	}
	return map[string]any{}
}

// ToAnthropicMessages maps canonical messages plus the concatenated
// system text. Role runs are merged (Anthropic alternates), tool results
// sit on the user side, then the pairing repair runs.
func ToAnthropicMessages(messages []contracts.Message) ([]map[string]any, string) {
	out := []map[string]any{}
	systemParts := []string{}
	for _, message := range messages {
		switch message.Role {
		case contracts.RoleSystem:
			if message.Content != nil {
				systemParts = append(systemParts, *message.Content)
			}
			continue
		case contracts.RoleUser:
			blocks := []map[string]any{}
			if message.Content != nil && *message.Content != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": *message.Content})
			}
			for _, image := range message.Images {
				if block := ImageBlock(image); block != nil {
					blocks = append(blocks, block)
				}
			}
			if len(blocks) > 0 {
				mergeIntoLast(&out, "user", blocks)
			}
			continue
		case contracts.RoleAssistant:
			blocks := []map[string]any{}
			if message.Content != nil && *message.Content != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": *message.Content})
			}
			for _, call := range message.ToolCalls {
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    call.ID,
					"name":  call.Function.Name,
					"input": ParseArguments(call.Function.Arguments),
				})
			}
			if len(blocks) > 0 {
				mergeIntoLast(&out, "assistant", blocks)
			}
			continue
		case contracts.RoleTool:
			content := ""
			if message.Content != nil {
				content = *message.Content
			}
			mergeIntoLast(&out, "user", []map[string]any{{
				"type":        "tool_result",
				"tool_use_id": message.ToolCallID,
				"content":     content,
			}})
		}
	}
	system := strings.Join(nonEmptyOnly(systemParts), "\n\n")
	return NormalizeMessages(out), system
}

func nonEmptyOnly(parts []string) []string {
	out := []string{}
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func mergeIntoLast(messages *[]map[string]any, role string, blocks []map[string]any) {
	if len(*messages) > 0 && (*messages)[len(*messages)-1]["role"] == role {
		content := (*messages)[len(*messages)-1]["content"].([]map[string]any)
		(*messages)[len(*messages)-1]["content"] = append(content, blocks...)
		return
	}
	*messages = append(*messages, map[string]any{"role": role, "content": blocks})
}

// NormalizeMessages makes a converted history satisfy Anthropic's pairing
// rules: drop leading assistant turns, orphan tool_results become text,
// a tool_use without a result gains a synthetic "(no result)", and
// tool_result blocks move to the front of their user message.
func NormalizeMessages(messages []map[string]any) []map[string]any {
	for len(messages) > 0 && messages[0]["role"] == "assistant" {
		messages = messages[1:]
	}
	if len(messages) == 0 {
		return []map[string]any{{"role": "user", "content": []map[string]any{{"type": "text", "text": "."}}}}
	}
	index := 0
	for index < len(messages) {
		message := messages[index]
		if message["role"] == "assistant" {
			uses := []map[string]any{}
			for _, block := range contentBlocks(message) {
				if block["type"] == "tool_use" {
					uses = append(uses, block)
				}
			}
			if len(uses) > 0 {
				pending := map[string]bool{}
				for _, block := range uses {
					if id := blockID(block); id != "" {
						pending[id] = true
					}
				}
				following := map[string]any(nil)
				if index+1 < len(messages) && messages[index+1]["role"] == "user" {
					following = messages[index+1]
				}
				if following == nil {
					following = map[string]any{"role": "user", "content": []map[string]any{}}
					messages = append(messages[:index+1], append([]map[string]any{following}, messages[index+1:]...)...)
				}
				results := []map[string]any{}
				rest := []map[string]any{}
				for _, block := range contentBlocks(following) {
					if block["type"] == "tool_result" {
						toolID := blockID(block)
						if pending[toolID] {
							delete(pending, toolID)
							results = append(results, block)
						} else {
							rest = append(rest, map[string]any{
								"type": "text",
								"text": "[tool result] " + blockText(block),
							})
						}
					} else {
						rest = append(rest, block)
					}
				}
				ids := sortedKeys(pending)
				for _, missing := range ids {
					results = append(results, map[string]any{
						"type": "tool_result", "tool_use_id": missing, "content": "(no result)",
					})
				}
				following["content"] = append(results, rest...)
			}
		} else if message["role"] == "user" {
			previous := map[string]any(nil)
			if index > 0 {
				previous = messages[index-1]
			}
			available := map[string]bool{}
			if previous != nil && previous["role"] == "assistant" {
				for _, block := range contentBlocks(previous) {
					if block["type"] == "tool_use" {
						if id := blockID(block); id != "" {
							available[id] = true
						}
					}
				}
			}
			repaired := []map[string]any{}
			for _, block := range contentBlocks(message) {
				if block["type"] == "tool_result" && !available[blockID(block)] {
					repaired = append(repaired, map[string]any{
						"type": "text",
						"text": "[tool result] " + blockText(block),
					})
				} else {
					repaired = append(repaired, block)
				}
			}
			message["content"] = repaired
		}
		index++
	}
	kept := []map[string]any{}
	for _, message := range messages {
		if len(contentBlocks(message)) > 0 {
			kept = append(kept, message)
		}
	}
	if len(kept) == 0 {
		return []map[string]any{{"role": "user", "content": []map[string]any{{"type": "text", "text": "."}}}}
	}
	return kept
}

func contentBlocks(message map[string]any) []map[string]any {
	blocks, _ := message["content"].([]map[string]any)
	if blocks == nil {
		return nil
	}
	return blocks
}

func blockID(block map[string]any) string {
	switch typed := block["tool_use_id"].(string); {
	case block["type"] == "tool_result":
		return typed
	}
	switch typed := block["id"].(string); {
	case block["type"] == "tool_use":
		return typed
	}
	return ""
}

func blockText(block map[string]any) string {
	text, _ := block["content"].(string)
	return text
}

func sortedKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// ToAnthropicTools converts OpenAI tools to the input_schema form; names
// over 64 chars truncate (Anthropic rejects longer outright), descriptions
// clip at 1024.
func ToAnthropicTools(tools []contracts.ToolDefinition) []map[string]any {
	out := []map[string]any{}
	for _, tool := range tools {
		if tool.Type != "" && tool.Type != "function" {
			continue
		}
		name := strings.TrimSpace(tool.Function.Name)
		if name == "" {
			continue
		}
		if len([]rune(name)) > 64 {
			name = string([]rune(name)[:64])
		}
		description := tool.Function.Description
		if len([]rune(description)) > 1024 {
			description = string([]rune(description)[:1024])
		}
		parameters := tool.Function.Parameters
		if len(parameters) == 0 {
			parameters = map[string]any{"type": "object"}
		}
		out = append(out, map[string]any{
			"name": name, "description": description, "input_schema": parameters,
		})
	}
	return out
}

// EffortByTier maps canonical tier -> upstream effort; absent tiers send
// no output_config at all, like the legacy _EFFORT table.
var EffortByTier = map[contracts.ThinkingLevel]string{
	contracts.ThinkingLow:    "low",
	contracts.ThinkingMedium: "high",
	contracts.ThinkingHigh:   "high",
	contracts.ThinkingXHigh:  "max",
	contracts.ThinkingMax:    "max",
}

// ThinkingFields renders thinking/output_config for one request: an
// unspecified or off tier sends neither field (the upstream then applies
// the desktop default); anything else carries enabled + effort.
func ThinkingFields(level contracts.ThinkingLevel) map[string]any {
	if level == contracts.ThinkingOff || level == "" {
		return map[string]any{}
	}
	effort, ok := EffortByTier[level]
	if !ok {
		return map[string]any{}
	}
	return map[string]any{
		"thinking":      map[string]any{"type": "enabled"},
		"output_config": map[string]any{"effort": effort},
	}
}

// stopReasons maps Anthropic stop_reason to the canonical vocabulary
// (legacy _STOP_REASONS); unknown values fall back to "stop".
var stopReasons = map[string]string{
	"end_turn":      "stop",
	"stop_sequence": "stop",
	"max_tokens":    "length",
	"tool_use":      "tool_calls",
	"refusal":       "content_filter",
	"pause_turn":    "stop",
}

// StopReason reads the stop_reason out of a message_delta payload.
func StopReason(data map[string]any) string {
	delta, _ := data["delta"].(map[string]any)
	if delta == nil {
		return ""
	}
	reason := ""
	if value, ok := delta["stop_reason"].(string); ok {
		reason = value
	}
	if reason == "" {
		return ""
	}
	if mapped, ok := stopReasons[reason]; ok {
		return mapped
	}
	return "stop"
}

// ToolIndex maps Anthropic content-block indexes to dense tool indexes.
type ToolIndex struct {
	byBlock map[int]int
	Count   int
}

// NewToolIndex builds an empty index.
func NewToolIndex() *ToolIndex {
	return &ToolIndex{byBlock: map[int]int{}}
}

// Of returns the dense index for a content block, minting one when new.
func (t *ToolIndex) Of(block int) int {
	if index, ok := t.byBlock[block]; ok {
		return index
	}
	index := t.Count
	t.byBlock[block] = index
	t.Count++
	return index
}

// EventsFromAnthropic translates one Anthropic SSE payload into canonical
// events (legacy events_from_anthropic). Note this does NOT emit done:
// the stream driver collects the finish reason and closes the turn once.
func EventsFromAnthropic(event string, data map[string]any, tools *ToolIndex) []contracts.CanonicalEvent {
	indexOf := tools
	if indexOf == nil {
		indexOf = NewToolIndex()
	}
	kind := ""
	if value, ok := data["type"].(string); ok {
		kind = value
	}
	if kind == "" {
		kind = event
	}
	switch kind {
	case "content_block_start":
		block, _ := data["content_block"].(map[string]any)
		if block != nil && block["type"] == "tool_use" {
			id := stringOf(block["id"])
			name := stringOf(block["name"])
			return []contracts.CanonicalEvent{{
				Type: contracts.EventTypeToolCallDelta,
				ToolCall: &contracts.ToolCallDelta{
					Index: indexOf.Of(intOf(data["index"])),
					ID:    &id, Name: &name, ArgumentsDelta: "",
				},
			}}
		}
		return nil
	case "content_block_delta":
		delta, _ := data["delta"].(map[string]any)
		if delta == nil {
			return nil
		}
		switch delta["type"] {
		case "text_delta":
			text := stringOf(delta["text"])
			if text == "" {
				return nil
			}
			return []contracts.CanonicalEvent{{Type: contracts.EventTypeTextDelta, Delta: &text}}
		case "thinking_delta":
			text := stringOf(delta["thinking"])
			if text == "" {
				return nil
			}
			return []contracts.CanonicalEvent{{Type: contracts.EventTypeReasoningDelta, Delta: &text}}
		case "input_json_delta":
			arguments := stringOf(delta["partial_json"])
			return []contracts.CanonicalEvent{{
				Type: contracts.EventTypeToolCallDelta,
				ToolCall: &contracts.ToolCallDelta{
					Index: indexOf.Of(intOf(data["index"])), ArgumentsDelta: arguments,
				},
			}}
		}
		// signature_delta carries thinking integrity data the gateway does
		// not replay; dropping it keeps the stream shape stable.
		return nil
	case "message_delta":
		usage, _ := data["usage"].(map[string]any)
		if len(usage) == 0 {
			return nil
		}
		cacheRead := intOf(usage["cache_read_input_tokens"])
		cacheWrite := intOf(usage["cache_creation_input_tokens"])
		// Anthropic's input_tokens excludes both cache buckets: the ledger
		// treats input as the whole prompt with cached a subset.
		return []contracts.CanonicalEvent{{
			Type: contracts.EventTypeUsage,
			Usage: &contracts.Usage{
				InputTokens:  intOf(usage["input_tokens"]) + cacheRead + cacheWrite,
				OutputTokens: intOf(usage["output_tokens"]),
				CachedTokens: cacheRead,
			},
		}}
	case "error":
		errorBlock, _ := data["error"].(map[string]any)
		errorType := "upstream_error"
		message := "zcode upstream error"
		if errorBlock != nil {
			if value := stringOf(errorBlock["type"]); value != "" {
				errorType = value
			}
			if value := stringOf(errorBlock["message"]); value != "" {
				message = value
			}
		}
		return []contracts.CanonicalEvent{{
			Type: contracts.EventTypeError,
			Error: &contracts.EventError{
				Code:      errorType,
				Message:   message,
				Retryable: errorType == "overloaded_error",
			},
		}}
	}
	return nil
}

func stringOf(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	if value == nil {
		return ""
	}
	return ""
}

func intOf(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case string:
		var parsed int
		for _, r := range typed {
			if r < '0' || r > '9' {
				return 0
			}
			parsed = parsed*10 + int(r-'0')
		}
		return parsed
	}
	return 0
}
