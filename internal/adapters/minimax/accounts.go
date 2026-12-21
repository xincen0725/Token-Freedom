// Package minimax — P7 accounts slice: the on-disk record shape, the
// upstream-id ledger key, account loading/saving and the per-account
// refresh lock (legacy providers/minimax_login.py lines 413-607).
package minimax

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SiteTable maps a site to the account (token-minting) and agent
// (API-serving) hosts. A token from one site is invalid on the other.
var SiteTable = map[string]map[string]string{
	"en": {
		"account": "https://account.minimax.io",
		"agent":   "https://agent.minimax.io",
	},
	"cn": {
		"account": "https://account.minimax.cn",
		"agent":   "https://agent.minimax.cn",
	},
}

// AccountRecord is the full persisted credential row plus the fields a
// loaded account carries in memory.
type AccountRecord struct {
	UID            string
	Label          string
	Site           string
	AccessToken    string
	RefreshToken   string
	ExpiresAt      float64
	EgressID       string
	Proxy          string
	Region         string
	RealUserID     string
	Enabled        bool
	RefreshRevoked bool
	RefreshError   string
}

// Renewable reports whether a refresh attempt could still succeed: a
// revoked token is a non-empty string that answers 400 every time.
func (a *AccountRecord) Renewable() bool {
	return a.RefreshToken != "" && !a.RefreshRevoked
}

// Expired is the legacy wall-clock check.
func (a *AccountRecord) Expired() bool {
	return a.ExpiresAt > 0 && a.ExpiresAt <= float64(time.Now().UnixNano())/1e9
}

// Expiring is true inside the renewal window, and also when expiry is
// unknown: expires_at == 0 means "no expiry recorded", not "valid
// forever" — an unknown expiry renews up front rather than discovering
// the death as a 401.
func (a *AccountRecord) Expiring() bool {
	if a.ExpiresAt == 0 {
		return a.RefreshToken != ""
	}
	return a.ExpiresAt-float64(time.Now().UnixNano())/1e9 < RefreshMarginSeconds
}

// AccountBase and AgentBase resolve the two hosts for the site.
func (a *AccountRecord) AccountBase() string {
	return SiteTable[siteOr(a.Site)]["account"]
}

func (a *AccountRecord) AgentBase() string {
	return SiteTable[siteOr(a.Site)]["agent"]
}

func siteOr(site string) string {
	if _, ok := SiteTable[site]; ok {
		return site
	}
	return "en"
}

// AsRecord is the on-disk shape, kept flat so a hand edit stays
// readable. uid is persisted explicitly — deriving it from label would
// let a label edit silently re-key an account and split its usage
// history.
func (a *AccountRecord) AsRecord() map[string]any {
	return map[string]any{
		"uid":             a.UID,
		"accessToken":     a.AccessToken,
		"refreshToken":    a.RefreshToken,
		"expiresAtMs":     int(a.ExpiresAt * 1000),
		"site":            a.Site,
		"label":           a.Label,
		"egressId":        a.EgressID,
		"proxy":           a.Proxy,
		"realUserId":      a.RealUserID,
		"enabled":         a.Enabled,
		"refresh_revoked": a.RefreshRevoked,
		"refresh_error":   a.RefreshError,
	}
}

// FromRecord parses the flat on-disk payload. uid falls back to the file
// stem, never to label. Absent enabled means enabled: an older record
// must not silently vanish from the pool.
func FromRecord(payload map[string]any, stem string) AccountRecord {
	uid := stringOfValue(payload["uid"])
	if uid == "" {
		uid = stem
	}
	enabled := true
	if raw, ok := payload["enabled"].(bool); ok {
		enabled = raw
	}
	expires, _ := numberOf(payload["expiresAtMs"])
	return AccountRecord{
		UID:            uid,
		Label:          stringOfValue(payload["label"]),
		Site:           siteOrDefault(stringOfValue(payload["site"])),
		AccessToken:    stringOfValue(payload["accessToken"]),
		RefreshToken:   stringOfValue(payload["refreshToken"]),
		ExpiresAt:      expires / 1000.0,
		EgressID:       stringOfValue(payload["egressId"]),
		Proxy:          stringOfValue(payload["proxy"]),
		Region:         siteOrDefault(stringOfValue(payload["site"])),
		RealUserID:     stringOfValue(payload["realUserId"]),
		Enabled:        enabled,
		RefreshRevoked: payload["refresh_revoked"] == true,
		RefreshError:   stringOfValue(payload["refresh_error"]),
	}
}

func siteOrDefault(site string) string {
	if site == "" {
		return "en"
	}
	return site
}

