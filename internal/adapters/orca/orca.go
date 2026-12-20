// Package orca ports the OrcaTerm native adapter's reply→event path
// (legacy providers/orca_native.py, the pure-text leaf): DSML call
// parsing, Claude-tag re-classification, fenced-envelope extraction and
// the events_from_stream_text completion/ask/text flow. It sits on top of
// the vendored protocol leaf (internal/orca2api).
package orca

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/orca2api"
)

// tagOpen/tagClose name the Claude-style tags the filter re-classifies.
var tagOpen = map[string]string{"thinking": "<thinking>", "tool_use": "<tool_use>"}
var tagClose = map[string]string{"thinking": "</thinking>", "tool_use": "</tool_use>"}

// dsmlMark is the permissive DSML mark class (| ｜ ǀ ∣ : U+007C U+FF5C
// U+01C0 U+2223). Go's RE2 has no \u escapes, so the rare marks are
// spelled as literal runes.
const dsmlMark = `[|｜ǀ∣]{2}`

var (
	dsmlStart       = regexp.MustCompile(`(?i)<` + dsmlMark + `\s*DSML\s*` + dsmlMark)
	dsmlInvokeName  = regexp.MustCompile(`(?i)invoke\s+name\s*=\s*["']([^"']+)["']`)
	dsmlInvokeClose = regexp.MustCompile(`(?i)</` + dsmlMark + `\s*DSML\s*` + dsmlMark + `\s*invoke\s*>`)
	dsmlParam       = regexp.MustCompile(`(?is)parameter\s+name\s*=\s*["']([^"']+)["'][^>]*>(.*?)</` + dsmlMark + `\s*DSML\s*` + dsmlMark + `\s*parameter>`)
	dsmlBlock       = regexp.MustCompile(`(?is)<` + dsmlMark + `.*?(</` + dsmlMark + `\s*DSML[^>]*>|$)`)
	dsmlTag         = regexp.MustCompile(`(?i)</?` + dsmlMark + `\s*DSML[^>]*>`)
)

// HasDSML reports whether a reply carries a DSML call marker at all.
func HasDSML(text any) bool {
	return dsmlStart.MatchString(orca2api.TextOf(text))
}

// StripDSML removes DSML blocks from prose, keeping whatever sat around
// them: two passes, balanced blocks first then marker-shaped debris.
func StripDSML(text string) string {
	return strings.TrimSpace(dsmlTag.ReplaceAllString(dsmlBlock.ReplaceAllString(text, ""), ""))
}

// parseDSMLCall parses a DSML call block into {"name", args}, or nil
// while the closing invoke tag has not arrived. JSON parameters decode;
// unparsable ones stay strings.
func parseDSMLCall(text any) map[string]any {
	src := orca2api.TextOf(text)
	match := dsmlInvokeName.FindStringSubmatch(src)
	if match == nil || strings.TrimSpace(match[1]) == "" {
		return nil
	}
	if !dsmlInvokeClose.MatchString(src) {
		return nil
	}
	args := map[string]any{}
	for _, param := range dsmlParam.FindAllStringSubmatch(src, -1) {
		key := strings.TrimSpace(param[1])
		if key == "" {
			continue
		}
		raw := strings.TrimSpace(param[2])
		var decoded any
		if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
			args[key] = decoded
		} else {
			args[key] = raw
		}
	}
	return map[string]any{"name": strings.TrimSpace(match[1]), "args": args}
}

// parseToolTag parses the Claude shape {"name":…, "input":{…}} into a
// tool request.
func parseToolTag(body string) map[string]any {
	text := strings.TrimSpace(body)
	if text == "" {
		return nil
	}
	var node map[string]any
	if err := json.Unmarshal([]byte(text), &node); err != nil {
		return nil
	}
	name := ""
	for _, key := range []string{"name", "tool", "tool_name"} {
		if value, ok := node[key].(string); ok {
			name = value
			break
		}
	}
	args := node["input"]
	if args == nil {
		args = node["args"]
		if args == nil {
			args = node["arguments"]
		}
	}
	if args == nil {
		args = map[string]any{}
	}
	argsDict, ok := args.(map[string]any)
	if !ok {
		argsDict = map[string]any{}
	}
	if name == "" {
		return nil
	}
	return map[string]any{"name": name, "args": argsDict}
}

// parseEnvelopeBody parses a fenced ```json envelope into a tool request.
func parseEnvelopeBody(body string) map[string]any {
	text := strings.TrimSpace(body)
	if strings.HasPrefix(text, "json") {
		text = strings.TrimLeft(text[4:], " \t\r\n")
	}
	var node map[string]any
	if err := json.Unmarshal([]byte(text), &node); err != nil {
		return nil
	}
	if tool, ok := node["tool"].(map[string]any); ok {
		name, _ := tool["name"].(string)
		args, _ := tool["args"].(map[string]any)
		if name != "" {
			if args == nil {
				args = map[string]any{}
			}
			return map[string]any{"name": name, "args": args}
		}
	}
	if node["action"] == "review" {
		return parseToolTag(text)
	}
	return nil
}

