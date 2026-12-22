// Package workbuddy — P8 upstream-error tests. The four cases are
// test_workbuddy_rotation.py lines 207-240 ported verbatim; the reset and
// retry-after cases cover the rest of _upstream_error.
package workbuddy_test

import (
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/classify"
)

// A 429 carrying 6004 is a model daily ceiling, not a rate window: still a
// 429 to the client, quota_exhausted, action quota_reset.
func TestUpstreamErrorReadsTheBusinessCodeBeforeTheStatus(t *testing.T) {
	now := float64(time.Now().Unix())
	exc := workbuddy.UpstreamErrorOf(429, []byte(`{"data":{"code":6004,"msg":"model daily limit"}}`), nil, now)
	if exc.Status != 429 {
		t.Fatalf("status = %d, want 429", exc.Status)
	}
	if exc.Code != "model_daily_limit" {
		t.Fatalf("code = %q, want model_daily_limit", exc.Code)
	}
	if exc.Decision.Action != classify.ActionQuotaReset {
		t.Fatalf("action = %q, want quota_reset", exc.Decision.Action)
	}
	if exc.Decision.ErrorClass != classify.ClassQuota {
		t.Fatalf("class = %q, want quota_exhausted", exc.Decision.ErrorClass)
	}
}

// A 403/11140 ban stays non-retryable.
func TestUpstreamErrorKeepsABanNonRetryable(t *testing.T) {
	now := float64(time.Now().Unix())
	exc := workbuddy.UpstreamErrorOf(403, []byte(`{"code":11140,"msg":"banned"}`), nil, now)
	if exc.Decision.Retryable {
		t.Fatal("a ban was marked retryable")
	}
	if exc.Decision.Action != classify.ActionBanAccount {
		t.Fatalf("action = %q, want ban_account", exc.Decision.Action)
	}
	if exc.Decision.ErrorClass != classify.ClassRiskControl {
		t.Fatalf("class = %q, want risk_control", exc.Decision.ErrorClass)
	}
	if exc.Code != "risk_control" {
		t.Fatalf("code = %q", exc.Code)
	}
}

// A bare 500 is transient.
func TestUpstreamErrorTreatsABare500AsTransient(t *testing.T) {
	now := float64(time.Now().Unix())
	exc := workbuddy.UpstreamErrorOf(500, []byte("<html>bad gateway</html>"), nil, now)
	if exc.Code != "upstream_error" {
		t.Fatalf("code = %q, want upstream_error", exc.Code)
	}
	if !exc.Decision.Retryable {
		t.Fatal("a bare 500 was not retryable")
	}
	if exc.Decision.ErrorClass != classify.ClassUpstream5XX {
		t.Fatalf("class = %q, want upstream_5xx", exc.Decision.ErrorClass)
	}
}

// A 400 never cools an account, whatever business code rides on it.
func TestA400NeverCoolsAnAccount(t *testing.T) {
	now := float64(time.Now().Unix())
	exc := workbuddy.UpstreamErrorOf(400, []byte(`{"code":11133,"msg":"model error"}`), nil, now)
	if exc.Status != 400 {
		t.Fatalf("status = %d, want 400", exc.Status)
	}
	if exc.Decision.Retryable {
		t.Fatal("a 400 was marked retryable")
	}
	if exc.Decision.Action != classify.ActionNone {
		t.Fatalf("action = %q, want none", exc.Decision.Action)
	}
	if exc.Decision.ErrorClass != classify.ClassClientError {
		t.Fatalf("class = %q, want client_error", exc.Decision.ErrorClass)
	}
	if !exc.Decision.ContractError {
		t.Fatal("a 400 was not a contract error")
	}
}

// The reset instant rides on the error, read from the body.
func TestTheResetInstantRidesOnTheError(t *testing.T) {
	now := float64(time.Now().Unix())
	future := int(now) + 3600
	exc := workbuddy.UpstreamErrorOf(429, []byte(`{"code":6004,"resetAt":`+
		itoa(future)+`}`), nil, now)
	if exc.ResetAt != float64(future) {
		t.Fatalf("reset_at = %v, want %v", exc.ResetAt, future)
	}
	// A body without one leaves it 0.
	plain := workbuddy.UpstreamErrorOf(429, []byte(`{"code":6004,"msg":"limit"}`), nil, now)
	if plain.ResetAt != 0 {
		t.Fatalf("reset_at = %v, want 0", plain.ResetAt)
	}
}

// The upstream's own wait rides on the error when it gave one.
func TestTheStatedWaitRidesOnTheError(t *testing.T) {
	now := float64(time.Now().Unix())
	wait := 7.5
	exc := workbuddy.UpstreamErrorOf(429, []byte(`{"code":14003,"msg":"slow"}`), &wait, now)
	if exc.RetryAfter == nil || *exc.RetryAfter != 7.5 {
		t.Fatalf("retry_after = %v, want 7.5", exc.RetryAfter)
	}
	if exc.Decision.ErrorClass != classify.ClassRateLimit {
		t.Fatalf("class = %q, want rate_limit", exc.Decision.ErrorClass)
	}
	// No stated wait stays nil.
	none := workbuddy.UpstreamErrorOf(429, []byte(`{}`), nil, now)
	if none.RetryAfter != nil {
		t.Fatalf("retry_after = %v, want nil", *none.RetryAfter)
	}
}

// The decision view carries what NoteFailure reads: action, code, platform
// code and the cooldown span.
func TestTheDecisionViewFeedsNoteFailure(t *testing.T) {
	now := float64(time.Now().Unix())
	exc := workbuddy.UpstreamErrorOf(403, []byte(`{"code":11140,"msg":"banned"}`), nil, now)
	view := exc.DecisionView()
	if view.Action != "ban_account" || view.Code != "risk_control" || view.PlatformCode != "11140" {
		t.Fatalf("view = %+v", view)
	}
	if view.CooldownSeconds != 1800 {
		t.Fatalf("cooldown = %d, want 1800", view.CooldownSeconds)
	}
	// The message carries the status and the body excerpt.
	if len(exc.Message) < 10 || exc.Message[:9] != "workbuddy" {
		t.Fatalf("message = %q", exc.Message)
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
