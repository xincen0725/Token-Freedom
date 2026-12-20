package orca2api

import (
	"encoding/json"
	"regexp"
	"strings"
)

// fenceRE matches a ``` fence with an optional info string; the inner
// group spans the fence's contents.
var fenceRE = regexp.MustCompile("(?s)```[ \t]*[A-Za-z]*[ \t]*\n?(.*?)```")

// placeholderRunRE matches a run of dots, ellipses or dashes.
var placeholderRunRE = regexp.MustCompile(`^(?:\.{2,}|…+|⋯+|·{3,}|-{2,}|—+|~{2,}|={2,})$`)

// IsPlaceholder reports whether a payload quotes the format rather than
// answering. Deliberately narrow: consulted only to choose between two
// envelopes, so a false positive discards a real answer.
func IsPlaceholder(value any) bool {
	text, ok := value.(string)
	if !ok {
		return true
	}
	got := strings.TrimSpace(text)
	if got == "" {
		return true
	}
	low := strings.ToLower(got)
	if PlaceholderExact[low] || PlaceholderExact[got] {
		return true
	}
	if placeholderRunRE.MatchString(got) {
		return true
	}
	if strings.HasPrefix(got, "<") && strings.HasSuffix(got, ">") {
		inner := strings.TrimSpace(got[1 : len(got)-1])
		if inner == "" || placeholderRunRE.MatchString(inner) {
			return true
		}
		lowInner := strings.ToLower(inner)
		if len([]rune(inner)) <= PlaceholderMax {
			for _, hint := range PlaceholderHints {
				if strings.Contains(lowInner, hint) {
					return true
				}
			}
		}
	}
	return false
}

// fenceSpan is one fenced region: (openStart, innerStart, innerEnd, closeEnd).
func fenceSpans(body string) [][4]int {
	matches := fenceRE.FindAllStringSubmatchIndex(body, -1)
	spans := make([][4]int, 0, len(matches))
	for _, match := range matches {
		spans = append(spans, [4]int{match[0], match[2], match[3], match[1]})
	}
	return spans
}

// enclosingFence returns the outermost span of the innermost fenced region
// containing body[at:end+1], or nil.
func enclosingFence(spans [][4]int, at, end int) (int, int, bool) {
	best := -1
	for index, span := range spans {
		if at >= span[1] && end < span[2] {
			if best == -1 || span[1] > spans[best][1] {
				best = index
			}
		}
	}
	if best == -1 {
		return 0, 0, false
	}
	return spans[best][0], spans[best][3], true
}

