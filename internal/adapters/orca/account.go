// Package orca — P8 account cookie-session slice: the account face from the
// vendored orca2api accounts (legacy vendor/orca2api/accounts.py lines
// 34-428). Orca has no Bearer token: a login is a cookie jar, so everything
// here revolves around cookies — deriving the identity fingerprint only
// from non-session keys, absorbing rotated sid cookies off responses, and
// deciding whether the credential can still take work.
package orca

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// BreakerThreshold is how many consecutive hard failures cool an account.
const BreakerThreshold = 3

// BreakerCooldown is the first cooldown span; every further failure doubles
// it up to BreakerCooldownMax.
const BreakerCooldown = 1800.0

// BreakerCooldownMax is the cooldown ceiling.
const BreakerCooldownMax = 21600.0

// RetryAfterSpill is the short penalty a soft failure (429 and friends)
// puts on one account. The upstream is busy, not broken, so the breaker
// does not move.
const RetryAfterSpill = 2.0

// DefaultTokenWarnSecs is how close to expiry (ten minutes) an account
// starts being flagged stale.
const DefaultTokenWarnSecs = 600.0

// IdentityExcluded is the credential key set skipped when deriving the
// fingerprint. They are session credentials, not identity: absorb_response
// writes a new sid after every reply and renewal rewrites access_token /
// refresh_token. If those were part of the fingerprint, the account's
// identity would change the moment the upstream answered — lanes,
// by_fingerprint, session affinity and rate-state would all lose it.
var IdentityExcluded = map[string]bool{
	"sid":           true,
	"access_token":  true,
	"refresh_token": true,
	"ot_session":    true,
	"ot_sid":        true,
	"token":         true,
	"skey":          true,
	"csrf":          true,
	"csrf_code":     true,
	"session_id":    true,
	"sessionid":     true,
	"expires_at":    true,
}

// Account is one account: credentials plus its own outbound identity. The
// cookie jar is deliberately the only credential storage.
type Account struct {
	Name          string
	Cookies       map[string]string
	Proxy         string
	Label         string
	EgressID      string
	LocalAddress  string
	Disabled      bool
	LastUsed      float64
	LastError     string
	Path          string
	Fails         int
	CooldownUntil float64
	CooldownSpan  float64
	Requests      int
	Errors        int
	PromptTokens  int
	CompletionTk  int
	LastOK        float64
	LastSaveOK    bool
	LastSaveError string
	TokenWarnSecs float64
	// SaveFn writes the account back to disk. Nil means a temporary
	// in-memory account: save succeeds without doing anything, exactly the
	// legacy "no path means nothing to persist" reading.
	SaveFn func(*Account) error
}

// NewAccount builds an account with the legacy defaults.
func NewAccount(name string, cookies map[string]string) *Account {
	copied := map[string]string{}
	for key, value := range cookies {
		copied[key] = value
	}
	return &Account{
		Name:          name,
		Cookies:       copied,
		CooldownSpan:  BreakerCooldown,
		LastSaveOK:    true,
		TokenWarnSecs: DefaultTokenWarnSecs,
	}
}

// ToDict serialises the account file shape. Label is written only when set:
// an empty label would otherwise churn every account file on the first save
// after an upgrade.
func (a *Account) ToDict() map[string]any {
	out := map[string]any{
		"name":          a.Name,
		"cookies":       copyCookies(a.Cookies),
		"proxy":         a.proxyOrNil(),
		"egress_id":     a.EgressID,
		"local_address": a.LocalAddress,
		"disabled":      a.Disabled,
		"cooldown_span": roundRate(a.CooldownSpan, 1),
		"requests":      a.Requests,
		"errors":        a.Errors,
		"last_error":    a.LastError,
	}
	if label := strings.TrimSpace(a.Label); label != "" {
		out["label"] = label
	}
	return out
}

func (a *Account) proxyOrNil() any {
	if a.Proxy == "" {
		return nil
	}
	return a.Proxy
}

