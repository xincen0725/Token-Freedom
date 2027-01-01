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
	// Tool-result compaction and archive defaults (legacy
	// DEFAULT_TOOL_OUTPUT_COMPRESS_ENABLED / DEFAULT_TOOL_OUTPUT_ARCHIVE_ENABLED).
	DefaultToolOutputCompressEnabled = true
	DefaultToolOutputArchiveEnabled  = true
	// Image history retention (legacy DEFAULT_IMAGE_RETAIN_ROUNDS): user
	// turns whose images are kept; 0 disables the trimming entirely.
	DefaultImageRetainRounds = 2
	// Guard defaults (legacy DEFAULT_COMMIT_GUARD_CONTINUATIONS / LOOP_GUARD_*).
	DefaultCommitGuardContinuations = 1
	DefaultLoopGuardRepeat          = 3
	DefaultLoopGuardWindow          = 20
	// DefaultDailyActivityHour is the local hour after which the daily run may start.
	DefaultDailyActivityHour = 9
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
	// SearchPrefetchEnabled searches the web before asking the model
	// (legacy search_prefetch_enabled, default off).
	SearchPrefetchEnabled bool
	// ToolOutputCompressEnabled / ToolOutputArchiveEnabled: per-tool-result
	// compaction and archiving (legacy defaults true / true).
	ToolOutputCompressEnabled bool
	ToolOutputArchiveEnabled  bool
	// ImageRetainRounds keeps images for this many recent user turns (0 = off).
	ImageRetainRounds int
	// DailyActivityModel / WorkbuddyTestModel name the models for the
	// international daily-activity run and the workbuddy console probe.
	DailyActivityModel string
	WorkbuddyTestModel string
	// DailyActivityEnabled / DailyActivityHour gate the daily run.
	DailyActivityEnabled bool
	DailyActivityHour    int
	// AgentRulesEnabled / AgentRulesPlatforms merge the distilled agent rules
	// into the system prompt of the selected platforms (empty = all).
	AgentRulesEnabled   bool
	AgentRulesPlatforms []string
	// MemoryPromptEnabled / MemoryPromptPlatforms / MemoryProjectRoot /
	// MemorySystemFile: the memory-maintenance block appended to the prompt.
	MemoryPromptEnabled   bool
	MemoryPromptPlatforms []string
	MemoryProjectRoot     string
	MemorySystemFile      string
	// DisabledPlatforms is the operator deny-list (platform names, not ids).
	DisabledPlatforms []string
	// CommitGuardContinuations / LoopGuardRepeat / LoopGuardWindow are the
	// guard knobs (0 = off).
	CommitGuardContinuations int
	LoopGuardRepeat          int
	LoopGuardWindow          int
}