// CanonicalUID is the ledger key: "mcode-<site>-<upstream id>", or ""
// when the id is still unknown.
func CanonicalUID(site, realUserID string) string {
	real := strings.TrimSpace(realUserID)
	if real == "" {
		return ""
	}
	return fmt.Sprintf("mcode-%s-%s", siteOrDefault(site), real)
}

// IdentityRealUserID digs the account-page id out of the user/info
// payload: realUserID is the numeric ledger id, userID is a display
// handle. The ledger keys on the former.
func IdentityRealUserID(payload map[string]any) string {
	data, _ := payload["data"].(map[string]any)
	if data == nil {
		return ""
	}
	info, _ := data["userInfo"].(map[string]any)
	if info == nil {
		return ""
	}
	return stringOfValue(info["realUserID"])
}

// LedgerKeyOf is the console/ledger key: the upstream id when known,
// the local uid when identity was never fetched.
func LedgerKeyOf(account AccountRecord) string {
	if account.RealUserID != "" {
		return account.RealUserID
	}
	return account.UID
}

// AdoptRealID re-keys a record onto the upstream id when it is not
// already, and renames the file best effort. The placeholder stays only
// when the id is still unknown.
func AdoptRealID(account *AccountRecord, directory string) bool {
	wanted := CanonicalUID(account.Site, account.RealUserID)
	if wanted == "" || wanted == account.UID {
		return false
	}
	previous := account.UID
	account.UID = wanted
	if directory == "" {
		return true
	}
	old := filepath.Join(directory, previous+".json")
	target := filepath.Join(directory, wanted+".json")
	if _, err := os.Stat(target); err == nil {
		// Two files claiming one upstream account: keeping both is the
		// safe answer; one is a stale copy a human has to judge.
		account.UID = previous
		return false
	}
	if err := os.Rename(old, target); err != nil {
		account.UID = previous
		return false
	}
	if _, err := SaveRecord(account, directory); err != nil {
		// The rename landed; the rewrite is best effort.
		return true
	}
	return true
}

// LoadAccounts reads every account record in the directory, oldest
// filename order. Not every *.json is an account: the check-in scheduler
// state file has no credential and falls out on the token test. An
// unreadable file is skipped, never fatal. A record written before the
// upstream id was known adopts the real id here, once, so a legacy file
// converges on the same name every other path uses.
func LoadAccounts(directory string) []AccountRecord {
	if info, err := os.Stat(directory); err != nil || !info.IsDir() {
		return []AccountRecord{}
	}
	entries, _ := os.ReadDir(directory)
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	out := []AccountRecord{}
	for _, name := range names {
		path := filepath.Join(directory, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var payload map[string]any
		if json.Unmarshal(raw, &payload) != nil {
			continue
		}
		// A record must carry at least one credential to be an account.
		if payload["accessToken"] == nil && payload["refreshToken"] == nil {
			continue
		}
		account := FromRecord(payload, strings.TrimSuffix(name, ".json"))
		AdoptRealID(&account, directory)
		out = append(out, account)
	}
	return out
}

// SaveRecord persists one account atomically: written to a temp file in
// the same directory and moved into place, so a crash mid-write leaves
// the previous record intact. Losing the rotated refresh token means
// the account can never be renewed again.
func SaveRecord(account *AccountRecord, directory string) (string, error) {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return "", err
	}
	name := account.UID
	if name == "" {
		name = "account"
	}
	target := filepath.Join(directory, name+".json")
	tmp := target + ".tmp"
	raw, err := json.MarshalIndent(account.AsRecord(), "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, target); err != nil {
		return "", err
	}
	return target, nil
}

// ImportError is the account-admin failure for a bad paste.
type ImportError struct {
	Message string
}

func (e *ImportError) Error() string { return e.Message }

