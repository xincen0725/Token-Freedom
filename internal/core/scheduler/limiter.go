package scheduler

import (
	"errors"
	"sync"
	"time"
)

// SlidingWindowLimiter rate-limits per key over a sliding window. The clock
// is injectable for tests; the zero-config default is time.Now().UnixNano
// scaled to seconds... legacy used time.monotonic, whose Go equivalent is
// time.Since-based monotonic reading (time.Now on Linux is monotonic already,
// but a wall-clock Now is what time.Time arithmetic gives; keep it simple and
// use Unix nanos as seconds).
type clockFn func() float64

// MonotonicClock returns seconds from a monotonic source (time.Now().Sub on
// Linux reads the monotonic clock).
func MonotonicClock() func() float64 {
	start := time.Now()
	return func() float64 { return time.Since(start).Seconds() }
}

type SlidingWindowLimiter struct {
	window float64
	clock  clockFn
	events map[string][]float64
	mu     sync.Mutex
}

func NewSlidingWindowLimiter(windowSeconds float64, clock func() float64) (*SlidingWindowLimiter, error) {
	if windowSeconds <= 0 {
		return nil, errors.New("window_seconds must be positive")
	}
	if clock == nil {
		clock = MonotonicClock()
	}
	return &SlidingWindowLimiter{window: windowSeconds, clock: clock, events: map[string][]float64{}}, nil
}

func (l *SlidingWindowLimiter) prune(key string, now float64) ([]float64, bool) {
	events, ok := l.events[key]
	if !ok {
		return nil, false
	}
	cutoff := now - l.window
	idx := 0
	for idx < len(events) && events[idx] <= cutoff {
		idx++
	}
	if idx > 0 {
		events = events[idx:]
	}
	if len(events) == 0 {
		delete(l.events, key)
		return nil, false
	}
	l.events[key] = events
	return events, true
}

func (l *SlidingWindowLimiter) TryAcquire(key string, limit int, now *float64) bool {
	if limit <= 0 {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	timestamp := l.now(now)
	events, ok := l.prune(key, timestamp)
	if !ok {
		events = []float64{}
		l.events[key] = events
	}
	if len(events) >= limit {
		return false
	}
	l.events[key] = append(events, timestamp)
	return true
}

func (l *SlidingWindowLimiter) Remaining(key string, limit int, now *float64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	timestamp := l.now(now)
	events, ok := l.prune(key, timestamp)
	used := 0
	if ok {
		used = len(events)
	}
	left := limit - used
	if left < 0 {
		return 0
	}
	return left
}

// Refund undoes the most recent acquisition for a key.
func (l *SlidingWindowLimiter) Refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	events := l.events[key]
	if len(events) == 0 {
		return
	}
	events = events[:len(events)-1]
	if len(events) == 0 {
		delete(l.events, key)
		return
	}
	l.events[key] = events
}

func (l *SlidingWindowLimiter) Reset(key *string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if key == nil {
		l.events = map[string][]float64{}
		return
	}
	delete(l.events, *key)
}

func (l *SlidingWindowLimiter) now(explicit *float64) float64 {
	if explicit != nil {
		return *explicit
	}
	return l.clock()
}
