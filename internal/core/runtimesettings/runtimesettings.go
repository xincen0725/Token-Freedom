// Package runtimesettings ports the operator-switch surface the forwarding
// path reads (legacy api/runtime_settings.py: defaults, load, to_dict,
// compression_policy). The full console document is a superset; this holds
// the two knobs the sidecar honours and the policy math the adapters share.
package runtimesettings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

// Defaults, frozen from the legacy module.
const (
	DefaultCompressEnabled        = false
	DefaultCompressMode           = "summary"
	DefaultCompressTriggerPercent = 70
	// Hard ceiling on trigger_tokens, applied after the percentage.
	DefaultCompressTriggerCeiling = 200_000
	// Share of the window held back for this turn's reply.
	DefaultCompressReservedSharePercent = 25
	// Cap on that reservation.
	DefaultCompressReservedCeiling = 100_000
	// Trigger at this share of the room left after the reservation.
	DefaultCompressHeadroomPercent = 95
	// Used only when the catalog has no window for the model.
	DefaultCompressFallbackWindow = 200_000
)

// Settings is the concurrency-safe operator switch document.
type Settings struct {
	mu   sync.RWMutex
	path string
	// Compression on/off; off keeps history untouched.
	CompressEnabled bool
	// "summary" (default) or "truncate".
	CompressMode string
	// Percentage of the model's window at which compression starts.
	CompressTriggerPercent int
	// Tool-name casing: "client" echoes the caller, "lower" forces lowercase.
	ToolsNameCase string
	// SystemPrompt is the operator-level prompt injected into every request;
	// empty means "do nothing".
	SystemPrompt string
	// PromptMode is how SystemPrompt applies: passthrough | append | replace.
	// Passthrough never rewrites client content.
	PromptMode string
	// RequireStream refuses non-streaming turns with 400 stream_required
	// (legacy runtime setting require_stream, default off).
	RequireStream bool
}

// New loads the persisted document, falling back to defaults when the file
// is missing or unreadable — the same shape the legacy loader promises.
func New(path string) *Settings {
	s := &Settings{
		path:                   path,
		CompressMode:           DefaultCompressMode,
		CompressTriggerPercent: DefaultCompressTriggerPercent,
		ToolsNameCase:          "client",
		PromptMode:             "passthrough",
	}
	s.load()
	return s
}

func (s *Settings) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return
	}
	s.CompressEnabled = boolOf(doc["context_compress_enabled"])
	s.CompressMode = asCompressMode(stringOf(doc["context_compress_mode"]))
	s.CompressTriggerPercent = asPercent(intOf(doc["context_compress_trigger_percent"]))
	if c := stringOf(doc["tools_name_case"]); c == "client" || c == "lower" {
		s.ToolsNameCase = c
	}
	s.SystemPrompt = stringOf(doc["system_prompt"])
	mode := "passthrough"
	if raw, found := doc["prompt_mode"]; found && raw != nil {
		if text, ok := raw.(string); ok && text != "" {
			mode = text
		}
	}
	if lowered := lowerString(mode); lowered == "append" || lowered == "replace" {
		s.PromptMode = lowered
	} else {
		s.PromptMode = "passthrough"
	}
	s.RequireStream = boolOf(doc["require_stream"])
}

// Save writes the whole document through one file: the console rewrites it
// on each change, and two stores over one path would lose a write.
func (s *Settings) Save() error {
	s.mu.RLock()
	payload := map[string]any{
		"context_compress_enabled":         s.CompressEnabled,
		"context_compress_mode":            s.CompressMode,
		"context_compress_trigger_percent": s.CompressTriggerPercent,
		"tools_name_case":                  s.ToolsNameCase,
		"system_prompt":                    s.SystemPrompt,
		"prompt_mode":                      s.PromptMode,
		"require_stream":                   s.RequireStream,
	}
	s.mu.RUnlock()
	raw, err := json.MarshalIndent(payload, "", " ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(s.path); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
	}
	return os.WriteFile(s.path, raw, 0o644)
}

// View returns a copy for the console.
func (s *Settings) View() map[string]any {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return map[string]any{
		"context_compress_enabled":         s.CompressEnabled,
		"context_compress_mode":            s.CompressMode,
		"context_compress_trigger_percent": s.CompressTriggerPercent,
		"tools_name_case":                  s.ToolsNameCase,
		"system_prompt":                    s.SystemPrompt,
		"prompt_mode":                      s.PromptMode,
		"require_stream":                   s.RequireStream,
	}
}

