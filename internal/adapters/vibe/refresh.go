package vibe

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
	"github.com/xincen0725/token-freedom/internal/core/renewal"
)

// OIDC constants from legacy providers/vibe_login.py and vibe_native.py.
const (
	// IssuerDefault is the OAuth issuer; discovery is read under it.
	IssuerDefault = "https://auth.mistral.ai"
	// DiscoveryPath is relative to the issuer.
	DiscoveryPath = "/.well-known/openid-configuration"
	// CLIClientID is the client id used when the account's id_token carries
	// no readable audience. A guess: invalid_grant under a guessed id must
	// never be read as a dead account.
	CLIClientID = "829da7e7-628f-4795-829a-8cca609c76d4"
	// DiscoveryTTLSeconds caches the token endpoint per issuer.
	DiscoveryTTLSeconds = 3600.0
	// RefreshTimeoutSeconds bounds one token-endpoint exchange.
	RefreshTimeoutSeconds = 30.0
)

// RefreshOIDC ports vibe_login.refresh: one attempt on one exit. It returns
// the token response verbatim (access_token / refresh_token / id_token /
// expires_in), {"error": ..., "error_description": ...} when the issuer
// answered with an OAuth error, or nil/empty when the exchange could not be
// completed (transport, 5xx/429, unparsable). No retry here: exit rotation
// is the caller's decision.
func RefreshOIDC(transport Transport, refreshToken, clientID, issuer string) map[string]any {
	if refreshToken == "" {
		return nil
	}
	base := strings.TrimRight(issuer, "/")
	if base == "" {
		base = IssuerDefault
	}
	endpoint := ""
	if raw, err := transport.Do("GET", base+DiscoveryPath, map[string]string{"accept": "application/json"}, nil); err == nil && raw != nil && raw.StatusCode < 400 {
		var payload map[string]any
		if json.Unmarshal(raw.Body, &payload) == nil {
			endpoint, _ = payload["token_endpoint"].(string)
		}
	}
	if endpoint == "" {
		// Deliberately not defaulted to /oauth2/token: a guess sends the
		// single-use refresh token to a path that may not exist.
		return nil
	}
	if clientID == "" {
		clientID = CLIClientID
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {clientID},
	}
	response, err := transport.Do("POST", endpoint, map[string]string{
		"content-type": "application/x-www-form-urlencoded",
		"accept":       "application/json",
	}, []byte(form.Encode()))
	if err != nil || response == nil {
		return nil
	}
	if response.StatusCode >= 400 {
		var failure map[string]any
		if json.Unmarshal(response.Body, &failure) != nil {
			failure = nil
		}
		if failure != nil && pyTruthy(failure["error"]) {
			return map[string]any{
				"error":             pyStrV(failure["error"]),
				"error_description": pyStrV(failure["error_description"]),
			}
		}
		if RetryableStatuses[response.StatusCode] || (response.StatusCode >= 500 && response.StatusCode < 600) {
			return nil
		}
		return map[string]any{"error": fmt.Sprintf("http_%d", response.StatusCode)}
	}
	var payload map[string]any
	if json.Unmarshal(response.Body, &payload) != nil || payload == nil {
		return nil
	}
	return payload
}

// Renewer owns one account's refresh flow: per-account serialisation, the
// single-exit exchange through the account's own line, verdict recording
// with cool-off, rotation persistence and the learned exit. It ports
// VibeNativeClient._renew for the direct-exit case (no egress pool, no
// comm-check, no alternate exits).
type Renewer struct {
	// Transport performs the discovery GET and token POST. nil builds the
	// default HTTP transport (honouring account.Proxy when set).
	Transport Transport
	// Persist writes the rotated bundle; nil skips persistence.
	Persist func(Account) error
	// Now is the wall clock in epoch seconds; nil uses time.Now.
	Now func() float64
	// Issuer overrides IssuerDefault.
	Issuer string

	locks   sync.Map // uid -> *sync.Mutex
	cacheMu sync.Mutex
	cache   map[string]discoveryCacheEntry
}

type discoveryCacheEntry struct {
	at       float64
	endpoint string
}

func (r *Renewer) now() float64 {
	if r.Now != nil {
		return r.Now()
	}
	return float64(time.Now().UnixNano()) / 1e9
}

func (r *Renewer) issuer() string {
	if r.Issuer != "" {
		return r.Issuer
	}
	return IssuerDefault
}

func (r *Renewer) lockFor(uid string) *sync.RWMutex {
	key := uid
	if key == "" {
		key = "\x00anonymous"
	}
	actual, _ := r.locks.LoadOrStore(key, &sync.RWMutex{})
	return actual.(*sync.RWMutex)
}

// transportFor returns the transport for one exit. An explicit Transport
// wins (tests); otherwise a proxy-bound HTTP client honours account.Proxy.
func (r *Renewer) transportFor(proxy string) Transport {
	if r.Transport != nil {
		return r.Transport
	}
	client := &http.Client{Timeout: time.Duration(RefreshTimeoutSeconds * float64(time.Second))}
	if proxy != "" {
		if parsed, err := url.Parse(proxy); err == nil {
			client.Transport = &http.Transport{Proxy: http.ProxyURL(parsed)}
		}
	}
	return &zcode.HTTPTransport{Client: client}
}