// TagFilter splits Claude-style <thinking>/<tool_use> tags out of the
// answer, exactly like the legacy _ClientTagFilter: partial tags are held
// back, an unterminated block flushes as text.
type TagFilter struct {
	pending  string
	mode     string // "text" | "thinking" | "tool_use"
	collect  []string
	Thinking []string
	Tools    []map[string]any
}

// Feed consumes one text piece; returns ("text"|"reasoning", chunk) pairs
// in order.
func (f *TagFilter) Feed(piece string) [][2]string {
	out := [][2]string{}
	if piece == "" {
		return out
	}
	f.pending += piece
	for f.pending != "" {
		if f.mode == "text" {
			if start := dsmlStartIndex(f.pending); start >= 0 {
				if start > 0 {
					out = append(out, [2]string{"text", f.pending[:start]})
					f.pending = f.pending[start:]
					continue
				}
				parsed := parseDSMLCall(f.pending)
				if parsed == nil {
					break // still streaming; wait for the closing tag
				}
				f.Tools = append(f.Tools, parsed)
				f.pending = StripDSML(f.pending)
				continue
			}
			if strings.HasPrefix(f.pending, "```") {
				end := strings.Index(f.pending[3:], "```")
				if end < 0 {
					break // wait for the closing fence
				}
				body := f.pending[3 : 3+end]
				f.pending = f.pending[3+end+3:]
				parsed := parseEnvelopeBody(body)
				if parsed != nil {
					f.Tools = append(f.Tools, parsed)
					continue
				}
				// not a tool request: a fenced block the model wrote as part
				// of its answer must survive verbatim.
				out = append(out, [2]string{"text", "```" + body + "```"})
				continue
			}
			index := strings.IndexByte(f.pending, '<')
			if index < 0 {
				out = append(out, [2]string{"text", f.pending})
				f.pending = ""
				break
			}
			if index > 0 {
				out = append(out, [2]string{"text", f.pending[:index]})
				f.pending = f.pending[index:]
			}
			found := false
			for name, tag := range tagOpen {
				if strings.HasPrefix(f.pending, tag) {
					f.mode = name
					f.collect = nil
					f.pending = f.pending[len(tag):]
					found = true
					break
				}
			}
			if found {
				continue
			}
			// a prefix of a known tag is not text yet: wait for the rest.
			if anyTagPrefix(f.pending) {
				break
			}
			// an unrelated "<" belongs to the answer.
			out = append(out, [2]string{"text", "<"})
			f.pending = f.pending[1:]
			continue
		}
		closing := tagClose[f.mode]
		index := strings.Index(f.pending, closing)
		if index < 0 {
			f.collect = append(f.collect, f.pending)
			f.pending = ""
			break
		}
		f.collect = append(f.collect, f.pending[:index])
		body := strings.Join(f.collect, "")
		f.pending = f.pending[index+len(closing):]
		if f.mode == "thinking" {
			if body != "" {
				f.Thinking = append(f.Thinking, body)
				out = append(out, [2]string{"reasoning", body})
			}
		} else {
			if parsed := parseToolTag(body); parsed != nil {
				f.Tools = append(f.Tools, parsed)
			}
		}
		f.mode = "text"
		f.collect = nil
	}
	return out
}

// Flush releases anything held back when the stream ended mid-tag.
func (f *TagFilter) Flush() [][2]string {
	out := [][2]string{}
	if f.mode == "text" && f.pending != "" {
		if strings.HasPrefix(f.pending, "```") {
			if parsed := parseEnvelopeBody(f.pending[3:]); parsed != nil {
				f.Tools = append(f.Tools, parsed)
				f.pending = ""
				return out
			}
		}
		if HasDSML(f.pending) {
			if parsed := parseDSMLCall(f.pending); parsed != nil {
				f.Tools = append(f.Tools, parsed)
				f.pending = ""
				return out
			}
			if cleaned := StripDSML(f.pending); cleaned != "" {
				out = append(out, [2]string{"text", cleaned})
			}
			f.pending = ""
			return out
		}
		out = append(out, [2]string{"text", f.pending})
		f.pending = ""
	} else if f.mode != "text" {
		body := strings.Join(f.collect, "") + f.pending
		f.pending = ""
		f.collect = nil
		if body != "" {
			kind := "text"
			if f.mode == "thinking" {
				kind = "reasoning"
			}
			out = append(out, [2]string{kind, body})
		}
		f.mode = "text"
	}
	return out
}

