// Package workbuddy — P8 reasoning slice: per-model thinking controls for
// the WorkBuddy chat edge (legacy providers/workbuddy_reasoning.py lines
// 1-190).
//
// Source: the vendor's own product config (catalog/product-config-intl.json,
// the file the desktop client downloads at start-up). Each model declares
// supportedEfforts, defaultEffort and, on some models, canDisableThinking.
// Sending a level the model does not declare is a 400 / 11150, and asking a
// model that cannot switch thinking off to do so is the same failure — so
// both are resolved here before the body leaves.
//
// A model absent from this table gets no thinking fields: leaving the
// upstream default alone is always safe, while guessing a level is not.
package workbuddy

import (
	"strings"

	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// thinkingCaps: model id -> supported efforts, default effort, can disable
// thinking. Only the models config.toml advertises are listed; the family
// fallback below covers the rest without pretending to know more than it
// does.
type thinkingCaps struct {
	levels     []string
	defaultEff string
	canDisable bool
}

var thinkingCapsByModel = map[string]thinkingCaps{
	"deepseek-v4.1-flash":     {[]string{"low", "high", "max"}, "high", true},
	"deepseek-v4.1-flash-sg":  {[]string{"low", "high", "max"}, "high", false},
	"hy4std":                  {[]string{"high"}, "high", false},
	"hy4flash":                {[]string{"high"}, "high", false},
	"hy4flash-free":           {[]string{"high"}, "high", false},
	"hy4-preview":             {[]string{"high"}, "high", false},
	"glm-5.3":                 {[]string{"low", "high", "max"}, "high", false},
	"glm-5.3-flash":           {[]string{"low", "high", "max"}, "high", false},
	"glm-5.4":                 {[]string{"low", "high", "max"}, "high", false},
	"kimi-k3.1-pro":           {[]string{"low", "high", "max"}, "high", false},
	"kimi-k3.1-pro-highspeed": {[]string{"low", "high", "max"}, "high", false},
	"kimi-k3":                 {[]string{}, "medium", false},
	"minimax-m3.1-flash":      {[]string{"low", "medium", "high", "xhigh", "max"}, "max", false},
	"gpt-6-astra":             {[]string{"low", "medium", "high", "xhigh", "max"}, "high", true},
	"gpt-6.1-sol":             {[]string{"low", "medium", "high", "xhigh", "max"}, "high", true},
	"gpt-6-sol":               {[]string{"low", "medium", "high", "xhigh", "max"}, "high", true},
	"gpt-6-luna":              {[]string{"low", "medium", "high", "xhigh", "max"}, "high", true},
	"gpt-6.2-astra":           {[]string{}, "high", false},
	"gpt-6.2-sol":             {[]string{}, "high", false},
	"gpt-6.1-terra":           {[]string{}, "high", false},
	"gpt-5.6-sol":             {[]string{"low", "medium", "high", "xhigh", "max"}, "high", true},
	"gpt-5.6-terra":           {[]string{"low", "medium", "high", "xhigh", "max"}, "high", true},
	"gpt-5.6-luna":            {[]string{"low", "medium", "high", "xhigh", "max"}, "high", true},
	"grok-4.7":                {[]string{"low", "medium", "high", "xhigh"}, "high", false},
	"gemini-3.8-flash":        {[]string{"low", "medium", "high"}, "medium", false},
	"gemini-4-hydrogen":       {[]string{}, "high", false},
}

type thinkingFamily struct {
	prefix string
	caps   thinkingCaps
}

// thinkingFamilies is the family fallback, checked in order. It is
// deliberately conservative: a family whose exact levels were not read out
// of the product config only advertises the level every reasoning model in
// this catalogue accepts.
var thinkingFamilies = []thinkingFamily{
	{"deepseek", thinkingCaps{[]string{"low", "high", "max"}, "high", false}},
	{"hy", thinkingCaps{[]string{"high"}, "high", false}},
	{"glm", thinkingCaps{[]string{"low", "high", "max"}, "high", false}},
	{"kimi", thinkingCaps{[]string{"low", "high", "max"}, "high", false}},
	{"minimax", thinkingCaps{[]string{"low", "medium", "high", "xhigh", "max"}, "max", false}},
	{"gpt", thinkingCaps{[]string{"low", "medium", "high", "xhigh", "max"}, "high", true}},
	{"grok", thinkingCaps{[]string{"low", "medium", "high", "xhigh"}, "high", false}},
	{"gemini", thinkingCaps{[]string{"low", "medium", "high"}, "medium", false}},
}

var thinkingOffWords = map[string]bool{
	"": true, "off": true, "none": true, "disabled": true, "disable": true,
}

// bareReasoningID strips a platform-qualified prefix from a model id.
//
// /v1/models lists workbuddy/deepseek-v4.1-flash (the only unambiguous form
// when several platforms serve the same name), while the tables here are
// keyed by the bare id. Both spellings must resolve to the same entry, or a
// client configured from the model list loses its context window and effort
// picker.
func bareReasoningID(model string) string {
	name := strings.ToLower(strings.TrimSpace(model))
	if index := strings.Index(name, "/"); index >= 0 {
		rest := name[index+1:]
		if rest != "" {
			name = rest
		}
	}
	if index := strings.LastIndex(name, ":"); index >= 0 {
		name = name[index+1:]
	}
	return name
}

func capsFor(model string) (thinkingCaps, bool) {
	name := bareReasoningID(model)
	if name == "" {
		return thinkingCaps{}, false
	}
	if caps, ok := thinkingCapsByModel[name]; ok {
		return caps, true
	}
	for _, family := range thinkingFamilies {
		if strings.HasPrefix(name, family.prefix) {
			return family.caps, true
		}
	}
	return thinkingCaps{}, false
}

// ThinkingFields ports thinking_fields: the thinking fields to add to the
// upstream body.
//
// requested says whether the client actually sent a level. When it did not,
// the upstream's own default is the right answer and nothing is added: the
// gateway must not silently turn thinking off just because the canonical
// enum defaults to off.
//
// level may be a contracts.ThinkingLevel, a plain string, or empty.
func ThinkingFields(model string, level any, requested bool) map[string]any {
	if !requested {
		return map[string]any{}
	}
	caps, ok := capsFor(model)
	if !ok {
		return map[string]any{}
	}
	value := thinkingLevelText(level)
	if thinkingOffWords[value] {
		if caps.canDisable {
			return map[string]any{"thinking": map[string]any{"type": "disabled"}}
		}
		// The model only runs with reasoning; asking it to stop is a 400, so
		// fall back to its default level instead.
		if caps.defaultEff != "" {
			return map[string]any{"reasoning_effort": caps.defaultEff}
		}
		return map[string]any{}
	}
	chosen := ""
	if len(caps.levels) > 0 {
		for _, candidate := range caps.levels {
			if candidate == value {
				chosen = value
				break
			}
		}
		if chosen == "" {
			if caps.defaultEff != "" {
				chosen = caps.defaultEff
			} else {
				chosen = caps.levels[0]
			}
		}
	} else {
		chosen = caps.defaultEff
	}
	if chosen == "" {
		return map[string]any{}
	}
	return map[string]any{
		"thinking":         map[string]any{"type": "enabled"},
		"reasoning_effort": chosen,
	}
}

func thinkingLevelText(level any) string {
	switch typed := level.(type) {
	case contracts.ThinkingLevel:
		return strings.ToLower(strings.TrimSpace(string(typed)))
	case string:
		return strings.ToLower(strings.TrimSpace(typed))
	case nil:
		return ""
	default:
		return strings.ToLower(strings.TrimSpace(stringifyValue(typed)))
	}
}

// EffortMap ports effort_map: the reasoningEfforts map a client config
// should declare.
//
// DSH does not read the gateway's model list for effort levels: it only
// offers what the provider entry declares. Keys and wire spellings are the
// same here because the upstream accepts the level names verbatim. A model
// with no declared levels (fixed effort) returns empty — a picker that
// cannot change anything is worse than no picker.
func EffortMap(model string) map[string]string {
	caps, ok := capsFor(model)
	if !ok || len(caps.levels) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(caps.levels))
	for _, level := range caps.levels {
		out[level] = level
	}
	return out
}

