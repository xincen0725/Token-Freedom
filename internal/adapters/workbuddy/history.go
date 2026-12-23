// Package workbuddy — P8 history-repair slice: repair broken tool-call
// pairing before the history goes upstream (legacy
// providers/workbuddy_history.py lines 1-553).
//
// The upstream is strict about the assistant/tool pairing:
//
//   - an assistant row that carries tool_calls must be followed by one tool
//     row per call id;
//   - a tool row with no preceding call is an orphan;
//   - a call id that appears twice is a duplicate record.
//
// Any of the three makes the upstream reject the whole conversation with
// 400 / 11148 ("tool records incomplete" / "duplicate"), not just the broken
// turn. Clients break this easily: an aborted stream leaves a call without a
// result, a retry duplicates a result, and some UIs insert a user message
// between the call and its result.
//
// The repair is deliberately conservative — it never rewrites content:
//
//   - orphan tool rows are dropped (there is nothing to attach them to);
//   - a call with no result gets a placeholder tool row so the pairing is
//     complete — the model sees "result unavailable" instead of a rejected
//     turn;
//   - duplicate call ids keep the first occurrence;
//   - row order is otherwise untouched.
package workbuddy

import (
	"encoding/json"
	"regexp"
	"strings"
)

// MissingToolResult is what a missing tool result says. Kept short and
// factual: the model must not mistake it for a real answer.
const MissingToolResult = "(tool result unavailable)"

// UnsendableToolName stands in for a tool name the upstream would reject.
// Deliberately legal and obviously not a real tool, so a model reading the
// history does not mistake it for something it can call again.
const UnsendableToolName = "unsendable_tool"

// EmptyTextFill: what an empty text part is replaced with. A single space,
// not an empty string: the upstream rejects a zero-length text part with
// 400 / 11151 and retires the conversation, while a space is semantically
// nothing.
const EmptyTextFill = " "

// callNameRE is the upstream's Go validator input shape for a function
// name. Kept in step with workbuddy_tools.TOOL_NAME_RE: that one guards the
// tools declaration, this one guards the tool_calls already in the history,
// and a name rejected by either kills the whole request.
var callNameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func callIDsOf(row any) []string {
	object, isObject := row.(map[string]any)
	if !isObject || object["role"] != "assistant" {
		return nil
	}
	calls, isList := object["tool_calls"].([]any)
	if !isList {
		return nil
	}
	ids := []string{}
	for _, rawCall := range calls {
		call, isCall := rawCall.(map[string]any)
		if !isCall {
			continue
		}
		callID := strings.TrimSpace(stringifyValue(call["id"]))
		if callID != "" {
			ids = append(ids, callID)
		}
	}
	return ids
}

// SanitiseCallNames replaces history tool_calls names the upstream cannot
// accept (mutates the function maps in place).
//
// filter_tool_names drops an unusable entry from tools, but the assistant
// rows already in the history still name it. The validator rejects the
// whole request by path tools[N].function.name with code 11133 ("Invalid
// request parameters"), and the declaration being gone makes no difference
// — measured 2026-12-10 on www.workbuddy.ai with a Chinese tool name.
//
// The name is not dropped and the call is not removed: the model's own
// record of what it called is what the next turn reasons about, and
// deleting it would make the transcript claim a call never happened. It is
// replaced with a legal placeholder of the same shape, which keeps the
// pairing intact and tells the reader the original name was not forwardable.
func SanitiseCallNames(messages []any) int {
	touched := 0
	for _, row := range messages {
		object, isObject := row.(map[string]any)
		if !isObject || object["role"] != "assistant" {
			continue
		}
		calls, isList := object["tool_calls"].([]any)
		if !isList {
			continue
		}
		for _, rawCall := range calls {
			call, isCall := rawCall.(map[string]any)
			if !isCall {
				continue
			}
			function, isFunction := call["function"].(map[string]any)
			if !isFunction {
				continue
			}
			name := stringifyValue(function["name"])
			if callNameRE.MatchString(name) {
				continue
			}
			function["name"] = UnsendableToolName
			touched++
		}
	}
	return touched
}

// RepairStats counts what was touched so the caller can log it instead of
// silently changing a conversation.
type RepairStats struct {
	OrphanResults  int
	MissingResults int
	DuplicateIDs   int
	RenamedCalls   int
}

