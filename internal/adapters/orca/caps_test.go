package orca_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
)

// The official picker now ships exactly 8 ids (measured 2026-12-14 from
// the ot_ai_packages chunk); the two renames landed (v4.1->v4-flash,
// hy4->hy4-preview) and hy4-flash does not exist upstream anymore.
func TestTheEightShippedIDsAreExactlyWhatTheWebBuildLists(t *testing.T) {
	expected := map[string]bool{
		"TokenHub/deepseek-v4-pro":   true,
		"TokenHub/deepseek-v4-flash": true,
		"Hunyuan3/hy3":               true,
		"Hunyuan3/hy4-preview":       true,
		"TokenHub/kimi-k3":           true,
		"TokenHub/glm-5.2":           true,
		"TokenHub/glm-5.3":           true,
		"TokenHub/glm-5.3-flash":     true,
	}
	if len(orca.Catalog) != len(expected) {
		t.Errorf("catalog size: %d vs %d", len(orca.Catalog), len(expected))
	}
	for id := range orca.Catalog {
		if !expected[id] {
			t.Errorf("extra id: %s", id)
		}
	}
}

// Legacy test_every_ship_table_column_is_pinned: every column the
// console shows and an operator acts on is asserted — multiplier,
// context, vision, tiers, toggle.
func TestTheShippedColumnsArePinned(t *testing.T) {
	type row struct {
		display string
		rate    *float64
		ctx     int
		vision  bool
		tiers   []string
		canOff  bool
	}
	pin := func(value float64) *float64 { return &value }
	table := map[string]row{
		"deepseek-v4-pro":   {"Deepseek-V4-Pro", pin(0.31), 1_000_000, false, []string{"low", "high", "max"}, true},
		"deepseek-v4-flash": {"DeepSeek-V4-Flash", pin(0.06), 1_000_000, true, []string{"low", "high", "max"}, true},
		"glm-5.2":           {"GLM-5.2", nil, 200_000, false, []string{"low", "high", "max"}, false},
		"glm-5.3":           {"GLM-5.3", pin(0.77), 200_000, false, []string{"low", "high", "max"}, false},
		"glm-5.3-flash":     {"GLM-5.3-Flash", pin(0.08), 200_000, true, []string{"low", "high", "max"}, false},
		"hy4-preview":       {"Hy4-preview", pin(0.32), 256_000, false, []string{"low", "high"}, true},
		"hy3":               {"Hy3", nil, 256_000, false, []string{"low", "high"}, true},
		"kimi-k3":           {"Kimi-K3", pin(1.61), 256_000, true, []string{"low", "high", "max"}, false},
	}
	for publicID, want := range table {
		upstream := ""
		for id := range orca.Catalog {
			public := id
			if slash := len(id); slash > 0 {
				for index := len(id) - 1; index >= 0; index-- {
					if id[index] == '/' {
						public = id[index+1:]
						break
					}
				}
			}
			if public == publicID {
				upstream = id
				break
			}
		}
		if upstream == "" {
			t.Fatalf("%s missing from caps", publicID)
		}
		entry, ok := orca.CapsOf(upstream)
		if !ok {
			t.Fatalf("%s missing from caps", upstream)
		}
		if entry.DisplayName != want.display {
			t.Errorf("%s display: %s", publicID, entry.DisplayName)
		}
		if entry.ContextInput != want.ctx {
			t.Errorf("%s context: %d", publicID, entry.ContextInput)
		}
		if entry.SupportsImage != want.vision {
			t.Errorf("%s vision: %v", publicID, entry.SupportsImage)
		}
		dialable := map[string]bool{}
		for _, tier := range entry.ReasoningLevels() {
			dialable[tier] = true
		}
		if len(dialable) != len(want.tiers) {
			t.Errorf("%s tiers: %v", publicID, dialable)
		}
		for _, tier := range want.tiers {
			if !dialable[tier] {
				t.Errorf("%s missing tier %s", publicID, tier)
			}
		}
		if entry.CanToggleThinking() != want.canOff {
			t.Errorf("%s canOff: %v", publicID, entry.CanToggleThinking())
		}
		if entry.HasContextOutput {
			t.Errorf("%s must publish no output cap", publicID)
		}
		rate := orca.PriceRate[publicID]
		if (rate == nil) != (want.rate == nil) {
			t.Errorf("%s rate nil mismatch: %v", publicID, rate)
		}
		if rate != nil && want.rate != nil && *rate != *want.rate {
			t.Errorf("%s rate: %v", publicID, *rate)
		}
	}
}

