// Package compactionguard ports the legacy core/compaction_guard.py: a
// one-way flag that stops compaction from compacting its own summary.
//
// The legacy module used contextvars because the gateway serves concurrent
// requests. Go has no goroutine-local storage, so the flag is carried
// explicitly as a Scope owned by the one summariser turn that sets it — a
// process-level boolean would suppress compaction for every in-flight turn
// while one summary was being generated.
package compactionguard

import "sync/atomic"

// Scope is one in-flight summariser turn's suppression flag.
type Scope struct {
	suppressed atomic.Bool
}

// Suppressed reports whether this scope is a summariser turn.
func (s *Scope) Suppressed() bool {
	if s == nil {
		return false
	}
	return s.suppressed.Load()
}

// Suppressing runs fn with compaction disabled for this scope only. The flag
// is one-way inside the block: nothing in fn re-enables it; only the deferred
// clear when fn returns does.
func (s *Scope) Suppressing(fn func()) {
	if s == nil {
		fn()
		return
	}
	previous := s.suppressed.Swap(true)
	defer s.suppressed.Store(previous)
	fn()
}
