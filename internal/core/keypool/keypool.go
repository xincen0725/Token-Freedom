// Package keypool ports the legacy providers/keypool.py (P2 module #3,
// part 2): many credentials behind one provider, least-loaded-first
// selection with least-recently-sent tie-break, per-key cooldowns, and a
// route-level breaker. All clocks injectable; cooldown persistence to disk
// is optional via the state path.
package keypool

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// WINDOW_SECONDS is the NIM-style rolling window with a one-second
// delivery-jitter margin.
const (
	WindowSeconds          = 61.0
	DefaultCooldownSeconds = 60.0
	BreakerThreshold       = 5
	BreakerWindow          = 60.0
	BreakerRecovery        = 30.0
)

// BreakerState is the route-level circuit breaker state.
type BreakerState string

const (
	BreakerClosed   BreakerState = "closed"
	BreakerOpen     BreakerState = "open"
	BreakerHalfOpen BreakerState = "half_open"
)

// QuotaHeaders lists the budget headers in preference order:
// (unit, period, remaining, limit, reset, used).
var quotaHeaders = []struct{ unit, period, remaining, limit, reset, used string }{
	{"usd", "daily", "x-ratelimit-remaining-user-daily-usd", "x-ratelimit-limit-user-daily-usd", "x-ratelimit-reset-user-daily-usd", "x-ratelimit-used-user-daily-usd"},
	{"usd", "period", "x-ratelimit-remaining-user-budget-usd", "x-ratelimit-limit-user-budget-usd", "x-ratelimit-reset-user-budget-usd", "x-ratelimit-used-user-budget-usd"},
	{"tokens", "window", "x-ratelimit-remaining-tokens", "x-ratelimit-limit-tokens", "x-ratelimit-reset-tokens", ""},
	{"requests", "window", "x-ratelimit-remaining-requests", "x-ratelimit-limit-requests", "x-ratelimit-reset-requests", ""},
	{"credits", "window", "x-ratelimit-remaining-credits", "x-ratelimit-limit-credits", "x-ratelimit-reset-credits", ""},
}

func headerNumber(headers map[string]string, name string) *float64 {
	if name == "" || headers == nil {
		return nil
	}
	raw := strings.TrimSpace(headers[name])
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil
	}
	return &value
}

// ParseQuotaHeaders reads the first budget family the response carries.
func ParseQuotaHeaders(headers map[string]string) map[string]any {
	if headers == nil {
		return map[string]any{}
	}
	for _, entry := range quotaHeaders {
		remaining := headerNumber(headers, entry.remaining)
		if remaining == nil {
			continue
		}
		out := map[string]any{
			"unit": entry.unit, "period": entry.period, "remaining": *remaining,
		}
		if limit := headerNumber(headers, entry.limit); limit != nil {
			out["limit"] = *limit
		}
		if reset := headerNumber(headers, entry.reset); reset != nil {
			out["reset_at"] = *reset
		}
		if used := headerNumber(headers, entry.used); used != nil {
			out["used"] = *used
		}
		return out
	}
	return map[string]any{}
}

// ResetSeconds returns seconds until the budget headers say the balance
// comes back; the longest surviving family wins.
func ResetSeconds(headers map[string]string) *float64 {
	if headers == nil {
		return nil
	}
	var longest *float64
	for _, entry := range quotaHeaders {
		if entry.reset == "" {
			continue
		}
		stamp := headerNumber(headers, entry.reset)
		if stamp == nil {
			continue
		}
		value := *stamp
		if value > 1e11 { // milliseconds, as some gateways send
			value /= 1000.0
		}
		wait := value - UnixNow()
		if wait <= 0 {
			continue
		}
		if longest == nil || wait > *longest {
			longest = &wait
		}
	}
	return longest
}

// KeyLane is one credential and what is known about it.
type KeyLane struct {
	Key string
	RPM int
	// A disabled key stays in the pool as a state carrier.
	Enabled  bool
	EgressID string
	// Send timestamps still inside the window, oldest first.
	Sent           []float64
	CooldownUntil  float64
	CooldownReason string
	CooldownDetail string
	// The upstream's own budget headers, last seen on this key.
	Quota    map[string]any
	QuotaAt  float64
	LastSent float64
}

// Fingerprint is a stable label that is not the credential.
func (l *KeyLane) Fingerprint() string {
	text := l.Key
	if len(text) > 8 {
		return "…" + text[len(text)-4:]
	}
	return "…"
}

// Reservation is a granted slot.
type Reservation struct {
	Lane  int
	Stamp float64
}

// KeyPool holds keys for one provider and the limits that apply. acquire
// never blocks: it grants a lane or says how long the caller must wait.
type KeyPool struct {
	mu              sync.Mutex
	clock           func() float64
	cooldownSeconds float64
	lanes           []*KeyLane
	statePath       string
	failures        []float64
	breaker         BreakerState
	openedAt        float64
	probing         bool
}

