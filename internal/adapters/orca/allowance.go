// Package orca — P7 allowance slice: the measured-exhaustion record that
// survives restart (legacy providers/orca_native.py lines 2944-3066).
package orca

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// SpentAllowanceFile is the record's own file, not the shared guards
// store: guards only writes to disk for platforms with a configured
// quota_ttl_seconds, and orca has none — routing through it kept the
// value in memory and the console went back to 1000/1000 after restart.
const SpentAllowanceFile = "spent_allowance.json"

// SpentAllowance keeps the measured exhaustion stamps, persisted per
// process group.
type SpentAllowance struct {
	root string
	seen map[string]float64
}

// NewSpentAllowance builds the record against a capsule root.
func NewSpentAllowance(root string) *SpentAllowance {
	return &SpentAllowance{root: root, seen: map[string]float64{}}
}

func (s *SpentAllowance) path() string {
	return filepath.Join(s.root, SpentAllowanceFile)
}

// Load reads the record back once; missing or corrupt is empty, not
// fatal.
func (s *SpentAllowance) Load() {
	if s.seen == nil {
		s.seen = map[string]float64{}
	}
	if len(s.seen) > 0 {
		return
	}
	raw, err := os.ReadFile(s.path())
	if err != nil {
		return
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil {
		return
	}
	for name, stamp := range payload {
		if number, ok := stamp.(float64); ok {
			s.seen[name] = number
		}
	}
}

// Save persists atomically; best effort.
func (s *SpentAllowance) Save() {
	if s.seen == nil {
		return
	}
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return
	}
	payload := map[string]any{}
	for name, stamp := range s.seen {
		payload[name] = stamp
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	tmp := s.path() + ".tmp"
	if os.WriteFile(tmp, raw, 0o644) == nil {
		_ = os.Rename(tmp, s.path())
	}
}

// Note records that a real call answered 10070100 额度不足. The billing
// API cannot be trusted for this, so the console would otherwise show a
// healthy "1000/1000" for an account that cannot serve one request.
func (s *SpentAllowance) Note(name string) {
	if name == "" {
		return
	}
	s.Load()
	s.seen[name] = float64(time.Now().UnixNano()) / 1e9
	s.Save()
}

// Measured reports whether this account is known to have hit 10070100.
// The record expires with the billing period (or after a month when the
// API reports no period: the credit row's zero-length period is a
// placeholder): without that a new month's allowance would still show
// as zero.
func (s *SpentAllowance) Measured(name string, periodEnd float64) bool {
	if name == "" {
		return false
	}
	s.Load()
	stamp, ok := s.seen[name]
	if !ok {
		return false
	}
	now := float64(time.Now().UnixNano()) / 1e9
	expired := false
	if periodEnd > 0 {
		expired = now >= periodEnd
	} else {
		expired = now-stamp >= 31*24*3600
	}
	if expired {
		delete(s.seen, name)
		s.Save()
		return false
	}
	return true
}

// Overlay ports _with_measured_spend: only downgrades, never upgrades —
// a real call proving the allowance is gone beats an API that says it is
// intact. The reverse (API says spent, call succeeds) was not observed
// and is unsafe to assume.
func Overlay(name string, reading map[string]any, spent bool) map[string]any {
	if name == "" || !spent {
		return reading
	}
	out := map[string]any{}
	for key, value := range reading {
		out[key] = value
	}
	total := floatOfO(reading["total"])
	out["used"] = total
	out["remaining"] = 0
	out["exceeded"] = true
	out["used_is_reliable"] = false
	out["measured_exhausted"] = true
	out["reason"] = "实际调用返回 10070100「额度不足」；" +
		"billing 接口的 used 未同步（上游 12-09 改按积分后该字段不再更新）"
	return out
}

func floatOfO(value any) float64 {
	switch typed := value.(type) {
	case float64:
		if typed >= 0 {
			return typed
		}
	case int:
		return float64(typed)
	}
	return 0
}
