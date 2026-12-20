// Package orca2api ports the vendored OrcaTerm upstream protocol leaf
// (legacy apihub/vendor/orca2api/protocol_orca.py, reply-envelope family):
// fence scanning, brace-balanced JSON candidates, envelope unpack/choose/
// strip, placeholder detection and token estimation. It is a pure text
// library: no network, no account, no side effects — the P5 OrcaTerm
// adapter and the golden replay both sit on top of it.
package orca2api

import "strings"

// ErrPrefix marks upstream refusals that arrive inside the stream.
const ErrPrefix = "[ERROR]"

// DoneMark is the stream's normal end marker.
const DoneMark = "[DONE]"

// BridgeServer is the envelope's deliberately virtual tool-server name
// (verbatim from tool-prompt.js:18): the upstream does not know it, so it
// hands bridged calls back to the caller instead of routing them into its
// own tool table.
const BridgeServer = "dsh-tools"

// AnswerKeys are the keys an answer may arrive under, most specific first.
var AnswerKeys = []string{
	"taskCompletion",
	"task_completion",
	"finalAnswer",
	"final_answer",
	"answer",
	"content",
	"message",
	"text",
	"result",
	"reply",
}

// PlaceholderExact is the payload set that quotes the shape of an envelope
// instead of being one — consulted only to choose between candidates.
var PlaceholderExact = map[string]bool{
	"...":           true,
	"…":             true,
	"……":            true,
	". . .":         true,
	"xxx":           true,
	"xxxx":          true,
	"xxxxx":         true,
	"placeholder":   true,
	"your answer":   true,
	"the answer":    true,
	"todo":          true,
	"tbd":           true,
	"n/a":           true,
	"示例":            true,
	"占位符":           true,
	"此处填写":          true,
	"这里填写":          true,
	"填写内容":          true,
	"你的回答":          true,
	"回答内容":          true,
	"<answer>":      true,
	"<your answer>": true,
	"<result>":      true,
	"<response>":    true,
}

// PlaceholderHints marks an angle-wrapped payload as an instruction about
// the field rather than its value.
var PlaceholderHints = []string{
	"填写",
	"待补",
	"占位",
	"示例",
	"你的回答",
	"回答内容",
	"your answer",
	"placeholder",
	"fill in",
}

// PlaceholderMax caps angle-wrapped payloads that can be a field name.
const PlaceholderMax = 24

// nonAnswerKeys describe the envelope, never the reply; excluded from the
// longest-string fallback.
var nonAnswerKeys = map[string]bool{
	"action": true, "tool": true, "question": true, "options": true,
	"ph_1": true, "type": true, "code": true, "id": true, "status": true,
	"role": true, "model": true,
}

// Unpacked is one assistant reply taken apart.
type Unpacked struct {
	Answer   string         // what the caller should treat as the answer
	Outside  string         // prose before the envelope, never dropped
	Action   string         // completion / ask / "" when there was none
	Question string         // the request to the user, when action == ask
	Options  []string       // offered choices, when action == ask
	Thinking string         // the model's own thinking
	Tool     map[string]any // tool request, when action == "review"
	Tail     string         // prose after the envelope
}

// Found reports whether an envelope was present.
func (u Unpacked) Found() bool { return u.Action != "" }

// IsAsk reports whether this turn is a question to the user.
func (u Unpacked) IsAsk() bool { return u.Action == "ask" }

// Text returns everything the user is owed, in reading order: the
// out-of-envelope prose first because that is where it was.
func (u Unpacked) Text() string {
	return joinNonEmpty([]string{u.Outside, u.Answer, u.Tail})
}

func joinNonEmpty(parts []string) string {
	out := []string{}
	for _, part := range parts {
		if part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, "\n\n")
}