// LimitsFor ports limits: (contextWindow, maxTokens) for a known model.
type ReasoningLimits struct {
	ContextWindow int
	MaxTokens     int
}

var reasoningLimitTable = map[string]ReasoningLimits{
	"deepseek-v4.1-flash":     {1_000_000, 393_216},
	"deepseek-v4.1-flash-sg":  {1_000_000, 128_000},
	"hy4std":                  {1_000_000, 64_000},
	"hy4flash":                {1_000_000, 64_000},
	"hy4flash-free":           {1_000_000, 64_000},
	"glm-5.3":                 {1_000_000, 64_000},
	"glm-5.3-flash":           {1_000_000, 131_072},
	"glm-5.4":                 {1_000_000, 32_768},
	"kimi-k3.1-pro":           {1_000_000, 32_000},
	"kimi-k3.1-pro-highspeed": {1_000_000, 32_000},
	"kimi-k3":                 {1_000_000, 32_000},
	"minimax-m3.1-flash":      {1_000_000, 128_000},
	"gpt-6.2-astra":           {1_000_000, 128_000},
	"gpt-6-astra":             {1_000_000, 128_000},
	"gpt-6.2-sol":             {1_000_000, 128_000},
	"gpt-6.1-sol":             {1_000_000, 128_000},
	"gpt-6-sol":               {1_000_000, 128_000},
	"gpt-6.1-terra":           {1_000_000, 128_000},
	"gpt-6-luna":              {1_000_000, 128_000},
	"gpt-5.6-sol":             {1_000_000, 128_000},
	"gpt-5.6-terra":           {1_000_000, 128_000},
	"gpt-5.6-luna":            {1_000_000, 128_000},
	"grok-4.7":                {500_000, 128_000},
	"gemini-3.8-flash":        {1_000_000, 65_536},
	"gemini-4-hydrogen":       {1_000_000, 65_536},
}

// LimitsFor returns (contextWindow, maxTokens) for a known model.
func LimitsFor(model string) (ReasoningLimits, bool) {
	limits, ok := reasoningLimitTable[bareReasoningID(model)]
	return limits, ok
}