// New loads the persisted document, falling back to defaults when the file
// is missing or unreadable — the same shape the legacy loader promises.
func New(path string) *Settings {
	s := &Settings{
		path:                      path,
		CompressMode:              DefaultCompressMode,
		CompressTriggerPercent:    DefaultCompressTriggerPercent,
		ToolsNameCase:             "client",
		PromptMode:                "passthrough",
		ToolOutputCompressEnabled: DefaultToolOutputCompressEnabled,
		ToolOutputArchiveEnabled:  DefaultToolOutputArchiveEnabled,
		ImageRetainRounds:         DefaultImageRetainRounds,
		DailyActivityHour:         DefaultDailyActivityHour,
		CommitGuardContinuations:  DefaultCommitGuardContinuations,
		LoopGuardRepeat:           DefaultLoopGuardRepeat,
		LoopGuardWindow:           DefaultLoopGuardWindow,
		AgentRulesPlatforms:       []string{},
		MemoryPromptPlatforms:     []string{},
		DisabledPlatforms:         []string{},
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
	s.CompressEnabled = truthyOf(doc["context_compress_enabled"])
	s.CompressMode = asCompressMode(stringOf(doc["context_compress_mode"]))
	s.CompressTriggerPercent = asPercent(intOf(doc["context_compress_trigger_percent"]))
	if c := lowerString(stringOf(doc["tools_name_case"])); c == "client" || c == "lower" {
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
	s.RequireStream = truthyOf(doc["require_stream"])
	s.SearchPrefetchEnabled = truthyOf(doc["search_prefetch_enabled"])
	if raw, found := doc["tool_output_compress_enabled"]; found {
		s.ToolOutputCompressEnabled = truthyOf(raw)
	}
	if raw, found := doc["tool_output_archive_enabled"]; found {
		s.ToolOutputArchiveEnabled = truthyOf(raw)
	}
	if raw, found := doc["image_retain_rounds"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.ImageRetainRounds = asRetainRounds(parsed, s.ImageRetainRounds)
		}
	}
	if raw, found := doc["daily_activity_model"]; found {
		s.DailyActivityModel = stringOf(raw)
	}
	if raw, found := doc["workbuddy_test_model"]; found {
		s.WorkbuddyTestModel = stringOf(raw)
	}
	s.DailyActivityEnabled = truthyOf(doc["daily_activity_enabled"])
	if raw, found := doc["daily_activity_hour"]; found {
		if parsed, ok := intOfOK(raw); ok && parsed > 0 {
			if parsed > 23 {
				parsed = 23
			}
			s.DailyActivityHour = parsed
		}
	}
	s.AgentRulesEnabled = truthyOf(doc["agent_rules_enabled"])
	if raw, found := doc["agent_rules_platforms"]; found {
		s.AgentRulesPlatforms = asPlatforms(raw)
	}
	s.MemoryPromptEnabled = truthyOf(doc["memory_prompt_enabled"])
	if raw, found := doc["memory_prompt_platforms"]; found {
		s.MemoryPromptPlatforms = asPlatforms(raw)
	}
	if raw, found := doc["memory_project_root"]; found {
		s.MemoryProjectRoot = stringOf(raw)
	}
	if raw, found := doc["memory_system_file"]; found {
		s.MemorySystemFile = stringOf(raw)
	}
	if raw, found := doc["disabled_platforms"]; found {
		s.DisabledPlatforms = asPlatforms(raw)
	}
	if raw, found := doc["commit_guard_continuations"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.CommitGuardContinuations = asContinuations(parsed)
		}
	}
	if raw, found := doc["loop_guard_repeat"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.LoopGuardRepeat = asGuardNumber(parsed, s.LoopGuardRepeat, 2, 10)
		}
	}
	if raw, found := doc["loop_guard_window"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.LoopGuardWindow = asGuardNumber(parsed, s.LoopGuardWindow, 5, 200)
		}
	}
}

// intOfOK is Python's int(value) with a success flag: JSON numbers (float64
// after encoding/json), integral strings, and bools (int(True) == 1).
func intOfOK(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), true
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case string:
		parsed, err := strconv.Atoi(trimSpace(typed))
		if err != nil {
			return 0, false
		}
		return parsed, true
	}
	return 0, false
}

// asGuardNumber mirrors legacy _as_guard_number: 0 means "off" and is kept;
// any other value is clamped into [low, high]; unparsable keeps the fallback.
func asGuardNumber(value, fallback, low, high int) int {
	if value == 0 {
		return 0
	}
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}

// asContinuations mirrors legacy _as_continuations: max(0, min(3, value)).
func asContinuations(value int) int {
	if value < 0 {
		return 0
	}
	if value > 3 {
		return 3
	}
	return value
}

// asRetainRounds mirrors legacy _as_retain_rounds: 0..99, 0 means off.
func asRetainRounds(value, fallback int) int {
	if value < 0 || value > 99 {
		return fallback
	}
	return value
}

// asPlatforms mirrors legacy _as_platforms: a comma string or a list becomes
// an ordered, de-duplicated slice of trimmed non-empty names.
func asPlatforms(value any) []string {
	out := []string{}
	add := func(item string) {
		name := trimSpace(item)
		if name == "" {
			return
		}
		for _, existing := range out {
			if existing == name {
				return
			}
		}
		out = append(out, name)
	}
	switch typed := value.(type) {
	case string:
		for _, item := range splitComma(typed) {
			add(item)
		}
	case []any:
		for _, item := range typed {
			add(anyString(item))
		}
	case []string:
		for _, item := range typed {
			add(item)
		}
	}
	return out
}

