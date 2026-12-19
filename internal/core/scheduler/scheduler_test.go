package scheduler_test

import (
	"fmt"
	"math"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/scheduler"
)

var NOW = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu    sync.Mutex
	value float64
}

func (c *fakeClock) call() float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.value
}

func (c *fakeClock) advance(seconds float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.value += seconds
}

func fptr(v float64) *float64 { return &v }

// -- 内存 store（替代 SQLite）------------------------------------------------

type memStore struct {
	accounts []scheduler.Account
}

func (m *memStore) List(platform, realm string, enabledOnly bool) []scheduler.Account {
	out := []scheduler.Account{}
	for _, a := range m.accounts {
		if a.Platform == platform && a.Realm == realm && (!enabledOnly || a.Enabled) {
			out = append(out, a)
		}
	}
	return out
}

func (m *memStore) add(accountID string, mutate func(*scheduler.Account)) {
	a := scheduler.Account{Platform: "qoder", Realm: "intl", AccountID: accountID,
		Enabled: true, HealthScore: 1.0, RPM: 40, MaxInflight: 4, Weight: 1.0,
		QuotaRemainingRatio: 1.0}
	if mutate != nil {
		mutate(&a)
	}
	m.accounts = append(m.accounts, a)
}

func newStore() *memStore { return &memStore{} }

// -- limiter -----------------------------------------------------------------

func TestLimiterWindow(t *testing.T) {
	clock := &fakeClock{value: 1000.0}
	limiter, err := scheduler.NewSlidingWindowLimiter(60, clock.call)
	if err != nil {
		t.Fatal(err)
	}
	if !limiter.TryAcquire("a", 2, nil) {
		t.Error("first acquire")
	}
	if !limiter.TryAcquire("a", 2, nil) {
		t.Error("second acquire")
	}
	if limiter.TryAcquire("a", 2, nil) {
		t.Error("third must fail")
	}
	clock.advance(61)
	if !limiter.TryAcquire("a", 2, nil) {
		t.Error("post-window acquire")
	}
}

func TestLimiterRemainingAndRefund(t *testing.T) {
	clock := &fakeClock{value: 1000.0}
	limiter, _ := scheduler.NewSlidingWindowLimiter(60, clock.call)
	if got := limiter.Remaining("a", 3, nil); got != 3 {
		t.Errorf("remaining = %d", got)
	}
	if !limiter.TryAcquire("a", 3, nil) {
		t.Error("acquire")
	}
	if got := limiter.Remaining("a", 3, nil); got != 2 {
		t.Errorf("remaining = %d", got)
	}
	limiter.Refund("a")
	if got := limiter.Remaining("a", 3, nil); got != 3 {
		t.Errorf("remaining = %d", got)
	}
}

func TestHundredConcurrentAcquiresRespectWindow(t *testing.T) {
	clock := &fakeClock{value: 1000.0}
	limiter, _ := scheduler.NewSlidingWindowLimiter(60, clock.call)
	var wg sync.WaitGroup
	results := make([]bool, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = limiter.TryAcquire("acc", 10, nil)
		}(i)
	}
	wg.Wait()
	sum := 0
	for _, r := range results {
		if r {
			sum++
		}
	}
	if sum != 10 {
		t.Errorf("acquisitions = %d, want 10", sum)
	}
}

// -- lease -------------------------------------------------------------------

func TestLeaseLimits(t *testing.T) {
	leases := scheduler.NewLeaseManager()
	if !leases.Acquire("a", 2) || !leases.Acquire("a", 2) {
		t.Fatal("two acquires")
	}
	if leases.Acquire("a", 2) {
		t.Error("third must fail")
	}
	leases.Release("a")
	if !leases.Acquire("a", 2) {
		t.Error("post-release acquire")
	}
	if leases.Inflight("a") != 2 {
		t.Errorf("inflight = %d", leases.Inflight("a"))
	}
}

func TestHundredConcurrentLeasesRespectCap(t *testing.T) {
	leases := scheduler.NewLeaseManager()
	var wg sync.WaitGroup
	results := make([]bool, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i] = leases.Acquire("acc", 4)
		}(i)
	}
	wg.Wait()
	sum := 0
	for _, r := range results {
		if r {
			sum++
		}
	}
	if sum != 4 || leases.Inflight("acc") != 4 {
		t.Errorf("sum = %d inflight = %d", sum, leases.Inflight("acc"))
	}
}

// -- cooldown policy ---------------------------------------------------------

