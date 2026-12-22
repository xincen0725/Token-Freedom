// Package egress — P8 egress-backoff slice: the per-exit transient-failure
// backoff (legacy vendor/wb_egress.py lines 25-90).
//
// Why this exists: the account-level breaker (wb_accounts.BREAKER_*) books
// "three consecutive hard failures" against the ACCOUNT — 30 minutes up,
// doubling to 6 hours. When the failure is transient jitter on the
// exit/link rather than the account itself, that ledger charges every
// account for one jitter: the field recorded 196 URLErrors over 4 hours
// knocking out 13 accounts (longest window ~3 h), leaving the pool nearly
// empty meanwhile.
//
// This module books that failure against the EXIT instead: every account
// on the same exit shares one counter, so one jitter costs one short
// global pause instead of N 30-minute breakers. The exit identity is
// egress_key() — the same key the connection pool uses, so "direct" is
// naturally one shared exit (12 accounts' failures land in one counter).
//
// The scale is the point: the account ladder is MINUTES (30 min up), the
// exit ladder is SECONDS (1 s up, doubling, capped at 15 s, with jitter).
// A few seconds of link jitter must not cost half an hour of downtime.
package egress

import (
	"math/rand"
	"sync"
	"time"
)

// EgressBackoffBase is the first jitter's backoff; every further jitter
// doubles it up to EgressBackoffMax.
const EgressBackoffBase = 1.0

// EgressBackoffMax is the ceiling of the exit backoff ladder.
const EgressBackoffMax = 15.0

// EgressStreakReset: longer than this since the last jitter and the streak
// starts a fresh round instead of continuing to double the old one.
const EgressStreakReset = 60.0

// EgressJitterLow and EgressJitterHigh bound the jitter ratio: the actual
// wait is 0.75–1.25 × the computed value, so requests do not all retry in
// lockstep.
const (
	EgressJitterLow  = 0.75
	EgressJitterHigh = 1.25
)

// TransientBackoff is the un-jittered wait after streak consecutive jitters
// on one exit.
func TransientBackoff(streak int) float64 {
	step := streak - 1
	if step < 0 {
		step = 0
	}
	if step > 20 {
		step = 20
	}
	value := EgressBackoffBase * float64(int64(1)<<uint(step))
	if value > EgressBackoffMax {
		return EgressBackoffMax
	}
	return value
}

// EgressBackoff tracks the per-exit streak and the last-hit instant. It is
// a type rather than package globals so tests can run in parallel and
// inject both the jitter and the clock; the legacy module-level functions
// are mirrored by the package-level Default functions below.
type EgressBackoff struct {
	mu    sync.Mutex
	state map[string][2]float64 // key -> [streak, last_hit_epoch]
	// Jitter applies the spread. Nil uses the random 0.75–1.25 ratio.
	Jitter func(wait float64) float64
	// Now returns the wall clock in seconds. Nil uses time.Now.
	Now func() float64
}

// NewEgressBackoff builds an empty tracker.
func NewEgressBackoff() *EgressBackoff {
	return &EgressBackoff{state: map[string][2]float64{}}
}

func (b *EgressBackoff) now(explicit *float64) float64 {
	if explicit != nil {
		return *explicit
	}
	if b.Now != nil {
		return b.Now()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

func (b *EgressBackoff) jitter(wait float64) float64 {
	if b.Jitter != nil {
		return b.Jitter(wait)
	}
	return JitterRatio(wait)
}

// JitterRatio is the legacy _jitter: uniform in [low, high] × wait. It is
// a named function so tests can replace it with a deterministic value (the
// legacy module's _jitter docstring says exactly that).
func JitterRatio(wait float64) float64 {
	return wait * (EgressJitterLow + rand.Float64()*(EgressJitterHigh-EgressJitterLow))
}

// NoteTransient records one exit-level transient failure and returns the
// backoff for this round (with jitter). The counter lives on the exit, not
// the account, so several accounts on one exit jittering together only
// lengthens this exit's pause instead of tripping each account's breaker.
func (b *EgressBackoff) NoteTransient(key string, now *float64) float64 {
	moment := b.now(now)
	b.mu.Lock()
	state, ok := b.state[key]
	if !ok || moment-state[1] > EgressStreakReset {
		state = [2]float64{0, moment}
	}
	state[0] += 1
	state[1] = moment
	b.state[key] = state
	b.mu.Unlock()
	return b.jitter(TransientBackoff(int(state[0])))
}

// NoteSuccess clears the exit's streak: same rule as the account-level
// note_success — success wipes the slate. The jitter is transient, and
// once this exit carries traffic again it must not keep carrying the old
// ladder.
func (b *EgressBackoff) NoteSuccess(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.state, key)
}

// Streak is the exit's current consecutive jitter count (tests and
// troubleshooting).
func (b *EgressBackoff) Streak(key string, now *float64) int {
	moment := b.now(now)
	b.mu.Lock()
	defer b.mu.Unlock()
	state, ok := b.state[key]
	if !ok || moment-state[1] > EgressStreakReset {
		return 0
	}
	return int(state[0])
}

// Reset clears every exit's state (tests).
func (b *EgressBackoff) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.state = map[string][2]float64{}
}

// defaultBackoff is the module-level tracker the package-level functions
// share, mirroring the legacy _state dict.
var defaultBackoff = NewEgressBackoff()

// NoteTransient is the package-level recording call (legacy
// note_transient(key, now=None)).
func NoteTransient(key string, now *float64) float64 {
	return defaultBackoff.NoteTransient(key, now)
}

// NoteSuccess is the package-level clear (legacy note_success(key)).
func NoteSuccess(key string) { defaultBackoff.NoteSuccess(key) }

// Streak is the package-level probe (legacy streak(key, now=None)).
func Streak(key string, now *float64) int { return defaultBackoff.Streak(key, now) }

// ResetBackoff clears the shared tracker (legacy reset()).
func ResetBackoff() { defaultBackoff.Reset() }