// Repair returns the repaired messages and what it changed.
func Repair(messages []any) ([]any, RepairStats) {
	stats := RepairStats{}
	if messages == nil {
		return []any{}, stats
	}
	// Pass 1: drop orphan tool rows and duplicate ids.
	seenIDs := map[string]bool{}
	cleaned := []any{}
	pendingCalls := []string{}
	for _, message := range messages {
		row, isObject := message.(map[string]any)
		if !isObject {
			cleaned = append(cleaned, message)
			continue
		}
		role, _ := row["role"].(string)
		if role == "assistant" {
			rawCalls := []any{}
			if list, isList := row["tool_calls"].([]any); isList {
				for _, rawCall := range list {
					if _, isCall := rawCall.(map[string]any); isCall {
						rawCalls = append(rawCalls, rawCall)
					}
				}
			}
			kept := []any{}
			ids := []string{}
			for _, rawCall := range rawCalls {
				call := rawCall.(map[string]any)
				callID := strings.TrimSpace(stringifyValue(call["id"]))
				if callID == "" {
					kept = append(kept, call)
					continue
				}
				if seenIDs[callID] {
					// Duplicate id across the history: keep the first.
					stats.DuplicateIDs++
					continue
				}
				seenIDs[callID] = true
				kept = append(kept, call)
				ids = append(ids, callID)
			}
			if len(kept) != len(rawCalls) {
				copied := copyMapW(row)
				copied["tool_calls"] = kept
				row = copied
			}
			pendingCalls = append([]string{}, ids...)
			cleaned = append(cleaned, row)
			continue
		}
		if role == "tool" {
			callID := strings.TrimSpace(stringifyValue(row["tool_call_id"]))
			if callID == "" || !containsString(pendingCalls, callID) {
				stats.OrphanResults++
				continue
			}
			pendingCalls = removeStringFrom(pendingCalls, callID)
			cleaned = append(cleaned, row)
			continue
		}
		// Any other role between a call and its results closes the pairing.
		cleaned = append(cleaned, row)
	}

	// Pass 2: fill the gaps. A call whose result never arrived gets a
	// placeholder so the assistant row is not left dangling.
	out := []any{}
	for index := 0; index < len(cleaned); {
		row := cleaned[index]
		out = append(out, row)
		index++
		object, isObject := row.(map[string]any)
		if !isObject || object["role"] != "assistant" {
			continue
		}
		ids := callIDsOf(row)
		if len(ids) == 0 {
			continue
		}
		// Collect the run of tool rows that follows this assistant row, copy
		// them as-is, then append placeholders for whatever is missing. The
		// placeholders go after the real results so an existing result never
		// moves position.
		present := map[string]bool{}
		look := index
		for look < len(cleaned) {
			nxt, isNextObject := cleaned[look].(map[string]any)
			if !isNextObject || nxt["role"] != "tool" {
				break
			}
			present[strings.TrimSpace(stringifyValue(nxt["tool_call_id"]))] = true
			out = append(out, nxt)
			look++
		}
		for _, callID := range ids {
			if present[callID] {
				continue
			}
			out = append(out, map[string]any{
				"role":         "tool",
				"tool_call_id": callID,
				"content":      MissingToolResult,
			})
			stats.MissingResults++
		}
		index = look
	}
	// Pass 3: rename calls the upstream validator would reject. Done last so
	// the passes above work on the transcript the client actually produced.
	stats.RenamedCalls = SanitiseCallNames(out)
	return out, stats
}

func containsString(rows []string, target string) bool {
	for _, row := range rows {
		if row == target {
			return true
		}
	}
	return false
}

func removeStringFrom(rows []string, target string) []string {
	out := rows[:0]
	for _, row := range rows {
		if row != target {
			out = append(out, row)
		}
	}
	return out
}

// ThinkingModelPrefixes are models whose upstream requires
// reasoning_content on every assistant row once thinking is on. Measured on
// the sidecar: without the field the request comes back 400, and the client
// fills it with a placeholder rather than the real trace when the user did
// not keep one.
var ThinkingModelPrefixes = []string{"deepseek"}

// WantsReasoningBackfill: whether this model needs reasoning_content
// backfilled.
//
// thinking accepts the three shapes seen in bodies: {"type":"enabled"|
// "disabled"}, a bare boolean, or unset (nil).
func WantsReasoningBackfill(model string, thinking any) bool {
	name := strings.ToLower(model)
	matched := false
	for _, prefix := range ThinkingModelPrefixes {
		if strings.HasPrefix(name, prefix) {
			matched = true
			break
		}
	}
	if !matched {
		return false
	}
	if object, isObject := thinking.(map[string]any); isObject {
		kind := strings.ToLower(strings.TrimSpace(stringifyValue(object["type"])))
		if kind == "disabled" {
			return false
		}
		return true
	}
	if flag, isBool := thinking.(bool); isBool {
		return flag
	}
	// Unset: the upstream's default for these models is thinking on.
	return true
}

