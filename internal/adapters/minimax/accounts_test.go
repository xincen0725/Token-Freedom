package minimax_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
)

// Legacy test_real_user_id_prefers_the_numeric_field: realUserID is the
// account-page id, userID is a display handle. The ledger keys on the
// former.
func TestRealUserIDPrefersTheNumericField(t *testing.T) {
	payload := map[string]any{
		"data": map[string]any{
			"userInfo": map[string]any{
				"userID":     "xRRjqX2DkkjD",
				"realUserID": "584443535943192583",
				"name":       "Faelorian",
			},
		},
	}
	real := minimax.IdentityRealUserID(payload)
	if real != "584443535943192583" {
		t.Errorf("real user id: %s", real)
	}
}

// Legacy test_ledger_keys_on_real_user_id_when_present: the ledger key
// is the upstream id when known, the local uid when not.
func TestLedgerKeysOnRealUserIDWhenPresent(t *testing.T) {
	known := minimax.AccountRecord{UID: "mcode-en-1", RealUserID: "584443535943192583"}
	if got := minimax.LedgerKeyOf(known); got != "584443535943192583" {
		t.Errorf("known: %s", got)
	}
	local := minimax.AccountRecord{UID: "mcode-en-1"}
	if got := minimax.LedgerKeyOf(local); got != "mcode-en-1" {
		t.Errorf("local: %s", got)
	}
}

// Legacy test_placeholder_uid_gives_way_to_the_upstream_id: a record
// named before the identity was known converges on the real id at load.
func TestPlaceholderUIDGivesWayToTheUpstreamID(t *testing.T) {
	dir := t.TempDir()
	record := map[string]any{
		"uid":          "mcode-en-1",
		"accessToken":  "mmoat_a",
		"refreshToken": "mmort_a",
		"expiresAtMs":  9999999999000,
		"site":         "en",
		"label":        "haoyuchenx@gmail.com",
		"realUserId":   "584443535943192583",
	}
	raw, _ := json.MarshalIndent(record, "", "  ")
	os.WriteFile(filepath.Join(dir, "mcode-en-1.json"), raw, 0o644)

	accounts := minimax.LoadAccounts(dir)
	if len(accounts) != 1 {
		t.Fatalf("accounts: %d", len(accounts))
	}
	if accounts[0].UID != "mcode-en-584443535943192583" {
		t.Errorf("placeholder did not converge: %s", accounts[0].UID)
	}
	// The file itself is not renamed (best effort), but the in-memory
	// row carries the real id.
	if accounts[0].RealUserID != "584443535943192583" {
		t.Errorf("real id: %s", accounts[0].RealUserID)
	}
}

// A record without any credential is not an account (the check-in
// scheduler's state file falls out here).
func TestLoadAccountsSkipsCredentiallessRecords(t *testing.T) {
	dir := t.TempDir()
	state := map[string]any{"last_run": "2026-12-20"}
	raw, _ := json.Marshal(state)
	os.WriteFile(filepath.Join(dir, "minimax_checkin_state.json"), raw, 0o644)
	account := map[string]any{
		"accessToken": "a", "refreshToken": "r", "uid": "u1", "site": "en",
	}
	rawAccount, _ := json.Marshal(account)
	os.WriteFile(filepath.Join(dir, "u1.json"), rawAccount, 0o644)
	accounts := minimax.LoadAccounts(dir)
	if len(accounts) != 1 || accounts[0].UID != "u1" {
		t.Fatalf("accounts: %v", accounts)
	}
}

// Refreshing rotates the token and persists atomically; a revoked token
// clears the credential so the card stops promising renewal.
func TestEnsureFreshRotatesAndRevokes(t *testing.T) {
	dir := t.TempDir()
	account := &minimax.AccountRecord{
		UID: "mcode-en-u1", Site: "en", AccessToken: "at-old",
		RefreshToken: "rt-old", ExpiresAt: float64(time.Now().UnixNano())/1e9 + 100,
	}
	exchanger := &fakeExchanger{payload: map[string]any{
		"access_token": "at-new", "refresh_token": "rt-new", "expires_in": 90000,
	}}
	refreshed, err := minimax.EnsureFresh(account, dir, exchanger)
	if err != nil || !refreshed {
		t.Fatalf("refresh: %v %v", refreshed, err)
	}
	if account.RefreshToken != "rt-new" || account.AccessToken != "at-new" {
		t.Errorf("rotate: %+v", account)
	}
	// Persisted, and reloadable.
	rows := minimax.LoadAccounts(dir)
	if len(rows) != 1 || rows[0].RefreshToken != "rt-new" {
		t.Fatalf("persist: %+v", rows)
	}
	// A terminal refusal clears the credential.
	exchanger.verdict = "invalid_grant"
	account.RefreshToken = "rt-new"
	account.ExpiresAt = float64(time.Now().UnixNano())/1e9 + 100
	_, err = minimax.EnsureFresh(account, dir, exchanger)
	if err == nil {
		t.Fatal("terminal refusal must fail")
	}
	if account.RefreshToken != "" || !account.RefreshRevoked {
		t.Errorf("revoke: %+v", account)
	}
}

// invalid_request is NOT terminal: treating it as one clears a live
// token over a transient malformed exchange.
func TestInvalidRequestIsNotTerminal(t *testing.T) {
	dir := t.TempDir()
	account := &minimax.AccountRecord{
		UID: "u", Site: "en", RefreshToken: "rt-live",
		ExpiresAt: float64(time.Now().UnixNano())/1e9 + 100,
	}
	exchanger := &fakeExchanger{verdict: "invalid_request"}
	_, err := minimax.EnsureFresh(account, dir, exchanger)
	if err == nil {
		t.Fatal("must fail")
	}
	if account.RefreshRevoked || account.RefreshToken != "rt-live" {
		t.Fatalf("invalid_request must not clear the token: %+v", account)
	}
}

type fakeExchanger struct {
	payload  map[string]any
	verdict  string
	postURLs []string
}

func (f *fakeExchanger) PostForm(url string, form map[string]string) (map[string]any, *minimax.RefreshError) {
	f.postURLs = append(f.postURLs, url)
	if f.verdict != "" {
		return nil, &minimax.RefreshError{Code: f.verdict, Message: f.verdict}
	}
	return f.payload, nil
}

var _ = strings.TrimSpace
