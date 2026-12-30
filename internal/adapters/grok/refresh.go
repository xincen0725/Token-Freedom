// Package grok — P7 first-pool slice: the single-flight refresh with
// cool-off and sibling-token adoption, plus the state.json pool
// (legacy providers/grok_native.py lines 997-1183, 909-996).
package grok

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/renewal"
)

// Refresh wire constants from the legacy adapter.
const (
	OIDCIssuer          = "https://auth.x.ai"
	ClientID            = "b1a00492-073a-47ea-816f-4c329264a828"
	RefreshCooldownSecs = 120.0
	// EarlyInvalidationSecs is the client's early-death margin: a token
	// counts as expired this long before its stated expiry
	// (legacy EARLY_INVALIDATION_SECS = 300).
	EarlyInvalidationSecs = 300.0
)

// OIDCTokenURL is the token endpoint. A variable only so tests can point the
// production HTTPExchanger at a local server.
var OIDCTokenURL = OIDCIssuer + "/oauth2/token"

// monoOrigin anchors the process-monotonic clock used by the refresh
// cool-off when no Now hook is injected.
var monoOrigin = time.Now()

// MonoNow is the process-monotonic clock in seconds.
func MonoNow() float64 { return time.Since(monoOrigin).Seconds() }

// RenewQuietly ports _renew_quietly: run one refresh attempt and report
// whether it actually succeeded. Any refusal, cool-off or transport error
// is swallowed here — a renewal ahead of a request (or after a refused
// 401) must not turn into the request's own failure; the caller answers
// from the account's refresh_error / "unauthorized" instead.
func RenewQuietly(account *Account, pool *Pool, exchange TokenExchanger, nowMono float64) bool {
	if exchange == nil {
		return false
	}
	_, failure := RefreshAccount(account, pool, exchange, nowMono)
	return failure == nil
}

// RefreshCooling marks "a refresh happened moments ago; spending another
// token now is a waste" — distinct from a failure so callers can tell
// "did not try" from "tried and failed".
type RefreshCooling struct {
	RetryIn float64
}

func (e *RefreshCooling) Error() string {
	return fmt.Sprintf(
		"grok refresh attempted %.0fs ago, retry in %.0fs",
		RefreshCooldownSecs, e.RetryIn,
	)
}

// ExchangeResult is one token-endpoint round trip.
type ExchangeResult struct {
	StatusCode int
	Body       []byte
	Payload    map[string]any
}

// TokenExchanger is the OIDC token endpoint seam. A transport error
// returns (nil, err) — the caller wraps it as transient and never
// convicts the account.
type TokenExchanger interface {
	Exchange(form map[string]string) (*ExchangeResult, error)
}

// RefreshRetryIn is seconds until another refresh may be attempted;
// 0.0 when it may now. “nowMono“ is the monotonic clock in seconds.
func RefreshRetryIn(account *Account, nowMono float64) float64 {
	last := account.RefreshAttemptAt
	if last == 0 {
		return 0
	}
	elapsed := nowMono - last
	if elapsed >= RefreshCooldownSecs {
		return 0
	}
	return RefreshCooldownSecs - elapsed
}

// AdoptRotatedToken takes over a refresh token another writer already
// rotated in: on invalid_grant re-read the pool, and if the stored token
// differs from the one just spent, adopt it instead of convicting the
// account. The official CLI does exactly this ("adopts instead of
// consuming RT") which is what prevents cascading invalid_grant when a
// sibling already refreshed.
func AdoptRotatedToken(accounts []Account, account *Account, tried string) bool {
	for index := range accounts {
		row := &accounts[index]
		if row.UID != account.UID {
			continue
		}
		if row.RefreshToken == "" || row.RefreshToken == tried {
			return false
		}
		account.RefreshToken = row.RefreshToken
		if row.AccessToken != "" {
			account.AccessToken = row.AccessToken
			account.ExpiresAt = row.ExpiresAt
		}
		return true
	}
	return false
}

