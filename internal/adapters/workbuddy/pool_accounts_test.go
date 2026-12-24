// Package workbuddy — P8 pool-accounts tests: the account store loader
// decrypts enc:v1: tokens with the sibling .key file and applies the stored
// overlays (ban, rename, reserve override, model caps).
package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func TestPoolAccountsDecryptTokensWithTheSiblingKey(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "workbuddy", "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	key, err := workbuddy.AtRestKey(workbuddy.AccountKeyPath(dir))
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	if filepath.Base(workbuddy.AccountKeyPath(dir)) != ".key" {
		t.Fatalf("key path = %s", workbuddy.AccountKeyPath(dir))
	}
	sealedAccess, _ := workbuddy.AtRestEncrypt(key, "tok-enc")
	sealedRefresh, _ := workbuddy.AtRestEncrypt(key, "ref-enc")
	payload := map[string]any{
		"uid": "enc-1", "domain": "www.workbuddy.ai", "realm": "intl",
		"accessToken": sealedAccess, "refreshToken": sealedRefresh,
		"expiresAt": float64(0), "enabled": true,
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(dir, "enc-1.json"), raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	accounts := workbuddy.LoadPoolAccounts(dir, "")
	if len(accounts) != 1 {
		t.Fatalf("accounts = %d, want 1", len(accounts))
	}
	if accounts[0].AccessToken != "tok-enc" || accounts[0].RefreshToken != "ref-enc" {
		t.Fatalf("tokens = %q / %q", accounts[0].AccessToken, accounts[0].RefreshToken)
	}
}

func TestPoolAccountsSkipAnUndecryptableAccount(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "workbuddy", "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	// No .key exists beside the store: a sealed token cannot be opened and
	// the account is skipped, never loaded with an empty credential.
	payload := map[string]any{
		"uid": "enc-1", "domain": "www.workbuddy.ai", "realm": "intl",
		"accessToken": "enc:v1:dW5kZWNyeXRhYmxl", "enabled": true,
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(dir, "enc-1.json"), raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if accounts := workbuddy.LoadPoolAccounts(dir, ""); len(accounts) != 0 {
		t.Fatalf("accounts = %d, want 0 (undecryptable skipped): %+v", len(accounts), accounts)
	}
}

func TestPoolAccountsApplyTheStoredOverlays(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "data", "workbuddy", "accounts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	payload := map[string]any{
		"uid": "a1", "domain": "www.workbuddy.ai", "realm": "intl",
		"accessToken": "tok", "enabled": true,
	}
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(dir, "a1.json"), raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	// The gateway state file sits beside the accounts directory.
	state := map[string]any{"accounts": map[string]any{
		"a1": map[string]any{
			"banned": "rate", "label": "主号",
			"reserve_credits_override": float64(12.5),
			"model_caps":               map[string]any{"m": map[string]any{"reset": float64(1_900_000_000)}},
		},
	}}
	stateRaw, _ := json.Marshal(state)
	if err := os.WriteFile(filepath.Join(root, "data", "workbuddy", "state.json"), stateRaw, 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}
	accounts := workbuddy.LoadPoolAccounts(dir, "")
	if len(accounts) != 1 {
		t.Fatalf("accounts = %d", len(accounts))
	}
	account := accounts[0]
	if account.DisabledReason == "" || account.Enabled {
		t.Fatalf("ban overlay missing: %+v", account)
	}
	if account.Label != "主号" {
		t.Fatalf("label = %q", account.Label)
	}
	if account.ReserveCreditsOverride == nil || *account.ReserveCreditsOverride != 12.5 {
		t.Fatalf("reserve override = %v", account.ReserveCreditsOverride)
	}
	if account.ModelQuota["m"] == nil {
		t.Fatalf("model cap overlay missing: %v", account.ModelQuota)
	}
}

func TestPoolAccountsFallBackToTheLegacyDirectoryReadOnly(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "primary")
	legacy := filepath.Join(root, "legacy")
	for _, target := range []string{dir, legacy} {
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	write := func(target, uid string) {
		raw, _ := json.Marshal(map[string]any{
			"uid": uid, "domain": "www.workbuddy.ai", "realm": "intl",
			"accessToken": "tok", "enabled": true,
		})
		if err := os.WriteFile(filepath.Join(target, uid+".json"), raw, 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	write(dir, "primary-1")
	write(legacy, "legacy-1")
	accounts := workbuddy.LoadPoolAccounts(dir, legacy)
	if len(accounts) != 2 {
		t.Fatalf("accounts = %d, want 2 (primary + legacy fallback)", len(accounts))
	}
}
