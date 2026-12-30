// Package codearts — P7 accounts slice: the STS credential state, the
// per-account seat, the stable session id, and the pool's pickle (legacy
// providers/codearts_native.py lines 135-232, 688-800, 1180-1190,
// 1548-1580, 1990-2020).
package codearts

import (
	"sync"
	"time"
)

// RenewMarginSec: renew this long before expiry so a stream cannot start
// on a dying token.
const RenewMarginSec = 300.0

// MaxSessions is the per-account concurrency seat budget.
const MaxSessions = 2

// UID is the account id, the ledger key (transport.go owns the Account
// struct; this file owns the account-face behaviour).
func (a *Account) UID() string { return a.AccountID }

// Renewable: whether a refresh attempt could still succeed — token AND
// DPoP key present, and no recorded verdict.
func (a *Account) Renewable() bool {
	return a.RefreshToken != "" && a.HasDpop && !a.RefreshRevoked
}

// Expired: whether the STS credential needs renewing before the next
// call. A missing access key or missing expiry counts as expired: every
// code path then renews once, cheaper than a request certain to be
// refused.
func (a *Account) Expired() bool {
	if a.AccessKey == "" || a.SecretKey == "" || a.SecurityToken == "" {
		return true
	}
	if a.ExpiresAt == 0 {
		return true
	}
	return a.ExpiresAt-RenewMarginSec <= float64(time.Now().UnixNano())/1e9
}

// CanServe: enabled AND renewable.
func (a *Account) CanServe() bool { return a.Enabled && a.Renewable() }

// Pool is the round-robin picker with a quota blocker filter.
type Pool struct {
	Accounts []*Account
	cursor   int
	// Now, when non-nil, is the wall clock used for the credit-cool test
	// (nil reads time.Now). Tests inject it to move past a park without
	// sleeping.
	Now func() float64
	// Snapshot, when non-nil, reads a row under its owner's lock so the
	// pick predicate never races a concurrent renewal or credit park. The
	// pointer returned by Pick is still the live account.
	Snapshot func(account *Account) Account
}

// QuotaBlocked reports whether a spent plan must not be picked: the
// next turn would spend a round trip to learn what the console already
// recorded, while a sibling account sits idle (measured 2026-12-11).
type QuotaBlocked func(accountID string) bool

