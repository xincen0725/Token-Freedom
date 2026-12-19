// Package workshop ports the legacy workbuddy_history.py surface the
// sidecar path needs (P2 module #7, part 2): tool-call pairing repair,
// unsendable-name sanitation, DeepSeek reasoning backfill and the
// empty-text-part guard. Messages are plain maps so the sidecar can serialize
// them straight to JSON.
package workshop

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

// MissingResult is what a missing tool result says.
const MissingResult = "(tool result unavailable)"

// UnsendableName stands in for a tool name the upstream would reject.
const UnsendableName = "unsendable_tool"

// EmptyTextFill replaces a zero-length text part: a single space, not an
// empty string.
const EmptyTextFill = " "

// Models whose upstream requires reasoning_content on every assistant row.
var thinkingModelPrefixes = []string{"deepseek"}

var callNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// RepairStats counts what Repair touched.
type RepairStats struct {
	OrphanResults  int
	MissingResults int
	DuplicateIDs   int
	RenamedCalls   int
}

// CallIDs returns the call ids an assistant row carries, in order.
func CallIDs(row map[string]any) []string {
	if roleOf(row) != "assistant" {
		return nil
	}
	var ids []string
	for _, raw := range sliceOf(row["tool_calls"]) {
		call, _ := raw.(map[string]any)
		if call == nil {
			continue
		}
		id := strings.TrimSpace(strValue(call["id"]))
		if id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// SanitiseCallNames replaces history tool_calls names the upstream cannot
// accept; the pairing stays intact. Returns how many were renamed.
func SanitiseCallNames(messages []map[string]any) int {
	touched := 0
	for _, row := range messages {
		if row == nil || roleOf(row) != "assistant" {
			continue
		}
		for _, raw := range sliceOf(row["tool_calls"]) {
			call, _ := raw.(map[string]any)
			if call == nil {
				continue
			}
			function, _ := call["function"].(map[string]any)
			if function == nil {
				continue
			}
			name := strValue(function["name"])
			if callNamePattern.MatchString(name) {
				continue
			}
			function["name"] = UnsendableName
			touched++
		}
	}
	return touched
}

// Repair fixes broken tool-call pairing, conservatively: orphan tool rows
// are dropped, missing results get a placeholder, duplicate call ids keep
// the first occurrence, anything else stays untouched.
func Repair(messages []map[string]any) ([]map[string]any, RepairStats) {
	var stats RepairStats
	if messages == nil {
		return nil, stats
	}

	// Pass 1: drop orphan tool rows; an interleaving row of another role
	// resets the pending pairing.
	seen := map[string]bool{}
	cleaned := []map[string]any{}
	var pending []string
	for _, row := range messages {
		if row == nil {
			cleaned = append(cleaned, row)
			continue
		}
		switch roleOf(row) {
		case "assistant":
			calls := make([]map[string]any, 0, len(sliceOf(row["tool_calls"])))
			ids := make([]string, 0, len(sliceOf(row["tool_calls"])))
			for _, raw := range sliceOf(row["tool_calls"]) {
				call, _ := raw.(map[string]any)
				if call == nil {
					continue
				}
				id := strings.TrimSpace(strValue(call["id"]))
				if id == "" {
					calls = append(calls, call)
					continue
				}
				if seen[id] {
					stats.DuplicateIDs++
					continue
				}
				seen[id] = true
				calls = append(calls, call)
				ids = append(ids, id)
			}
			if len(calls) != len(sliceOf(row["tool_calls"])) {
				clone := copyRow(row)
				clone["tool_calls"] = calls
				row = clone
			}
			pending = append([]string(nil), ids...)
			cleaned = append(cleaned, row)
		case "tool":
			id := strings.TrimSpace(strValue(row["tool_call_id"]))
			if id == "" || !contains(pending, id) {
				stats.OrphanResults++
				continue
			}
			pending = removeFirst(pending, id)
			cleaned = append(cleaned, row)
		default:
			cleaned = append(cleaned, row)
		}
	}

	// Pass 2: fill the gaps. A call whose result never arrived gets a
	// placeholder appended after the real results, so an existing result
	// never moves.
	out := []map[string]any{}
	index := 0
	for index < len(cleaned) {
		row := cleaned[index]
		out = append(out, row)
		index++
		if row == nil || roleOf(row) != "assistant" {
			continue
		}
		ids := CallIDs(row)
		if len(ids) == 0 {
			continue
		}
		present := map[string]bool{}
		look := index
		for look < len(cleaned) {
			next := cleaned[look]
			if next == nil || roleOf(next) != "tool" {
				break
			}
			present[strings.TrimSpace(strValue(next["tool_call_id"]))] = true
			out = append(out, next)
			look++
		}
		for _, id := range ids {
			if present[id] {
				continue
			}
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": id,
				"content":      MissingResult,
			})
			stats.MissingResults++
		}
		index = look
	}

	// Pass 3: rename calls the upstream validator would reject, last so the
	// passes above work on the transcript the client actually produced.
	stats.RenamedCalls = SanitiseCallNames(out)
	return out, stats
}

