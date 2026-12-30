// Package grok — P7 console slice: the readiness status and pool pick
// shared by the console card and the dispatcher (legacy
// providers/grok_native.py lines 640-660, 1270-1365, 1889-2000).
package grok

import (
	"fmt"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/renewal"
)

// QuotaPauseSecs is the probe horizon for a quota wall: the pool is
// willing to re-test after this interval, not a reset guarantee.
const QuotaPauseSecs = 1800.0

// QuotaPaused reports whether the rolling free-usage wall still stands.
func (a *Account) QuotaPaused() bool {
	return a.QuotaPausedUntil > 0 && a.QuotaPausedUntil > float64(time.Now().UnixNano())/1e9
}

// Renewable mirrors the legacy account.renewable probe semantics via
// the shared renewal package shape.
func (a *Account) Renewable() bool {
	return a.RefreshToken != "" &&
		(!a.RefreshRevoked ||
			(a.RefreshRevokedAt > 0 &&
				float64(time.Now().UnixNano())/1e9-a.RefreshRevokedAt >= renewal.RevokeRetryAfter))
}

// NoCapacityError is the no-ready-account verdict (legacy errors.NoCapacity:
// HTTP 503, code no_capacity, type server_error). ErrNoCapacity is the
// sentinel errors.Is matches.
type NoCapacityError struct{ Message string }

func (e *NoCapacityError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "no grok account available"
}

func (e *NoCapacityError) Is(target error) bool { return target == ErrNoCapacity }

// ErrNoCapacity is the no-ready-account verdict.
var ErrNoCapacity error = &NoCapacityError{}

// QuotaExhausted is the all-accounts-walled answer (legacy
// errors.QuotaExhausted: HTTP 429, code quota_exhausted, type
// rate_limit_error). RetryAfter is the whole number of seconds until the
// earliest park lapses (0 when the pool has no stamp for any row); Earliest
// is that park stamp in epoch seconds (0 when unknown).
type QuotaExhausted struct {
	RetryAfter float64
	Earliest   float64
}

func (e *QuotaExhausted) Error() string { return QuotaExhaustedMessage(e.Earliest) }

// StatusOf is the one readiness verdict, shared by console and
// dispatcher. Verdict -> enabled -> quota -> tokenless -> expired ->
// ready.
func StatusOf(account *Account) string {
	renews := account.Renewable()
	if account.RefreshRevoked && !renews {
		// The access token outlives the revocation (measured: a dead
		// login still carried an unexpired JWT), so this branch must
		// come before every token check.
		return "error"
	}
	if !account.Enabled {
		return "disabled"
	}
	if account.QuotaPaused() {
		return "quota"
	}
	if account.AccessToken == "" && !renews {
		return "error"
	}
	if AccountExpired(account) && !renews {
		return "expired"
	}
	return "ready"
}

// CardDetail is the operator-facing sentence per row.
func CardDetail(account *Account) string {
	parts := []string{}
	if account.Email != "" {
		parts = append(parts, account.Email)
	}
	if account.TeamID != "" {
		parts = append(parts, "team "+account.TeamID[:min(8, len(account.TeamID))])
	}
	renews := account.Renewable()
	switch {
	case account.RefreshRevoked && !renews:
		parts = append(parts, "refresh token 已被上游吊销，需重新添加账号")
	case account.QuotaPaused():
		reopen := time.Unix(int64(account.QuotaPausedUntil), 0).UTC().Format("01-02 15:04 UTC")
		parts = append(parts, "免费额度耗尽（滚动 24h 窗口），"+reopen+" 起可再试")
	case account.QuotaPausedUntil > 0:
		// The pause lapsed — not proof the window reopened. Say what
		// is actually known.
		hit := time.Unix(int64(account.QuotaPausedUntil-QuotaPauseSecs), 0).UTC().Format("01-02 15:04 UTC")
		parts = append(parts, "免费额度曾耗尽（"+hit+" 撞墙，滚动 24h 窗口），已过探测期但未复核")
	case AccountExpired(account) && renews:
		parts = append(parts, "已过期，下次请求自动续期")
	case renews:
		parts = append(parts, "可自动续期")
	default:
		parts = append(parts, "需手动重新登录")
	}
	out := ""
	for index, part := range parts {
		if index > 0 {
			out += " · "
		}
		out += part
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// Pick rotates over the pool. "ready" and "quota" rows sit in the same
// candidate list (a quota row is healthy, only its window is spent); usable
// rows exclude quota-paused and guard-blocked ones; the rotation starts from
// the cursor rather than index 0 so equal accounts spread the load.
//
// The failure is typed like legacy _pick: no ready/quota row at all is
// *NoCapacityError (503); rows exist but all are walled is *QuotaExhausted
// (429, Retry-After from the earliest park when the pool knows one).
func Pick(accounts []Account, cursor int, blocked func(uid string) bool) (*Account, error) {
	index, err := selectSeat(accounts, cursor, blocked, nowWallSeconds())
	if err != nil {
		return nil, err
	}
	return &accounts[index], nil
}

// selectSeat is the shared legacy _pick over value rows; the dispatcher runs
// it over snapshots of its live rows and maps the index back. cursor is the
// rotating seat offset (the caller owns advancing it).
func selectSeat(accounts []Account, cursor int, blocked func(uid string) bool, now float64) (int, error) {
	ready := make([]int, 0, len(accounts))
	for index := range accounts {
		status := StatusOf(&accounts[index])
		if status == "ready" || status == "quota" {
			ready = append(ready, index)
		}
	}
	if len(ready) == 0 {
		return -1, &NoCapacityError{}
	}
	usable := make([]int, 0, len(ready))
	earliest := 0.0
	for _, index := range ready {
		account := &accounts[index]
		if !account.QuotaPaused() && (blocked == nil || !blocked(account.UID)) {
			usable = append(usable, index)
		}
		if account.QuotaPausedUntil > 0 && (earliest == 0 || account.QuotaPausedUntil < earliest) {
			earliest = account.QuotaPausedUntil
		}
	}
	if len(usable) == 0 {
		wall := &QuotaExhausted{}
		if earliest > 0 {
			wall.Earliest = earliest
			// Legacy: headers["Retry-After"] = str(max(1, int(retry_after))).
			seconds := float64(int(earliest - now))
			if seconds < 1 {
				seconds = 1
			}
			wall.RetryAfter = seconds
		}
		return -1, wall
	}
	seat := cursor % len(usable)
	if seat < 0 {
		seat += len(usable)
	}
	return usable[seat], nil
}

func nowWallSeconds() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

// QuotaExhaustedMessage formats the all-paused reopen time.
func QuotaExhaustedMessage(earliest float64) string {
	if earliest == 0 {
		return "every grok account's free usage is exhausted (rolling 24 h window); reopens around unknown"
	}
	return fmt.Sprintf(
		"every grok account's free usage is exhausted (rolling 24 h window); reopens around %s",
		time.Unix(int64(earliest), 0).UTC().Format("15:04 UTC"),
	)
}
