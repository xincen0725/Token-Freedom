// Package qoder — P7 login slice: the device-grant helpers, the PAT
// exchange surface and the shared response normalisers (legacy
// providers/qoder_login.py lines 33-377).
package qoder

import (
	"crypto/rand"
	"crypto/sha256"
	b64 "encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Device-grant constants.
const (
	ClientID       = "732aef47-9cf2-46a2-95fe-4cebb5d0d1fa"
	AuthBase       = "https://qoder.com"
	AuthorizePath  = "/device/selectAccounts"
	PollURL        = "https://openapi.qoder.sh/api/v1/deviceToken/poll"
	SourceType     = "Qoder"
	RedirectURI    = "qoder-app://"
	LoginUserAgent = "Qoder/1.1.75"

	// PAT endpoints. International only — the CN site answers on a
	// different host with a different token scheme, so nothing here is
	// shared.
	OpenAPIIntl     = "https://openapi.qoder.sh"
	JobExchangePath = "/api/v1/jobToken/exchange"
	JobRefreshPath  = "/api/v1/jobToken/refresh"
)

// MakePKCE returns (verifier, challenge) for S256, unpadded urlsafe.
func MakePKCE() (string, string) {
	raw := make([]byte, 48)
	if _, err := rand.Read(raw); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	verifier := b64.URLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(verifier))
	challenge := strings.TrimRight(b64.URLEncoding.EncodeToString(sum[:]), "=")
	return verifier, challenge
}

// NewUUID returns a random UUID v4 string.
func NewUUID() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	raw[6] = (raw[6] & 0x0F) | 0x40
	raw[8] = (raw[8] & 0x3F) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", raw[0:4], raw[4:6], raw[6:8], raw[8:10], raw[10:16])
}

// MachineIDFor returns the stable per-install device id: Qoder's
// new-user grant is device scoped (one trial per person, VMs refused),
// so minting a fresh uuid per login made every attempt look like a
// brand-new machine — measured 2026-12-03. Best-effort persist; a
// read-only dir must not block a login.
func MachineIDFor(dataDir string) string {
	path := filepath.Join(dataDir, "login_machine_id")
	if existing, err := os.ReadFile(path); err == nil {
		if text := strings.TrimSpace(string(existing)); text != "" {
			return text
		}
	}
	value := NewUUID()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err == nil {
		if err := os.WriteFile(path, []byte(value+"\n"), 0o644); err != nil {
			// best effort
			_ = err
		}
	}
	return value
}

// AuthorizeURL builds the selectAccounts consent url with the S256
// challenge and the percent-encoded redirect.
func AuthorizeURL(nonce, challenge, machineID string) string {
	query := "challenge=" + challenge +
		"&challenge_method=S256" +
		"&nonce=" + nonce +
		"&machine_id=" + machineID +
		"&client_id=" + ClientID +
		"&sourceType=" + SourceType +
		"&redirect_uri=" + "qoder-app%3A%2F%2F"
	return AuthBase + AuthorizePath + "?" + query
}

// EpochSeconds ports _epoch: Unix seconds from epoch-ms, epoch-ss, an
// ISO stamp or a numeric string. The jobToken answers spell expire_time
// as a number sometimes and a numeric string other times — reading
// "1798819200000" as ISO failed and used to yield 0, which looked like
// "no expiry".
func EpochSeconds(value any) int64 {
	switch typed := value.(type) {
	case bool:
		return 0
	case float64:
		if typed > 10_000_000_000 {
			return int64(typed / 1000)
		}
		return int64(typed)
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0
		}
		if number, ok := parseQFloat(text); ok {
			if number > 10_000_000_000 {
				return int64(number / 1000)
			}
			return int64(number)
		}
		normalized := strings.Replace(text, "Z", "+00:00", 1)
		if parsed, err := time.Parse(time.RFC3339, normalized); err == nil {
			return parsed.Unix()
		}
		return 0
	}
	return 0
}

func parseQFloat(text string) (float64, bool) {
	sign := 1.0
	index := 0
	if index < len(text) && (text[index] == '-' || text[index] == '+') {
		if text[index] == '-' {
			sign = -1
		}
		index++
	}
	whole := 0.0
	seen := false
	for index < len(text) && text[index] >= '0' && text[index] <= '9' {
		whole = whole*10 + float64(text[index]-'0')
		seen = true
		index++
	}
	if index < len(text) && text[index] == '.' {
		index++
		fraction := 0.0
		scale := 0.1
		for index < len(text) && text[index] >= '0' && text[index] <= '9' {
			fraction += float64(text[index]-'0') * scale
			scale *= 0.1
			seen = true
			index++
		}
		whole += fraction
	}
	if !seen || index != len(text) {
		return 0, false
	}
	return sign * whole, true
}

