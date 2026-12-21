package workbuddy_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func guardAccount(overrides func(*workbuddy.AccountFace)) workbuddy.AccountFace {
	now := float64(time.Now().UnixNano()) / 1e9
	account := workbuddy.AccountFace{
		UID:         "acct",
		Enabled:     true,
		AccessToken: "tok",
		Domain:      "www.workbuddy.ai",
		ExpiresAt:   now + 3600,
	}
	if overrides != nil {
		overrides(&account)
	}
	return account
}

// Legacy test_credit_blocks_stale_balance_blocks_paid_dispatch.
func TestCreditBlocksStaleBalanceBlocksPaidDispatch(t *testing.T) {
	account := guardAccount(func(a *workbuddy.AccountFace) {
		a.BalanceStaleHours = 6
		a.QuotaCheckedAt = 0
		a.QuotaKnown = true
		a.QuotaRemaining = 500
	})
	if blocked := workbuddy.CreditBlocks(account, false, true, 1.0, 0); !strings.Contains(blocked, "过期") {
		t.Errorf("stale balance must block: %q", blocked)
	}
	account.QuotaCheckedAt = float64(time.Now().UnixNano()) / 1e9
	if blocked := workbuddy.CreditBlocks(account, false, true, 1.0, 0); blocked != "" {
		t.Errorf("fresh balance must go: %q", blocked)
	}
	// A free model spends nothing, so no credit rule applies to it.
	account.QuotaCheckedAt = 0
	if blocked := workbuddy.CreditBlocks(account, true, false, 1.0, 0); blocked != "" {
		t.Errorf("free models bypass all credit rules: %q", blocked)
	}
}

// Legacy test_credit_blocks_new_session_threshold_only_keeps_bound_sessions.
func TestCreditBlocksNewSessionThresholdOnlyKeepsBoundSessions(t *testing.T) {
	account := guardAccount(func(a *workbuddy.AccountFace) {
		a.QuotaRemaining = 20
		a.QuotaKnown = true
		a.NewSessionThreshold = 30
	})
	if blocked := workbuddy.CreditBlocks(account, false, false, 0, 0); !strings.Contains(blocked, "新会话阈值") {
		t.Errorf("unbound must block: %q", blocked)
	}
	if blocked := workbuddy.CreditBlocks(account, false, true, 0, 0); blocked != "" {
		t.Errorf("bound sessions continue: %q", blocked)
	}
	account.QuotaRemaining = 40
	if blocked := workbuddy.CreditBlocks(account, false, false, 0, 0); blocked != "" {
		t.Errorf("above threshold must go: %q", blocked)
	}
}

// Legacy test_credit_precheck_holds_and_releases_against_the_reserve.
func TestCreditPrecheckHoldsAndReleasesAgainstTheReserve(t *testing.T) {
	account := guardAccount(func(a *workbuddy.AccountFace) {
		a.QuotaRemaining = 100
		a.QuotaKnown = true
		a.ReserveCredits = 30
		a.Precheck = true
	})
	held := &workbuddy.HeldCredits{}
	// 100 - 60 = 40 still clears the 30 floor.
	if blocked := heldRun(account, held, false, 60); blocked != "" {
		t.Errorf("clears floor: %q", blocked)
	}
	// A concurrent turn holding 20 leaves 80 - 60 = 20, below the floor.
	held.Hold("acct", 20)
	if blocked := heldRun(account, held, false, 60); !strings.Contains(blocked, "保留积分") {
		t.Errorf("held must lower the available balance: %q", blocked)
	}
	held.Release("acct", 20)
	if held.Held("acct") != 0 {
		t.Errorf("release: %v", held.Held("acct"))
	}
	if blocked := heldRun(account, held, false, 60); blocked != "" {
		t.Errorf("released must clear again: %q", blocked)
	}
}

func heldRun(account workbuddy.AccountFace, held *workbuddy.HeldCredits, free bool, cost float64) string {
	return workbuddy.CreditBlocks(account, free, true, cost, held.Held(account.UID))
}