// balancedEnd returns the index of the '}' closing the '{' at start, or
// -1 when it never closes. Scans instead of parsing: the envelope can sit
// behind prose and only a scan tells a brace in a string from a real one.
func balancedEnd(text string, start int) int {
	if start < 0 || start >= len(text) || text[start] != '{' {
		return -1
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(text); i++ {
		ch := text[i]
		if inString {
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
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// enumCandidates returns every brace-balanced object that holds an envelope,
// left to right, each with the spans the stripper needs.
type candidate struct {
	env   map[string]any
	start int // index of '{', inclusive
	end   int // index of '}', inclusive
	cutLo int // what to delete when it is not the reply
	cutHi int // fence when it sat in one, else the object
}

func fetchCandidates(body string) []candidate {
	spans := fenceSpans(body)
	out := []candidate{}
	at := 0
	for {
		index := strings.IndexByte(body[at:], '{')
		if index < 0 {
			break
		}
		pos := at + index
		end := balancedEnd(body, pos)
		if end < 0 {
			break
		}
		parsed, ok := parseEnvelope(body[pos : end+1])
		if !ok {
			at = pos + 1
			continue
		}
		cand := candidate{env: parsed, start: pos, end: end, cutLo: pos, cutHi: end + 1}
		if lo, hi, found := enclosingFence(spans, pos, end); found {
			cand.cutLo, cand.cutHi = lo, hi
		}
		out = append(out, cand)
		at = end + 1
	}
	return out
}

// parseEnvelope parses a JSON object and unwraps the nested layers
// (status wrappers with code+data); returns nil when no envelope.
func parseEnvelope(text string) (map[string]any, bool) {
	var parsed any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil, false
	}
	env := unwrapEnvelope(parsed)
	return env, env != nil
}

// unwrapEnvelope mirrors the legacy _inner: an envelope is recognised by
// action or answer keys; a code+data wrapper is descended up to eight
// layers deep.
func unwrapEnvelope(obj any) map[string]any {
	dict, ok := obj.(map[string]any)
	if !ok {
		return nil
	}
	if isEnvelope(dict) {
		return dict
	}
	for range 8 {
		if _, hasData := dict["data"]; !hasData {
			return nil
		}
		if _, hasCode := dict["code"]; !hasCode {
			return nil
		}
		inner := dict["data"]
		switch typed := inner.(type) {
		case string:
			var decoded any
			if err := json.Unmarshal([]byte(typed), &decoded); err != nil {
				return nil
			}
			if env, ok := decoded.(map[string]any); ok && isEnvelope(env) {
				return env
			}
			dict, ok = decoded.(map[string]any)
			if !ok {
				return nil
			}
		case map[string]any:
			if isEnvelope(typed) {
				return typed
			}
			dict = typed
		default:
			return nil
		}
	}
	return nil
}

// isEnvelope recognises an envelope by its action field, or an object
// carrying an answer key. The action set keeps arbitrary JSON out.
func isEnvelope(obj map[string]any) bool {
	if action, ok := obj["action"].(string); ok {
		return action == "completion" || action == "ask" || action == "review"
	}
	for _, key := range AnswerKeys {
		if _, ok := obj[key].(string); ok {
			return true
		}
	}
	return false
}

// longestString is the last-resort answer pick: the longest string value
// that is not envelope scaffolding.
func longestString(obj map[string]any) string {
	best := ""
	for key, value := range obj {
		if nonAnswerKeys[key] {
			continue
		}
		if text, ok := value.(string); ok && len(text) > len(best) {
			best = text
		}
	}
	return strings.TrimSpace(best)
}

// answerText reads one completion envelope's reply text.
func answerText(env map[string]any) string {
	for _, key := range AnswerKeys {
		if answer, ok := env[key].(string); ok && strings.TrimSpace(answer) != "" {
			return strings.TrimSpace(answer)
		}
	}
	return longestString(env)
}

// payloadOf renders the value a caller would actually see for a candidate.
func payloadOf(env map[string]any) string {
	switch env["action"] {
	case "review":
		if tool, ok := env["tool"].(string); ok {
			return tool
		}
		return "tool"
	case "ask":
		if question, ok := env["question"].(string); ok && strings.TrimSpace(question) != "" {
			return strings.TrimSpace(question)
		}
		return strings.Join(OptionsOf(env["options"]), "\n")
	default:
		return answerText(env)
	}
}

// OptionsOf extracts option strings: bare strings or {label,value} objects.
func OptionsOf(value any) []string {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, item := range list {
		switch typed := item.(type) {
		case string:
			if text := strings.TrimSpace(typed); text != "" {
				out = append(out, text)
			}
		case map[string]any:
			for _, key := range []string{"label", "title", "text", "value"} {
				if got, ok := typed[key].(string); ok && strings.TrimSpace(got) != "" {
					out = append(out, strings.TrimSpace(got))
					break
				}
			}
		}
	}
	return out
}

// choose picks the reply candidate: a live payload beats a placeholder,
// among equals the last wins, all-placeholder falls back to the first.
func choose(cands []candidate) candidate {
	live := []candidate{}
	for _, cand := range cands {
		if !IsPlaceholder(payloadOf(cand.env)) {
			live = append(live, cand)
		}
	}
	if len(live) > 0 {
		return live[len(live)-1]
	}
	return cands[0]
}

// mergeSpans merges overlapping or touching spans, sorted.
func mergeSpans(regions [][2]int) [][2]int {
	type span struct{ lo, hi int }
	spans := make([]span, 0, len(regions))
	for _, region := range regions {
		spans = append(spans, span{region[0], region[1]})
	}
	for i := 1; i < len(spans); i++ {
		for j := i; j > 0 && spans[j].lo < spans[j-1].lo; j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	merged := []span{}
	for _, item := range spans {
		if len(merged) > 0 && item.lo <= merged[len(merged)-1].hi {
			if item.hi > merged[len(merged)-1].hi {
				merged[len(merged)-1].hi = item.hi
			}
			continue
		}
		merged = append(merged, item)
	}
	out := make([][2]int, len(merged))
	for index, item := range merged {
		out[index] = [2]int{item.lo, item.hi}
	}
	return out
}

// attachHead / attachTail: characters that must not be pushed onto a new
// line by deleting a block in front of them.
const attachHead = ",.;:!?)]}>，。、；：？！）」』】》”’…"
const attachTail = "([{<（「『【《“‘"

// joinPieces joins stripped non-empty pieces so a deleted block leaves no
// orphan mark.
func joinPieces(pieces ...string) string {
	out := []string{}
	for _, piece := range pieces {
		piece = strings.TrimSpace(piece)
		if piece == "" {
			continue
		}
		if len(out) > 0 && (strings.ContainsRune(attachTail, []rune(out[len(out)-1])[len([]rune(out[len(out)-1]))-1]) ||
			strings.ContainsRune(attachHead, []rune(piece)[0])) {
			out[len(out)-1] = out[len(out)-1] + piece
		} else {
			out = append(out, piece)
		}
	}
	return strings.Join(out, "\n")
}

// cutOut returns body[lo:hi] with every cut span removed, joined.
func cutOut(body string, lo, hi int, cuts [][2]int) string {
	if hi <= lo {
		return ""
	}
	pieces := []string{}
	cur := lo
	for _, cut := range cuts {
		if cut[1] <= lo || cut[0] >= hi {
			continue
		}
		if cut[0] > cur {
			pieces = append(pieces, body[cur:min(cut[0], hi)])
		}
		if cut[1] > cur {
			cur = cut[1]
		}
		if cur >= hi {
			break
		}
	}
	if cur < hi {
		pieces = append(pieces, body[cur:hi])
	}
	return joinPieces(pieces...)
}

// stripAround returns the prose before and after the chosen envelope, with
// every other placeholder envelope gone.
func stripAround(body string, cands []candidate, chosen candidate) (string, string) {
	cuts := [][2]int{}
	for _, cand := range cands {
		if cand.start == chosen.start && cand.end == chosen.end {
			continue
		}
		if !IsPlaceholder(payloadOf(cand.env)) {
			continue
		}
		lo, hi := cand.cutLo, cand.cutHi
		if lo <= chosen.start && hi > chosen.end {
			lo, hi = cand.start, cand.end+1
		}
		cuts = append(cuts, [2]int{lo, hi})
	}
	if chosen.cutLo < chosen.start || chosen.cutHi > chosen.end+1 {
		cuts = append(cuts, [2]int{chosen.cutLo, chosen.cutHi})
	}
	merged := mergeSpans(cuts)
	return cutOut(body, 0, chosen.start, merged),
		cutOut(body, chosen.end+1, len(body), merged)
}

// Pack renders one envelope into an Unpacked.
func pack(env map[string]any, outside, tail string) Unpacked {
	action := ""
	if value, ok := env["action"].(string); ok {
		action = value
	}
	thinking := ""
	if text, ok := env["thinking"].(string); ok {
		thinking = strings.TrimSpace(text)
	}
	if action == "review" {
		tool, _ := env["tool"].(map[string]any)
		return Unpacked{Answer: "", Outside: outside, Action: action,
			Thinking: thinking, Tool: tool, Tail: tail}
	}
	if action == "ask" {
		question := ""
		if text, ok := env["question"].(string); ok {
			question = strings.TrimSpace(text)
		}
		return Unpacked{Answer: question, Outside: outside, Action: action,
			Question: question, Options: OptionsOf(env["options"]),
			Thinking: thinking, Tail: tail}
	}
	return Unpacked{Answer: answerText(env), Outside: outside, Action: action,
		Thinking: thinking, Tail: tail}
}

// Unpack takes one assistant reply apart into (prose before, answer, prose
// after), with the legacy parse order: fenced blocks and bare objects are
// the same candidate walk, positional facts, no preference for fences.
func Unpack(text any) Unpacked {
	body := ""
	if text != nil {
		body = strings.TrimSpace(toStringValue(text))
	}
	if body == "" {
		return Unpacked{}
	}
	cands := fetchCandidates(body)
	if len(cands) == 0 {
		return Unpacked{Answer: body, Outside: ""}
	}
	chosen := choose(cands)
	outside, tail := stripAround(body, cands, chosen)
	return pack(chosen.env, outside, tail)
}

func toStringValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
