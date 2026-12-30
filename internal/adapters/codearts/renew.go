package codearts

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
)

// STS renewal constants from legacy providers/codearts_native.py.
const (
	// STSURL is the Huawei Cloud STS OAuth token endpoint.
	STSURL = "https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens"
	// OAuthClientID is the public CodeArts Agent client id.
	OAuthClientID = "codearts-agent"
	// DPoPBackoffSec is how far the retried proof's iat is pulled back below
	// the learned server clock after a clock rejection.
	DPoPBackoffSec = 10.0
)

// RefreshDeadMarkers are the STS message fragments that mean the refresh
// token itself is spent or revoked (lower-cased substring match).
var RefreshDeadMarkers = []string{
	"expiredrefreshtoken", "has been used", "refresh token revoked",
	"refresh token expired", "refresh_token revoked", "refresh_token expired",
	"refresh code has expired", "invalid refresh token", "invalid_refresh_token",
}

// stsErrorFields ports _sts_error_fields: (code, message) from an STS error
// body in either the resource-server shape (error_code/error_msg) or the
// OAuth shape (error/error_description). Non-JSON text is its own message.
func stsErrorFields(text string) (string, string) {
	var payload map[string]any
	if json.Unmarshal([]byte(text), &payload) != nil || payload == nil {
		return "", text
	}
	code := ""
	if raw, ok := payload["error_code"]; ok && pyTruthyC(raw) {
		code = pyStrC(raw)
	} else if raw, ok := payload["error"]; ok && pyTruthyC(raw) {
		code = pyStrC(raw)
	}
	message := ""
	for _, key := range []string{"error_msg", "error_description", "message"} {
		if raw, ok := payload[key]; ok && pyTruthyC(raw) {
			message = pyStrC(raw)
			break
		}
	}
	if message == "" {
		message = text
	}
	return code, message
}

// IsDPoPClockError ports _is_dpop_clock_error: an STS5.1804 message about
// the proof's iat/clock, never about the refresh token.
func IsDPoPClockError(statusCode int, text string) bool {
	_, message := stsErrorFields(text)
	low := strings.ToLower(message)
	if strings.Contains(low, "dpop") &&
		(strings.Contains(low, "future") || strings.Contains(low, "expired") || strings.Contains(low, "issued")) {
		return true
	}
	return strings.Contains(low, "invalidsystemtime") || strings.Contains(low, "clock")
}

// RenewError ports _renew_error: map an STS error status/body onto the
// gateway's typed renew failure. STS5.1804 is always a DPoP proof/clock
// problem (transient 502, never a revoked token); only a dead refresh token
// word or an APIG signature refusal is Unauthorized.
func RenewError(statusCode int, text string) *RenewFailure {
	code, message := stsErrorFields(text)
	low := strings.ToLower(message)
	if IsDPoPClockError(statusCode, text) {
		return &RenewFailure{
			Kind: "upstream", Code: "upstream_error", Status: 502, ErrorType: "upstream_error",
			UpstreamStatus: 502,
			Message: "codearts renew DPoP 时钟偏差（" + code + "：" + truncRunes(message, 160) + "）。" +
				"已尝试按服务器时间重同步；若持续失败请检查本机系统时间。",
		}
	}
	if code == "STS5.1804" {
		return &RenewFailure{
			Kind: "upstream", Code: "upstream_error", Status: 502, ErrorType: "upstream_error",
			UpstreamStatus: 502,
			Message:        "codearts renew DPoP 校验被拒（" + code + "：" + truncRunes(message, 160) + "），可重试。",
		}
	}
	dead := code == "STS5.1806" || code == "STS5.1805" || code == "invalid_grant" ||
		strings.Contains(low, "invalid_grant")
	if !dead {
		for _, marker := range RefreshDeadMarkers {
			if strings.Contains(low, marker) {
				dead = true
				break
			}
		}
	}
	if !dead && strings.Contains(low, "refresh token") {
		for _, word := range []string{"used", "expired", "invalid", "revoked"} {
			if strings.Contains(low, word) {
				dead = true
				break
			}
		}
	}
	if dead {
		display := code
		if display == "" {
			display = "invalid_grant"
		}
		return &RenewFailure{
			Kind: "unauthorized", Code: "invalid_api_key", Status: 401, ErrorType: "authentication_error",
			Message: "CodeArts 登录态已失效，请重新登录 CodeArts Agent。（" + display + "：" + truncRunes(message, 160) + "）",
		}
	}
	if strings.HasPrefix(code, "APIG.") {
		return &RenewFailure{
			Kind: "unauthorized", Code: "invalid_api_key", Status: 401, ErrorType: "authentication_error",
			Message: "CodeArts 签名校验失败（" + code + "）。检查 AK/SK 与系统时间。",
		}
	}
	return &RenewFailure{
		Kind: "upstream", Code: "upstream_error", Status: 502, ErrorType: "upstream_error",
		UpstreamStatus: 502,
		Message:        "codearts renew: HTTP " + itoaC(statusCode) + " " + code + " " + truncRunes(message, 200),
	}
}

