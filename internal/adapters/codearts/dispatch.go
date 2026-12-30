// Package codearts — P8 credit-wall slice: the spent-balance cooldown ladder,
// its persistence, and the in-turn rotation past parked accounts (legacy
// providers/codearts_native.py _pick / _note_credit_exhausted /
// _clear_credit_streak / _pool_credit_exhausted / stream, Upstream v2.8.9
// #243/#245).
package codearts

import (
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/guards"
)

// PoolCreditExhaustedMessage is the legacy _pool_credit_exhausted text:
// every account this turn probed is parked on credits.
const PoolCreditExhaustedMessage = "CodeArts 积分已耗尽：本轮探测的账号都在积分冷却中，请等待恢复或补充积分"

// noCapacityError is the legacy errors.NoCapacity raised by _pick when no
// account can serve at all (empty/disabled pool, or every account already
// parked before this turn probed anyone): 503 no_capacity server_error, no
// Retry-After. The route turns it into 502 no_capacity upstream_error, the
// same way every other unknown native code is presented.
func noCapacityError() *UpstreamError {
	return &UpstreamError{Status: 503, Code: "no_capacity", Type: "server_error", Message: NoCapacityMessage}
}

// poolQuotaError is the legacy errors.RateLimited(code="credit_exhausted")
// the pool raises once a turn has probed at least one account and found no
// one left to serve: HTTP 429, rate_limit_error, Retry-After = whole seconds
// (floored, at least 1) until the earliest park among this turn's probes
// lapses, or the first rung (600) when none is stamped any more. It carries
// no classified decision: the route retry executor does not retry it and
// arms no provider cooldown (legacy decision_for_code("credit_exhausted") is
// None), and the route presents it as 502 credit_exhausted upstream_error.
func poolQuotaError(retryAfter float64) *UpstreamError {
	return &UpstreamError{
		Status: 429, Code: "credit_exhausted", Type: "rate_limit_error",
		Message: PoolCreditExhaustedMessage,
		Headers: map[string]string{"Retry-After": strconv.Itoa(int(retryAfter))},
	}
}

// PoolDispatcher is the gateway-live codearts pool: every row is a live
// *Account, a turn takes the next usable seat by round-robin, a credit wall
// parks that account on its doubling ladder and the same turn rotates to a
// sibling, up to CreditProbeCap probes. A turn that produced tokens clears
// the account's streak.
type PoolDispatcher struct {
	pool    *Pool
	renewer *Renewer

	// Transport sends the chat request; nil uses the real HTTP transport.
	Transport Transport
	// BaseURL overrides HostIntl (provider.base_url); empty uses HostIntl.
	BaseURL string
	// Quota is the shared guard store consulted by the pick predicate; nil
	// skips the quota filter.
	Quota guards.QuotaStore
	// Platform and Realm key the guard store rows.
	Platform string
	Realm    string
	// Now is the wall clock in epoch seconds; nil uses time.Now.
	Now func() float64
	// ProbeCap overrides the legacy CREDIT_PROBE_CAP (4) when positive.
	ProbeCap int
	// TimeoutSeconds builds the default HTTP transport when Transport is nil.
	TimeoutSeconds float64
	// Persist writes one account row to the owned state file (the gateway
	// binds codearts.PersistAccount). Nil keeps parking in memory only.
	Persist func(*Account)
	// Seats is the shared per-account concurrency table (legacy
	// self._seats). Nil builds a dispatcher-local one on first use; every
	// turn view shares it, so two turns on the same account share its
	// MaxSessions budget while a sibling account keeps its own.
	Seats *Seats
	// SeatWait bounds the wait for a free seat; zero uses SeatWaitSeconds.
	SeatWait time.Duration

	mu sync.Mutex
}

// NewPoolDispatcher adopts a pool and shares the given renewer across all
// its seats (one per-account refresh lock for the whole gateway). The pool's
// rows stay the live accounts; the dispatcher only reads them under their
// refresh lock and serialises the cursor behind its own mutex.
func NewPoolDispatcher(pool *Pool, renewer *Renewer) *PoolDispatcher {
	if renewer == nil {
		renewer = &Renewer{}
	}
	pool.Snapshot = renewer.Snapshot
	return &PoolDispatcher{pool: pool, renewer: renewer, Platform: "codearts", Realm: "intl", Seats: NewSeats()}
}

