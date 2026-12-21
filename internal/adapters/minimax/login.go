// Package minimax — P7 login slice: request signing, PKCE, and the
// device/token response plumbing (legacy providers/minimax_login.py
// lines 209-405).
package minimax

import (
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"time"
)

// OAuth2 and protocol constants from the legacy module.
const (
	ClientID             = "mcode-public"
	Scope                = "agent.default"
	Audience             = "agent-backend"
	DeviceGrant          = "urn:ietf:params:oauth:grant-type:device_code"
	RefreshMarginSeconds = 300
)

// EmptyBody is what the client hashes for a bodyless GET: "" produces a
// different digest and the upstream rejects it.
const EmptyBody = "{}"

// EmptyPostBody is what it hashes for a POST that carries no body. GET
// and POST do NOT share this sentinel; using the wrong one yields
// "400 invalid signature" before authentication is even attempted.
const EmptyPostBody = ""

// signSecret is hardcoded in the client (feedback-log-queue.js:88, the
// same constant in account-identity.js). Every install ships the same
// one — it is not a per-install secret.
const signSecret = "I*7Cf%WZ#S&%1RlZJ&C2"

func b64url(raw []byte) string {
	return base64.RawURLEncoding.EncodeToString(raw)
}

// MakePKCE returns (verifier, challenge) for S256. The verifier must
// survive to the poll.
func MakePKCE() (string, string) {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	verifier := b64url(raw)
	digest := sha256.Sum256([]byte(verifier))
	return verifier, b64url(digest[:])
}

// quoteAll percent-encodes every byte except letters, digits and the
// unreserved set "_.-~" — the exact semantics of
// urllib.parse.quote(text, safe="").
func quoteAll(text string) string {
	const upper = "0123456789ABCDEF"
	out := make([]byte, 0, len(text)*3)
	for index := 0; index < len(text); index++ {
		ch := text[index]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '_' || ch == '.' ||
			ch == '-' || ch == '~' {
			out = append(out, ch)
			continue
		}
		out = append(out, '%', upper[ch>>4], upper[ch&0x0F])
	}
	return string(out)
}

// SignHeaders computes the three request-signature headers exactly as
// the client does:
//
//	yy          = md5(quote(path+query, safe='') + "_" + body + md5(now_ms) + "ooui")
//	x-signature = md5(str(second) + SECRET)
//
// yy covers path + query + body, so it cannot be reused across two
// requests or copied from another call's capture.
func SignHeaders(pathAndQuery, body string, nowMs int64) map[string]string {
	if nowMs == 0 {
		nowMs = time.Now().UnixMilli()
	}
	second := nowMs / 1000
	inner := md5.Sum([]byte(itoa64(nowMs)))
	yy := md5.Sum([]byte(quoteAll(pathAndQuery) + "_" + body + hex.EncodeToString(inner[:]) + "ooui"))
	stamp := md5.Sum([]byte(itoa64(second) + signSecret))
	return map[string]string{
		"yy":          hex.EncodeToString(yy[:]),
		"x-timestamp": itoa64(second),
		"x-signature": hex.EncodeToString(stamp[:]),
	}
}

// DeviceCodeBody is the device authorization form.
func DeviceCodeBody(challenge string) map[string]string {
	return map[string]string{
		"client_id":             ClientID,
		"scope":                 Scope,
		"audience":              Audience,
		"code_challenge":        challenge,
		"code_challenge_method": "S256",
	}
}

// PollTokenBody is the device-code redemption form.
func PollTokenBody(deviceCode, verifier string) map[string]string {
	return map[string]string{
		"grant_type":    DeviceGrant,
		"device_code":   deviceCode,
		"client_id":     ClientID,
		"code_verifier": verifier,
	}
}

// RefreshTokenBody is the refresh form. The old refresh token dies
// here; callers must persist the response before anything else.
func RefreshTokenBody(refresh string) map[string]string {
	return map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": refresh,
		"client_id":     ClientID,
	}
}

// ApplyTokenResponse writes a token response onto the account fields in
// place. A response that omits refresh_token keeps the current one: the
// upstream only rotates when it issues a new value, and dropping the old
// one on a partial response would strand the account.
func ApplyTokenResponse(account *Account, payload map[string]any, nowSeconds float64) {
	if access := stringOfValue(payload["access_token"]); access != "" {
		account.AccessToken = access
	}
	if rotated := stringOfValue(payload["refresh_token"]); rotated != "" {
		account.RefreshToken = rotated
	}
	seconds := 43200.0
	if raw, ok := payload["expires_in"].(float64); ok {
		seconds = raw
	} else if number, ok := numberOf(payload["expires_in"]); ok {
		seconds = number
	}
	if seconds < 60.0 {
		seconds = 60.0
	}
	if nowSeconds == 0 {
		nowSeconds = float64(time.Now().UnixNano()) / 1e9
	}
	account.ExpiresAt = nowSeconds + seconds
}

func stringOfValue(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func numberOf(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	}
	return 0, false
}

func itoa64(value int64) string {
	if value == 0 {
		return "0"
	}
	if value < 0 {
		return "-" + itoa64(-value)
	}
	digits := ""
	for value > 0 {
		digits = string(rune('0'+value%10)) + digits
		value /= 10
	}
	return digits
}
