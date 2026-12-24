// Package ctxtrim — legacy drop-the-middle trimming policy plus the
// context-overflow detection helpers (legacy providers/context_trim.py
// message_chars / total_chars / trim_history / is_context_overflow /
// overflow_message, lines 297-415).
package ctxtrim

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	// TrimThresholdChars is the char count above which trimming starts.
	TrimThresholdChars = 400_000
	// TrimTargetChars is the char budget the kept slice aims at.
	TrimTargetChars = 200_000
	// KeepRecentMessages is the newest-turn floor that is always kept.
	KeepRecentMessages = 8
)

// OverflowMarkers are the upstream refusal wordings that mean "input too
// long" (legacy _OVERFLOW_MARKERS).
var OverflowMarkers = []string{
	"context_length_exceeded",
	"too many tokens",
	"prompt is too long",
	"maximum context",
	"max context",
	"input tokens exceed",
	"reduce the length of the",
	"上下文",
}

// MessageChars is the characters one message contributes. Images do not
// count: they travel outside the text budget.
func MessageChars(message any) int {
	row, ok := message.(map[string]any)
	if !ok {
		return 0
	}
	switch content := row["content"].(type) {
	case string:
		return utf8.RuneCountInString(content)
	case []any:
		total := 0
		for _, part := range content {
			block, isObject := part.(map[string]any)
			if !isObject {
				continue
			}
			kind := str(block["type"])
			switch kind {
			case "text", "reasoning":
				total += utf8.RuneCountInString(pyStr(block["text"]))
			case "tool-call":
				total += utf8.RuneCountInString(pyStr(block["arguments"]))
				total += utf8.RuneCountInString(pyStr(block["name"]))
			}
		}
		return total
	}
	return 0
}

// pyStr approximates Python str(x or "") for the scalar shapes a block holds.
func pyStr(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'g', -1, 64)
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(typed)
	}
	return fmt.Sprintf("%v", value)
}

// TotalChars sums MessageChars over the list.
func TotalChars(messages []any) int {
	total := 0
	for _, message := range messages {
		total += MessageChars(message)
	}
	return total
}

// TrimInfo is the report trim_history returns beside the kept slice.
type TrimInfo struct {
	Trimmed     bool
	Dropped     int
	BeforeChars int
	AfterChars  int
	BeforeToks  int
	AfterToks   int
}

// Row is the trimmed message list (loose any rows, the legacy dict shape).
func rowsToMaps(rows []any) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		if object, ok := row.(map[string]any); ok {
			out = append(out, object)
		} else {
			out = append(out, nil)
		}
	}
	return out
}

func roleOfRow(row any) string {
	if object, ok := row.(map[string]any); ok {
		return str(object["role"])
	}
	return ""
}

func carriesInstructionsRow(row any) bool {
	if object, ok := row.(map[string]any); ok {
		return CarriesInstructions(object["content"])
	}
	return false
}

// TrimHistory is the drop-the-middle policy: the leading system/developer
// rows and instruction carriers stay, the newest keepRecent messages stay,
// older turns are pulled back while they fit the target, and a trailing
// tool result is never separated from the call before it.
func TrimHistory(messages []any, threshold, target, keepRecent int) ([]any, TrimInfo) {
	if threshold <= 0 {
		threshold = TrimThresholdChars
	}
	if target <= 0 {
		target = TrimTargetChars
	}
	if keepRecent <= 0 {
		keepRecent = KeepRecentMessages
	}
	items := append([]any(nil), messages...)
	before := TotalChars(items)
	info := TrimInfo{
		BeforeChars: before, AfterChars: before,
		BeforeToks: EstimateMessages(rowsToMaps(items)),
		AfterToks:  EstimateMessages(rowsToMaps(items)),
	}
	if before <= threshold || len(items) == 0 {
		return items, info
	}

	head := []any{}
	start := 0
	for start < len(items) {
		role := roleOfRow(items[start])
		if role != "system" && role != "developer" {
			break
		}
		head = append(head, items[start])
		start++
	}
	// The official client hangs its standing instructions on the first user
	// turn inside a wrapper; without collecting them the drop pass removes
	// the instructions along with the oldest turn.
	for start < len(items) && carriesInstructionsRow(items[start]) {
		head = append(head, items[start])
		start++
	}

	hardKeep := keepRecent
	if len(items)-start < hardKeep {
		hardKeep = len(items) - start
	}
	cut := len(items) - hardKeep
	tail := append([]any(nil), items[cut:]...)
	keptChars := TotalChars(head) + TotalChars(tail)

	for cut > start {
		candidate := items[cut-1]
		chars := MessageChars(candidate)
		if keptChars+chars > target {
			break
		}
		tail = append([]any{candidate}, tail...)
		keptChars += chars
		cut--
	}
	// A tool result without the call that produced it breaks the protocol.
	for cut > start && roleOfRow(items[cut]) == "tool" {
		cut--
		tail = append([]any{items[cut]}, tail...)
		keptChars += MessageChars(items[cut])
	}
	kept := append(append([]any(nil), head...), tail...)
	info.Trimmed = len(kept) < len(items)
	info.Dropped = len(items) - len(kept)
	info.AfterChars = TotalChars(kept)
	info.AfterToks = EstimateMessages(rowsToMaps(kept))
	return kept, info
}

// IsContextOverflow reports whether an upstream refusal is really "input too
// long".
func IsContextOverflow(text string) bool {
	low := strings.ToLower(text)
	for _, marker := range OverflowMarkers {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// OverflowMessage is the operator-facing refusal text (with thousands
// separators on the char count).
func OverflowMessage(beforeChars int, trimmed bool) string {
	parts := []string{"输入超出模型上下文上限。"}
	if beforeChars > 0 {
		parts = append(parts, "本次约 "+withThousands(beforeChars)+" 字符。")
	}
	if trimmed {
		parts = append(parts, "已尝试自动精简历史，仍然超限。")
	}
	parts = append(parts, "建议新建会话，或精简需求后重试。")
	return strings.Join(parts, "")
}

func withThousands(value int) string {
	digits := strconv.Itoa(value)
	negative := strings.HasPrefix(digits, "-")
	if negative {
		digits = digits[1:]
	}
	out := ""
	for index, r := range digits {
		if index > 0 && (len(digits)-index)%3 == 0 {
			out += ","
		}
		out += string(r)
	}
	if negative {
		return "-" + out
	}
	return out
}