// NewKeyPool builds a pool over keys; lanes carries per-key settings. All
// clocks are monotonic; statePath (optional) persists cooldowns as wall-clock.
func NewKeyPool(keys []string, rpm int, clock func() float64, cooldownSeconds float64, lanes map[string]*KeyLane, statePath string) *KeyPool {
	if clock == nil {
		clock = MonotonicNow
	}
	if cooldownSeconds <= 0 {
		cooldownSeconds = DefaultCooldownSeconds
	}
	pool := &KeyPool{clock: clock, cooldownSeconds: cooldownSeconds, statePath: statePath, breaker: BreakerClosed}
	pool.Rebuild(keys, rpm, lanes)
	return pool
}

func (p *KeyPool) Rebuild(keys []string, rpm int, lanes map[string]*KeyLane) {
	p.mu.Lock()
	defer p.mu.Unlock()
	previous := map[string]*KeyLane{}
	for _, lane := range p.lanes {
		previous[lane.Key] = lane
	}
	rebuilt := []*KeyLane{}
	for _, key := range keys {
		text := strings.TrimSpace(key)
		if text == "" {
			continue
		}
		old := previous[text]
		wanted := lanes[text]
		if old != nil {
			if wanted != nil {
				old.RPM, old.Enabled, old.EgressID = wanted.RPM, wanted.Enabled, wanted.EgressID
			} else {
				old.RPM, old.Enabled = rpm, true
			}
			rebuilt = append(rebuilt, old)
			continue
		}
		laneRPM, enabled, egress := rpm, true, ""
		if wanted != nil {
			laneRPM, enabled, egress = wanted.RPM, wanted.Enabled, wanted.EgressID
		}
		rebuilt = append(rebuilt, &KeyLane{Key: text, RPM: laneRPM, Enabled: enabled, EgressID: egress, LastSent: -1.0, Quota: map[string]any{}})
	}
	p.lanes = rebuilt
	p.restoreCooldowns(previous)
}

func (p *KeyPool) Keys() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.lanes))
	for _, lane := range p.lanes {
		out = append(out, lane.Key)
	}
	return out
}

func (p *KeyPool) KeyAt(lane int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if lane >= 0 && lane < len(p.lanes) {
		return p.lanes[lane].Key
	}
	return ""
}

func (p *KeyPool) Configure(lane int, enabled *bool, rpm *int, egressID *string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if lane < 0 || lane >= len(p.lanes) {
		return false
	}
	target := p.lanes[lane]
	if enabled != nil {
		target.Enabled = *enabled
	}
	if rpm != nil {
		if *rpm < 0 {
			return false
		}
		target.RPM = *rpm
	}
	if egressID != nil {
		target.EgressID = strings.TrimSpace(*egressID)
	}
	return true
}

func (p *KeyPool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.lanes)
}

// -- selection ---------------------------------------------------------------

func (p *KeyPool) prune(lane *KeyLane, now float64) {
	cutoff := now - WindowSeconds
	idx := 0
	for idx < len(lane.Sent) && lane.Sent[idx] <= cutoff {
		idx++
	}
	if idx > 0 {
		lane.Sent = lane.Sent[idx:]
	}
}

func (p *KeyPool) readyAt(lane *KeyLane, now float64) float64 {
	p.prune(lane, now)
	windowReady := now
	if lane.RPM <= 0 {
		windowReady = now + WindowSeconds
	} else if len(lane.Sent) >= lane.RPM {
		windowReady = lane.Sent[len(lane.Sent)-lane.RPM] + WindowSeconds
	}
	quotaReady := p.quotaReadyAt(lane, now)
	return math.Max(windowReady, math.Max(lane.CooldownUntil, quotaReady))
}

func (p *KeyPool) quotaReadyAt(lane *KeyLane, now float64) float64 {
	quota := lane.Quota
	if len(quota) == 0 {
		return 0.0
	}
	remaining, ok := toFloat(quota["remaining"])
	if !ok || remaining > 0 {
		return 0.0
	}
	resetAt, ok := toFloat(quota["reset_at"])
	if !ok {
		return 0.0
	}
	stamp := resetAt
	if stamp > 1e11 {
		stamp /= 1000.0
	}
	wait := stamp - UnixNow()
	if wait <= 0 {
		return 0.0
	}
	return now + wait
}

