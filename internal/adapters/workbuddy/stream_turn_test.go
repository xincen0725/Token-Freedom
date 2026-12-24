// Package workbuddy — P8 stream-orchestration tests. The rotation, no-replay
// after the first event, slot ceiling and spent-model cases port
// test_workbuddy_rotation.py lines 120-205; the capacity, affinity and
// pinning cases cover stream() lines 3081-3247.
package workbuddy_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
)

func streamAccount(uid string, now float64) workbuddy.AccountFields {
	return workbuddy.AccountFields{
		UID: uid, Domain: "www.workbuddy.ai", Realm: "intl", AccessToken: "tok",
		ExpiresAt: now + 3600, Enabled: true, ModelQuota: map[string]map[string]any{},
	}
}

func streamOpts(now float64, sessionKey string) workbuddy.StreamOptions {
	return workbuddy.StreamOptions{
		Platform: "workbuddy", Realm: "intl", SessionKey: sessionKey,
		AffinityKey: sessionKey, Model: "deepseek-v4.1-flash",
		Now: func() float64 { return now },
	}
}

func TestStreamRotatesOnARetryableFailure(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	seen := []string{}
	opts := streamOpts(now, "conv-1")
	opts.Picker = workbuddy.NewPicker()
	var got []contracts.CanonicalEvent
	emit := func(event contracts.CanonicalEvent) error {
		got = append(got, event)
		return nil
	}
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		seen = append(seen, account.UID)
		if account.UID == "a" {
			decision := classify.DecisionForCode("model_daily_limit")
			return false, &workbuddy.StreamFailure{Code: "model_daily_limit", Message: "429", Decision: decision}
		}
		text := "ok"
		_ = emit(contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text})
		return true, nil
	}
	if err := workbuddy.RunTurn(accounts, opts, attempt, emit); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	texts := []string{}
	for _, event := range got {
		if event.Type == contracts.EventTypeTextDelta && event.Delta != nil {
			texts = append(texts, *event.Delta)
		}
	}
	if len(texts) != 1 || texts[0] != "ok" {
		t.Fatalf("texts = %v, want [ok]", texts)
	}
	if len(seen) != 2 {
		t.Fatalf("seen = %v, want the first account failed then the second served", seen)
	}
}

func TestStreamSkipsAnAccountWhoseModelIsSpent(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	accounts[0].ModelQuota["deepseek-v4.1-flash"] = map[string]any{
		"percent": 100.0, "reset_at": now + 3600,
	}
	seen := []string{}
	opts := streamOpts(now, "")
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		seen = append(seen, account.UID)
		text := "ok"
		_ = emit(contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text})
		return true, nil
	}
	if err := workbuddy.RunTurn(accounts, opts, attempt, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(seen) != 1 || seen[0] != "b" {
		t.Fatalf("seen = %v, want [b]", seen)
	}
}

func TestStreamDoesNotRotateAfterTheFirstEvent(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	seen := []string{}
	opts := streamOpts(now, "conv-1")
	opts.Picker = workbuddy.NewPicker()
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		seen = append(seen, account.UID)
		text := "partial"
		_ = emit(contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text})
		decision := classify.DecisionForCode("model_daily_limit")
		return true, &workbuddy.StreamFailure{Code: "model_daily_limit", Message: "429", Decision: decision}
	}
	err := workbuddy.RunTurn(accounts, opts, attempt, nil)
	if err == nil {
		t.Fatal("the failure after the first event was swallowed")
	}
	if len(seen) != 1 {
		t.Fatalf("seen = %v, want exactly one attempt", seen)
	}
	var failure *workbuddy.StreamFailure
	if !errors.As(err, &failure) {
		t.Fatalf("err = %T, want *StreamFailure", err)
	}
}