// WantsReasoningBackfill reports whether this model needs reasoning_content
// backfilled, reading the three thinking shapes seen in bodies.
func WantsReasoningBackfill(model string, thinking any) bool {
	name := strings.ToLower(strings.TrimSpace(model))
	matched := false
	for _, prefix := range thinkingModelPrefixes {
		if strings.HasPrefix(name, prefix) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	switch typed := thinking.(type) {
	case map[string]any:
		kind := strings.ToLower(strings.TrimSpace(strValue(typed["type"])))
		if kind == "disabled" {
			return false
		}
		return true
	case bool:
		return typed
	default:
		// Unset: the upstream's default for these models is thinking on.
		return true
	}
}

// BackfillReasoning gives assistant rows a reasoning_content placeholder
// when missing: the field must exist, and never an invented trace.
func BackfillReasoning(messages []map[string]any, model string, thinking any) int {
	if !WantsReasoningBackfill(model, thinking) {
		return 0
	}
	touched := 0
	for _, row := range messages {
		if row == nil || roleOf(row) != "assistant" {
			continue
		}
		if _, found := row["reasoning_content"]; found {
			continue
		}
		row["reasoning_content"] = ""
		touched++
	}
	return touched
}

// GuardEmptyText fills empty text parts so a length-validating upstream
// never sees a zero-length one; a string body that parses as a part list is
// rewritten too. Returns how many parts were filled.
func GuardEmptyText(messages []map[string]any) int {
	filled := 0
	for _, row := range messages {
		if row == nil {
			continue
		}
		switch content := row["content"].(type) {
		case []map[string]any:
			for _, part := range content {
				if part != nil && strValue(part["type"]) == "text" && isEmptyText(part["text"]) {
					part["text"] = EmptyTextFill
					filled++
				}
			}
		case []any:
			parts := make([]map[string]any, 0, len(content))
			ok := true
			for _, raw := range content {
				part, isPart := raw.(map[string]any)
				if !isPart {
					ok = false
					break
				}
				parts = append(parts, part)
			}
			if !ok {
				continue
			}
			for _, part := range parts {
				if strValue(part["type"]) == "text" && isEmptyText(part["text"]) {
					part["text"] = EmptyTextFill
					filled++
				}
			}
		case string:
			stripped := strings.TrimLeft(content, " \t\r\n")
			if !strings.HasPrefix(stripped, "[") {
				continue
			}
			var parsed []any
			if err := json.Unmarshal([]byte(stripped), &parsed); err != nil || len(parsed) == 0 {
				continue
			}
			parts := make([]map[string]any, 0, len(parsed))
			allMaps := true
			for _, raw := range parsed {
				part, isPart := raw.(map[string]any)
				if !isPart {
					allMaps = false
					break
				}
				parts = append(parts, part)
			}
			if !allMaps {
				continue
			}
			changed := false
			for _, part := range parts {
				if strValue(part["type"]) == "text" && isEmptyText(part["text"]) {
					part["text"] = EmptyTextFill
					changed = true
					filled++
				}
			}
			if changed {
				row["content"] = marshalNoHTML(parts)
			}
		}
	}
	return filled
}

// -- helpers ---------------------------------------------------------------

func isEmptyText(value any) bool {
	switch typed := value.(type) {
	case nil:
		return true
	case string:
		return typed == ""
	}
	return false
}

func roleOf(row map[string]any) string {
	return strValue(row["role"])
}

func strValue(value any) string {
	text, _ := value.(string)
	return text
}

func sliceOf(value any) []any {
	if list, ok := value.([]any); ok {
		return list
	}
	// Natively built payloads (not JSON-decoded) carry this shape.
	if list, ok := value.([]map[string]any); ok {
		out := make([]any, len(list))
		for index, item := range list {
			out[index] = item
		}
		return out
	}
	return nil
}

func copyRow(row map[string]any) map[string]any {
	clone := make(map[string]any, len(row))
	for key, value := range row {
		clone[key] = value
	}
	return clone
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func removeFirst(items []string, target string) []string {
	for index, item := range items {
		if item == target {
			return append(items[:index], items[index+1:]...)
		}
	}
	return items
}

func marshalNoHTML(value any) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return ""
	}
	return strings.TrimSuffix(buffer.String(), "\n")
}
