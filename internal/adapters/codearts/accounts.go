// Package codearts — P7 accounts slice: the STS credential state, the
// per-account seat, the stable session id, and the pool's pickle (legacy
// providers/codearts_native.py lines 135-232, 688-800, 1180-1190,
// 1548-1580, 1990-2020).
package codearts

import (
	"fmt"
	"strings"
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
}

// QuotaBlocked reports whether a spent plan must not be picked: the
// next turn would spend a round trip to learn what the console already
// recorded, while a sibling account sits idle (measured 2026-12-11).
type QuotaBlocked func(accountID string) bool

// Pick returns the next ready account, or an error naming what is
// missing. A spent plan is skipped, never picked.
func (p *Pool) Pick(blocked QuotaBlocked) (*Account, error) {
	ready := []*Account{}
	for _, account := range p.Accounts {
		if !account.CanServe() {
			continue
		}
		if blocked != nil && blocked(account.AccountID) {
			continue
		}
		ready = append(ready, account)
	}
	if len(ready) == 0 {
		return nil, fmt.Errorf(
			"没有可用的 CodeArts 账号：需要在控制台导入一个已登录的 " +
				"CodeArts Agent 账号（含 refresh_token 与 DPoP 私钥）",
		)
	}
	account := ready[p.cursor%len(ready)]
	p.cursor++
	return account, nil
}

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

// Seats keeps one budget per account id.
type Seats struct {
	budgets map[string]*Seat
}

// NewSeats builds an empty seat table.
func NewSeats() *Seats {
	return &Seats{budgets: map[string]*Seat{}}
}

// For returns (creating on first use) the seat for one account.
func (s *Seats) For(accountID string) *Seat {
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

var _ = strings.TrimSpace
