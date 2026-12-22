// Package workbuddy — P8 login/refresh slice: the WorkBuddy browser login
// and token refresh (legacy providers/workbuddy_login.py lines 24-313 and
// workbuddy_native.py _refresh/_refresh_locked/refresh_due 1855-1927).
//
// The flow is a state-poll, not a loopback callback: the browser is sent to
// {base}/login?platform=CLI&state=<state> and the gateway polls
// GET {base}/v2/plugin/login/account?state=<state> until the consent is
// granted. A pending poll answers code 11217.
//
// Refresh is a separate endpoint that reads the token from a header, not the
// body: POST {base}/v2/plugin/auth/token/refresh with X-Refresh-Token.
//
// The two endpoints that matter are easy to get wrong, so they are pinned:
// the state is minted by the upstream (POST /v2/plugin/auth/state), not
// generated locally — building the URL yourself and polling with it answers
// APISIX 401; the token poll is GET /v2/plugin/auth/token?state=, a
// different path from the profile call (/v2/plugin/login/account) that only
// runs afterwards.
package workbuddy

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Login protocol constants.
const (
	LoginPending    = 11217
	AuthStatePath   = "/v2/plugin/auth/state"
	AuthTokenPath   = "/v2/plugin/auth/token"
	LoginAccountPth = "/v2/plugin/login/account"
	RefreshPath     = "/v2/plugin/auth/token/refresh"
	LoginTTLSeconds = 600
)

// Realm-scoped login endpoints and identities. The login module's UA
// spellings differ from the billing check-in ones (5.9.4 intl / 5.11.3 cn),
// so they live under login-scoped names; Origin and the intl base happen to
// coincide and are reused from checkin.go.
const (
	loginIntlBase = "https://www.workbuddy.ai"
	loginCNBase   = "https://copilot.tencent.com"
	loginIntlUA   = "WorkBuddy/5.9.4"
	loginCNUA     = "WorkBuddy/5.11.3"
)

// BaseFor is the API host for one realm.
func BaseFor(realm string) string {
	if realm == "cn" {
		return loginCNBase
	}
	return loginIntlBase
}

// OriginFor is the browser origin for one realm.
func OriginFor(realm string) string {
	if realm == "cn" {
		return CNOrigin
	}
	return IntlOrigin
}

// BillingUAFor is the user agent the billing/login endpoints expect for one
// realm.
func BillingUAFor(realm string) string {
	if realm == "cn" {
		return loginCNUA
	}
	return loginIntlUA
}

// JWTClaimsOf decodes a JWT payload without verifying it. The signature is
// the upstream's business; this only reads sub and exp to know who the token
// belongs to and when it dies.
func JWTClaimsOf(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return map[string]any{}
	}
	payload := parts[1]
	payload += strings.Repeat("=", (4-len(payload)%4)%4)
	raw, err := base64.URLEncoding.DecodeString(payload)
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(parts[1])
		if err != nil {
			return map[string]any{}
		}
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return map[string]any{}
	}
	return data
}

// JWTUid reads sub out of the token, "" when it is not a readable JWT.
func JWTUid(token string) string {
	claims := JWTClaimsOf(token)
	if text, ok := claims["sub"].(string); ok {
		return text
	}
	return ""
}

// JWTExp reads exp out of the token, 0 when absent or unreadable.
func JWTExp(token string) int64 {
	claims := JWTClaimsOf(token)
	value, ok := claims["exp"]
	if !ok || value == nil {
		return 0
	}
	switch typed := value.(type) {
	case float64:
		return int64(typed)
	case int64:
		return typed
	case int:
		return int64(typed)
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(typed), 10, 64)
		if err != nil {
			return 0
		}
		return parsed
	}
	return 0
}

// NormalizeEpoch accepts seconds or milliseconds; "" / nil / negative are 0.
func NormalizeEpoch(value any) int64 {
	var number float64
	switch typed := value.(type) {
	case float64:
		number = typed
	case int:
		number = float64(typed)
	case int64:
		number = float64(typed)
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0
		}
		number = parsed
	default:
		return 0
	}
	if number <= 0 {
		return 0
	}
	if number > 1e12 { // milliseconds
		number /= 1000.0
	}
	return int64(number)
}

