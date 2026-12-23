// Package workbuddy — P8 channel-rescue tests. Every case is a legacy
// test_workbuddy_rescue.py case (lines 32-177) ported verbatim.
package workbuddy_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func rescueMessages() []any {
	return []any{
		map[string]any{"role": "system", "content": "第一段\n\n第二段\n\n第三段"},
		map[string]any{"role": "user", "content": "hi"},
	}
}

// A channel rejection needs both the status and the code.
func TestChannelBlockNeedsBothStatusAndCode(t *testing.T) {
	if !workbuddy.IsChannelBlock(400, 11128) {
		t.Fatal("400/11128 not a channel block")
	}
	if !workbuddy.IsChannelBlock(403, "11-128") {
		t.Fatal("403/11-128 not a channel block")
	}
	// A 400 that is not a channel rejection must not trigger the rescue.
	if workbuddy.IsChannelBlock(400, 10015) {
		t.Fatal("400/10015 treated as a channel block")
	}
	// A 500 is never a channel rejection.
	if workbuddy.IsChannelBlock(500, 11128) {
		t.Fatal("500/11128 treated as a channel block")
	}
}

// split_system breaks paragraphs into rows.
func TestSplitBreaksParagraphsIntoRows(t *testing.T) {
	out := workbuddy.BuildStage(rescueMessages(), "split_system")
	systemRows := []map[string]any{}
	for _, row := range out {
		object := row.(map[string]any)
		if object["role"] == "system" {
			systemRows = append(systemRows, object)
		}
	}
	if len(systemRows) != 3 {
		t.Fatalf("system rows = %d, want 3", len(systemRows))
	}
	if systemRows[0]["content"] != "第一段" {
		t.Fatalf("first = %v", systemRows[0]["content"])
	}
	if out[len(out)-1].(map[string]any)["content"] != "hi" {
		t.Fatalf("last row changed: %v", out[len(out)-1])
	}
}

// A single paragraph is left alone.
func TestSplitLeavesASingleParagraphAlone(t *testing.T) {
	messages := []any{
		map[string]any{"role": "system", "content": "只有一段"},
		map[string]any{"role": "user", "content": "x"},
	}
	out := workbuddy.BuildStage(messages, "split_system")
	system := []any{}
	for _, row := range out {
		object := row.(map[string]any)
		if object["role"] == "system" {
			system = append(system, object["content"])
		}
	}
	if len(system) != 1 || system[0] != "只有一段" {
		t.Fatalf("system = %v", system)
	}
}

// strip_system removes every system row.
func TestStripRemovesAllSystemRows(t *testing.T) {
	out := workbuddy.BuildStage(rescueMessages(), "strip_system")
	if len(out) != 1 || out[0].(map[string]any)["role"] != "user" {
		t.Fatalf("out = %v", out)
	}
}

// neutral_minimal replaces the system rows with one neutral line.
func TestNeutralMinimalReplacesWithOneLine(t *testing.T) {
	out := workbuddy.BuildStage(rescueMessages(), "neutral_minimal")
	systemRows := []map[string]any{}
	for _, row := range out {
		object := row.(map[string]any)
		if object["role"] == "system" {
			systemRows = append(systemRows, object)
		}
	}
	if len(systemRows) != 1 || systemRows[0]["content"] != workbuddy.RescueNeutralPrompt {
		t.Fatalf("system rows = %v", systemRows)
	}
}

// neutral_minimal inserts the line when no system row is present.
func TestNeutralMinimalInsertsWhenNonePresent(t *testing.T) {
	messages := []any{map[string]any{"role": "user", "content": "hi"}}
	out := workbuddy.BuildStage(messages, "neutral_minimal")
	first := out[0].(map[string]any)
	if first["role"] != "system" || first["content"] != workbuddy.RescueNeutralPrompt {
		t.Fatalf("first = %v", first)
	}
}

// An unknown stage is a no-op returning the same slice.
func TestUnknownStageIsANoOp(t *testing.T) {
	messages := rescueMessages()
	out := workbuddy.BuildStage(messages, "")
	if len(out) != len(messages) || out[0].(map[string]any)["content"] != "第一段\n\n第二段\n\n第三段" {
		t.Fatalf("out = %v", out)
	}
	unknown := workbuddy.BuildStage(messages, "made_up")
	if unknown[0].(map[string]any)["content"] != "第一段\n\n第二段\n\n第三段" {
		t.Fatalf("unknown stage changed the rows")
	}
}

// User content is never touched by any stage.
func TestUserContentIsNeverTouched(t *testing.T) {
	for _, stage := range workbuddy.RescueStages {
		out := workbuddy.BuildStage(rescueMessages(), stage)
		last := out[len(out)-1].(map[string]any)
		if last["role"] != "user" || last["content"] != "hi" {
			t.Fatalf("stage %s: last row = %v", stage, last)
		}
	}
}

