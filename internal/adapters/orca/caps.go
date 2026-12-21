// Package orca — P7 model-map slice: the shipped capability table, the
// tier vocabularies, the unlisted legacy ids, and the bidirectional
// public<->upstream name resolution (legacy
// vendor/orca2api/caps.py, providers/model_map.py).
package orca

import (
	"fmt"
	"sort"
	"strings"
)

// CTX1M is the 1M context cap.
const CTX1M = 1_000_000

// ModelCaps is the capability record of one model. Unknown is
// absent, never 0 or "" — a filled-in guess elsewhere re-created a
// false rejection (context_output deliberately absent on every entry:
// upstream ignores max_tokens outright, measured 2026-12-05).
type ModelCaps struct {
	ModelID          string
	DisplayName      string
	ContextInput     int
	ContextOutput    int
	HasContextOutput bool
	SupportsImage    bool
	ThinkingLevels   map[string]map[string]any
}

// Levels returns tier names including off, in a stable order.
func (m ModelCaps) Levels() []string {
	order := []string{"low", "medium", "high", "xhigh", "max", "off", "none"}
	got := []string{}
	for _, tier := range order {
		if _, ok := m.ThinkingLevels[tier]; ok {
			got = append(got, tier)
		}
	}
	var extra []string
	for tier := range m.ThinkingLevels {
		if !containsS(tier, order) {
			extra = append(extra, tier)
		}
	}
	sort.Strings(extra)
	return append(got, extra...)
}

// CanToggleThinking: whether 'off' is a tier. Tiering and switching are
// two different things — kimi-k3/glm-5.3* can be dialled but not turned
// off; conflating the two turns a valid request into a rejected one.
func (m ModelCaps) CanToggleThinking() bool {
	_, ok := m.ThinkingLevels["off"]
	return ok
}

// ReasoningLevels is the dialable tiers excluding off — the allow-list
// for normalisation.
func (m ModelCaps) ReasoningLevels() []string {
	out := []string{}
	for _, tier := range m.Levels() {
		if tier != "off" {
			out = append(out, tier)
		}
	}
	return out
}

// DefaultLevel is the tier the catalog marks default, if any: the
// default flag rides on the tier entry itself, not the params.
func (m ModelCaps) DefaultLevel() string {
	for tier, params := range m.ThinkingLevels {
		if params["default"] == true {
			return tier
		}
	}
	return ""
}

// UpstreamParams maps a tier name to the params this model actually
// accepts. Unknown tier -> {} (send nothing). Spelling is normalised
// first, and the default flag is popped before anything is sent.
func (m ModelCaps) UpstreamParams(tier string) map[string]any {
	if tier == "" {
		return map[string]any{}
	}
	name, ok := normalizeTier(tier, m.ThinkingLevels)
	if !ok {
		return map[string]any{}
	}
	params := m.ThinkingLevels[name]
	out := map[string]any{}
	for key, value := range params {
		if key != "default" {
			out[key] = value
		}
	}
	return out
}

// TierAliases: spellings a client may send for a tier. A rename only —
// the target must also be a real tier of the model, or normalisation
// would invent one.
var TierAliases = map[string]string{
	"maximum": "max", "ultra": "max", "extreme": "max", "highest": "max",
	"min": "minimal", "minimum": "minimal", "lowest": "minimal",
	"none": "off", "disabled": "off", "false": "off", "no_think": "off",
	"medium": "high", "med": "high", "mid": "high",
	"default": "high", "true": "high",
}

// normalizeTier picks the real tier name a spelling means, or false.
// A spelling that maps onto a tier this model does not offer is dropped,
// not clamped: silence is better than a wrong effort level.
func normalizeTier(tier string, levels map[string]map[string]any) (string, bool) {
	if tier == "" || len(levels) == 0 {
		return "", false
	}
	name := strings.ToLower(strings.TrimSpace(tier))
	if name == "" {
		return "", false
	}
	if _, ok := levels[name]; ok {
		return name, true
	}
	if mapped, ok := TierAliases[name]; ok {
		if _, exists := levels[mapped]; exists {
			return mapped, true
		}
	}
	return "", false
}

// NormalizeTier is the exported spelling check.
func NormalizeTier(tier string, levels map[string]map[string]any) (string, bool) {
	return normalizeTier(tier, levels)
}

// tiersA is the Family A tier table: thinking switch +
// reasoning_effort per tier; off disables thinking.
func tiersA(names []string, defaultTier string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, name := range names {
		if name == "off" {
			out["off"] = map[string]any{"thinking": map[string]any{"type": "disabled"}}
		} else {
			out[name] = map[string]any{
				"thinking":         map[string]any{"type": "enabled"},
				"reasoning_effort": name,
			}
		}
	}
	if defaultTier != "" {
		out[defaultTier]["default"] = true
	}
	return out
}