// Legacy test_estimate_credits_reads_the_ledger_and_falls_back_to_the_floor.
func TestEstimateCreditsReadsTheLedgerAndFallsBackToTheFloor(t *testing.T) {
	if got := workbuddy.EstimateCredits(nil, "workbuddy", "deepseek-v4.1-flash", 0, 0); got != 0 {
		t.Errorf("no samples: %v", got)
	}
	// min_estimate_credits = 7 is the floor when nothing is measured.
	if got := workbuddy.EstimateCredits(nil, "workbuddy", "deepseek-v4.1-flash", 0, 7); got != 7 {
		t.Errorf("floor: %v", got)
	}
	rows := []workbuddy.LedgerRow{
		{Platform: "workbuddy", Model: "deepseek-v4.1-flash", TotalTokens: 1000, Credit: 20},
	}
	// 20 credit / 1000 tokens * 4096 default output tokens = 81.92.
	got := workbuddy.EstimateCredits(rows, "workbuddy", "deepseek-v4.1-flash", 0, 0)
	if got < 81.9 || got > 82.0 {
		t.Errorf("ledger estimate: %v", got)
	}
	// A row for another platform must not feed this one's estimate.
	foreign := workbuddy.EstimateCredits(rows, "kiro", "deepseek-v4.1-flash", 0, 0)
	if foreign != 0 {
		t.Errorf("foreign rows must not leak: %v", foreign)
	}
}

// Legacy test_reserve_override_keeps_three_states_distinct:
// inherit / zero / own-number must survive a round trip. 0 collapsing
// into "unset" would silently fall back to the platform floor.
func TestReserveOverrideKeepsThreeStatesDistinct(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	store := workbuddy.NewReserveOverrideState(path)
	twelvePointFive := 12.5
	if err := store.Set("acct", &twelvePointFive); err != nil {
		t.Fatalf("set: %v", err)
	}
	if got := store.Get("acct"); got == nil || *got != 12.5 {
		t.Errorf("get: %v", got)
	}
	zero := 0.0
	if err := store.Set("acct", &zero); err != nil {
		t.Fatalf("zero: %v", err)
	}
	if got := store.Get("acct"); got == nil || *got != 0 {
		t.Errorf("explicit zero must stay zero: %v", got)
	}
	if err := store.Set("acct", nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if got := store.Get("acct"); got != nil {
		t.Errorf("inherit must be nil: %v", got)
	}
	// The three states survive a reload (new store bound to the same file).
	reloaded := workbuddy.NewReserveOverrideState(path)
	if got := reloaded.Get("acct"); got != nil {
		t.Errorf("reloaded inherit: %v", got)
	}
	own := 40.07
	_ = store.Set("acct", &own)
	reloadedAgain := workbuddy.NewReserveOverrideState(path)
	if got := reloadedAgain.Get("acct"); got == nil || *got != 40.07 {
		t.Errorf("fractional own floor must survive: %v", got)
	}
}

// Legacy test_reserve_override_rejects_negative: a negative floor means
// "keep spending after zero" — refuse it.
func TestReserveOverrideRejectsNegative(t *testing.T) {
	store := workbuddy.NewReserveOverrideState(filepath.Join(t.TempDir(), "state.json"))
	negative := -1.0
	if err := store.Set("acct", &negative); err == nil {
		t.Fatal("negative floor must be refused")
	}
	if got := store.Get("acct"); got != nil {
		t.Errorf("refused write must not persist: %v", got)
	}
}

// Legacy blocks_model: a credit floor protects the balance, and a free
// model drains nothing, so the floor must not apply to it. Token caps
// keep applying either way.
func TestBlocksModelFreePaidSplit(t *testing.T) {
	account := guardAccount(func(a *workbuddy.AccountFace) {
		a.ReserveCredits = 40
		a.QuotaKnown = true
		a.QuotaRemaining = 10
		a.DayTokens = 90
	})
	if blocked := account.BlocksModel(false, 100, 0); !strings.Contains(blocked, "保留积分") {
		t.Errorf("paid must hit the floor: %q", blocked)
	}
	if blocked := account.BlocksModel(true, 100, 0); blocked != "" {
		t.Errorf("free bypasses the credit floor: %q", blocked)
	}
	// Token caps apply to free models too.
	account.DayTokens = 100
	if blocked := account.BlocksModel(true, 100, 0); !strings.Contains(blocked, "token") {
		t.Errorf("free still burns the token cap: %q", blocked)
	}
}

// ready: expired and disabled accounts are shown by the panel but never
// serve.
func TestReadyMarksExpiredAndDisabledNotReady(t *testing.T) {
	good := guardAccount(nil)
	if !good.Ready() {
		t.Error("a fresh enabled account must be ready")
	}
	expired := guardAccount(func(a *workbuddy.AccountFace) { a.ExpiresAt = 1 })
	if expired.Ready() {
		t.Error("an expired account must not be ready")
	}
	disabled := guardAccount(func(a *workbuddy.AccountFace) { a.Enabled = false })
	if disabled.Ready() {
		t.Error("a disabled account must not be ready")
	}
	quotaEmpty := guardAccount(func(a *workbuddy.AccountFace) {
		a.QuotaKnown = true
		a.QuotaRemaining = 0
	})
	if quotaEmpty.Ready() {
		t.Error("a measured-empty balance parks the account")
	}
}