func dsmlStartIndex(text string) int {
	loc := dsmlStart.FindStringIndex(text)
	if loc == nil {
		return -1
	}
	return loc[0]
}

func anyTagPrefix(text string) bool {
	for _, tag := range tagOpen {
		if strings.HasPrefix(tag, text) {
			return true
		}
	}
	return false
}

// EventsFromStreamText converts an assembled envelope text into canonical
// events: the pure completion/ask/text path (bridge off, nothing
// declared), which is exactly what the golden samples pin.
func EventsFromStreamText(rawText, thinkText string, measuredUsage map[string]any, promptTokens int) []contracts.CanonicalEvent {
	packed := orca2api.Unpack(rawText)
	return CompletionEvents(packed, thinkText, measuredUsage, promptTokens)
}

// CompletionEvents renders the completion/ask/text flow for one unpacked
// envelope: thinking first, answer through the tag filter, estimated or
// measured usage, done reason.
func CompletionEvents(packed orca2api.Unpacked, thinkText string, measuredUsage map[string]any, promptTokens int) []contracts.CanonicalEvent {
	answer := orca2api.StripEnvelopes(orca2api.RenderAnswer(packed), nil)
	answer = dropEnvelopeFragment(answer)
	think := packed.Thinking
	if think == "" {
		think = thinkText
	}
	events := []contracts.CanonicalEvent{}
	if think != "" {
		events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeReasoningDelta, Delta: &think})
	}
	if answer != "" {
		filter := &TagFilter{}
		for _, pair := range filter.Feed(answer) {
			events = append(events, tagPairEvent(pair))
		}
		for _, pair := range filter.Flush() {
			events = append(events, tagPairEvent(pair))
		}
		for index, call := range filter.Tools {
			arguments, _ := json.Marshal(unwrapArgs(call["args"]))
			argumentsText := string(arguments)
			name := ""
			if value, ok := call["name"].(string); ok {
				name = value
			}
			id := "call_" + newCallID()
			events = append(events, contracts.CanonicalEvent{
				Type: contracts.EventTypeToolCallDelta,
				ToolCall: &contracts.ToolCallDelta{
					Index: index, ID: &id, Name: &name, ArgumentsDelta: argumentsText,
				},
			})
		}
	}
	if measuredUsage != nil {
		usage := &contracts.Usage{
			InputTokens:     asInt(measuredUsage["prompt_tokens"]),
			OutputTokens:    asInt(measuredUsage["completion_tokens"]),
			CachedTokens:    asInt(measuredUsage["cached_tokens"]),
			ReasoningTokens: asInt(measuredUsage["reasoning_tokens"]),
			Source:          "upstream",
		}
		events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
	} else {
		usage := &contracts.Usage{
			InputTokens:     promptTokens,
			OutputTokens:    orca2api.EstimateTokens(answer),
			ReasoningTokens: orca2api.EstimateTokens(think),
			Source:          "estimated",
		}
		events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeUsage, Usage: usage})
	}
	done := "stop"
	for _, event := range events {
		if event.Type == contracts.EventTypeToolCallDelta {
			done = "tool_calls"
			break
		}
	}
	events = append(events, contracts.CanonicalEvent{Type: contracts.EventTypeDone, FinishReason: done})
	return events
}

func tagPairEvent(pair [2]string) contracts.CanonicalEvent {
	delta := pair[1]
	kind := contracts.EventTypeTextDelta
	if pair[0] == "reasoning" {
		kind = contracts.EventTypeReasoningDelta
	}
	return contracts.CanonicalEvent{Type: kind, Delta: &delta}
}

func unwrapArgs(value any) map[string]any {
	if dict, ok := value.(map[string]any); ok {
		return dict
	}
	return map[string]any{}
}

func asInt(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case string:
		var decoded float64
		if err := json.Unmarshal([]byte(typed), &decoded); err == nil {
			return int(decoded)
		}
	}
	return 0
}

// dropEnvelopeFragment removes a reply cut off mid-envelope: the model was
// starting a tool request, not answering.
func dropEnvelopeFragment(text string) string {
	lower := strings.ToLower(text)
	if strings.HasPrefix(lower, "{\"action\"") || strings.HasPrefix(lower, `{"action"`) {
		// a bare envelope opening with no balanced close.
		if !strings.Contains(text[:min(len(text), 4096)], "\"taskCompletion\"") &&
			!strings.Contains(text[:min(len(text), 4096)], "\"answer\"") {
			return ""
		}
	}
	return text
}

var callIDCounter uint32

func newCallID() string {
	// the upstream ids are uuid4().hex[:12]; same shape, unmocked.
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		callIDCounter++
		return itoa(callIDCounter)
	}
	return hex.EncodeToString(b[:])
}

func itoa(value uint32) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