func TestCooldownMapping(t *testing.T) {
	policy := scheduler.DefaultCooldownPolicy()
	rate := policy.Until("rate_limit", NOW)
	if rate == nil || !rate.Equal(NOW.Add(90*time.Second)) {
		t.Errorf("rate = %v", rate)
	}
	risk := policy.Until("risk_control", NOW)
	if risk == nil || !risk.Equal(NOW.Add(600*time.Second)) {
		t.Errorf("risk = %v", risk)
	}
	net := policy.Until("network", NOW)
	if net == nil || !net.Equal(NOW.Add(30*time.Second)) {
		t.Errorf("network = %v", net)
	}
	if policy.Until("auth_expired", NOW) != nil {
		t.Error("auth must be nil (strike ladder handles it)")
	}
	quota := policy.Until("quota_exhausted", NOW)
	want := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	if quota == nil || !quota.Equal(want) {
		t.Errorf("quota = %v, want %v", quota, want)
	}
}

func TestNoteAuthFailureTwoStrikes(t *testing.T) {
	key := [3]string{"qoder", "intl", "a1"}
	if got := scheduler.NoteAuthFailure(key, NOW); got != 1 {
		t.Errorf("first strike = %d", got)
	}
	// 300s later is still inside the 600s confirmation window.
	if got := scheduler.NoteAuthFailure(key, NOW.Add(300*time.Second)); got != 2 {
		t.Errorf("second inside window = %d", got)
	}
	// The window measures from the *previous* strike, so +400s from the last
	// one (700s total) is still strike 2 — matching legacy note_auth_failure.
	if got := scheduler.NoteAuthFailure(key, NOW.Add(700*time.Second)); got != 2 {
		t.Errorf("still inside moving window = %d", got)
	}
	// A gap longer than 600s restarts the ladder.
	if got := scheduler.NoteAuthFailure(key, NOW.Add(1400*time.Second)); got != 1 {
		t.Errorf("outside window = %d", got)
	}
}

// -- affinity ----------------------------------------------------------------

func TestAffinityBasic(t *testing.T) {
	now := 1000.0
	clock := func() float64 { return now }
	aff := scheduler.NewSessionAffinity(1800, 5000, 3, clock)
	key := scheduler.AffinityKey("qoder", "intl", "session-42")
	if key != "qoder:intl:session-42" {
		t.Errorf("key = %q", key)
	}
	if scheduler.AffinityKey("", "", "") != "" {
		t.Error("blank session key must yield empty affinity")
	}
	aff.Bind(key, "a1")
	aff.Bind(key, "a2")
	recent := aff.Recent(key)
	if len(recent) != 2 || recent[0] != "a2" || recent[1] != "a1" {
		t.Errorf("recent = %v", recent)
	}
	if got := aff.Get(key); got != "a2" {
		t.Errorf("front = %q", got)
	}
	// History cap 3, deduped.
	limit := scheduler.NewSessionAffinity(1800, 5000, 2, clock)
	limit.Bind(key, "a1")
	limit.Bind(key, "a2")
	limit.Bind(key, "a3")
	limit.Bind(key, "a2") // dedup + re-front
	recent = limit.Recent(key)
	if len(recent) != 2 || recent[0] != "a2" {
		t.Errorf("capped recent = %v", recent)
	}
}

func TestAffinityDemoteAndUnbind(t *testing.T) {
	now := 1000.0
	clock := func() float64 { return now }
	aff := scheduler.NewSessionAffinity(1800, 5000, 3, clock)
	key := "p:r:s"
	aff.Bind(key, "a1")
	aff.Bind(key, "a2")
	aff.Bind(key, "a3")
	id := "a2"
	aff.Demote(key, &id)
	recent := aff.Recent(key)
	if len(recent) != 2 || recent[0] != "a3" || recent[1] != "a1" {
		t.Errorf("after demote = %v", recent)
	}
	// nil drops the front only.
	aff.Demote(key, nil)
	recent = aff.Recent(key)
	if len(recent) != 1 || recent[0] != "a1" {
		t.Errorf("after front-drop = %v", recent)
	}
	aff.Unbind(key)
	if len(aff.Recent(key)) != 0 {
		t.Error("unbind must empty the binding")
	}
}

func TestAffinityExpiryAndKeysFor(t *testing.T) {
	now := 1000.0
	clock := func() float64 { return now }
	aff := scheduler.NewSessionAffinity(1800, 5000, 3, clock)
	key := "p:r:s"
	aff.Bind(key, "a1")
	if got := aff.KeysFor("a1"); len(got) != 1 || got[0] != key {
		t.Errorf("keys_for = %v", got)
	}
	now = 3000.0 // beyond ttl
	if got := aff.KeysFor("a1"); len(got) != 0 {
		t.Errorf("expired keys_for = %v", got)
	}
	if aff.Get(key) != "" {
		t.Error("expired binding must answer empty")
	}
}

