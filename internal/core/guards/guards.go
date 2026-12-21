// Package guards — the cross-adapter RPM window and the quota-parking
// gate (legacy providers/guards.py lines 300-417). Shared by every
// native platform's stream path.
package guards

import (
	"sync"
	"time"
)

// CreditUnits names the units a credit floor can be expressed in. Trae
// reports usd, Kiro invocations, ZCode tokens — applying "keep 30
// credits" to those numbers would park or free the wrong accounts.
var CreditUnits = map[string]bool{
	"credit": true, "credits": true, "积分": true, "积分/月": true,
}

// RPMWindow is the per-account 60 s sliding request window.
type RPMWindow struct {
	mu      sync.Mutex
	entries map[string][]float64
	timeNow func() float64
}

// NewRPMWindow builds an empty window table on the monotonic clock.
func NewRPMWindow() *RPMWindow {
	return &RPMWindow{
		entries: map[string][]float64{},
		timeNow: func() float64 {
			return time.Since(monotonicEpoch).Seconds()
		},
	}
}

// monotonicEpoch is a process-start anchor for a monotonic clock read.
var monotonicEpoch = time.Now()

// Key builds the per-platform/realm/account window key.
func Key(platform, realm, uid string) string {
	return platform + "\x00" + realm + "\x00" + uid
}

// RPMAllows takes one slot in the 60 s window, or reports that the
// account is full. A zero (or negative) limit disables the gate.
func (w *RPMWindow) RPMAllows(platform, realm, uid string, limit int) bool {
	if limit <= 0 {
		return true
	}
	key := Key(platform, realm, uid)
	w.mu.Lock()
	defer w.mu.Unlock()
	moment := w.timeNow()
	window := []float64{}
	for _, stamp := range w.entries[key] {
		if moment-stamp < 60.0 {
			window = append(window, stamp)
		}
	}
	if len(window) >= limit {
		w.entries[key] = window
		return false
	}
	window = append(window, moment)
	w.entries[key] = window
	return true
}

// RPMGate gives the account up to budget seconds to find a free slot,
// returning false as soon as the budget runs out. A zero limit disables
// the gate (always allowed).
func (w *RPMWindow) RPMGate(platform, realm, uid string, limit int, budgetSeconds float64) bool {
	if limit <= 0 {
		return true
	}
	deadline := w.timeNow() + budgetSeconds
	for {
		if w.RPMAllows(platform, realm, uid, limit) {
			return true
		}
		if w.timeNow() >= deadline {
			return false
		}
		// Short, fixed wait: the window clears inside 60 s without an
		// operator, and the budget decides when waiting is no longer
		// worth it.
		time.Sleep(10 * time.Millisecond)
	}
}

// AgeAllForTest shifts every stamp into the past; only the test suite
// uses it to age an entry out of the window without waiting.
func (w *RPMWindow) AgeAllForTest(seconds float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for key, stamps := range w.entries {
		aged := make([]float64, 0, len(stamps))
		for _, stamp := range stamps {
			aged = append(aged, stamp-seconds)
		}
		w.entries[key] = aged
	}
}

// QuotaStore is the injected installed-limit store seam: unknown
// balances pass, a spent balance parks.
type QuotaStore interface {
	// QuotaRemaining returns the recorded balance, or nil if unknown.
	QuotaRemaining(platform, realm, uid string) (float64, bool)
	// QuotaUnit returns the unit of the recorded balance, "" if unknown.
	QuotaUnit(platform, realm, uid string) string
	// ReserveCredits returns the operator's credit floor for a platform.
	ReserveCredits(platform string) float64
}

// QuotaBlocked reports whether the recorded balance forbids another
// paid request. The floor is skipped when the balance is not in
// credits; such a pool is still protected from a spent balance (<= 0),
// which is unit-safe for every one of them.
func QuotaBlocked(store QuotaStore, platform, realm, uid string, reserve *float64) bool {
	remaining, known := store.QuotaRemaining(platform, realm, uid)
	if !known {
		return false
	}
	var floor float64
	if reserve != nil {
		floor = *reserve
	} else {
		floor = store.ReserveCredits(platform)
	}
	if floor <= 0 {
		return remaining <= 0
	}
	unit := store.QuotaUnit(platform, realm, uid)
	if unit != "" && !CreditUnits[unit] {
		// Different quantity: the floor cannot be expressed in this
		// unit.
		return remaining <= 0
	}
	return remaining <= floor
}
