// Package guards — P8 account-limits slice: the guard table every native
// platform reads on each selection (legacy api/account_limits.py lines
// 36-287).
//
// These are the knobs that decide which account serves a request and
// whether it serves at all. They are not provider settings: the same guards
// apply to every native platform, and an operator tunes them per platform
// because a WorkBuddy free-tier allowance and a Qoder credit pack expire on
// different schedules — and because a Qoder account parked at 30 credits is
// fine while a WorkBuddy account parked at 30 credits is not.
//
// Shape, copied from the reference implementation (workbuddy2api-hub
// wb_settings) because its semantics have already been tested in production:
//
//   - every guard is an integer, 0 means off;
//   - a platform value of none means "inherit the global value", which is a
//     different statement from an explicit 0 ("off for this platform only");
//   - reserve_credits ships at 30 and expiring_share_cap at 70; the
//     expiring-credit window ships at 0 (off) because a preference that
//     turns itself on would silently reorder a pool the operator never
//     asked to reorder.
package guards

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// LimitKeys are the guard keys, in the order the console shows them.
var LimitKeys = []string{
	"reserve_credits",
	"daily_token_limit",
	"daily_credit_limit",
	"model_daily_token_limit",
	"expiring_window_days",
	"expiring_share_cap",
	"new_session_threshold",
	"precheck_enabled",
	"min_estimate_credits",
	"balance_stale_hours",
}

// LimitDefaults are guards whose default is not "off".
var LimitDefaults = map[string]float64{
	"reserve_credits":    30,
	"expiring_share_cap": 70,
}

// DefaultCreditsRefreshHours is the credit-refresh interval: it schedules a
// poll, it does not gate a request.
const DefaultCreditsRefreshHours = 12.0

// CreditsRefreshKey is the file's own key for the refresh interval.
const CreditsRefreshKey = "credits_refresh_hours"

func asLimitInt(value any) int {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return 0
		}
		if typed < 0 {
			return 0
		}
		return int(typed)
	case int:
		if typed < 0 {
			return 0
		}
		return typed
	case int64:
		if typed < 0 {
			return 0
		}
		return int(typed)
	case bool:
		if typed {
			return 1
		}
		return 0
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0
		}
		sign := 1
		if trimmed[0] == '+' || trimmed[0] == '-' {
			if trimmed[0] == '-' {
				sign = -1
			}
			trimmed = trimmed[1:]
		}
		if trimmed == "" {
			return 0
		}
		number := 0
		for _, r := range trimmed {
			if r < '0' || r > '9' {
				return 0
			}
			number = number*10 + int(r-'0')
		}
		if sign < 0 {
			return 0
		}
		return number
	}
	return 0
}

// asCreditsRefreshHours mirrors Python float(value) for the refresh interval
// patch: numbers and numeric strings parse, bool is 1/0, anything else keeps
// the current stored value.
func asCreditsRefreshHours(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		if math.IsNaN(typed) {
			return 0, false
		}
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case bool:
		if typed {
			return 1, true
		}
		return 0, true
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return 0, false
		}
		parsed, err := strconv.ParseFloat(trimmed, 64)
		if err != nil {
			return 0, false
		}
		if math.IsNaN(parsed) {
			// Python min(168.0, nan) answers 168.0 (nan < 168 is false),
			// and max(0.0, 168.0) keeps it.
			return math.Inf(1), true
		}
		return parsed, true
	}
	return 0, false
}

func asLimitOverride(value any) *int {
	if value == nil {
		return nil
	}
	if text, ok := value.(string); ok && strings.TrimSpace(text) == "" {
		return nil
	}
	number := asLimitInt(value)
	return &number
}

func defaultGlobalLimit(key string) int {
	if value, ok := LimitDefaults[key]; ok && value > 0 {
		return int(value)
	}
	return 0
}

type limitEntry struct {
	Global    int
	Platforms map[string]*int
}

// AccountLimits is the guard table, persisted to data/account_limits.json.
//
// Read on every selection, so an edit takes effect on the next request
// without a restart. One lock covers load and save: two console tabs saving
// at once must not interleave into a half-written file.
//
// The platform column set is open: a platform is just a string key, so
// adding a seventh adapter does not require a migration. Columns are
// rendered from whatever the registry reports, and an unknown platform in
// the file is kept (harmless) rather than dropped.
type AccountLimits struct {
	mu                  sync.Mutex
	path                string
	limits              map[string]*limitEntry
	CreditsRefreshHours float64
}