// -- scoring -----------------------------------------------------------------

func makeScoreInput(accountID string, mutate func(*scheduler.ScoreInput)) scheduler.ScoreInput {
	lastUsed := NOW.Add(-30 * time.Minute)
	resetAt := NOW.Add(6 * time.Hour)
	in := scheduler.ScoreInput{
		AccountID: accountID, QuotaRemainingRatio: 1.0, Weight: 1.0,
		HealthScore: 1.0, LastUsedAt: &lastUsed, QuotaResetAt: &resetAt,
		MaxInflight: 4,
	}
	if mutate != nil {
		mutate(&in)
	}
	return in
}

func approx(got, want, tolerance float64) bool {
	return math.Abs(got-want) <= tolerance
}

func TestFactorsAndTotal(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	account := makeScoreInput("a1", func(in *scheduler.ScoreInput) {
		in.HealthScore = 0.9
		in.Weight = 1.5
		in.QuotaRemainingRatio = 0.8
		in.LastUsedAt = ptrTime(NOW.Add(-30 * time.Minute))
		in.QuotaResetAt = ptrTime(NOW.Add(6 * time.Hour))
	})
	scored := scorer.Score(account, NOW, 1)
	if !approx(scored.Factors.Quota, 0.8*1.5, 1e-9) {
		t.Errorf("quota = %v", scored.Factors.Quota)
	}
	if !approx(scored.Factors.Idle, 0.25, 1e-9) {
		t.Errorf("idle = %v", scored.Factors.Idle)
	}
	if !approx(scored.Factors.Success, 0.9, 1e-9) {
		t.Errorf("success = %v", scored.Factors.Success)
	}
	if !approx(scored.Factors.Expiry, 0.225, 1e-9) {
		t.Errorf("expiry = %v", scored.Factors.Expiry)
	}
	if !approx(scored.Factors.Inflight, 0.125, 1e-9) {
		t.Errorf("inflight = %v", scored.Factors.Inflight)
	}
	if !approx(scored.Score(), 1.2+0.25+0.9+0.225-0.125, 1e-9) {
		t.Errorf("total = %v", scored.Score())
	}
	if len(scored.Reasons) != 6 {
		t.Errorf("reasons = %v", scored.Reasons)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestIdleBonusBounds(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	never := makeScoreInput("never", func(in *scheduler.ScoreInput) { in.LastUsedAt = nil })
	if got := scorer.Score(never, NOW, 0).Factors.Idle; !approx(got, 0.5, 1e-9) {
		t.Errorf("never idle = %v", got)
	}
	justNow := makeScoreInput("just", func(in *scheduler.ScoreInput) { in.LastUsedAt = ptrTime(NOW) })
	if got := scorer.Score(justNow, NOW, 0).Factors.Idle; !approx(got, 0.0, 1e-9) {
		t.Errorf("just-now idle = %v", got)
	}
	twoHours := makeScoreInput("2h", func(in *scheduler.ScoreInput) { in.LastUsedAt = ptrTime(NOW.Add(-2 * time.Hour)) })
	if got := scorer.Score(twoHours, NOW, 0).Factors.Idle; !approx(got, 0.5, 1e-9) {
		t.Errorf("two-hours idle = %v", got)
	}
}

func TestExpiryBonusWindow(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	outside := makeScoreInput("out", func(in *scheduler.ScoreInput) { in.QuotaResetAt = ptrTime(NOW.Add(48 * time.Hour)) })
	if got := scorer.Score(outside, NOW, 0).Factors.Expiry; got != 0.0 {
		t.Errorf("outside expiry = %v", got)
	}
	inside := makeScoreInput("in", func(in *scheduler.ScoreInput) { in.QuotaResetAt = ptrTime(NOW.Add(12 * time.Hour)) })
	if got := scorer.Score(inside, NOW, 0).Factors.Expiry; !approx(got, 0.15, 1e-9) {
		t.Errorf("inside expiry = %v", got)
	}
	expired := makeScoreInput("old", func(in *scheduler.ScoreInput) { in.QuotaResetAt = ptrTime(NOW.Add(-1 * time.Hour)) })
	if got := scorer.Score(expired, NOW, 0).Factors.Expiry; got != 0.0 {
		t.Errorf("expired expiry = %v", got)
	}
}

func TestRankOrdersByTotal(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	low := makeScoreInput("low", func(in *scheduler.ScoreInput) {
		in.QuotaRemainingRatio = 0.1
		in.HealthScore = 0.5
	})
	high := makeScoreInput("high", nil)
	ranked := scorer.Rank([]scheduler.ScoreInput{low, high}, nil, NOW)
	if ranked[0].AccountID != "high" || ranked[1].AccountID != "low" {
		t.Errorf("ranked = %v %v", ranked[0].AccountID, ranked[1].AccountID)
	}
}

func TestPickFallbackWhenAllBelowFloor(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	scorer.Floor = 2.0
	a := makeScoreInput("a", func(in *scheduler.ScoreInput) {
		in.QuotaRemainingRatio = 0.1
		in.HealthScore = 0.2
	})
	b := makeScoreInput("b", func(in *scheduler.ScoreInput) {
		in.QuotaRemainingRatio = 0.2
		in.HealthScore = 0.3
	})
	picked := scorer.Pick([]scheduler.ScoreInput{a, b}, nil, NOW)
	if picked == nil || !picked.Fallback || picked.AccountID != "b" {
		t.Errorf("picked = %+v", picked)
	}
}

func TestPickUsesTopNWeightedRandom(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	scorer.TopN = 2
	scorer.Floor = 0.0
	best := makeScoreInput("best", nil)
	mid := makeScoreInput("mid", func(in *scheduler.ScoreInput) { in.QuotaRemainingRatio = 0.9 })
	low := makeScoreInput("low", func(in *scheduler.ScoreInput) {
		in.QuotaRemainingRatio = 0.1
		in.HealthScore = 0.2
	})
	counts := map[string]int{}
	for i := 0; i < 1000; i++ {
		counts[scorer.Pick([]scheduler.ScoreInput{best, mid, low}, nil, NOW).AccountID]++
	}
	if counts["low"] != 0 {
		t.Errorf("low leaked into Top-2: %v", counts)
	}
	if !(counts["best"] > counts["mid"] && counts["mid"] > 0) {
		t.Errorf("weights wrong: %v", counts)
	}
}

func TestPickEmptyReturnsNil(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	if scorer.Pick(nil, nil, NOW) != nil {
		t.Error("empty pick must be nil")
	}
}

func TestOneHundredReasonsAreReviewable(t *testing.T) {
	scorer := scheduler.NewAccountScorer(rand.New(rand.NewSource(7)))
	rng := rand.New(rand.NewSource(20261128))
	for index := 0; index < 100; index++ {
		var lastUsed *time.Time
		if index%5 != 0 {
			lastUsed = ptrTime(NOW.Add(-time.Duration(rng.Intn(7200)) * time.Second))
		}
		var resetAt *time.Time
		if index%7 != 0 {
			resetAt = ptrTime(NOW.Add(time.Duration(rng.Intn(75600)-3600) * time.Second))
		}
		account := scheduler.ScoreInput{
			AccountID:           fmt.Sprintf("audit-%03d", index),
			HealthScore:         math.Round(rng.Float64()*0.7*1000+300) / 1000,
			Weight:              math.Round(rng.Float64()*1.5*100+50) / 100,
			QuotaRemainingRatio: math.Round(rng.Float64()*1000) / 1000,
			MaxInflight:         []int{2, 4, 8}[rng.Intn(3)],
			LastUsedAt:          lastUsed,
			QuotaResetAt:        resetAt,
		}
		inflight := rng.Intn(account.MaxInflight + 1)
		scored := scorer.Score(account, NOW, inflight)
		if len(scored.Reasons) < 6 {
			t.Errorf("audit-%03d: reasons = %d", index, len(scored.Reasons))
		}
		recomputed := account.QuotaRemainingRatio*account.Weight +
			scored.Factors.Idle + account.HealthScore +
			scored.Factors.Expiry - scored.Factors.Inflight
		if !approx(scored.Score(), recomputed, 1e-9) {
			t.Errorf("audit-%03d: total=%v recomputed=%v", index, scored.Score(), recomputed)
		}
		if scored.Factors.Inflight < 0 || scored.Factors.Inflight > 0.5 {
			t.Errorf("audit-%03d inflight out of bounds", index)
		}
		if scored.Factors.Idle < 0 || scored.Factors.Idle > 0.5 {
			t.Errorf("audit-%03d idle out of bounds", index)
		}
		if scored.Factors.Expiry < 0 || scored.Factors.Expiry > 0.3 {
			t.Errorf("audit-%03d expiry out of bounds", index)
		}
	}
}

// -- pool --------------------------------------------------------------------

func testPool(t *testing.T, store *memStore, leases *scheduler.LeaseManager, nowFn func() time.Time) *scheduler.AccountPool {
	t.Helper()
	if leases == nil {
		leases = scheduler.NewLeaseManager()
	}
	return scheduler.NewAccountPool(store, nil, leases, scheduler.DefaultCooldownPolicy(),
		scheduler.NewAccountScorer(rand.New(rand.NewSource(7))), nowFn, 60.0, nil, 1800.0)
}

func TestPoolSelectsAndReleases(t *testing.T) {
	store := newStore()
	store.add("a1", nil)
	leases := scheduler.NewLeaseManager()
	pool := testPool(t, store, leases, nil)
	sel := pool.Select("qoder", "intl", "m", "s1")
	if sel.AccountID != "a1" || sel.Reason != "selected" {
		t.Errorf("selection = %+v", sel)
	}
	if leases.Inflight("a1") != 1 {
		t.Errorf("inflight = %d", leases.Inflight("a1"))
	}
	pool.Release("a1")
	if leases.Inflight("a1") != 0 {
		t.Errorf("inflight = %d", leases.Inflight("a1"))
	}
}

func TestPoolSkipsDisabled(t *testing.T) {
	store := newStore()
	store.add("a1", func(a *scheduler.Account) { a.Enabled = false })
	store.add("a2", nil)
	pool := testPool(t, store, nil, nil)
	if sel := pool.Select("qoder", "intl", "m", ""); sel.AccountID != "a2" {
		t.Errorf("selection = %+v", sel)
	}
}

func TestPoolSkipsCooling(t *testing.T) {
	store := newStore()
	store.add("a1", nil)
	store.add("a2", nil)
	pool := testPool(t, store, nil, func() time.Time { return NOW })
	// a1 is cooling: find it in the store and cool it via the account view.
	accounts := store.List("qoder", "intl", false)
	for i := range accounts {
		if accounts[i].AccountID == "a1" {
			accounts[i].CooldownUntil = ptrTime(NOW.Add(10 * time.Minute))
		}
	}
	if sel := pool.Select("qoder", "intl", "m", ""); sel.AccountID != "a2" {
		t.Errorf("selection = %+v", sel)
	}
}

func TestPoolAllCooling(t *testing.T) {
	store := newStore()
	store.add("a1", func(a *scheduler.Account) { a.CooldownUntil = ptrTime(NOW.Add(10 * time.Minute)) })
	pool := testPool(t, store, nil, func() time.Time { return NOW })
	sel := pool.Select("qoder", "intl", "m", "")
	if sel.AccountID != "" || sel.Reason != "all_cooling" {
		t.Errorf("selection = %+v", sel)
	}
}

func TestPoolSessionAffinity(t *testing.T) {
	store := newStore()
	store.add("a1", nil)
	store.add("a2", nil)
	leases := scheduler.NewLeaseManager()
	pool := testPool(t, store, leases, nil)
	first := pool.Select("qoder", "intl", "m", "session-42")
	pool.Release(first.AccountID)
	second := pool.Select("qoder", "intl", "m", "session-42")
	if first.AccountID != second.AccountID {
		t.Errorf("affinity drifted: %s -> %s", first.AccountID, second.AccountID)
	}
}

func TestPoolRateLimitFallback(t *testing.T) {
	store := newStore()
	store.add("a1", func(a *scheduler.Account) { a.RPM = 1 })
	store.add("a2", func(a *scheduler.Account) { a.RPM = 1 })
	pool := testPool(t, store, nil, nil)
	first := pool.Select("qoder", "intl", "m", "")
	pool.Release(first.AccountID)
	second := pool.Select("qoder", "intl", "m", "")
	if first.AccountID == second.AccountID {
		t.Errorf("no fallback: both picked %s", first.AccountID)
	}
}

func TestPoolAllRateLimited(t *testing.T) {
	store := newStore()
	store.add("a1", func(a *scheduler.Account) { a.RPM = 1 })
	pool := testPool(t, store, nil, nil)
	first := pool.Select("qoder", "intl", "m", "")
	pool.Release(first.AccountID)
	second := pool.Select("qoder", "intl", "m", "")
	if second.AccountID != "" || second.Reason != "all_rate_limited" {
		t.Errorf("second = %+v", second)
	}
}

func TestPoolAllInflight(t *testing.T) {
	store := newStore()
	store.add("a1", func(a *scheduler.Account) { a.MaxInflight = 1 })
	pool := testPool(t, store, nil, nil)
	first := pool.Select("qoder", "intl", "m", "")
	if first.AccountID != "a1" {
		t.Fatalf("first = %+v", first)
	}
	second := pool.Select("qoder", "intl", "m", "")
	if second.AccountID != "" || second.Reason != "all_inflight" {
		t.Errorf("second = %+v", second)
	}
}