func trimSpace(text string) string {
	start, end := 0, len(text)
	for start < end && (text[start] == ' ' || text[start] == '\t' || text[start] == '\n' || text[start] == '\r') {
		start++
	}
	for end > start && (text[end-1] == ' ' || text[end-1] == '\t' || text[end-1] == '\n' || text[end-1] == '\r') {
		end--
	}
	return text[start:end]
}

func splitComma(text string) []string {
	out := []string{}
	current := make([]byte, 0, len(text))
	for i := 0; i < len(text); i++ {
		if text[i] == ',' {
			out = append(out, string(current))
			current = current[:0]
			continue
		}
		current = append(current, text[i])
	}
	out = append(out, string(current))
	return out
}

func anyString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case nil:
		return ""
	case bool:
		if typed {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(typed)
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}

// Save writes the whole document through one file: the console rewrites it
// on each change, and two stores over one path would lose a write.
func (s *Settings) Save() error {
	s.mu.RLock()
	payload := map[string]any{
		"require_stream":                   s.RequireStream,
		"search_prefetch_enabled":          s.SearchPrefetchEnabled,
		"context_compress_enabled":         s.CompressEnabled,
		"context_compress_mode":            s.CompressMode,
		"context_compress_trigger_percent": s.CompressTriggerPercent,
		"tool_output_compress_enabled":     s.ToolOutputCompressEnabled,
		"tool_output_archive_enabled":      s.ToolOutputArchiveEnabled,
		"image_retain_rounds":              s.ImageRetainRounds,
		"tools_name_case":                  s.ToolsNameCase,
		"daily_activity_model":             s.DailyActivityModel,
		"workbuddy_test_model":             s.WorkbuddyTestModel,
		"daily_activity_enabled":           s.DailyActivityEnabled,
		"daily_activity_hour":              s.DailyActivityHour,
		"system_prompt":                    s.SystemPrompt,
		"prompt_mode":                      s.PromptMode,
		"agent_rules_enabled":              s.AgentRulesEnabled,
		"agent_rules_platforms":            listOrEmpty(s.AgentRulesPlatforms),
		"memory_prompt_enabled":            s.MemoryPromptEnabled,
		"memory_prompt_platforms":          listOrEmpty(s.MemoryPromptPlatforms),
		"memory_project_root":              s.MemoryProjectRoot,
		"memory_system_file":               s.MemorySystemFile,
		"disabled_platforms":               listOrEmpty(s.DisabledPlatforms),
		"commit_guard_continuations":       s.CommitGuardContinuations,
		"loop_guard_repeat":                s.LoopGuardRepeat,
		"loop_guard_window":                s.LoopGuardWindow,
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
		"require_stream":                   s.RequireStream,
		"search_prefetch_enabled":          s.SearchPrefetchEnabled,
		"context_compress_enabled":         s.CompressEnabled,
		"context_compress_mode":            s.CompressMode,
		"context_compress_trigger_percent": s.CompressTriggerPercent,
		"tool_output_compress_enabled":     s.ToolOutputCompressEnabled,
		"tool_output_archive_enabled":      s.ToolOutputArchiveEnabled,
		"image_retain_rounds":              s.ImageRetainRounds,
		"tools_name_case":                  s.ToolsNameCase,
		"daily_activity_model":             s.DailyActivityModel,
		"workbuddy_test_model":             s.WorkbuddyTestModel,
		"daily_activity_enabled":           s.DailyActivityEnabled,
		"daily_activity_hour":              s.DailyActivityHour,
		"system_prompt":                    s.SystemPrompt,
		"prompt_mode":                      s.PromptMode,
		"agent_rules_enabled":              s.AgentRulesEnabled,
		"agent_rules_platforms":            listOrEmpty(s.AgentRulesPlatforms),
		"memory_prompt_enabled":            s.MemoryPromptEnabled,
		"memory_prompt_platforms":          listOrEmpty(s.MemoryPromptPlatforms),
		"memory_project_root":              s.MemoryProjectRoot,
		"memory_system_file":               s.MemorySystemFile,
		"disabled_platforms":               listOrEmpty(s.DisabledPlatforms),
		"commit_guard_continuations":       s.CommitGuardContinuations,
		"loop_guard_repeat":                s.LoopGuardRepeat,
		"loop_guard_window":                s.LoopGuardWindow,
	}
}