// ImportAccount accepts either the client's auth.json wrapper
// ({"records": {...}}) or a flat {accessToken, refreshToken, ...} — the
// console's export shape, so one account can move between machines
// without installing the client.
func ImportAccount(payload map[string]any, directory, defaultSite string) (AccountRecord, string, error) {
	data := payload
	record := payload
	if records, ok := payload["records"].(map[string]any); ok {
		if len(records) > 0 {
			for _, value := range records {
				if first, ok := value.(map[string]any); ok {
					record = first
					break
				}
			}
		}
	}
	access := strings.TrimSpace(firstNonEmpty(
		stringOfValue(record["accessToken"]), stringOfValue(record["access_token"]),
	))
	if access == "" {
		return AccountRecord{}, "", &ImportError{Message: "缺少 accessToken"}
	}
	site := firstNonEmpty(stringOfValue(record["site"]), stringOfValue(data["site"]), defaultSite)
	if site == "" {
		site = "en"
	}
	realID := firstNonEmpty(stringOfValue(data["realUserId"]), stringOfValue(record["realUserId"]))
	uid := ""
	if realID != "" {
		uid = fmt.Sprintf("mcode-%s-%s", site, realID)
	} else {
		uid = fmt.Sprintf("mcode-%s-%d", site, time.Now().Unix())
	}
	label := firstNonEmpty(stringOfValue(record["label"]), stringOfValue(data["label"]))
	if label == "" {
		label = uid
	}
	expiresAt := 0.0
	if ms, ok := numberOf(record["expiresAtMs"]); ok {
		expiresAt = ms / 1000.0
	} else if seconds, ok := numberOf(record["expires_at"]); ok {
		expiresAt = seconds
	}
	account := AccountRecord{
		UID:          uid,
		Label:        label,
		Site:         site,
		Region:       site,
		AccessToken:  access,
		RefreshToken: firstNonEmpty(stringOfValue(record["refreshToken"]), stringOfValue(record["refresh_token"])),
		ExpiresAt:    expiresAt,
		EgressID:     firstNonEmpty(stringOfValue(data["egress_id"]), stringOfValue(data["egressId"])),
		Proxy:        stringOfValue(data["proxy"]),
		RealUserID:   realID,
		Enabled:      true,
	}
	path, err := SaveRecord(&account, directory)
	if err != nil {
		return AccountRecord{}, "", err
	}
	return account, path, nil
}

// refreshLocks is one lock per account uid, for the rotating refresh
// token. Two call sites (chat path and quota read) live in different
// objects but must not renew the same account at the same time.
var refreshLocks = struct {
	sync.Mutex
	locks map[string]*sync.Mutex
}{locks: map[string]*sync.Mutex{}}

func lockFor(uid string) *sync.Mutex {
	refreshLocks.Lock()
	defer refreshLocks.Unlock()
	lock, ok := refreshLocks.locks[uid]
	if !ok {
		lock = &sync.Mutex{}
		refreshLocks.locks[uid] = lock
	}
	return lock
}

// TokenExchanger is the refresh/device/token HTTP seam.
type TokenExchanger interface {
	PostForm(url string, form map[string]string) (map[string]any, *RefreshError)
}

// RefreshError is the minimax refresh verdict error.
type RefreshError struct {
	Code    string
	Message string
}

func (e *RefreshError) Error() string { return e.Message }

// EnsureFresh refreshes the account when it is inside the renewal
// window. Returns true when a refresh happened. Runs under the
// per-account lock, re-checking after acquiring: a concurrent quota read
// and chat turn must not present a spent token.
//
// The write is not optional: the upstream rotated the refresh token, so
// a caller that skips it has just burned the only credential that could
// renew this account.
func EnsureFresh(account *AccountRecord, directory string, exchange TokenExchanger) (bool, error) {
	if !account.Renewable() {
		return false, nil
	}
	lock := lockFor(account.UID)
	lock.Lock()
	defer lock.Unlock()
	// Re-check inside the lock: another task may have renewed while this
	// one waited.
	if !account.Expiring() || !account.Renewable() {
		return false, nil
	}
	payload, upErr := exchange.PostForm(account.AccountBase()+"/oauth2/token", RefreshTokenBody(account.RefreshToken))
	if upErr != nil {
		// invalid_grant / "revoked" is terminal: the upstream killed the
		// token and no retry brings it back. Clearing it stops the card
		// from promising a renewal that cannot happen. invalid_request
		// is NOT in this set: it is a shape complaint, and treating it
		// as terminal would clear a live token over a transient
		// malformed exchange.
		text := upErr.Message
		if upErr.Code == "invalid_grant" || strings.Contains(strings.ToLower(text), "revoked") {
			account.RefreshRevoked = true
			account.RefreshError = text
			if len(account.RefreshError) > 400 {
				account.RefreshError = account.RefreshError[:400]
			}
			// The upstream killed the token: clear it so the card stops
			// promising a renewal that cannot happen.
			account.RefreshToken = ""
			_, _ = SaveRecord(account, directory)
		}
		return false, &RefreshError{Code: upErr.Code, Message: text}
	}
	applyToRecord(account, payload)
	account.RefreshRevoked = false
	account.RefreshError = ""
	if _, err := SaveRecord(account, directory); err != nil {
		return true, err
	}
	return true, nil
}

func applyToRecord(account *AccountRecord, payload map[string]any) {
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
	account.ExpiresAt = float64(time.Now().UnixNano())/1e9 + seconds
}