// BackfillReasoning gives assistant rows a reasoning_content placeholder
// when missing (in place).
//
// Only rows that carry tool calls or prose are touched; the value is an
// empty string, never an invented trace — the upstream only needs the field
// to exist, and fabricating reasoning would put words in the model's mouth.
// Returns how many rows were touched.
func BackfillReasoning(messages []any, model string, thinking any) int {
	if !WantsReasoningBackfill(model, thinking) {
		return 0
	}
	touched := 0
	for _, row := range messages {
		object, isObject := row.(map[string]any)
		if !isObject || object["role"] != "assistant" {
			continue
		}
		if _, hasField := object["reasoning_content"]; hasField {
			continue
		}
		object["reasoning_content"] = ""
		touched++
	}
	return touched
}

// GuardEmptyText fills empty text parts, in real part lists and in
// sniffer-parsed strings (in place).
//
// The upstream validates every text part by length. A tool that returns
// [{"type":"text","text":""}] — a screenshot grab with no caption, an
// empty form scrape — therefore kills the whole conversation with 400 /
// 11151, and every retry replays the same history. It also sniffs a string
// body that starts with "[" as a part list, so the same fix has to run on
// JSON-looking strings, not just on real arrays.
//
// Returns how many parts were filled.
func GuardEmptyText(messages []any) int {
	filled := 0
	for _, row := range messages {
		object, isObject := row.(map[string]any)
		if !isObject {
			continue
		}
		content := object["content"]
		if parts, isList := content.([]any); isList {
			for _, rawPart := range parts {
				part, isPart := rawPart.(map[string]any)
				if !isPart || part["type"] != "text" {
					continue
				}
				if isEmptyTextValue(part["text"]) {
					part["text"] = EmptyTextFill
					filled++
				}
			}
			continue
		}
		text, isString := content.(string)
		if !isString {
			continue
		}
		stripped := strings.TrimLeft(text, " \t\r\n\f\v")
		if !strings.HasPrefix(stripped, "[") {
			continue
		}
		var parsed any
		if json.Unmarshal([]byte(stripped), &parsed) != nil {
			continue
		}
		parts, isList := parsed.([]any)
		if !isList || len(parts) == 0 {
			continue
		}
		allObjects := true
		for _, rawPart := range parts {
			if _, isPart := rawPart.(map[string]any); !isPart {
				allObjects = false
				break
			}
		}
		if !allObjects {
			continue
		}
		changed := false
		for _, rawPart := range parts {
			part := rawPart.(map[string]any)
			if part["type"] == "text" && isEmptyTextValue(part["text"]) {
				part["text"] = EmptyTextFill
				changed = true
				filled++
			}
		}
		if changed {
			buffer, err := marshalNoEscape(parts)
			if err == nil {
				object["content"] = buffer
			}
		}
	}
	return filled
}

func isEmptyTextValue(value any) bool {
	if value == nil {
		return true
	}
	if text, isString := value.(string); isString {
		return text == ""
	}
	return false
}

// marshalNoEscape renders JSON the way Python's json.dumps(...,
// ensure_ascii=False) does: unescaped HTML and the ", "/": " separators
// (Go's encoder emits compact JSON, which would make a byte comparison
// against the legacy transcript fail).
func marshalNoEscape(value any) (string, error) {
	buffer := &strings.Builder{}
	encoder := json.NewEncoder(buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return "", err
	}
	return pythonizeJSONText(strings.TrimRight(buffer.String(), "\n")), nil
}

func pythonizeJSONText(compact string) string {
	out := strings.Builder{}
	inString := false
	escaped := false
	for index := 0; index < len(compact); index++ {
		ch := compact[index]
		if inString {
			out.WriteByte(ch)
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
			out.WriteByte(ch)
		case ',', ':':
			out.WriteByte(ch)
			out.WriteByte(' ')
		default:
			out.WriteByte(ch)
		}
	}
	return out.String()
}

