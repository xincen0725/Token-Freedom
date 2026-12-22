// Package workbuddy — P8 picker tests. The rotation, stickiness, cooldown,
// ban-filter and expiring-layer cases port test_workbuddy_rotation.py and
// the account-limits candidates cases; the guards push cases port
// test_workbuddy_native.py lines 1266-1313.
package workbuddy_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/guards"
)

func pickerAccount(uid string, now float64) workbuddy.AccountFields {
	return workbuddy.AccountFields{
		UID: uid, Domain: "www.workbuddy.ai", Realm: "intl", AccessToken: "tok",
		ExpiresAt: now + 3600, Enabled: true, ModelQuota: map[string]map[string]any{},
	}
}

func opts() workbuddy.CandidateOptions {
	return workbuddy.CandidateOptions{Platform: "workbuddy", Realm: "intl", Model: "deepseek-v4.1-flash"}
}

// Candidates rotate without a session key: repeating the call walks the
// accounts instead of always starting on accounts[0].
func TestCandidatesRotateWithoutASessionKey(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	accounts := []workbuddy.AccountFields{
		pickerAccount("a", now), pickerAccount("b", now),
	}
	picked := map[string]int{}
	for range 4 {
		first := picker.Pick(accounts, opts(), now)
		picked[first.UID]++
	}
	if picked["a"] != 2 || picked["b"] != 2 {
		t.Fatalf("picked = %v, want two each", picked)
	}
}

// The bare Candidates call, called repeatedly on one picker, rotates a,b,a,b.
func TestTheCandidateOrderRotatesLikeACursor(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	accounts := []workbuddy.AccountFields{
		pickerAccount("a", now), pickerAccount("b", now),
	}
	firsts := []string{}
	for range 4 {
		candidates := picker.Candidates(accounts, opts(), now)
		firsts = append(firsts, candidates[0].UID)
	}
	want := []string{"a", "b", "a", "b"}
	for index := range want {
		if firsts[index] != want[index] {
			t.Fatalf("firsts = %v, want %v", firsts, want)
		}
	}
}

// A session key keeps the conversation on one account.
func TestCandidatesAreStickyWithASessionKey(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	accounts := []workbuddy.AccountFields{
		pickerAccount("a", now), pickerAccount("b", now),
	}
	o := opts()
	o.SessionKey = "conv-1"
	picked := map[string]bool{}
	for range 5 {
		candidates := picker.Candidates(accounts, o, now)
		picked[candidates[0].UID] = true
	}
	if len(picked) != 1 {
		t.Fatalf("picked = %v, want one account for a sticky session", picked)
	}
}

// A bound account is preferred over the hash seat.
func TestABoundAccountOutranksTheSeat(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	accounts := []workbuddy.AccountFields{
		pickerAccount("a", now), pickerAccount("b", now),
	}
	o := opts()
	o.SessionKey = "conv-1"
	// First turn has no binding: the seat picks one.
	first := picker.Candidates(accounts, o, now)[0].UID
	// Bind the OTHER account; the next pick must move to it.
	other := "a"
	if first == "a" {
		other = "b"
	}
	picker.BindSession("workbuddy", "intl", "conv-1", other)
	next := picker.Candidates(accounts, o, now)
	if next[0].UID != other {
		t.Fatalf("next first = %s, want the bound %s", next[0].UID, other)
	}
	// The bound account is followed by the rest, and the total is complete.
	if len(next) != 2 {
		t.Fatalf("candidates = %d, want 2", len(next))
	}
}

// A cooling account is out of the pool.
func TestCooldownTakesAnAccountOutOfThePool(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	cooling := pickerAccount("a", now)
	cooling.CooldownUntil = now + 60
	accounts := []workbuddy.AccountFields{cooling, pickerAccount("b", now)}
	o := opts()
	o.SessionKey = "conv-1"
	for range 4 {
		picked := picker.Candidates(accounts, o, now)
		for _, account := range picked {
			if account.UID == "a" {
				t.Fatal("the cooling account stayed in the pool")
			}
		}
		if picked[0].UID != "b" {
			t.Fatalf("picked = %s, want b", picked[0].UID)
		}
	}
}

// A banned (disabled_reason) account is out of the pool.
func TestABanRemovesTheAccountFromThePool(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	banned := pickerAccount("a", now)
	banned.DisabledReason = "banned: risk"
	accounts := []workbuddy.AccountFields{banned, pickerAccount("b", now)}
	candidates := picker.Candidates(accounts, opts(), now)
	if len(candidates) != 1 || candidates[0].UID != "b" {
		t.Fatalf("candidates = %+v", candidates)
	}
}

// An account whose model is spent is skipped (the selection call passes the
// model so the per-model filter sees it).
func TestAnAccountWhoseModelIsSpentIsSkipped(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	spent := pickerAccount("a", now)
	spent.ModelQuota["deepseek-v4.1-flash"] = map[string]any{
		"percent": 100.0, "reset_at": now + 3600,
	}
	accounts := []workbuddy.AccountFields{spent, pickerAccount("b", now)}
	candidates := picker.Candidates(accounts, opts(), now)
	if len(candidates) != 1 || candidates[0].UID != "b" {
		t.Fatalf("candidates = %+v", candidates)
	}
	// Another model is not affected.
	o := opts()
	o.Model = "glm-5.3"
	if got := picker.Candidates(accounts, o, now); len(got) != 2 {
		t.Fatalf("other model candidates = %d, want 2", len(got))
	}
}

