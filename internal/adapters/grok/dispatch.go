// Package grok — P8 pool dispatcher slice: the managed account pool behind
// GrokNativeClient.stream (legacy providers/grok_native.py _pick/_gate/
// _park_account/_usable_accounts and the rotating loop of stream).
package grok

import (
	"fmt"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/classify"
	"github.com/xincen0725/token-freedom/internal/core/contracts"
	"github.com/xincen0725/token-freedom/internal/core/egress"
	"github.com/xincen0725/token-freedom/internal/core/guards"
)

// DefaultRPM is the legacy DEFAULT_RPM used when the provider names none.
const DefaultRPM = 30

// QuotaGuard is the slice of guards.QuotaState the dispatcher writes to on a
// park. *guards.QuotaState satisfies it.
type QuotaGuard interface {
	guards.QuotaStore
	SetQuota(platform, realm, uid string, remaining *float64, unit string, resetAt *float64)
}

// PoolPolicy is what the dispatcher reads from the provider config: the
// names the guard keys are built from and the pacing ceiling.
type PoolPolicy struct {
	Platform string
	Realm    string
	MaxRPM   int
}

// PoolDispatcher is the gateway-live grok pool: every row is a live
// *Account, a turn takes the next usable seat (round-robin), each account is
// paced on its own RPM window, and a free-usage wall parks that account (in
// memory, on disk through the pool, and in the shared guard store) while the
// same turn rotates to a sibling.
type PoolDispatcher struct {
	pool *Pool
	// Transport, Exchange and Quota are seams; the gateway sets them once on
	// the live dispatcher, tests inject fakes. ExchangerFor, when non-nil,
	// supplies the exchanger for one picked account (production binds the
	// account's own proxy exit) and wins over Exchange.
	Transport    Transport
	Exchange     TokenExchanger
	ExchangerFor func(account *Account) TokenExchanger
	Quota        QuotaGuard
	Policy       PoolPolicy
	// Wait blocks for a pacing interval; nil sleeps for real.
	Wait func(seconds float64)
	// NowMono is the monotonic clock for the pacing window; nil uses MonoNow.
	NowMono func() float64
	// NowWall is the wall clock in epoch seconds; nil uses time.Now.
	NowWall func() float64
	// Expired and Paused, when non-nil, replace AccountExpired and the wall
	// clock behind QuotaPaused for this dispatcher's rows: the readiness
	// verdict, the pick predicate and the park stamp then share one clock,
	// so a test can move time without sleeping. Production leaves them nil.
	Expired func(account *Account) bool
	Paused  func(account *Account) bool
	// Egress and the provider-level declaration are the exit inputs of
	// _exit_for / _provider_proxy for renewals and chat turns alike.
	Egress           *egress.Pool
	ProviderProxy    string
	ProviderEgressID string

	mu       sync.Mutex
	accounts []*Account
	cursor   int
	gateLast map[string]float64
}

// NewPoolDispatcher adopts every row of pool as a live account. No row is
// dropped here: disabled, revoked and paused rows are carried so a status
// change is visible to the next turn and only the pick predicate decides
// who serves.
func NewPoolDispatcher(pool *Pool) *PoolDispatcher {
	rows := pool.Accounts()
	accounts := make([]*Account, 0, len(rows))
	for index := range rows {
		account := rows[index]
		accounts = append(accounts, &account)
	}
	return &PoolDispatcher{pool: pool, accounts: accounts, gateLast: map[string]float64{}}
}

func (d *PoolDispatcher) wallNow() float64 {
	if d.NowWall != nil {
		return d.NowWall()
	}
	return nowWallSeconds()
}

func (d *PoolDispatcher) monoNow() float64 {
	if d.NowMono != nil {
		return d.NowMono()
	}
	return MonoNow()
}

// expired reports whether the account's access token is inside the
// invalidation margin (AccountExpired unless Expired replaces it).
func (d *PoolDispatcher) expired(account *Account) bool {
	if d.Expired != nil {
		return d.Expired(account)
	}
	return AccountExpired(account)
}

// paused reports whether the rolling-window wall still holds this row.
func (d *PoolDispatcher) paused(account *Account) bool {
	if d.Paused != nil {
		return d.Paused(account)
	}
	return account.QuotaPaused()
}

