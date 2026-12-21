package codearts_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/codearts"
)

// TestLedgerBody is the recorded statistics/plugin response:
// metrics placeholders are hidden rows; the trial package is token
// denominated.
func testLedgerBody() map[string]any {
	return map[string]any{
		"metrics": []any{
			map[string]any{
				"name":                 "usageTokenChatMessages",
				"usage_token_num":      7582,
				"package_token_amount": 5000000,
				"show":                 true,
			},
			map[string]any{
				"name":                 "hiddenRow",
				"usage_token_num":      -1,
				"package_token_amount": 0,
				"show":                 false,
			},
		},
		"start_date": "2026-12-03",
		"end_date":   "2027-01-04",
		"package": map[string]any{
			"spec_code":         "codearts.agent.trial",
			"package_name_cn":   "体验版",
			"status":            "normal",
			"is_token_package":  true,
			"is_credit_package": false,
		},
	}
}

// Hidden rows carry value: -1 as a placeholder; reading them turns a
// 5 M package into a negative balance.
func TestAHiddenMetricNeverEntersTheArithmetic(t *testing.T) {
	result := codearts.ShapeQuota(testLedgerBody())
	if result.Remaining == nil || *result.Remaining <= 0 {
		t.Fatalf("remaining: %v", result.Remaining)
	}
	if result.Used == nil || *result.Used != 7582 {
		t.Errorf("used: %v", result.Used)
	}
}

// Paid packages read the credit column, never assumed.
func TestACreditPackageReadsTheCreditColumn(t *testing.T) {
	result := codearts.ShapeQuota(map[string]any{
		"metrics": []any{
			map[string]any{
				"name":                  "usageTokenChatMessages",
				"usage_token_num":       300,
				"package_credit_amount": 1000,
				"package_token_amount":  0,
				"show":                  true,
			},
		},
		"package": map[string]any{"spec_code": "paid", "is_credit_package": true},
	})
	if result.Unit != "credit" || result.Total == nil || *result.Total != 1000 {
		t.Errorf("unit/total: %v %v", result.Unit, result.Total)
	}
	if result.Used == nil || *result.Used != 300 || result.Remaining == nil || *result.Remaining != 700 {
		t.Errorf("used/remaining: %v %v", result.Used, result.Remaining)
	}
}

// No total is "unknown", not "exhausted".
func TestAPackageWithoutATotalIsUnavailableNotZero(t *testing.T) {
	result := codearts.ShapeQuota(map[string]any{
		"metrics": []any{
			map[string]any{"name": "x", "show": true, "usage_token_num": 5},
		},
	})
	if !result.OK {
		t.Error("ok must be true for a parsable body")
	}
	if result.Available || result.Remaining != nil {
		t.Errorf("unavailable: %v %v", result.Available, result.Remaining)
	}
	if !strings.Contains(result.Reason, "未下发额度总量") {
		t.Errorf("reason: %s", result.Reason)
	}
}

// A date-only reset is taken at the end of that day, not midnight.
func TestADateOnlyResetIsTakenAtTheEndOfThatDay(t *testing.T) {
	stamp := codearts.ISODateToEpoch("2027-01-04")
	if stamp == nil {
		t.Fatal("stamp missing")
	}
	moment := time.Unix(int64(*stamp), 0).UTC()
	if moment.Format("2006-01-02") != "2027-01-04" || moment.Hour() != 23 {
		t.Errorf("moment: %v", moment)
	}
}

// Unparseable dates are unknown, never a crash.
func TestAnUnparseableDateIsUnknown(t *testing.T) {
	if codearts.ISODateToEpoch("") != nil || codearts.ISODateToEpoch(nil) != nil ||
		codearts.ISODateToEpoch("not-a-date") != nil {
		t.Error("garbage dates must be nil")
	}
}

// The console row is READY while the STS key is expired: an expired key
// is not a dead account, the refresh token renews it before the first
// byte. Only an account that cannot renew is genuinely broken.
func TestTheConsoleRowIsReadyWhileTheSTSKeyIsExpired(t *testing.T) {
	account := &codearts.Account{
		AccountID: "a", RefreshToken: "rt", HasDpop: true, Enabled: true,
	}
	if status := codearts.ConsoleStatus(account); status != "ready" {
		t.Errorf("status: %s", status)
	}
	detail := codearts.ConsoleDetail(account)
	if !strings.Contains(detail, "STS 已过期") {
		t.Errorf("detail: %s", detail)
	}
	// revoked -> error.
	revoked := &codearts.Account{
		AccountID: "b", RefreshToken: "rt", HasDpop: true, Enabled: true,
		RefreshRevoked: true,
	}
	if status := codearts.ConsoleStatus(revoked); status != "error" {
		t.Errorf("revoked status: %s", status)
	}
	if !strings.Contains(codearts.ConsoleDetail(revoked), "已被上游吊销") {
		t.Errorf("revoked detail: %s", codearts.ConsoleDetail(revoked))
	}
	// disabled beats everything.
	disabled := &codearts.Account{
		AccountID: "c", RefreshToken: "rt", HasDpop: true, Enabled: false,
	}
	if status := codearts.ConsoleStatus(disabled); status != "disabled" {
		t.Errorf("disabled status: %s", status)
	}
}

// The cached reading carries no internal stamp: read_at is bookkeeping
// and must not leak into the console payload.
func TestTheCachedReadingCarriesNoInternalStamp(t *testing.T) {
	shaped := codearts.ShapeQuota(testLedgerBody())
	// ShapeQuota has no read_at field at all: the cache stamp lives on
	// the account, never in the payload — a compile-time guarantee.
	if !shaped.OK || shaped.Plan != "codearts.agent.trial" {
		t.Error("shaping must succeed without a stamp")
	}
}

// The console row shows the cached package on first paint.
func TestTheConsoleRowShowsTheCachedPackage(t *testing.T) {
	account := &codearts.Account{
		AccountID: "a", RefreshToken: "rt", HasDpop: true, Enabled: true,
		ExpiresAt: float64(time.Now().UnixNano())/1e9 + 4000,
		Quota: map[string]any{
			"available": true,
			"remaining": float64(4992418),
			"total":     float64(5000000),
			"plan_name": "体验版",
			"unit":      "token",
		},
	}
	detail := codearts.ConsoleDetail(account)
	if !strings.Contains(detail, "体验版") || !strings.Contains(detail, "4992418") {
		t.Errorf("detail: %s", detail)
	}
}