// The exclude set removes accounts from the candidate list.
func TestTheExcludeSetRemovesAccounts(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	accounts := []workbuddy.AccountFields{pickerAccount("a", now), pickerAccount("b", now)}
	o := opts()
	o.Exclude = map[string]bool{"a": true}
	candidates := picker.Candidates(accounts, o, now)
	if len(candidates) != 1 || candidates[0].UID != "b" {
		t.Fatalf("candidates = %+v", candidates)
	}
}

// ApplyGuards pushes the four credit keys and honours the per-account
// override with 0 meaning "drain this one".
func TestApplyGuardsPushesTheFourCreditKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.json")
	store := guards.NewAccountLimits(path)
	store.Update(map[string]guards.LimitPatch{
		"reserve_credits":       {HasGlobal: true, Global: intPtrP(40)},
		"new_session_threshold": {HasGlobal: true, Global: intPtrP(80)},
		"precheck_enabled":      {HasGlobal: true, Global: intPtrP(1)},
		"min_estimate_credits":  {HasGlobal: true, Global: intPtrP(5)},
		"balance_stale_hours":   {HasGlobal: true, Global: intPtrP(6)},
	}, nil)
	account := workbuddy.AccountFields{UID: "a", ModelQuota: map[string]map[string]any{}}
	workbuddy.ApplyGuards(&account, store, "workbuddy")
	if account.ReserveCredits != 40 || account.NewSessionThreshold != 80 {
		t.Fatalf("guards = %v/%v", account.ReserveCredits, account.NewSessionThreshold)
	}
	if !account.Precheck || account.MinEstimateCredits != 5 || account.BalanceStaleHours != 6 {
		t.Fatalf("guards = %v/%v/%v", account.Precheck, account.MinEstimateCredits, account.BalanceStaleHours)
	}
	// A per-account override wins; 0 is a real instruction.
	zero := 0.0
	account.ReserveCreditsOverride = &zero
	workbuddy.ApplyGuards(&account, store, "workbuddy")
	if account.ReserveCredits != 0 {
		t.Fatalf("reserve = %v, want the explicit 0", account.ReserveCredits)
	}
	// nil limits resets everything to zero.
	workbuddy.ApplyGuards(&account, nil, "workbuddy")
	if account.ReserveCredits != 0 || account.NewSessionThreshold != 0 || account.Precheck {
		t.Fatalf("nil limits left guards: %+v", account)
	}
}

// Candidates skip accounts blocked by credit rules; a free model skips them.
func TestCandidatesSkipAccountsBlockedByCreditRules(t *testing.T) {
	now := float64(time.Now().Unix())
	picker := workbuddy.NewPicker()
	account := pickerAccount("a", now)
	account.QuotaRemaining = 20.0
	account.QuotaKnown = true
	account.ReserveCredits = 0
	account.NewSessionThreshold = 30
	accounts := []workbuddy.AccountFields{account}
	// A paid model: the new-session threshold blocks the unknown/new session.
	paid := opts()
	paid.Model = "hy3"
	paid.Free = false
	if got := picker.Candidates(accounts, paid, now); len(got) != 0 {
		t.Fatalf("paid candidates = %+v, want none", got)
	}
	// A free model: the credit rules do not apply.
	free := opts()
	free.Model = "deepseek-v4.1-flash"
	free.Free = true
	if got := picker.Candidates(accounts, free, now); len(got) != 1 {
		t.Fatalf("free candidates = %+v, want the account", got)
	}
}

// The expiring layer reorders new picks when the window is on, and is
// identity when it is off. The rotation cursor still advances after the
// reorder, so the weighted account leads the first call and the pool keeps
// spreading on later calls.
func TestTheExpiringLayerReordersCandidates(t *testing.T) {
	now := float64(time.Now().Unix())
	plain := pickerAccount("plain", now)
	near := pickerAccount("near", now)
	near.CreditPacks = []workbuddy.CreditPack{{ExpireAt: now + 3600, Remain: 100, Status: 0}}
	accounts := []workbuddy.AccountFields{plain, near}
	// Window off (default): identity order, so the cursor starts on plain.
	offPicker := workbuddy.NewPicker()
	off := opts()
	if got := offPicker.Candidates(accounts, off, now); got[0].UID != "plain" {
		t.Fatalf("window off: candidates[0] = %s, want plain (identity order)", got[0].UID)
	}
	// Window on: the near-expiry account leads before the cursor rotates.
	onPicker := workbuddy.NewPicker()
	on := opts()
	on.WindowDays = 1
	on.ShareCapPercent = 0
	if got := onPicker.Candidates(accounts, on, now); got[0].UID != "near" {
		t.Fatalf("window on: candidates[0] = %s, want near", got[0].UID)
	}
	// The cursor still spreads afterwards: the next call starts on the
	// account at the next seat, not always near.
	seen := map[string]int{}
	for range 2 {
		got := onPicker.Candidates(accounts, on, now)
		seen[got[0].UID]++
	}
	if seen["near"] == 0 || seen["plain"] == 0 {
		t.Fatalf("firsts = %v, want both accounts to lead", seen)
	}
}

func intPtrP(value int) *int { return &value }
