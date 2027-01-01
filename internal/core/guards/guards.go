// Package guards — the cross-adapter RPM window and the quota-parking
// gate (legacy providers/guards.py lines 300-417). Shared by every
// native platform's stream path.
package guards

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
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

// QuotaState is the writable guard store behind QuotaBlocked (legacy
// providers/guards.py quota section: set_quota / quota_remaining /
// clear_quota). One shared JSON file holds the quota records; a record
// is keyed platform:realm:uid and carries the balance plus the unit it
// is denominated in.
type QuotaState struct {
	mu      sync.Mutex
	path    string
	rows    map[string]QuotaRecord
	ttl     map[string]float64
	nowFunc func() float64
	// extra holds the other top-level sections of the shared guard file
	// (legacy "bans"); they are written back untouched so this store never
	// erases a section it does not own.
	extra map[string]any
}

// QuotaRecord is one recorded balance.
type QuotaRecord struct {
	Remaining *float64 `json:"remaining"`
	Unit      string   `json:"unit,omitempty"`
	At        float64  `json:"at,omitempty"`
	ResetAt   float64  `json:"reset_at,omitempty"`
}

func quotaKey(platform, realm, uid string) string {
	if realm == "" {
		realm = "intl"
	}
	return platform + ":" + realm + ":" + uid
}

// NewQuotaState loads the guard store at path (missing or unreadable is an
// empty store). ttlByPlatform maps a platform to how long one recorded
// balance stays trustworthy; "*" is the default for unlisted platforms
// (legacy install_quota_ttl). A zero ttl keeps spent balances in memory
// only (the legacy default).
func NewQuotaState(path string, ttlByPlatform map[string]float64) *QuotaState {
	state := &QuotaState{
		path: path, rows: map[string]QuotaRecord{}, ttl: map[string]float64{},
		nowFunc: func() float64 { return float64(time.Now().UnixNano()) / 1e9 },
	}
	for platform, seconds := range ttlByPlatform {
		if seconds > 0 {
			state.ttl[platform] = seconds
		}
	}
	state.load()
	return state
}

func (s *QuotaState) ttlFor(platform string) float64 {
	if seconds, ok := s.ttl[platform]; ok {
		return seconds
	}
	return s.ttl["*"]
}

// SetNow replaces the wall clock (tests advance it without sleeping).
func (s *QuotaState) SetNow(now func() float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now != nil {
		s.nowFunc = now
	}
}

func (s *QuotaState) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := os.ReadFile(s.path)
	if err != nil || s.path == "" {
		return
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return
	}
	s.extra = map[string]any{}
	for key, value := range doc {
		if key != "quota" {
			s.extra[key] = value
		}
	}
	rows, ok := doc["quota"].(map[string]any)
	if !ok {
		return
	}
	now := s.nowFunc()
	for key, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			continue
		}
		remainingVal, ok := row["remaining"].(float64)
		if !ok {
			continue
		}
		at, _ := row["at"].(float64)
		platform := key
		if colon := strings.IndexByte(key, ':'); colon >= 0 {
			platform = key[:colon]
		}
		if ttl := s.ttlFor(platform); ttl > 0 && now-at > ttl {
			continue
		}
		record := QuotaRecord{Remaining: &remainingVal, At: at}
		if unit, ok := row["unit"].(string); ok {
			record.Unit = strings.ToLower(strings.TrimSpace(unit))
		}
		if reset, ok := row["reset_at"].(float64); ok && reset > 0 {
			record.ResetAt = reset
		}
		s.rows[key] = record
	}
}

func (s *QuotaState) saveLocked() {
	if s.path == "" {
		return
	}
	payload := map[string]any{}
	for key, value := range s.extra {
		payload[key] = value
	}
	payload["quota"] = s.rows
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(s.path), 0o755)
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, s.path)
}

// SetQuota records a balance (nil = unknown), the unit it is denominated
// in and an optional refill stamp. A spent balance is written to disk only
// when a ttl or a refill stamp gives it an end; otherwise it stays in
// memory (persisting it would park the account forever). A healthy reading
// retires a stale refill stamp.
func (s *QuotaState) SetQuota(platform, realm, uid string, remaining *float64, unit string, resetAt *float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := quotaKey(platform, realm, uid)
	record := s.rows[key]
	record.Remaining = remaining
	record.At = s.nowFunc()
	if unit != "" {
		record.Unit = strings.ToLower(strings.TrimSpace(unit))
	}
	if resetAt != nil && *resetAt > 0 {
		record.ResetAt = *resetAt
	} else if remaining != nil && *remaining > 0 {
		record.ResetAt = 0
	}
	s.rows[key] = record
	keeps := s.ttlFor(platform) > 0 || record.ResetAt > 0
	if remaining != nil && keeps {
		s.saveLocked()
	}
}

// QuotaRemaining returns the recorded balance (nil when unknown or stale).
// A recorded refill stamp ends a recorded zero even before the ttl lapses;
// the vendor's clock is the better answer. QuotaState satisfies
// guards.QuotaStore.
func (s *QuotaState) QuotaRemaining(platform, realm, uid string) (float64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := quotaKey(platform, realm, uid)
	record, ok := s.rows[key]
	if !ok || record.Remaining == nil {
		return 0, false
	}
	now := s.nowFunc()
	if *record.Remaining <= 0 && record.ResetAt > 0 && now >= record.ResetAt {
		delete(s.rows, key)
		return 0, false
	}
	if ttl := s.ttlFor(platform); ttl > 0 && record.At > 0 && now-record.At > ttl {
		delete(s.rows, key)
		return 0, false
	}
	return *record.Remaining, true
}

// QuotaUnit returns the unit of the recorded balance, "" if unknown.
func (s *QuotaState) QuotaUnit(platform, realm, uid string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[quotaKey(platform, realm, uid)].Unit
}

// ReserveCredits is the operator's credit floor for a platform (0 when no
// limit store was installed).
func (s *QuotaState) ReserveCredits(platform string) float64 { return 0 }

// ClearQuota forgets everything recorded for one account (a served turn is
// proof the wall is gone). Returns whether anything was dropped.
func (s *QuotaState) ClearQuota(platform, realm, uid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := quotaKey(platform, realm, uid)
	if _, ok := s.rows[key]; !ok {
		return false
	}
	delete(s.rows, key)
	s.saveLocked()
	return true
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

// PlatformUnit returns the unit last recorded for any account of platform
// (legacy guards._QUOTA_UNIT scan: first key starting with "<platform>:").
// Rows are examined in key order so a settings read is deterministic.
func (s *QuotaState) PlatformUnit(platform string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	prefix := platform + ":"
	keys := make([]string, 0, len(s.rows))
	for key := range s.rows {
		if strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if unit := s.rows[key].Unit; unit != "" {
			return unit
		}
	}
	return ""
}

// ReadQuotaUnit reads the shared guard file and returns platform's recorded
// balance unit, "" when the file or a unit is absent. The settings page only
// labels a field with this; it never triggers an upstream read.
func ReadQuotaUnit(path, platform string) string {
	if path == "" || platform == "" {
		return ""
	}
	return NewQuotaState(path, nil).PlatformUnit(platform)
}