// RefreshAccount exchanges the refresh token, serialised per account.
//
// The lock is the whole point: the token rotates, so a second refresh
// holding the same value gets invalid_grant and the account is gone.
// The cool-off gate is the second line of defence: the token is
// single-use and a request that times out may already have spent it
// upstream. One attempt per RefreshCooldownSecs collapses a burst of
// 401s into a single exchange — this is what makes the hard tests
// "two concurrent refreshes do not replay" and "100 concurrent 401s
// cost one token" pass.
func RefreshAccount(account *Account, pool *Pool, exchange TokenExchanger, nowMono float64) (map[string]any, *UpstreamError) {
	lock := account.lock()
	lock.Lock()
	defer lock.Unlock()

	retryIn := RefreshRetryIn(account, nowMono)
	if retryIn > 0 {
		// Inside the cool-off. Two situations look identical and need
		// opposite answers: a sibling attempt already succeeded (fresh
		// token — return success, not an error), or a sibling failed /
		// is still in flight (a second exchange would spend another
		// single-use token).
		if account.AccessToken != "" && !AccountExpired(account) {
			remaining := account.ExpiresAt - float64(time.Now().UnixNano())/1e9
			if remaining < 0 {
				remaining = 0
			}
			return map[string]any{
				"access_token":  account.AccessToken,
				"refresh_token": account.RefreshToken,
				"expires_in":    int(remaining),
				"reused":        true,
			}, nil
		}
		return nil, &UpstreamError{
			Status: 429, Code: "refresh_cooling",
			Message: "grok refresh cooling", Retryable: true,
		}
	}
	if account.RefreshToken == "" {
		return nil, &UpstreamError{
			Status: 401, Code: "refresh_failed",
			Message: "grok account has no refresh token",
		}
	}
	// A verdict describes *the token that earned it*. If the stored
	// value has changed since (the operator re-added the account, a
	// sibling rotated it), the verdict no longer applies.
	if account.RefreshRevoked && account.RefreshTried != "" &&
		account.RefreshToken != account.RefreshTried {
		account.RefreshRevoked = false
		account.RefreshRevokedAt = 0
	}
	for attempt := 0; attempt < 2; attempt++ {
		tried := account.RefreshToken
		account.RefreshAttemptAt = nowMono
		account.RefreshTried = tried
		result, transportErr := exchange.Exchange(map[string]string{
			"grant_type":    "refresh_token",
			"refresh_token": tried,
			"client_id":     ClientID,
		})
		if transportErr != nil {
			// A transport problem is never a verdict; the issuer was
			// never heard. Report it and stop — no revocation.
			return nil, &UpstreamError{
				Status: 502, Code: "upstream_error", Type: "upstream_error",
				Message:   "grok refresh transport error: " + transportErr.Error(),
				Retryable: true, Cause: transportErr,
			}
		}
		if result.StatusCode >= 400 {
			body := string(result.Body)
			if len(body) > 400 {
				body = body[:400]
			}
			// The verdict comes from the shared policy, never from a
			// substring test of our own: "invalid_grant" from a proxy
			// echoing the request back must not convict the account.
			// Legacy _adopt_rotated_token re-reads load_accounts()
			// unconditionally (not only when the pool had rows loaded).
			if attempt == 0 && renewal.IsTerminal(body) && pool != nil {
				pool.ReloadQuiet()
				if AdoptRotatedToken(pool.Accounts(), account, tried) {
					continue
				}
			}
			if renewal.IsTerminal(body) {
				account.RefreshRevoked = true
				account.RefreshRevokedAt = float64(time.Now().UnixNano()) / 1e9
			}
			account.RefreshError = body
			return nil, &UpstreamError{
				Status: 401, Code: "refresh_failed",
				Message: fmt.Sprintf("grok refresh failed: HTTP %d %s", result.StatusCode, body),
			}
		}
		access := stringOf(result.Payload["access_token"])
		if access == "" {
			access = stringOf(result.Payload["key"])
		}
		if access == "" {
			return nil, &UpstreamError{
				Status: 401, Code: "refresh_failed",
				Message: "grok refresh returned no access_token",
			}
		}
		account.AccessToken = access
		if rotated, ok := result.Payload["refresh_token"].(string); ok && rotated != "" {
			account.RefreshToken = rotated
		}
		// A granted refresh is proof the credential works again — the
		// vendor hands out a NEW refresh token on every exchange, so a
		// previous revocation no longer describes this account.
		account.RefreshRevoked = false
		account.RefreshRevokedAt = 0
		account.RefreshError = ""
		account.ExpiresAt = ExpiresAt(access, result.Payload["expires_in"])
		claims := JWTClaims(access)
		if id := stringOf(claims["principal_id"]); id != "" {
			account.UserID = id
		} else if id := stringOf(claims["sub"]); id != "" {
			account.UserID = id
		}
		if team := stringOf(claims["team_id"]); team != "" {
			account.TeamID = team
		}
		return result.Payload, nil
	}
	return nil, &UpstreamError{
		Status: 401, Code: "refresh_failed", Message: "grok refresh gave up",
	}
}