// statusOf is grok.StatusOf against this dispatcher's clocks (the legacy
// self._status_of: verdict -> enabled -> quota -> tokenless -> expired ->
// ready).
func (d *PoolDispatcher) statusOf(account *Account) string {
	renews := account.Renewable()
	if account.RefreshRevoked && !renews {
		return "error"
	}
	if !account.Enabled {
		return "disabled"
	}
	if d.paused(account) {
		return "quota"
	}
	if account.AccessToken == "" && !renews {
		return "error"
	}
	if d.expired(account) && !renews {
		return "expired"
	}
	return "ready"
}

func (d *PoolDispatcher) platform() string {
	if d.Policy.Platform == "" {
		return "grok"
	}
	return d.Policy.Platform
}

func (d *PoolDispatcher) maxRPM() int {
	if d.Policy.MaxRPM > 0 {
		return d.Policy.MaxRPM
	}
	return DefaultRPM
}

// rpmInterval is legacy _gate's interval: 60 / max(1, int(max_rpm)).
func (d *PoolDispatcher) rpmInterval() float64 {
	return 60.0 / float64(max(1, d.maxRPM()))
}

// UsableAccounts is legacy _usable_accounts: uids that can serve right now
// (ready, not quota-paused, not blocked in the guard store) — the same
// predicate pick rotates over, so the rotation decision and the retry loop
// cannot disagree about who is left. Lock order: dispatcher.mu, then the
// guard store.
func (d *PoolDispatcher) UsableAccounts() map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.usableLocked()
}

func (d *PoolDispatcher) usableLocked() map[string]bool {
	out := map[string]bool{}
	for _, account := range d.accounts {
		snapshot := account.Snapshot()
		if d.statusOf(&snapshot) != "ready" || d.paused(&snapshot) {
			continue
		}
		if d.quotaBlocked(snapshot.UID) {
			continue
		}
		out[snapshot.UID] = true
	}
	return out
}

// quotaBlocked asks the shared guard store whether this account's recorded
// balance forbids another request (legacy guards.quota_blocked with the
// installed reserve).
func (d *PoolDispatcher) quotaBlocked(uid string) bool {
	if d.Quota == nil {
		return false
	}
	return guards.QuotaBlocked(d.Quota, d.platform(), d.Policy.Realm, uid, nil)
}

// Pick is legacy _pick over the live rows: the next usable account by the
// round-robin cursor (advanced only on a successful pick), or
// *NoCapacityError / *QuotaExhausted. Like legacy it first keeps the
// ready/quota rows and then drops paused and guard-blocked ones, so a pool
// whose every ready row is walled reports the wall, not "no account".
func (d *PoolDispatcher) Pick() (*Account, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.wallNow()
	// Rows are read through their refresh lock (a sibling turn may be
	// rotating one right now); only the index survives the snapshot.
	type row struct {
		index        int
		uid          string
		paused       bool
		pausedUntil  float64
		readyOrQuota bool
	}
	rows := make([]row, len(d.accounts))
	for index, account := range d.accounts {
		snapshot := account.Snapshot()
		status := d.statusOf(&snapshot)
		rows[index] = row{
			index: index, uid: snapshot.UID,
			paused:       d.paused(&snapshot),
			pausedUntil:  snapshot.QuotaPausedUntil,
			readyOrQuota: status == "ready" || status == "quota",
		}
	}
	ready := make([]row, 0, len(rows))
	for _, r := range rows {
		if r.readyOrQuota {
			ready = append(ready, r)
		}
	}
	if len(ready) == 0 {
		return nil, &NoCapacityError{}
	}
	usable := make([]row, 0, len(ready))
	earliest := 0.0
	for _, r := range ready {
		if !r.paused && !d.quotaBlocked(r.uid) {
			usable = append(usable, r)
		}
		if r.pausedUntil > 0 && (earliest == 0 || r.pausedUntil < earliest) {
			earliest = r.pausedUntil
		}
	}
	if len(usable) == 0 {
		wall := &QuotaExhausted{}
		if earliest > 0 {
			wall.Earliest = earliest
			// Legacy: headers["Retry-After"] = str(max(1, int(retry_after))).
			seconds := float64(int(earliest - now))
			if seconds < 1 {
				seconds = 1
			}
			wall.RetryAfter = seconds
		}
		return nil, wall
	}
	seat := d.cursor % len(usable)
	d.cursor++
	return d.accounts[usable[seat].index], nil
}