// PollHeaders are the common headers for the login endpoints. token adds the
// Bearer when the profile call carries one.
func PollHeaders(realm, token string) map[string]string {
	language := "en-US"
	if realm == "cn" {
		language = "zh-CN"
	}
	origin := OriginFor(realm)
	headers := map[string]string{
		"Accept":           "application/json, text/plain, */*",
		"X-Requested-With": "XMLHttpRequest",
		"User-Agent":       BillingUAFor(realm),
		"Origin":           origin,
		"Referer":          origin + "/",
		"Accept-Language":  language,
	}
	if token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	return headers
}

// LoginTransport is the transport the login face uses: method, URL, query
// params, headers, optional JSON body in; status, payload and error out.
// status < 0 means a transport error and err carries its text.
type LoginTransport func(method, url string, params map[string]string, headers map[string]string, body map[string]any) (status int, payload any, err error)

// LoginStart is the outcome of starting a login.
type LoginStart struct {
	Kind      string
	URL       string
	State     string
	Realm     string
	Interval  float64
	ExpiresIn int
	Message   string
}

// StartLogin asks the upstream for a state, then hands back the URL to open.
//
// The state is minted by the upstream, not generated here — posting to
// /v2/plugin/auth/state is what registers the consent window. Building the
// URL locally and polling with it gets APISIX 401.
func StartLogin(realm, platform string, transport LoginTransport) LoginStart {
	if platform == "" {
		platform = "CLI"
	}
	out := LoginStart{Kind: "oauth", Interval: 2.0, ExpiresIn: LoginTTLSeconds}
	if transport == nil {
		out.Message = "发起登录失败: 传输未配置"
		return out
	}
	url := BaseFor(realm) + AuthStatePath
	status, payload, err := transport("POST", url, map[string]string{"platform": platform}, PollHeaders(realm, ""), map[string]any{})
	if err != nil || status >= 400 {
		if err != nil {
			out.Message = "发起登录失败: " + err.Error()
		} else {
			out.Message = "发起登录失败: HTTP " + strconv.Itoa(status)
		}
		return out
	}
	data, _ := payload.(map[string]any)
	object, _ := data["data"].(map[string]any)
	state := strOr(object["state"], "")
	authURL := strOr(object["authUrl"], "")
	if state == "" || authURL == "" {
		encoded, _ := json.Marshal(payload)
		out.Message = "上游未返回 state/authUrl: " + string(encoded)
		return out
	}
	out.URL = authURL
	out.State = state
	out.Realm = realm
	out.Message = "在浏览器打开链接完成 WorkBuddy 登录授权"
	return out
}

// LoginPoll is the outcome of one poll.
type LoginPoll struct {
	State     string // pending | failed | done
	Message   string
	AccountID string
	Account   map[string]any
}

// PollLogin is one poll. State stays "pending" until the browser consent
// lands; a pending poll answers code 11217.
func PollLogin(realm, state string, transport LoginTransport) LoginPoll {
	if transport == nil {
		return LoginPoll{State: "pending", Message: "poll error: 传输未配置"}
	}
	url := BaseFor(realm) + AuthTokenPath
	status, payload, err := transport("GET", url, map[string]string{"state": state}, PollHeaders(realm, ""), nil)
	if err != nil || status >= 400 {
		if err != nil {
			return LoginPoll{State: "pending", Message: "poll error: " + err.Error()}
		}
		return LoginPoll{State: "pending", Message: "poll error: HTTP " + strconv.Itoa(status)}
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return LoginPoll{State: "pending", Message: "unexpected poll response"}
	}
	code, isInt := jsonNumber(object["code"])
	if isInt && int(code) == LoginPending {
		message := strOr(object["msg"], "等待浏览器授权")
		return LoginPoll{State: "pending", Message: message}
	}
	if !isInt || code != 0 {
		return LoginPoll{
			State:   "failed",
			Message: "code=" + codeText(object["code"]) + " msg=" + strOr(object["msg"], ""),
		}
	}
	data, _ := object["data"].(map[string]any)
	token := strOr(data["accessToken"], "")
	if token == "" {
		return LoginPoll{State: "pending", Message: "等待令牌下发"}
	}
	uid := JWTUid(token)
	nickname := FetchNickname(realm, state, token, transport)
	if nickname == "" {
		if len(uid) > 8 {
			nickname = uid[:8]
		} else {
			nickname = uid
		}
	}
	expires := NormalizeEpoch(data["expiresAt"])
	if expires == 0 {
		expires = JWTExp(token)
	}
	return LoginPoll{
		State: "done", Message: "登录成功", AccountID: uid,
		Account: map[string]any{
			"uid": uid, "nickname": nickname,
			"domain": strOr(data["domain"], ""), "realm": realm,
			"accessToken": token, "refreshToken": strOr(data["refreshToken"], ""),
			"expiresAt": expires, "enabled": true,
		},
	}
}