// firstText picks the first non-empty string across key spellings.
func firstText(node map[string]any, keys ...string) string {
	for _, key := range keys {
		if text, ok := node[key].(string); ok && strings.TrimSpace(text) != "" {
			return strings.TrimSpace(text)
		}
	}
	return ""
}

// firstRaw picks the first present value, whatever its type — expire
// times arrive numeric in one answer and as numeric strings elsewhere.
func firstRaw(node map[string]any, keys ...string) any {
	for _, key := range keys {
		if value, exists := node[key]; exists && value != nil && value != "" {
			return value
		}
	}
	return nil
}

// PollDecision is one device-poll verdict.
type PollDecision struct {
	OK           bool
	Pending      bool
	Error        string
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64
	UID          string
	Nickname     string
	OrgID        string
	OrgName      string
	UserType     string
}

// PollStatusClass maps one HTTP status onto the poll vocabulary:
// (pending, hardError). 202/204/425/428 and the 4xx family mean "the
// human is still typing" — only a 5xx is a hard stop.
func PollStatusClass(status int) (pending, hardError bool) {
	switch status {
	case 202, 204, 425, 428:
		return true, false
	case 400, 401, 403, 404, 409, 410:
		return true, false
	default:
		return false, status >= 400
	}
}

// DecidePoll ports poll_once's body judgement: with a status and a
// parsed payload, say what the answer means. An explicit denial is
// terminal (no more polling); everything else means keep polling.
func DecidePoll(status int, data map[string]any) PollDecision {
	if pending, hardError := PollStatusClass(status); pending || hardError {
		if status >= 400 && hardError {
			return PollDecision{OK: false, Pending: false, Error: "HTTP " + itoaQ(status)}
		}
		if hardError {
			return PollDecision{OK: false, Pending: false, Error: "HTTP " + itoaQ(status)}
		}
		// Early statuses mean pending; a 4xx still surfaces the body.
		if status >= 400 {
			return PollDecision{OK: false, Pending: true, Error: "HTTP " + itoaQ(status)}
		}
		return PollDecision{OK: false, Pending: true}
	}
	if data == nil {
		return PollDecision{OK: false, Pending: true, Error: "invalid json"}
	}
	node := map[string]any{}
	if inner, ok := data["data"].(map[string]any); ok {
		node = inner
	} else {
		node = data
	}
	token := firstText(node, "device_token", "deviceToken", "access_token", "accessToken", "token")
	if token == "" {
		code := firstText(node, "code", "error", "errorCode", "status")
		message := firstText(node, "message", "msg", "error_description")
		upper := strings.ToUpper(code)
		if upper == "DENIED" || upper == "EXPIRED" || upper == "CANCELLED" || upper == "INVALID_VERIFIER" {
			if message != "" {
				return PollDecision{OK: false, Pending: false, Error: code + ": " + message}
			}
			return PollDecision{OK: false, Pending: false, Error: code}
		}
		return PollDecision{OK: false, Pending: true}
	}
	user := map[string]any{}
	if inner, ok := node["user"].(map[string]any); ok {
		user = inner
	}
	return PollDecision{
		OK: true, Pending: false,
		AccessToken:  token,
		RefreshToken: firstText(node, "refresh_token", "refreshToken"),
		ExpiresAt: EpochSeconds(firstValue(
			node["expires_at"], node["expiresAt"],
		)),
		UID:      orText(firstText(user, "uid", "id", "userId"), firstText(node, "uid", "userId", "user_id")),
		Nickname: orText(firstText(user, "nickname", "name", "username"), firstText(node, "nickname", "name", "username")),
		OrgID:    firstText(user, "organizationId", "organization_id"),
		OrgName:  firstText(user, "organizationName", "organization_name"),
		UserType: firstText(node, "userType", "user_type"),
	}
}