// Update applies only the provided knobs, exactly like the legacy update():
// absent values are skipped, never reset to zero.
func (s *Settings) Update(enabled *bool, mode *string, percent *int, caseName *string) map[string]any {
	s.mu.Lock()
	if enabled != nil {
		s.CompressEnabled = *enabled
	}
	if mode != nil {
		s.CompressMode = asCompressMode(*mode)
	}
	if percent != nil {
		s.CompressTriggerPercent = clampPercent(*percent, s.CompressTriggerPercent)
	}
	if caseName != nil {
		if *caseName == "client" || *caseName == "lower" {
			s.ToolsNameCase = *caseName
		}
	}
	s.mu.Unlock()
	_ = s.Save()
	return s.View()
}

// UpdatePrompt is Update plus the two operator-prompt knobs. A prompt mode
// outside the three known values is refused quietly, not stored (legacy
// update() does the same).
func (s *Settings) UpdatePrompt(enabled *bool, mode *string, percent *int, caseName *string, prompt *string, promptMode *string) map[string]any {
	return s.updateAll(enabled, mode, percent, caseName, prompt, promptMode, nil)
}

func (s *Settings) updateAll(enabled *bool, mode *string, percent *int, caseName *string, prompt *string, promptMode *string, requireStream *bool) map[string]any {
	s.mu.Lock()
	if enabled != nil {
		s.CompressEnabled = *enabled
	}
	if mode != nil {
		s.CompressMode = asCompressMode(*mode)
	}
	if percent != nil {
		s.CompressTriggerPercent = clampPercent(*percent, s.CompressTriggerPercent)
	}
	if caseName != nil {
		if *caseName == "client" || *caseName == "lower" {
			s.ToolsNameCase = *caseName
		}
	}
	if prompt != nil {
		s.SystemPrompt = *prompt
	}
	if promptMode != nil {
		lowered := lowerString(*promptMode)
		if lowered == "passthrough" || lowered == "append" || lowered == "replace" {
			s.PromptMode = lowered
		}
	}
	if requireStream != nil {
		s.RequireStream = *requireStream
	}
	s.mu.Unlock()
	_ = s.Save()
	return s.View()
}

// StreamingRequired reports whether the stream-only guard is switched on.
func (s *Settings) StreamingRequired() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.RequireStream
}

// Prompt returns the operator prompt and its mode, copy-safe.
func (s *Settings) Prompt() (systemPrompt string, mode string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.SystemPrompt, s.PromptMode
}

// UpdateFrom applies the console's merged map — the six known keys only,
// everything else deliberately ignored; unknown keys never pollute the
// document. String values carry the console's query-parameter spelling.
func (s *Settings) UpdateFrom(patch map[string]any) map[string]any {
	var enabled *bool
	var mode *string
	var percent *int
	var caseName *string
	if raw, found := patch["context_compress_enabled"]; found {
		value := boolOf(raw)
		enabled = &value
	}
	if raw, found := patch["context_compress_mode"]; found {
		value := stringOf(raw)
		mode = &value
	}
	if raw, found := patch["context_compress_trigger_percent"]; found {
		value := intOf(raw)
		percent = &value
	}
	if raw, found := patch["tools_name_case"]; found {
		value := stringOf(raw)
		caseName = &value
	}
	var prompt *string
	var promptMode *string
	// The operator prompt is only written when the patch carries a prompt
	// mode (the console's prompt form); a partial patch that merely toggles
	// require_stream must not blank it.
	if raw, found := patch["prompt_mode"]; found {
		value := stringOf(raw)
		promptMode = &value
		if rawPrompt, has := patch["system_prompt"]; has {
			promptValue := stringOf(rawPrompt)
			prompt = &promptValue
		}
	} else if raw, found := patch["system_prompt"]; found {
		promptValue := stringOf(raw)
		prompt = &promptValue
	}
	var requireStream *bool
	if raw, found := patch["require_stream"]; found {
		value := boolOf(raw)
		requireStream = &value
	}
	return s.updateAll(enabled, mode, percent, caseName, prompt, promptMode, requireStream)
}

// SwitchSnapshot is the reduced, copy-safe view the forwarding client
// reads: the two knobs plus their parameters, no lock held.
type SwitchSnapshot struct {
	CompressEnabled bool
	CompressMode    string // "summary" | "truncate"
	CompressTrigger int
	ToolsNameCase   string // "client" | "lower"
}

