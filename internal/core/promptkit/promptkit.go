// Package promptkit ports providers/prompt_kit.py: the shared system-
// prompt assembly rules every native adapter uses to rebuild a client's
// own system prefix. A platform that requires its client's prompt passes
// its sections and source names in; nothing here knows any platform.
package promptkit

// Target is where a section ends up: the system prompt or the user turn.
type Target = string

const (
	TargetSystem   = "system"
	TargetMetaUser = "meta_user"
)

// CacheHint marks a section stable (cacheable) or dynamic (re-sent).
type CacheHint = string

const (
	HintStable  = "stable"
	HintDynamic = "dynamic"
)

// PromptSection is one named piece of a client's system prompt.
type PromptSection struct {
	Name      string
	Source    string
	Content   string
	Target    Target
	CacheHint CacheHint
}

// LoadSections builds sections from a platform's JSON: accepts
// {"sections":[...]}, a bare list, or a mapping {source: text}.
func LoadSections(payload any) []PromptSection {
	sections := []PromptSection{}
	dict, isDict := payload.(map[string]any)
	var rows any
	if isDict {
		rows = dict["sections"]
	} else {
		rows = payload
	}
	switch typed := rows.(type) {
	case map[string]any:
		for key, value := range typed {
			text, ok := value.(string)
			if !ok || text == "" {
				continue
			}
			sections = append(sections, PromptSection{
				Name: key, Source: key, Content: text,
				Target: TargetSystem, CacheHint: HintStable,
			})
		}
	case []any:
		for _, row := range typed {
			item, ok := row.(map[string]any)
			if !ok {
				continue
			}
			content, ok := item["content"].(string)
			if !ok || content == "" {
				continue
			}
			sections = append(sections, PromptSection{
				Name:      stringOr(item["name"], stringOr(item["source"], "section")),
				Source:    stringOr(item["source"], stringOr(item["name"], "section")),
				Content:   content,
				Target:    stringOr(item["target"], TargetSystem),
				CacheHint: stringOr(item["cache_hint"], HintStable),
			})
		}
	}
	return sections
}

// orderSections orders by the four buckets: system+stable first,
// system+dynamic, meta_user+stable, meta_user+dynamic, declared order
// preserved inside each bucket; unknown combinations appended.
func orderSections(sections []PromptSection) []PromptSection {
	ordered := []PromptSection{}
	for _, bucket := range [][2]string{
		{TargetSystem, HintStable}, {TargetSystem, HintDynamic},
		{TargetMetaUser, HintStable}, {TargetMetaUser, HintDynamic},
	} {
		for _, section := range sections {
			if section.Target == bucket[0] && section.CacheHint == bucket[1] {
				ordered = append(ordered, section)
			}
		}
	}
	seen := map[int]bool{}
	for _, section := range ordered {
		seen[int(hash(section))] = true
	}
	for _, section := range sections {
		if !seen[int(hash(section))] {
			ordered = append(ordered, section)
		}
	}
	return ordered
}

func hash(section PromptSection) uintptr {
	h := uintptr(2166136261)
	for _, r := range section.Name + "\x00" + section.Source + "\x00" + section.Content {
		h = (h ^ uintptr(r)) * 16777619
	}
	return h
}

// AssembleSystemMessages packs ordered sections into the system blocks the
// client sends: an optional standalone prefix block, a stable block, a
// dynamic block. cache_control attaches to every block except the prefix.
func AssembleSystemMessages(
	sections []PromptSection,
	prefixSource string,
	cacheControl map[string]any,
	joiner string,
	dynamicLead string,
) []map[string]any {
	ordered := orderSections(sections)
	system := []PromptSection{}
	for _, section := range ordered {
		if section.Target == TargetSystem {
			system = append(system, section)
		}
	}
	prefix := []PromptSection{}
	stable := []PromptSection{}
	dynamic := []PromptSection{}
	for _, section := range system {
		switch {
		case prefixSource != "" && section.Source == prefixSource:
			prefix = append(prefix, section)
		case section.CacheHint == HintStable:
			stable = append(stable, section)
		default:
			dynamic = append(dynamic, section)
		}
	}
	block := func(text string, cacheable bool) map[string]any {
		payload := map[string]any{"type": "text", "text": text}
		if cacheable && len(cacheControl) > 0 {
			payload["cache_control"] = copyMap(cacheControl)
		}
		return payload
	}
	blocks := []map[string]any{}
	prefixText := joinSections(prefix, joiner)
	if prefixText != "" {
		blocks = append(blocks, block(prefixText, false))
	}
	stableText := joinSections(stable, joiner)
	if stableText != "" {
		blocks = append(blocks, block(stableText, true))
	}
	dynamicText := joinSections(dynamic, "\n\n")
	if dynamicText != "" {
		blocks = append(blocks, block(dynamicLead+dynamicText, true))
	}
	return blocks
}

func joinSections(sections []PromptSection, joiner string) string {
	out := ""
	for index, section := range sections {
		if index > 0 {
			out += joiner
		}
		out += section.Content
	}
	return out
}

// MergeClientText appends the caller's system text to the last block.
// The upstreams measured so far reject an extra system block.
func MergeClientText(blocks []map[string]any, clientText string) []map[string]any {
	text := trimSpace(clientText)
	if text == "" || len(blocks) == 0 {
		return blocks
	}
	merged := make([]map[string]any, len(blocks))
	copy(merged, blocks)
	tail := copyMap(merged[len(merged)-1])
	existing := stringOr(tail["text"], "")
	tail["text"] = trimRight(existing) + "\n\n" + text
	merged[len(merged)-1] = tail
	return merged
}

// BuildSystemBlocks orders, packs and merges in one call.
func BuildSystemBlocks(
	sections []PromptSection,
	clientText, prefixSource string,
	cacheControl map[string]any,
	joiner, dynamicLead string,
) []map[string]any {
	return MergeClientText(
		AssembleSystemMessages(sections, prefixSource, cacheControl, joiner, dynamicLead),
		clientText,
	)
}

func stringOr(value any, fallback string) string {
	if text, ok := value.(string); ok && text != "" {
		return text
	}
	return fallback
}

func trimSpace(text string) string {
	out := []rune(text)
	for len(out) > 0 && isSpace(out[0]) {
		out = out[1:]
	}
	for len(out) > 0 && isSpace(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	return string(out)
}

func trimRight(text string) string {
	out := []rune(text)
	for len(out) > 0 && isSpace(out[len(out)-1]) {
		out = out[:len(out)-1]
	}
	return string(out)
}

func isSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r'
}

func copyMap(source map[string]any) map[string]any {
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