func (p *KeyPool) SetQuotaReading(laneIndex int, remaining *float64, resetAt *float64, unit, label string, limit *float64) bool {
	if laneIndex < 0 || laneIndex >= len(p.lanes) || remaining == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	lane := p.lanes[laneIndex]
	quota := map[string]any{"remaining": *remaining, "source": "balance"}
	if unit != "" {
		quota["unit"] = unit
	}
	if label != "" {
		quota["label"] = label
	}
	if limit != nil {
		quota["limit"] = *limit
	}
	if resetAt != nil && *resetAt > 0 {
		quota["reset_at"] = *resetAt
	}
	lane.Quota = quota
	lane.QuotaAt = p.clock()
	return true
}

// Acquire reserves a lane or returns the seconds until one opens up.
func (p *KeyPool) Acquire(now *float64) (Reservation, *float64, bool) {
	moment := p.now(now)
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.lanes) == 0 {
		return Reservation{Lane: -1, Stamp: moment}, nil, true
	}
	if p.breaker == BreakerOpen {
		elapsed := moment - p.openedAt
		if elapsed < BreakerRecovery {
			remain := BreakerRecovery - elapsed
			return Reservation{}, &remain, false
		}
		p.breaker = BreakerHalfOpen
		p.probing = false
	}
	if p.breaker == BreakerHalfOpen {
		if p.probing {
			one := 1.0
			return Reservation{}, &one, false
		}
		p.probing = true
	}
	best := -1
	bestCount, bestLast := 0, 0.0
	var soonest *float64
	for index, lane := range p.lanes {
		if !lane.Enabled {
			continue
		}
		ready := p.readyAt(lane, moment)
		if ready > moment {
			delay := ready - moment
			if soonest == nil || delay < *soonest {
				soonest = &delay
			}
			continue
		}
		count := len(lane.Sent)
		if best == -1 || count < bestCount || (count == bestCount && lane.LastSent < bestLast) {
			best, bestCount, bestLast = index, count, lane.LastSent
		}
	}
	if best == -1 {
		if soonest != nil {
			return Reservation{}, soonest, false
		}
		wait := WindowSeconds
		return Reservation{}, &wait, false
	}
	lane := p.lanes[best]
	lane.Sent = append(lane.Sent, moment)
	lane.LastSent = moment
	return Reservation{Lane: best, Stamp: moment}, nil, true
}

// Release gives back a slot that was never spent upstream.
func (p *KeyPool) Release(reservation Reservation) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if reservation.Lane < 0 || reservation.Lane >= len(p.lanes) {
		return
	}
	lane := p.lanes[reservation.Lane]
	for i := len(lane.Sent) - 1; i >= 0; i-- {
		if lane.Sent[i] == reservation.Stamp {
			lane.Sent = append(lane.Sent[:i], lane.Sent[i+1:]...)
			break
		}
	}
}

// -- feedback ----------------------------------------------------------------

func (p *KeyPool) NoteQuota(reservation Reservation, headers map[string]string) {
	if reservation.Lane < 0 || reservation.Lane >= len(p.lanes) {
		return
	}
	parsed := ParseQuotaHeaders(headers)
	if len(parsed) == 0 {
		return
	}
	p.mu.Lock()
	lane := p.lanes[reservation.Lane]
	lane.Quota = parsed
	lane.QuotaAt = p.clock()
	p.mu.Unlock()
	remaining, ok := toFloat(parsed["remaining"])
	if ok && remaining <= 0 {
		wait := ResetSeconds(headers)
		seconds := p.cooldownSeconds
		if wait != nil {
			seconds = *wait
		}
		p.Penalize(reservation, "quota", &seconds, "balance header reached zero")
	}
}

func (p *KeyPool) Penalize(reservation Reservation, reason string, seconds *float64, detail string) {
	pause := p.cooldownSeconds
	if seconds != nil {
		pause = *seconds
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if reservation.Lane < 0 || reservation.Lane >= len(p.lanes) {
		return
	}
	lane := p.lanes[reservation.Lane]
	until := p.clock() + pause
	if until > lane.CooldownUntil {
		lane.CooldownUntil = until
	}
	lane.CooldownReason = reason
	if detail != "" {
		lane.CooldownDetail = detail
	} else {
		lane.CooldownDetail = reason
	}
	p.saveCooldowns()
}

func (p *KeyPool) NoteSuccess() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures = p.failures[:0]
	p.breaker = BreakerClosed
	p.probing = false
}

func (p *KeyPool) NoteFailure(now *float64) bool {
	moment := p.now(now)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failures = append(p.failures, moment)
	cutoff := moment - BreakerWindow
	idx := 0
	for idx < len(p.failures) && p.failures[idx] <= cutoff {
		idx++
	}
	if idx > 0 {
		p.failures = p.failures[idx:]
	}
	if p.breaker == BreakerHalfOpen {
		p.breaker = BreakerOpen
		p.openedAt = moment
		p.probing = false
		return true
	}
	if len(p.failures) >= BreakerThreshold {
		p.breaker = BreakerOpen
		p.openedAt = moment
		p.probing = false
		return true
	}
	return false
}

