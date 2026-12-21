package codearts_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
)

// Legacy test_a_dead_login_is_unauthorized / the STS renew mapper's own
// vocabulary: STS5.1806 means the token was already spent (IDE and
// gateway renewed at the same time), never a generic 502.
func TestRenewErrorVocabulary(t *testing.T) {
	failure := codearts.RenewError(400, `{"error_code":"STS5.1806","error_msg":"refresh token used"}`)
	if failure.Kind != "unauthorized" {
		t.Fatalf("kind: %s", failure.Kind)
	}
	if !strings.Contains(failure.Message, "重新登录") {
		t.Errorf("message: %s", failure.Message)
	}
	// APIG. prefix is a signature complaint, named as such.
	sig := codearts.RenewError(400, `{"error_code":"APIG.0301","error_msg":"bad sig"}`)
	if sig.Kind != "unauthorized" || !strings.Contains(sig.Message, "签名校验失败") {
		t.Errorf("sig: %+v", sig)
	}
	// Anything else stays an upstream failure.
	other := codearts.RenewError(500, `{"error_code":"OTHER","error_msg":"boom"}`)
	if other.Kind != "upstream" {
		t.Errorf("other: %+v", other)
	}
}

// Legacy test_the_business_code_wins_over_the_http_status: business
// failures arrive as HTTP 200 with an error_code; the last dot segment
// is the real status.
func TestTheBusinessCodeWinsOverTheHTTPStatus(t *testing.T) {
	failure := codearts.ClassifyError(200, map[string]any{"error_code": "InferHub.002002009.404"})
	if failure.Kind != "invalid_request" {
		t.Fatalf("kind: %s (%s)", failure.Kind, failure.Message)
	}
}

// Legacy test_an_unknown_body_falls_back_to_the_status.
func TestAnUnknownBodyFallsBackToTheStatus(t *testing.T) {
	failure := codearts.ClassifyError(503, nil)
	if failure.Kind != "upstream" || !strings.Contains(failure.Message, "上游故障") {
		t.Errorf("fallback: %+v", failure)
	}
}

// TM.00001041 is a busy seat, transient — the account is fine.
func TestABusyPoolIsAPoolErrorWithARetryHint(t *testing.T) {
	failure := codearts.ClassifyError(200, map[string]any{
		"error_code": "TM.00001041", "error_msg": "sessions full",
	})
	if failure.Kind != "pool_busy" {
		t.Fatalf("kind: %s", failure.Kind)
	}
	if failure.RetryAfter != 5.0 {
		t.Errorf("retry: %v", failure.RetryAfter)
	}
}

// APIG.0101 means the endpoint was unpublished, not a permission
// problem: swapping accounts changes nothing.
func TestAPIG0101IsEndpointRemovedNotPermission(t *testing.T) {
	failure := codearts.ClassifyError(200, map[string]any{
		"error_code": "APIG.0101", "error_msg": "api offline",
	})
	if failure.Kind != "invalid_request" || !strings.Contains(failure.Message, "已下线") {
		t.Errorf("APIG.0101: %+v", failure)
	}
}

// Legacy test_an_account_needs_a_refresh_token_and_a_dpop_key_to_serve
// and test_a_missing_expiry_counts_as_expired.
func TestAccountStateMachine(t *testing.T) {
	now := float64(time.Now().UnixNano()) / 1e9
	// Missing expiry counts as expired.
	bare := &codearts.Account{AccessKey: "ak", SecretKey: "sk", SecurityToken: "st"}
	if !bare.Expired() {
		t.Error("missing expiry must count as expired")
	}
	// No token, no DPoP, no serve.
	if bare.Renewable() || bare.CanServe() {
		t.Error("credential-less account must not serve")
	}
	// Full account inside the margin renews, outside serves.
	full := &codearts.Account{
		AccessKey: "ak", SecretKey: "sk", SecurityToken: "st",
		ExpiresAt: now + 60, RefreshToken: "rt", HasDpop: true, Enabled: true,
	}
	if !full.Expired() {
		t.Error("60 s left is inside the 300 s margin")
	}
	if !full.Renewable() || !full.CanServe() {
		t.Error("renewable account must be pickable")
	}
	// A revoked verdict blocks renewal even with a live-looking token.
	revoked := &codearts.Account{
		AccessKey: "ak", SecretKey: "sk", SecurityToken: "st",
		ExpiresAt: now + 4000, RefreshToken: "rt", HasDpop: true, Enabled: true,
		RefreshRevoked: true,
	}
	if revoked.Renewable() {
		t.Error("a recorded revocation must block renewal")
	}
}

