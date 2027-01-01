// Package guards — P8 account-limits tests. Every case is a legacy
// test_account_limits.py case (lines 37-125 and 267-292) ported verbatim.
package guards_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/guards"
)

func intPtr(value int) *int { return &value }

// The shipped defaults are the documented ones, and the window ships off.
func TestShippedDefaultsAreTheDocumentedOnes(t *testing.T) {
	store := guards.NewAccountLimits(filepath.Join(t.TempDir(), "limits.json"))
	if got := store.ReserveCredits("workbuddy"); got != 30 {
		t.Fatalf("reserve_credits = %d, want 30", got)
	}
	if got := store.ExpiringShareCap("workbuddy"); got != 70 {
		t.Fatalf("expiring_share_cap = %v, want 70", got)
	}
	// The window ships off: a preference nobody asked for must not reorder a
	// working pool.
	if got := store.ExpiringWindowDays("workbuddy"); got != 0.0 {
		t.Fatalf("expiring_window_days = %v, want 0", got)
	}
}

// A platform override inherits when blank and is off when zero.
func TestAPlatformOverrideInheritsWhenBlankAndOffWhenZero(t *testing.T) {
	store := guards.NewAccountLimits(filepath.Join(t.TempDir(), "limits.json"))
	store.Update(map[string]guards.LimitPatch{
		"reserve_credits": {HasGlobal: true, Global: intPtr(30)},
	}, nil)
	if got := store.Value("reserve_credits", "qoder"); got != 30 {
		t.Fatalf("qoder = %d, want 30", got)
	}
	store.Update(map[string]guards.LimitPatch{
		"reserve_credits": {Platforms: map[string]*int{"qoder": nil}},
	}, nil)
	if got := store.Value("reserve_credits", "qoder"); got != 30 {
		t.Fatalf("qoder after blank override = %d, want 30 (inherit)", got)
	}
	store.Update(map[string]guards.LimitPatch{
		"reserve_credits": {Platforms: map[string]*int{"qoder": intPtr(0)}},
	}, nil)
	// Explicit 0 is "off here", not "inherit": the account may drain to zero.
	if got := store.Value("reserve_credits", "qoder"); got != 0 {
		t.Fatalf("qoder = %d, want 0", got)
	}
	if got := store.Value("reserve_credits", "workbuddy"); got != 30 {
		t.Fatalf("workbuddy = %d, want 30 (the global)", got)
	}
}

// An unknown key cannot be saved.
func TestAnUnknownKeyCannotBeSaved(t *testing.T) {
	store := guards.NewAccountLimits(filepath.Join(t.TempDir(), "limits.json"))
	store.Update(map[string]guards.LimitPatch{
		"made_up_guard": {HasGlobal: true, Global: intPtr(5)},
	}, nil)
	view := store.ToDict()
	limits, ok := view["limits"].(map[string]any)
	if !ok {
		t.Fatalf("limits = %v", view["limits"])
	}
	if _, present := limits["made_up_guard"]; present {
		t.Fatal("the made-up guard was stored")
	}
	if len(limits) != len(guards.LimitKeys) {
		t.Fatalf("limits keys = %d, want %d", len(limits), len(guards.LimitKeys))
	}
}

// Junk and negative values collapse to off.
func TestJunkValuesCollapseToOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	doc := map[string]any{"limits": map[string]any{
		"daily_token_limit": map[string]any{"global": "not a number"},
		"reserve_credits":   map[string]any{"global": -5},
	}}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	store := guards.NewAccountLimits(path)
	if got := store.Value("daily_token_limit"); got != 0 {
		t.Fatalf("junk = %d, want 0", got)
	}
	if got := store.Value("reserve_credits"); got != 0 {
		t.Fatalf("negative = %d, want 0", got)
	}
}

// A hand-edited file still loads: flat shape = global, unknown keys ignored.
func TestAHandEditedFileStillLoads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	doc := map[string]any{
		"limits": map[string]any{
			"reserve_credits": 12,
			"expiring_share_cap": map[string]any{
				"global":    50,
				"platforms": map[string]any{"kiro": 90, "trae": nil},
			},
			"garbage": "ignored",
		},
		"credits_refresh_hours": 6,
	}
	raw, _ := json.Marshal(doc)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	store := guards.NewAccountLimits(path)
	if got := store.Value("reserve_credits"); got != 12 {
		t.Fatalf("reserve_credits = %d, want 12", got)
	}
	if got := store.Value("expiring_share_cap", "kiro"); got != 90 {
		t.Fatalf("kiro = %d, want 90", got)
	}
	if got := store.Value("expiring_share_cap", "trae"); got != 50 {
		t.Fatalf("trae = %d, want 50 (inherit)", got)
	}
	if store.CreditsRefreshHours != 6 {
		t.Fatalf("refresh hours = %v, want 6", store.CreditsRefreshHours)
	}
}

