package grok_test

import (
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/grok"
)

func nowSeconds() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

// Legacy health semantics: the readiness verdict shared by console and
// dispatcher.
func TestStatusOfReadinessVerdict(t *testing.T) {
	basic := func() *grok.Account {
		return &grok.Account{
			UID: "u", AccessToken: "a", RefreshToken: "r",
			Enabled: true, ExpiresAt: nowSeconds() + 90000,
		}
	}
	if got := grok.StatusOf(basic()); got != "ready" {
		t.Errorf("healthy: %s", got)
	}
	disabled := basic()
	disabled.Enabled = false
	if got := grok.StatusOf(disabled); got != "disabled" {
		t.Errorf("disabled: %s", got)
	}
	// A revoked access token must be error even while live.
	revoked := basic()
	revoked.RefreshRevoked = true
	revoked.RefreshRevokedAt = nowSeconds() - 10
	if got := grok.StatusOf(revoked); got != "error" {
		t.Errorf("revoked-with-live-token: %s", got)
	}
	// Token-less with a renewal path is fine; without one it is an error.
	bare := &grok.Account{UID: "u", Enabled: true}
	if got := grok.StatusOf(bare); got != "error" {
		t.Errorf("tokenless: %s", got)
	}
	// An expired access token is NOT a dead account — the refresh token
	// renews it before the first byte, so expired-with-renewal is ready
	// with the renewal note. Only expired-without-a-path is "expired".
	expired := basic()
	expired.ExpiresAt = nowSeconds() - 3600
	if got := grok.StatusOf(expired); got != "ready" {
		t.Errorf("expired-but-renewable: %s", got)
	}
	if !strings.Contains(grok.CardDetail(expired), "已过期，下次请求自动续期") {
		t.Errorf("renewal note missing: %s", grok.CardDetail(expired))
	}
	expiredNoPath := basic()
	expiredNoPath.RefreshToken = ""
	expiredNoPath.ExpiresAt = nowSeconds() - 3600
	if got := grok.StatusOf(expiredNoPath); got != "expired" {
		t.Errorf("expired-without-path: %s", got)
	}
	// Quota wall is its own status, not error.
	paused := basic()
	paused.QuotaPausedUntil = nowSeconds() + 600
	if got := grok.StatusOf(paused); got != "quota" {
		t.Errorf("quota: %s", got)
	}
}

// A revoked login with a live access token is an error: the access
// token outlives the revocation, so a token check must not rescue it.
func TestARevokedLoginIsAnErrorEvenWhileItsAccessTokenIsLive(t *testing.T) {
	account := &grok.Account{
		UID: "u1", AccessToken: "live-jwt", RefreshToken: "r",
		Enabled: true, ExpiresAt: nowSeconds() + 90000,
		RefreshRevoked: true, RefreshRevokedAt: nowSeconds() - 5,
	}
	if grok.StatusOf(account) != "error" {
		t.Errorf("status: %s", grok.StatusOf(account))
	}
	if !strings.Contains(grok.CardDetail(account), "已被上游吊销") {
		t.Errorf("detail: %s", grok.CardDetail(account))
	}
}

// The card reports a renewable account as ready.
func TestTheConsoleCardReportsARenewableAccountAsReady(t *testing.T) {
	account := &grok.Account{
		UID: "u1", AccessToken: "a", RefreshToken: "r",
		Enabled: true, ExpiresAt: nowSeconds() + 90000,
	}
	if grok.StatusOf(account) != "ready" {
		t.Errorf("status: %s", grok.StatusOf(account))
	}
	if !strings.Contains(grok.CardDetail(account), "可自动续期") {
		t.Errorf("detail: %s", grok.CardDetail(account))
	}
}

// Pick skips a disabled account, rotates with the cursor, and answers
// the all-paused wall with the earliest reopen.
func TestPickRotationAndQuotaWall(t *testing.T) {
	mk := func(uid string, enabled bool) grok.Account {
		return grok.Account{
			UID: uid, AccessToken: "a", RefreshToken: "r",
			Enabled: enabled, ExpiresAt: nowSeconds() + 90000,
		}
	}
	accounts := []grok.Account{
		mk("u1", true), mk("u2", true), mk("u3", true),
	}
	picked, exhausted := grok.Pick(accounts, 0, nil)
	if exhausted != nil || picked == nil || picked.UID != "u1" {
		t.Fatalf("pick 0: %v %v", picked, exhausted)
	}
	picked, exhausted = grok.Pick(accounts, 1, nil)
	if exhausted != nil || picked == nil || picked.UID != "u2" {
		t.Fatalf("pick 1: %v %v", picked, exhausted)
	}
	// Disabled rows are never served.
	accounts[0].Enabled = false
	accounts[1].Enabled = false
	accounts[2].Enabled = false
	_, exhausted = grok.Pick(accounts, 0, nil)
	if exhausted == nil {
		t.Fatal("all-disabled must exhaust the pool")
	}
	// All quota-paused: the wall names the earliest reopen.
	now := nowSeconds()
	accounts = []grok.Account{
		{UID: "a", AccessToken: "x", RefreshToken: "r", Enabled: true,
			ExpiresAt: now + 90000, QuotaPausedUntil: now + 300},
		{UID: "b", AccessToken: "x", RefreshToken: "r", Enabled: true,
			ExpiresAt: now + 90000, QuotaPausedUntil: now + 120},
	}
	_, exhausted = grok.Pick(accounts, 0, nil)
	if exhausted == nil || exhausted.RetryAfter <= 0 {
		t.Fatalf("wall: %v", exhausted)
	}
}

// The wall stays visible after the probe window lapses: the pause
// lapsed, but nothing re-checked.
func TestTheWallStaysVisibleAfterTheProbeWindowLapses(t *testing.T) {
	account := &grok.Account{
		UID: "u1", AccessToken: "a", RefreshToken: "r", Enabled: true,
		ExpiresAt:        nowSeconds() + 90000,
		QuotaPausedUntil: nowSeconds() - 600, // lapsed
	}
	if account.QuotaPaused() {
		t.Error("lapsed pause must not read as active")
	}
	if got := grok.StatusOf(account); got != "ready" {
		t.Errorf("a lapsed pause is ready again (with the honest recheck note): %s", got)
	}
	if !strings.Contains(grok.CardDetail(account), "已过探测期但未复核") {
		t.Errorf("detail must say what is actually known: %s", grok.CardDetail(account))
	}
}