// tiersB is the Family B tier table: reasoning_effort only; off is the
// string no_think. The Hunyuan family uses this (picker shows only
// high/low, measured 2026-12-13).
func tiersB(names []string, defaultTier string) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, name := range names {
		out[name] = map[string]any{"reasoning_effort": mapValue(name)}
	}
	if defaultTier != "" {
		out[defaultTier]["default"] = true
	}
	return out
}

func mapValue(name string) any {
	if name == "off" {
		return "no_think"
	}
	return name
}

// The shipped capability catalogue. 2026-12-14 the official picker
// measures 8 entries; two ids were renamed on 12-13/14
// (deepseek-v4.1-flash -> deepseek-v4-flash, hy4 -> hy4-preview) and
// hy4-flash no longer exists in the directory. The old spellings live in
// UNLISTED so an old config still resolves.
var Catalog = map[string]ModelCaps{
	"TokenHub/deepseek-v4-pro": {
		ModelID: "TokenHub/deepseek-v4-pro", DisplayName: "Deepseek-V4-Pro",
		ContextInput: CTX1M, SupportsImage: false,
		ThinkingLevels: tiersA([]string{"low", "high", "max", "off"}, "high"),
	},
	"TokenHub/deepseek-v4-flash": {
		ModelID: "TokenHub/deepseek-v4-flash", DisplayName: "DeepSeek-V4-Flash",
		ContextInput: CTX1M, SupportsImage: true,
		ThinkingLevels: tiersA([]string{"low", "high", "max", "off"}, "high"),
	},
	"TokenHub/glm-5.2": {
		ModelID: "TokenHub/glm-5.2", DisplayName: "GLM-5.2",
		ContextInput: 200000, SupportsImage: false,
		ThinkingLevels: tiersA([]string{"low", "high", "max"}, "high"),
	},
	"TokenHub/glm-5.3": {
		ModelID: "TokenHub/glm-5.3", DisplayName: "GLM-5.3",
		ContextInput: 200000, SupportsImage: false,
		ThinkingLevels: tiersA([]string{"low", "high", "max"}, "high"),
	},
	"TokenHub/glm-5.3-flash": {
		ModelID: "TokenHub/glm-5.3-flash", DisplayName: "GLM-5.3-Flash",
		ContextInput: 200000, SupportsImage: true,
		ThinkingLevels: tiersA([]string{"low", "high", "max"}, "high"),
	},
	"TokenHub/kimi-k3": {
		ModelID: "TokenHub/kimi-k3", DisplayName: "Kimi-K3",
		ContextInput: 256000, SupportsImage: true,
		ThinkingLevels: tiersA([]string{"low", "high", "max"}, "high"),
	},
	"Hunyuan3/hy4-preview": {
		ModelID: "Hunyuan3/hy4-preview", DisplayName: "Hy4-preview",
		ContextInput: 256000, SupportsImage: false,
		ThinkingLevels: tiersB([]string{"low", "high", "off"}, "high"),
	},
	"Hunyuan3/hy3": {
		ModelID: "Hunyuan3/hy3", DisplayName: "Hy3",
		ContextInput: 256000, SupportsImage: false,
		ThinkingLevels: tiersB([]string{"low", "high", "off"}, "high"),
	},
}

// Unlisted keeps old ids resolving to a listed model but never
// advertised by /v1/models. It is NOT a list of what is available.
var Unlisted = map[string]string{
	"deepseek-v4.1-flash":          "TokenHub/deepseek-v4-flash",
	"TokenHub/deepseek-v4.1-flash": "TokenHub/deepseek-v4-flash",
	"hy4":                          "Hunyuan3/hy4-preview",
	"Hunyuan3/hy4":                 "Hunyuan3/hy4-preview",
	// Mapping kept so an old config does not hard-fail; the request
	// lands on hy4-preview.
	"hy4-flash":          "Hunyuan3/hy4-preview",
	"Hunyuan3/hy4-flash": "Hunyuan3/hy4-preview",
	"glm-4.7-thinking":   "TokenHub/glm-5.2",
	"kimi-k2-thinking":   "TokenHub/kimi-k3",
	"kimi-k2.5":          "TokenHub/kimi-k3",
	"kimi-k2.5-thinking": "TokenHub/kimi-k3",
	"kimi-latest":        "TokenHub/kimi-k3",
	"hunyuan-turbos":     "Hunyuan3/hy3",
	"qwen3":              "",
	"deepseek-reasoner":  "TokenHub/deepseek-v4-pro",
}

// CapsOf looks up a model; absent means "nothing declared".
func CapsOf(model string) (ModelCaps, bool) {
	caps, ok := Catalog[model]
	return caps, ok
}

// ModelIDs lists the ids in picker order; includeUnlisted also returns
// ids that merely answer.
func ModelIDs(includeUnlisted bool) []string {
	out := []string{}
	for id := range Catalog {
		out = append(out, id)
	}
	if includeUnlisted {
		for id := range Unlisted {
			out = append(out, id)
		}
	}
	return out
}

