package minimax_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/minimax"
)

// Legacy test_import_account_accepts_the_client_auth_wrapper.
func TestImportAccountAcceptsTheClientAuthWrapper(t *testing.T) {
	dir := t.TempDir()
	account, path, err := minimax.ImportAccount(map[string]any{
		"records": map[string]any{
			"handle-1": map[string]any{
				"label":        "someone@example.com",
				"accessToken":  "mmoat_import",
				"refreshToken": "mmort_import",
				"expiresAtMs":  1800000000000,
			},
		},
		"realUserId": "1234567890",
	}, dir, "en")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if account.UID != "mcode-en-1234567890" {
		t.Errorf("account id: %s", account.UID)
	}
	if path != filepath.Join(dir, "mcode-en-1234567890.json") {
		t.Errorf("path: %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var written map[string]any
	json.Unmarshal(raw, &written)
	if written["label"] != "someone@example.com" {
		t.Errorf("label: %v", written["label"])
	}
	if written["refreshToken"] != "mmort_import" {
		t.Errorf("refreshToken: %v", written["refreshToken"])
	}
	if written["accessToken"] != "mmoat_import" {
		t.Errorf("accessToken: %v", written["accessToken"])
	}
}

// Legacy test_import_account_rejects_a_payload_without_a_token.
func TestImportAccountRejectsAPayloadWithoutAToken(t *testing.T) {
	_, _, err := minimax.ImportAccount(map[string]any{
		"records": map[string]any{"h": map[string]any{"label": "x"}},
	}, t.TempDir(), "en")
	if err == nil {
		t.Fatal("token-less import must be refused")
	}
	if _, ok := err.(*minimax.ImportError); !ok {
		t.Fatalf("error type: %T", err)
	}
}

// The flat export shape works too, and a missing realUserId mints a
// timestamp uid.
func TestImportFlatShapeWithoutRealID(t *testing.T) {
	dir := t.TempDir()
	account, _, err := minimax.ImportAccount(map[string]any{
		"accessToken":  "flat-at",
		"refreshToken": "flat-rt",
	}, dir, "en")
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if account.RefreshToken != "flat-rt" || account.AccessToken != "flat-at" {
		t.Errorf("flat: %+v", account)
	}
	if account.UID == "" || account.UID == "mcode-en-" {
		t.Errorf("uid: %s", account.UID)
	}
	rows := minimax.LoadAccounts(dir)
	if len(rows) != 1 {
		t.Fatalf("rows: %d", len(rows))
	}
}