// Gate is legacy _gate: hold the caller until this account's next allowed
// start (60 / max_rpm seconds after its previous one). One account's window
// never throttles another. The slot is reserved under the dispatcher mutex
// and the wait happens outside it.
func (d *PoolDispatcher) Gate(uid string) {
	interval := d.rpmInterval()
	d.mu.Lock()
	now := d.monoNow()
	last, seen := d.gateLast[uid]
	wait := 0.0
	if seen {
		wait = interval - (now - last)
	}
	if wait < 0 {
		wait = 0
	}
	// The next caller paces from when this slot actually starts.
	d.gateLast[uid] = now + wait
	d.mu.Unlock()
	if wait <= 0 {
		return
	}
	if d.Wait != nil {
		d.Wait(wait)
	} else {
		time.Sleep(time.Duration(wait * float64(time.Second)))
	}
}

// Park is legacy _park_account: stamp the row with the pause horizon (wall
// clock + 1800 s), persist the pool (a disk failure is swallowed: parking
// must not fail the turn), record the wall in the shared guard store when
// one is installed (balance 0, unit usd), and return the stamp.
func (d *PoolDispatcher) Park(account *Account) float64 {
	until := d.wallNow() + QuotaPauseSecs
	lock := account.lock()
	lock.Lock()
	account.QuotaPausedUntil = until
	lock.Unlock()
	// The state file may hold rows another process or a sibling renewal
	// wrote since this pool was loaded: merge this row's wall stamp into the
	// current file instead of writing a stale snapshot back over it.
	_ = d.pool.Update(account.UID, func(row *Account) { row.QuotaPausedUntil = until })
	if d.Quota != nil {
		zero := 0.0
		d.Quota.SetQuota(d.platform(), d.Policy.Realm, account.UID, &zero, "usd", nil)
	}
	return until
}

// exchangeFor picks the exchanger for one seat: the per-account factory
// when installed, the fixed seam otherwise.
func (d *PoolDispatcher) exchangeFor(account *Account) TokenExchanger {
	if d.ExchangerFor != nil {
		return d.ExchangerFor(account)
	}
	return d.Exchange
}

// isQuotaWall reports whether the classified error is the rolling free-usage
// wall: legacy raises errors.QuotaExhausted only for that verdict (class
// QUOTA_EXHAUSTED, action quota_reset); ordinary 429 rate limits never park
// the account and are returned as they are.
func isQuotaWall(err *UpstreamError) bool {
	if err == nil || err.Decision == nil {
		return false
	}
	return err.Decision.ErrorClass == classify.ClassQuota && err.Decision.Action == classify.ActionQuotaReset
}

// Stream serves one turn through the pool. Each iteration picks a seat,
// paces it, builds the per-turn Client view of that live row (pre-turn
// renewal and the 401 policy are that client's own) and sends. A free-usage
// wall parks the account and, unless every remaining usable account was
// already tried in this turn, rotates to the next seat; otherwise the last
// wall surfaces as the upstream error itself. Every other failure returns
// immediately.
func (d *PoolDispatcher) Stream(request contracts.CanonicalRequest, emit func(contracts.CanonicalEvent) error) error {
	tried := map[string]bool{}
	for {
		account, err := d.Pick()
		if err != nil {
			// Pool refusals are returned as their own types: *NoCapacityError
			// (503 no_capacity) and *QuotaExhausted (429 quota_exhausted with
			// the earliest reopen as Retry-After) are what the route presents.
			return err
		}
		d.Gate(account.UID)
		view := &Client{
			Live: account, Transport: d.Transport, Exchange: d.exchangeFor(account),
			Pool: d.pool, Now: d.NowMono,
			Egress: d.Egress, ProviderProxy: d.ProviderProxy, ProviderEgressID: d.ProviderEgressID,
			Siblings: d.exitSiblings,
		}
		upstreamErr := view.Stream(request, emit)
		if upstreamErr == nil {
			return nil
		}
		if !isQuotaWall(upstreamErr) {
			return upstreamErr
		}
		d.Park(account)
		tried[account.UID] = true
		remaining := d.UsableAccounts()
		if len(remaining) == 0 {
			return upstreamErr
		}
		allTried := true
		for uid := range remaining {
			if !tried[uid] {
				allTried = false
				break
			}
		}
		if allTried {
			return upstreamErr
		}
	}
}

// String names the dispatcher for logs.
func (d *PoolDispatcher) String() string {
	return fmt.Sprintf("grok pool (%d accounts)", len(d.accounts))
}
