// Package orca — P8 rate-pool tests. The lane/reservation cases are the
// ones legacy test_orca_native.py exercises through the capsule
// (lines 215-249); the window, carrier, refund and persistence cases are
// the disciplines spelled out in pool.py and rate_state.py.
package orca_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/orca"
)

func fixedClock(start float64) (func() float64, func(float64)) {
	mu := sync.Mutex{}
	now := start
	return func() float64 {
			mu.Lock()
			defer mu.Unlock()
			return now
		}, func(advance float64) {
			mu.Lock()
			defer mu.Unlock()
			now += advance
		}
}

func specs(entries ...orca.LaneSpec) []orca.LaneSpec { return entries }

// A capsule with one ready account builds exactly one lane, and its capacity
// is that account's rpm (legacy test_capsule_builds_one_lane_per_ready_account).
func TestOneReadyAccountIsOneLaneAtTheDefaultRPM(t *testing.T) {
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 20, Enabled: true}), nil, 0)
	if pool.Len() != 1 {
		t.Fatalf("len = %d, want 1", pool.Len())
	}
	if pool.CapacityRPM() != 20 {
		t.Fatalf("capacity = %d, want 20", pool.CapacityRPM())
	}
}

// Lanes exhausted is saturation, not breakage: every reservation inside rpm
// succeeds and the next one reports a wait instead of failing
// (legacy test_stream_raises_pool_busy_when_lanes_exhausted).
func TestExhaustingTheWindowReportsAWait(t *testing.T) {
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 20, Enabled: true}), nil, 0)
	for index := 0; index < 20; index++ {
		if got := pool.Reserve(""); !got.Ready {
			t.Fatalf("reservation %d refused", index)
		}
	}
	extra := pool.Reserve("")
	if extra.Ready {
		t.Fatal("the 21st reservation was granted")
	}
	if extra.Wait <= 0 {
		t.Fatalf("wait = %v, want a positive Retry-After", extra.Wait)
	}
}

// Least-loaded wins: the pool spreads load instead of pinning the first lane,
// which is the whole point of the in-window count.
func TestReserveSpreadsAcrossLanesByLoad(t *testing.T) {
	pool := orca.NewRatePool(specs(
		orca.LaneSpec{Key: "fp-a", RPM: 2, Enabled: true},
		orca.LaneSpec{Key: "fp-b", RPM: 2, Enabled: true},
	), nil, 0)
	seen := map[string]int{}
	for index := 0; index < 4; index++ {
		got := pool.Reserve("")
		if !got.Ready {
			t.Fatalf("reservation %d refused", index)
		}
		seen[got.Fingerprint]++
	}
	if seen["fp-a"] != 2 || seen["fp-b"] != 2 {
		t.Fatalf("distribution = %v, want two each", seen)
	}
}

// A sticky preference pins its lane while that lane has quota.
func TestAStickyPreferenceIsHonoured(t *testing.T) {
	pool := orca.NewRatePool(specs(
		orca.LaneSpec{Key: "fp-a", RPM: 3, Enabled: true},
		orca.LaneSpec{Key: "fp-b", RPM: 3, Enabled: true},
	), nil, 0)
	for index := 0; index < 3; index++ {
		got := pool.Reserve("fp-b")
		if !got.Ready || got.Fingerprint != "fp-b" || !got.Sticky {
			t.Fatalf("reservation %d = %+v, want fp-b sticky", index, got)
		}
	}
	// fp-b is spent; the pick falls through to the other lane, not sticky.
	fallback := pool.Reserve("fp-b")
	if !fallback.Ready || fallback.Fingerprint != "fp-a" || fallback.Sticky {
		t.Fatalf("fallback = %+v, want fp-a non-sticky", fallback)
	}
}

// The window slides: after 61 s the spent stamps leave and the lane grants
// again. 60 s is not enough — that one second is the delivery margin.
func TestTheWindowSlidesAtSixtyOneSeconds(t *testing.T) {
	clock, advance := fixedClock(1000)
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	pool.SetClock(clock)
	if !pool.Reserve("").Ready {
		t.Fatal("first reservation refused")
	}
	advance(60)
	if pool.Reserve("").Ready {
		t.Fatal("granted at 60 s; the window is 61 s")
	}
	advance(1)
	if !pool.Reserve("").Ready {
		t.Fatal("refused at 61 s; the window should have slid")
	}
}

// A disabled lane stays as a state carrier: it never grants, it is invisible
// to Len/capacity/stats, and it sits behind the live lanes.
func TestADisabledLaneIsACarrierNotAKey(t *testing.T) {
	pool := orca.NewRatePool(specs(
		orca.LaneSpec{Key: "fp-dead", RPM: 5, Enabled: false},
		orca.LaneSpec{Key: "fp-live", RPM: 5, Enabled: true},
	), nil, 0)
	if pool.Len() != 1 || pool.CapacityRPM() != 5 {
		t.Fatalf("len=%d capacity=%d, want 1 and 5", pool.Len(), pool.CapacityRPM())
	}
	if _, ok := pool.LaneOfFingerprint("fp-dead"); ok {
		t.Fatal("the carrier is addressable as a live lane")
	}
	for index := 0; index < 5; index++ {
		if got := pool.Reserve("fp-dead"); !got.Ready || got.Fingerprint != "fp-live" {
			t.Fatalf("reservation %d = %+v, want the live lane", index, got)
		}
	}
	if pool.Reserve("").Ready {
		t.Fatal("a sixth reservation was granted; the carrier leaked capacity")
	}
}

