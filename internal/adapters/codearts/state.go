package codearts

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// StatePath resolves the codearts account store the way legacy
// state_path(account_file) does: an explicit file wins, otherwise
// $APIHUB_DATA_DIR/codearts/state.json or data/codearts/state.json.
func StatePath(accountFile string) string {
	if accountFile != "" {
		return accountFile
	}
	root := os.Getenv("APIHUB_DATA_DIR")
	if root == "" {
		root = "data"
	}
	return filepath.Join(root, "codearts", "state.json")
}

func anyString(row map[string]any, keys ...string) string {
	for _, key := range keys {
		if raw, ok := row[key]; ok {
			if text := pyStrC(raw); text != "" && text != "None" {
				return text
			}
		}
	}
	return ""
}

func mapOf(value any) map[string]any {
	if typed, ok := value.(map[string]any); ok {
		return typed
	}
	return nil
}

// IdentityFromRefreshToken ports _identity_from_refresh_token: read the
// account identity the refresh JWT already asserts (signature not checked).
// user_profile is a base64 JSON string; principal_urn's last segment is the
// user name.
func IdentityFromRefreshToken(token string) map[string]string {
	out := map[string]string{"account_id": "", "principal_id": "", "user_name": ""}
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return out
	}
	segment := parts[1]
	if pad := len(segment) % 4; pad != 0 {
		segment += strings.Repeat("=", 4-pad)
	}
	raw, err := base64.URLEncoding.DecodeString(segment)
	if err != nil {
		return out
	}
	var payload map[string]any
	if json.Unmarshal(raw, &payload) != nil || payload == nil {
		return out
	}
	profile, _ := payload["user_profile"]
	if text, ok := profile.(string); ok && text != "" {
		padded := text
		if pad := len(padded) % 4; pad != 0 {
			padded += strings.Repeat("=", 4-pad)
		}
		if decoded, err := base64.URLEncoding.DecodeString(padded); err == nil {
			var parsed map[string]any
			if json.Unmarshal(decoded, &parsed) == nil && parsed != nil {
				profile = parsed
			}
		}
	}
	fields := mapOf(profile)
	urn := pyStrC(fields["principal_urn"])
	name := ""
	if urn != "" && urn != "None" {
		if idx := strings.LastIndex(urn, ":"); idx >= 0 {
			name = urn[idx+1:]
		} else {
			name = urn
		}
		if slash := strings.Index(name, "/"); slash >= 0 {
			name = name[slash+1:]
		}
	}
	for key, want := range map[string]string{"account_id": "account_id", "principal_id": "principal_id"} {
		if value := pyStrC(fields[want]); value != "" && value != "None" {
			out[key] = value
		}
	}
	out["user_name"] = name
	return out
}

// AccountFromRow ports _account_from_row: map one persisted row (camelCase
// fallbacks included) into an Account; a row without any id yields nil.
func AccountFromRow(row any) *Account {
	dict := mapOf(row)
	if dict == nil {
		return nil
	}
	accessKey := anyString(dict, "access_key", "accessKey")
	accountID := anyString(dict, "account_id", "accountId", "domain_id", "domainId")
	if accountID == "" {
		accountID = accessKey
	}
	if accountID == "" {
		return nil
	}
	loginContext := mapOf(dict["login_context"])
	if loginContext == nil {
		loginContext = mapOf(dict["loginContext"])
	}
	var dpop *DPoPKeyPair
	verifier := ""
	if loginContext != nil {
		keypair := mapOf(loginContext["dpopKeyPair"])
		if keypair == nil {
			keypair = mapOf(loginContext["dpop_key_pair"])
		}
		if keypair != nil {
			if privateJWK := mapOf(keypair["privateKeyJwk"]); len(privateJWK) > 0 {
				dpop = &DPoPKeyPair{PrivateJWK: privateJWK, PublicJWK: mapOf(keypair["publicKeyJwk"])}
				if dpop.PublicJWK == nil {
					dpop.PublicJWK = map[string]any{}
				}
			}
		}
		pkce := mapOf(loginContext["pkcePair"])
		if pkce == nil {
			pkce = mapOf(loginContext["pkce_pair"])
		}
		if pkce != nil {
			verifier = pyStrC(pkce["codeVerifier"])
		}
	}
	refresh := anyString(dict, "refresh_token", "refreshToken")
	userName := pyStrC(dict["user_name"])
	if (userName == "" || userName == "None") && refresh != "" {
		userName = IdentityFromRefreshToken(refresh)["user_name"]
	}
	expiresRaw, hasExpires := dict["expires_at"]
	if !hasExpires || !pyTruthyC(expiresRaw) {
		expiresRaw = dict["expiresAt"]
	}
	enabled := true
	if raw, ok := dict["enabled"]; ok {
		if flag, isBool := raw.(bool); isBool {
			enabled = flag
		}
	}
	account := &Account{
		AccountID:      accountID,
		AccessKey:      accessKey,
		SecretKey:      anyString(dict, "secret_key", "secretKey"),
		SecurityToken:  anyString(dict, "security_token", "securitytoken", "accessToken"),
		ExpiresAt:      EpochFromAny(expiresRaw),
		RefreshToken:   refresh,
		DPoP:           dpop,
		HasDpop:        dpop != nil,
		PKCEVerifier:   verifier,
		DomainID:       anyString(dict, "domain_id", "domainId"),
		UserName:       userName,
		Label:          anyString(dict, "label", "name"),
		Enabled:        enabled,
		Proxy:          anyString(dict, "proxy"),
		EgressID:       anyString(dict, "egress_id"),
		RefreshRevoked: dict["refresh_revoked"] == true,
		RefreshError:   pyStrC(dict["refresh_error"]),
	}
	if account.RefreshError == "None" {
		account.RefreshError = ""
	}
	return account
}

