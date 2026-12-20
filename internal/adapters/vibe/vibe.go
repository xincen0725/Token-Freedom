// Package vibe ports the Vibe Coding native adapter's credential-side
// pure functions (legacy providers/vibe_native.py): token expiry recovery,
// PKCE, pasted-callback parsing, JWT claims, bundle unwrapping and the
// desktop safeStorage detection. No golden stream sample exists for vibe
// yet; this surface is pinned by a constructed diff battery.
package vibe

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
)

// DesktopClientID is the desktop client's OAuth audience; the fallback
// guess when a token carries no readable aud.
const DesktopClientID = "88df79e3-3a98-4624-92fe-c607ecf06f1d"

// ExpiresAt recovers the access token's death instant. expires_at is an
// epoch float in the client's own file and is used verbatim when present;
// a JWT exp covers a hand-exported bundle; neither means 0.0 (no expiry
// stated), never guessed.
func ExpiresAt(tokens map[string]any) float64 {
	for _, key := range []string{"expires_at", "expiresAt"} {
		if raw, ok := tokens[key]; ok {
			if number, ok := toFloat(raw); ok && number > 0 {
				return number
			}
		}
	}
	for _, key := range []string{"access_token", "accessToken", "id_token", "idToken"} {
		token, ok := tokens[key].(string)
		if !ok || strings.Count(token, ".") != 2 {
			continue
		}
		claims := ClaimsOf(token)
		if len(claims) == 0 {
			continue
		}
		if exp, ok := claims["exp"]; ok {
			if number, ok := toFloat(exp); ok && number > 0 {
				return number
			}
		}
	}
	return 0.0
}