// ResolveAlias maps an old/off-picker id to the listed id that serves
// it; empty string means "known dead alias, resolve to nothing".
func ResolveAlias(model string) (string, bool) {
	target, ok := Unlisted[strings.TrimSpace(model)]
	return target, ok
}

// PriceRate is the credit multiplier per public id, from the shipped
// entitlement table. A nil dereference is "no measured multiplier" —
// glm-5.2 and hy3 had none on the 12-13 read and that is recorded, not
// invented.
var PriceRate = map[string]*float64{}

func init() {
	rates := map[string]float64{
		"deepseek-v4-pro":   0.31,
		"deepseek-v4-flash": 0.06,
		"hy4-preview":       0.32,
		"kimi-k3":           1.61,
		"glm-5.3":           0.77,
		"glm-5.3-flash":     0.08,
	}
	for _, id := range []string{
		"deepseek-v4-pro", "deepseek-v4-flash", "hy3", "hy4-preview",
		"kimi-k3", "glm-5.2", "glm-5.3", "glm-5.3-flash",
	} {
		if rate, ok := rates[id]; ok {
			value := rate
			PriceRate[id] = &value
		} else {
			PriceRate[id] = nil
		}
	}
}

// ModelRoute is one model as the gateway sees it.
type ModelRoute struct {
	PublicID    string
	UpstreamID  string
	DisplayName string
	Aliases     []string
	Listed      bool
	Context     int
	HaveContext bool
}

// ModelMap is bidirectional name resolution for one platform.
type ModelMap struct {
	platform string
	routes   []ModelRoute
	index    map[string]ModelRoute
}

// OrcaMap builds the orca map: the upstream id carries a provider
// prefix, callers do not — the bare name fails upstream (measured
// "LLM(glm-5.3) is not loaded") while "TokenHub/glm-5.3" streams.
func OrcaMap() ModelMap {
	m := ModelMap{platform: "orca", index: map[string]ModelRoute{}}
	for _, upstreamID := range ModelIDs(false) {
		entry := Catalog[upstreamID]
		publicID := upstreamID
		if slash := strings.LastIndex(upstreamID, "/"); slash >= 0 {
			publicID = upstreamID[slash+1:]
		}
		route := ModelRoute{
			PublicID: publicID, UpstreamID: upstreamID,
			DisplayName: entry.DisplayName, Listed: true,
		}
		if entry.DisplayName != "" {
			route.Aliases = []string{entry.DisplayName}
		}
		if entry.ContextInput != 0 {
			route.Context = entry.ContextInput
			route.HaveContext = true
		}
		m.add(route)
	}
	// Old/off-picker ids resolve to a listed model but are never
	// advertised.
	aliasKeys := make([]string, 0, len(Unlisted))
	for alias := range Unlisted {
		aliasKeys = append(aliasKeys, alias)
	}
	sort.Strings(aliasKeys)
	for _, alias := range aliasKeys {
		if Unlisted[alias] == "" {
			continue
		}
		m.add(ModelRoute{
			PublicID: alias, UpstreamID: Unlisted[alias],
			Aliases: []string{alias}, Listed: false,
		})
	}
	return m
}

func (m *ModelMap) add(route ModelRoute) {
	m.routes = append(m.routes, route)
	names := []string{route.PublicID, route.UpstreamID, route.DisplayName}
	names = append(names, route.Aliases...)
	for _, name := range names {
		if name == "" {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(name))
		// First writer wins: the public id registers before aliases, so
		// a collision cannot redirect a real model id.
		if _, exists := m.index[key]; !exists {
			m.index[key] = route
		}
	}
}

// Route resolves one name.
func (m ModelMap) Route(name string) (ModelRoute, bool) {
	route, ok := m.index[strings.ToLower(strings.TrimSpace(name))]
	return route, ok
}

// Upstream maps a caller's name to the id this platform's protocol
// expects; unknown names pass through.
func (m ModelMap) Upstream(name string) string {
	if route, ok := m.Route(name); ok {
		return route.UpstreamID
	}
	return name
}

// Public maps any known name to the id advertised to callers.
func (m ModelMap) Public(name string) string {
	if route, ok := m.Route(name); ok {
		return route.PublicID
	}
	return name
}

// Listed returns only the routes /v1/models may advertise.
func (m ModelMap) Listed() []ModelRoute {
	out := []ModelRoute{}
	for _, route := range m.routes {
		if route.Listed {
			out = append(out, route)
		}
	}
	return out
}

// Qualified is the id /v1/models lists: platform/model, because a bare
// id is ambiguous as soon as two platforms serve the same name.
func Qualified(platform, modelID string) string {
	return fmt.Sprintf("%s/%s", platform, modelID)
}

func containsS(target string, items []string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}
