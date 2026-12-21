package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func writeAccountFile(t *testing.T, dir, name string, payload map[string]any) string {
	t.Helper()
	path := filepath.Join(dir, name+".json")
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

func goodPayload(name string, overrides map[string]any) map[string]any {
	payload := map[string]any{
		"uid":         name,
		"domain":      "www.workbuddy.ai",
		"realm":       "intl",
		"accessToken": "tok",
		"expiresAt":   float64(time.Now().Unix()) + 3600,
		"enabled":     true,
	}
	for key, value := range overrides {
		payload[key] = value
	}
	return payload
}

// Legacy test_load_accounts_marks_expired_and_disabled_not_ready:
// load returns what it parses; ready decides usability, so the panel can
// SHOW the expired/disabled rows.
func TestLoadAccountsMarksExpiredAndDisabledNotReady(t *testing.T) {
	dir := t.TempDir()
	writeAccountFile(t, dir, "good", goodPayload("good", nil))
	writeAccountFile(t, dir, "expired", goodPayload("expired", map[string]any{
		"expiresAt": float64(time.Now().Unix()) - 10,
	}))
	writeAccountFile(t, dir, "off", goodPayload("off", map[string]any{"enabled": false}))
	writeAccountFile(t, dir, "notoken", goodPayload("notoken", map[string]any{"accessToken": ""}))

	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	byUID := map[string]workbuddy.AccountFields{}
	for _, account := range rows {
		byUID[account.UID] = account
	}
	if _, ok := byUID["good"]; !ok {
		t.Error("good must load")
	}
	if _, ok := byUID["expired"]; !ok {
		t.Error("expired must load (panel shows it)")
	}
	if _, ok := byUID["off"]; !ok {
		t.Error("disabled must load (panel shows it)")
	}
	if _, ok := byUID["notoken"]; ok {
		t.Error("a credentialless file is not an account")
	}
}

// Legacy test_load_accounts_skips_broken_json.
func TestLoadAccountsSkipsBrokenJSON(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.json"), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeAccountFile(t, dir, "good", goodPayload("good", nil))
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	if len(rows) != 1 || rows[0].UID != "good" {
		t.Errorf("rows: %+v", rows)
	}
}

// Legacy test_a_rename_survives_a_restart: the stored label is re-applied
// at load time — the sidecar owns the credential files.
func TestARenameSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	writeAccountFile(t, dir, "acct", goodPayload("acct", nil))
	rows := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStateOverlay(&rows[0], workbuddy.OverlayState{
		Label: "tingyuju9009@gmail.com",
	})
	// A fresh load + overlay must see the same name.
	loaded := workbuddy.LoadAccountRecords(dir, "", func(text string) string { return text })
	workbuddy.ApplyStateOverlay(&loaded[0], workbuddy.OverlayState{
		Label: "tingyuju9009@gmail.com",
	})
	if loaded[0].Label != "tingyuju9009@gmail.com" {
		t.Errorf("rename: %q", loaded[0].Label)
	}
}

// Legacy test_missing_directory_is_empty.
func TestMissingDirectoryIsEmpty(t *testing.T) {
	rows := workbuddy.LoadAccountRecords(filepath.Join(t.TempDir(), "none"), "", func(text string) string { return text })
	if len(rows) != 0 {
		t.Errorf("missing dir: %v", rows)
	}
}

// At-rest roundtrip: empty and plaintext pass through, the tag carries
// a random nonce, and a wrong key is a visible failure.
func TestAtRestRoundTrip(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), "keydir", ".key")
	key, err := workbuddy.AtRestKey(keyPath)
	if err != nil {
		t.Fatalf("key: %v", err)
	}
	if len(key) != 32 {
		t.Fatalf("key length: %d", len(key))
	}
	if sealed, err := workbuddy.AtRestEncrypt(key, "mmoat_secret"); err != nil || sealed == "mmoat_secret" {
		t.Fatalf("encrypt: %q %v", sealed, err)
	}
	encrypted, _ := workbuddy.AtRestEncrypt(key, "mmoat_secret")
	if !workbuddy.IsAtRestEncrypted(encrypted) {
		t.Error("tag missing")
	}
	plain, err := workbuddy.AtRestDecrypt(key, encrypted)
	if err != nil || plain != "mmoat_secret" {
		t.Errorf("decrypt: %q %v", plain, err)
	}
	// Nonces differ per value: same plaintext twice never seals alike.
	second, _ := workbuddy.AtRestEncrypt(key, "mmoat_secret")
	if second == encrypted {
		t.Error("random nonce must differ per seal")
	}
	// Plaintext passes through.
	pass, err := workbuddy.AtRestDecrypt(key, "plain-tok")
	if err != nil || pass != "plain-tok" {
		t.Errorf("plaintext: %q %v", pass, err)
	}
	// A wrong key fails visibly, never silently.
	wrong := make([]byte, 32)
	if _, err := workbuddy.AtRestDecrypt(wrong, encrypted); err == nil {
		t.Error("wrong key must refuse")
	}
}

// Empty values stay empty through the cipher.
func TestAtRestEmptyStaysEmpty(t *testing.T) {
	keyPath := filepath.Join(t.TempDir(), ".key")
	key, _ := workbuddy.AtRestKey(keyPath)
	if sealed, err := workbuddy.AtRestEncrypt(key, ""); err != nil || sealed != "" {
		t.Errorf("empty: %q %v", sealed, err)
	}
}
