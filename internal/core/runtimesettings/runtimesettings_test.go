package runtimesettings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultsWhenFileMissing(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "missing.json"))
	if s.CompressEnabled {
		t.Fatal("compress must default off")
	}
	if s.CompressMode != "summary" {
		t.Fatalf("mode = %q", s.CompressMode)
	}
	if s.CompressTriggerPercent != 70 {
		t.Fatalf("trigger = %d", s.CompressTriggerPercent)
	}
	if s.ToolsNameCase != "client" {
		t.Fatalf("case = %q", s.ToolsNameCase)
	}
}

func TestLoadAppliesOnlyKnownKnobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(path, []byte(`{
	  "context_compress_enabled": true,
	  "context_compress_mode": "truncate",
	  "context_compress_trigger_percent": 42,
	  "tools_name_case": "lower",
	  "other_knob": "untouched"
	}`), 0o644)
	s := New(path)
	if !s.CompressEnabled || s.CompressMode != "truncate" || s.CompressTriggerPercent != 42 || s.ToolsNameCase != "lower" {
		t.Fatalf("loaded %+v", s)
	}
}

func TestUpdateSkipsAbsentAndClampsBad(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "up.json"))
	enabled := true
	out := s.Update(&enabled, nil, nil, nil)
	if out["context_compress_enabled"] != true {
		t.Fatalf("update failed: %v", out)
	}
	// A bad case falls through unchanged; a bad percent clamps within 1..100.
	badCase := "MIXED"
	mode := "summary"
	s.Update(nil, &mode, nil, &badCase)
	if s.ToolsNameCase != "client" {
		t.Fatalf("case polluted: %q", s.ToolsNameCase)
	}
	bad := 400
	s.Update(nil, nil, &bad, nil)
	if s.CompressTriggerPercent != 100 {
		t.Fatalf("percent = %d", s.CompressTriggerPercent)
	}
}

func TestCompressionPolicyMath(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "policy.json"))
	policy := s.CompressionPolicy(200_000, 0, false)
	// 70% of 200k = 140k; the reservation (25% = 50k) leaves 150k room,
	// 95% of that is 142.5k — the percentage floor wins at 140k.
	if policy["trigger_tokens"] != 140_000 {
		t.Fatalf("trigger = %v, want 140000", policy["trigger_tokens"])
	}
	if policy["capped_by_ceiling"] != false {
		t.Fatalf("ceiling flag = %v", policy["capped_by_ceiling"])
	}
	// A 2M window: 70% = 1.4M > 200k ceiling, so the ceiling cuts in; the
	// reservation (25% = 500k, capped at 100k) leaves 1.9M room, whose 95% is
	// way above the ceiling — the ceiling stays the binding limit.
	big := s.CompressionPolicy(2_000_000, 0, false)
	if big["trigger_tokens"] != 200_000 {
		t.Fatalf("big trigger = %v, want 200000 (ceiling)", big["trigger_tokens"])
	}
	if big["capped_by_ceiling"] != true {
		t.Fatalf("big ceiling flag = %v", big["capped_by_ceiling"])
	}
	if big["reserved_output"] != 100_000 {
		t.Fatalf("big reserved = %v, want 100000 (reserved ceiling)", big["reserved_output"])
	}
}

func TestCompressPolicyReservationAndSuppress(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "sp.json"))
	// A 200k window with a 100k requested reply: room 100k, trigger at 95k.
	policy := s.CompressionPolicy(200_000, 100_000, false)
	if policy["trigger_tokens"] != 95_000 {
		t.Fatalf("trigger = %v", policy["trigger_tokens"])
	}
	if policy["reserved_output"] != 100_000 {
		t.Fatalf("reserved = %v", policy["reserved_output"])
	}
	// Suppress turns the switch off for the summariser call.
	off := s.CompressionPolicy(128_000, 0, true)
	if off["enabled"] != false || off["suppressed"] != true {
		t.Fatalf("suppress policy = %v", off)
	}
}

func TestSaveAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "round.json")
	s := New(path)
	enabled := true
	s.Update(&enabled, nil, nil, nil)
	reloaded := New(path)
	if !reloaded.CompressEnabled {
		t.Fatal("save did not persist")
	}
}

// The operator prompt and its mode travel through the same document:
// defaults are empty / passthrough, a bad mode read back falls to
// passthrough, and a prompt update round-trips through Save.
func TestOperatorPromptDefaultsAndRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "prompt.json")
	s := New(path)
	if prompt, mode := s.Prompt(); prompt != "" || mode != "passthrough" {
		t.Fatalf("defaults = %q / %q", prompt, mode)
	}
	if s.View()["system_prompt"] != "" || s.View()["prompt_mode"] != "passthrough" {
		t.Fatalf("view defaults = %v / %v", s.View()["system_prompt"], s.View()["prompt_mode"])
	}
	// UpdateFrom carries both keys; an unknown mode is refused quietly.
	s.UpdateFrom(map[string]any{"system_prompt": "运营提示", "prompt_mode": "append"})
	if prompt, mode := s.Prompt(); prompt != "运营提示" || mode != "append" {
		t.Fatalf("after update = %q / %q", prompt, mode)
	}
	reloaded := New(path)
	if prompt, mode := reloaded.Prompt(); prompt != "运营提示" || mode != "append" {
		t.Fatalf("reloaded = %q / %q", prompt, mode)
	}
	s.UpdateFrom(map[string]any{"prompt_mode": "bogus"})
	if _, mode := s.Prompt(); mode != "append" {
		t.Fatalf("a bad mode overwrote the stored one: %q", mode)
	}
	s.UpdateFrom(map[string]any{"prompt_mode": "REPLACE"})
	if _, mode := s.Prompt(); mode != "replace" {
		t.Fatalf("case-insensitive mode = %q", mode)
	}
}

func TestPromptModeFromAHandEditedFileFallsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hand.json")
	if err := os.WriteFile(path, []byte(`{"system_prompt":"x","prompt_mode":"weird"}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	s := New(path)
	if prompt, mode := s.Prompt(); prompt != "x" || mode != "passthrough" {
		t.Fatalf("hand-edited = %q / %q", prompt, mode)
	}
}
