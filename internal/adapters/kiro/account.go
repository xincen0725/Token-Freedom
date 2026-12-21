// Package kiro ports the legacy providers/kiro_native.py pure-function and
// data surface (P2 module #6, the native-adapter slice): account model,
// ARN/JWT helpers, catalogue row mapping, header synthesis and the
// generateAssistantResponse body builder. Network, eventstream transport,
// refresh loops and console wiring stay in the service layer.
package kiro

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Platform identity and host/endpoint constants.
const (
	Platform       = "kiro"
	DefaultRegion  = "us-east-1"
	CatalogPath    = "/List-Available-Models"
	GeneratePath   = "/generateAssistantResponse"
	Eventstream    = "application/vnd.amazon.eventstream"
	CatalogTTL     = 300.0
	CatalogTimeout = 8.0
)

// RuntimeHosts / ManagementHosts keyed by region.
var RuntimeHosts = map[string]string{
	"us-east-1":    "https://runtime.us-east-1.kiro.dev",
	"eu-central-1": "https://runtime.eu-central-1.kiro.dev",
}

var ManagementHosts = map[string]string{
	"us-east-1":    "https://management.us-east-1.kiro.dev",
	"eu-central-1": "https://management.eu-central-1.kiro.dev",
}

// Sign-in method constants (the client's own table).
const (
	SignInSocial      = "social"
	SignInIDC         = "IdC"
	SignInExternalIDP = "external_idp"
	SignInMachine     = "machine_token"
	SignInAPIKey      = "api_key"
)

// TokenTypes maps authMethod -> x-kiro-token-type (client table verbatim;
// social is absent and IdC maps to SSO_OIDC, which must be omitted).
var TokenTypes = map[string]string{
	"external_idp":  "EXTERNAL_IDP",
	"machine_token": "KIRO_MACHINE_TOKEN",
	"api_key":       "API_KEY",
	"IdC":           "SSO_OIDC",
}

// SignInProviders is the client's label table.
var SignInProviders = map[string]string{
	"BuilderId":   "Builder ID",
	"Enterprise":  "AWS IAM Identity Center",
	"Internal":    "Amazon internal (Midway)",
	"Github":      "GitHub",
	"Google":      "Google",
	"ExternalIdp": "External Identity Provider",
}

// Event-name sets the runtime emits.
var (
	TextEvents       = map[string]bool{"assistantResponseEvent": true}
	ReasoningEvents  = map[string]bool{"reasoningContentEvent": true}
	ToolUseEvents    = map[string]bool{"toolUseEvent": true}
	ToolResultEvents = map[string]bool{"toolResultEvent": true}
	MetadataEvents   = map[string]bool{"metadataEvent": true}
	MeteringEvents   = map[string]bool{"meteringEvent": true}
	ContextEvents    = map[string]bool{"contextUsageEvent": true}
	ErrorEvents      = map[string]bool{
		"error": true, "throttlingError": true, "validationError": true,
		"serviceUnavailableError": true,
	}
)

// Account is one Kiro credential.
type Account struct {
	UID            string
	Token          string
	RefreshToken   string
	ProfileARN     string
	Label          string
	Email          string
	Region         string
	AuthMethod     string
	Provider       string
	ExpiresAt      float64
	Enabled        bool
	EgressID       string
	Proxy          string
	RefreshRevoked bool
	RefreshError   string
	Raw            map[string]any
	Path           string
}

// Expired reports whether the token is past its expiry stamp.
func (a *Account) Expired() bool {
	return a.ExpiresAt != 0 && a.ExpiresAt <= float64(time.Now().Unix())
}

// Renewable reports whether a refresh attempt could still succeed.
func (a *Account) Renewable() bool {
	return a.RefreshToken != "" && !a.RefreshRevoked
}

// RegionFromARN pulls the region part out of a profile ARN.
func RegionFromARN(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) >= 4 && parts[3] != "" {
		return parts[3]
	}
	return ""
}

