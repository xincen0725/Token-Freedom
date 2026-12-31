// Package agentrules renders the distilled, platform-neutral agent behaviour
// rules and injects them into a request's system prompt (legacy
// providers/prompt_rules.py + core/agent_rules.py).
//
// The rules come from Claude Code's system prompt with every platform-specific
// token removed, plus three gateway-measured context-hygiene rules. Injecting
// them is opt-in and scoped to the platforms the operator selected; an empty
// platform list means every platform, the same convention as allowed_ips.
//
// Rules are merged into the existing system text, never added as a second
// system message (measured upstreams reject an extra block). They lead the
// merged text, matching prompt append mode: the stable half belongs at the
// head where prefix caching can use it. Injection is idempotent: a second call
// on an already-injected request leaves it alone.
package agentrules

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

//go:embed agent_rules.json
var asset []byte

var (
	defaultOnce sync.Once
	defaultText string
)

// Rule is one atomic instruction plus the sentence it was distilled from.
type Rule struct {
	ID       string
	Category string
	Text     string
	Evidence string
}

// RuleCategory is a group of rules rendered under one heading.
type RuleCategory struct {
	ID     string
	Title  string
	Source string
}

// RuleSet is the validated asset.
type RuleSet struct {
	Version    string
	Source     string
	Categories []RuleCategory
	Rules      []Rule
}

// ByCategory returns every rule of one category, in asset order.
func (r RuleSet) ByCategory(categoryID string) []Rule {
	out := []Rule{}
	for _, rule := range r.Rules {
		if rule.Category == categoryID {
			out = append(out, rule)
		}
	}
	return out
}

func requireText(row map[string]any, key, where string) (string, error) {
	value, ok := row[key].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s: %s must be a non-empty string", where, key)
	}
	return value, nil
}

// Load validates the asset and builds a RuleSet. A rule pointing at an unknown
// category, a duplicate id, or a missing required field fails here so the asset
// stays honest at load time instead of at review time.
func Load(payload any) (RuleSet, error) {
	root, ok := payload.(map[string]any)
	if !ok {
		return RuleSet{}, fmt.Errorf("rules asset must be a mapping")
	}

	rawCategories, ok := root["categories"].([]any)
	if !ok || len(rawCategories) == 0 {
		return RuleSet{}, fmt.Errorf("rules asset must declare at least one category")
	}
	categories := make([]RuleCategory, 0, len(rawCategories))
	seenCategories := map[string]bool{}
	for index, raw := range rawCategories {
		row, ok := raw.(map[string]any)
		if !ok {
			return RuleSet{}, fmt.Errorf("categories[%d] must be a mapping", index)
		}
		id, err := requireText(row, "id", fmt.Sprintf("categories[%d]", index))
		if err != nil {
			return RuleSet{}, err
		}
		if seenCategories[id] {
			return RuleSet{}, fmt.Errorf("duplicate category id: %q", id)
		}
		seenCategories[id] = true
		title, err := requireText(row, "title", fmt.Sprintf("categories[%d]", index))
		if err != nil {
			return RuleSet{}, err
		}
		source, err := requireText(row, "source", fmt.Sprintf("categories[%d]", index))
		if err != nil {
			return RuleSet{}, err
		}
		categories = append(categories, RuleCategory{ID: id, Title: title, Source: source})
	}

	rawRules, ok := root["rules"].([]any)
	if !ok || len(rawRules) == 0 {
		return RuleSet{}, fmt.Errorf("rules asset must declare at least one rule")
	}
	rules := make([]Rule, 0, len(rawRules))
	seenRules := map[string]bool{}
	for index, raw := range rawRules {
		row, ok := raw.(map[string]any)
		if !ok {
			return RuleSet{}, fmt.Errorf("rules[%d] must be a mapping", index)
		}
		id, err := requireText(row, "id", fmt.Sprintf("rules[%d]", index))
		if err != nil {
			return RuleSet{}, err
		}
		if seenRules[id] {
			return RuleSet{}, fmt.Errorf("duplicate rule id: %q", id)
		}
		seenRules[id] = true
		category, err := requireText(row, "category", fmt.Sprintf("rules[%d]", index))
		if err != nil {
			return RuleSet{}, err
		}
		if !seenCategories[category] {
			return RuleSet{}, fmt.Errorf("rule %q points at unknown category %q", id, category)
		}
		text, err := requireText(row, "text", fmt.Sprintf("rules[%d]", index))
		if err != nil {
			return RuleSet{}, err
		}
		evidence, err := requireText(row, "evidence", fmt.Sprintf("rules[%d]", index))
		if err != nil {
			return RuleSet{}, err
		}
		rules = append(rules, Rule{ID: id, Category: category, Text: text, Evidence: evidence})
	}

	version := ""
	if value, present := root["version"]; present && value != nil {
		version = fmt.Sprint(value)
	}
	source := ""
	if value, present := root["source"]; present && value != nil {
		source = fmt.Sprint(value)
	}
	return RuleSet{Version: version, Source: source, Categories: categories, Rules: rules}, nil
}