// NewAccountLimits builds the table and reads the file; a missing or broken
// file ends up with the full shipped table.
func NewAccountLimits(path string) *AccountLimits {
	store := &AccountLimits{path: path}
	store.reset()
	store.load()
	return store
}

func (s *AccountLimits) reset() {
	s.limits = map[string]*limitEntry{}
	for _, key := range LimitKeys {
		s.limits[key] = &limitEntry{Global: defaultGlobalLimit(key), Platforms: map[string]*int{}}
	}
	s.CreditsRefreshHours = DefaultCreditsRefreshHours
}

func (s *AccountLimits) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset()
	raw, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	if block, ok := doc["limits"].(map[string]any); ok {
		for _, key := range LimitKeys {
			entry := block[key]
			object, isObject := entry.(map[string]any)
			if isObject {
				target := s.limits[key]
				target.Global = asLimitInt(object["global"])
				if overrides, ok := object["platforms"].(map[string]any); ok {
					clean := map[string]*int{}
					for pid, value := range overrides {
						name := strings.ToLower(strings.TrimSpace(pid))
						if name != "" {
							clean[name] = asLimitOverride(value)
						}
					}
					target.Platforms = clean
				}
			} else if entry != nil {
				// Flat shape from a hand-edited file: treat as global.
				s.limits[key].Global = asLimitInt(entry)
			}
		}
	}
	if hours, ok := doc[CreditsRefreshKey].(float64); ok && hours > 0 {
		s.CreditsRefreshHours = hours
	}
}

// Save writes the table back. A disk failure is swallowed (the console must
// not go down because the disk is full); the table itself stays in memory.
func (s *AccountLimits) Save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.saveLocked()
}

func (s *AccountLimits) saveLocked() {
	limits := map[string]any{}
	for _, key := range LimitKeys {
		entry := s.limits[key]
		if entry == nil {
			entry = &limitEntry{Platforms: map[string]*int{}}
		}
		platforms := map[string]any{}
		for pid, value := range entry.Platforms {
			if value == nil {
				platforms[pid] = nil
			} else {
				platforms[pid] = *value
			}
		}
		limits[key] = map[string]any{"global": entry.Global, "platforms": platforms}
	}
	payload := map[string]any{
		"limits":          limits,
		CreditsRefreshKey: s.CreditsRefreshHours,
	}
	raw, err := json.MarshalIndent(payload, "", " ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(s.path, raw, 0o644)
}

// Value is the number in force for one platform. 0 means off.
//
// A platform override of none inherits; an override of 0 means "off here
// even though the global says otherwise" — that distinction is why
// asLimitOverride exists. An omitted platform is the global column, matching
// the legacy default argument.
func (s *AccountLimits) Value(key string, platform ...string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.limits[key]
	if entry == nil {
		return 0
	}
	scope := ""
	if len(platform) > 0 {
		scope = strings.ToLower(strings.TrimSpace(platform[0]))
	}
	if scope != "" {
		if override, ok := entry.Platforms[scope]; ok && override != nil {
			return *override
		}
	}
	return entry.Global
}

// Enabled is Value > 0.
func (s *AccountLimits) Enabled(key, platform string) bool {
	return s.Value(key, platform) > 0
}

// ExpiringWindowDays is the window in days, capped at 30 so a typo cannot
// flatten the preference.
func (s *AccountLimits) ExpiringWindowDays(platform string) float64 {
	return math.Min(30, float64(s.Value("expiring_window_days", platform)))
}

// ExpiringShareCap is the percent of a 60 s window one account may take
// inside the expiring layer.
func (s *AccountLimits) ExpiringShareCap(platform string) float64 {
	return math.Min(100, float64(s.Value("expiring_share_cap", platform)))
}

// ReserveCredits is the plain balance floor.
func (s *AccountLimits) ReserveCredits(platform string) int {
	return s.Value("reserve_credits", platform)
}

// NewSessionThreshold: below this balance only sessions already bound to the
// account continue.
func (s *AccountLimits) NewSessionThreshold(platform string) int {
	return s.Value("new_session_threshold", platform)
}

// PrecheckEnabled: reserve the estimated cost from the balance before
// dispatching.
func (s *AccountLimits) PrecheckEnabled(platform string) bool {
	return s.Value("precheck_enabled", platform) > 0
}

// MinEstimateCredits is the floor for the per-request estimate when no
// history sample exists.
func (s *AccountLimits) MinEstimateCredits(platform string) int {
	return s.Value("min_estimate_credits", platform)
}

// BalanceStaleHours: pause paid dispatch when the balance reading is older
// than this.
func (s *AccountLimits) BalanceStaleHours(platform string) int {
	return s.Value("balance_stale_hours", platform)
}

// LimitPatch is one key's partial patch: an optional global and a map of
// platform overrides where nil means "inherit".
type LimitPatch struct {
	Global    *int
	Platforms map[string]*int
	// HasGlobal records that the patch named a global value (0 is a value).
	HasGlobal bool
}

// Update applies a partial patch and persists.
//
// limits is {key: {global: n, platforms: {pid: n|none}}}; unknown keys are
// ignored rather than stored, so a typo in the console cannot create a
// guard that nothing ever reads.
func (s *AccountLimits) Update(limits map[string]LimitPatch, creditsRefreshHours *float64) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, patch := range limits {
		if !isLimitKey(key) {
			continue
		}
		entry, ok := s.limits[key]
		if !ok || entry == nil {
			entry = &limitEntry{Global: defaultGlobalLimit(key), Platforms: map[string]*int{}}
			s.limits[key] = entry
		}
		if entry.Platforms == nil {
			entry.Platforms = map[string]*int{}
		}
		if patch.HasGlobal {
			if patch.Global != nil {
				entry.Global = *patch.Global
			} else {
				entry.Global = 0
			}
		}
		for pid, value := range patch.Platforms {
			name := strings.ToLower(strings.TrimSpace(pid))
			if name == "" {
				continue
			}
			if value == nil {
				delete(entry.Platforms, name)
			} else {
				copied := *value
				entry.Platforms[name] = &copied
			}
		}
	}
	if creditsRefreshHours != nil {
		hours := *creditsRefreshHours
		if hours < 0 {
			hours = 0
		}
		if hours > 168 {
			hours = 168
		}
		s.CreditsRefreshHours = hours
	}
	s.saveLocked()
	return s.toDictLocked()
}

