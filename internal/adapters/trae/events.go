package trae

import (
	"encoding/json"
	"hash/crc32"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// ToolCallCollector accumulates tool_call frames into canonical tool-call
// events. Only require_local_execution calls are relayed; fragment arguments
// accumulate per key with whole-value re-sends trimmed by longest prefix.
type ToolCallCollector struct {
	calls    map[string]*localCall
	declared map[string]string
}

type localCall struct {
	id   string
	name string
	args map[string]string
}

// NewCollector builds a collector with an optional declared-name map.
func NewCollector(declared map[string]string) *ToolCallCollector {
	return &ToolCallCollector{calls: map[string]*localCall{}, declared: declared}
}

// Feed ingests one tool_call payload.
func (c *ToolCallCollector) Feed(payload any) {
	dict, ok := payload.(map[string]any)
	if !ok || dict["require_local_execution"] != true {
		return
	}
	callID := asString(dict["toolcall_id"])
	if callID == "" {
		return
	}
	call := c.calls[callID]
	if call == nil {
		call = &localCall{id: callID, name: asString(dict["tool_name"]), args: map[string]string{}}
		c.calls[callID] = call
	}
	raw := dict["arguments"]
	var node map[string]any
	switch t := raw.(type) {
	case string:
		if strings.TrimSpace(t) == "" {
			return
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(t), &decoded); err == nil {
			node = decoded
		}
	case map[string]any:
		node = t
	default:
		return
	}
	if node == nil {
		return
	}
	for key, value := range node {
		text, ok := value.(string)
		if !ok {
			continue
		}
		current := call.args[key]
		if strings.HasPrefix(text, current) && len(text) > len(current) {
			call.args[key] = text
		} else {
			call.args[key] = current + text
		}
	}
}

// Len counts collected calls.
func (c *ToolCallCollector) Len() int { return len(c.calls) }

// Events emits one canonical tool_call_delta per collected call, in call
// order.
func (c *ToolCallCollector) Events() []contracts.CanonicalEvent {
	// Go maps are unordered; legacy iterated dict insertion order. Sort call
	// ids for determinism (the ids carry no upstream ordering guarantee, and
	// the canonical index is assigned here).
	ids := make([]string, 0, len(c.calls))
	for id := range c.calls {
		ids = append(ids, id)
	}
	sortStrings(ids)
	out := []contracts.CanonicalEvent{}
	for index, id := range ids {
		call := c.calls[id]
		name, arguments := relay(call.name, call.args, c.declared)
		out = append(out, contracts.CanonicalEvent{
			Type: contracts.EventTypeToolCallDelta,
			ToolCall: &contracts.ToolCallDelta{
				Index:          index,
				ID:             &call.id,
				Name:           &name,
				ArgumentsDelta: arguments,
			},
		})
	}
	return out
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

// relay maps one upstream call to (client name, client-shaped JSON args);
// declared names pass through when no bridge rule exists.
func relay(native string, arguments map[string]string, declared map[string]string) (string, string) {
	name := clientName(native, declared)
	original := declared[strings.ToLower(name)]
	if original == "" {
		original = name
	}
	// No bridge table in the core slice: caller-declared names in Trae's own
	// spelling already carry the client's argument names.
	return original, dumpObject(arguments)
}

// clientName maps an upstream tool name through the declared map.
func clientName(native string, declared map[string]string) string {
	if declared == nil {
		return native
	}
	lower := strings.ToLower(native)
	for key, value := range declared {
		if strings.ToLower(key) == lower {
			return value
		}
	}
	return native
}

func dumpObject(args map[string]string) string {
	raw, err := json.Marshal(args)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// QueueFrame reads (position, queue_id) from a request_wait_in_queue frame.
func QueueFrame(data string) (int, string) {
	var payload map[string]any
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return 0, ""
	}
	inner := payload["data"]
	dict, ok := inner.(map[string]any)
	if !ok {
		dict = payload
	}
	position := dict["position"]
	queueID := asString(dict["queue_id"])
	if num, ok := asNumAny(position); ok {
		return num, queueID
	}
	if num, ok := asNumAny(payload["position"]); ok {
		return num, asString(payload["queue_id"])
	}
	return 0, ""
}

func asNumAny(v any) (int, bool) {
	switch t := v.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	default:
		return 0, false
	}
}

// QueryParts builds the typed query fragments for one turn.
func QueryParts(prompt string, imageIDs []string) []map[string]any {
	parts := []map[string]any{{"type": "text", "data": map[string]any{"content": prompt}}}
	for _, imageID := range imageIDs {
		key := strings.TrimSpace(imageID)
		if key != "" {
			parts = append(parts, map[string]any{"type": "image", "data": map[string]any{"image_id": key}})
		}
	}
	return parts
}

// UsageFromEvent extracts a usage event from a Trae frame.
func UsageFromEvent(data any) *contracts.Usage {
	dict, ok := data.(map[string]any)
	if !ok {
		return nil
	}
	usage := dict
	if inner, ok := dict["usage"].(map[string]any); ok {
		usage = inner
	}
	input := firstPresent(usage, "prompt_tokens", "input_tokens")
	output := firstPresent(usage, "completion_tokens", "output_tokens")
	if input == nil && output == nil {
		return nil
	}
	details, _ := usage["prompt_tokens_details"].(map[string]any)
	if details == nil {
		details = map[string]any{}
	}
	cacheRead := intOrZero(usage["cache_read_input_tokens"])
	cacheWrite := intOrZero(usage["cache_creation_input_tokens"])
	cached := cacheRead
	if v := intOrZeroFirst(usage["cached_tokens"]); v > 0 {
		cached = v
	} else if v := intOrZeroFirst(usage["prompt_cache_hit_tokens"]); v > 0 {
		cached = v
	} else if v := intOrZeroFirst(details["cached_tokens"]); v > 0 {
		cached = v
	}
	cluster := asString(usage["cluster"])
	credit := usage["credit"]
	if credit == nil {
		credit = usage["credits"]
	}
	var credits *float64
	if f, ok := asFloatAny(credit); ok {
		credits = &f
	}
	return &contracts.Usage{
		InputTokens:      intOrZero(input),
		OutputTokens:     intOrZero(output),
		CachedTokens:     cached,
		CacheWriteTokens: cacheWrite,
		ReasoningTokens:  intOrZero(usage["reasoning_tokens"]),
		UsageCluster:     cluster,
		Credits:          credits,
		Source:           "upstream",
	}
}

func firstPresent(dict map[string]any, keys ...string) any {
	for _, key := range keys {
		if v, ok := dict[key]; ok && v != nil {
			return v
		}
	}
	return nil
}

func intOrZero(v any) int {
	switch t := v.(type) {
	case float64:
		return int(t)
	case int:
		return t
	case string:
		return atoiSafe(t)
	default:
		return 0
	}
}

func intOrZeroFirst(v any) int {
	if v == nil {
		return 0
	}
	return intOrZero(v)
}

func atoiSafe(text string) int {
	n := 0
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func asFloatAny(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	default:
		return 0, false
	}
}

// HistoryAnswer mines the final assistant text from a history frame.
func HistoryAnswer(data string) string {
	var payload map[string]any
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		return ""
	}
	history, ok := payload["history_data"].(map[string]any)
	if !ok {
		return ""
	}
	raw := history["messages"]
	if text, ok := raw.(string); ok {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			return ""
		}
		raw = decoded
	}
	dict, ok := raw.(map[string]any)
	if !ok {
		return ""
	}
	messages, ok := dict["raw_messages"].([]any)
	if !ok {
		return ""
	}
	for i := len(messages) - 1; i >= 0; i-- {
		message, ok := messages[i].(map[string]any)
		if !ok || message["role"] != "assistant" {
			continue
		}
		content, ok := message["content"].([]any)
		if !ok {
			continue
		}
		parts := []string{}
		for _, blockRaw := range content {
			block, ok := blockRaw.(map[string]any)
			if ok && block["type"] == "text" {
				parts = append(parts, asString(block["text"]))
			}
		}
		text := strings.TrimSpace(strings.Join(parts, ""))
		if text != "" {
			return text
		}
	}
	return ""
}

