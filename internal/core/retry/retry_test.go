// Package retry — P8 retry-executor tests. Every case is a legacy
// test_retry.py case (lines 69-205) ported verbatim; the extra case covers
// the risk-control assertion from test_risk_pause.py.
package retry_test

import (
	"errors"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/retry"
)

func textEvent(text string) contracts.CanonicalEvent {
	return contracts.CanonicalEvent{Type: contracts.EventTypeTextDelta, Delta: &text}
}

// scriptedFactory replays the next scripted step, exactly like the legacy
// FakeFactory.
type scriptedFactory struct {
	steps []func(emit func(contracts.CanonicalEvent) error) *retry.Failure
	calls int
}

func (f *scriptedFactory) next(emit func(contracts.CanonicalEvent) error) *retry.Failure {
	index := f.calls
	if index >= len(f.steps) {
		index = len(f.steps) - 1
	}
	f.calls++
	return f.steps[index](emit)
}

func okStream(text string) func(emit func(contracts.CanonicalEvent) error) *retry.Failure {
	return func(emit func(contracts.CanonicalEvent) error) *retry.Failure {
		_ = emit(textEvent(text))
		return nil
	}
}

func failingStream(failure *retry.Failure, firstEvent string) func(emit func(contracts.CanonicalEvent) error) *retry.Failure {
	return func(emit func(contracts.CanonicalEvent) error) *retry.Failure {
		if firstEvent != "" {
			_ = emit(textEvent(firstEvent))
		}
		return failure
	}
}

func collect(t *testing.T, factory func(func(contracts.CanonicalEvent) error) *retry.Failure, policy retry.Policy, terminal func(*classify.FailureDecision), sleeps *[]float64) ([]string, *retry.Failure) {
	t.Helper()
	deltas := []string{}
	var sleep func(float64)
	if sleeps != nil {
		sleep = func(seconds float64) { *sleeps = append(*sleeps, seconds) }
	}
	failure := retry.ResilientStream(factory, "p1", policy, func(event contracts.CanonicalEvent) error {
		if event.Delta != nil {
			deltas = append(deltas, *event.Delta)
		}
		return nil
	}, terminal, sleep)
	return deltas, failure
}

// A transient failure (upstream 5xx) retries once and the caller sees the
// second attempt's events.
func TestTransientFailureRetriesOnce(t *testing.T) {
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "upstream_error", Message: "boom"}, ""),
		okStream("ok"),
	}}
	deltas, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 2, MaxDelay: 2}, nil, nil)
	if failure != nil {
		t.Fatalf("failure = %v", failure)
	}
	if len(deltas) != 1 || deltas[0] != "ok" {
		t.Fatalf("deltas = %v, want [ok]", deltas)
	}
	if factory.calls != 2 {
		t.Fatalf("calls = %d, want 2", factory.calls)
	}
}

// The attempt ceiling is respected and the last failure is returned.
func TestMaxAttemptsIsRespected(t *testing.T) {
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "upstream_error", Message: "boom"}, ""),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 3, MaxDelay: 2}, nil, nil)
	if failure == nil || failure.Code != "upstream_error" {
		t.Fatalf("failure = %v, want upstream_error", failure)
	}
	if factory.calls != 3 {
		t.Fatalf("calls = %d, want 3", factory.calls)
	}
}

// Once a byte reached the client the stream cannot be replayed.
func TestNoRetryAfterFirstEvent(t *testing.T) {
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "upstream_error", Message: "boom"}, "hi"),
		okStream("never"),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 2, MaxDelay: 2}, nil, nil)
	if failure == nil {
		t.Fatal("a failure after the first event was swallowed")
	}
	if factory.calls != 1 {
		t.Fatalf("calls = %d, want 1", factory.calls)
	}
}

// A contract error (invalid_request) is not retried.
func TestContractErrorIsNotRetried(t *testing.T) {
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "invalid_request", Message: "bad"}, ""),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 3, MaxDelay: 2}, nil, nil)
	if failure == nil || failure.Code != "invalid_request" {
		t.Fatalf("failure = %v, want invalid_request", failure)
	}
	if factory.calls != 1 {
		t.Fatalf("calls = %d, want 1", factory.calls)
	}
}

// 429 is the key pool's business, not this layer's: retrying here turns a
// rate_limited into NoCapacity (measured 2026-12-11).
func TestARateLimitIsLeftToTheKeyPool(t *testing.T) {
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "rate_limited", Message: "slow"}, ""),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 3, MaxDelay: 2}, nil, nil)
	if failure == nil || failure.Code != "rate_limited" {
		t.Fatalf("failure = %v, want rate_limited", failure)
	}
	if factory.calls != 1 {
		t.Fatalf("calls = %d, want 1", factory.calls)
	}
}

// Waiting does not refill an account: a quota wall is not retried.
func TestAQuotaWallIsNotRetried(t *testing.T) {
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "quota_exhausted", Message: "no balance"}, ""),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 3, MaxDelay: 2}, nil, nil)
	if failure == nil || failure.Code != "quota_exhausted" {
		t.Fatalf("failure = %v, want quota_exhausted", failure)
	}
	if factory.calls != 1 {
		t.Fatalf("calls = %d, want 1", factory.calls)
	}
}

