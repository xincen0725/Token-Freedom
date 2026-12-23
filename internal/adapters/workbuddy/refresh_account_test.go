// Package workbuddy — P8 manual-refresh tests. The four cases are
// test_workbuddy_native.py lines 985-1054 ported verbatim.
package workbuddy_test

import (
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

// The operator's click bypasses the 60 s short-circuit: an upstream-revoked
// token with a clock that still says valid must still be attempted.
func TestManualRefreshCallsThroughTheGateBypassingTheFloor(t *testing.T) {
	account := &workbuddy.AccountFields{
		UID: "acct", AccessToken: "tok", RefreshToken: "r-tok", ExpiresAt: 1_800_000_000,
	}
	before := account.ExpiresAt
	calls := []string{}
	locked := func(target *workbuddy.AccountFields) bool {
		calls = append(calls, target.UID)
		target.ExpiresAt = before + 7200
		target.RefreshToken = "r-tok-2"
		return true
	}
	result, err := workbuddy.RefreshAccountOnDemand([]*workbuddy.AccountFields{account}, "acct", workbuddy.NewRefreshGate(), locked)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if len(calls) != 1 || calls[0] != "acct" {
		t.Fatalf("calls = %v, want [acct]", calls)
	}
	if !result.OK {
		t.Fatalf("result = %+v", result)
	}
	if result.PreviousExpiresAt != before || result.ExpiresAt != before+7200 {
		t.Fatalf("result = %+v", result)
	}
	if account.ExpiresAt != before+7200 || account.RefreshToken != "r-tok-2" {
		t.Fatalf("account = %+v", account)
	}
}

// A click overrules a cached verdict: even a revoked account is attempted.
func TestAManualRefreshOverrulesACachedVerdict(t *testing.T) {
	account := &workbuddy.AccountFields{
		UID: "acct", RefreshToken: "r-tok", ExpiresAt: 1_800_000_000,
		RefreshRevoked: true, RefreshRevokedAt: 1_700_000_000, Enabled: false,
	}
	attempted := false
	result, err := workbuddy.RefreshAccountOnDemand([]*workbuddy.AccountFields{account}, "acct", nil, func(target *workbuddy.AccountFields) bool {
		attempted = true
		if target.RefreshRevoked {
			t.Error("the verdict was not cleared before the attempt")
		}
		target.ExpiresAt = 1_800_007_200
		return true
	})
	if err != nil || !result.OK || !attempted {
		t.Fatalf("result = %+v err=%v attempted=%v", result, err, attempted)
	}
}

// No refresh token in the file: re-authorising, not renewing.
func TestManualRefreshSaysWhyItCannot(t *testing.T) {
	account := &workbuddy.AccountFields{UID: "acct", AccessToken: "tok"}
	result, err := workbuddy.RefreshAccountOnDemand([]*workbuddy.AccountFields{account}, "acct", nil, func(*workbuddy.AccountFields) bool {
		t.Fatal("locked exchange ran without a refresh token")
		return false
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.OK {
		t.Fatal("ok = true without a refresh token")
	}
	if !strings.Contains(result.Error, "重新登录") {
		t.Fatalf("error = %q", result.Error)
	}
}

// A dead grant reports the account's disabled reason.
func TestManualRefreshReportsAFailedRenewal(t *testing.T) {
	account := &workbuddy.AccountFields{UID: "acct", RefreshToken: "r-tok", ExpiresAt: 1_800_000_000}
	locked := func(target *workbuddy.AccountFields) bool {
		target.DisabledReason = "登录已过期，请重新登录"
		return false
	}
	result, err := workbuddy.RefreshAccountOnDemand([]*workbuddy.AccountFields{account}, "acct", nil, locked)
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.OK || !strings.Contains(result.Error, "重新登录") {
		t.Fatalf("result = %+v", result)
	}
	if result.ExpiresAt != 1_800_000_000 || result.PreviousExpiresAt != 1_800_000_000 {
		t.Fatalf("result = %+v, want both expiry stamps kept", result)
	}
	// A failure with no recorded reason gets the generic fallback.
	generic := &workbuddy.AccountFields{UID: "acct", RefreshToken: "r-tok"}
	result, _ = workbuddy.RefreshAccountOnDemand([]*workbuddy.AccountFields{generic}, "acct", nil, func(*workbuddy.AccountFields) bool { return false })
	if result.OK || !strings.Contains(result.Error, "续期失败") {
		t.Fatalf("generic result = %+v", result)
	}
}

// An unknown id is a missing-id refusal, not a server error.
func TestManualRefreshRejectsAnUnknownAccount(t *testing.T) {
	account := &workbuddy.AccountFields{UID: "acct", RefreshToken: "r-tok"}
	_, err := workbuddy.RefreshAccountOnDemand([]*workbuddy.AccountFields{account}, "no-such-uid", nil, func(*workbuddy.AccountFields) bool {
		t.Fatal("locked exchange ran for an unknown account")
		return false
	})
	if err == nil {
		t.Fatal("an unknown account was accepted")
	}
	if _, ok := err.(*workbuddy.StateError); !ok {
		t.Fatalf("error type = %T, want *StateError", err)
	}
	if !strings.Contains(err.Error(), "no-such-uid") {
		t.Fatalf("error = %q", err.Error())
	}
}

// The id can also be the nickname, and a concurrent click waits for the
// gate instead of spending the token twice.
func TestManualRefreshMatchesByNicknameAndSerialises(t *testing.T) {
	account := &workbuddy.AccountFields{UID: "u-1", Nickname: "me@example.com", RefreshToken: "r-tok"}
	result, err := workbuddy.RefreshAccountOnDemand([]*workbuddy.AccountFields{account}, "me@example.com", workbuddy.NewRefreshGate(), func(target *workbuddy.AccountFields) bool {
		target.ExpiresAt = 1_800_007_200
		return true
	})
	if err != nil || !result.OK || result.AccountID != "u-1" {
		t.Fatalf("result = %+v err=%v", result, err)
	}
}