// -- reporting ---------------------------------------------------------------

func (p *KeyPool) CoolingSummary() string {
	moment := p.now(nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	seen := []string{}
	for _, lane := range p.lanes {
		if lane.CooldownUntil <= moment || lane.CooldownDetail == "" {
			continue
		}
		dup := false
		for _, s := range seen {
			if s == lane.CooldownDetail {
				dup = true
				break
			}
		}
		if !dup {
			seen = append(seen, lane.CooldownDetail)
		}
	}
	return strings.Join(seen, " | ")
}

// Snapshot returns what the console shows: per-key load and breaker state.
func (p *KeyPool) Snapshot() map[string]any {
	moment := p.now(nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	keys := []map[string]any{}
	for _, lane := range p.lanes {
		p.prune(lane, moment)
		cooling := math.Max(0.0, lane.CooldownUntil-moment)
		reason := ""
		if cooling > 0 {
			reason = lane.CooldownReason
		}
		var quotaAge *float64
		if len(lane.Quota) > 0 {
			age := math.Round((moment-lane.QuotaAt)*10) / 10
			quotaAge = &age
		}
		keys = append(keys, map[string]any{
			"fingerprint":       lane.Fingerprint(),
			"enabled":           lane.Enabled,
			"egress_id":         lane.EgressID,
			"in_window":         len(lane.Sent),
			"rpm":               lane.RPM,
			"cooling_seconds":   math.Round(cooling*10) / 10,
			"reason":            reason,
			"quota":             lane.Quota,
			"quota_age_seconds": quotaAge,
		})
	}
	return map[string]any{
		"keys":               keys,
		"breaker":            string(p.breaker),
		"failures_in_window": len(p.failures),
	}
}

// -- cooldown persistence ----------------------------------------------------

// MonotonicNow returns seconds from a monotonic clock. Go's time.Now carries
// the monotonic reading on Linux/Windows, so time.Since preserves it — the
// practical equivalent of legacy time.monotonic.
var processStart = time.Now()

func MonotonicNow() float64 { return time.Since(processStart).Seconds() }

func (p *KeyPool) loadCooldowns() map[string]any {
	if p.statePath == "" {
		return map[string]any{}
	}
	raw, err := os.ReadFile(p.statePath)
	if err != nil {
		return map[string]any{}
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return map[string]any{}
	}
	rows, ok := payload["cooldowns"].(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return rows
}

func (p *KeyPool) saveCooldowns() {
	if p.statePath == "" {
		return
	}
	nowMono := p.clock()
	nowWall := UnixNow()
	rows := map[string]any{}
	for _, lane := range p.lanes {
		remaining := lane.CooldownUntil - nowMono
		if remaining <= 0 {
			continue
		}
		rows[lane.Key] = map[string]any{
			"until":  nowWall + remaining,
			"reason": lane.CooldownReason,
			"detail": lane.CooldownDetail,
		}
	}
	payload, err := json.MarshalIndent(map[string]any{"cooldowns": rows}, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(p.statePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp := p.statePath + ".tmp"
	if err := os.WriteFile(tmp, payload, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, p.statePath)
}

func (p *KeyPool) restoreCooldowns(previous map[string]*KeyLane) {
	rows := p.loadCooldowns()
	if len(rows) == 0 {
		return
	}
	nowMono := p.clock()
	nowWall := UnixNow()
	for _, lane := range p.lanes {
		row, ok := rows[lane.Key].(map[string]any)
		if !ok {
			continue
		}
		untilWall, ok := toFloat(row["until"])
		if !ok {
			continue
		}
		remaining := untilWall - nowWall
		if remaining <= 0 {
			continue
		}
		carried := previous[lane.Key]
		if carried != nil && carried.CooldownUntil > nowMono {
			continue
		}
		lane.CooldownUntil = nowMono + remaining
		if reason, ok := row["reason"].(string); ok && reason != "" {
			lane.CooldownReason = reason
		} else {
			lane.CooldownReason = "rate_limit"
		}
		if detail, ok := row["detail"].(string); ok {
			lane.CooldownDetail = detail
		}
	}
}

func toFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case float64:
		return t, true
	case int:
		return float64(t), true
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func (p *KeyPool) now(explicit *float64) float64 {
	if explicit != nil {
		return *explicit
	}
	return p.clock()
}

func (p *KeyPool) CooldownSeconds() float64 {
	return p.cooldownSeconds
}

// UnixNow is the wall clock in seconds. Tests inject their own clock through
// KeyPool's clock field; ResetSeconds/quotaReadyAt read this one, which tests
// control by constructing bodies whose stamps are relative to it.
func UnixNow() float64 { return float64(time.Now().Unix()) }