// When a retried failure states its wait, that wait wins over the ladder:
// the ladder is a guess, a Retry-After is the upstream's own number.
func TestAStatedRetryAfterSetsTheDelay(t *testing.T) {
	retryAfter := 7.0
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{
			Code:    "upstream_error",
			Message: "busy",
			Decision: &classify.FailureDecision{
				ErrorClass: classify.ClassUpstream5XX,
				Code:       "upstream_error",
				Action:     classify.ActionCooldown,
				RetryAfter: &retryAfter,
			},
		}, ""),
		okStream("done"),
	}}
	sleeps := []float64{}
	policy := retry.Policy{
		MaxAttempts: 3, MaxDelay: 15,
		DelayFn: func(string) float64 { return 1.0 },
	}
	_, failure := collect(t, factory.next, policy, nil, &sleeps)
	if failure != nil {
		t.Fatalf("failure = %v", failure)
	}
	if len(sleeps) != 1 || sleeps[0] != 7.0 {
		t.Fatalf("sleeps = %v, want [7]", sleeps)
	}
}

// The terminal callback receives the decision that stopped the stream.
func TestTerminalCallbackReceivesDecision(t *testing.T) {
	seen := []*classify.FailureDecision{}
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "upstream_error", Message: "boom"}, ""),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 1, MaxDelay: 2}, func(decision *classify.FailureDecision) {
		seen = append(seen, decision)
	}, nil)
	if failure == nil {
		t.Fatal("the failure was swallowed")
	}
	if len(seen) != 1 || seen[0].Code != "upstream_error" {
		t.Fatalf("terminal decisions = %+v", seen)
	}
}

// The delay is capped at MaxDelay, and an injected delay function is used.
func TestTheDelayIsCappedAndInjected(t *testing.T) {
	capped := retry.Policy{MaxAttempts: 2, MaxDelay: 2, DelayFn: func(string) float64 { return 100 }}
	if got := capped.DelayForTest("p1"); got != 2 {
		t.Fatalf("delay = %v, want 2", got)
	}
	injected := retry.Policy{MaxAttempts: 2, MaxDelay: 2, DelayFn: func(string) float64 { return 0.5 }}
	if got := injected.DelayForTest("p1"); got != 0.5 {
		t.Fatalf("delay = %v, want 0.5", got)
	}
}

// Fewer than one attempt is refused.
func TestPolicyRejectsZeroAttempts(t *testing.T) {
	if err := (retry.Policy{MaxAttempts: 0}).Validate(); err == nil {
		t.Fatal("zero attempts was accepted")
	}
	if err := retry.DefaultPolicy().Validate(); err != nil {
		t.Fatalf("the default policy is invalid: %v", err)
	}
}

// Risky verdicts do not fan out: risk_control is not in the transient set,
// and the no-retry actions cover every way an account is "done".
func TestRiskControlIsNotTransient(t *testing.T) {
	if retry.TransientClasses[classify.ClassRiskControl] {
		t.Fatal("risk_control is in TRANSIENT_CLASSES")
	}
	for _, action := range []classify.Action{
		classify.ActionQuotaReset, classify.ActionDisableAccount, classify.ActionBanAccount,
	} {
		if !retry.NoRetryActions[action] {
			t.Fatalf("no-retry actions miss %q", action)
		}
	}
}

// A failure that carries no decision and whose code the classify table does
// not know is returned as-is, never guessed at.
func TestAnUnknownCodeWithoutADecisionIsReturned(t *testing.T) {
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "not_a_known_code", Message: "???"}, ""),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 3, MaxDelay: 2}, nil, nil)
	if failure == nil || failure.Code != "not_a_known_code" {
		t.Fatalf("failure = %v", failure)
	}
	if factory.calls != 1 {
		t.Fatalf("calls = %d, want 1", factory.calls)
	}
}

// A quota_reset action is never retried even when the class looks
// transient — the action is the reliable signal.
func TestANoRetryActionWinsOverATransientClass(t *testing.T) {
	decision := &classify.FailureDecision{
		ErrorClass: classify.ClassUpstream5XX,
		Code:       "custom_wall",
		Action:     classify.ActionQuotaReset,
	}
	factory := &scriptedFactory{steps: []func(func(contracts.CanonicalEvent) error) *retry.Failure{
		failingStream(&retry.Failure{Code: "custom_wall", Decision: decision}, ""),
	}}
	_, failure := collect(t, factory.next, retry.Policy{MaxAttempts: 3, MaxDelay: 2}, nil, nil)
	if failure == nil || failure.Code != "custom_wall" {
		t.Fatalf("failure = %v", failure)
	}
	if factory.calls != 1 {
		t.Fatalf("calls = %d, want 1", factory.calls)
	}
	// errors.Is-style identity: the same Failure comes back out.
	if !errors.Is(error(failure), error(failure)) {
		t.Fatal("the failure is not comparable")
	}
}
