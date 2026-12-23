// Package workbuddy — P8 manual-refresh slice: the console's 「刷新」 button
// (legacy providers/workbuddy_native.py refresh_account lines 1929-1981).
package workbuddy

// ManualRefreshResult is what the button reports.
type ManualRefreshResult struct {
	OK                bool
	AccountID         string
	ExpiresAt         float64
	PreviousExpiresAt float64
	Error             string
}

// RefreshForced is the button's path through the gate: it takes the per-uid
// lock but deliberately does NOT run the 60 s short-circuit.
//
// The button calls the locked exchange directly, not the short-circuiting
// refresh: the latter returns True without doing anything when the token
// still has more than 60 s left, so an operator clicking on a token that
// upstream already revoked would be told "renewed" about a credential that
// never left the process.
func (g *RefreshGate) RefreshForced(uid string, locked func() bool) bool {
	lock := g.lockFor(uid)
	lock.Lock()
	defer lock.Unlock()
	return locked()
}

// RefreshAccountOnDemand ports refresh_account.
//
// Not _find: that raises when the id is missing, which the refresh route
// would surface as a 502 server fault. A stale console row is the
// operator's typo or a card that outlived a reload — a missing-id refusal,
// not a server error.
//
// accounts is searched by uid then nickname. locked is the actual exchange
// (legacy _refresh_locked). gate serialises per uid so a concurrent 401
// retry waits instead of spending the same refresh token, which upstream
// rotates.
func RefreshAccountOnDemand(accounts []*AccountFields, accountID string, gate *RefreshGate, locked func(*AccountFields) bool) (ManualRefreshResult, error) {
	var account *AccountFields
	for _, candidate := range accounts {
		if candidate.UID == accountID || candidate.Nickname == accountID {
			account = candidate
			break
		}
	}
	if account == nil {
		return ManualRefreshResult{}, &StateError{"unknown workbuddy account '" + accountID + "'"}
	}
	if account.RefreshToken == "" {
		return ManualRefreshResult{
			OK: false, AccountID: account.UID,
			Error:     "该账号没有 refresh token，需要重新登录",
			ExpiresAt: account.ExpiresAt,
		}, nil
	}
	before := account.ExpiresAt
	// A click on 「刷新」 overrules a cached verdict: always attempt, even
	// inside the cool-off. Without this a wrong 「登录已过期」 (a bad build, a
	// proxy, one flaky answer) would sit on screen with nothing to click.
	account.RefreshRevoked = false
	account.RefreshRevokedAt = 0
	var ok bool
	if gate != nil {
		ok = gate.RefreshForced(account.UID, func() bool { return locked(account) })
	} else {
		ok = locked(account)
	}
	result := ManualRefreshResult{
		OK: ok, AccountID: account.UID,
		ExpiresAt:         account.ExpiresAt,
		PreviousExpiresAt: before,
	}
	if !ok {
		reason := account.DisabledReason
		if reason == "" {
			reason = "续期失败，凭据可能已失效，需要重新登录"
		}
		result.Error = reason
	}
	return result, nil
}