// tokenEndpoint reads (and caches for an hour) the issuer's token_endpoint.
func (r *Renewer) tokenEndpoint(transport Transport, issuer string) string {
	base := strings.TrimRight(issuer, "/")
	if base == "" {
		base = IssuerDefault
	}
	r.cacheMu.Lock()
	if entry, ok := r.cache[base]; ok && r.now()-entry.at < DiscoveryTTLSeconds {
		r.cacheMu.Unlock()
		return entry.endpoint
	}
	r.cacheMu.Unlock()
	raw, err := transport.Do("GET", base+DiscoveryPath, map[string]string{"accept": "application/json"}, nil)
	if err != nil || raw == nil || raw.StatusCode >= 400 {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(raw.Body, &payload) != nil {
		return ""
	}
	endpoint, _ := payload["token_endpoint"].(string)
	if endpoint == "" {
		return ""
	}
	r.cacheMu.Lock()
	if r.cache == nil {
		r.cache = map[string]discoveryCacheEntry{}
	}
	r.cache[base] = discoveryCacheEntry{at: r.now(), endpoint: endpoint}
	r.cacheMu.Unlock()
	return endpoint
}

// refresh performs one attempt through one exit using the cached discovery.
func (r *Renewer) refresh(transport Transport, refreshToken, clientID, issuer string) map[string]any {
	if refreshToken == "" {
		return nil
	}
	endpoint := r.tokenEndpoint(transport, issuer)
	if endpoint == "" {
		return nil
	}
	if clientID == "" {
		clientID = CLIClientID
	}
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {clientID},
	}
	response, err := transport.Do("POST", endpoint, map[string]string{
		"content-type": "application/x-www-form-urlencoded",
		"accept":       "application/json",
	}, []byte(form.Encode()))
	if err != nil || response == nil {
		return nil
	}
	if response.StatusCode >= 400 {
		var failure map[string]any
		if json.Unmarshal(response.Body, &failure) != nil {
			failure = nil
		}
		if failure != nil && pyTruthy(failure["error"]) {
			return map[string]any{
				"error":             pyStrV(failure["error"]),
				"error_description": pyStrV(failure["error_description"]),
			}
		}
		if RetryableStatuses[response.StatusCode] || (response.StatusCode >= 500 && response.StatusCode < 600) {
			return nil
		}
		return map[string]any{"error": fmt.Sprintf("http_%d", response.StatusCode)}
	}
	var payload map[string]any
	if json.Unmarshal(response.Body, &payload) != nil || payload == nil {
		return nil
	}
	return payload
}

// renewable reports whether a renewal attempt is worth making now: there is
// a refresh token, and either no standing verdict or one older than the
// cool-off window. A verdict with no timestamp is treated as just-recorded.
func (a Account) renewableAt(now float64) bool {
	if a.RefreshToken == "" {
		return false
	}
	if !a.RefreshRevoked {
		return true
	}
	if a.RefreshRevokedAt == 0 {
		return false
	}
	return now-a.RefreshRevokedAt >= renewal.RevokeRetryAfter
}

// Renew ports _renew for one direct-exit account. It reports whether a new
// access token was obtained. Transport/5xx answers never record a verdict;
// invalid_grant / revoked / invalid_token do, but only when the client id
// was read from the account's own id_token (a guessed id produces the same
// error wording).
//
// When the waiting turn already holds a different refresh token than the
// one this caller saw before queuing (spent *tried*), a sibling renewal
// rotated it: this caller reports that success instead of spending the
// freshly issued single-use token again. Tried is the token the caller
// presented to the upstream that refused it.
func (r *Renewer) Renew(account *Account, tried ...string) bool {
	if account == nil {
		return false
	}
	lock := r.lockFor(account.UID)
	lock.Lock()
	defer lock.Unlock()
	if account.RefreshToken == "" {
		return false
	}
	if len(tried) > 0 && tried[0] != "" && account.RefreshToken != tried[0] {
		return true
	}
	now := r.now()
	if account.RefreshRevoked && !account.renewableAt(now) {
		return false
	}
	clientID, clientKnown := ClientIDFor(account.IDToken)
	transport := r.transportFor(account.Proxy)
	tokens := r.refresh(transport, account.RefreshToken, clientID, r.issuer())
	if len(tokens) == 0 {
		return false
	}
	errorName := pyStrV(tokens["error"])
	if errorName == "None" {
		errorName = ""
	}
	switch errorName {
	case "invalid_grant", "revoked", "invalid_token":
		if clientKnown {
			account.RefreshRevoked = true
			account.RefreshRevokedAt = now
			r.persist(*account)
		}
		return false
	}
	if strings.HasPrefix(errorName, "http_") {
		return false
	}
	access := stringOfV(tokens["access_token"])
	if access == "" {
		return false
	}
	account.RefreshRevoked = false
	account.RefreshRevokedAt = 0
	account.AccessToken = access
	if rotated := stringOfV(tokens["refresh_token"]); rotated != "" {
		account.RefreshToken = rotated
	}
	if idToken := stringOfV(tokens["id_token"]); idToken != "" {
		account.IDToken = idToken
	}
	expires := ExpiresAt(tokens)
	if expires == 0 {
		seconds := 3600.0
		if value, ok := tokens["expires_in"]; ok {
			if number, ok := toFloat(value); ok && number > 0 {
				seconds = number
			}
		}
		expires = now + seconds
	}
	account.ExpiresAt = expires
	account.RenewExit = account.Proxy
	r.persist(*account)
	return true
}

