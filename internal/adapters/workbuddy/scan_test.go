// Package workbuddy — P8 desktop-scan tests. The six cases port
// test_workbuddy_scan.py lines 27-76 verbatim; the import cases cover
// workbuddy_native.import_scanned.
package workbuddy_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
)

func writeScanFile(t *testing.T, root, name, uid string, token any, mtime float64) string {
	t.Helper()
	payload := map[string]any{
		"account": map[string]any{"uid": uid, "nickname": "n"},
		"auth": map[string]any{
			"accessToken": token, "refreshToken": "r", "expiresAt": 1900000000,
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	path := filepath.Join(root, name)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	stamp := time.Unix(int64(mtime), 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	return path
}

// A plaintext token is readable; needsKey false; the row carries the
// token.
func TestPlaintextTokenIsReadable(t *testing.T) {
	dir := t.TempDir()
	writeScanFile(t, dir, "workbuddy-desktop-ai.1.info", "u1", "tok", 1.0)
	result := workbuddy.Scan(dir)
	if !result.OK || result.Found != 1 || result.Readable != 1 {
		t.Fatalf("result = %+v", result)
	}
	row := result.Accounts[0]
	if row.AccessToken != "tok" || row.NeedsKey {
		t.Fatalf("row = %+v", row)
	}
	if row.UID != "u1" || row.RefreshToken != "r" || row.ExpiresAt != 1900000000 {
		t.Fatalf("row = %+v", row)
	}
	if row.Nickname != "n" {
		t.Fatalf("nickname = %q", row.Nickname)
	}
	encoded, _ := json.Marshal(row.AsRow())
	if !strings.Contains(string(encoded), `"accessToken":"tok"`) {
		t.Fatalf("row json = %s", encoded)
	}
}

// An encrypted credential still exists; hiding it would be worse.
func TestEnvelopeIsReportedNotSkipped(t *testing.T) {
	dir := t.TempDir()
	writeScanFile(t, dir, "workbuddy-desktop.1.info", "u2",
		map[string]any{"$wbEncrypted": 1, "v": "abc"}, 1.0)
	result := workbuddy.Scan(dir)
	if result.Found != 1 || result.Readable != 0 {
		t.Fatalf("result = %+v", result)
	}
	row := result.Accounts[0]
	if !row.NeedsKey || row.AccessToken != "" {
		t.Fatalf("row = %+v", row)
	}
	if !row.Encrypted {
		t.Fatal("encrypted = false for an envelope token")
	}
}

// The newest file per uid wins.
func TestNewestFilePerUIDWins(t *testing.T) {
	dir := t.TempDir()
	writeScanFile(t, dir, "workbuddy-desktop-ai.1.info", "u3", "old", 1.0)
	writeScanFile(t, dir, "workbuddy-desktop-ai.2.info", "u3", "new", 5.0)
	result := workbuddy.Scan(dir)
	if result.Found != 1 {
		t.Fatalf("found = %d, want 1", result.Found)
	}
	if result.Accounts[0].AccessToken != "new" {
		t.Fatalf("token = %q, want new", result.Accounts[0].AccessToken)
	}
	// Both prefixes count, and the result is ordered newest first.
	writeScanFile(t, dir, "codebuddy-desktop-ai.3.info", "u4", "other", 9.0)
	result = workbuddy.Scan(dir)
	if result.Found != 2 || result.Accounts[0].UID != "u4" {
		t.Fatalf("result = %+v", result)
	}
}

// A foreign prefix is ignored.
func TestOtherProductPrefixesAreIgnored(t *testing.T) {
	dir := t.TempDir()
	writeScanFile(t, dir, "workbuddy-desktop-ai.1.info", "u4", "t", 1.0)
	writeScanFile(t, dir, "something-else.1.info", "u5", "t", 1.0)
	if got := workbuddy.Scan(dir); got.Found != 1 {
		t.Fatalf("found = %d, want 1", got.Found)
	}
}

// A missing directory is not an error.
func TestAMissingScanDirectoryIsNotAnError(t *testing.T) {
	result := workbuddy.Scan(filepath.Join(t.TempDir(), "nope"))
	if !result.OK || result.Found != 0 {
		t.Fatalf("result = %+v", result)
	}
	if !strings.Contains(result.Message, "未找到") {
		t.Fatalf("message = %q", result.Message)
	}
}

// Broken JSON is skipped while the rest still scan.
func TestBrokenScanJSONIsSkipped(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "workbuddy-desktop-ai.bad.info"), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeScanFile(t, dir, "workbuddy-desktop-ai.1.info", "u6", "t", 1.0)
	if got := workbuddy.Scan(dir); got.Found != 1 {
		t.Fatalf("found = %d, want 1", got.Found)
	}
}

// A file with no uid is skipped; the message reflects the count.
func TestAFileWithoutAUIDIsSkipped(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{"account":{"uid":"  "},"auth":{"accessToken":"t"}}`)
	if err := os.WriteFile(filepath.Join(dir, "workbuddy-desktop-ai.1.info"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	result := workbuddy.Scan(dir)
	if result.Found != 0 || !strings.Contains(result.Message, "未登录") {
		t.Fatalf("result = %+v", result)
	}
}

// ImportScanned maps a readable row into the payload the account store
// accepts, fills the default domain, and refuses with the reason.
func TestImportScannedBuildsThePayloadOrRefuses(t *testing.T) {
	found := []workbuddy.ScannedCredential{
		{UID: "plain", AccessToken: "tok", RefreshToken: "r", ExpiresAt: 1900000000, Nickname: "n"},
		{UID: "locked", NeedsKey: true},
		{UID: "empty"},
	}
	payload, ok, message := workbuddy.ImportScanned(found, "plain", "intl")
	if !ok || message != "" {
		t.Fatalf("payload = %v ok=%v message=%q", payload, ok, message)
	}
	if payload["uid"] != "plain" || payload["accessToken"] != "tok" ||
		payload["refreshToken"] != "r" || payload["realm"] != "intl" ||
		payload["domain"] != "www.workbuddy.ai" || payload["enabled"] != true {
		t.Fatalf("payload = %v", payload)
	}
	if _, ok, message := workbuddy.ImportScanned(found, "locked", "intl"); ok || !strings.Contains(message, "已加密") {
		t.Fatalf("locked = ok:%v message:%q", ok, message)
	}
	if _, ok, message := workbuddy.ImportScanned(found, "empty", "intl"); ok || !strings.Contains(message, "没有明文令牌") {
		t.Fatalf("empty = ok:%v message:%q", ok, message)
	}
	if _, ok, message := workbuddy.ImportScanned(found, "ghost", "intl"); ok || !strings.Contains(message, "没有 uid=ghost") {
		t.Fatalf("ghost = ok:%v message:%q", ok, message)
	}
	// A scanned domain wins over the default.
	found[0].Domain = "custom.example.com"
	payload, ok, _ = workbuddy.ImportScanned(found, "plain", "intl")
	if !ok || payload["domain"] != "custom.example.com" {
		t.Fatalf("payload = %v", payload)
	}
}