// AccountExpired reports the legacy EARLY_INVALIDATION_SECS (300 s) early
// expiry; an account with no stated expiry is never expired.
func AccountExpired(account *Account) bool {
	if account.ExpiresAt == 0 {
		return false
	}
	return account.ExpiresAt-EarlyInvalidationSecs <= float64(time.Now().UnixNano())/1e9
}

// Snapshot returns a consistent copy of the account while a renewal may be
// mutating it in another goroutine. RefreshAccount holds this same lock for
// the whole exchange, so a snapshot taken during an in-flight refresh waits
// for it and sees either the old or the rotated credential, never half.
func (a *Account) Snapshot() Account {
	lock := a.lock()
	lock.Lock()
	defer lock.Unlock()
	return *a
}

// Pool is the state.json account pool. A missing or unreadable file is
// an empty pool, never an error: the gateway boots even with no account.
// A pool is shared by every goroutine serving the provider, so all access
// goes through mu; Accounts hands out copies that carry no refresh lock
// (locks belong to the live rows held by the gateway, not to snapshots).
type Pool struct {
	mu       sync.Mutex
	path     string
	accounts []Account
}

// StatePath resolves the grok account store: TF_GROK_STATE, else
// $APIHUB_DATA_DIR/grok/state.json, else data/grok/state.json (legacy
// accounts_dir()/state.json).
func StatePath(accountFile string) string {
	if accountFile != "" {
		return accountFile
	}
	if path := os.Getenv("TF_GROK_STATE"); path != "" {
		return path
	}
	root := os.Getenv("APIHUB_DATA_DIR")
	if root == "" {
		root = "data"
	}
	return filepath.Join(root, "grok", "state.json")
}

// NewPool loads the pool from the state file.
func NewPool(statePath string) *Pool {
	pool := &Pool{path: statePath}
	pool.reload()
	return pool
}

// Accounts returns a copy of the current rows (each copy has no refresh
// lock: the per-account lock exists only on the live Account pointers).
func (p *Pool) Accounts() []Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Account, len(p.accounts))
	for index, account := range p.accounts {
		account.refreshMu = nil
		out[index] = account
	}
	return out
}

// Path exposes the state file location.
func (p *Pool) Path() string { return p.path }

// Reload re-reads the file; returns whether it read anything shaped
// like a pool.
func (p *Pool) Reload() bool {
	p.reload()
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.accounts) > 0
}

// ReloadQuiet re-reads the file without reporting whether it held rows
// (legacy _adopt_rotated_token re-reads unconditionally).
func (p *Pool) ReloadQuiet() { p.reload() }

func (p *Pool) reload() {
	p.mu.Lock()
	defer p.mu.Unlock()
	accounts, ok := []Account{}, false
	if p.path != "" {
		if raw, err := os.ReadFile(p.path); err == nil {
			if parsed, good := parseStateRows(raw); good {
				accounts, ok = parsed, true
			}
		}
	}
	if !ok {
		accounts = []Account{}
	}
	p.accounts = accounts
}

// Upsert replaces the row with this uid (or appends) and persists.
func (p *Pool) Upsert(account Account) error {
	p.mu.Lock()
	found := false
	for index := range p.accounts {
		if p.accounts[index].UID == account.UID {
			if p.accounts[index].refreshMu != nil {
				// Keep the live lock identity: other goroutines hold it.
				lock := p.accounts[index].refreshMu
				account.refreshMu = lock
			}
			p.accounts[index] = account
			found = true
			break
		}
	}
	if !found {
		account.refreshMu = nil
		p.accounts = append(p.accounts, account)
	}
	p.mu.Unlock()
	return p.Save()
}