// PKCEPair builds a PKCE verifier and its S256 challenge. The issuer lists
// only S256, so the plain method would be refused.
func PKCEPair() (string, string) {
	raw := make([]byte, 48)
	_, _ = rand.Read(raw)
	verifier := base64.RawURLEncoding.EncodeToString(raw)
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

// ExtractParam pulls one query parameter out of whatever the operator
// pasted: a full callback URL, a bare query string, or the raw value.
func ExtractParam(pasted, name string) string {
	text := strings.TrimSpace(pasted)
	if text == "" {
		return ""
	}
	query := ""
	switch {
	case strings.Contains(text, "://"):
		if parsed, err := url.Parse(text); err == nil {
			query = parsed.RawQuery
		}
	case strings.Contains(text, "?"):
		query = strings.SplitN(text, "?", 2)[1]
	case strings.Contains(text, "="):
		query = text
	default:
		return ""
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}
	if list := values[name]; len(list) > 0 {
		return list[0]
	}
	return ""
}

// ExtractCode reads the code from a callback URL, or the raw string when
// it is one.
func ExtractCode(pasted string) string {
	if extracted := ExtractParam(pasted, "code"); extracted != "" {
		return extracted
	}
	text := strings.TrimSpace(pasted)
	if text != "" && !strings.Contains(text, "=") && !strings.Contains(text, "://") && !strings.Contains(text, "?") {
		return text
	}
	return ""
}

// ClaimsOf decodes a JWT payload, or {} — a display field that never
// raises.
func ClaimsOf(token any) map[string]any {
	text, ok := token.(string)
	if !ok || strings.Count(text, ".") != 2 {
		return map[string]any{}
	}
	segment := strings.Split(text, ".")[1]
	segment += strings.Repeat("=", (4-len(segment)%4)%4)
	decoded, err := base64.RawURLEncoding.DecodeString(segment)
	if err != nil {
		if padded, padErr := base64.URLEncoding.DecodeString(segment); padErr == nil {
			decoded = padded
		} else {
			return map[string]any{}
		}
	}
	var out map[string]any
	if err := json.Unmarshal(decoded, &out); err != nil {
		return map[string]any{}
	}
	if out == nil {
		return map[string]any{}
	}
	return out
}

// ClientIDFor recovers which OAuth client an account was authorised
// under, and whether we know. Reading it from the account's own id_token
// beats the constant: the issuer binds a refresh token to the client_id
// used at the authorise step, so a refresh that names a different one
// answers invalid_grant. When the token carries no readable aud the
// desktop constant is a *guess* — flagged false so a wrong client_id
// never turns invalid_grant into "account dead, re-login".
func ClientIDFor(idToken string) (string, bool) {
	claims := ClaimsOf(idToken)
	aud := claims["aud"]
	if text, ok := aud.(string); ok && text != "" {
		return text, true
	}
	if list, ok := aud.([]any); ok && len(list) > 0 {
		if first, ok := list[0].(string); ok && first != "" {
			return first, true
		}
	}
	return DesktopClientID, false
}

// Unwrap finds the token bundle inside whatever wrapper the file uses:
// a bare bundle, the CLI store
// ({"version":1,"entries":{"cli-oidc:v1:tokens":"<json string>"}}), or a
// console export ({"tokens":{…}}). The CLI store keeps the bundle as a
// JSON *string*, which is why reading the outer object alone reports "no
// access token" for a file that has one.
func Unwrap(payload any) map[string]any {
	dict, ok := payload.(map[string]any)
	if !ok {
		return nil
	}
	if entries, ok := dict["entries"].(map[string]any); ok {
		for _, value := range entries {
			switch typed := value.(type) {
			case string:
				var inner map[string]any
				if err := json.Unmarshal([]byte(typed), &inner); err != nil {
					continue
				}
				if hasAccess(inner) {
					return inner
				}
			case map[string]any:
				if hasAccess(typed) {
					return typed
				}
			}
		}
		return nil
	}
	if nested, ok := dict["tokens"].(map[string]any); ok {
		return nested
	}
	return dict
}

func hasAccess(bundle map[string]any) bool {
	return bundle["access_token"] != nil || bundle["accessToken"] != nil
}

// SafeStorageBlob reports whether this file is an Electron safeStorage
// ciphertext: the desktop variant stores {tokens, version:2} encrypted
// under the key authOidcTokens. Detected so the account page can say
// "export it from the CLI" instead of "no token".
func SafeStorageBlob(payload any) bool {
	dict, ok := payload.(map[string]any)
	if !ok {
		return false
	}
	if blob, ok := dict["tokens"].(string); ok && len(blob) > 64 && strings.Count(blob, ".") != 2 {
		return !strings.HasPrefix(blob, "{")
	}
	return dict["encrypted"] == true
}

// AccountFromBundle maps the client's own token bundle onto the account
// fields the console shows. tenant may be nested or flattened; both are
// read because exporting by hand is the normal way an account arrives.
type AccountFields struct {
	IDToken          string
	AccessToken      string
	RefreshToken     string
	OrgID            string
	WorkspaceID      string
	Subject          string
	Email            string
	Label            string
	Enabled          bool
	ExpiresAt        float64
	EgressID         string
	Proxy            string
	RefreshRevoked   bool
	RefreshRevokedAt float64
}

func AccountFromBundle(tokens map[string]any) AccountFields {
	tenant := map[string]any{}
	if nested, ok := tokens["tenant"].(map[string]any); ok {
		tenant = nested
	}
	idToken := firstString(tokens["id_token"], tokens["idToken"])
	access := firstString(tokens["access_token"], tokens["accessToken"], tokens["api_key"])
	idClaims := ClaimsOf(idToken)
	accessClaims := ClaimsOf(access)
	claims := idClaims
	if len(claims) == 0 {
		claims = accessClaims
	}
	return AccountFields{
		IDToken:      idToken,
		AccessToken:  access,
		RefreshToken: firstString(tokens["refresh_token"], tokens["refreshToken"]),
		OrgID: firstString(tokens["org_id"], tokens["organization_id"],
			tenant["organization_id"], tenant["org_id"], claims["org_id"]),
		WorkspaceID:      firstString(tokens["workspace_id"], tenant["workspace_id"], claims["workspace_id"]),
		Subject:          firstString(tokens["subject"], claims["sub"]),
		Email:            firstString(tokens["email"], claims["email"]),
		Label:            firstString(tokens["label"]),
		Enabled:          tokens["enabled"] == nil || tokens["enabled"] != false,
		ExpiresAt:        ExpiresAt(tokens),
		EgressID:         firstString(tokens["egress_id"], tokens["egressId"]),
		Proxy:            firstString(tokens["proxy"]),
		RefreshRevoked:   tokens["refresh_revoked"] == true,
		RefreshRevokedAt: floatOrDefault(tokens["refresh_revoked_at"]),
	}
}

func firstString(values ...any) string {
	for _, value := range values {
		if text, ok := value.(string); ok && text != "" {
			return text
		}
	}
	return ""
}

func toFloat(value any) (float64, bool) {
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

func floatOrDefault(value any) float64 {
	number, _ := toFloat(value)
	return number
}
