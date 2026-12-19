package keypool_test

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/xincen0725/token-freedom/internal/core/keypool"
)

// Clock is a monotonic clock the test moves by hand.
type Clock struct{ now float64 }

func (c *Clock) call() float64           { return c.now }
func (c *Clock) advance(seconds float64) { c.now += seconds }

func newPool(t *testing.T, keys []string, rpm int, clock *Clock) *keypool.KeyPool {
	t.Helper()
	return keypool.NewKeyPool(keys, rpm, clock.call, 60.0, nil, "")
}

// --- selection ---------------------------------------------------------------

func TestAnIdlePoolDrainsInOrder(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b", "c", "d"}, 10, clock)
	lanes := []int{}
	for i := 0; i < 4; i++ {
		r, _, _ := pool.Acquire(nil)
		lanes = append(lanes, r.Lane)
	}
	want := []int{0, 1, 2, 3}
	for i := range want {
		if lanes[i] != want[i] {
			t.Fatalf("drain = %v, want %v", lanes, want)
		}
	}
}

func TestSparseTrafficStillRotates(t *testing.T) {
	// The measured bug: 2-3 minutes apart meant every request went to key 1.
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b", "c"}, 20, clock)
	got := []int{}
	for i := 0; i < 6; i++ {
		clock.advance(118.0)
		r, _, _ := pool.Acquire(nil)
		got = append(got, r.Lane)
	}
	want := []int{0, 1, 2, 0, 1, 2}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("rotation = %v, want %v", got, want)
		}
	}
}

func TestABurstIsStillRateFirst(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b"}, 20, clock)
	for i := 0; i < 5; i++ {
		pool.Acquire(nil) // 0,1,0,1,0
	}
	keys := pool.Snapshot()["keys"].([]map[string]any)
	if keys[0]["in_window"].(int) != 3 || keys[1]["in_window"].(int) != 2 {
		t.Fatalf("in_window = %v %v", keys[0]["in_window"], keys[1]["in_window"])
	}
	r, _, _ := pool.Acquire(nil)
	if r.Lane != 1 {
		t.Errorf("lane = %d, want 1", r.Lane)
	}
	keys = pool.Snapshot()["keys"].([]map[string]any)
	if keys[0]["in_window"].(int) != 3 || keys[1]["in_window"].(int) != 3 {
		t.Errorf("in_window after = %v %v", keys[0]["in_window"], keys[1]["in_window"])
	}
}

func TestARebuildRemembersWhoWasUsedLast(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := keypool.NewKeyPool([]string{"a", "b", "c"}, 20, clock.call, 60.0,
		map[string]*keypool.KeyLane{
			"a": {Key: "a", RPM: 20, Enabled: true},
			"b": {Key: "b", RPM: 20, Enabled: true},
			"c": {Key: "c", RPM: 20, Enabled: true},
		}, "")
	clock.advance(118.0)
	r, _, _ := pool.Acquire(nil)
	if r.Lane != 0 {
		t.Fatalf("first = %d", r.Lane)
	}
	// Rebuild with the same keys; the recency stamp must survive.
	pool.Rebuild([]string{"a", "b", "c"}, 20, nil)
	clock.advance(118.0)
	r, _, _ = pool.Acquire(nil)
	if r.Lane != 1 {
		t.Errorf("after rebuild = %d, want 1", r.Lane)
	}
}

func TestTheLeastLoadedKeyWins(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"key-aaaa", "key-bbbb"}, 10, clock)
	pool.Acquire(nil)
	pool.Acquire(nil)
	// Burn one lane with a penalty so it is skipped outright.
	pool.Penalize(keypool.Reservation{Lane: 0, Stamp: clock.now}, "429", nil, "")
	r, _, ok := pool.Acquire(nil)
	if !ok || r.Lane != 1 {
		t.Errorf("penalized lane must not win; lane=%d", r.Lane)
	}
}

func TestAFullWindowReportsHowLongToWait(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 1, clock)
	r, _, ok := pool.Acquire(nil)
	if !ok || r.Lane != 0 {
		t.Fatalf("first acquire")
	}
	moment := clock.now
	sent := pool.Snapshot()["keys"].([]map[string]any)[0]
	_ = sent
	_, wait, ok := pool.Acquire(nil)
	if ok || wait == nil || *wait != keypool.WindowSeconds {
		t.Errorf("wait = %v, ok = %v", wait, ok)
	}
	_ = moment
}

func TestTheWindowRollsForward(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 2, clock)
	for i := 0; i < 2; i++ {
		pool.Acquire(nil)
	}
	if _, _, ok := pool.Acquire(nil); ok {
		t.Fatal("third must fail")
	}
	clock.advance(62.0)
	if _, _, ok := pool.Acquire(nil); !ok {
		t.Error("after the window rolls, a slot frees")
	}
}

