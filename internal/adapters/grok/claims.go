// Package grok — P7 first-pool slice: JWT identity extraction from the
// token response (legacy providers/grok_native.py lines 677-716).
package grok

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// JWTClaims unpacks the payload half of a JWT without verifying the
// signature (identity read, not a trust decision).
func JWTClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return map[string]any{}
	}
	body := parts[1]
	if pad := len(body) % 4; pad != 0 {
		body += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(body)
	if err != nil {
		return map[string]any{}
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return map[string]any{}
	}
	return claims
}

// ExpiresAt derives the expiry: expires_in wins, else the exp claim.
func ExpiresAt(accessToken string, expiresIn any) float64 {
	if number, ok := asFloat(expiresIn); ok && number > 0 {
		return float64(time.Now().UnixNano())/1e9 + number
	}
	claims := JWTClaims(accessToken)
	if exp, ok := asFloat(claims["exp"]); ok {
		return exp
	}
	return 0
}

// AccountFromToken builds an account from a token response, identity
// taken from the JWT (legacy account_from_token).
func AccountFromToken(payload map[string]any, fallbackUID string) Account {
	access := stringOf(payload["access_token"])
	if access == "" {
		access = stringOf(payload["key"])
	}
	claims := JWTClaims(access)
	userID := stringOf(claims["principal_id"])
	if userID == "" {
		userID = stringOf(claims["sub"])
	}
	uid := userID
	if uid == "" {
		uid = fallbackUID
	}
	if uid == "" {
		uid = uuid4Hex()
	}
	return Account{
		UID:          uid,
		AccessToken:  access,
		RefreshToken: stringOf(payload["refresh_token"]),
		UserID:       userID,
		TeamID:       stringOf(claims["team_id"]),
		Email:        stringOf(claims["email"]),
		ExpiresAt:    ExpiresAt(access, payload["expires_in"]),
		Enabled:      true,
		Quota:        map[string]any{},
	}
}

func asFloat(value any) (float64, bool) {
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

func stringOf(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}