// Snapshot returns the copy-safe view.
func (s *Settings) Snapshot() SwitchSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return SwitchSnapshot{
		CompressEnabled: s.CompressEnabled,
		CompressMode:    s.CompressMode,
		CompressTrigger: s.CompressTriggerPercent,
		ToolsNameCase:   s.ToolsNameCase,
	}
}

// PolicyFor is the pure policy computation over one snapshot's parameters:
// the trigger is min(ceiling, percent, headroom-after-reservation). The
// enabled bit is the caller's to check; this function only does the math.
func PolicyFor(mode string, percent, contextWindow, maxOutputTokens int, suppress bool) map[string]any {
	engine := Settings{
		CompressMode:           asCompressMode(mode),
		CompressTriggerPercent: clampPercent(percent, DefaultCompressTriggerPercent),
		CompressEnabled:        true,
	}
	return engine.CompressionPolicy(contextWindow, maxOutputTokens, suppress)
}

// CompressionPolicy is the adapter-facing decision: two numbers — a trigger
// and the enabled flag — derived from the window and the caller's own
// max_tokens. Mirrors legacy compression_policy including the ceiling,
// the reservation, and the headroom all measuring against the room left.
func (s *Settings) CompressionPolicy(contextWindow, maxOutputTokens int, suppress bool) map[string]any {
	s.mu.RLock()
	enabled := s.CompressEnabled
	mode := s.CompressMode
	percent := s.CompressTriggerPercent
	s.mu.RUnlock()

	if suppress {
		window := contextWindow
		if window <= 0 {
			window = DefaultCompressFallbackWindow
		}
		return map[string]any{
			"enabled":               false,
			"suppressed":            true,
			"trigger_percent":       percent,
			"context_window":        window,
			"trigger_tokens":        0,
			"trigger_ceiling":       DefaultCompressTriggerCeiling,
			"capped_by_ceiling":     false,
			"reserved_output":       0,
			"capped_by_reservation": false,
		}
	}

	window := contextWindow
	if window <= 0 {
		window = DefaultCompressFallbackWindow
	}
	byPercent := max(1, window*percent/100)
	byCeiling := min(byPercent, DefaultCompressTriggerCeiling)

	reserved := s.reservedOutput(window, maxOutputTokens)
	room := max(1, window-reserved)
	byReservation := max(1, room*DefaultCompressHeadroomPercent/100)
	trigger := min(byCeiling, byReservation)

	return map[string]any{
		"enabled":               enabled,
		"mode":                  mode,
		"trigger_percent":       percent,
		"context_window":        window,
		"trigger_tokens":        max(1, trigger),
		"trigger_ceiling":       DefaultCompressTriggerCeiling,
		"capped_by_ceiling":     byPercent > byCeiling,
		"reserved_output":       reserved,
		"capped_by_reservation": byCeiling > byReservation,
	}
}

// reservedOutput mirrors the legacy: the caller's own max_tokens wins, else
// the reserved share; never more than half the window.
func (s *Settings) reservedOutput(window, maxOutputTokens int) int {
	requested := maxOutputTokens
	if requested <= 0 {
		requested = window * DefaultCompressReservedSharePercent / 100
	}
	if requested > DefaultCompressReservedCeiling {
		requested = DefaultCompressReservedCeiling
	}
	if requested > window/2 {
		requested = window / 2
	}
	return max(0, requested)
}

// Sidecar returns the reduced shape the sidecar client reads.
func (s *Settings) Sidecar() (compressEnabled bool, compressMode string, triggerPercent int, toolsNameCase string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.CompressEnabled, s.CompressMode, s.CompressTriggerPercent, s.ToolsNameCase
}

// -- helpers ---------------------------------------------------------------

func boolOf(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed == "1" || typed == "true" || typed == "True"
	case float64:
		return typed != 0
	}
	return false
}

func stringOf(value any) string {
	text, _ := value.(string)
	return text
}

func lowerString(value string) string {
	out := make([]rune, 0, len(value))
	for _, r := range value {
		if r >= 'A' && r <= 'Z' {
			r = r + ('a' - 'A')
		}
		out = append(out, r)
	}
	return string(out)
}

func intOf(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case string:
		parsed, err := strconv.Atoi(typed)
		if err != nil {
			return 0
		}
		return parsed
	}
	return 0
}

func asCompressMode(value string) string {
	switch value {
	case "summary", "truncate":
		return value
	}
	return DefaultCompressMode
}

func clampPercent(value, fallback int) int {
	if value <= 0 {
		return fallback
	}
	if value > 100 {
		return 100
	}
	return value
}

func asPercent(value int) int {
	return clampPercent(value, DefaultCompressTriggerPercent)
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