func TestSlotCeilingRefusesASecondTurn(t *testing.T) {
	now := 1_800_000_000.0
	account := streamAccount("a", now)
	table := workbuddy.NewSlotTable(1)
	clock := func() float64 { return now }
	held1, ok1 := table.Acquire(&account, 0.01, nil, clock)
	held2, ok2 := table.Acquire(&account, 0.01, nil, clock)
	table.Release(account.UID)
	held3, ok3 := table.Acquire(&account, 0.01, nil, clock)
	table.Release(account.UID)
	if !(held1 == true && ok1 == true) {
		t.Fatalf("first acquire = %v/%v, want true/true", held1, ok1)
	}
	if ok2 != false {
		t.Fatalf("second acquire = %v/%v, want false", held2, ok2)
	}
	if !(held3 == true && ok3 == true) {
		t.Fatalf("third acquire = %v/%v, want true/true", held3, ok3)
	}
}

// Every slot held is pool_busy (429, retry_after 5), not no_capacity (503).
func TestEverySlotHeldIsPoolBusy(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now)}
	table := workbuddy.NewSlotTable(1)
	// Hold the only slot for account a.
	holder := accounts[0]
	if _, ok := table.Acquire(&holder, 0.01, nil, func() float64 { return now }); !ok {
		t.Fatal("failed to hold the slot for the test setup")
	}
	opts := streamOpts(now, "")
	opts.SlotTable = table
	attempted := false
	err := workbuddy.RunTurn(accounts, opts, func(*workbuddy.AccountFields, func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		attempted = true
		return true, nil
	}, nil)
	if attempted {
		t.Fatal("an attempt ran on a full account")
	}
	var busy *workbuddy.ErrPoolBusy
	if !errors.As(err, &busy) {
		t.Fatalf("err = %v (%T), want *ErrPoolBusy", err, err)
	}
	if busy.RetryAfter != 5.0 {
		t.Fatalf("retry_after = %v, want 5", busy.RetryAfter)
	}
	if !strings.Contains(busy.Message, "workbuddy") {
		t.Fatalf("message = %q", busy.Message)
	}
}

// An empty pool says so; a pool where every ready account spent the model
// says which model and when it clears.
func TestNoCapacityDistinguishesTheTwoCauses(t *testing.T) {
	now := 1_800_000_000.0
	opts := streamOpts(now, "")
	// Empty pool: every account is disabled.
	disabled := streamAccount("a", now)
	disabled.DisabledReason = "banned: risk"
	disabled.Enabled = false
	err := workbuddy.RunTurn([]workbuddy.AccountFields{disabled}, opts, func(*workbuddy.AccountFields, func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		t.Fatal("an attempt ran with no usable account")
		return true, nil
	}, nil)
	var capacity *workbuddy.ErrNoCapacity
	if !errors.As(err, &capacity) {
		t.Fatalf("err = %v (%T), want *ErrNoCapacity", err, err)
	}
	if capacity.AllModelWalls {
		t.Fatal("empty pool reported as an all-model-wall")
	}
	if !strings.Contains(capacity.Message, "no ready workbuddy account") {
		t.Fatalf("message = %q", capacity.Message)
	}
	// All ready accounts spent the model: the model-wall variant with a time.
	spentA := streamAccount("a", now)
	spentA.ModelQuota["deepseek-v4.1-flash"] = map[string]any{"percent": 100.0, "reset_at": now + 1800}
	spentB := streamAccount("b", now)
	spentB.ModelQuota["deepseek-v4.1-flash"] = map[string]any{"percent": 100.0, "reset_at": now + 7200}
	err = workbuddy.RunTurn([]workbuddy.AccountFields{spentA, spentB}, opts, func(*workbuddy.AccountFields, func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		t.Fatal("an attempt ran with every model spent")
		return true, nil
	}, nil)
	capacity = nil
	if !errors.As(err, &capacity) {
		t.Fatalf("err = %v (%T), want *ErrNoCapacity", err, err)
	}
	if !capacity.AllModelWalls {
		t.Fatal("all-model-wall not flagged")
	}
	if capacity.ResetAt != now+1800 {
		t.Fatalf("reset_at = %v, want the earliest %v", capacity.ResetAt, now+1800)
	}
	if !strings.Contains(capacity.Message, "deepseek-v4.1-flash") || !strings.Contains(capacity.Message, "换一个模型") {
		t.Fatalf("message = %q", capacity.Message)
	}
}