// LoadFile loads and validates the rules asset at path.
func LoadFile(path string) (RuleSet, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return RuleSet{}, err
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return RuleSet{}, err
	}
	return Load(payload)
}

// Render returns one category (or every category when categoryID is empty) as
// a heading plus one indented bullet per rule. Categories without rules are
// skipped: an empty heading reads as guidance the model is missing.
func Render(ruleSet RuleSet, categoryID string) (string, error) {
	wanted := ruleSet.Categories
	if categoryID != "" {
		wanted = nil
		for _, category := range ruleSet.Categories {
			if category.ID == categoryID {
				wanted = []RuleCategory{category}
				break
			}
		}
		if len(wanted) == 0 {
			return "", fmt.Errorf("unknown category: %q", categoryID)
		}
	}
	blocks := []string{}
	for _, category := range wanted {
		rules := ruleSet.ByCategory(category.ID)
		if len(rules) == 0 {
			continue
		}
		lines := []string{"# " + category.Title}
		for _, rule := range rules {
			lines = append(lines, " - "+rule.Text)
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return strings.Join(blocks, "\n\n"), nil
}

// DefaultText returns every rule rendered as one string, cached for the life of
// the process. Returns "" when the embedded asset is absent or malformed:
// rules are an optional behaviour and a stripped deployment still starts.
func DefaultText() string {
	defaultOnce.Do(func() {
		var payload any
		if err := json.Unmarshal(asset, &payload); err != nil {
			defaultText = ""
			return
		}
		rules, err := Load(payload)
		if err != nil {
			defaultText = ""
			return
		}
		rendered, err := Render(rules, "")
		if err != nil {
			defaultText = ""
			return
		}
		defaultText = rendered
	})
	return defaultText
}

// Applies reports whether a request heading for platform gets the rules.
// An empty platforms list is "all", not "none"; blank entries are ignored and
// non-blank entries match the platform exactly.
func Applies(enabled bool, platforms []string, platform string) bool {
	if !enabled {
		return false
	}
	wanted := make([]string, 0, len(platforms))
	for _, item := range platforms {
		if item != "" {
			wanted = append(wanted, item)
		}
	}
	if len(wanted) == 0 {
		return true
	}
	for _, item := range wanted {
		if item == platform {
			return true
		}
	}
	return false
}

// Inject returns a copy of canonical whose system text leads with rulesText.
// Existing system rows collapse into one (prompt append mode); every other
// message keeps its order and fields. Empty rules text is a no-op. Idempotent:
// if any system row already contains the rendered text, the request is
// returned unchanged so a second pass cannot stack a duplicate block.
func Inject(canonical contracts.CanonicalRequest, rulesText string) contracts.CanonicalRequest {
	text := strings.TrimSpace(rulesText)
	if text == "" {
		return canonical
	}
	for _, message := range canonical.Messages {
		if message.Role == contracts.RoleSystem && strings.Contains(message.Text(), text) {
			return canonical
		}
	}

	clientParts := []string{}
	rest := make([]contracts.Message, 0, len(canonical.Messages))
	for _, message := range canonical.Messages {
		if message.Role == contracts.RoleSystem {
			if piece := strings.TrimSpace(message.Text()); piece != "" {
				clientParts = append(clientParts, piece)
			}
			continue
		}
		rest = append(rest, message)
	}
	merged := text
	if len(clientParts) > 0 {
		merged = text + "\n\n" + strings.Join(clientParts, "\n\n")
	}
	messages := make([]contracts.Message, 0, len(rest)+1)
	messages = append(messages, contracts.Message{Role: contracts.RoleSystem, Content: &merged})
	messages = append(messages, rest...)
	canonical.Messages = messages
	return canonical
}