// Legacy UNLISTED keeps the old spellings resolving, never advertised.
func TestUnlistedOldSpellingsStillResolve(t *testing.T) {
	if target, ok := orca.ResolveAlias("hy4"); !ok || target != "Hunyuan3/hy4-preview" {
		t.Errorf("hy4: %v %v", target, ok)
	}
	if target, ok := orca.ResolveAlias("deepseek-v4.1-flash"); !ok || target != "TokenHub/deepseek-v4-flash" {
		t.Errorf("v4.1: %v %v", target, ok)
	}
	// qwen3 was mapped to nothing: knowing it is gone must not invent a
	// target.
	if _, ok := orca.ResolveAlias("qwen3"); !ok {
		t.Error("qwen3 must be a recorded dead alias")
	}
}

// Tier normalisation: only a name the model actually offers survives; a
// spelling mapped onto an unoffered tier is dropped, never clamped.
func TestNormalizeTierPicksRealNamesOnly(t *testing.T) {
	entry, _ := orca.CapsOf("TokenHub/glm-5.3")
	name, ok := orca.NormalizeTier("HIGH", entry.ThinkingLevels)
	if !ok || name != "high" {
		t.Errorf("HIGH: %q %v", name, ok)
	}
	// extreme -> max, and glm-5.3 offers max.
	name, ok = orca.NormalizeTier("extreme", entry.ThinkingLevels)
	if !ok || name != "max" {
		t.Errorf("extreme: %q %v", name, ok)
	}
	// no_think -> off, but glm-5.3 cannot be switched off: dropped.
	if _, ok := orca.NormalizeTier("no_think", entry.ThinkingLevels); ok {
		t.Error("an unoffered tier must be dropped, not clamped")
	}
	// hy family can toggle.
	hunyuan, _ := orca.CapsOf("Hunyuan3/hy3")
	if !hunyuan.CanToggleThinking() {
		t.Error("hy3 must be switchable off")
	}
	if got := hunyuan.UpstreamParams("off")["reasoning_effort"]; got != "no_think" {
		t.Errorf("hy3 off: %v", got)
	}
	// Family A off disables thinking object-wise.
	pro, _ := orca.CapsOf("TokenHub/deepseek-v4-pro")
	params := pro.UpstreamParams("off")
	if params["reasoning_effort"] != nil {
		t.Errorf("family A off must not name an effort: %v", params)
	}
}

// The default flag rides the tier entry and is popped from the wire
// params.
func TestDefaultFlagPopsBeforeTheWire(t *testing.T) {
	pro, _ := orca.CapsOf("TokenHub/deepseek-v4-pro")
	if pro.DefaultLevel() != "high" {
		t.Errorf("default: %s", pro.DefaultLevel())
	}
	if _, leaked := pro.UpstreamParams("high")["default"]; leaked {
		t.Error("the default flag must not reach the wire")
	}
}

// ModelMap: caller's bare name -> prefixed upstream; either direction
// resolves case-insensitively; unknown passes through.
func TestOrcaMapResolvesBothDirections(t *testing.T) {
	m := orca.OrcaMap()
	if got := m.Upstream("glm-5.3"); got != "TokenHub/glm-5.3" {
		t.Errorf("upstream: %s", got)
	}
	if got := m.Public("TokenHub/glm-5.3"); got != "glm-5.3" {
		t.Errorf("public: %s", got)
	}
	if got := m.Upstream("GLM-5.3"); got != "TokenHub/glm-5.3" {
		t.Errorf("case-insensitive: %s", got)
	}
	if got := m.Upstream("some-new-model"); got != "some-new-model" {
		t.Errorf("unknown passes through: %s", got)
	}
	// Legacy ids resolve but are not listed.
	if got := m.Upstream("hy4"); got != "Hunyuan3/hy4-preview" {
		t.Errorf("legacy: %s", got)
	}
	listed := m.Listed()
	if len(listed) != 8 {
		t.Errorf("listed: %d", len(listed))
	}
	for _, route := range listed {
		if route.PublicID == "hy4" {
			t.Error("a legacy id must never be advertised")
		}
	}
	if got := orca.Qualified("orca", "glm-5.3"); got != "orca/glm-5.3" {
		t.Errorf("qualified: %s", got)
	}
}
