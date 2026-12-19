// Package ctxtrim ports the legacy context_trim.py mode-A compressor: each
// old message's text is truncated in place, none is ever dropped. Keep the
// semantics byte-for-byte — the marker text, the budget-tightening loop and
// the protected roles are all behaviour the legacy tests pin.
package ctxtrim

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// Marker written where text was cut.
	Marker = "\n\n…[前文已压缩，原文 %d 字符]"
	// KeepLast turns are kept verbatim by the compressor.
	KeepLast = 8
	// PerMsgChars is the per-message cap before the budget loop tightens it.
	PerMsgChars = 1200
	// TriggerRatio starts compressing once the estimate passes budget*ratio.
	TriggerRatio = 1.3
	// FloorChars is the absolute floor for the per-message cap.
	FloorChars = 40
)

// ProtectedRoles are never touched: they carry the instructions.
var ProtectedRoles = map[string]bool{"system": true, "developer": true}

// ProtectedMarkers mark a user message as instruction carrier, not payload.
var ProtectedMarkers = []string{
	`data-role="user-context"`,
	`data-role="additional-data"`,
	"<identity_context>",
	"<user_instructions>",
	"<working_memory_content>",
	"<memory>",
	"<tone_and_style>",
	"<user_custom_instructions>",
}

// The published CJK ranges, written as literal runes (Go regexp has no
// \u escapes, so the string carries the characters themselves).
var cjkPattern = regexp.MustCompile("[\u3400-\u4dbf\u4e00-\u9fff\uf900-\ufaff\u3040-\u30ff]")

const (
	msgOverhead = 4
	// The vendor's published ratio: one CJK char ~0.6 token, one other ~0.3.
	cjkTokensPerChar   = 0.6
	otherTokensPerChar = 0.3
	// One image part counts as this many tokens whatever its base64 size.
	imageTokens = 1500
)

// EstimateText is the published-ratio heuristic token count, rounding up.
func EstimateText(value any) int {
	if value == nil {
		return 0
	}
	text, ok := value.(string)
	if !ok {
		text = asString(value)
	}
	if text == "" {
		return 0
	}
	cjk := len(cjkPattern.FindAllString(text, -1))
	other := utf8.RuneCountInString(text) - cjk
	return int(math.Ceil(float64(cjk)*cjkTokensPerChar + float64(other)*otherTokensPerChar))
}

// EstimateMessages counts an OpenAI-style message list.
func EstimateMessages(messages []map[string]any) int {
	total := 0
	for _, message := range messages {
		if message == nil {
			total += msgOverhead
			continue
		}
		total += msgOverhead
		total += EstimateText(message["role"])
		total += EstimateText(message["name"])
		total += EstimateText(message["tool_call_id"])
		switch content := message["content"].(type) {
		case string:
			total += EstimateText(content)
		case []any:
			for _, part := range content {
				block, ok := part.(map[string]any)
				if !ok {
					total += EstimateText(part)
					continue
				}
				if str(block["type"]) == "image_url" {
					total += imageTokens
					continue
				}
				for _, field := range []string{"type", "text", "content"} {
					if text, ok := block[field].(string); ok {
						total += EstimateText(text)
					}
				}
			}
		default:
			if content != nil {
				total += EstimateText(content)
			}
		}
		for _, raw := range sliceOf(message["tool_calls"]) {
			call, _ := raw.(map[string]any)
			if call == nil {
				continue
			}
			function, _ := call["function"].(map[string]any)
			name, arguments := "", ""
			if function != nil {
				name, _ = function["name"].(string)
				arguments, _ = function["arguments"].(string)
			}
			total += EstimateText(name)
			total += EstimateText(arguments)
			total += msgOverhead
		}
	}
	return total
}