// RowFromAccount ports _account_to_row: the persisted row including the DPoP
// key pair (the refresh token is bound to its thumbprint, so losing the key
// makes the login unusable) and the PKCE verifier.
func RowFromAccount(account *Account) map[string]any {
	row := map[string]any{
		"account_id":              account.AccountID,
		"access_key":              account.AccessKey,
		"secret_key":              account.SecretKey,
		"security_token":          account.SecurityToken,
		"expires_at":              account.ExpiresAt,
		"refresh_token":           account.RefreshToken,
		"domain_id":               account.DomainID,
		"user_name":               account.UserName,
		"label":                   account.Label,
		"enabled":                 account.Enabled,
		"proxy":                   account.Proxy,
		"egress_id":               account.EgressID,
		"refresh_revoked":         account.RefreshRevoked,
		"refresh_error":           account.RefreshError,
		"credit_cool_until":       float64(0),
		"credit_exhausted_streak": 0,
	}
	if account.DPoP != nil {
		row["login_context"] = map[string]any{
			"dpopKeyPair": map[string]any{
				"privateKeyJwk": account.DPoP.PrivateJWK,
				"publicKeyJwk":  account.DPoP.PublicJWK,
			},
			"pkcePair": map[string]any{"codeVerifier": account.PKCEVerifier},
		}
	}
	return row
}

// LoadState reads the account list from the state file, tolerating a bare
// array or a missing/unreadable file (yields an empty slice).
func LoadState(accountFile string) []*Account {
	raw, err := os.ReadFile(StatePath(accountFile))
	if err != nil {
		return []*Account{}
	}
	var payload any
	if json.Unmarshal(raw, &payload) != nil {
		return []*Account{}
	}
	var rows []any
	switch typed := payload.(type) {
	case map[string]any:
		rows, _ = typed["accounts"].([]any)
	case []any:
		rows = typed
	}
	out := []*Account{}
	for _, row := range rows {
		if account := AccountFromRow(row); account != nil {
			out = append(out, account)
		}
	}
	return out
}

// SaveState writes the whole account list atomically as
// {"platform":"codearts","accounts":[...]} with a trailing newline.
func SaveState(accountFile string, accounts []*Account) error {
	path := StatePath(accountFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	rows := make([]map[string]any, 0, len(accounts))
	for _, account := range accounts {
		rows = append(rows, RowFromAccount(account))
	}
	raw, err := json.MarshalIndent(map[string]any{"platform": "codearts", "accounts": rows}, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// PersistAccount upserts one account into the state file, leaving sibling
// rows intact: a renewal of one login must never drop the other logins.
func PersistAccount(accountFile string, account *Account) error {
	existing := LoadState(accountFile)
	replaced := false
	for index, current := range existing {
		if current.AccountID == account.AccountID {
			existing[index] = account
			replaced = true
			break
		}
	}
	if !replaced {
		existing = append(existing, account)
	}
	return SaveState(accountFile, existing)
}