func (r *Renewer) persist(account Account) {
	if r.Persist != nil {
		_ = r.Persist(account)
	}
}

// Snapshot returns a consistent copy of the shared account for one turn:
// renewals mutate the account in place under the same lock, so a request
// goroutine never reads a half-rotated credential set.
func (r *Renewer) Snapshot(account *Account) Account {
	lock := r.lockFor(account.UID)
	lock.RLock()
	defer lock.RUnlock()
	return *account
}

// SafeStem renders an account id as a filename stem that cannot escape its
// directory: only [A-Za-z0-9._-] survive, dot runs collapse so the stem can
// never be "..". Empty input yields "account" (the caller's own id is
// always present for stored rows; this is a last-resort guard).
func SafeStem(value string) string {
	text := strings.TrimSpace(value)
	var cleaned strings.Builder
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			cleaned.WriteRune(r)
		default:
			cleaned.WriteRune('_')
		}
	}
	out := cleaned.String()
	for strings.Contains(out, "..") {
		out = strings.ReplaceAll(out, "..", ".")
	}
	if out == "" || out == "." {
		return "account"
	}
	return out
}

// SaveAccount writes one account as <uid>.json inside dir with the legacy
// save_accounts field set (atomic temp-file rename).
func SaveAccount(dir string, account Account) error {
	if dir == "" || account.UID == "" {
		return fmt.Errorf("vibe: account uid and directory are required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	payload := map[string]any{
		"uid":                account.UID,
		"access_token":       account.AccessToken,
		"refresh_token":      account.RefreshToken,
		"id_token":           account.IDToken,
		"org_id":             account.OrgID,
		"workspace_id":       account.WorkspaceID,
		"subject":            account.Subject,
		"email":              account.Email,
		"label":              account.Label,
		"enabled":            account.Enabled,
		"expires_at":         account.ExpiresAt,
		"egress_id":          account.EgressID,
		"proxy":              account.Proxy,
		"refresh_revoked":    account.RefreshRevoked,
		"refresh_revoked_at": account.RefreshRevokedAt,
		"renew_exit":         account.RenewExit,
	}
	raw, err := json.MarshalIndent(payload, "", " ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, SafeStem(account.UID)+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadAccounts reads one token file or every *.json file in a directory
// (legacy load_accounts): each bundle is mapped through AccountFromBundle.
// Unparsable files are skipped; safeStorage blobs yield an unusable row.
func LoadAccounts(path string) []Account {
	if path == "" {
		return []Account{}
	}
	out := []Account{}
	seen := map[string]bool{}
	info, err := os.Stat(path)
	if err != nil {
		return out
	}
	candidates := []string{}
	if info.IsDir() {
		entries, _ := os.ReadDir(path)
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".json") {
				continue
			}
			if entry.Name() == "settings.json" || entry.Name() == "active_realm.json" {
				continue
			}
			candidates = append(candidates, filepath.Join(path, entry.Name()))
		}
	} else {
		candidates = append(candidates, path)
	}
	for _, candidate := range candidates {
		raw, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var payload any
		if json.Unmarshal(raw, &payload) != nil {
			continue
		}
		bundle := Unwrap(payload)
		uid := ""
		if bundle != nil {
			uid = stringOfV(bundle["uid"])
		}
		if uid == "" {
			if dict, ok := payload.(map[string]any); ok {
				uid = stringOfV(dict["uid"])
			}
		}
		if uid == "" {
			base := filepath.Base(candidate)
			uid = strings.TrimSuffix(base, filepath.Ext(base))
		}
		if seen[uid] {
			continue
		}
		seen[uid] = true
		if bundle == nil {
			continue
		}
		fields := AccountFromBundle(bundle)
		locked := SafeStorageBlob(payload)
		out = append(out, Account{
			UID: uid, AccessToken: fields.AccessToken, RefreshToken: fields.RefreshToken,
			IDToken: fields.IDToken, OrgID: fields.OrgID, WorkspaceID: fields.WorkspaceID,
			Subject: fields.Subject, Email: fields.Email, Label: fields.Label,
			Enabled: fields.Enabled && !locked, ExpiresAt: fields.ExpiresAt,
			EgressID: fields.EgressID, Proxy: fields.Proxy,
			RefreshRevoked: fields.RefreshRevoked, RefreshRevokedAt: fields.RefreshRevokedAt,
			RenewExit: stringOfV(bundle["renew_exit"]),
		})
	}
	return out
}