func (d *PoolDispatcher) wall() float64 {
	if d.Now != nil {
		return d.Now()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

// Accounts returns the live rows the dispatcher rotates over (the same
// pointers it mutates and persists).
func (d *PoolDispatcher) Accounts() []*Account { return d.pool.Accounts }

// read returns a consistent copy of the account under its refresh lock.
func (d *PoolDispatcher) read(account *Account) Account {
	return d.renewer.Snapshot(account)
}

// mutate applies f to the account under its refresh lock.
func (d *PoolDispatcher) mutate(account *Account, f func()) {
	d.renewer.WithAccount(account, f)
}

// persistLocked writes the account's row to the state file while the caller
// still holds its refresh lock, so the copy on disk is always the state the
// mutation just produced (the same discipline Renewer.refreshLocked follows
// around its Persist hook). Failures are swallowed like legacy _persist: a
// disk error never fails the turn.
func (d *PoolDispatcher) persistLocked(account *Account) {
	if d.Persist == nil {
		return
	}
	d.Persist(account)
}

func (d *PoolDispatcher) probeCap() int {
	if d.ProbeCap > 0 {
		return d.ProbeCap
	}
	return CreditProbeCap
}

func (d *PoolDispatcher) quotaBlocked(accountID string) bool {
	if d.Quota == nil {
		return false
	}
	return guards.QuotaBlocked(d.Quota, d.Platform, d.Realm, accountID, nil)
}

// NoteCreditExhausted ports _note_credit_exhausted: stamp one spent account
// with the next rung of the doubling ladder (600, 1200, 2400, 3600, 3600, …)
// and persist it. Returns the wall-clock stamp written.
func (d *PoolDispatcher) NoteCreditExhausted(account *Account) float64 {
	var until float64
	d.mutate(account, func() {
		until = d.noteCredit(account)
		d.persistLocked(account)
	})
	return until
}

// noteCredit applies the ladder to one account; the caller holds its lock.
func (d *PoolDispatcher) noteCredit(account *Account) float64 {
	streak := account.CreditStreak
	if streak < 0 {
		streak = 0
	}
	streak++
	if streak > CreditStreakCap {
		streak = CreditStreakCap
	}
	account.CreditStreak = streak
	base := CreditCooldownSeconds
	capSeconds := CreditCooldownCapSeconds
	if capSeconds < base {
		capSeconds = base
	}
	cooldown := 0.0
	if base > 0 {
		cooldown = math.Min(capSeconds, base*math.Pow(2, float64(streak-1)))
	}
	until := d.wall() + cooldown
	account.CreditCoolUntil = until
	return until
}

// ClearCreditStreak ports _clear_credit_streak: a turn that actually
// produced tokens proves the account has credits again, so the ladder starts
// over. Only a non-zero streak or park is written back.
func (d *PoolDispatcher) ClearCreditStreak(account *Account) {
	changed := false
	d.mutate(account, func() {
		if account.CreditStreak != 0 || account.CreditCoolUntil != 0 {
			account.CreditStreak = 0
			account.CreditCoolUntil = 0
			changed = true
		}
		if changed {
			d.persistLocked(account)
		}
	})
}

// poolCreditExhausted is legacy _pool_credit_exhausted: wait until the
// earliest park among the accounts this turn probed lapses, or the first
// rung (600 s) when none of them is stamped any more.
func (d *PoolDispatcher) poolCreditExhausted(excluded map[string]bool) *UpstreamError {
	now := d.wall()
	until := 0.0
	for _, account := range d.pool.Accounts {
		if !excluded[account.AccountID] {
			continue
		}
		stamp := d.read(account).CreditCoolUntil
		if stamp > now && (until == 0 || stamp < until) {
			until = stamp
		}
	}
	wait := CreditCooldownSeconds
	if until > 0 {
		wait = until - now
		if wait < 1.0 {
			wait = 1.0
		}
	}
	// legacy RateLimited.__init__: retry_after = max(1, int(retry_after)),
	// headers["Retry-After"] = str(max(1, int(retry_after))).
	seconds := float64(int(wait))
	if seconds < 1 {
		seconds = 1
	}
	return poolQuotaError(seconds)
}

// isCreditWall reports whether a single-shot Stream answer is the legacy
// RateLimited(code="credit_exhausted") that may rotate the turn: only the
// HTTP>=400 classifier produces it (an in-band SSE error frame is yielded as
// a retryable error event, never raised, so it neither parks nor rotates).
func isCreditWall(err *UpstreamError) bool {
	return err != nil && err.Code == "credit_exhausted"
}

// Pick is legacy _pick with exclude: the next usable account by the
// round-robin cursor (advanced only on a successful pick), skipping
// disabled/non-renewable rows, guard-blocked plans, accounts parked on the
// credit wall, and ids already probed this turn. Empty answers the typed
// no-capacity error (503 no_capacity server_error).
func (d *PoolDispatcher) Pick(exclude ...string) (*Account, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	account, err := d.pool.pickAt(d.wall(), d.quotaBlocked, exclude)
	if err != nil {
		return nil, noCapacityError()
	}
	return account, nil
}

// Stream serves one turn through the pool. Each iteration picks a seat not
// yet probed this turn and sends the request through it (the Client's
// existing single-shot path: pre-turn renewal, 401 refresh and one re-signed
// replay, checked events). A credit-exhausted answer from a turn that has
// not emitted anything yet parks the account and rotates to the next seat,
// up to the probe cap; nothing else rotates. When no seat is left:
//   - nothing was probed this turn (the pool was already all parked or
//     unusable): no_capacity (legacy's first _pick raising NoCapacity);
//   - at least one probe hit a credit wall: credit_exhausted 429 with
//     Retry-After naming the wait until the earliest park among this turn's
//     probes lapses.
//
// A pinned turn (legacy stream(account=...)) is the single-shot Client;
// there is no separate pinned entry point here.
func (d *PoolDispatcher) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) error {
	probed := 0
	excluded := []string{}
	excludedSet := map[string]bool{}
	lastErr := false
	for probed < d.probeCap() {
		target, err := d.Pick(excluded...)
		if err != nil {
			if lastErr {
				return d.poolCreditExhausted(excludedSet)
			}
			return noCapacityError()
		}
		started := false
		upstreamErr := d.client(target).Stream(request, func(event contracts.CanonicalEvent) error {
			started = true
			return emit(event)
		})
		if upstreamErr == nil {
			return nil
		}
		if started || !isCreditWall(upstreamErr) {
			return upstreamErr
		}
		d.NoteCreditExhausted(target)
		excluded = append(excluded, target.AccountID)
		excludedSet[target.AccountID] = true
		probed++
		lastErr = true
	}
	return d.poolCreditExhausted(excludedSet)
}

// seats returns the dispatcher's concurrency table, building one on first
// use for dispatchers assembled as literals.
func (d *PoolDispatcher) seats() *Seats {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Seats == nil {
		d.Seats = NewSeats()
	}
	return d.Seats
}

// client is the per-seat view a turn sends through: the existing single-shot
// path with the picked live account as its target. A served turn clears the
// credit ladder through the dispatcher (persisted).
func (d *PoolDispatcher) client(account *Account) *Client {
	timeout := d.TimeoutSeconds
	if timeout <= 0 {
		timeout = 300
	}
	transport := d.Transport
	if transport == nil {
		transport = &zcode.HTTPTransport{Timeout: time.Duration(timeout * float64(time.Second))}
	}
	return &Client{
		BaseURL: d.BaseURL, Transport: transport,
		Renewer: d.renewer, Live: account,
		OnServed: func(target *Account) { d.ClearCreditStreak(target) },
		Seats:    d.seats(), SeatWait: d.SeatWait,
	}
}
