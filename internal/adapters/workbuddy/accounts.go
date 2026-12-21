// Package workbuddy — P7 account-loading slice: reading the credential
// files, parsing the wire shape, and applying the gateway state
// overlays (legacy providers/workbuddy_native.py lines 484-804).
package workbuddy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// AccountFields is the full on-disk account view for the account face.
type AccountFields struct {
	UID              string
	Domain           string
	Realm            string
	AccessToken      string
	RefreshToken     string
	ExpiresAt        float64
	Enabled          bool
	Nickname         string
	Email            string
	Label            string
	EnterpriseID     string
	EgressID         string
	Proxy            string
	Path             string
	RefreshRevoked   bool
	RefreshRevokedAt float64
	QuotaRemaining   float64
	QuotaKnown       bool
}

// accountEmail ports _account_email: the sidecar stores the email in
// nickname; an OAuth-imported account has an empty nickname and only the
// token claims carry it. A display name is deliberately not used — two
// accounts can share one.
func accountEmail(nickname string, claims map[string]any) string {
	text := strings.TrimSpace(nickname)
	if strings.Contains(text, "@") {
		return text
	}
	for _, key := range []string{"email", "preferred_username", "providerUsername"} {
		if value, ok := claims[key].(string); ok && strings.Contains(value, "@") {
			return strings.TrimSpace(value)
		}
	}
	return text
}

// JWTClaimsSlice is the workbuddy-shaped claims reader: the token claims
// are decoded by the caller and passed in here.
func AccountEmailOf(nickname string, claims map[string]any) string {
	return accountEmail(nickname, claims)
}

// AccountFileToFields parses one credential file: token and domain are
// required, enabled is absent-means-true, and decode is the caller's
// at-rest decryptor.
func AccountFileToFields(path string, decode func(string) string) *AccountFields {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	token := strings.TrimSpace(decode(stringOfW(data["accessToken"])))
	domain := strings.TrimSpace(stringOfW(data["domain"]))
	if token == "" || domain == "" {
		return nil
	}
	uid := stringOfW(data["uid"])
	if uid == "" {
		uid = strings.TrimSuffix(filepath.Base(path), ".json")
	}
	expires := 0.0
	switch typed := data["expiresAt"].(type) {
	case float64:
		expires = typed
	}
	enabled := true
	if flag, ok := data["enabled"].(bool); ok {
		enabled = flag
	}
	nickname := stringOfW(data["nickname"])
	return &AccountFields{
		UID:              uid,
		Domain:           domain,
		Realm:            strings.TrimSpace(orDefaultW(stringOfW(data["realm"]), "intl")),
		AccessToken:      token,
		RefreshToken:     decode(stringOfW(data["refreshToken"])),
		ExpiresAt:        expires,
		Enabled:          enabled,
		Nickname:         nickname,
		Email:            accountEmail(nickname, nil),
		EnterpriseID:     stringOfW(data["enterpriseId"]),
		EgressID:         firstNonEmptyW(stringOfW(data["egress_id"]), stringOfW(data["egressId"])),
		Proxy:            stringOfW(data["proxy"]),
		Path:             path,
		RefreshRevoked:   data["refreshRevoked"] == true,
		RefreshRevokedAt: floatOfW(data["refreshRevokedAt"]),
	}
}

// LoadAccountRecords reads every account file that parses, de-duplicated
// by uid, oldest filename order per root. Disabled and expired accounts
// are returned too: the panel must be able to say WHY a pool is empty.
func LoadAccountRecords(directory string, legacy string, decode func(string) string) []AccountFields {
	roots := []string{directory}
	if legacy != "" && legacy != directory {
		roots = append(roots, legacy)
	}
	seen := map[string]bool{}
	out := []AccountFields{}
	for _, root := range roots {
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		names := []string{}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			path := filepath.Join(root, name)
			account := AccountFileToFields(path, decode)
			if account == nil || seen[account.UID] {
				continue
			}
			seen[account.UID] = true
			out = append(out, *account)
		}
	}
	return out
}

// OverlayState is the gateway's own per-account state, applied at load
// so bans, renames and exit bindings survive a restart.
type OverlayState struct {
	Banned                 string
	Enabled                *bool
	Label                  string
	EgressID               string
	ReserveCreditsOverride *float64
}

// ApplyStateOverlay re-applies the operator's overlays onto one loaded
// account: the label lives here (the sidecar owns the credential files),
// as does the exit binding and the ban.
func ApplyStateOverlay(account *AccountFields, overlay OverlayState) {
	if overlay.Banned != "" {
		reason := "banned: " + overlay.Banned
		if len(reason) > 200 {
			reason = reason[:200]
		}
		_ = reason // the face carries disabled_reason separately in AccountFace
		account.Enabled = false
	}
	if overlay.Enabled != nil {
		account.Enabled = *overlay.Enabled
	}
	if overlay.Label != "" {
		account.Label = overlay.Label
	}
	if overlay.EgressID != "" {
		account.EgressID = overlay.EgressID
	}
}

func stringOfW(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func floatOfW(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	}
	return 0
}

func firstNonEmptyW(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func orDefaultW(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
