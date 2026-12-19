package scheduler

import (
	"sync"
	"time"
)

// CooldownPolicy maps an error class to how long the account sits out.
// Cooldown lengths are deliberately coarse and separate per class.
type CooldownPolicy struct {
	RateLimitSeconds   int
	RiskControlSeconds int
	ProtocolSeconds    int
	Upstream5XXSeconds int
	NetworkSeconds     int
	QuotaResetHourUTC  int
	// First auth failure only cools; a second one inside the confirmation
	// window disables.
	AuthConfirmSeconds int
}

func DefaultCooldownPolicy() CooldownPolicy {
	return CooldownPolicy{
		RateLimitSeconds:   90,
		RiskControlSeconds: 600,
		ProtocolSeconds:    60,
		Upstream5XXSeconds: 60,
		NetworkSeconds:     30,
		QuotaResetHourUTC:  0,
		AuthConfirmSeconds: 300,
	}
}

// Until answers the cooldown deadline for one error class, or nil when this
// class does not park the account (auth is handled by the strike ladder,
// client errors never degrade).
func (p CooldownPolicy) Until(class string, now time.Time) *time.Time {
	switch class {
	case "auth_expired":
		return nil
	case "quota_exhausted":
		t := nextQuotaReset(p.QuotaResetHourUTC, now)
		return &t
	case "client_error":
		return nil
	}
	var seconds int
	switch class {
	case "rate_limit":
		seconds = p.RateLimitSeconds
	case "risk_control":
		seconds = p.RiskControlSeconds
	case "protocol":
		seconds = p.ProtocolSeconds
	case "upstream_5xx":
		seconds = p.Upstream5XXSeconds
	case "network":
		seconds = p.NetworkSeconds
	default:
		return nil
	}
	t := now.Add(time.Duration(seconds) * time.Second)
	return &t
}

func nextQuotaReset(hourUTC int, now time.Time) time.Time {
	utc := now.UTC()
	candidate := time.Date(utc.Year(), utc.Month(), utc.Day(), hourUTC, 0, 0, 0, time.UTC)
	if !candidate.After(utc) {
		candidate = candidate.AddDate(0, 0, 1)
	}
	return candidate
}

// auth strikes, timestamped, in-memory on purpose: a restart clears strikes.
const (
	AuthConfirmWindowSeconds = 600
	AuthStrikesToDisable     = 2
)

var authStrikes = struct {
	sync.Mutex
	m map[[3]string]float64
}{m: map[[3]string]float64{}}

// NoteAuthFailure records one auth failure and returns the strikes inside
// the confirmation window.
func NoteAuthFailure(key [3]string, now time.Time) int {
	authStrikes.Lock()
	defer authStrikes.Unlock()
	moment := float64(now.Unix())
	last, ok := authStrikes.m[key]
	strikes := 1
	if ok && moment-last <= AuthConfirmWindowSeconds {
		strikes = 2
	}
	authStrikes.m[key] = moment
	return strikes
}
