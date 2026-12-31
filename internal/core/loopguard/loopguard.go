// Package loopguard detects a model that keeps repeating the same tool call
// and nudges it forward (legacy core/loop_guard.py).
//
// Measured 2026-12-23 on three sessions: 1,774 tool calls, 940 of them
// byte-identical repeats of an earlier (tool, arguments, result) -- 53% -- and
// never two identical calls in a row. The model rotated between three files:
// read A, read B, read C, read A again. Consecutive-call thresholds never
// fire on that shape; a sliding window does (window 20, repeat 3 fired in all
// three loop sessions, 0 times in the normal ones).
//
// The action is deliberately advisory: the request's last tool result gets a
// short diagnostic appended, nothing is removed, no tool result is forged,
// and the client's own history is untouched. Whether the model acts on it is
// still the model's call.
//
// Pure functions only: no settings, no I/O, no logging. The caller reads the
// switches and logs the hit.
package loopguard

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// How many completed tool rounds the window covers (legacy DEFAULT_WINDOW).
const DefaultWindow = 20

// Occurrences of the same signature inside the window before the guard
// speaks (legacy DEFAULT_REPEAT).
const DefaultRepeat = 3

// Marker starts the diagnostic so a second pass over the same history does not
// append a second copy, and so a log search finds every hit.
const Marker = "[gateway loop guard]"

// DefaultExempt names tools whose whole job is to wait or poll: waiting on a
// teammate or a background job is supposed to repeat. Compared
// case-insensitively after trimming.
var DefaultExempt = []string{
	"wait_agent",
	"job_output",
	"job_list",
	"list_agents",
	"team_task_list",
	"team_task_get",
	"sleep",
	"poll",
}

// Verdict is what the guard saw. Kind is "" when nothing was detected,
// "soft" at the repeat threshold, "hard" at twice the threshold.
type Verdict struct {
	Kind   string
	Tool   string
	Count  int
	Window int
}

// Detected reports whether the guard saw a loop.
func (v Verdict) Detected() bool { return v.Kind != "" }

// Inspect reports whether the most recent tool round repeats an earlier one in
// the window. Only the last round is judged: its signature is counted among
// the last window completed rounds (itself included).
func Inspect(messages []contracts.Message, window, repeat int, exempt []string) Verdict {
	if window < 2 || repeat < 2 || len(messages) == 0 {
		return Verdict{}
	}
	rounds := completedRounds(messages, exemptSet(exempt))
	if len(rounds) < repeat {
		return Verdict{}
	}
	recent := rounds
	if len(recent) > window {
		recent = recent[len(recent)-window:]
	}
	callID, signature := recent[len(recent)-1].callID, recent[len(recent)-1].signature
	count := 0
	for _, round := range recent {
		if round.signature == signature {
			count++
		}
	}
	if count < repeat {
		return Verdict{}
	}
	tool := ""
	for index := len(messages) - 1; index >= 0; index-- {
		message := messages[index]
		if message.Role != contracts.RoleAssistant || len(message.ToolCalls) == 0 {
			continue
		}
		for _, call := range message.ToolCalls {
			if call.ID == callID {
				tool = call.Function.Name
				break
			}
		}
		if tool != "" {
			break
		}
	}
	kind := "soft"
	if count >= repeat*2 {
		kind = "hard"
	}
	return Verdict{Kind: kind, Tool: tool, Count: count, Window: window}
}

// Apply appends the diagnostic to the last tool message when a loop is
// detected. The last message is the tool result the model is about to read,
// so the nudge lands where it is seen next, keeping role/tool_call_id pairing
// valid. The input request is never mutated.
func Apply(request contracts.CanonicalRequest, window, repeat int, exempt []string) (contracts.CanonicalRequest, Verdict) {
	if repeat < 2 || window < 2 {
		return request, Verdict{}
	}
	verdict := Inspect(request.Messages, window, repeat, exempt)
	if !verdict.Detected() {
		return request, verdict
	}
	if len(request.Messages) == 0 {
		return request, verdict
	}
	last := request.Messages[len(request.Messages)-1]
	if last.Role != contracts.RoleTool || strings.Contains(last.Text(), Marker) {
		return request, verdict
	}
	messages := make([]contracts.Message, len(request.Messages))
	copy(messages, request.Messages)
	content := last.Text() + "\n\n" + text(verdict, repeat)
	messages[len(messages)-1].Content = &content
	request.Messages = messages
	return request, verdict
}

type round struct {
	callID    string
	signature string
}