// AWSAccountFromARN pulls the AWS account number: legacy checks only
// that the field is digits (the fixture carries a single-digit account).
func AWSAccountFromARN(arn string) string {
	parts := strings.Split(arn, ":")
	if len(parts) >= 5 && isDigits(parts[4]) {
		return parts[4]
	}
	return ""
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}

// JWTClaim reads one claim from an id token without verifying the signature
// (the token came from the auth server over TLS in the same call).
func JWTClaim(token, claim string) string {
	if token == "" || strings.Count(token, ".") < 2 {
		return ""
	}
	payload := strings.Split(token, ".")[1]
	padded := payload + strings.Repeat("=", (4-len(payload)%4)%4)
	raw, err := base64.URLEncoding.DecodeString(padded)
	if err != nil {
		return ""
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return ""
	}
	if value, ok := data[claim].(string); ok {
		return value
	}
	return ""
}

// FindProfileARN returns the first arn:...:profile/... string anywhere in a
// profile response (shape searched, not assumed).
func FindProfileARN(payload any) string {
	switch t := payload.(type) {
	case map[string]any:
		for _, value := range t {
			if found := FindProfileARN(value); found != "" {
				return found
			}
		}
		return ""
	case []any:
		for _, value := range t {
			if found := FindProfileARN(value); found != "" {
				return found
			}
		}
		return ""
	case string:
		if strings.HasPrefix(t, "arn:") && strings.Contains(t, "profile") {
			return t
		}
		return ""
	default:
		return ""
	}
}

// UniquePath returns <stem>.json or the first free <stem>-N.json.
func UniquePath(directory, stem string) string {
	candidate := filepath.Join(directory, stem+".json")
	index := 2
	for fileExists(candidate) {
		candidate = filepath.Join(directory, fmt.Sprintf("%s-%d.json", stem, index))
		index++
	}
	return candidate
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// LoadTokenFile reads one kiro-auth-token.json.
func LoadTokenFile(path string) *Account {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil
	}
	token := strings.TrimSpace(asStr(data["accessToken"]))
	if token == "" {
		return nil
	}
	expiresAt := 0.0
	switch t := data["expiresAt"].(type) {
	case string:
		if t != "" {
			normalized := strings.Replace(t, "Z", "+00:00", 1)
			if parsed, err := time.Parse(time.RFC3339, normalized); err == nil {
				expiresAt = float64(parsed.Unix())
			}
		}
	case float64:
		expiresAt = t
	}
	arn := asStr(data["profileArn"])
	return &Account{
		UID:            filepath.Base(path[:len(path)-len(filepath.Ext(path))]),
		Token:          token,
		RefreshToken:   asStr(data["refreshToken"]),
		ProfileARN:     arn,
		Label:          asStr(data["label"]),
		Email:          asStr(data["email"]),
		Region:         firstNonEmpty(RegionFromARN(arn), DefaultRegion),
		AuthMethod:     asStr(data["authMethod"]),
		Provider:       asStr(data["provider"]),
		Enabled:        data["enabled"] == nil || data["enabled"] != false,
		ExpiresAt:      expiresAt,
		EgressID:       asStr(data["egress_id"]),
		Proxy:          asStr(data["proxy"]),
		RefreshRevoked: data["refresh_revoked"] == true,
		RefreshError:   asStr(data["refresh_error"]),
		Raw:            data,
		Path:           path,
	}
}

func asStr(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return fmt.Sprintf("%v", t)
	default:
		return ""
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// LoadAccounts reads one token file, or every *.json in a directory. Every
// readable file is returned; duplicates are prevented at creation, never by
// dropping data at read time.
func LoadAccounts(accountFile string) []*Account {
	if accountFile == "" {
		return nil
	}
	info, err := os.Stat(accountFile)
	if err != nil {
		return nil
	}
	if info.IsDir() {
		matches, _ := filepath.Glob(filepath.Join(accountFile, "*.json"))
		sort.Strings(matches)
		out := []*Account{}
		for _, path := range matches {
			if account := LoadTokenFile(path); account != nil {
				out = append(out, account)
			}
		}
		return out
	}
	if account := LoadTokenFile(accountFile); account != nil {
		return []*Account{account}
	}
	return nil
}