func codeText(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return typed
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case int:
		return strconv.Itoa(typed)
	}
	return ""
}

// FetchNickname is the second call with the fresh token: the profile rides
// the same endpoint. Empty on any failure — the login still succeeds.
func FetchNickname(realm, state, token string, transport LoginTransport) string {
	if transport == nil {
		return ""
	}
	url := BaseFor(realm) + LoginAccountPth
	status, payload, err := transport("GET", url, map[string]string{"state": state}, PollHeaders(realm, token), nil)
	if err != nil || status >= 400 {
		return ""
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return ""
	}
	data, _ := object["data"].(map[string]any)
	return strOr(data["nickname"], "")
}

// RefreshOutcome is the refresh result: OK true carries the rotated pair;
// OK false carries Error plus the two flags the caller keys on.
//
// Terminal is the only field that may be read as "this account can only
// sign in again". It is set for a 401/403 (the vendor refused the
// credential) and for having no refresh token at all. It is NOT set for a
// transport error, nor for a 200 that happens to carry no token: the first
// is retryable, and the second is a malformed answer — reading either as a
// revocation is what costs an operator a browser sign-in for an account
// that was fine.
type RefreshOutcome struct {
	OK          bool
	AccessToken string
	RefreshTo   string
	ExpiresAt   int64
	Error       string
	Expired     bool
	Terminal    bool
}

// RefreshHeaders builds the refresh request headers.
func RefreshHeaders(realm, uid, domain, refresh, enterpriseID string) map[string]string {
	if domain == "" {
		if realm == "cn" {
			domain = loginCNBase
		} else {
			domain = "www.workbuddy.ai"
		}
	}
	language := "en-US"
	source := "plugin"
	if realm == "cn" {
		language = "zh-CN"
		source = "workbuddy"
	}
	origin := OriginFor(realm)
	headers := map[string]string{
		"Content-Type":          "application/json",
		"Accept":                "application/json, text/plain, */*",
		"X-Requested-With":      "XMLHttpRequest",
		"User-Agent":            BillingUAFor(realm),
		"Origin":                origin,
		"Referer":               origin + "/",
		"X-Refresh-Token":       refresh,
		"X-Auth-Refresh-Source": source,
		"X-User-Id":             uid,
		"X-Domain":              domain,
		"X-CodeBuddy-Request":   "1",
		"Accept-Language":       language,
	}
	if enterpriseID != "" {
		headers["X-Enterprise-Id"] = enterpriseID
	}
	return headers
}

// RefreshToken exchanges a refresh token for a new access token.
func RefreshToken(realm, uid, domain, refresh, enterpriseID string, transport LoginTransport) RefreshOutcome {
	if refresh == "" {
		return RefreshOutcome{
			Error: "no refresh token; sign in again", Expired: true, Terminal: true,
		}
	}
	if transport == nil {
		return RefreshOutcome{Error: "传输未配置"}
	}
	url := BaseFor(realm) + RefreshPath
	status, payload, err := transport("POST", url, nil, RefreshHeaders(realm, uid, domain, refresh, enterpriseID), map[string]any{})
	if err != nil {
		return RefreshOutcome{Error: err.Error()}
	}
	if status >= 400 {
		if status == 401 || status == 403 {
			return RefreshOutcome{
				Error: "HTTP " + strconv.Itoa(status), Expired: true, Terminal: true,
			}
		}
		return RefreshOutcome{Error: "HTTP " + strconv.Itoa(status)}
	}
	object, ok := payload.(map[string]any)
	if !ok {
		return RefreshOutcome{Error: "unexpected refresh response"}
	}
	data, _ := object["data"].(map[string]any)
	// The upstream nests it twice on some builds.
	if inner, ok := data["data"].(map[string]any); ok {
		data = inner
	}
	token := strOr(data["accessToken"], "")
	if token == "" {
		return RefreshOutcome{
			Error:   "refresh returned no token (" + strOr(object["msg"], "null") + ")",
			Expired: true,
			// A 200 without a token is a broken answer, not a refusal.
			Terminal: false,
		}
	}
	nextRefresh := strOr(data["refreshToken"], refresh)
	expires := JWTExp(token)
	if expires == 0 {
		expires = time.Now().Unix() + 3600
	}
	return RefreshOutcome{
		OK: true, AccessToken: token, RefreshTo: nextRefresh, ExpiresAt: expires,
	}
}