// UpdateFromMap applies the console's JSON payload shape
// ({key: {global: n, platforms: {pid: n|none}}} plus credits_refresh_hours)
// with the same coercions legacy AccountLimits.update reads from Python
// dicts: non-dict patches and unknown keys are ignored, junk/negative
// thresholds collapse to 0, blank overrides mean inherit, and the refresh
// interval is clamped to [0, 168].
func (s *AccountLimits) UpdateFromMap(limits map[string]any, creditsRefreshHours any) map[string]any {
	patches := map[string]LimitPatch{}
	for key, raw := range limits {
		if !isLimitKey(key) {
			continue
		}
		patchObject, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		patch := LimitPatch{}
		if globalValue, present := patchObject["global"]; present {
			number := asLimitInt(globalValue)
			patch.HasGlobal = true
			patch.Global = &number
		}
		if overrides, ok := patchObject["platforms"].(map[string]any); ok {
			parsed := map[string]*int{}
			for pid, value := range overrides {
				name := strings.ToLower(strings.TrimSpace(pid))
				if name == "" {
					continue
				}
				parsed[name] = asLimitOverride(value)
			}
			patch.Platforms = parsed
		}
		patches[key] = patch
	}
	var hours *float64
	if parsed, ok := asCreditsRefreshHours(creditsRefreshHours); ok {
		hours = &parsed
	}
	return s.Update(patches, hours)
}

func isLimitKey(key string) bool {
	for _, known := range LimitKeys {
		if known == key {
			return true
		}
	}
	return false
}

// ToDict is the console view: the full table plus defaults and keys.
func (s *AccountLimits) ToDict() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toDictLocked()
}

func (s *AccountLimits) toDictLocked() map[string]any {
	limits := map[string]any{}
	for _, key := range LimitKeys {
		entry := s.limits[key]
		if entry == nil {
			entry = &limitEntry{Platforms: map[string]*int{}}
		}
		platforms := map[string]any{}
		for pid, value := range entry.Platforms {
			if value == nil {
				platforms[pid] = nil
			} else {
				platforms[pid] = *value
			}
		}
		limits[key] = map[string]any{"global": entry.Global, "platforms": platforms}
	}
	defaults := map[string]any{}
	for key, value := range LimitDefaults {
		defaults[key] = value
	}
	keys := append([]string{}, LimitKeys...)
	return map[string]any{
		"limits":          limits,
		CreditsRefreshKey: s.CreditsRefreshHours,
		"defaults":        defaults,
		"keys":            keys,
	}
}