// MirrorModelPrefixes are families whose upstream reads "reasoning" rather
// than "reasoning_content". The measured list comes from the sidecar
// (mirror_upstream_reasoning); a client that keeps the trace under the
// DeepSeek spelling would otherwise lose it on every replay, and multi-turn
// thinking would restart from nothing.
var MirrorModelPrefixes = []string{"kimi", "glm", "minimax", "mimo", "step", "space-bunny"}

// MirrorReasoning copies reasoning_content into reasoning for models that
// read it (in place).
//
// Only fills a missing value; an existing reasoning is never overwritten.
// Returns how many rows were touched.
func MirrorReasoning(messages []any, model string) int {
	name := strings.ToLower(strings.TrimSpace(model))
	matched := false
	for _, prefix := range MirrorModelPrefixes {
		if name == prefix || strings.HasPrefix(name, prefix+"-") {
			matched = true
			break
		}
	}
	if !matched {
		return 0
	}
	touched := 0
	for _, row := range messages {
		object, isObject := row.(map[string]any)
		if !isObject || object["role"] != "assistant" {
			continue
		}
		content, contentIsString := object["reasoning_content"].(string)
		existing, existingIsString := object["reasoning"].(string)
		if contentIsString && strings.TrimSpace(content) != "" &&
			!(existingIsString && strings.TrimSpace(existing) != "") {
			object["reasoning"] = content
			touched++
		}
	}
	return touched
}

func emptyContent(value any) bool {
	if value == nil {
		return true
	}
	if text, isString := value.(string); isString {
		return text == ""
	}
	if list, isList := value.([]any); isList {
		return len(list) == 0
	}
	return false
}

// mergeContent joins two assistant texts without inventing structure.
//
// Part arrays are left as the leading message's value: concatenating them
// would have to decide what to do with images, and that decision is not
// ours to make.
func mergeContent(left, right any) any {
	if emptyContent(left) {
		return right
	}
	if emptyContent(right) {
		return left
	}
	leftText, leftIsString := left.(string)
	rightText, rightIsString := right.(string)
	if leftIsString && rightIsString {
		return leftText + "\n" + rightText
	}
	return left
}

// MergeAdjacentToolCalls merges back-to-back assistant tool_calls rows into
// one.
//
// A parallel batch replayed as several adjacent assistant messages — each
// carrying one call, or one carrying text and one carrying calls — makes
// the upstream answer 400 / 11148 and retire the conversation. Merging the
// declarations restores the shape it accepts; only adjacent rows are
// touched.
func MergeAdjacentToolCalls(messages []any) ([]any, bool) {
	if len(messages) < 2 {
		return messages, false
	}
	out := []any{}
	changed := false
	for _, message := range messages {
		row, isObject := message.(map[string]any)
		if isObject && row["role"] == "assistant" && len(out) > 0 {
			previous, previousIsObject := out[len(out)-1].(map[string]any)
			if previousIsObject && previous["role"] == "assistant" {
				prevCalls, prevIsList := previous["tool_calls"].([]any)
				calls, callsIsList := row["tool_calls"].([]any)
				if prevIsList && len(prevCalls) > 0 && callsIsList && len(calls) > 0 {
					merged := copyMapW(previous)
					merged["tool_calls"] = append(append([]any{}, prevCalls...), calls...)
					content := mergeContent(previous["content"], row["content"])
					if content != nil {
						merged["content"] = content
					}
					if reason, ok := row["reasoning_content"]; ok && truthyOf(reason) {
						if existing, has := merged["reasoning_content"]; !has || !truthyOf(existing) {
							merged["reasoning_content"] = reason
						}
					}
					out[len(out)-1] = merged
					changed = true
					continue
				}
				content, contentIsString := row["content"].(string)
				if len(calls) == 0 && contentIsString && content != "" &&
					prevIsList && len(prevCalls) > 0 && emptyContent(previous["content"]) {
					merged := copyMapW(previous)
					merged["content"] = content
					if reason, ok := row["reasoning_content"]; ok && truthyOf(reason) {
						if existing, has := merged["reasoning_content"]; !has || !truthyOf(existing) {
							merged["reasoning_content"] = reason
						}
					}
					out[len(out)-1] = merged
					changed = true
					continue
				}
			}
		}
		out = append(out, message)
	}
	if !changed {
		return messages, false
	}
	return out, true
}