// EventsFromSSE translates one event:/data: pair into canonical events.
func EventsFromSSE(event, data string) []contracts.CanonicalEvent {
	if data == "" {
		return nil
	}
	var payload any
	if err := json.Unmarshal([]byte(data), &payload); err != nil {
		payload = data
	}
	switch event {
	case "thought":
		dict, ok := payload.(map[string]any)
		if !ok {
			return nil
		}
		events := []contracts.CanonicalEvent{}
		if reasoning, ok := dict["reasoning_content"].(string); ok && reasoning != "" {
			events = append(events, reasoningEvent(reasoning))
		}
		if thought, ok := dict["thought"].(string); ok && thought != "" {
			events = append(events, textEvent(thought))
		}
		return events
	case "token_usage", "usage":
		if usage := UsageFromEvent(payload); usage != nil {
			return []contracts.CanonicalEvent{{Type: contracts.EventTypeUsage, Usage: usage}}
		}
		return nil
	case "error":
		var message string
		if text, ok := payload.(string); ok {
			message = text
		} else if raw, err := json.Marshal(payload); err == nil {
			message = string(raw)
		}
		code := ""
		if dict, ok := payload.(map[string]any); ok {
			code = asString(dict["code"])
		}
		if code == "1005" {
			if len(message) > 400 {
				message = message[:400]
			}
			return []contracts.CanonicalEvent{{
				Type: contracts.EventTypeError,
				Error: &contracts.EventError{
					Code: "model_not_entitled", Message: "model requires a higher plan: " + message,
				},
			}}
		}
		if len(message) > 500 {
			message = message[:500]
		}
		return []contracts.CanonicalEvent{{
			Type:  contracts.EventTypeError,
			Error: &contracts.EventError{Code: "upstream_error", Message: message},
		}}
	default:
		return nil
	}
}

func reasoningEvent(delta string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &delta}
}

func textEvent(delta string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &delta}
}

// TruthyFlag reads a server flag that arrives as a bool or "0"/"1" string.
func TruthyFlag(value any) bool {
	switch t := value.(type) {
	case bool:
		return t
	case float64:
		return t != 0
	case int:
		return t != 0
	case string:
		lower := strings.ToLower(strings.TrimSpace(t))
		return lower == "1" || lower == "true" || lower == "yes"
	default:
		return false
	}
}

// CRC32Hex is the uploader Content-CRC32 (8 lowercase hex chars).
func CRC32Hex(raw []byte) string {
	sum := crc32.ChecksumIEEE(raw)
	const digits = "0123456789abcdef"
	out := make([]byte, 8)
	for i := 0; i < 8; i++ {
		out[7-i] = digits[sum&0xf]
		sum >>= 4
	}
	return string(out)
}