func TestAReleasedSlotIsNotRemembered(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 1, clock)
	r, _, ok := pool.Acquire(nil)
	if !ok {
		t.Fatal("acquire")
	}
	pool.Release(r)
	if _, _, ok := pool.Acquire(nil); !ok {
		t.Error("released slot must be reusable")
	}
}

// --- cooldown --------------------------------------------------------------

func TestAPenalizedKeyIsSkippedNotWaitedOn(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b"}, 10, clock)
	r, _, _ := pool.Acquire(nil)
	pool.Penalize(r, "rate_limit", nil, "429")
	r2, _, ok := pool.Acquire(nil)
	if !ok || r2.Lane != 1 {
		t.Errorf("next = %d, want 1 (penalized key skipped)", r2.Lane)
	}
}

func TestACooldownExpiresOnItsOwn(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	r, _, _ := pool.Acquire(nil)
	pool.Penalize(r, "rate_limit", nil, "")
	if _, _, ok := pool.Acquire(nil); ok {
		t.Fatal("key must be cooling")
	}
	clock.advance(61.0)
	if _, _, ok := pool.Acquire(nil); !ok {
		t.Error("cooldown must expire")
	}
}

func TestEveryKeyCoolingMeansNoCapacity(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b"}, 10, clock)
	r, _, _ := pool.Acquire(nil)
	pool.Penalize(r, "rate_limit", nil, "")
	r, _, _ = pool.Acquire(nil)
	pool.Penalize(r, "rate_limit", nil, "")
	_, wait, ok := pool.Acquire(nil)
	if ok || wait == nil {
		t.Errorf("expected wait, got ok=%v wait=%v", ok, wait)
	}
	if summary := pool.CoolingSummary(); summary == "" {
		t.Error("cooling summary must be non-empty")
	}
}

func TestTheReportedWaitIsTheRealReopen(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	r, _, _ := pool.Acquire(nil)
	hours := 3600.0
	pool.Penalize(r, "quota", &hours, "quota wall")
	clock.advance(1.0)
	_, wait, ok := pool.Acquire(nil)
	if ok || wait == nil || *wait < 3500 {
		t.Errorf("wait = %v, want the real reopen (~3600s)", wait)
	}
}

// --- breaker -----------------------------------------------------------------

func TestTheBreakerOpensAfterRepeatedHardFailures(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b"}, 10, clock)
	tripped := false
	for i := 0; i < keypool.BreakerThreshold; i++ {
		if pool.NoteFailure(nil) {
			tripped = true
		}
	}
	if !tripped {
		t.Fatal("breaker must trip at threshold")
	}
	if pool.Snapshot()["breaker"] != "open" {
		t.Error("breaker must be open")
	}
}

func TestAnOpenBreakerAnswersLocally(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	for i := 0; i < keypool.BreakerThreshold; i++ {
		pool.NoteFailure(nil)
	}
	_, wait, ok := pool.Acquire(nil)
	if ok || wait == nil {
		t.Errorf("open breaker must refuse locally, got ok=%v wait=%v", ok, wait)
	}
	// No key was consumed.
	if snapped := pool.Snapshot()["keys"].([]map[string]any)[0]["in_window"].(int); snapped != 0 {
		t.Errorf("no lane should be consumed, in_window=%d", snapped)
	}
}

func TestRecoveryAdmitsExactlyOneProbe(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	for i := 0; i < keypool.BreakerThreshold; i++ {
		pool.NoteFailure(nil)
	}
	clock.advance(31.0)
	r, _, ok := pool.Acquire(nil)
	if !ok || r.Lane != 0 {
		t.Fatalf("probe must be admitted")
	}
	if _, _, ok := pool.Acquire(nil); ok {
		t.Error("second probe must be refused")
	}
}

func TestAFailedProbeReopensImmediately(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	for i := 0; i < keypool.BreakerThreshold; i++ {
		pool.NoteFailure(nil)
	}
	clock.advance(31.0)
	pool.Acquire(nil) // probe
	if !pool.NoteFailure(nil) {
		t.Error("failed probe must re-trip")
	}
	if pool.Snapshot()["breaker"] != "open" {
		t.Error("breaker must be open again")
	}
}

func TestASuccessClosesTheBreaker(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	for i := 0; i < keypool.BreakerThreshold; i++ {
		pool.NoteFailure(nil)
	}
	pool.NoteSuccess()
	if pool.Snapshot()["breaker"] != "closed" {
		t.Error("breaker must close on success")
	}
}

func TestFailuresAgeOutOfTheWindow(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	for i := 0; i < keypool.BreakerThreshold-1; i++ {
		pool.NoteFailure(nil)
	}
	clock.advance(61.0) // all aged out
	if pool.NoteFailure(nil) {
		t.Error("one recent failure must not trip")
	}
	if pool.Snapshot()["failures_in_window"].(int) != 1 {
		t.Error("failures must age out")
	}
}

// --- keys/quota -------------------------------------------------------------