// Apply overlays a parsed account file onto this account: cookies and
// credentials win, statistics are informational.
func (a *Account) Apply(data map[string]any) {
	if cookies, ok := data["cookies"].(map[string]any); ok {
		copied := map[string]string{}
		for key, value := range cookies {
			copied[key] = stringifyAny(value)
		}
		a.Cookies = copied
	} else if cookies, ok := data["cookies"].(map[string]string); ok {
		a.Cookies = copyCookies(cookies)
	}
	if raw, ok := data["label"]; ok {
		a.Label = strings.TrimSpace(stringifyAny(raw))
	}
	if raw, ok := data["proxy"]; ok {
		if text, ok := raw.(string); ok && text != "" {
			a.Proxy = text
		} else {
			a.Proxy = ""
		}
	}
	if raw, ok := data["egress_id"]; ok {
		a.EgressID = stringifyAny(raw)
	} else if raw, ok := data["egressId"]; ok {
		a.EgressID = stringifyAny(raw)
	}
	if raw, ok := data["local_address"]; ok {
		a.LocalAddress = stringifyAny(raw)
	}
	if raw, ok := data["disabled"].(bool); ok {
		a.Disabled = raw
	}
	if span, ok := numberAny(data["cooldown_span"]); ok {
		if span < BreakerCooldown {
			span = BreakerCooldown
		}
		a.CooldownSpan = span
	}
	for name, target := range map[string]*int{
		"requests":          &a.Requests,
		"errors":            &a.Errors,
		"prompt_tokens":     &a.PromptTokens,
		"completion_tokens": &a.CompletionTk,
	} {
		if count, ok := intAny(data[name]); ok {
			*target = count
		}
	}
}