func (p *Pool) now() float64 {
	if p.Now != nil {
		return p.Now()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

// NoCapacityMessage is the legacy NoCapacity text raised when nothing can
// serve: an empty or all-disabled pool, or every account parked on credits
// before this turn probed anyone.
const NoCapacityMessage = "没有可用的 CodeArts 账号：需要在控制台导入一个已登录的 " +
	"CodeArts Agent 账号（含 refresh_token 与 DPoP 私钥）"

// Pick returns the next ready account, or the legacy no-capacity message.
// A spent plan is skipped, never picked. An account parked on the credit
// wall (credit_cool_until in the future) is skipped too; an expired park
// falls out by itself. exclude names accounts already probed this turn.
func (p *Pool) Pick(blocked QuotaBlocked, exclude ...string) (*Account, error) {
	return p.pickAt(p.now(), blocked, exclude)
}

func (p *Pool) pickAt(now float64, blocked QuotaBlocked, exclude []string) (*Account, error) {
	tried := map[string]bool{}
	for _, id := range exclude {
		tried[id] = true
	}
	ready := []*Account{}
	for _, account := range p.Accounts {
		view := account
		if p.Snapshot != nil {
			copied := p.Snapshot(account)
			view = &copied
		}
		if !view.CanServe() {
			continue
		}
		if view.CreditCoolUntil != 0 && view.CreditCoolUntil > now {
			continue
		}
		if tried[view.AccountID] {
			continue
		}
		if blocked != nil && blocked(view.AccountID) {
			continue
		}
		ready = append(ready, account)
	}
	if len(ready) == 0 {
		return nil, &noCapacitySignal{}
	}
	account := ready[p.cursor%len(ready)]
	p.cursor++
	return account, nil
}

// noCapacitySignal is Pool's internal "nothing ready" answer; PoolDispatcher
// turns it into the typed no_capacity error.
type noCapacitySignal struct{}

func (*noCapacitySignal) Error() string { return NoCapacityMessage }

// FindAccount mirrors the console lookup by exact id.
func (p *Pool) FindAccount(accountID string) *Account {
	for _, account := range p.Accounts {
		if account.AccountID == accountID {
			return account
		}
	}
	return nil
}

// SessionIDFor lives in transport.go (P6): a stable session id per
// credential. Derived rather than random: the upstream counts concurrent
// sessions by this value, so a random one per request exhausts the seat
// budget in a few calls and every turn answers TM.00001041.

// Seat is the per-account concurrency budget.
type Seat struct {
	available chan struct{}
}

// NewSeat builds a seat budget of MaxSessions.
func NewSeat() *Seat {
	seat := &Seat{available: make(chan struct{}, MaxSessions)}
	for index := 0; index < MaxSessions; index++ {
		seat.available <- struct{}{}
	}
	return seat
}

// Take occupies one seat, non-blocking; false means the budget is spent.
func (s *Seat) Take() bool {
	select {
	case <-s.available:
		return true
	default:
		return false
	}
}

// Release returns one seat.
func (s *Seat) Release() {
	select {
	case s.available <- struct{}{}:
	default:
	}
}

// Acquire waits up to wait for one seat; false means the whole wait passed
// with the budget still spent. It is the blocking counterpart of Take and the
// Go form of legacy `await asyncio.wait_for(seat.acquire(), timeout=WAIT)`:
// the seat is refunded exactly when acquired is true, so the caller's
// `defer if acquired { seat.Release() }` is the legacy finally block.
func (s *Seat) Acquire(wait time.Duration) (acquired bool) {
	select {
	case <-s.available:
		return true
	default:
	}
	if wait <= 0 {
		return false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-s.available:
		return true
	case <-timer.C:
		return false
	}
}

// Seats keeps one budget per account id. Production turns call For from
// concurrent goroutines, so the table carries its own mutex.
type Seats struct {
	mu      sync.Mutex
	budgets map[string]*Seat
}

// NewSeats builds an empty seat table.
func NewSeats() *Seats {
	return &Seats{budgets: map[string]*Seat{}}
}

// For returns (creating on first use) the seat for one account.
func (s *Seats) For(accountID string) *Seat {
	s.mu.Lock()
	defer s.mu.Unlock()
	seat, ok := s.budgets[accountID]
	if !ok {
		seat = NewSeat()
		s.budgets[accountID] = seat
	}
	return seat
}

// EnsureFreshDecision is the outcome of the in-place renewal gate.
type EnsureFreshDecision struct {
	Renewed bool
	Err     error
}

// EnsureFresh renews under this account's lock, re-checking after
// acquiring it: two turns can both see an expired credential, and
// without the re-check the second renews with the token the first
// already rotated — a replay.
func EnsureFresh(account *Account, lock *Lock, renew func(*Account) error) EnsureFreshDecision {
	if !account.Expired() {
		return EnsureFreshDecision{}
	}
	lock.Lock()
	defer lock.Unlock()
	if !account.Expired() {
		return EnsureFreshDecision{}
	}
	if err := renew(account); err != nil {
		return EnsureFreshDecision{Err: err}
	}
	return EnsureFreshDecision{Renewed: true}
}

// Lock is a minimal per-account mutex wrapper (the pool keeps one per
// account id).
type Lock struct{ inner chan struct{} }

// NewLock builds an unlocked per-account lock.
func NewLock() *Lock { return &Lock{inner: make(chan struct{}, 1)} }

// Lock acquires; Unlock releases.
func (l *Lock) Lock()   { l.inner <- struct{}{} }
func (l *Lock) Unlock() { <-l.inner }