// A rebuild carries the live window over: disable-then-enable cannot
// resurrect a lane with a clean window while the upstream still counts it.
func TestARebuildCarriesTheLiveWindow(t *testing.T) {
	clock, advance := fixedClock(500)
	old := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	old.SetClock(clock)
	if !old.Reserve("").Ready {
		t.Fatal("first reservation refused")
	}
	advance(10)
	rebuilt := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), old, 0)
	rebuilt.SetClock(clock)
	if rebuilt.Reserve("").Ready {
		t.Fatal("the rebuild forgot the spent slot")
	}
	advance(52)
	if !rebuilt.Reserve("").Ready {
		t.Fatal("the carried stamp outlived the window")
	}
}

// A refund gives back a slot that never went upstream; a real send keeps its
// stamp, because that stamp IS the in-window load.
func TestRefundReturnsOnlyAnUnsentSlot(t *testing.T) {
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	taken := pool.Reserve("")
	if !taken.Ready {
		t.Fatal("first reservation refused")
	}
	if pool.Reserve("").Ready {
		t.Fatal("the window granted twice at rpm=1")
	}
	pool.Release(taken.Lane, taken.Stamp, true)
	if !pool.Reserve("").Ready {
		t.Fatal("the refunded slot was not given back")
	}
}

// Penalize cools the named lane down for exactly the requested span.
func TestPenalizeCoolsOneLane(t *testing.T) {
	clock, advance := fixedClock(2000)
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 5, Enabled: true}), nil, 0)
	pool.SetClock(clock)
	index, ok := pool.LaneOfFingerprint("fp-a")
	if !ok {
		t.Fatal("lane missing")
	}
	pool.Penalize(index, 30)
	if pool.Reserve("").Ready {
		t.Fatal("a cooling lane was granted")
	}
	advance(31)
	if !pool.Reserve("").Ready {
		t.Fatal("the cooldown outlived its span")
	}
}

// The panel stat reports the live window and the cooldown in milliseconds.
func TestStatsReportTheWindowAndCooldown(t *testing.T) {
	clock, _ := fixedClock(3000)
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 2, Enabled: true}), nil, 0)
	pool.SetClock(clock)
	pool.Reserve("")
	index, _ := pool.LaneOfFingerprint("fp-a")
	pool.Penalize(index, 12.5)
	stats := pool.Stats()
	if len(stats) != 1 {
		t.Fatalf("stats len = %d, want 1", len(stats))
	}
	if stats[0].InWindow != 1 {
		t.Fatalf("in_window = %d, want 1", stats[0].InWindow)
	}
	if stats[0].CooldownMS != 12500 {
		t.Fatalf("cooldown_ms = %d, want 12500", stats[0].CooldownMS)
	}
	if !stats[0].Enabled {
		t.Fatal("a live lane reported enabled=false")
	}
}

// A rate-state file carries fingerprints and unix stamps — never a key.
func TestTheRateStateFileCarriesNoCredential(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rate-state.json")
	clock, _ := fixedClock(10)
	unix, _ := fixedClock(1_700_000_000)
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "secret-key-material", RPM: 3, Enabled: true}), nil, 0)
	pool.SetClock(clock)
	pool.Reserve("")
	clocks := orca.RateStateClocks{Mono: clock, Unix: unix}
	if err := orca.SaveRateState(pool, path, clocks); err != nil {
		t.Fatalf("save: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	var doc orca.RateState
	if json.Unmarshal(raw, &doc) != nil {
		t.Fatalf("not json: %s", raw)
	}
	if doc.Version != orca.RateStateVersion {
		t.Fatalf("version = %d", doc.Version)
	}
	if len(doc.Lanes) != 1 || doc.Lanes[0].Fingerprint != "secret-key-material" {
		t.Fatalf("lanes = %+v", doc.Lanes)
	}
	if len(doc.Lanes[0].Sent) != 1 {
		t.Fatalf("sent = %v, want the one spent stamp", doc.Lanes[0].Sent)
	}
	if doc.Lanes[0].Sent[0] != 1_700_000_000 {
		t.Fatalf("sent stamp = %v, want the unix instant", doc.Lanes[0].Sent[0])
	}
}

// Load restores the spent slot so a restart does not release a fresh burst.
func TestARestartDoesNotForgetTheSpentSlot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rate-state.json")
	clock, advance := fixedClock(100)
	unix, advanceUnix := fixedClock(1_700_000_000)
	clocks := orca.RateStateClocks{Mono: clock, Unix: unix}
	before := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	before.SetClock(clock)
	if !before.Reserve("").Ready {
		t.Fatal("first reservation refused")
	}
	if err := orca.SaveRateState(before, path, clocks); err != nil {
		t.Fatalf("save: %v", err)
	}
	advance(5)
	advanceUnix(5)
	after := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	after.SetClock(clock)
	loaded := orca.LoadRateState(after, path, clocks)
	if loaded.Restored != 1 {
		t.Fatalf("restored = %d (%s), want 1", loaded.Restored, loaded.Reason)
	}
	if after.Reserve("").Ready {
		t.Fatal("the restored pool released a burst it should have remembered")
	}
}