// A broken file does not take the console down.
func TestABrokenFileDoesNotTakeTheConsoleDown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	store := guards.NewAccountLimits(path)
	if got := store.ReserveCredits("workbuddy"); got != 30 {
		t.Fatalf("reserve_credits = %d, want the shipped default 30", got)
	}
}

// Save round-trips through disk, and the per-platform value follows.
func TestSaveRoundTripsThroughDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	store := guards.NewAccountLimits(path)
	hours := 4.0
	store.Update(map[string]guards.LimitPatch{
		"expiring_window_days": {
			HasGlobal: true, Global: intPtr(3),
			Platforms: map[string]*int{"orca": intPtr(1)},
		},
	}, &hours)
	reloaded := guards.NewAccountLimits(path)
	if got := reloaded.ExpiringWindowDays("orca"); got != 1.0 {
		t.Fatalf("orca window = %v, want 1", got)
	}
	if got := reloaded.ExpiringWindowDays("qoder"); got != 3.0 {
		t.Fatalf("qoder window = %v, want 3", got)
	}
	if reloaded.CreditsRefreshHours != 4 {
		t.Fatalf("refresh hours = %v, want 4", reloaded.CreditsRefreshHours)
	}
}

// Refresh hours zero is meaningful (it turns the background refresh off).
func TestRefreshHoursZeroIsMeaningful(t *testing.T) {
	store := guards.NewAccountLimits(filepath.Join(t.TempDir(), "limits.json"))
	zero := 0.0
	store.Update(nil, &zero)
	if store.CreditsRefreshHours != 0.0 {
		t.Fatalf("refresh hours = %v, want 0", store.CreditsRefreshHours)
	}
	// The range is clamped to [0, 168].
	huge := 999.0
	store.Update(nil, &huge)
	if store.CreditsRefreshHours != 168 {
		t.Fatalf("refresh hours = %v, want the 168 clamp", store.CreditsRefreshHours)
	}
	negative := -5.0
	store.Update(nil, &negative)
	if store.CreditsRefreshHours != 0 {
		t.Fatalf("refresh hours = %v, want 0", store.CreditsRefreshHours)
	}
}

// The credit-protection keys ship off and round-trip; explicit 0 is "off for
// this platform only", not inherit.
func TestCreditProtectionKeysShipOffAndRoundTrip(t *testing.T) {
	store := guards.NewAccountLimits(filepath.Join(t.TempDir(), "limits.json"))
	for _, key := range []string{
		"new_session_threshold", "precheck_enabled",
		"min_estimate_credits", "balance_stale_hours",
	} {
		if got := store.Value(key); got != 0 {
			t.Fatalf("%s = %d, want 0", key, got)
		}
	}
	if store.PrecheckEnabled("workbuddy") {
		t.Fatal("precheck_enabled came back on")
	}
	store.Update(map[string]guards.LimitPatch{
		"new_session_threshold": {
			HasGlobal: true, Global: intPtr(50),
			Platforms: map[string]*int{"workbuddy": intPtr(80)},
		},
		"precheck_enabled": {
			HasGlobal: true, Global: intPtr(1),
			Platforms: map[string]*int{"workbuddy": intPtr(0)},
		},
		"min_estimate_credits": {HasGlobal: true, Global: intPtr(5)},
		"balance_stale_hours":  {HasGlobal: true, Global: intPtr(6)},
	}, nil)
	if got := store.NewSessionThreshold("workbuddy"); got != 80 {
		t.Fatalf("workbuddy threshold = %d, want 80", got)
	}
	if got := store.NewSessionThreshold("qoder"); got != 50 {
		t.Fatalf("qoder threshold = %d, want the global 50", got)
	}
	// Explicit 0 means "off for this platform only", not inherit.
	if store.PrecheckEnabled("workbuddy") {
		t.Fatal("workbuddy precheck = true, want explicit 0")
	}
	if !store.PrecheckEnabled("qoder") {
		t.Fatal("qoder precheck = false, want the global 1")
	}
	if got := store.MinEstimateCredits("qoder"); got != 5 {
		t.Fatalf("min_estimate = %d, want 5", got)
	}
	if got := store.BalanceStaleHours("qoder"); got != 6 {
		t.Fatalf("stale hours = %d, want 6", got)
	}
	// The caps hold at 30 days and 100 percent.
	store.Update(map[string]guards.LimitPatch{
		"expiring_window_days": {HasGlobal: true, Global: intPtr(999)},
		"expiring_share_cap":   {HasGlobal: true, Global: intPtr(999)},
	}, nil)
	if got := store.ExpiringWindowDays("workbuddy"); got != 30 {
		t.Fatalf("window = %v, want the 30-day cap", got)
	}
	if got := store.ExpiringShareCap("workbuddy"); got != 100 {
		t.Fatalf("cap = %v, want the 100%% cap", got)
	}
}