func firstValue(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

func orText(primary, fallback string) string {
	if primary != "" {
		return primary
	}
	return fallback
}

// AuthFailure is a refused PAT or an unrenewable job token. Terminal
// separates "this credential is dead" from "this attempt failed" — only
// a 400/401/403 sets it; timeouts/5xx/empty bodies never record a dead
// credential (the renewal module's load-bearing split).
type AuthRefusal struct {
	Message  string
	Terminal bool
}

func (e *AuthRefusal) Error() string { return e.Message }

// LooksLikePAT: pt- is what the account page mints; anything else is
// not a PAT.
func LooksLikePAT(value string) bool {
	return strings.HasPrefix(strings.TrimSpace(value), "pt-")
}

// JobExchange is the post seam.
type JobExchange func(path string, body map[string]any) (status int, payload map[string]any, err error)

// ExchangePAT trades a pt- token for the short-lived jt-/jrt- pair.
// The PAT itself is never stored — used once here and thrown away,
// which is why an expired pair needs a fresh PAT rather than a refresh.
// The two tokens are short (jt- ~24 h, jrt- ~48 h), unlike the
// year-long device refresh token: callers persist the pair INCLUDING
// the refresh expiry.
func ExchangePAT(pat string, post JobExchange) (map[string]any, error) {
	token := strings.TrimSpace(pat)
	if token == "" {
		return nil, &AuthRefusal{Message: "PAT 为空"}
	}
	if !LooksLikePAT(token) {
		return nil, &AuthRefusal{Message: "PAT 应以 pt- 开头（Qoder 网页版 → 设置 → Personal Access Token 生成）"}
	}
	return postJSONPair(
		post, JobExchangePath, map[string]any{"personal_token": token},
		"兑换", "PAT 无效或已过期，请到 Qoder 网页版 → 设置 → Personal Access Token 重新生成",
	)
}

// RefreshJobToken renews a jrt- pair — a different endpoint from the
// device grant.
func RefreshJobToken(refresh string, post JobExchange) (map[string]any, error) {
	token := strings.TrimSpace(refresh)
	if token == "" {
		return nil, &AuthRefusal{Message: "缺少 refresh_token"}
	}
	return postJSONPair(
		post, JobRefreshPath, map[string]any{"refresh_token": token},
		"续期", "refresh_token 已失效，需重新生成 PAT",
	)
}

func postJSONPair(post JobExchange, path string, body map[string]any, action, invalid string) (map[string]any, error) {
	status, payload, err := post(OpenAPIIntl+path, body)
	if err != nil {
		return nil, &AuthRefusal{Message: "网络错误：" + err.Error()}
	}
	if status == 400 || status == 401 || status == 403 {
		return nil, &AuthRefusal{Message: invalid, Terminal: true}
	}
	if status >= 400 {
		return nil, &AuthRefusal{Message: fmt.Sprintf("%s失败 HTTP %d", action, status)}
	}
	return tokenPair(payload, action)
}

// tokenPair normalises both jobToken answers (they spell the same
// fields twice).
func tokenPair(data map[string]any, action string) (map[string]any, error) {
	access := firstText(data, "token", "device_token", "access_token", "accessToken")
	if access == "" {
		return nil, &AuthRefusal{Message: action + "未返回有效凭证"}
	}
	now := time.Now().Unix()
	expiresAt := EpochSeconds(firstRaw(data, "expire_time", "expires_at", "expiresAt"))
	if expiresAt == 0 {
		if printExpiresIn(data) != nil {
			expiresAt = now + *printExpiresIn(data)
		}
	}
	refreshExpiresAt := EpochSeconds(firstRaw(
		data,
		"refresh_token_expire_time",
		"refresh_token_expires_at",
		"refreshTokenExpiresAt",
	))
	if refreshExpiresAt == 0 && printRefreshIn(data) != nil {
		refreshExpiresAt = now + *printRefreshIn(data)
	}
	return map[string]any{
		"ok":                 true,
		"access_token":       access,
		"refresh_token":      firstText(data, "refresh_token", "refreshToken"),
		"expires_at":         expiresAt,
		"refresh_expires_at": refreshExpiresAt,
	}, nil
}

func printExpiresIn(data map[string]any) *int64 {
	return int64IfNumber(firstRaw(data, "expires_in"))
}

func printRefreshIn(data map[string]any) *int64 {
	return int64IfNumber(firstRaw(data, "refresh_token_expires_in"))
}

func int64IfNumber(value any) *int64 {
	switch typed := value.(type) {
	case float64:
		out := int64(typed)
		return &out
	case int:
		out := int64(typed)
		return &out
	}
	return nil
}

func itoaQ(value int) string {
	return fmt.Sprintf("%d", value)
}

var _ = json.Marshal
