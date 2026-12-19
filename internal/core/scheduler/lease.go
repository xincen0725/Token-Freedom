// Package scheduler ports the legacy scheduler/ decision layer (P2 module
// #3, part 1): leases, sliding-window limiting, session affinity, cooldown
// policy, account scoring and the account pool. The store dependency is an
// interface so the core stays free of any SQLite wiring.
package scheduler

import "sync"

// LeaseManager tracks in-flight leases per account. Leases are deliberately
// not persisted: a restart must not leave accounts permanently blocked.
type LeaseManager struct {
	mu       sync.Mutex
	inflight map[string]int
}

func NewLeaseManager() *LeaseManager {
	return &LeaseManager{inflight: map[string]int{}}
}

func (m *LeaseManager) Available(accountID string, limit int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inflight[accountID] < limit
}

func (m *LeaseManager) Acquire(accountID string, limit int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inflight[accountID] >= limit {
		return false
	}
	m.inflight[accountID]++
	return true
}

func (m *LeaseManager) Release(accountID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inflight[accountID] <= 1 {
		delete(m.inflight, accountID)
		return
	}
	m.inflight[accountID]--
}

func (m *LeaseManager) Inflight(accountID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inflight[accountID]
}

func (m *LeaseManager) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.inflight = map[string]int{}
}