// RefreshGate is the per-account refresh serialiser.
//
// Single-flight refresh per uid: two requests hitting 401 at the same moment
// would otherwise both spend the same refresh token. The upstream rotates
// it, so the second call sends one that the first already consumed. The lock
// makes the second waiter see the fresh token instead of racing it.
type RefreshGate struct {
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewRefreshGate builds an empty gate.
func NewRefreshGate() *RefreshGate {
	return &RefreshGate{locks: map[string]*sync.Mutex{}}
}

func (g *RefreshGate) lockFor(uid string) *sync.Mutex {
	g.mu.Lock()
	defer g.mu.Unlock()
	lock, ok := g.locks[uid]
	if !ok {
		lock = &sync.Mutex{}
		g.locks[uid] = lock
	}
	return lock
}

// RefreshOne runs the serialised refresh for one account.
//
// Inside the lock the expiry is re-checked against the account's *current*
// value: while this call waited, another may have refreshed, and a token
// with more than 60 s left is not re-spent. Reading the expiry only before
// the lock would let every waiter race on the stale number. locked is the
// caller's actual exchange (legacy _refresh_locked); its return value is
// passed through, and it is called at most once per race.
func (g *RefreshGate) RefreshOne(uid string, account *AccountFields, now float64, locked func() bool) bool {
	lock := g.lockFor(uid)
	lock.Lock()
	defer lock.Unlock()
	if account.ExpiresAt != 0 && account.ExpiresAt > now+60 {
		return true
	}
	return locked()
}

// RefreshDue refreshes every account whose token is inside the margin.
//
// Called from the console and on startup; there is no background timer yet,
// so a long-idle process still relies on the 401 retry path.
type RefreshDueResult struct {
	OK        bool
	Refreshed int
	Failed    int
	Message   string
}

// RefreshDueResultOf ports refresh_due: accounts without a token or refresh
// token are skipped, as are accounts with more than marginSeconds left.
func RefreshDueResultOf(accounts []*AccountFields, marginSeconds float64, now float64, refresh func(*AccountFields) bool) RefreshDueResult {
	refreshed, failed := 0, 0
	for _, account := range accounts {
		if account.AccessToken == "" || account.RefreshToken == "" {
			continue
		}
		if account.ExpiresAt != 0 && account.ExpiresAt-now > marginSeconds {
			continue
		}
		if refresh(account) {
			refreshed++
		} else {
			failed++
		}
	}
	message := "刷新 " + strconv.Itoa(refreshed) + " 个，失败 " + strconv.Itoa(failed) + " 个"
	return RefreshDueResult{OK: failed == 0, Refreshed: refreshed, Failed: failed, Message: message}
}

// ApplyRefreshOutcome folds one refresh outcome onto the account: a
// successful refresh rotates the pair, clears the stale reason and clears
// any earlier revocation verdict; a terminal failure records the revocation
// (the caller persists it), while a retryable failure leaves the account
// alone.
func ApplyRefreshOutcome(account *AccountFields, outcome RefreshOutcome) bool {
	if !outcome.OK {
		if outcome.Terminal {
			account.RefreshRevoked = true
			account.DisabledReason = "登录已过期，请重新登录"
			account.Enabled = false
		}
		return false
	}
	account.AccessToken = outcome.AccessToken
	if outcome.RefreshTo != "" {
		account.RefreshToken = outcome.RefreshTo
	}
	account.ExpiresAt = float64(outcome.ExpiresAt)
	account.DisabledReason = ""
	account.Enabled = true
	// A working refresh disproves an earlier verdict.
	account.RefreshRevoked = false
	account.RefreshRevokedAt = 0
	return true
}
