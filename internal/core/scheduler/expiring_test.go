// Package scheduler — P8 expiring-credit tests. Every case is a legacy
// test_account_limits.py case (lines 128-265) ported verbatim; the
// ExpiringOrder cases cover workbuddy_native._expiring_order lines
// 2282-2333.
package scheduler_test

import (
	"math"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/scheduler"
)

const expiryNow = 1_800_000_000.0
const oneDay = 86400.0

func pack(expireAt, remain float64, status int) map[string]any {
	return map[string]any{"expire_at": expireAt, "remain": remain, "status": status}
}

// Only normal packs with value and a real expiry count.
func TestOnlyNormalPacksWithValueAndARealExpiryCount(t *testing.T) {
	packs := []map[string]any{
		pack(expiryNow+2*3600, 100, 0),
		pack(expiryNow+1*3600, 500, 3), // not normal
		pack(expiryNow+3*3600, 0, 0),   // used up
		pack(expiryNow-3600, 900, 0),   // already lapsed
		{"remain": 900.0, "status": 0}, // undated
	}
	info := scheduler.SoonestExpiring(packs, expiryNow)
	if info == nil {
		t.Fatal("no info")
	}
	if math.Abs(info.SecondsLeft-2*3600) > 1e-6 {
		t.Fatalf("seconds_left = %v, want %v", info.SecondsLeft, 2*3600.0)
	}
	if info.Credits != 100 {
		t.Fatalf("credits = %v, want 100", info.Credits)
	}
	// A non-numeric status falls back to normal, like the legacy try/int().
	packs = []map[string]any{{"expire_at": expiryNow + 3600, "remain": 10, "status": "weird"}}
	if scheduler.SoonestExpiring(packs, expiryNow) == nil {
		t.Fatal("a non-numeric status skipped the pack")
	}
}

// No pack means no preference.
func TestNoPackMeansNoPreference(t *testing.T) {
	if scheduler.SoonestExpiring(nil, expiryNow) != nil {
		t.Fatal("nil packs produced an info")
	}
	if got := scheduler.ExpiryWeight(nil, 7, "a"); got != 1.0 {
		t.Fatalf("weight = %v, want 1", got)
	}
}

// One hour left is about 4.47x twenty hours: the urgency term is sqrt.
func TestOneHourLeftIsAboutFourPointFourSevenTimesTwentyHours(t *testing.T) {
	window := 1.0
	near := scheduler.ExpiryWeight(&scheduler.ExpiryInfo{SecondsLeft: 3600}, window, "a")
	far := scheduler.ExpiryWeight(&scheduler.ExpiryInfo{SecondsLeft: 20 * 3600}, window, "a")
	// sqrt(24) / sqrt(1.2) ~ 4.47: the urgency term alone is sqrt, and the
	// 20x figure describes the traffic ratio after the amount factor. What
	// must hold is that the near pack is clearly favoured and neither
	// saturates.
	if !(near > far) {
		t.Fatalf("near %v not > far %v", near, far)
	}
	ratio := near / far
	if math.Abs(ratio-4.47)/4.47 > 0.05 {
		t.Fatalf("ratio = %v, want ~4.47 ±5%%", ratio)
	}
}

// The weight is capped so one account cannot take everything.
func TestTheWeightIsCappedSoOneAccountCannotTakeEverything(t *testing.T) {
	weight := scheduler.ExpiryWeight(&scheduler.ExpiryInfo{SecondsLeft: 1, Credits: 1e9}, 30, "a")
	if weight > 100.0 {
		t.Fatalf("weight = %v, want ≤ 100", weight)
	}
}

// More credits in the pack is worth slightly more (log compression).
func TestMoreCreditsInThePackIsWorthSlightlyMore(t *testing.T) {
	small := scheduler.ExpiryWeight(&scheduler.ExpiryInfo{SecondsLeft: 3600, Credits: 10}, 1, "a")
	large := scheduler.ExpiryWeight(&scheduler.ExpiryInfo{SecondsLeft: 3600, Credits: 100_000}, 1, "a")
	if !(large > small) {
		t.Fatalf("large %v not > small %v", large, small)
	}
	if large/small >= 4.0 {
		t.Fatalf("ratio = %v, want < 4 (log compression)", large/small)
	}
}

// The window being off means no preference.
func TestTheWindowBeingOffMeansNoPreference(t *testing.T) {
	info := &scheduler.ExpiryInfo{SecondsLeft: 60, Credits: 1e6}
	if got := scheduler.ExpiryWeight(info, 0, "a"); got != 1.0 {
		t.Fatalf("weight = %v, want 1", got)
	}
	// The window itself is capped at thirty days.
	huge := scheduler.ExpiryWeight(&scheduler.ExpiryInfo{SecondsLeft: 61 * oneDay, Credits: 1}, 1000, "a")
	if huge != 1.0 {
		t.Fatalf("weight beyond the capped window = %v, want 1", huge)
	}
}

// Outside the window only the fade band carries weight.
func TestOutsideTheWindowOnlyTheFadeBandCarriesWeight(t *testing.T) {
	window := 1.0
	far := &scheduler.ExpiryInfo{SecondsLeft: 10 * oneDay, Credits: 100}
	if got := scheduler.ExpiryWeight(far, window, "a"); got != 1.0 {
		t.Fatalf("far weight = %v, want 1", got)
	}
	// Just outside the window: inside the 10-20 % band, so weight is 1..2.
	edge := &scheduler.ExpiryInfo{SecondsLeft: window * oneDay * 1.05, Credits: 100}
	weight := scheduler.ExpiryWeight(edge, window, "a")
	if !(weight > 1.0 && weight < 2.0) {
		t.Fatalf("edge weight = %v, want (1, 2)", weight)
	}
}