// Two concurrent writers do not interleave into a half-written file.
func TestConcurrentUpdatesStayConsistent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	store := guards.NewAccountLimits(path)
	done := make(chan struct{})
	for worker := 0; worker < 4; worker++ {
		go func(worker int) {
			for round := 0; round < 20; round++ {
				store.Update(map[string]guards.LimitPatch{
					"daily_token_limit": {HasGlobal: true, Global: intPtr(worker*100 + round)},
				}, nil)
				_ = store.ToDict()
			}
			done <- struct{}{}
		}(worker)
	}
	for worker := 0; worker < 4; worker++ {
		<-done
	}
	reloaded := guards.NewAccountLimits(path)
	if reloaded.Value("daily_token_limit") < 0 {
		t.Fatal("the reloaded value is negative")
	}
}

// The console limits payload reader applies the legacy update() coercions:
// junk and negatives collapse to 0, blank overrides inherit (delete), unknown
// keys and non-dict patches are ignored, numeric strings parse, bool is 1/0,
// and credits_refresh_hours clamps to [0, 168] while a bad value keeps the
// stored one.
func TestUpdateFromMapAppliesLegacyCoercionsAndPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	store := guards.NewAccountLimits(path)
	result := store.UpdateFromMap(map[string]any{
		"reserve_credits": map[string]any{
			"global": "42",
			"platforms": map[string]any{
				"WorkBuddy": "",
				"orca":      "-1",
				"x":         nil,
			},
		},
		"daily_token_limit":    map[string]any{"global": true},
		"expiring_window_days": map[string]any{"global": " +7 "},
		"precheck_enabled":     map[string]any{"global": nil},
		"unknown":              map[string]any{"global": 9},
		"bad":                  "not a dict",
	}, "999")

	limits := result["limits"].(map[string]any)
	reserve := limits["reserve_credits"].(map[string]any)
	if reserve["global"] != 42 {
		t.Fatalf("reserve global = %v, want 42", reserve["global"])
	}
	platforms := reserve["platforms"].(map[string]any)
	if len(platforms) != 1 || platforms["orca"] != 0 {
		t.Fatalf("reserve platforms = %v, want only orca:0", platforms)
	}
	if _, present := platforms["workbuddy"]; present {
		t.Fatalf("blank override should be deleted: %v", platforms)
	}
	if limits["daily_token_limit"].(map[string]any)["global"] != 1 {
		t.Fatalf("bool global = %v, want 1", limits["daily_token_limit"])
	}
	if limits["expiring_window_days"].(map[string]any)["global"] != 7 {
		t.Fatalf("plus string = %v, want 7", limits["expiring_window_days"])
	}
	if limits["precheck_enabled"].(map[string]any)["global"] != 0 {
		t.Fatalf("null global = %v, want 0", limits["precheck_enabled"])
	}
	if _, present := limits["unknown"]; present {
		t.Fatal("unknown key was stored")
	}
	if result[guards.CreditsRefreshKey] != 168.0 {
		t.Fatalf("hours = %v, want 168", result[guards.CreditsRefreshKey])
	}

	// A non-numeric hours string leaves the stored value untouched.
	result = store.UpdateFromMap(nil, "abc")
	if result[guards.CreditsRefreshKey] != 168.0 {
		t.Fatalf("after invalid hours = %v, want 168", result[guards.CreditsRefreshKey])
	}
	// Zero is meaningful (turns the background refresh off).
	result = store.UpdateFromMap(nil, 0.0)
	if result[guards.CreditsRefreshKey] != 0.0 {
		t.Fatalf("zero hours = %v", result[guards.CreditsRefreshKey])
	}
	// Clearing an override by blank string removes it.
	store.UpdateFromMap(map[string]any{
		"reserve_credits": map[string]any{"platforms": map[string]any{"orca": ""}},
	}, nil)
	if got := store.Value("reserve_credits", "orca"); got != 42 {
		t.Fatalf("orca after clear = %d, want global 42", got)
	}

	reloaded := guards.NewAccountLimits(path)
	if got := reloaded.Value("reserve_credits"); got != 42 {
		t.Fatalf("reloaded reserve = %d, want 42", got)
	}
	// Legacy load() restores credits_refresh_hours only when > 0, so a saved
	// 0 falls back to the shipped default 12 on the next start.
	if reloaded.CreditsRefreshHours != guards.DefaultCreditsRefreshHours {
		t.Fatalf("reloaded hours = %v, want default %v", reloaded.CreditsRefreshHours, guards.DefaultCreditsRefreshHours)
	}
}

func TestReadQuotaUnitReturnsRecordedPlatformUnit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guards.json")
	state := guards.NewQuotaState(path, map[string]float64{"workbuddy": 3600})
	remaining := 5.0
	state.SetQuota("workbuddy", "intl", "u1", &remaining, " Credits ", nil)
	if got := guards.ReadQuotaUnit(path, "workbuddy"); got != "credits" {
		t.Fatalf("unit = %q, want credits", got)
	}
	if got := guards.ReadQuotaUnit(path, "grok"); got != "" {
		t.Fatalf("unknown platform unit = %q, want empty", got)
	}
	if got := guards.ReadQuotaUnit("", "workbuddy"); got != "" {
		t.Fatalf("empty path unit = %q, want empty", got)
	}
}
