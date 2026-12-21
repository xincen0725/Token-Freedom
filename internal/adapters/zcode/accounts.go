// Package zcode — P7 accounts slice: the account record loader and the
// browser cookie jar reader (legacy providers/zcode_native.py lines
// 272-364, 1036-1061).
package zcode

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Account is one ZCode login.
type AccountRecord struct {
	UID string
	// Token is the OAuth business JWT sent as the bearer.
	Token     string
	DeviceMID string
	Label     string
	Email     string
	// CodingPlanAPIKey is the second credential for the off-peak
	// channel; the normal channel authenticates with the JWT alone.
	CodingPlanAPIKey string
	Family           string
	ExpiresAt        int64
	Enabled          bool
	EgressID         string
	Proxy            string
	Claims           map[string]any
	Raw              map[string]any
	Path             string
	EgressError      string
	Quota            map[string]any
}

// Expired mirrors the legacy wall-clock check.
func (a *AccountRecord) Expired() bool {
	return a.ExpiresAt > 0 && a.ExpiresAt <= time.Now().Unix()
}

// Fingerprint is one account = one deviceMid = one lane.
func (a *AccountRecord) Fingerprint() string {
	return a.UID + ":" + a.DeviceMID
}

// JWTClaimsQ unpacks the payload half of a JWT without verifying the
// signature — identity read only, like the legacy _jwt_claims.
func JWTClaimsQ(token string) map[string]any {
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

// AccountFromFile parses one account record; an unreadable or
// credential-less file is absent, not an error.
func AccountFromFile(path string) *AccountRecord {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var data map[string]any
	if json.Unmarshal(raw, &data) != nil {
		return nil
	}
	token := strings.TrimSpace(stringOfQ(data["token"]))
	if token == "" {
		return nil
	}
	expiresAt := int64(intOfQ(data["expires_at"]))
	if expiresAt == 0 {
		// card_expires_at is epoch MILLISECONDS on the sidecar export.
		card := int64(intOfQ(data["card_expires_at"]))
		if card > 10_000_000_000 {
			expiresAt = card / 1000
		} else {
			expiresAt = card
		}
	}
	claims, _ := data["claims"].(map[string]any)
	if len(claims) == 0 {
		claims = JWTClaimsQ(token)
	}
	stem := strings.TrimSuffix(filepath.Base(path), ".json")
	uid := stringOfQ(data["id"])
	if uid == "" {
		uid = stem
	}
	enabled := true
	if flag, ok := data["enabled"].(bool); ok {
		enabled = flag
	}
	email := stringOfQ(data["email"])
	if email == "" {
		email = stringOfQ(claims["email"])
	}
	quota, _ := data["quota"].(map[string]any)
	if quota == nil {
		quota = map[string]any{}
	}
	return &AccountRecord{
		UID:              strings.TrimSpace(uid),
		Token:            token,
		DeviceMID:        stringOfQ(data["device_mid"]),
		Label:            stringOfQ(data["label"]),
		Email:            strings.TrimSpace(email),
		CodingPlanAPIKey: strings.TrimSpace(stringOfQ(data["coding_plan_api_key"])),
		Family:           stringOfQ(data["family"]),
		ExpiresAt:        expiresAt,
		Enabled:          enabled,
		EgressID:         stringOfQ(data["egress_id"]),
		Proxy:            stringOfQ(data["proxy"]),
		Claims:           claims,
		Raw:              data,
		Path:             path,
		Quota:            quota,
	}
}

// LoadAccounts reads one account file, or every *.json in a directory.
func LoadAccounts(accountFile string) []AccountRecord {
	if accountFile == "" {
		return []AccountRecord{}
	}
	info, err := os.Stat(accountFile)
	if err != nil {
		return []AccountRecord{}
	}
	out := []AccountRecord{}
	if info.IsDir() {
		entries, _ := os.ReadDir(accountFile)
		names := []string{}
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
				names = append(names, entry.Name())
			}
		}
		sort.Strings(names)
		for _, name := range names {
			if account := AccountFromFile(filepath.Join(accountFile, name)); account != nil {
				out = append(out, *account)
			}
		}
		return out
	}
	if account := AccountFromFile(accountFile); account != nil {
		out = append(out, *account)
	}
	return out
}

// LoadCookieJar reads a browser cookie export in either of the two
// common shapes: a bare array (EditThisCookie / Playwright storage
// state) or {"cookies": [...]}. Only cookies that belong to a z.ai host
// are kept — sending unrelated cookies to the auth page is noise.
func LoadCookieJar(path string) []map[string]string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return []map[string]string{}
	}
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return []map[string]string{}
	}
	var rows []any
	switch typed := doc.(type) {
	case map[string]any:
		rows, _ = typed["cookies"].([]any)
	case []any:
		rows = typed
	default:
		return []map[string]string{}
	}
	jar := []map[string]string{}
	for _, rawRow := range rows {
		row, ok := rawRow.(map[string]any)
		if !ok {
			continue
		}
		name := strings.TrimSpace(stringOfQ(row["name"]))
		value, exists := row["value"]
		domain := stringOfQ(row["domain"])
		if name == "" || !exists || value == nil {
			continue
		}
		if !strings.Contains(domain, "z.ai") {
			continue
		}
		jar = append(jar, map[string]string{
			"name":   name,
			"value":  stringOfQ(value),
			"domain": domain,
		})
	}
	return jar
}

// FindAccount accepts an exact uid or a unique prefix, mirroring the
// legacy console lookup.
func FindAccount(accounts []AccountRecord, prefix string) *AccountRecord {
	for index := range accounts {
		if accounts[index].UID == prefix {
			return &accounts[index]
		}
	}
	var found *AccountRecord
	matched := 0
	for index := range accounts {
		if strings.HasPrefix(accounts[index].UID, prefix) || strings.HasPrefix(accounts[index].Email, prefix) {
			matched++
			found = &accounts[index]
		}
	}
	if matched == 1 {
		return found
	}
	return nil
}

func stringOfQ(value any) string {
	if text, ok := value.(string); ok {
		return text
	}
	return ""
}

func intOfQ(value any) int64 {
	switch typed := value.(type) {
	case float64:
		return int64(typed)
	case int:
		return int64(typed)
	case int64:
		return typed
	case string:
		var out int64
		for _, r := range typed {
			if r < '0' || r > '9' {
				break
			}
			out = out*10 + int64(r-'0')
		}
		return out
	}
	return 0
}