// A fingerprint the pool no longer knows is dropped, not invented.
func TestLoadingSkipsAFingerprintThePoolDropped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rate-state.json")
	clock, _ := fixedClock(100)
	unix, _ := fixedClock(1_700_000_000)
	clocks := orca.RateStateClocks{Mono: clock, Unix: unix}
	before := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-gone", RPM: 1, Enabled: true}), nil, 0)
	before.SetClock(clock)
	before.Reserve("")
	if err := orca.SaveRateState(before, path, clocks); err != nil {
		t.Fatalf("save: %v", err)
	}
	after := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-new", RPM: 1, Enabled: true}), nil, 0)
	after.SetClock(clock)
	loaded := orca.LoadRateState(after, path, clocks)
	if loaded.Restored != 0 {
		t.Fatalf("restored = %d, want 0", loaded.Restored)
	}
	if !after.Reserve("").Ready {
		t.Fatal("a foreign fingerprint stole capacity from the new lane")
	}
}

// A clock that moved backwards, or a file from another day, is discarded
// whole rather than trusted entry by entry.
func TestClockSkewDiscardsTheFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rate-state.json")
	clock, _ := fixedClock(100)
	unix, advanceUnix := fixedClock(1_700_000_000)
	clocks := orca.RateStateClocks{Mono: clock, Unix: unix}
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	pool.SetClock(clock)
	pool.Reserve("")
	if err := orca.SaveRateState(pool, path, clocks); err != nil {
		t.Fatalf("save: %v", err)
	}
	// The wall clock jumps back an hour: the file is from the future.
	advanceUnix(-3600)
	fresh := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	fresh.SetClock(clock)
	if got := orca.LoadRateState(fresh, path, clocks); got.Restored != 0 || got.Reason != "clock skew" {
		t.Fatalf("load = %+v, want a clock-skew refusal", got)
	}
}

// A version bump ignores the old file instead of guessing at its shape.
func TestAVersionMismatchIsIgnored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rate-state.json")
	clock, _ := fixedClock(100)
	unix, _ := fixedClock(1_700_000_000)
	clocks := orca.RateStateClocks{Mono: clock, Unix: unix}
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	pool.SetClock(clock)
	pool.Reserve("")
	if err := orca.SaveRateState(pool, path, clocks); err != nil {
		t.Fatalf("save: %v", err)
	}
	doc := orca.BuildRateStateDoc(pool, clocks)
	doc.Version = 99
	payload, _ := json.Marshal(doc)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	fresh := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	fresh.SetClock(clock)
	if got := orca.LoadRateState(fresh, path, clocks); got.Restored != 0 || got.Reason != "version mismatch" {
		t.Fatalf("load = %+v, want a version refusal", got)
	}
}

// A missing file is a cold start, not an error.
func TestAMissingStateFileIsAColdStart(t *testing.T) {
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0)
	got := orca.LoadRateState(pool, filepath.Join(t.TempDir(), "absent.json"), orca.RateStateClocks{})
	if got.Restored != 0 || got.Reason != "missing" {
		t.Fatalf("load = %+v", got)
	}
}

// The handle swaps a whole pool in and keeps the carried state.
func TestTheHandleSwapsInAFreshPool(t *testing.T) {
	clock, advance := fixedClock(50)
	handle := orca.NewRatePoolHandle(orca.NewRatePool(
		specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}), nil, 0))
	handle.Get().SetClock(clock)
	if !handle.Get().Reserve("").Ready {
		t.Fatal("first reservation refused")
	}
	swapped := handle.Swap(specs(orca.LaneSpec{Key: "fp-a", RPM: 1, Enabled: true}))
	swapped.SetClock(clock)
	if handle.Get() != swapped {
		t.Fatal("the handle did not install the new pool")
	}
	if swapped.Reserve("").Ready {
		t.Fatal("the swap forgot the spent slot")
	}
	advance(62)
	if !swapped.Reserve("").Ready {
		t.Fatal("the carried stamp outlived the window")
	}
}

// The background saver writes at its interval and stops cleanly.
func TestThePeriodicSaverWritesAndStops(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rate-state.json")
	pool := orca.NewRatePool(specs(orca.LaneSpec{Key: "fp-a", RPM: 2, Enabled: true}), nil, 0)
	pool.Reserve("")
	saver := orca.StartRateStateSaver(pool, path, 1.0, orca.RateStateClocks{})
	defer saver.Stop()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			saver.Stop()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the saver never wrote the file")
}