func listOrEmpty(items []string) []string {
	if items == nil {
		return []string{}
	}
	return append([]string{}, items...)
}

// Update applies only the provided knobs, exactly like the legacy update():
// absent values are skipped, never reset to zero.
func (s *Settings) Update(enabled *bool, mode *string, percent *int, caseName *string) map[string]any {
	patch := map[string]any{}
	if enabled != nil {
		patch["context_compress_enabled"] = *enabled
	}
	if mode != nil {
		patch["context_compress_mode"] = *mode
	}
	if percent != nil {
		s.mu.Lock()
		s.CompressTriggerPercent = clampPercent(*percent, s.CompressTriggerPercent)
		s.mu.Unlock()
	}
	if caseName != nil {
		patch["tools_name_case"] = *caseName
	}
	return s.applyPatch(patch)
}

// UpdatePrompt is Update plus the two operator-prompt knobs. A prompt mode
// outside the three known values is refused quietly, not stored (legacy
// update() does the same).
func (s *Settings) UpdatePrompt(enabled *bool, mode *string, percent *int, caseName *string, prompt *string, promptMode *string) map[string]any {
	patch := map[string]any{}
	if enabled != nil {
		patch["context_compress_enabled"] = *enabled
	}
	if mode != nil {
		patch["context_compress_mode"] = *mode
	}
	if percent != nil {
		patch["context_compress_trigger_percent"] = *percent
	}
	if caseName != nil {
		patch["tools_name_case"] = *caseName
	}
	if prompt != nil {
		patch["system_prompt"] = *prompt
	}
	if promptMode != nil {
		patch["prompt_mode"] = *promptMode
	}
	return s.applyPatch(patch)
}

// applyPatch applies the legacy RuntimeSettings.update() semantics to every
// key present in patch, saves, and returns the new document.
func (s *Settings) applyPatch(patch map[string]any) map[string]any {
	s.mu.Lock()
	if raw, found := patch["context_compress_enabled"]; found {
		s.CompressEnabled = boolOf(raw)
	}
	if raw, found := patch["context_compress_mode"]; found {
		lowered := lowerString(stringOf(raw))
		if lowered == "summary" || lowered == "truncate" {
			s.CompressMode = lowered
		}
	}
	if raw, found := patch["context_compress_trigger_percent"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.CompressTriggerPercent = asPercent(parsed)
		}
	}
	if raw, found := patch["tools_name_case"]; found {
		lowered := lowerString(stringOf(raw))
		if lowered == "client" || lowered == "lower" {
			s.ToolsNameCase = lowered
		}
	}
	if raw, found := patch["system_prompt"]; found {
		s.SystemPrompt = stringOf(raw)
	}
	if raw, found := patch["prompt_mode"]; found {
		lowered := lowerString(stringOf(raw))
		if lowered == "passthrough" || lowered == "append" || lowered == "replace" {
			s.PromptMode = lowered
		}
	}
	if raw, found := patch["require_stream"]; found {
		s.RequireStream = boolOf(raw)
	}
	if raw, found := patch["search_prefetch_enabled"]; found {
		s.SearchPrefetchEnabled = boolOf(raw)
	}
	if raw, found := patch["tool_output_compress_enabled"]; found {
		s.ToolOutputCompressEnabled = truthyOf(raw)
	}
	if raw, found := patch["tool_output_archive_enabled"]; found {
		s.ToolOutputArchiveEnabled = truthyOf(raw)
	}
	if raw, found := patch["image_retain_rounds"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.ImageRetainRounds = asRetainRounds(parsed, s.ImageRetainRounds)
		}
	}
	if raw, found := patch["daily_activity_model"]; found {
		s.DailyActivityModel = stringOf(raw)
	}
	if raw, found := patch["workbuddy_test_model"]; found {
		s.WorkbuddyTestModel = stringOf(raw)
	}
	if raw, found := patch["daily_activity_enabled"]; found {
		s.DailyActivityEnabled = boolOf(raw)
	}
	if raw, found := patch["daily_activity_hour"]; found {
		// legacy update(): max(0, min(23, self._as_int(daily_activity_hour, 9)));
		// legacy _as_int rejects <= 0 by returning its fallback (9).
		h, ok := intOfOK(raw)
		if !ok || h <= 0 {
			h = 9
		}
		if h > 23 {
			h = 23
		}
		s.DailyActivityHour = h
	}
	if raw, found := patch["agent_rules_enabled"]; found {
		s.AgentRulesEnabled = boolOf(raw)
	}
	if raw, found := patch["agent_rules_platforms"]; found {
		s.AgentRulesPlatforms = asPlatforms(raw)
	}
	if raw, found := patch["memory_prompt_enabled"]; found {
		s.MemoryPromptEnabled = boolOf(raw)
	}
	if raw, found := patch["memory_prompt_platforms"]; found {
		s.MemoryPromptPlatforms = asPlatforms(raw)
	}
	if raw, found := patch["memory_project_root"]; found {
		s.MemoryProjectRoot = stringOf(raw)
	}
	if raw, found := patch["memory_system_file"]; found {
		s.MemorySystemFile = stringOf(raw)
	}
	if raw, found := patch["commit_guard_continuations"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.CommitGuardContinuations = asContinuations(parsed)
		}
	}
	if raw, found := patch["loop_guard_repeat"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.LoopGuardRepeat = asGuardNumber(parsed, s.LoopGuardRepeat, 2, 10)
		}
	}
	if raw, found := patch["loop_guard_window"]; found {
		if parsed, ok := intOfOK(raw); ok {
			s.LoopGuardWindow = asGuardNumber(parsed, s.LoopGuardWindow, 5, 200)
		}
	}
	s.mu.Unlock()
	_ = s.Save()
	return s.View()
}