// Fingerprint is the stable identity label, derived from the account's
// identity rather than its rotating session credentials. The name wins;
// with no name the remaining cookies are joined after IdentityExcluded;
// both empty falls back to the object address so a malformed account can
// still enter the pool and be seen by the panel.
func (a *Account) Fingerprint() string {
	if a.Name != "" {
		return RateFingerprint("name=" + a.Name)
	}
	keys := make([]string, 0, len(a.Cookies))
	for key := range a.Cookies {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := []string{}
	for _, key := range keys {
		value := a.Cookies[key]
		if IdentityExcluded[key] || value == "" {
			continue
		}
		parts = append(parts, key+"="+value)
	}
	seed := strings.Join(parts, "|")
	if seed == "" {
		seed = fmt.Sprintf("id=%p", a)
	}
	return RateFingerprint(seed)
}

// CookieHeader renders the cookie jar into one header value. Keys are
// sorted: Python dicts preserve insertion order, Go maps do not, and a
// header whose byte order changes per call is untestable and needlessly
// unstable on the wire.
func (a *Account) CookieHeader() string {
	keys := make([]string, 0, len(a.Cookies))
	for key := range a.Cookies {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := []string{}
	for _, key := range keys {
		if value := a.Cookies[key]; value != "" {
			parts = append(parts, key+"="+value)
		}
	}
	return strings.Join(parts, "; ")
}

// AbsorbResponse absorbs cookies the upstream rotated off a response and
// reports whether anything changed (a change means the account should be
// saved). The jar is per-account because a shared jar would write A's
// rotated sid into B's request, and B's session is flagged abnormal at once.
func (a *Account) AbsorbResponse(setCookies []string) bool {
	changed := false
	for _, raw := range setCookies {
		part := raw
		if cut := strings.Index(raw, ";"); cut >= 0 {
			part = raw[:cut]
		}
		eq := strings.Index(part, "=")
		if eq < 0 {
			continue
		}
		name := strings.TrimSpace(part[:eq])
		value := strings.TrimSpace(part[eq+1:])
		if name == "" {
			continue
		}
		if existing, ok := a.Cookies[name]; ok && existing == value {
			continue
		}
		a.Cookies[name] = value
		changed = true
	}
	if changed {
		a.Save()
	}
	return changed
}

// Save writes the account file back. It keeps the legacy never-raise
// semantics — the sid rotation path must not take a request down with a
// disk failure — and records the outcome in LastSaveOK/LastSaveError so a
// renewal loop can tell that the fresh credential only lives in memory.
func (a *Account) Save() bool {
	if a.SaveFn == nil {
		a.LastSaveOK = true
		a.LastSaveError = ""
		return true
	}
	if err := a.SaveFn(a); err != nil {
		a.LastSaveOK = false
		a.LastSaveError = err.Error()
		return false
	}
	a.LastSaveOK = true
	a.LastSaveError = ""
	return true
}

// Bearer returns the OAuth access token carried in the jar, if any. The
// bearer path needs no uin/skey, so usefulness for this account hinges on
// one question: when the token expires.
func (a *Account) Bearer() string {
	for _, key := range []string{"access_token", "ot_session", "token"} {
		if value := strings.TrimSpace(a.Cookies[key]); value != "" {
			return value
		}
	}
	return ""
}

// TokenExp is the JWT exp (unix seconds). nil means the bearer is not a
// decodable JWT — not an error, just "this field is absent", and callers
// fall back to the upstream's own replies. The signature is not verified:
// that needs keys, and all this asks is how long it still has.
func (a *Account) TokenExp() *int64 {
	token := a.Bearer()
	if token == "" {
		return nil
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	seg := parts[1]
	if pad := (4 - len(seg)%4) % 4; pad > 0 {
		seg += strings.Repeat("=", pad)
	}
	raw, err := base64.URLEncoding.DecodeString(seg)
	if err != nil {
		return nil
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	exp, ok := numberAny(data["exp"])
	if !ok {
		return nil
	}
	value := int64(exp)
	return &value
}

// TokenLeft is how many seconds of life the credential has left. nil means
// "not a readable JWT, only the upstream can say".
func (a *Account) TokenLeft(now float64) *float64 {
	exp := a.TokenExp()
	if exp == nil {
		return nil
	}
	left := float64(*exp) - now
	return &left
}

// TokenStale says whether the credential has entered the "should be
// refreshed" window. The refresh grant (Google-login refresh tokens) cannot
// be exchanged through OAuthRefreshToken — only the WeChat QR chain can —
// so the gateway flags the account early instead of discovering it at 401.
func (a *Account) TokenStale(now float64) bool {
	left := a.TokenLeft(now)
	warn := a.TokenWarnSecs
	if warn == 0 {
		warn = DefaultTokenWarnSecs
	}
	return left != nil && *left <= warn
}

// Ready says whether the account can take work: not disabled, not cooling,
// credential not expired. nowMono is the monotonic clock used for the
// cooldown; nowWall the wall clock used for the token.
func (a *Account) Ready(nowMono, nowWall float64) bool {
	if a.Disabled {
		return false
	}
	if a.CooldownUntil > nowMono {
		return false
	}
	if left := a.TokenLeft(nowWall); left != nil && *left <= 0 {
		return false
	}
	return true
}

// CooldownLeft is the remaining cooldown in seconds.
func (a *Account) CooldownLeft(now float64) float64 {
	return math.Max(0, a.CooldownUntil-now)
}

// OnSuccess resets the breaker and credits the request.
func (a *Account) OnSuccess(nowMono, nowWall float64, promptTokens, completionTokens int) {
	a.Fails = 0
	a.CooldownUntil = 0
	a.CooldownSpan = BreakerCooldown
	a.LastOK = nowWall
	a.Requests++
	if promptTokens > 0 {
		a.PromptTokens += promptTokens
	}
	if completionTokens > 0 {
		a.CompletionTk += completionTokens
	}
}

// OnSoftFailure is a 429 and friends: the account is tired, the upstream
// is not broken. Only this account cools; the breaker does not move.
func (a *Account) OnSoftFailure(nowMono float64, reason string) {
	a.Errors++
	a.LastError = reason
	a.CooldownUntil = nowMono + RetryAfterSpill
}

// OnHardFailure is a 5xx or a connection error: repeated occurrences
// double the cooldown until the ceiling.
func (a *Account) OnHardFailure(nowMono float64, reason string) {
	a.Errors++
	a.LastError = reason
	a.Fails++
	a.Requests++
	if a.Fails >= BreakerThreshold {
		a.CooldownUntil = nowMono + a.CooldownSpan
		a.CooldownSpan = math.Min(BreakerCooldownMax, a.CooldownSpan*2)
	}
}

// ResetCooldown clears the cooldown and the breaker's counters.
func (a *Account) ResetCooldown() {
	a.CooldownUntil = 0
	a.Fails = 0
	a.CooldownSpan = BreakerCooldown
}

// NowMonotonic is the seconds-since-start clock the health checks use;
// tests inject explicit instants instead.
func NowMonotonic() float64 { return float64(time.Since(rateProcessStart).Seconds()) }

func copyCookies(in map[string]string) map[string]string {
	out := map[string]string{}
	for key, value := range in {
		out[key] = value
	}
	return out
}

func stringifyAny(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		return fmt.Sprintf("%d", int64(typed))
	case bool:
		if typed {
			return "true"
		}
		return "false"
	}
	return ""
}

func numberAny(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	}
	return 0, false
}

func intAny(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case float64:
		return int(typed), true
	case json.Number:
		parsed, err := typed.Int64()
		return int(parsed), err == nil
	}
	return 0, false
}
