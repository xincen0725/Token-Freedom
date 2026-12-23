// Package workbuddy — P8 sanitize slice: neutralise third-party client
// fingerprints in a system prompt (legacy providers/workbuddy_sanitize.py
// lines 1-111).
//
// Why this exists: the upstream refuses requests whose system text carries
// the self-description of another vendor's CLI. Measured on the sidecar: a
// body whose first system message opened with "You are Claude Code,
// Anthropic's official CLI for Claude." came back 400 / 11-128, while the
// same body with a neutral opening went through.
//
// The check is a combination: an identity sentence plus a brand name. So
// rewriting only the brand leaves the sentence intact and still trips it,
// and deleting the whole paragraph would throw away the user's real
// instructions. The rule here replaces just the self-describing clause.
//
// Scope, deliberately narrow:
//
//   - only role == "system" messages are touched — user text and tool
//     results are never rewritten, because those are the payload the caller
//     cares about;
//   - only sentences that describe what the assistant is are rewritten,
//     anchored on the exact openings observed upstream;
//   - everything else is returned byte-for-byte.
package workbuddy

import (
	"regexp"
)

// SanitizeNeutralIntro is what a neutralised opening says instead.
const SanitizeNeutralIntro = "You are a helpful AI assistant."

// introPatterns are opening clauses that describe another vendor's CLI.
// Each pattern anchors on the full self-description, not just the brand,
// because the upstream matches the combination of "identity sentence +
// brand".
var introPatterns = []*regexp.Regexp{
	// "You are Claude Code, Anthropic's official CLI for Claude."
	regexp.MustCompile(`(?i)You\s+are\s+Claude\s+Code,?\s*Anthropic['\x{2019}]s\s+official\s+CLI(?:\s+tool)?\s+for\s+Claude(?:\s+Code)?\s*[.!]?`),
	// "You are a coding agent running in the Codex CLI tool."
	regexp.MustCompile(`(?i)You\s+are\s+a\s+coding\s+agent\s+running\s+in\s+the\s+Codex\s+CLI(?:\s+tool)?[^.\n]*[.]?`),
	// "You are Claude Code." on its own.
	regexp.MustCompile(`(?i)You\s+are\s+Claude\s+Code\s*[.!]`),
}

// ObservedMarkers are brand strings that only matter when they follow an
// identity sentence. On their own (a user pasting a GitHub URL, say) they
// are legitimate content, so they are not touched — this list documents
// what the upstream looks for.
var ObservedMarkers = []string{
	"You are Claude Code",
	"Main branch (",
	"github.com/anthropics/",
}

// SanitizeText rewrites self-describing intros; returns the text and the
// patterns that fired (let the caller log what was touched instead of
// silently mutating a prompt).
func SanitizeText(text any) (string, []string) {
	if text == nil {
		return "", nil
	}
	value, isString := text.(string)
	if !isString {
		return stringifyValue(text), nil
	}
	if value == "" {
		return value, nil
	}
	out := value
	touched := []string{}
	for _, pattern := range introPatterns {
		if pattern.MatchString(out) {
			location := pattern.FindStringIndex(out)
			if location != nil {
				out = out[:location[0]] + SanitizeNeutralIntro + out[location[1]:]
			}
			touched = append(touched, pattern.String())
		}
	}
	return out, touched
}

// SanitizeMessages neutralises every system message; returns the messages
// and the count of rows whose text was touched.
//
// Accepts the dict shape the upstream body uses ({"role": ..., "content":
// ...}). Non-system rows are passed through untouched.
func SanitizeMessages(messages []any) ([]any, int) {
	touched := 0
	out := make([]any, 0, len(messages))
	for _, row := range messages {
		object, isObject := row.(map[string]any)
		if !isObject || object["role"] != "system" {
			out = append(out, row)
			continue
		}
		content := object["content"]
		if text, isString := content.(string); isString {
			cleaned, hits := SanitizeText(text)
			if len(hits) > 0 {
				touched++
				copied := copyMapW(object)
				copied["content"] = cleaned
				object = copied
			}
		} else if blocks, isList := content.([]any); isList {
			// Anthropic-style content blocks: only the text blocks carry prose.
			cleanedBlocks := make([]any, 0, len(blocks))
			for _, rawBlock := range blocks {
				block, isBlock := rawBlock.(map[string]any)
				if isBlock && block["type"] == "text" {
					cleaned, hits := SanitizeText(block["text"])
					if len(hits) > 0 {
						touched++
						copied := copyMapW(block)
						copied["text"] = cleaned
						block = copied
					}
					cleanedBlocks = append(cleanedBlocks, block)
					continue
				}
				cleanedBlocks = append(cleanedBlocks, rawBlock)
			}
			copied := copyMapW(object)
			copied["content"] = cleanedBlocks
			object = copied
		}
		out = append(out, object)
	}
	return out, touched
}

func copyMapW(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