// IsPlatformEnabled reports whether platform may serve traffic (legacy
// is_platform_enabled): an empty name is never a platform and stays enabled.
func (s *Settings) IsPlatformEnabled(platform string) bool {
	if s == nil {
		return true
	}
	name := trimSpace(platform)
	if name == "" {
		return true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, disabled := range s.DisabledPlatforms {
		if disabled == name {
			return false
		}
	}
	return true
}

// SetPlatformEnabled flips one platform in the deny-list, persists the
// document and returns it (legacy set_platform_enabled).
func (s *Settings) SetPlatformEnabled(platform string, enabled bool) map[string]any {
	name := trimSpace(platform)
	s.mu.Lock()
	if name != "" {
		current := append([]string{}, s.DisabledPlatforms...)
		next := make([]string, 0, len(current)+1)
		for _, item := range current {
			if item == name {
				continue
			}
			next = append(next, item)
		}
		if !enabled {
			next = append(next, name)
		}
		s.DisabledPlatforms = next
	}
	s.mu.Unlock()
	if name != "" {
		_ = s.Save()
	}
	return s.View()
}

// PrefetchEnabled reports whether gateway-side search prefetch is on (legacy
// search_prefetch_enabled, default off). A nil store reads off.
func (s *Settings) PrefetchEnabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.SearchPrefetchEnabled
}

