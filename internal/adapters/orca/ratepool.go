// Package orca — P8 rate-pool slice: the account-lane rate base from the
// vendored orca2api pool (legacy vendor/orca2api/pool.py lines 29-319).
//
// Three deliberate choices carried over verbatim:
//
//  1. Sliding window, not a token bucket. The upstream accounts per rolling
//     60 s; a bucket refills by average rate and lets a caller spend two
//     minutes of quota inside one, so the bucket still grants while the
//     upstream already answers 429.
//  2. The window is 61 s, not 60. Delivery jitter between our grant and the
//     upstream's receipt means a request pinned to the boundary can land in
//     the next window together with its predecessor; one extra second eats
//     the margin at a cost of ~1.6% peak throughput.
//  3. A disabled lane stays in the pool as a pure state carrier. It keeps
//     its spent stamps and cooldown, it is just never granted. Otherwise
//     disable-then-enable across two rebuilds would resurrect it with a
//     clean window while the upstream still remembers the first one.
//
// Carriers sort after the live lanes: Len/capacity/stats never see them.
package orca

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"sort"
	"sync"
	"time"
)

// RateWindowSeconds is the upstream's 60 s rolling window plus a one-second
// delivery-jitter margin.
const RateWindowSeconds = 61.0

// GrantGapSeconds is the minimum gap between grants: a cold pool can dump
// its whole RPM at once, and a few hundred simultaneous connects is a
// thundering herd upstream. 25 ms is 2400/min, far above any real pool's
// total RPM. Consumed by the dispatcher (dispatch.py), not by the pool.
const GrantGapSeconds = 0.025

// RateFingerprint is the stable label for a credential: state on disk and
// session affinity only ever carry the fingerprint, never the secret.
func RateFingerprint(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])[:16]
}

// LaneSpec is one lane's blueprint. Enabled=false makes it a pure carrier.
type LaneSpec struct {
	Key     string
	RPM     int
	Enabled bool
}

// SpecFingerprint is the lane's fingerprint. The key is already in the
// account-fingerprint domain by the time it enters a pool, so it is not
// hashed twice — otherwise it would stop matching the account pool's
// lookup and session affinity.
func (s LaneSpec) SpecFingerprint() string { return s.Key }

// LaneStat is the single-lane instant view the panel shows.
type LaneStat struct {
	Key        string
	RPM        int
	InWindow   int
	CooldownMS int
	Enabled    bool
}

// RateReservation is one reservation's outcome: either it may send now, or
// it is told how long to wait.
type RateReservation struct {
	Ready       bool
	Lane        int
	Key         string
	Fingerprint string
	Stamp       float64
	Sticky      bool
	Wait        float64
}

// Lane is one lane's mutable state. The stamp table and the cooldown share
// one lock so a read-modify-write cannot race.
type Lane struct {
	mu            sync.Mutex
	key           string
	rpm           int
	fp            string
	sent          []float64
	cooldownUntil float64
}

func newLane(spec LaneSpec) *Lane {
	rpm := spec.RPM
	if rpm < 1 {
		rpm = 1
	}
	return &Lane{key: spec.Key, rpm: rpm, fp: spec.SpecFingerprint(), sent: []float64{}}
}

func (l *Lane) trimLocked(now, window float64) {
	cut := 0
	for cut < len(l.sent) && now-l.sent[cut] >= window {
		cut++
	}
	if cut > 0 {
		l.sent = append([]float64{}, l.sent[cut:]...)
	}
}

func (l *Lane) tryTake(now, window float64, sticky bool) (RateReservation, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cooldownUntil > now {
		return RateReservation{}, false
	}
	l.trimLocked(now, window)
	if len(l.sent) < l.rpm {
		l.sent = append(l.sent, now)
		return RateReservation{
			Ready: true, Lane: -1, Key: l.key, Fingerprint: l.fp,
			Stamp: now, Sticky: sticky,
		}, true
	}
	return RateReservation{}, false
}

// readyAt is the next moment this lane has quota: the later of the window
// release and the cooldown end. Legacy returns now whenever the window has
// room even if the lane is cooling — kept verbatim; tryTake is what
// actually enforces the cooldown.
func (l *Lane) readyAt(now, window float64) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trimLocked(now, window)
	if len(l.sent) < l.rpm {
		return now
	}
	releaseAt := l.sent[len(l.sent)-l.rpm] + window
	if l.cooldownUntil > releaseAt {
		return l.cooldownUntil
	}
	return releaseAt
}

func (l *Lane) inWindow(now, window float64) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	count := 0
	for _, stamp := range l.sent {
		if now-stamp < window {
			count++
		}
	}
	return count
}

