// Package retry ports the legacy providers/retry.py executor (M3-01).
//
// Retry scope is decided by what the failure means, not by its status code.
// Three different situations all arrive as 429/503/504 and must not be
// treated alike:
//
//   - The pipe is busy — upstream queueing, a transient 5xx, a connection
//     that dropped. Waiting helps: the same request succeeds a second
//     later. These are retried.
//   - We are going too fast — a rate limit on this credential. Waiting
//     helps too, but the wait is the vendor's, so the delay comes from
//     Retry-After when it is stated. The key pool owns this one, so this
//     layer deliberately does NOT retry it: SidecarClient already owns the
//     two kinds of 429 (a short Retry-After is waited out on the same key,
//     a spent key is parked and the next credential tried); retrying here
//     as well re-enters a pool that has just parked every lane and turns a
//     rate_limited into NoCapacity — measured 2026-12-11, 3 keys × 429
//     answered 502 instead of 429.
//   - The account has nothing left — a quota wall. Waiting does not help
//     within this request; the pool has to move to another account, and
//     the account has to be parked. These are NOT retried.
//
// Retry still only happens before the first canonical event reaches the
// client: a stream that already emitted bytes cannot be replayed.
package retry

import (
	"errors"
	"log"
	"math"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/egress"
)

// DefaultMaxAttempts and DefaultMaxDelay are the legacy field defaults.
const (
	DefaultMaxAttempts = 2
	// The vendored ladder tops out at 15 s, which is fine for an egress-level
	// pause but too long for an in-request retry: it would eat the idle
	// timeout and turn a clean 502 into a 504. Cap it here.
	DefaultMaxDelay = 2.0
)

// TransientClasses are the failures where waiting can turn the same
// request into a success. Only 5xx/network: a risk verdict (risk_control)
// must not fan out (legacy test_risk_pause). RATE_LIMIT is deliberately
// not here — see the package comment.
var TransientClasses = map[classify.ErrorClass]bool{
	classify.ClassUpstream5XX: true,
	classify.ClassNetwork:     true,
}

// NoRetryActions mean "this account is done for now", regardless of class.
// Checked separately because a quota wall can be reported as either
// quota_exhausted or rate_limit depending on the vendor's envelope — the
// action is the reliable signal, not the class.
var NoRetryActions = map[classify.Action]bool{
	classify.ActionQuotaReset:     true,
	classify.ActionDisableAccount: true,
	classify.ActionBanAccount:     true,
}

// Policy is the retry policy. DelayFn is injectable for tests; nil uses the
// vendored egress ladder (egress.NoteTransient).
type Policy struct {
	MaxAttempts      int
	MaxDelay         float64
	DelayFn          func(key string) float64
	TransientClasses map[classify.ErrorClass]bool
}

// DefaultPolicy is the legacy RetryPolicy() with its field defaults.
func DefaultPolicy() Policy {
	return Policy{
		MaxAttempts:      DefaultMaxAttempts,
		MaxDelay:         DefaultMaxDelay,
		TransientClasses: TransientClasses,
	}
}

// Validate mirrors __post_init__: fewer than one attempt is refused.
func (p Policy) Validate() error {
	if p.MaxAttempts < 1 {
		return errors.New("max_attempts must be at least 1")
	}
	return nil
}

func (p Policy) transient(class classify.ErrorClass) bool {
	classes := p.TransientClasses
	if classes == nil {
		classes = TransientClasses
	}
	return classes[class]
}

// delay is the ladder's answer for one retry, capped at MaxDelay.
func (p Policy) delay(key string) float64 {
	var raw float64
	if p.DelayFn != nil {
		raw = p.DelayFn(key)
	} else {
		raw = egress.NoteTransient(key, nil)
	}
	if raw < 0 {
		raw = 0
	}
	if raw > p.MaxDelay {
		return p.MaxDelay
	}
	return raw
}

// DelayForTest exposes the capped delay for the policy's own unit tests.
func (p Policy) DelayForTest(key string) float64 { return p.delay(key) }

// Failure is the error a stream factory returns: the ApiError code plus,
// when the response earned one, the decision that was produced for it.
// Prefer the verdict the response earned: rebuilding it from the code
// alone is lossy — it cannot carry reset_at, so a quota wall with a stated
// reset instant was re-armed on the policy guess instead. The rebuild
// stays for errors that arrive without one (in-stream ERROR frames,
// adapter-mapped codes).
type Failure struct {
	Code     string
	Message  string
	Decision *classify.FailureDecision
}

func (f *Failure) Error() string {
	if f.Message != "" {
		return f.Message
	}
	return f.Code
}

// StreamFactory builds a fresh upstream stream on every attempt: reusing a
// consumed iterator would replay nothing. It emits through emit and returns
// nil on success, or the failure that stopped it.
type StreamFactory func(emit func(contracts.CanonicalEvent) error) *Failure

// ResilientStream yields a canonical stream, retrying transient failures
// once per attempt. It returns nil on success or the last Failure; when it
// gives up, onTerminal receives the decision that stopped it. sleep nil
// means no wait (tests); production passes a real sleeper.
func ResilientStream(
	factory StreamFactory,
	providerID string,
	policy Policy,
	emit func(contracts.CanonicalEvent) error,
	onTerminal func(*classify.FailureDecision),
	sleep func(float64),
) *Failure {
	if policy.MaxAttempts < 1 {
		policy.MaxAttempts = DefaultMaxAttempts
	}
	attempt := 0
	for {
		attempt++
		emitted := false
		wrapped := func(event contracts.CanonicalEvent) error {
			emitted = true
			if emit == nil {
				return nil
			}
			return emit(event)
		}
		failure := factory(wrapped)
		if failure == nil {
			if attempt > 1 {
				egress.NoteSuccess(providerID)
			}
			return nil
		}
		decision := failure.Decision
		if decision == nil {
			decision = classify.DecisionForCode(failure.Code)
		}
		if decision == nil {
			return failure
		}
		retryable := attempt < policy.MaxAttempts &&
			!emitted &&
			!decision.ContractError &&
			!NoRetryActions[decision.Action] &&
			policy.transient(decision.ErrorClass)
		if retryable {
			// A rate limit states its own wait when the vendor sends one;
			// the ladder is the fallback, not the first choice.
			delay := policy.delay(providerID)
			if decision.RetryAfter != nil && *decision.RetryAfter != 0 {
				delay = math.Min(*decision.RetryAfter, policy.MaxDelay)
			}
			log.Printf("provider %s failed with %s/%s (attempt %d/%d), retrying in %.2fs",
				providerID, failure.Code, decision.ErrorClass, attempt, policy.MaxAttempts, delay)
			if sleep != nil {
				sleep(delay)
			}
			continue
		}
		if onTerminal != nil {
			onTerminal(decision)
		}
		return failure
	}
}
