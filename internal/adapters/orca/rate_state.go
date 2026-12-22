// Package orca — P8 rate-state slice: persisting and restoring the sliding
// window so a restart does not release a fresh burst (legacy
// vendor/orca2api/rate_state.py lines 32-143).
//
// Three disciplines:
//
//  1. Only fingerprints are written; the credential itself appears nowhere in
//     the file.
//  2. Restoring can only shrink capacity, never invent it — what comes back
//     is the set of slots already spent.
//  3. Every entry is validated on the way in: a fingerprint the pool no
//     longer has is dropped, a timestamp that does not line up with the
//     current clock is dropped. A key rotation, a clock jump or a shrunken
//     pool therefore only means "some old state is forgotten", never "we
//     believe there is quota when there is none".
package orca

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// RateStateVersion is the file format version. A mismatch discards the file
// rather than guessing at an older shape.
const RateStateVersion = 1

// rateSkewFuture: a saved_at newer than now means the clock moved back.
const rateSkewFuture = 5.0

// rateSkewPast: anything older than a day cannot describe a live window.
const rateSkewPast = 24 * 3600.0

// RateState is one file's on-disk shape.
type RateState struct {
	Version int             `json:"version"`
	SavedAt float64         `json:"saved_at"`
	Window  float64         `json:"window"`
	Lanes   []RateStateLane `json:"lanes"`
}

// RateStateLane is one lane's persisted window.
type RateStateLane struct {
	Fingerprint   string    `json:"fingerprint"`
	Sent          []float64 `json:"sent"`
	CooldownUntil *float64  `json:"cooldown_until"`
}

// RateStateClocks carries the two clocks a save/load needs. Zero values fall
// back to the process clock; tests inject theirs.
type RateStateClocks struct {
	Mono func() float64
	Unix func() float64
}

func (c RateStateClocks) mono() float64 {
	if c.Mono != nil {
		return c.Mono()
	}
	return RateMonotonicNow()
}

func (c RateStateClocks) unix() float64 {
	if c.Unix != nil {
		return c.Unix()
	}
	return RateUnixNow()
}

// BuildRateStateDoc turns the pool's live window into the on-disk document.
// Monotonic instants are converted to unix stamps because a monotonic
// reading is meaningless in the next process.
func BuildRateStateDoc(pool *RatePool, clocks RateStateClocks) RateState {
	nowMono := clocks.mono()
	nowUnix := clocks.unix()
	lanes := []RateStateLane{}
	for _, state := range pool.ExportRateState() {
		sent := []float64{}
		for _, stamp := range state.Sent {
			sent = append(sent, roundRate(nowUnix-(nowMono-stamp), 3))
		}
		var cooldown *float64
		if state.CooldownUntil != nil {
			converted := roundRate(nowUnix+(*state.CooldownUntil-nowMono), 3)
			cooldown = &converted
		}
		lanes = append(lanes, RateStateLane{
			Fingerprint: state.Fingerprint, Sent: sent, CooldownUntil: cooldown,
		})
	}
	return RateState{
		Version: RateStateVersion,
		SavedAt: roundRate(nowUnix, 3),
		Window:  pool.Window(),
		Lanes:   lanes,
	}
}

// SaveRateState atomically writes the pool's window state. A failure is
// logged by the caller, never raised into the request path.
func SaveRateState(pool *RatePool, path string, clocks RateStateClocks) error {
	doc := BuildRateStateDoc(pool, clocks)
	payload, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RateStateLoad is what happened when a file was poured back in: the lanes
// restored and, when nothing was, why.
type RateStateLoad struct {
	Restored int
	Reason   string
}

// LoadRateState pours path back into pool and reports how many lanes took.
func LoadRateState(pool *RatePool, path string, clocks RateStateClocks) RateStateLoad {
	raw, err := os.ReadFile(path)
	if err != nil {
		return RateStateLoad{Reason: "missing"}
	}
	var doc RateState
	if json.Unmarshal(raw, &doc) != nil {
		return RateStateLoad{Reason: "unreadable"}
	}
	if doc.Version != RateStateVersion {
		return RateStateLoad{Reason: "version mismatch"}
	}
	nowMono := clocks.mono()
	nowUnix := clocks.unix()
	savedAt := doc.SavedAt
	elapsed := nowUnix - savedAt
	if savedAt <= 0 || elapsed < -rateSkewFuture || elapsed > rateSkewPast {
		return RateStateLoad{Reason: "clock skew"}
	}
	window := pool.Window()
	restored := 0
	for _, lane := range doc.Lanes {
		if lane.Fingerprint == "" {
			continue
		}
		sent := []float64{}
		for _, stamp := range lane.Sent {
			mono := nowMono - (nowUnix - stamp)
			if nowMono-mono >= 0 && nowMono-mono < window {
				sent = append(sent, mono)
			}
		}
		var cooldown *float64
		if lane.CooldownUntil != nil {
			if left := *lane.CooldownUntil - nowUnix; left > 0 {
				value := nowMono + left
				cooldown = &value
			}
		}
		if pool.RestoreRateState(lane.Fingerprint, sent, cooldown) {
			restored++
		}
	}
	return RateStateLoad{Restored: restored}
}

// RateStateSaver is the periodic writer: Stop closes it and the goroutine
// exits. The interval floor is one second — a tighter period would spend
// more time marshalling than the state is worth.
type RateStateSaver struct {
	stop chan struct{}
	done chan struct{}
	once sync.Once
}

// StartRateStateSaver starts the background writer over pool.
func StartRateStateSaver(pool *RatePool, path string, interval float64, clocks RateStateClocks) *RateStateSaver {
	if interval < 1.0 {
		interval = 1.0
	}
	saver := &RateStateSaver{stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(saver.done)
		ticker := time.NewTicker(time.Duration(interval * float64(time.Second)))
		defer ticker.Stop()
		for {
			select {
			case <-saver.stop:
				return
			case <-ticker.C:
				_ = SaveRateState(pool, path, clocks)
			}
		}
	}()
	return saver
}

// Stop ends the background writer and waits for it to leave.
func (s *RateStateSaver) Stop() {
	if s == nil {
		return
	}
	s.once.Do(func() { close(s.stop) })
	<-s.done
}
