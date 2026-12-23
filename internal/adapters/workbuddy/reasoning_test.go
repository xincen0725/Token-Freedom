// Package workbuddy — P8 reasoning tests. The seven cases are the
// test_workbuddy_reasoning.py cases (lines 14-58) ported verbatim; the
// family fallback and fixed-effort cases cover the rest of
// workbuddy_reasoning.py.
package workbuddy_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

// An omitted level leaves the upstream default alone.
func TestAnOmittedLevelLeavesTheUpstreamDefaultAlone(t *testing.T) {
	got := workbuddy.ThinkingFields("deepseek-v4.1-flash", contracts.ThinkingOff, false)
	if len(got) != 0 {
		t.Fatalf("fields = %v, want empty", got)
	}
}

// deepseek high enables thinking with the level.
func TestDeepseekHighEnablesThinkingWithTheLevel(t *testing.T) {
	got := workbuddy.ThinkingFields("deepseek-v4.1-flash", contracts.ThinkingHigh, true)
	thinking := got["thinking"].(map[string]any)
	if thinking["type"] != "enabled" || got["reasoning_effort"] != "high" {
		t.Fatalf("fields = %v", got)
	}
}

// An unsupported level falls back to the model default: xhigh is not in
// deepseek's declared set (low/high/max).
func TestAnUnsupportedLevelFallsBackToTheModelDefault(t *testing.T) {
	got := workbuddy.ThinkingFields("deepseek-v4.1-flash", contracts.ThinkingXHigh, true)
	if got["reasoning_effort"] != "high" {
		t.Fatalf("fields = %v, want reasoning_effort high", got)
	}
}

// A model that can stop thinking gets the opt-out.
func TestAModelThatCanStopThinkingGetsTheOptOut(t *testing.T) {
	got := workbuddy.ThinkingFields("deepseek-v4.1-flash", contracts.ThinkingOff, true)
	thinking := got["thinking"].(map[string]any)
	if thinking["type"] != "disabled" {
		t.Fatalf("fields = %v, want thinking disabled", got)
	}
}

// glm-5.3 declares canDisableThinking=false; the opt-out is a 400.
func TestAModelThatCannotStopThinkingGetsItsDefault(t *testing.T) {
	got := workbuddy.ThinkingFields("glm-5.3", contracts.ThinkingOff, true)
	if got["reasoning_effort"] != "high" {
		t.Fatalf("fields = %v, want reasoning_effort high", got)
	}
	if _, hasThinking := got["thinking"]; hasThinking {
		t.Fatalf("fields = %v, want no thinking key", got)
	}
}

// An unknown model gets no thinking fields.
func TestAnUnknownModelGetsNoThinkingFields(t *testing.T) {
	got := workbuddy.ThinkingFields("mystery-1", contracts.ThinkingHigh, true)
	if len(got) != 0 {
		t.Fatalf("fields = %v, want empty", got)
	}
}

// A platform-qualified id resolves like the bare one.
func TestAPlatformQualifiedIDResolvesLikeTheBareOne(t *testing.T) {
	efforts := workbuddy.EffortMap("workbuddy/deepseek-v4.1-flash")
	if len(efforts) != 3 || efforts["low"] != "low" || efforts["high"] != "high" || efforts["max"] != "max" {
		t.Fatalf("efforts = %v", efforts)
	}
	limits, ok := workbuddy.LimitsFor("workbuddy/deepseek-v4.1-flash")
	if !ok || limits.ContextWindow != 1_000_000 || limits.MaxTokens != 393_216 {
		t.Fatalf("limits = %+v ok=%v", limits, ok)
	}
	limits, ok = workbuddy.LimitsFor("workbuddy:intl:deepseek-v4.1-flash")
	if !ok || limits.ContextWindow != 1_000_000 || limits.MaxTokens != 393_216 {
		t.Fatalf("limits = %+v ok=%v", limits, ok)
	}
}

// The family fallback covers a model the table does not name.
func TestTheFamilyFallbackCoversUnnamedModels(t *testing.T) {
	// An unknown glm model resolves by the glm family (default high, cannot disable).
	got := workbuddy.ThinkingFields("glm-5.9", contracts.ThinkingLow, true)
	if got["reasoning_effort"] != "low" {
		t.Fatalf("fields = %v", got)
	}
	off := workbuddy.ThinkingFields("glm-5.9", contracts.ThinkingOff, true)
	if off["reasoning_effort"] != "high" {
		t.Fatalf("off fields = %v, want the family default high", off)
	}
	// A gpt-family unknown model can disable thinking.
	disabled := workbuddy.ThinkingFields("gpt-9-x", contracts.ThinkingOff, true)
	thinking := disabled["thinking"].(map[string]any)
	if thinking["type"] != "disabled" {
		t.Fatalf("gpt off fields = %v", disabled)
	}
	// An unknown model outside every family gets nothing.
	if fields := workbuddy.ThinkingFields("mystery-2", contracts.ThinkingHigh, true); len(fields) != 0 {
		t.Fatalf("mystery fields = %v", fields)
	}
}

// A fixed-effort model has no effort picker and keeps its declared default.
func TestAFixedEffortModelHasNoPicker(t *testing.T) {
	if efforts := workbuddy.EffortMap("kimi-k3"); len(efforts) != 0 {
		t.Fatalf("kimi-k3 efforts = %v, want empty", efforts)
	}
	got := workbuddy.ThinkingFields("kimi-k3", contracts.ThinkingMedium, true)
	// kimi-k3 declares no levels, default medium.
	if got["reasoning_effort"] != "medium" {
		t.Fatalf("fields = %v, want medium", got)
	}
	// A fixed-effort model with levels empty and an unsupported level falls to default.
	got = workbuddy.ThinkingFields("gpt-6.2-astra", contracts.ThinkingLow, true)
	if got["reasoning_effort"] != "high" {
		t.Fatalf("fields = %v, want high", got)
	}
}

// A plain string level works the same as the typed enum.
func TestAPlainStringLevelWorksTheSame(t *testing.T) {
	got := workbuddy.ThinkingFields("deepseek-v4.1-flash", "high", true)
	if got["reasoning_effort"] != "high" {
		t.Fatalf("fields = %v", got)
	}
}