// A pinned account never rotates and never falls through to another one.
func TestAPinnedAccountNeverRotates(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	pinned := accounts[0]
	opts := streamOpts(now, "conv-1")
	opts.Pinned = &pinned
	seen := []string{}
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		seen = append(seen, account.UID)
		decision := classify.DecisionForCode("model_daily_limit")
		return false, &workbuddy.StreamFailure{Code: "model_daily_limit", Message: "429", Decision: decision}
	}
	err := workbuddy.RunTurn(accounts, opts, attempt, nil)
	if err == nil {
		t.Fatal("a failure on a pinned account was swallowed")
	}
	if len(seen) != 1 || seen[0] != "a" {
		t.Fatalf("seen = %v, want only the pinned a", seen)
	}
}

// A served turn binds the conversation, so the next turn returns to the same
// account even after the cursor moved.
func TestAServedTurnBindsTheConversation(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	picker := workbuddy.NewPicker()
	opts := streamOpts(now, "conv-1")
	opts.Picker = picker
	served := []string{}
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		served = append(served, account.UID)
		return true, nil
	}
	for round := 0; round < 4; round++ {
		if err := workbuddy.RunTurn(accounts, opts, attempt, nil); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
	}
	if len(served) != 4 {
		t.Fatalf("served = %v", served)
	}
	for _, uid := range served[1:] {
		if uid != served[0] {
			t.Fatalf("served = %v, want every turn after the first on %s", served, served[0])
		}
	}
}

// A retryable failure on the first account cools it (via the classifier's
// decision) so the failed account does not stay first in line.
func TestARetryableFailureCoolsTheFailedAccount(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	picker := workbuddy.NewPicker()
	opts := streamOpts(now, "conv-1")
	opts.Picker = picker
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		if account.UID == "a" {
			decision := classify.DecisionForCode("upstream_error")
			return false, &workbuddy.StreamFailure{Code: "upstream_error", Message: "502 bad", Decision: decision}
		}
		return true, nil
	}
	if err := workbuddy.RunTurn(accounts, opts, attempt, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if accounts[0].CooldownUntil <= now {
		t.Fatalf("account a cooldown = %v, want a cooldown past %v", accounts[0].CooldownUntil, now)
	}
	if accounts[1].CooldownUntil != 0 {
		t.Fatalf("account b cooldown = %v, want 0", accounts[1].CooldownUntil)
	}
}

// A retryable failure that is never followed by a success returns the last
// failure, not pool_busy.
func TestAllCandidatesFailingReturnsTheLastFailure(t *testing.T) {
	now := 1_800_000_000.0
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	opts := streamOpts(now, "")
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		decision := classify.DecisionForCode("upstream_error")
		return false, &workbuddy.StreamFailure{Code: "upstream_error", Message: "502 " + account.UID, Decision: decision}
	}
	err := workbuddy.RunTurn(accounts, opts, attempt, nil)
	var failure *workbuddy.StreamFailure
	if !errors.As(err, &failure) {
		t.Fatalf("err = %v (%T), want *StreamFailure", err, err)
	}
	if failure.Code != "upstream_error" {
		t.Fatalf("code = %q", failure.Code)
	}
}

// stubLimits is the guard table's read surface with fixed numbers.
type stubLimits struct {
	reserve   int
	threshold int
	precheck  bool
	minEst    int
	stale     int
}

func (s stubLimits) ReserveCredits(string) int      { return s.reserve }
func (s stubLimits) NewSessionThreshold(string) int { return s.threshold }
func (s stubLimits) PrecheckEnabled(string) bool    { return s.precheck }
func (s stubLimits) MinEstimateCredits(string) int  { return s.minEst }
func (s stubLimits) BalanceStaleHours(string) int   { return s.stale }