// ToolOutputPolicy returns the per-result archive/compress switches (legacy
// tool_output_archive_enabled / tool_output_compress_enabled; both default
// true). A nil store reads both off, matching legacy prepare_history returning
// zero when runtime_settings is absent.
func (s *Settings) ToolOutputPolicy() (compress, archive bool) {
	if s == nil {
		return false, false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ToolOutputCompressEnabled, s.ToolOutputArchiveEnabled
}

// MemoryConsole returns the raw operator knobs the memory console panel reads:
// the project root anchoring existence checks and archives, the system-file
// override, and whether the memory prompt block is enabled. A nil Settings
// answers the legacy "settings missing" defaults (no root, no override, off).
func (s *Settings) MemoryConsole() (projectRoot, systemFile string, enabled bool) {
	if s == nil {
		return "", "", false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.MemoryProjectRoot, s.MemorySystemFile, s.MemoryPromptEnabled
}

// MemoryPromptPolicy returns the memory-maintenance prompt switches (legacy
// memory_prompt_enabled / memory_prompt_platforms / memory_system_file). An
// empty platform list means every memory-capable platform; a nil store reads
// as off. The returned slice is a copy.
func (s *Settings) MemoryPromptPolicy() (enabled bool, platforms []string, systemFile string) {
	if s == nil {
		return false, nil, ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.MemoryPromptPlatforms) > 0 {
		platforms = append([]string(nil), s.MemoryPromptPlatforms...)
	}
	return s.MemoryPromptEnabled, platforms, s.MemorySystemFile
}

// AgentRulesPolicy returns the operator's agent-rules switch and platform
// scope (legacy agent_rules_enabled / agent_rules_platforms); an empty scope
// means every platform. A nil store reads off.
func (s *Settings) AgentRulesPolicy() (enabled bool, platforms []string) {
	if s == nil {
		return false, nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.AgentRulesPlatforms) == 0 {
		return s.AgentRulesEnabled, nil
	}
	platforms = make([]string, len(s.AgentRulesPlatforms))
	copy(platforms, s.AgentRulesPlatforms)
	return s.AgentRulesEnabled, platforms
}

// ImageRetainLimit returns how many recent user turns keep their images
// (legacy image_retain_rounds, default 2; 0 switches trimming off). A nil
// store reads 0: legacy _apply_image_history leaves the request alone when
// runtime_settings is absent.
func (s *Settings) ImageRetainLimit() int {
	if s == nil {
		return 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ImageRetainRounds
}

// CommitGuardLimit returns the commit-guard continuation budget (legacy
// commit_guard_continuations, default 1; 0 switches the guard off). A nil
// settings store still reads the legacy default of one re-issue: the legacy
// route starts from max_continuations = 1 when runtime_settings is absent.
func (s *Settings) CommitGuardLimit() int {
	if s == nil {
		return 1
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.CommitGuardContinuations
}

// LoopGuard returns the repeated-tool-call guard knobs (legacy
// loop_guard_repeat / loop_guard_window); a zero repeat or window switches the
// guard off. A nil settings store means the guard is off (legacy
// runtime_settings is None -> the route leaves the request alone).
func (s *Settings) LoopGuard() (repeat, window int) {
	if s == nil {
		return 0, 0
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.LoopGuardRepeat, s.LoopGuardWindow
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

// UpdateFrom applies the console's merged map: only the known runtime keys
// are looked at, everything else is ignored. String values carry the
// console's query-parameter spelling; the update() bounds and filters apply
// exactly as legacy RuntimeSettings.update.
func (s *Settings) UpdateFrom(patch map[string]any) map[string]any {
	known := []string{
		"require_stream", "search_prefetch_enabled", "context_compress_enabled",
		"context_compress_mode", "context_compress_trigger_percent",
		"tool_output_compress_enabled", "tool_output_archive_enabled",
		"image_retain_rounds", "tools_name_case", "daily_activity_model",
		"workbuddy_test_model", "daily_activity_enabled", "daily_activity_hour",
		"system_prompt", "prompt_mode", "agent_rules_enabled",
		"agent_rules_platforms", "memory_prompt_enabled", "memory_prompt_platforms",
		"memory_project_root", "memory_system_file", "commit_guard_continuations",
		"loop_guard_repeat", "loop_guard_window",
	}
	applied := map[string]any{}
	for _, key := range known {
		if raw, found := patch[key]; found {
			applied[key] = raw
		}
	}

	return s.applyPatch(applied)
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

// truthyOf is Python's bool(value) for a decoded JSON document: a non-empty
// string is true (the legacy load reads bool(raw.get(...))), numbers are true
// when non-zero, and absent/null is false. The console query spelling
// ("false" meaning off) is boolOf's job, not this one.
func truthyOf(value any) bool {
	switch typed := value.(type) {
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	}
	return false
}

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