// WeightsFor skips accounts without packs (an unread pack list is not
// "expiring soon").
func TestWeightsForSkipsAccountsWithoutPacks(t *testing.T) {
	accounts := []scheduler.ExpiryWeightedAccount{
		{UID: "has", CreditPacks: []map[string]any{pack(expiryNow+3600, 100, 0)}},
		{UID: "none", CreditPacks: []map[string]any{}},
		{UID: "unread", CreditPacks: nil},
	}
	weights := scheduler.WeightsFor(accounts, 1, expiryNow)
	if _, ok := weights["has"]; !ok {
		t.Fatal("has is missing from the weights")
	}
	if _, ok := weights["none"]; ok {
		t.Fatal("none got a weight")
	}
	if _, ok := weights["unread"]; ok {
		t.Fatal("unread got a weight")
	}
}

// The cap lets the first picks through and then refuses a lone account.
func TestTheCapLetsTheFirstPicksThrough(t *testing.T) {
	cap := scheduler.NewShareCap(60)
	// No history at all: the first pick always passes.
	if !cap.Allows("a", 70, expiryNow) {
		t.Fatal("the first pick was refused")
	}
	cap.Record("a", expiryNow)
	// The cap is predictive: it asks whether adding this pick would push the
	// account past the share. One pick out of one is 100 %, so with nobody
	// else in the window a second pick is refused.
	if cap.Allows("a", 70, expiryNow) {
		t.Fatal("the second pick for a lone account was allowed")
	}
}

// The cap allows a second pick once another account has one.
func TestTheCapAllowsASecondPickOnceAnotherAccountHasOne(t *testing.T) {
	cap := scheduler.NewShareCap(60)
	cap.Record("a", expiryNow)
	cap.Record("b", expiryNow)
	// Adding one more to a would make it 2/3 = 67 %, inside a 70 % cap.
	if !cap.Allows("a", 70, expiryNow) {
		t.Fatal("2/3 should fit under 70 %")
	}
	cap.Record("a", expiryNow)
	// 3/4 = 75 %, past the cap.
	if cap.Allows("a", 70, expiryNow) {
		t.Fatal("3/4 was allowed under a 70 % cap")
	}
}

// The cap stops one account from taking the window.
func TestTheCapStopsOneAccountFromTakingTheWindow(t *testing.T) {
	cap := scheduler.NewShareCap(60)
	for range 9 {
		cap.Record("a", expiryNow)
	}
	cap.Record("b", expiryNow)
	// 9/10 is past a 70 % cap; the next pick must go elsewhere.
	if cap.Allows("a", 70, expiryNow) {
		t.Fatal("a kept taking the window")
	}
	if !cap.Allows("b", 70, expiryNow) {
		t.Fatal("b was refused")
	}
}

// A zero cap is no cap.
func TestAZeroCapIsNoCap(t *testing.T) {
	cap := scheduler.NewShareCap(60)
	for range 50 {
		cap.Record("a", expiryNow)
	}
	if !cap.Allows("a", 0, expiryNow) {
		t.Fatal("a zero cap refused a pick")
	}
}

// Picks leave the window.
func TestPicksLeaveTheWindow(t *testing.T) {
	cap := scheduler.NewShareCap(60)
	for range 9 {
		cap.Record("a", expiryNow-120)
	}
	cap.Record("b", expiryNow-120)
	// Everything recorded is older than the window, so it no longer counts.
	if !cap.Allows("a", 70, expiryNow) {
		t.Fatal("stale picks still counted")
	}
	if snap := cap.Snapshot(expiryNow); len(snap) != 0 {
		t.Fatalf("snapshot = %v, want empty after pruning", snap)
	}
}

// ExpiringOrder is the identity when the window is off or nothing is
// weighted, and orders by weight otherwise, highest first, stable among
// equals.
func TestExpiringOrderBehaviour(t *testing.T) {
	accounts := []scheduler.ExpiryWeightedAccount{
		{UID: "near", CreditPacks: []map[string]any{pack(expiryNow+3600, 100, 0)}},
		{UID: "far", CreditPacks: []map[string]any{pack(expiryNow+20*oneDay, 100, 0)}},
		{UID: "plain"},
	}
	// Window 0 = identity.
	same := scheduler.ExpiringOrder(accounts, 0, 0, expiryNow, nil)
	if same[0].UID != "near" || same[1].UID != "far" || same[2].UID != "plain" {
		t.Fatalf("identity order broke: %v", same)
	}
	// With a window the near account moves first, the rest keep order.
	ordered := scheduler.ExpiringOrder(accounts, 1, 0, expiryNow, nil)
	if ordered[0].UID != "near" {
		t.Fatalf("ordered = %v", ordered[0])
	}
	if ordered[1].UID != "far" || ordered[2].UID != "plain" {
		t.Fatalf("the unweighted order changed: %v", ordered)
	}
	// With a share cap, a weighted account already at 100 % of the recorded
	// layer is skipped while the unweighted accounts still serve.
	share := scheduler.NewShareCap(60)
	share.Record("near", expiryNow)
	capped := scheduler.ExpiringOrder(accounts, 1, 70, expiryNow, share)
	for _, account := range capped {
		if account.UID == "near" {
			t.Fatalf("the capped weighted account stayed: %v", capped)
		}
	}
	if len(capped) != 2 {
		t.Fatalf("capped order = %v, want the two unweighted accounts", capped)
	}
	// When every weighted account is capped out and there are no unweighted
	// ones, the pool is never emptied.
	only := []scheduler.ExpiryWeightedAccount{accounts[0]}
	if got := scheduler.ExpiringOrder(only, 1, 70, expiryNow, share); len(got) != 1 {
		t.Fatalf("the pool was emptied: %v", got)
	}
}