func (l *Lane) cooldownRemaining(now float64) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	if left := l.cooldownUntil - now; left > 0 {
		return left
	}
	return 0
}

func (l *Lane) penalize(seconds, now float64) {
	until := now + seconds
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cooldownUntil < until {
		l.cooldownUntil = until
	}
}

// refund gives back a slot that never went upstream (the client
// disconnected while queued). A request that really was sent can never be
// refunded: sent is the rate window's ledger, and taking it back would tell
// the pool we never sent it, so the next reservation would immediately hand
// this lane another slot and the window would exceed rpm.
func (l *Lane) refund(stamp float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.sent) - 1; i >= 0; i-- {
		if l.sent[i] == stamp {
			l.sent = append(l.sent[:i], l.sent[i+1:]...)
			return
		}
	}
}

type laneExport struct {
	sent  []float64
	until *float64
}

func (l *Lane) export(now float64) laneExport {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := laneExport{sent: append([]float64{}, l.sent...)}
	if l.cooldownUntil > now {
		until := l.cooldownUntil
		out.until = &until
	}
	return out
}

func (l *Lane) restore(sent []float64, cooldownUntil *float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append([]float64{}, sent...)
	if cooldownUntil != nil && *cooldownUntil > l.cooldownUntil {
		l.cooldownUntil = *cooldownUntil
	}
}

// RatePool is a set of lanes. It is immutable after construction; a change
// builds a new pool through a handle and swaps the whole thing in.
type RatePool struct {
	window float64
	lanes  []*Lane
	active int
	clock  func() float64
}

// NewRatePool builds a pool over specs, carrying the still-live window and
// cooldown state over from old when one is given. clock may be nil.
func NewRatePool(specs []LaneSpec, old *RatePool, window float64) *RatePool {
	if window <= 0 {
		window = RateWindowSeconds
	}
	ordered := append([]LaneSpec{}, specs...)
	sort.SliceStable(ordered, func(i, j int) bool {
		return ordered[i].Enabled && !ordered[j].Enabled
	})
	pool := &RatePool{window: window, lanes: []*Lane{}, clock: RateMonotonicNow}
	if old != nil {
		pool.clock = old.clock
	}
	now := pool.clock()
	for _, spec := range ordered {
		lane := newLane(spec)
		if old != nil {
			if prev := old.byKey(spec.Key); prev != nil {
				state := prev.export(now)
				live := []float64{}
				for _, stamp := range state.sent {
					if now-stamp < window {
						live = append(live, stamp)
					}
				}
				lane.restore(live, state.until)
			}
		}
		pool.lanes = append(pool.lanes, lane)
	}
	for _, spec := range specs {
		if spec.Enabled {
			pool.active++
		}
	}
	return pool
}

// SetClock replaces the monotonic source. Tests only.
func (p *RatePool) SetClock(clock func() float64) {
	if clock != nil {
		p.clock = clock
	}
}

// Window returns the rolling window this pool enforces.
func (p *RatePool) Window() float64 { return p.window }

func (p *RatePool) byKey(key string) *Lane {
	for _, lane := range p.lanes {
		if lane.key == key {
			return lane
		}
	}
	return nil
}

// Len is the number of grantable lanes; carriers are invisible.
func (p *RatePool) Len() int { return p.active }

// CapacityRPM is the sum of the live lanes' rpm.
func (p *RatePool) CapacityRPM() int {
	total := 0
	for _, lane := range p.lanes[:p.active] {
		total += lane.rpm
	}
	return total
}

// RPMs is the live lanes' rpm, in pool order.
func (p *RatePool) RPMs() []int {
	out := make([]int, 0, p.active)
	for _, lane := range p.lanes[:p.active] {
		out = append(out, lane.rpm)
	}
	return out
}

// LaneOfFingerprint finds the live lane index carrying fp.
func (p *RatePool) LaneOfFingerprint(fp string) (int, bool) {
	for index, lane := range p.lanes[:p.active] {
		if lane.fp == fp {
			return index, true
		}
	}
	return 0, false
}

// Stats is the panel's per-lane view over the live lanes only.
func (p *RatePool) Stats() []LaneStat {
	now := p.clock()
	out := make([]LaneStat, 0, p.active)
	for _, lane := range p.lanes[:p.active] {
		out = append(out, LaneStat{
			Key:        lane.key,
			RPM:        lane.rpm,
			InWindow:   lane.inWindow(now, p.window),
			CooldownMS: int(lane.cooldownRemaining(now) * 1000),
			Enabled:    true,
		})
	}
	return out
}