// EpochFromAny ports _to_epoch: accept ISO-8601, epoch seconds or epoch
// milliseconds; anything unreadable is 0.
func EpochFromAny(value any) float64 {
	switch typed := value.(type) {
	case float64:
		if typed > 1e11 {
			return typed / 1000.0
		}
		return typed
	case int:
		number := float64(typed)
		if number > 1e11 {
			return number / 1000.0
		}
		return number
	case int64:
		number := float64(typed)
		if number > 1e11 {
			return number / 1000.0
		}
		return number
	case json.Number:
		if parsed, err := typed.Float64(); err == nil {
			return EpochFromAny(parsed)
		}
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0
		}
		normalized := strings.Replace(text, "Z", "+00:00", 1)
		for _, layout := range []string{
			time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04:05",
			"2006-01-02 15:04:05", "2006-01-02",
		} {
			if parsed, err := time.Parse(layout, normalized); err == nil {
				return float64(parsed.UnixNano()) / 1e9
			}
			if parsed, err := time.Parse(layout, text); err == nil {
				return float64(parsed.UTC().UnixNano()) / 1e9
			}
		}
	}
	return 0
}

// Renewer owns one codearts account's STS renewal: per-account lock,
// DPoP proof with a clock learned from STS Date headers, the single
// clock-skew retry, verdict recording (only a dead refresh token revokes,
// never a clock complaint) and persistence of the rotated refresh token.
type Renewer struct {
	// Transport performs the STS POST. nil builds an HTTP transport with a
	// 40 s timeout (legacy _sync_client(..., timeout=40.0)).
	Transport Transport
	// Persist receives the account after a successful refresh.
	Persist func(*Account)
	// Now is the local wall clock in epoch seconds; nil uses time.Now.
	Now func() float64
	// STSURL overrides STSURL (tests point it at a local server).
	STSURL string

	mu     sync.Mutex
	offset float64
	locks  sync.Map // account id -> *sync.RWMutex
}

func (r *Renewer) now() float64 {
	if r.Now != nil {
		return r.Now()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

// ServerNow is the local clock adjusted by what STS Date headers taught.
func (r *Renewer) ServerNow() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now() + r.offset
}

// ClockOffset is the learned STS clock offset in seconds.
func (r *Renewer) ClockOffset() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.offset
}

// SetClockOffset overrides the learned offset (tests restore it after).
func (r *Renewer) SetClockOffset(seconds float64) {
	r.mu.Lock()
	r.offset = seconds
	r.mu.Unlock()
}

// NoteServerDate learns the STS clock from a response's Date header.
func (r *Renewer) NoteServerDate(dateHeader string) *float64 {
	if dateHeader == "" {
		return nil
	}
	serverTime, err := http.ParseTime(dateHeader)
	if err != nil {
		return nil
	}
	offset := float64(serverTime.Unix()) - r.now()
	r.mu.Lock()
	r.offset = offset
	r.mu.Unlock()
	return &offset
}

// WithAccount runs mutate while holding the account's refresh lock — the
// same lock renewals take — so a credit-wall stamp (or its clearing) never
// interleaves with a credential rotation or a Snapshot read.
func (r *Renewer) WithAccount(account *Account, mutate func()) {
	lock := r.lockFor(account)
	lock.Lock()
	defer lock.Unlock()
	mutate()
}

// Snapshot returns a consistent copy of the shared account: renewals mutate
// it in place under the same lock.
func (r *Renewer) Snapshot(account *Account) Account {
	lock := r.lockFor(account)
	lock.RLock()
	defer lock.RUnlock()
	return *account
}

func (r *Renewer) lockFor(account *Account) *sync.RWMutex {
	key := account.UID()
	if key == "" {
		key = account.AccessKey
	}
	actual, _ := r.locks.LoadOrStore(key, &sync.RWMutex{})
	return actual.(*sync.RWMutex)
}

func headerFold(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(key, name) {
			return value
		}
	}
	return ""
}

func (r *Renewer) stsURL() string {
	if r.STSURL != "" {
		return r.STSURL
	}
	return STSURL
}

func (r *Renewer) transport() Transport {
	if r.Transport != nil {
		return r.Transport
	}
	return &zcode.HTTPTransport{Timeout: 40 * time.Second}
}

// RefreshAccount ports refresh_account: trade the refresh token for a fresh
// STS AK/SK triple, in place, serialised per account by the caller. The
// response rotates the refresh token; a failed transport never mutates the
// credential, and only an Unauthorized verdict records RefreshRevoked.
//
// triedAccessKey, when given, is the access key the refused request was
// signed with: if the shared account already carries a different key, a
// sibling turn renewed it while this caller waited, and no second exchange
// is made (the rotated refresh token would be spent again).
func (r *Renewer) RefreshAccount(account *Account, triedAccessKey ...string) error {
	if account == nil {
		return &RenewFailure{Kind: "unauthorized", Code: "invalid_api_key", Status: 401, ErrorType: "authentication_error",
			Message: "CodeArts 账号缺少 DPoP 私钥，无法续期；请重新登录或重新导入。"}
	}
	lock := r.lockFor(account)
	lock.Lock()
	defer lock.Unlock()
	if len(triedAccessKey) > 0 && triedAccessKey[0] != "" && account.AccessKey != triedAccessKey[0] {
		return nil
	}
	return r.refreshLocked(account)
}