// completedRounds returns the (call_id, signature) rounds after the last user
// message. Stops at the last user turn so a loop in an earlier turn does not
// keep nagging after the operator has said something new. Tool messages whose
// call has no recorded assistant call, failure results, and exempt (wait/poll)
// tools are skipped.
func completedRounds(messages []contracts.Message, exempt map[string]bool) []round {
	boundary := -1
	for index, message := range messages {
		if message.Role == contracts.RoleUser {
			boundary = index
		}
	}
	pending := map[string]callRecord{}
	out := []round{}
	for _, message := range messages[boundary+1:] {
		if message.Role == contracts.RoleAssistant && len(message.ToolCalls) > 0 {
			for _, call := range message.ToolCalls {
				pending[call.ID] = callRecord{name: call.Function.Name, arguments: call.Function.Arguments}
			}
			continue
		}
		if message.Role != contracts.RoleTool || message.ToolCallID == "" {
			continue
		}
		call, ok := pending[message.ToolCallID]
		if !ok {
			continue
		}
		content := message.Text()
		if looksLikeFailure(content) {
			continue
		}
		if exempt[strings.ToLower(strings.TrimSpace(call.name))] {
			continue
		}
		out = append(out, round{callID: message.ToolCallID, signature: signatureOf(call.name, call.arguments, content)})
	}
	return out
}

type callRecord struct {
	name      string
	arguments string
}

func exemptSet(exempt []string) map[string]bool {
	set := make(map[string]bool, len(exempt))
	for _, name := range exempt {
		if name == "" {
			continue
		}
		set[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return set
}

// looksLikeFailure reports whether the tool result is a failure receipt:
// re-running a command that failed is a legitimate retry, not a loop.
func looksLikeFailure(content string) bool {
	for _, line := range strings.Split(content, "\n") {
		if after, ok := strings.CutPrefix(line, "Exit Code: "); ok {
			if isPositiveDecimal(after) {
				return true
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "Stderr: "); ok {
			// legacy `^Stderr: (?!\(empty\))\s*\S`: a line whose remainder
			// begins with "(empty)" is excluded even if more text follows,
			// otherwise any non-whitespace character counts.
			if !strings.HasPrefix(after, "(empty)") && strings.TrimSpace(after) != "" {
				return true
			}
			continue
		}
		if strings.HasPrefix(line, "Traceback (most recent call last):") {
			return true
		}
		for _, prefix := range []string{"Error: ", "ERROR: ", "FATAL: ", "Exception: "} {
			if after, ok := strings.CutPrefix(line, prefix); ok {
				if after != "" && !startsWithSpace(after) {
					return true
				}
			}
		}
	}
	return false
}

func isPositiveDecimal(text string) bool {
	if text == "" || text[0] < '1' || text[0] > '9' {
		return false
	}
	for index := 1; index < len(text); index++ {
		if text[index] < '0' || text[index] > '9' {
			return false
		}
	}
	return true
}

func startsWithSpace(text string) bool {
	r, _ := utf8.DecodeRuneInString(text)
	return unicode.IsSpace(r)
}

func signatureOf(name, arguments, result string) string {
	sum := sha1.Sum([]byte(result))
	payload := strings.Join([]string{name, normalisedArguments(arguments), hex.EncodeToString(sum[:])}, "\x00")
	digest := sha1.Sum([]byte(payload))
	return hex.EncodeToString(digest[:])
}

// normalisedArguments mirrors legacy _normalised_arguments: JSON arguments are
// re-serialised with sorted keys and no insignificant whitespace, so key order
// and spacing do not hide a repeat; a non-JSON string falls back to its trimmed
// text. The digest is only ever compared inside one process, so the exact
// bytes need not match Python's json.dumps separators.
func normalisedArguments(raw string) string {
	var parsed any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return strings.TrimSpace(raw)
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(parsed); err != nil {
		return raw
	}
	return strings.TrimRight(buffer.String(), "\n")
}

func text(verdict Verdict, repeat int) string {
	tool := verdict.Tool
	if tool == "" {
		tool = "tool"
	}
	lines := []string{
		Marker + " 这个工具调用（" + tool + "）及其结果在最近 " +
			strconv.Itoa(verdict.Window) + " 次调用中已出现 " + strconv.Itoa(verdict.Count) + " 次，内容完全相同。",
		Marker + " 不要再次调用它：证据已经在上面的上下文里，请直接用它推进任务" +
			"（修改文件、运行命令、给出结论）。",
		Marker + " 如果确实需要新信息，请换一个文件、换一个范围或换一个工具；" +
			"如果这是刻意轮询，请说明在等什么、间隔多久。",
	}
	if verdict.Kind == "hard" {
		lines = append(lines, Marker+" 重复次数已达到 "+strconv.Itoa(verdict.Count)+
			"（阈值 "+strconv.Itoa(repeat*2)+"）：继续重复只会消耗上下文，不会带来新信息。")
	}
	return strings.Join(lines, "\n")
}