// Legacy test_the_pool_rotates_instead_of_always_serving_the_first and
// test_a_disabled_account_is_skipped.
func TestPoolRotatesAndSkipsDisabled(t *testing.T) {
	pool := &codearts.Pool{Accounts: []*codearts.Account{
		{AccountID: "a", RefreshToken: "rt", HasDpop: true, Enabled: true},
		{AccountID: "b", RefreshToken: "rt", HasDpop: true, Enabled: true},
		{AccountID: "off", RefreshToken: "rt", HasDpop: true, Enabled: false},
	}}
	first, _ := pool.Pick(nil)
	second, _ := pool.Pick(nil)
	third, _ := pool.Pick(nil)
	if first.AccountID != "a" || second.AccountID != "b" || third.AccountID != "a" {
		t.Errorf("rotation: %s %s %s", first.AccountID, second.AccountID, third.AccountID)
	}
	// A quota-blocked account is never picked while a sibling sits idle.
	pool2 := &codearts.Pool{Accounts: []*codearts.Account{
		{AccountID: "blocked", RefreshToken: "rt", HasDpop: true, Enabled: true},
		{AccountID: "free", RefreshToken: "rt", HasDpop: true, Enabled: true},
	}}
	picked, _ := pool2.Pick(func(accountID string) bool { return accountID == "blocked" })
	if picked.AccountID != "free" {
		t.Errorf("blocked pick: %s", picked.AccountID)
	}
}

// Legacy test_an_account_that_cannot_renew_is_not_picked.
func TestAnAccountThatCannotRenewIsNotPicked(t *testing.T) {
	pool := &codearts.Pool{Accounts: []*codearts.Account{
		{AccountID: "dead", RefreshToken: "", Enabled: true},
	}}
	_, err := pool.Pick(nil)
	if err == nil || !strings.Contains(err.Error(), "没有可用的 CodeArts 账号") {
		t.Errorf("dead pool: %v", err)
	}
}

// Legacy test_the_session_id_is_stable_per_credential: derived, never
// random — a random id exhausts the seat budget.
func TestTheSessionIDIsStablePerCredential(t *testing.T) {
	account := &codearts.Account{AccessKey: "access-key-1"}
	first := codearts.SessionIDFor(*account)
	second := codearts.SessionIDFor(*account)
	if first != second {
		t.Errorf("unstable: %s vs %s", first, second)
	}
	if len(first) != 4+24 {
		t.Errorf("shape: %s", first)
	}
}

// Legacy test_each_account_gets_its_own_seat_budget.
func TestEachAccountGetsItsOwnSeatBudget(t *testing.T) {
	seats := codearts.NewSeats()
	seatA := seats.For("a")
	seatB := seats.For("b")
	if seatA == seatB {
		t.Fatal("seats must be per account")
	}
	// MaxSessions takes, the next is refused.
	for index := 0; index < codearts.MaxSessions; index++ {
		if !seatA.Take() {
			t.Fatalf("take %d refused", index)
		}
	}
	if seatA.Take() {
		t.Error("budget overrun")
	}
	seatA.Release()
	if !seatA.Take() {
		t.Error("release must refund the seat")
	}
}

// Legacy test_the_renewal_lock_is_per_account: two turns both see an
// expired credential; the second re-checks under the lock instead of
// replaying the rotated token.
func TestTheRenewalLockIsPerAccount(t *testing.T) {
	now := float64(time.Now().UnixNano()) / 1e9
	account := &codearts.Account{
		AccessKey: "ak", SecretKey: "sk", SecurityToken: "st",
		ExpiresAt: now + 1, RefreshToken: "rt", HasDpop: true, Enabled: true,
	}
	lock := codearts.NewLock()
	calls := 0
	renew := func(*codearts.Account) error {
		calls++
		account.ExpiresAt = now + 4000
		return nil
	}
	first := codearts.EnsureFresh(account, lock, renew)
	second := codearts.EnsureFresh(account, lock, renew)
	if !first.Renewed {
		t.Error("first must renew")
	}
	if second.Renewed {
		t.Error("second must re-check and do nothing")
	}
	if calls != 1 {
		t.Errorf("calls: %d", calls)
	}
}