// The empty cache reports false so hashing is skipped.
func TestEmptyCacheIsFalsySoHashingIsSkipped(t *testing.T) {
	if workbuddy.NewRescueStageCache().NonEmpty() {
		t.Fatal("a fresh cache reported non-empty")
	}
}

// Set then get returns the stage and counts a hit.
func TestSetThenGet(t *testing.T) {
	cache := workbuddy.NewRescueStageCache()
	cache.Set("k", "split_system")
	if !cache.NonEmpty() {
		t.Fatal("the cache is empty after set")
	}
	if got := cache.Get("k"); got != "split_system" {
		t.Fatalf("get = %q", got)
	}
	if stats := cache.Stats(); stats.Hits != 1 {
		t.Fatalf("hits = %d, want 1", stats.Hits)
	}
}

// TTL expiry drops the entry.
func TestTTLExpiry(t *testing.T) {
	cache := workbuddy.NewRescueStageCacheWith(0.05, 1024)
	now := 1_000.0
	cache.SetClockForTest(func() float64 { return now })
	cache.Set("k", "strip_system")
	now += 0.1
	if got := cache.Get("k"); got != "" {
		t.Fatalf("expired get = %q, want empty", got)
	}
	if stats := cache.Stats(); stats.Size != 0 {
		t.Fatalf("size = %d, want 0", stats.Size)
	}
}

// The LRU evicts the oldest entry at capacity.
func TestLRUEvictionAtCapacity(t *testing.T) {
	cache := workbuddy.NewRescueStageCacheWith(workbuddy.RescueCacheTTLSeconds, 2)
	cache.SetClockForTest(func() float64 { return 1_000 })
	cache.Set("a", "split_system")
	cache.Set("b", "strip_system")
	cache.Set("c", "neutral_minimal") // evicts "a"
	if got := cache.Get("a"); got != "" {
		t.Fatalf("a = %q, want evicted", got)
	}
	if got := cache.Get("b"); got != "strip_system" {
		t.Fatalf("b = %q", got)
	}
	if got := cache.Get("c"); got != "neutral_minimal" {
		t.Fatalf("c = %q", got)
	}
	if stats := cache.Stats(); stats.Evictions != 1 {
		t.Fatalf("evictions = %d, want 1", stats.Evictions)
	}
	// Accessing b makes it recent: the next insertion evicts c, not b.
	cache.Get("b")
	cache.Set("d", "split_system")
	if got := cache.Get("b"); got == "" {
		t.Fatal("a recently used entry was evicted")
	}
}

// Invalidate drops one entry.
func TestInvalidateDropsOneEntry(t *testing.T) {
	cache := workbuddy.NewRescueStageCache()
	cache.Set("k", "split_system")
	cache.Invalidate("k")
	if got := cache.Get("k"); got != "" {
		t.Fatalf("get after invalidate = %q, want empty", got)
	}
}

// The fingerprint is stable and shape-sensitive.
func TestFingerprintIsStableAndShapeSensitive(t *testing.T) {
	base := workbuddy.RescueFingerprint("intl", "m", "append", "s", nil)
	if base != workbuddy.RescueFingerprint("intl", "m", "append", "s", nil) {
		t.Fatal("the fingerprint is not stable")
	}
	changed := workbuddy.RescueFingerprint("intl", "other", "append", "s", nil)
	if base == changed {
		t.Fatal("a different model produced the same fingerprint")
	}
}

// passthrough and append must not share the cache for the same system text.
func TestFingerprintSeparatesPromptModes(t *testing.T) {
	a := workbuddy.RescueFingerprint("intl", "m", "passthrough", "s", nil)
	b := workbuddy.RescueFingerprint("intl", "m", "append", "s", nil)
	if a == b {
		t.Fatal("two prompt modes shared a fingerprint")
	}
}

// The tools shape is part of the fingerprint.
func TestFingerprintSeparatesTools(t *testing.T) {
	a := workbuddy.RescueFingerprint("intl", "m", "append", "s", nil)
	b := workbuddy.RescueFingerprint("intl", "m", "append", "s",
		[]any{map[string]any{"type": "function", "function": map[string]any{"name": "f"}}})
	if a == b {
		t.Fatal("tools did not change the fingerprint")
	}
}

// system_text_of joins system and developer rows.
func TestSystemTextOfJoinsRows(t *testing.T) {
	messages := []any{
		map[string]any{"role": "system", "content": "a"},
		map[string]any{"role": "developer", "content": "b"},
		map[string]any{"role": "user", "content": "c"},
	}
	if got := workbuddy.SystemTextOf(messages); got != "a\n\nb" {
		t.Fatalf("system text = %q, want a\\n\\nb", got)
	}
}