// Reserve takes a slot. preferFP pins that lane when it has quota (it keeps
// the prefix cache warm); otherwise the least-loaded lane wins.
func (p *RatePool) Reserve(preferFP string) RateReservation {
	now := p.clock()
	if preferFP != "" {
		if index, ok := p.LaneOfFingerprint(preferFP); ok {
			if taken, ok := p.lanes[index].tryTake(now, p.window, true); ok {
				taken.Lane = index
				return taken
			}
		}
	}
	type candidate struct{ load, index int }
	candidates := []candidate{}
	bestWait := p.window
	for index, lane := range p.lanes[:p.active] {
		at := lane.readyAt(now, p.window)
		if at <= now {
			candidates = append(candidates, candidate{lane.inWindow(now, p.window), index})
			continue
		}
		if wait := at - now; wait < bestWait {
			bestWait = wait
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].load != candidates[j].load {
			return candidates[i].load < candidates[j].load
		}
		return candidates[i].index < candidates[j].index
	})
	for _, pick := range candidates {
		if taken, ok := p.lanes[pick.index].tryTake(now, p.window, false); ok {
			taken.Lane = pick.index
			return taken
		}
	}
	wait := bestWait
	if wait < 0 {
		wait = 0
	}
	return RateReservation{Ready: false, Lane: -1, Wait: wait}
}

// Release closes out one reservation: refund says it never reached the
// upstream. A slot that really was sent needs no work — its stamp entered
// sent at reserve time and slides out by itself, and leaving it there is
// exactly what makes in-window load, and therefore the next pick, honest.
func (p *RatePool) Release(lane int, stamp float64, refund bool) {
	if lane < 0 || lane >= len(p.lanes) {
		return
	}
	if refund {
		p.lanes[lane].refund(stamp)
	}
}

// Penalize cools one lane down for seconds.
func (p *RatePool) Penalize(lane int, seconds float64) {
	if lane < 0 || lane >= len(p.lanes) || seconds <= 0 {
		return
	}
	p.lanes[lane].penalize(seconds, p.clock())
}

// RateLaneState is one lane's persisted window state, keyed by fingerprint.
type RateLaneState struct {
	Fingerprint   string
	Sent          []float64
	CooldownUntil *float64
}

// ExportRateState snapshots the live lanes' window state for the disk.
func (p *RatePool) ExportRateState() []RateLaneState {
	now := p.clock()
	out := make([]RateLaneState, 0, p.active)
	for _, lane := range p.lanes[:p.active] {
		state := lane.export(now)
		live := []float64{}
		for _, stamp := range state.sent {
			if now-stamp < p.window {
				live = append(live, stamp)
			}
		}
		out = append(out, RateLaneState{Fingerprint: lane.fp, Sent: live, CooldownUntil: state.until})
	}
	return out
}

// RestoreRateState pours one lane's state back in; false when the pool has
// no live lane with that fingerprint any more.
func (p *RatePool) RestoreRateState(fp string, sent []float64, cooldownUntil *float64) bool {
	index, ok := p.LaneOfFingerprint(fp)
	if !ok {
		return false
	}
	p.lanes[index].restore(sent, cooldownUntil)
	return true
}

// RatePoolHandle is the swappable handle. Read paths call Get and use the
// one snapshot for the whole request.
type RatePoolHandle struct {
	mu   sync.Mutex
	pool *RatePool
}

// NewRatePoolHandle wraps a pool in a handle.
func NewRatePoolHandle(pool *RatePool) *RatePoolHandle {
	return &RatePoolHandle{pool: pool}
}

// Get returns the consistent snapshot.
func (h *RatePoolHandle) Get() *RatePool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pool
}

// Swap builds a new pool that carries the old one's live state, installs
// it, and returns it.
func (h *RatePoolHandle) Swap(specs []LaneSpec) *RatePool {
	h.mu.Lock()
	defer h.mu.Unlock()
	fresh := NewRatePool(specs, h.pool, h.pool.Window())
	fresh.SetClock(h.pool.clock)
	h.pool = fresh
	return fresh
}

// RateMonotonicNow is the seconds-since-process-start monotonic reading,
// the practical equivalent of legacy time.monotonic. Wall-clock instants
// cannot cross a process boundary, which is why the on-disk state stores
// unix stamps and converts on the way in.
var rateProcessStart = time.Now()

// RateMonotonicNow returns the monotonic clock in seconds.
func RateMonotonicNow() float64 { return time.Since(rateProcessStart).Seconds() }

// RateUnixNow is the wall clock in seconds with sub-second precision.
func RateUnixNow() float64 { return float64(time.Now().UnixNano()) / 1e9 }

func roundRate(value float64, places int) float64 {
	scale := math.Pow(10, float64(places))
	return math.Round(value*scale) / scale
}