func TestAKeylessRouteIsNotOutOfCapacity(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, nil, 10, clock)
	r, _, ok := pool.Acquire(nil)
	if !ok || r.Lane != -1 {
		t.Errorf("keyless route must grant keyless slot, got lane=%d", r.Lane)
	}
}

func TestBlankKeysAreDropped(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"", "  ", "a"}, 10, clock)
	if pool.Len() != 1 {
		t.Errorf("len = %d, want 1", pool.Len())
	}
}

func TestASurvivingKeyKeepsItsWindow(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b"}, 1, clock)
	r, _, _ := pool.Acquire(nil) // a
	pool.Rebuild([]string{"a", "b"}, 1, nil)
	r2, _, ok := pool.Acquire(nil) // a still full; must be b
	if !ok || r2.Lane == r.Lane {
		t.Errorf("survivor must keep its window; got lane=%d", r2.Lane)
	}
}

func TestTheConsoleNeverSeesAWholeKey(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"sk-abcdefgh"}, 10, clock)
	fp := pool.Snapshot()["keys"].([]map[string]any)[0]["fingerprint"].(string)
	// "…efgh" = 1 ellipsis rune + 4 tail runes; never the whole key.
	if strings.Contains(fp, "sk-") || utf8.RuneCountInString(fp) > 5 {
		t.Errorf("fingerprint = %q", fp)
	}
}

func TestAKeyRecordsTheUpstreamBudgetHeaders(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	r, _, _ := pool.Acquire(nil)
	pool.NoteQuota(r, map[string]string{
		"x-ratelimit-remaining-requests": "4",
		"x-ratelimit-limit-requests":     "10",
		"x-ratelimit-reset-requests":     "61",
	})
	key := pool.Snapshot()["keys"].([]map[string]any)[0]
	quota := key["quota"].(map[string]any)
	if quota["unit"] != "requests" || quota["remaining"].(float64) != 4 {
		t.Errorf("quota = %v", quota)
	}
	if key["quota_age_seconds"] == nil {
		t.Error("quota_age must be set")
	}
}

func TestAnEndpointWithoutBudgetHeadersReportsNothing(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a"}, 10, clock)
	r, _, _ := pool.Acquire(nil)
	pool.NoteQuota(r, map[string]string{})
	key := pool.Snapshot()["keys"].([]map[string]any)[0]
	quota := key["quota"].(map[string]any)
	if len(quota) != 0 {
		t.Errorf("quota must stay empty, got %v", quota)
	}
}

func TestAZeroQuotaReadingBlocksTheLane(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"k0", "k1"}, 30, clock)
	zero := 0.0
	// Legacy semantics inside NoteQuota: zero remaining + *future* reset parks
	// the lane; the same field rule applies to a balance-API reading.
	futureReset := keypool.UnixNow() + 3600
	r, _, _ := pool.Acquire(nil)
	pool.NoteQuota(r, map[string]string{
		"x-ratelimit-remaining-tokens": "0",
		"x-ratelimit-reset-tokens":     strconv.FormatFloat(futureReset, 'f', 0, 64),
	})
	got, _, ok := pool.Acquire(nil)
	if !ok || pool.KeyAt(got.Lane) != "k1" {
		t.Fatalf("zero-quota lane must be skipped; lane=%d", got.Lane)
	}
	if !pool.SetQuotaReading(1, &zero, &futureReset, "", "", nil) {
		t.Fatal("set quota reading")
	}
	// Both lanes exhausted: no capacity, not a grant.
	if _, wait, ok := pool.Acquire(nil); ok || wait == nil {
		t.Errorf("both-zero must refuse with a wait; ok=%v wait=%v", ok, wait)
	}
}

func TestASwitchedOffKeyIsNeverHandedOut(t *testing.T) {
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"a", "b"}, 10, clock)
	off := false
	if !pool.Configure(0, &off, nil, nil) {
		t.Fatal("configure")
	}
	r, _, _ := pool.Acquire(nil)
	if r.Lane != 1 {
		t.Errorf("switched-off key must not be granted; lane=%d", r.Lane)
	}
}

func TestThePrimaryKeyIsUsedFirst(t *testing.T) {
	// The unittest no longer distinguishes primary/secondary; the pool's
	// deterministic drain order covers the same guarantee.
	clock := &Clock{now: 1000.0}
	pool := newPool(t, []string{"primary", "secondary"}, 10, clock)
	r, _, _ := pool.Acquire(nil)
	if r.Lane != 0 {
		t.Errorf("first lane = %d", r.Lane)
	}
}

func TestResetSecondsPrefersTheLongestSurvivingFamily(t *testing.T) {
	now := keypool.UnixNow()
	short := strconv.Itoa(int(now + 30))
	long := strconv.Itoa(int(now + 120))
	got := keypool.ResetSeconds(map[string]string{
		"x-ratelimit-reset-user-daily-usd":  short,
		"x-ratelimit-reset-user-budget-usd": long,
	})
	if got == nil || *got < 100 {
		t.Errorf("reset = %v, want the longest (~120s)", got)
	}
}