// Update persists a per-row change to the state file as it is on disk right
// now: it re-reads the file, lets mutate edit only the named row (a copy of
// whatever is stored, keeping that row's other fields), and writes the merged
// rows back atomically. Rows that only exist on disk or in memory stay where
// they are; the live row keeps its refresh lock and the pool's view of that
// row takes the mutated value. The wall-clock field is merged even when the
// in-memory copy is older than the file. Returns the store error, if any.
func (p *Pool) Update(uid string, mutate func(row *Account)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	stored := p.readFileLocked()
	rows := make([]Account, 0, len(stored)+len(p.accounts))
	seen := map[string]bool{}
	for _, row := range stored {
		if row.UID == uid {
			mutate(&row)
			seen[uid] = true
		}
		rows = append(rows, row)
	}
	if !seen[uid] {
		for index := range p.accounts {
			if p.accounts[index].UID == uid {
				row := p.accounts[index]
				row.refreshMu = nil
				mutate(&row)
				rows = append(rows, row)
				seen[uid] = true
				break
			}
		}
	}
	if !seen[uid] {
		return fmt.Errorf("grok pool: no row %q", uid)
	}
	// Fold the mutated rows back into the live pool by uid, appending rows
	// that only the file had so Save writes them too.
	for _, row := range rows {
		found := false
		for index := range p.accounts {
			if p.accounts[index].UID == row.UID {
				lock := p.accounts[index].refreshMu
				row.refreshMu = lock
				p.accounts[index] = row
				found = true
				break
			}
		}
		if !found {
			row.refreshMu = nil
			p.accounts = append(p.accounts, row)
		}
	}
	return p.saveLocked()
}

// readFileLocked parses the state file into rows (nil when missing or
// unreadable). p.mu must be held.
func (p *Pool) readFileLocked() []Account {
	if p.path == "" {
		return nil
	}
	raw, err := os.ReadFile(p.path)
	if err != nil {
		return nil
	}
	rows, ok := parseStateRows(raw)
	if !ok {
		return nil
	}
	return rows
}

// Save persists the pool atomically so a crash cannot truncate it.
func (p *Pool) Save() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.saveLocked()
}

func (p *Pool) saveLocked() error {
	if p.path == "" {
		return nil
	}
	rows := map[string]any{}
	for _, account := range p.accounts {
		rows[account.UID] = map[string]any{
			"access_token":       account.AccessToken,
			"refresh_token":      account.RefreshToken,
			"user_id":            account.UserID,
			"team_id":            account.TeamID,
			"email":              account.Email,
			"label":              account.Label,
			"enabled":            account.Enabled,
			"expires_at":         account.ExpiresAt,
			"agent_id":           account.AgentID,
			"egress_id":          account.EgressID,
			"proxy":              account.Proxy,
			"refresh_revoked":    account.RefreshRevoked,
			"refresh_revoked_at": account.RefreshRevokedAt,
			"refresh_error":      account.RefreshError,
			"quota_paused_until": account.QuotaPausedUntil,
			"quota":              account.Quota,
		}
	}
	raw, err := json.MarshalIndent(map[string]any{"accounts": rows}, "", " ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(p.path)
	_ = os.MkdirAll(dir, 0o755)
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

// parseStateRows reads the {"accounts": {uid: {...}}} document into rows.
func parseStateRows(raw []byte) ([]Account, bool) {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return nil, false
	}
	rows, ok := doc["accounts"].(map[string]any)
	if !ok {
		return nil, false
	}
	accounts := []Account{}
	for uid, rowValue := range rows {
		row, ok := rowValue.(map[string]any)
		if !ok {
			continue
		}
		account := Account{
			UID:              uid,
			AccessToken:      stringOf(row["access_token"]),
			RefreshToken:     stringOf(row["refresh_token"]),
			UserID:           stringOf(row["user_id"]),
			TeamID:           stringOf(row["team_id"]),
			Email:            stringOf(row["email"]),
			Label:            stringOf(row["label"]),
			Enabled:          row["enabled"] != false,
			ExpiresAt:        floatOf(row["expires_at"]),
			AgentID:          stringOf(row["agent_id"]),
			EgressID:         stringOf(row["egress_id"]),
			Proxy:            stringOf(row["proxy"]),
			RefreshRevoked:   row["refresh_revoked"] == true,
			RefreshRevokedAt: floatOf(row["refresh_revoked_at"]),
			RefreshError:     stringOf(row["refresh_error"]),
			QuotaPausedUntil: floatOf(row["quota_paused_until"]),
		}
		if quota, ok := row["quota"].(map[string]any); ok {
			account.Quota = quota
		} else {
			account.Quota = map[string]any{}
		}
		accounts = append(accounts, account)
	}
	// Go maps lose the file's order. Save writes the rows sorted by uid, so
	// reading them back sorted is the same order the file holds: the
	// round-robin seats stay deterministic across reloads and restarts.
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].UID < accounts[j].UID })
	return accounts, true
}

func floatOf(value any) float64 {
	number, _ := asFloat(value)
	return number
}
