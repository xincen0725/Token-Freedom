package runtimesettings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Legacy RuntimeSettings.to_dict defaults (oracle 2026-12-31): 25 keys.
func TestExtendedRuntimeDocumentDefaults(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "settings.json"))
	view := s.View()
	want := map[string]any{
		"require_stream":                   false,
		"search_prefetch_enabled":          false,
		"context_compress_enabled":         false,
		"context_compress_mode":            "summary",
		"context_compress_trigger_percent": 70,
		"tool_output_compress_enabled":     true,
		"tool_output_archive_enabled":      true,
		"image_retain_rounds":              2,
		"tools_name_case":                  "client",
		"daily_activity_model":             "",
		"workbuddy_test_model":             "",
		"daily_activity_enabled":           false,
		"daily_activity_hour":              9,
		"system_prompt":                    "",
		"prompt_mode":                      "passthrough",
		"agent_rules_enabled":              false,
		"memory_prompt_enabled":            false,
		"memory_project_root":              "",
		"memory_system_file":               "",
		"commit_guard_continuations":       1,
		"loop_guard_repeat":                3,
		"loop_guard_window":                20,
	}
	for key, expected := range want {
		if view[key] != expected {
			t.Errorf("%s = %#v, want %#v", key, view[key], expected)
		}
	}
	for _, key := range []string{"agent_rules_platforms", "memory_prompt_platforms", "disabled_platforms"} {
		list, ok := view[key].([]string)
		if !ok || len(list) != 0 {
			t.Errorf("%s = %#v, want empty []string", key, view[key])
		}
	}
	if len(view) != 25 {
		t.Errorf("view has %d keys, want 25: %v", len(view), view)
	}
}

func TestExtendedRuntimeUpdateBoundsAndFilters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	s := New(path)
	s.UpdateFrom(map[string]any{
		"require_stream": "true", "search_prefetch_enabled": "1",
		"tool_output_compress_enabled": false, "tool_output_archive_enabled": false,
		"image_retain_rounds": float64(5), "daily_activity_model": "m1",
		"workbuddy_test_model": "wb", "daily_activity_enabled": true,
		"daily_activity_hour": float64(30), "agent_rules_enabled": true,
		"agent_rules_platforms": "a, b ,a,", "memory_prompt_enabled": true,
		"memory_prompt_platforms": []any{"x", " y", "x"}, "memory_project_root": "/root",
		"memory_system_file": "/m.md", "commit_guard_continuations": float64(9),
		"loop_guard_repeat": float64(1), "loop_guard_window": float64(1000),
		"tools_name_case": "LOWER", "prompt_mode": "APPEND", "unknown_key": "ignored",
	})
	view := s.View()
	checks := map[string]any{
		"require_stream": true, "search_prefetch_enabled": true,
		"tool_output_compress_enabled": false, "tool_output_archive_enabled": false,
		"image_retain_rounds": 5, "daily_activity_model": "m1", "workbuddy_test_model": "wb",
		"daily_activity_enabled": true, "daily_activity_hour": 23, "agent_rules_enabled": true,
		"memory_prompt_enabled": true, "memory_project_root": "/root", "memory_system_file": "/m.md",
		"commit_guard_continuations": 3, "loop_guard_repeat": 2, "loop_guard_window": 200,
		"tools_name_case": "lower", "prompt_mode": "append",
	}
	for key, expected := range checks {
		if view[key] != expected {
			t.Errorf("%s = %#v, want %#v", key, view[key], expected)
		}
	}
	if got := view["agent_rules_platforms"].([]string); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("agent_rules_platforms = %#v", got)
	}
	if got := view["memory_prompt_platforms"].([]string); !reflect.DeepEqual(got, []string{"x", "y"}) {
		t.Errorf("memory_prompt_platforms = %#v", got)
	}
	if _, polluted := view["unknown_key"]; polluted {
		t.Error("unknown key leaked into the document")
	}
	// Persisted as one JSON document carrying every key; reload keeps it.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("saved doc is not JSON: %v", err)
	}
	if len(saved) != 25 {
		t.Errorf("saved doc has %d keys, want 25", len(saved))
	}
	reloaded := New(path)
	if !reloaded.AgentRulesEnabled || reloaded.LoopGuardWindow != 200 || reloaded.DailyActivityHour != 23 || !reflect.DeepEqual(reloaded.MemoryPromptPlatforms, []string{"x", "y"}) {
		t.Fatalf("reload lost extended fields: %+v", reloaded.View())
	}

	// Bounds: bad image rounds keeps the previous value; guards clamp; 0 is "off".
	s.UpdateFrom(map[string]any{"image_retain_rounds": float64(120), "commit_guard_continuations": float64(-4), "loop_guard_repeat": float64(0), "loop_guard_window": float64(0), "daily_activity_hour": float64(-2)})
	if s.ImageRetainRounds != 5 || s.CommitGuardContinuations != 0 || s.LoopGuardRepeat != 0 || s.LoopGuardWindow != 0 || s.DailyActivityHour != 23 {
		t.Fatalf("bounds: rounds=%d cont=%d repeat=%d window=%d hour=%d", s.ImageRetainRounds, s.CommitGuardContinuations, s.LoopGuardRepeat, s.LoopGuardWindow, s.DailyActivityHour)
	}
	s.UpdateFrom(map[string]any{"image_retain_rounds": float64(0), "commit_guard_continuations": float64(3), "loop_guard_repeat": float64(2), "loop_guard_window": float64(5), "daily_activity_hour": float64(0)})
	if s.ImageRetainRounds != 0 || s.CommitGuardContinuations != 3 || s.LoopGuardRepeat != 2 || s.LoopGuardWindow != 5 || s.DailyActivityHour != 23 {
		t.Fatalf("bounds2: %+v", s.View())
	}
	// Bogus enum spellings are refused quietly, keeping the previous value.
	s.UpdateFrom(map[string]any{"prompt_mode": "bogus", "tools_name_case": "bogus"})
	if s.PromptMode != "append" || s.ToolsNameCase != "lower" {
		t.Fatalf("bogus enums applied: %q %q", s.PromptMode, s.ToolsNameCase)
	}
}

func TestHandEditedExtendedDocumentLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hand.json")
	os.WriteFile(path, []byte(`{"tools_name_case":"LOWER","prompt_mode":"APPEND","image_retain_rounds":"7","daily_activity_hour":"22","agent_rules_platforms":"a,b,a","disabled_platforms":["x","x","y"],"loop_guard_repeat":"bad","commit_guard_continuations":"2","require_stream":"yes","search_prefetch_enabled":1}`), 0o644)
	s := New(path)
	if s.ToolsNameCase != "lower" || s.PromptMode != "append" || s.ImageRetainRounds != 7 || s.DailyActivityHour != 22 {
		t.Fatalf("hand: case=%q mode=%q rounds=%d hour=%d", s.ToolsNameCase, s.PromptMode, s.ImageRetainRounds, s.DailyActivityHour)
	}
	if !reflect.DeepEqual(s.AgentRulesPlatforms, []string{"a", "b"}) || !reflect.DeepEqual(s.DisabledPlatforms, []string{"x", "y"}) {
		t.Fatalf("platforms: %v %v", s.AgentRulesPlatforms, s.DisabledPlatforms)
	}
	if s.LoopGuardRepeat != 3 || s.CommitGuardContinuations != 2 || !s.RequireStream || !s.SearchPrefetchEnabled {
		t.Fatalf("hand guards/knobs: repeat=%d cont=%d require=%v search=%v", s.LoopGuardRepeat, s.CommitGuardContinuations, s.RequireStream, s.SearchPrefetchEnabled)
	}
}

// Legacy is_platform_enabled / set_platform_enabled: deny-list keyed by
// platform name, persisted, idempotent, empty name always enabled.
func TestPlatformDenyListToggleAndPersist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	s := New(path)
	if !s.IsPlatformEnabled("orca") || !s.IsPlatformEnabled("") || !s.IsPlatformEnabled("  ") {
		t.Fatal("defaults must be enabled")
	}
	var nilSettings *Settings
	if !nilSettings.IsPlatformEnabled("orca") {
		t.Fatal("nil settings: every platform stays enabled")
	}
	out := s.SetPlatformEnabled("orca", false)
	if got := out["disabled_platforms"].([]string); !reflect.DeepEqual(got, []string{"orca"}) || s.IsPlatformEnabled("orca") {
		t.Fatalf("disable: %v enabled=%v", got, s.IsPlatformEnabled("orca"))
	}
	// Idempotent: disabling twice keeps one entry.
	out = s.SetPlatformEnabled("orca", false)
	if got := out["disabled_platforms"].([]string); !reflect.DeepEqual(got, []string{"orca"}) {
		t.Fatalf("disable twice: %v", got)
	}
	// Persisted: a reloaded store keeps the deny-list and can re-enable.
	reloaded := New(path)
	if reloaded.IsPlatformEnabled("orca") || !reloaded.IsPlatformEnabled("grok") {
		t.Fatalf("reload: %v", reloaded.DisabledPlatforms)
	}
	out = reloaded.SetPlatformEnabled("orca", true)
	if got := out["disabled_platforms"].([]string); len(got) != 0 || !reloaded.IsPlatformEnabled("orca") {
		t.Fatalf("re-enable: %v", got)
	}
	reloaded.SetPlatformEnabled("grok", false)
	reloaded.SetPlatformEnabled("vibe", false)
	reloaded.SetPlatformEnabled("grok", true)
	if !reflect.DeepEqual(reloaded.DisabledPlatforms, []string{"vibe"}) {
		t.Fatalf("order: %v", reloaded.DisabledPlatforms)
	}
	// Empty name is a no-op returning the unchanged document.
	before := reloaded.View()
	after := reloaded.SetPlatformEnabled("  ", false)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("blank name changed the document")
	}
}