// A free model skips the precheck hold; a paid model holds and releases the
// estimate around the attempt.
func TestPrecheckHoldsAndReleasesTheEstimate(t *testing.T) {
	now := 1_800_000_000.0
	account := streamAccount("a", now)
	account.QuotaKnown = true
	account.QuotaRemaining = 1000
	held := &workbuddy.HeldCredits{}
	opts := streamOpts(now, "")
	opts.Held = held
	opts.Free = false
	opts.Estimate = func() float64 { return 12.5 }
	opts.Limits = stubLimits{reserve: 30, precheck: true}
	observed := 0.0
	attempt := func(a *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		observed = held.Held(a.UID)
		return true, nil
	}
	if err := workbuddy.RunTurn([]workbuddy.AccountFields{account}, opts, attempt, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if observed != 12.5 {
		t.Fatalf("held during attempt = %v, want 12.5", observed)
	}
	if held.Held("a") != 0 {
		t.Fatalf("held after the turn = %v, want 0", held.Held("a"))
	}
	// Free model: no hold at all.
	observed = -1
	opts.Free = true
	if err := workbuddy.RunTurn([]workbuddy.AccountFields{account}, opts, attempt, nil); err != nil {
		t.Fatalf("free RunTurn: %v", err)
	}
	if observed != 0 {
		t.Fatalf("free model held = %v, want 0", observed)
	}
}

// The concurrency table survives across turns when the caller passes it.
func TestTheSlotTableSurvivesAcrossTurns(t *testing.T) {
	now := 1_800_000_000.0
	account := streamAccount("a", now)
	table := workbuddy.NewSlotTable(1)
	clock := func() float64 { return now }
	if _, ok := table.Acquire(&account, 0.01, nil, clock); !ok {
		t.Fatal("first acquire failed")
	}
	// A second turn sees the same table: a full slot refuses.
	if ok, _ := table.Acquire(&account, 0.01, nil, clock); ok {
		t.Fatal("the second acquire succeeded on a full table")
	}
	table.Release(account.UID)
	// After the release, the same table admits again.
	if _, ok := table.Acquire(&account, 0.01, nil, clock); !ok {
		t.Fatal("the acquire after release failed")
	}
}

// The daily guard reads today's spend from the ledger: an account that has
// already burned its daily token cap is skipped, and the counters land on the
// caller's account table.
func TestTheDailyRollupFeedsTheGuards(t *testing.T) {
	now := 1_800_000_000.0
	dir := filepath.Join(t.TempDir(), "usage")
	loc := time.FixedZone("CST", 8*3600)
	writeUsage(t, dir, []map[string]any{
		{"at": now - 10, "platform": "workbuddy", "account": "a", "total_tokens": 2_000_000, "credit": 30.0},
		{"at": now - 10, "platform": "workbuddy", "account": "b", "total_tokens": 10, "credit": 0.1},
	})
	accounts := []workbuddy.AccountFields{streamAccount("a", now), streamAccount("b", now)}
	opts := streamOpts(now, "")
	opts.Location = loc
	opts.Rollup = workbuddy.NewDayRollupCache(dir, "workbuddy")
	opts.TokenLimit = 1_000_000
	seen := []string{}
	attempt := func(account *workbuddy.AccountFields, emit func(contracts.CanonicalEvent) error) (bool, *workbuddy.StreamFailure) {
		seen = append(seen, account.UID)
		return true, nil
	}
	if err := workbuddy.RunTurn(accounts, opts, attempt, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(seen) != 1 || seen[0] != "b" {
		t.Fatalf("served by %v, want only b (a over its daily token cap)", seen)
	}
	if accounts[0].DayTokens != 2_000_000 || accounts[0].DayCredits != 30.0 {
		t.Fatalf("a day counters = %d / %v", accounts[0].DayTokens, accounts[0].DayCredits)
	}
	if accounts[1].DayTokens != 10 {
		t.Fatalf("b day counters = %d", accounts[1].DayTokens)
	}
}
