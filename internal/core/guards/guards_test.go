package guards_test

import (
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/guards"
)

// Legacy test_rpm_window_allows_then_refuses.
func TestRPMWindowAllowsThenRefuses(t *testing.T) {
	window := guards.NewRPMWindow()
	if !window.RPMAllows("trae", "intl", "a", 2) {
		t.Error("slot 1")
	}
	if !window.RPMAllows("trae", "intl", "a", 2) {
		t.Error("slot 2")
	}
	if window.RPMAllows("trae", "intl", "a", 2) {
		t.Error("slot 3 must refuse")
	}
	// A zero limit disables the gate.
	if !window.RPMAllows("trae", "intl", "a", 0) {
		t.Error("zero limit disables")
	}
	// A different account gets its own window.
	if !window.RPMAllows("trae", "intl", "b", 2) {
		t.Error("a sibling account must not share the window")
	}
}

// Expired stamps fall out of the 60 s window.
func TestRPMWindowAgesOut(t *testing.T) {
	window := guards.NewRPMWindow()
	window.AgeAllForTest(61.0)
	if !window.RPMAllows("trae", "intl", "a", 1) {
		t.Error("an aged-out window must take a slot")
	}
}

// Legacy test_rpm_gate_gives_up_inside_the_budget: a full window makes
// the gate give up rather than hang.
func TestRPMGateGivesUpInsideTheBudget(t *testing.T) {
	window := guards.NewRPMWindow()
	for range 3 {
		window.RPMAllows("zcode", "intl", "b", 3)
	}
	if window.RPMGate("zcode", "intl", "b", 3, 0.01) {
		t.Error("a full window must fail the gate")
	}
}

type fakeStore struct {
	remaining map[string]float64
	unit      map[string]string
	reserve   map[string]float64
}

func (f *fakeStore) QuotaRemaining(platform, realm, uid string) (float64, bool) {
	value, ok := f.remaining[guards.Key(platform, realm, uid)]
	return value, ok
}

func (f *fakeStore) QuotaUnit(platform, realm, uid string) string {
	return f.unit[guards.Key(platform, realm, uid)]
}

func (f *fakeStore) ReserveCredits(platform string) float64 {
	return f.reserve[platform]
}

// Legacy test_quota_zero_parks_but_unknown_does_not.
func TestQuotaZeroParksButUnknownDoesNot(t *testing.T) {
	store := &fakeStore{
		remaining: map[string]float64{},
		unit:      map[string]string{},
		reserve:   map[string]float64{},
	}
	if guards.QuotaBlocked(store, "qoder", "intl", "a", nil) {
		t.Error("unknown must not park")
	}
	store.remaining[guards.Key("qoder", "intl", "a")] = 12.5
	store.unit[guards.Key("qoder", "intl", "a")] = "credit"
	if guards.QuotaBlocked(store, "qoder", "intl", "a", nil) {
		t.Error("12.5 credits must not park")
	}
	store.remaining[guards.Key("qoder", "intl", "a")] = 0
	if !guards.QuotaBlocked(store, "qoder", "intl", "a", nil) {
		t.Error("zero must park")
	}
}

// A credit floor is skipped when the balance is not in credits: Kiro
// reports invocations — applying "keep 30 credits" to it would park the
// wrong account. Spent-balance protection stays unit-safe.
func TestQuotaFloorIsUnitSafe(t *testing.T) {
	store := &fakeStore{
		remaining: map[string]float64{},
		unit:      map[string]string{},
		reserve:   map[string]float64{"kiro": 30},
	}
	key := guards.Key("kiro", "intl", "acc-1")
	store.remaining[key] = 15
	store.unit[key] = "invocations"
	if guards.QuotaBlocked(store, "kiro", "intl", "acc-1", nil) {
		t.Error("a floor in credits must not park an invocations balance of 15")
	}
	store.remaining[key] = 0
	if !guards.QuotaBlocked(store, "kiro", "intl", "acc-1", nil) {
		t.Error("a spent balance still parks")
	}
	// A credit unit honours the floor.
	store.unit[key] = "credit"
	store.remaining[key] = 15
	if !guards.QuotaBlocked(store, "kiro", "intl", "acc-1", nil) {
		t.Error("15 credits under a 30 floor must park")
	}
	// An explicit reserve=0 is the free model's pass: the floor protects
	// a balance a free model never touches.
	zero := 0.0
	if guards.QuotaBlocked(store, "kiro", "intl", "acc-1", &zero) {
		t.Error("reserve=0 must only park at zero")
	}
}
