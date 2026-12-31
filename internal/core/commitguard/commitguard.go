// Package commitguard implements commit semantics: a promise of action is
// not an action (legacy core/commit_guard.py).
//
// DeepSeek's 1214 snapshot (and, in weaker form, other reasoning-tuned
// snapshots) sometimes ends a turn with a complete plan and a closing line
// like 「现在去做」/ "I'll continue with the tests" -- but no tool calls.
// Every layer downstream sees a well-formed final answer: the model said what
// it would do next, the protocol carried a complete message, the harness
// marks the turn complete. Nothing happens.
//
// The guard closes the gap: a turn that ends with text only (no tool calls)
// whose tail reads as a forward commitment is not treated as final. The same
// request is re-issued upstream once with a nudge appended, telling the model
// to stop planning and call the tool. The nudge count is capped (default 1,
// zero disables) so a genuinely looping conversation cannot turn one empty
// round into an unbounded chain.
package commitguard

import (
	"regexp"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// Chinese + English forward commitments. The regex is alternation, so any hit
// decides. Compiled case-insensitively: an assistant answer happily opens
// "Let me now run..." and a case-sensitive pattern would miss it.
var commitmentPatterns = compileAll(
	// 「现在去做」「接下来我会」「我将继续」「让我来」 style closers.
	`现在(开始|去|来|动手|执行|做|写|创建|投递|发送|运行|跑)`,
	`(接下来|下面|随后|接着)(我|就|让我)?(会|将|要|来|开始)`,
	`我(将|会|这就|这就去|继续)(执行|开始|进行|完成|去|做|处理|跑|写|投递|发送|创建)`,
	`(立即|马上去|马上)执行`,
	`现在(我|就)(把|来|开始)`,
	`let me (now |just )?(run|execute|do|start|perform|work on|continue|create|write|send)`,
	`i('ll| will|'m going to| am going to) (now |just |go |proceed to |continue (with |to )?|run|execute|start|do|perform|create|write|send|implement)`,
	`(now|next)[,，]? (i'll|i will|let me|proceeding|executing|running)`,
)

// Lines that *look* like commitments but are reports of work already done, or
// offers awaiting the operator's go-ahead. A hit suppresses the guard.
var negativePatterns = compileAll(
	`(已经|刚刚|已)(完成|执行|运行|跑完|做完)`,
	`(已完成|执行完毕|已运行|已生效)`,
	`(如果|如需|若)(你|您)?(需要|想|同意|确认)`,
	`(等你|待你|请您|请确认|请回复)`,
	`(ready to|waiting for|shall i|would you like|want me to)`,
	`(i've |i have |we've |we have )(completed|finished|executed|run)`,
)

func compileAll(patterns ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, regexp.MustCompile("(?i)"+pattern))
	}
	return out
}

// Nudge is the injected instruction. Addressed to the model as a user turn:
// the upstreams reject a second system row, and a user turn is what the
// agent-loop harnesses themselves use to say "go on".
const Nudge = "（系统提示：你上一条回复只描述了下一步计划，没有发出任何工具调用，回合已经结束，" +
	"什么都没有执行。请不要复述计划：立即用工具调用执行你刚才说的动作。" +
	"如果确实无事可做，回复 DONE 并说明原因。）"

// LooksLikeUncommitted reports whether an assistant turn promises work it did
// not do. Deliberately conservative: a commitment pattern must hit and no
// negative pattern may. Only the tail (last 400 characters of the trimmed
// text) is read, so a stale "已完成" early in a long report cannot block a
// genuine commitment at the end, and padding in front cannot hide one.
func LooksLikeUncommitted(text string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	tail := tailRunes(strings.TrimSpace(text), 400)
	for _, pattern := range negativePatterns {
		if pattern.MatchString(tail) {
			return false
		}
	}
	for _, pattern := range commitmentPatterns {
		if pattern.MatchString(tail) {
			return true
		}
	}
	return false
}

func tailRunes(text string, count int) string {
	runes := []rune(text)
	if len(runes) <= count {
		return text
	}
	return string(runes[len(runes)-count:])
}

// BuildFollowUp returns the re-issued request: same conversation, the empty
// turn recorded as an assistant row, a nudge appended as the user turn. Tools,
// model, sampling and stream settings carry over untouched.
func BuildFollowUp(request contracts.CanonicalRequest, emptyText string) contracts.CanonicalRequest {
	messages := make([]contracts.Message, len(request.Messages), len(request.Messages)+2)
	copy(messages, request.Messages)
	assistant := emptyText
	nudge := Nudge
	messages = append(messages,
		contracts.Message{Role: contracts.RoleAssistant, Content: &assistant},
		contracts.Message{Role: contracts.RoleUser, Content: &nudge},
	)
	request.Messages = messages
	return request
}

// StreamGuard watches one upstream leg's canonical events and decides whether
// it ended text-only with a forward commitment. It is the Go shape of legacy
// commit_guard.guarded: events flow through untouched while the guard only
// observes; the caller re-issues the returned follow-up and feeds its events
// through the same sink (continuations are not guarded again, matching the
// legacy single re-issue).
type StreamGuard struct {
	maxContinuations int
	sawToolCall      bool
	text             strings.Builder
}

// NewStreamGuard builds a guard for one request; maxContinuations <= 0
// disables the continuation.
func NewStreamGuard(maxContinuations int) *StreamGuard {
	return &StreamGuard{maxContinuations: maxContinuations}
}

// Observe records one canonical event of the current leg. Error, usage and
// done events are ignored: only tool calls and text deltas matter.
func (g *StreamGuard) Observe(event contracts.CanonicalEvent) {
	if g == nil {
		return
	}
	switch event.Type {
	case contracts.EventTypeToolCallDelta:
		g.sawToolCall = true
	case contracts.EventTypeTextDelta:
		if event.Delta != nil && *event.Delta != "" {
			g.text.WriteString(*event.Delta)
		}
	}
}

// FollowUp decides, after a clean leg closed, whether to re-issue request with
// the recorded empty turn and the nudge. A turn with any tool call, no text,
// ordinary text, or the continuation switched off answers false.
func (g *StreamGuard) FollowUp(request contracts.CanonicalRequest) (contracts.CanonicalRequest, bool) {
	if g == nil || g.maxContinuations <= 0 || g.sawToolCall || g.text.Len() == 0 {
		return request, false
	}
	joined := g.text.String()
	if !LooksLikeUncommitted(joined) {
		return request, false
	}
	return BuildFollowUp(request, joined), true
}

// Text returns the text deltas observed so far (for logging).
func (g *StreamGuard) Text() string {
	if g == nil {
		return ""
	}
	return g.text.String()
}