func (r *Renewer) refreshLocked(account *Account) error {
	if account.DPoP == nil {
		return &RenewFailure{Kind: "unauthorized", Code: "invalid_api_key", Status: 401, ErrorType: "authentication_error",
			Message: "CodeArts 账号缺少 DPoP 私钥，无法续期；请重新登录或重新导入。"}
	}
	if account.RefreshToken == "" {
		return &RenewFailure{Kind: "unauthorized", Code: "invalid_api_key", Status: 401, ErrorType: "authentication_error",
			Message: "CodeArts 账号缺少 refresh_token，无法续期。"}
	}
	form := url.Values{
		"client_id":     {OAuthClientID},
		"code_verifier": {account.PKCEVerifier},
		"grant_type":    {"refresh_token"},
		"refresh_token": {account.RefreshToken},
	}
	body := []byte(form.Encode())
	transport := r.transport()
	target := r.stsURL()

	var response *zcode.Response
	for attempt := 0; attempt < 2; attempt++ {
		iat := r.ServerNow()
		if attempt == 1 {
			iat -= DPoPBackoffSec
		}
		proof := DPoPProof(*account.DPoP, "POST", target, int64(iat), randomHex(32))
		reply, transportErr := transport.Do("POST", target, map[string]string{
			"DPoP":         proof,
			"Content-Type": "application/x-www-form-urlencoded",
			"User-Agent":   IDEUserAgent,
		}, body)
		if transportErr != nil {
			return &RenewFailure{
				Kind: "upstream", Code: "upstream_error", Status: 502, ErrorType: "upstream_error",
				UpstreamStatus: 502,
				Message:        "codearts renew transport: " + transportErr.Error(),
			}
		}
		response = reply
		r.NoteServerDate(headerFold(response.Headers, "date"))
		if response.StatusCode < 400 {
			break
		}
		if attempt == 0 && IsDPoPClockError(response.StatusCode, string(response.Body)) {
			continue
		}
		break
	}
	if response == nil {
		return &RenewFailure{
			Kind: "upstream", Code: "upstream_error", Status: 502, ErrorType: "upstream_error",
			UpstreamStatus: 502, Message: "codearts renew transport: empty response",
		}
	}
	if response.StatusCode >= 400 {
		failure := RenewError(response.StatusCode, string(response.Body))
		if failure.Kind == "unauthorized" {
			account.RefreshRevoked = true
			account.RefreshError = truncRunes(failure.Message, 400)
			// A recorded revocation must outlive the process: nothing on
			// the success path runs after this, so persist it here.
			if r.Persist != nil {
				r.Persist(account)
			}
		}
		return failure
	}
	var payload map[string]any
	if err := json.Unmarshal(response.Body, &payload); err != nil || payload == nil {
		return &RenewFailure{
			Kind: "upstream", Code: "upstream_error", Status: 502, ErrorType: "upstream_error",
			UpstreamStatus: 502, Message: "codearts renew: 响应不是 JSON 对象",
		}
	}
	credentials, _ := payload["credentials"].(map[string]any)
	accessKey := ""
	if credentials != nil {
		accessKey = stringOfC(credentials["access_key_id"])
	}
	if accessKey == "" {
		return &RenewFailure{
			Kind: "upstream", Code: "upstream_error", Status: 502, ErrorType: "upstream_error",
			UpstreamStatus: 502, Message: "codearts renew: 响应缺少 credentials.access_key_id",
		}
	}
	account.AccessKey = accessKey
	account.SecretKey = stringOfC(credentials["secret_access_key"])
	account.SecurityToken = stringOfC(credentials["security_token"])
	account.ExpiresAt = EpochFromAny(credentials["expiration"])
	account.RefreshRevoked = false
	account.RefreshError = ""
	if rotated := pyStrC(payload["refresh_token"]); pyTruthyC(payload["refresh_token"]) && rotated != "" {
		account.RefreshToken = rotated
	}
	if strings.TrimSpace(account.AccountID) == "" {
		account.AccountID = account.AccessKey
	}
	if r.Persist != nil {
		r.Persist(account)
	}
	return nil
}

// EnsureFresh renews under the account's lock only when the STS credential
// is expired, re-checking after acquiring the lock so two turns that both
// saw an expired key do not replay the rotated refresh token.
func (r *Renewer) EnsureFresh(account *Account) error {
	lock := r.lockFor(account)
	lock.RLock()
	expired := account.Expired()
	lock.RUnlock()
	if !expired {
		return nil
	}
	lock.Lock()
	defer lock.Unlock()
	if !account.Expired() {
		return nil
	}
	return r.refreshLocked(account)
}

func randomHex(n int) string {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(raw)
}