// CarriesInstructions reports whether a message's text is an instruction
// carrier rather than payload.
func CarriesInstructions(content any) bool {
	text, ok := content.(string)
	if !ok || text == "" {
		return false
	}
	for _, marker := range ProtectedMarkers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// CapText cuts text to maxChars and appends a traceable marker. The length
// arithmetic counts characters, not bytes (the marker carries CJK).
func CapText(text string, maxChars int) (string, bool) {
	original := utf8.RuneCountInString(text)
	if original <= maxChars {
		return text, false
	}
	marker := strings.ReplaceAll(Marker, "%d", strconv.Itoa(original))
	keep := maxChars - utf8.RuneCountInString(marker)
	if keep < 1 {
		return strings.TrimSpace(marker), true
	}
	runes := []rune(text)
	return string(runes[:keep]) + marker, true
}

// CompressPass is one pass: protect system / the recent window /
// non-string content, cap the rest.
func CompressPass(messages []map[string]any, protectedFrom, perMsgChars int) ([]map[string]any, bool, int) {
	out := make([]map[string]any, 0, len(messages))
	changedAny := false
	compressed := 0
	for index, message := range messages {
		if message == nil {
			out = append(out, message)
			continue
		}
		role := str(message["role"])
		content, isString := message["content"].(string)
		if ProtectedRoles[role] || index >= protectedFrom || !isString || CarriesInstructions(content) {
			out = append(out, message)
			continue
		}
		capped, changed := CapText(content, perMsgChars)
		if !changed {
			out = append(out, message)
			continue
		}
		clone := make(map[string]any, len(message))
		for key, value := range message {
			clone[key] = value
		}
		clone["content"] = capped
		out = append(out, clone)
		compressed++
		changedAny = true
	}
	return out, changedAny, compressed
}

// CompressHistory is the mode-A truncate-in-place policy. It never drops a
// message; when the per-message cap fails to meet the budget, the cap is
// tightened until the budget is met or the floor is reached.
func CompressHistory(
	messages []map[string]any,
	budgetTokens, keepLast, perMsgChars int,
	triggerRatio float64,
) ([]map[string]any, map[string]any) {
	items := make([]map[string]any, len(messages))
	copy(items, messages)
	stats := map[string]any{
		"triggered":         false,
		"mode_used":         "off",
		"before_tokens_est": 0,
		"after_tokens_est":  0,
		"saved_tokens_est":  0,
		"scanned":           0,
		"compressed_blocks": 0,
		"budget_met":        true,
	}
	if len(items) == 0 {
		return items, stats
	}
	before := EstimateMessages(items)
	stats["before_tokens_est"] = before
	stats["after_tokens_est"] = before
	stats["scanned"] = len(items)
	if float64(before) <= float64(budgetTokens)*triggerRatio {
		return items, stats
	}
	if keepLast < 0 {
		keepLast = 0
	}
	if perMsgChars < 1 {
		perMsgChars = 1
	}
	protectedFrom := len(items) - keepLast
	if protectedFrom < 0 {
		protectedFrom = 0
	}
	limit := budgetTokens

	after := before
	compressed := 0
	changedAny := false
	var finalOut []map[string]any
	for {
		// Every tightening pass runs against the *original* history, exactly
		// like the legacy compressor: running on the previous pass's output
		// would shrink the baseline and strand the cap at a loose value.
		out, changed, count := CompressPass(items, protectedFrom, perMsgChars)
		changedAny = changed
		compressed = count
		finalOut = out
		after = EstimateMessages(out)
		if after <= limit || perMsgChars <= FloorChars {
			break
		}
		ratio := 1.0
		if after > 0 {
			ratio = float64(limit) / float64(after)
		}
		next := int(float64(perMsgChars) * math.Max(0.35, ratio))
		// The legacy ladder takes the *smaller* of (nxt, current-100):
		// tightening may jump further than one -100 step when the budget
		// gap is large.
		candidate := perMsgChars - 100
		if next > candidate {
			next = candidate
		}
		if next < FloorChars {
			next = FloorChars
		}
		perMsgChars = next
	}
	if changedAny {
		items = finalOut
	}

	stats["after_tokens_est"] = after
	stats["saved_tokens_est"] = before - after
	stats["triggered"] = changedAny
	if changedAny {
		stats["mode_used"] = "a"
		stats["per_msg_chars_used"] = perMsgChars
	}
	stats["compressed_blocks"] = compressed
	stats["budget_met"] = after <= limit
	return items, stats
}

// -- helpers ---------------------------------------------------------------

func str(value any) string {
	text, _ := value.(string)
	return text
}

func sliceOf(value any) []any {
	list, _ := value.([]any)
	return list
}

func asString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	case bool:
		return strconv.FormatBool(typed)
	}
	return "0"
}
