// Package grok — P7 console slice: the readiness status and pool pick
// shared by the console card and the dispatcher (legacy
// providers/grok_native.py lines 640-660, 1270-1365, 1889-2000).
package grok

import (
	"errors"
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

// ErrNoCapacity is the no-ready-account verdict.
var ErrNoCapacity = errors.New("no grok account available")

// QuotaExhausted names the rolling-window wall with its earliest reopen.
type QuotaExhausted struct {
	RetryAfter float64
}

func (e *QuotaExhausted) Error() string {
	return "every grok account's free usage is exhausted (rolling 24 h window)"
}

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

// Pick rotates over the pool. “ready“ and “quota“ rows sit in the
// same candidate list (a quota row is healthy, only its window is
// spent); usable rows exclude quota-paused; the rotation starts from a
// cursor rather than index 0 so equal accounts spread the load.
func Pick(accounts []Account, cursor int, blocked func(uid string) bool) (*Account, *QuotaExhausted) {
	ready := []*Account{}
	for index := range accounts {
		account := &accounts[index]
		status := StatusOf(account)
		if status == "ready" || status == "quota" {
			ready = append(ready, account)
		}
	}
	if len(ready) == 0 {
		return nil, &QuotaExhausted{RetryAfter: 0}
	}
	usable := []*Account{}
	earliest := 0.0
	for _, account := range ready {
		if !account.QuotaPaused() && (blocked == nil || !blocked(account.UID)) {
			usable = append(usable, account)
		}
		if account.QuotaPausedUntil > 0 && (earliest == 0 || account.QuotaPausedUntil < earliest) {
			earliest = account.QuotaPausedUntil
		}
	}
	if len(usable) == 0 {
		if earliest == 0 {
			return nil, &QuotaExhausted{RetryAfter: 0}
		}
		remaining := earliest - float64(time.Now().UnixNano())/1e9
		if remaining < 0 {
			remaining = 0
		}
		return nil, &QuotaExhausted{RetryAfter: remaining}
	}
	seat := cursor % len(usable)
	if seat < 0 {
		seat += len(usable)
	}
	return usable[seat], nil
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