// ReorderEarlyToolResults moves a tool result that precedes its call behind
// the assistant batch.
//
// Call ids are unique inside one request, so this is a pure reorder: no
// text changes. Orphan results and calls are left to Repair.
func ReorderEarlyToolResults(messages []any) ([]any, bool) {
	if len(messages) < 2 {
		return messages, false
	}
	callPos := map[string]int{}
	for index, message := range messages {
		object, isObject := message.(map[string]any)
		if !isObject || object["role"] != "assistant" {
			continue
		}
		calls, isList := object["tool_calls"].([]any)
		if !isList {
			continue
		}
		for _, rawCall := range calls {
			call, isCall := rawCall.(map[string]any)
			if !isCall {
				continue
			}
			callID, isString := call["id"].(string)
			if isString && callID != "" {
				if _, seen := callPos[callID]; !seen {
					callPos[callID] = index
				}
			}
		}
	}
	type earlyTool struct {
		index   int
		message any
	}
	early := []earlyTool{}
	for index, message := range messages {
		object, isObject := message.(map[string]any)
		if !isObject || object["role"] != "tool" {
			continue
		}
		callID, isString := object["tool_call_id"].(string)
		if !isString || callID == "" {
			continue
		}
		declared, found := callPos[callID]
		if found && declared > index {
			early = append(early, earlyTool{index: index, message: message})
		}
	}
	if len(early) == 0 {
		return messages, false
	}
	moving := map[int]bool{}
	for _, item := range early {
		moving[item.index] = true
	}
	out := []any{}
	for index, message := range messages {
		if !moving[index] {
			out = append(out, message)
		}
	}
	for _, item := range early {
		row := item.message.(map[string]any)
		callID, _ := row["tool_call_id"].(string)
		placed := false
		for at, candidate := range out {
			candidateObject, isObject := candidate.(map[string]any)
			if !isObject || candidateObject["role"] != "assistant" {
				continue
			}
			calls, isList := candidateObject["tool_calls"].([]any)
			if !isList {
				continue
			}
			matches := false
			for _, rawCall := range calls {
				call, isCall := rawCall.(map[string]any)
				if isCall && call["id"] == callID {
					matches = true
					break
				}
			}
			if !matches {
				continue
			}
			end := at + 1
			for end < len(out) {
				next, isNextObject := out[end].(map[string]any)
				if !isNextObject || next["role"] != "tool" {
					break
				}
				end++
			}
			inserted := append([]any{}, out[:end]...)
			inserted = append(inserted, item.message)
			inserted = append(inserted, out[end:]...)
			out = inserted
			placed = true
			break
		}
		if !placed {
			return messages, false
		}
	}
	return out, true
}

// RepackToolResultBlocks keeps a tool_calls batch and its results adjacent.
//
// The upstream requires every role:"tool" result to follow the assistant
// message that requested it with nothing in between. A notice message that
// lands between two parallel results breaks that pairing; this moves the
// intruders behind the whole batch, preserving their relative order.
func RepackToolResultBlocks(messages []any) ([]any, bool) {
	if len(messages) < 3 {
		return messages, false
	}
	out := []any{}
	changed := false
	index := 0
	for index < len(messages) {
		message := messages[index]
		object, isObject := message.(map[string]any)
		if !isObject || object["role"] != "assistant" {
			out = append(out, message)
			index++
			continue
		}
		calls, isList := object["tool_calls"].([]any)
		if !isList || len(calls) == 0 {
			out = append(out, message)
			index++
			continue
		}
		want := map[any]bool{}
		for _, rawCall := range calls {
			call, isCall := rawCall.(map[string]any)
			if !isCall {
				continue
			}
			if callID, isString := call["id"].(string); isString {
				want[callID] = true
			}
		}
		out = append(out, message)
		index++
		results := []any{}
		between := []any{}
		for index < len(messages) {
			candidate, isCandidateObject := messages[index].(map[string]any)
			if !isCandidateObject {
				break
			}
			role, _ := candidate["role"].(string)
			if role == "tool" {
				callID, isString := candidate["tool_call_id"].(string)
				if isString && want[callID] {
					results = append(results, candidate)
				} else {
					between = append(between, candidate)
				}
				index++
				continue
			}
			if role == "assistant" {
				break
			}
			between = append(between, candidate)
			index++
		}
		if len(results) > 0 {
			out = append(out, results...)
			out = append(out, between...)
			if len(between) > 0 {
				changed = true
			}
		} else {
			out = append(out, between...)
		}
	}
	if !changed {
		return messages, false
	}
	return out, true
}
