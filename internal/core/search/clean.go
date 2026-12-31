package search

import (
	"regexp"
	"strings"
)

var (
	reLineSplit          = regexp.MustCompile(`\r\n|\r|\n`)
	reSelectedRefsOpen   = regexp.MustCompile(`(?i)<selected-refs\b[^>]*>`)
	reSelectedRefsClose  = regexp.MustCompile(`(?s)^.*?</selected-refs\s*>`)
	reSelectedRefsAnyTag = regexp.MustCompile(`(?i)</?selected-refs\b[^>]*>`)
	reLinkPattern        = regexp.MustCompile(`(?i)\[([^\]\n]{0,200})\]\(\s*(https?://(?:[^()\s]|\([^()\s]*\))+)`)
	reBarePattern        = buildBarePattern()
	reTrailing           = buildTrailingPattern()
)

func buildBarePattern() *regexp.Regexp {
	return regexp.MustCompile("(?i)https?://[^\\s<>()\\[\\]{}" + "'" + "`" + "’‘“”…–—" +
		"\u3000-\u303F\u3040-\u30FF\u3400-\u4DBF\u4E00-\u9FFF\uAC00-\uD7AF\uF900-\uFAFF\uFF00-\uFFEF]+")
}

func buildTrailingPattern() *regexp.Regexp {
	return regexp.MustCompile("[.,;:'" + "\"" + "`" + "~|_\\]）、。，；：！？【】《》「」『』“”‘’…—·>]+$")
}

// FindFrameSeparator is legacy find_frame_separator: earliest of "\n\n",
// "\r\n\r\n", "\r\r", "\n\r\n", "\r\n\n". found=false when none.
func FindFrameSeparator(buf string) (pos, length int, found bool) {
	best, bestLen := -1, 0
	for _, sep := range []string{"\n\n", "\r\n\r\n", "\r\r", "\n\r\n", "\r\n\n"} {
		if idx := strings.Index(buf, sep); idx >= 0 && (best < 0 || idx < best) {
			best = idx
			bestLen = len(sep)
		}
	}
	return best, bestLen, best >= 0
}

// ParseSSEFrame is legacy parse_sse_frame -> (event, data): multiple data:
// lines join with "" (no newline); a single leading space after data: is stripped.
func ParseSSEFrame(frame string) (string, string) {
	eventName := ""
	parts := []string{}
	for _, line := range reLineSplit.Split(frame, -1) {
		if strings.HasPrefix(line, "event:") {
			eventName = strings.TrimSpace(line[6:])
		} else if strings.HasPrefix(line, "data:") {
			payload := line[5:]
			if strings.HasPrefix(payload, " ") {
				payload = payload[1:]
			}
			parts = append(parts, payload)
		}
	}
	return eventName, strings.Join(parts, "")
}

// SSEFrames is legacy sse_frames over complete byte chunks: yields raw frame
// strings split on blank lines, and yields a non-empty tail at EOF (the final
// done frame sometimes arrives without a trailing blank line).
func SSEFrames(chunks [][]byte) []string {
	out := []string{}
	buf := ""
	for _, chunk := range chunks {
		if len(chunk) == 0 {
			continue
		}
		buf += strings.ToValidUTF8(string(chunk), "�")
		for {
			pos, length, found := FindFrameSeparator(buf)
			if !found {
				break
			}
			out = append(out, buf[:pos])
			buf = buf[pos+length:]
		}
	}
	if buf != "" {
		out = append(out, buf)
	}
	return out
}

// CleanSynthesis mirrors legacy clean_synthesis exactly: split on opening tag,
// strip everything through the first closing tag in each following segment,
// remove any remaining tags, trim space.
func CleanSynthesis(content string) string {
	parts := reSelectedRefsOpen.Split(content, -1)
	out := parts[0]
	for _, part := range parts[1:] {
		out += reSelectedRefsClose.ReplaceAllString(part, "")
	}
	out = reSelectedRefsAnyTag.ReplaceAllString(out, "")
	return strings.TrimSpace(out)
}

func stripTrailing(value string) string {
	out := reTrailing.ReplaceAllString(strings.TrimSpace(value), "")
	for {
		opens := strings.Count(out, "(")
		closes := strings.Count(out, ")")
		if closes > opens && strings.HasSuffix(out, ")") {
			out = out[:len(out)-1]
			out = reTrailing.ReplaceAllString(out, "")
			continue
		}
		break
	}
	return out
}

// ExtractSources mirrors legacy extract_sources(content): markdown links first
// then bare links outside markdown spans, deduplicated, capped at MaxSources.
func ExtractSources(content string) []map[string]string {
	sources := []map[string]string{}
	seen := map[string]bool{}
	consider := func(url, title string) {
		trimmed := stripTrailing(url)
		lower := strings.ToLower(trimmed)
		if trimmed == "" || (!strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://")) {
			return
		}
		if seen[trimmed] || len(sources) >= MaxSources {
			return
		}
		seen[trimmed] = true
		entry := map[string]string{"url": trimmed}
		if strings.TrimSpace(title) != "" {
			entry["title"] = strings.TrimSpace(title)
		}
		sources = append(sources, entry)
	}
	type span struct{ start, end int }
	spans := []span{}
	for _, match := range reLinkPattern.FindAllStringSubmatchIndex(content, -1) {
		spans = append(spans, span{match[0], match[1]})
		consider(content[match[4]:match[5]], content[match[2]:match[3]])
	}
	for _, match := range reBarePattern.FindAllStringIndex(content, -1) {
		inside := false
		for _, sp := range spans {
			if sp.start <= match[0] && match[0] < sp.end {
				inside = true
				break
			}
		}
		if inside {
			continue
		}
		consider(content[match[0]:match[1]], "")
	}
	return sources
}

// CleanSynthesisAny mirrors legacy clean_synthesis(content Any) returning ""
// when content is not a string (or whitespace-only check before early return).
func CleanSynthesisAny(content any) string {
	text, ok := content.(string)
	if !ok || strings.TrimSpace(text) == "" {
		if !ok {
			return ""
		}
		return text
	}
	return CleanSynthesis(text)
}
