package zcode_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/zcode"
)

func writeAccount(t *testing.T, dir, name string, payload map[string]any) string {
	t.Helper()
	path := filepath.Join(dir, name+".json")
	raw, _ := json.Marshal(payload)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	return path
}

// Legacy test_load_cookie_jar_accepts_both_shapes_and_filters_hosts.
func TestLoadCookieJarAcceptsBothShapesAndFiltersHosts(t *testing.T) {
	dir := t.TempDir()
	bare := filepath.Join(dir, "bare.json")
	rows := []map[string]any{
		{"name": "a", "value": "1", "domain": ".z.ai"},
		{"name": "b", "value": "2", "domain": "example.com"},
		{"name": "", "value": "x", "domain": ".z.ai"},
	}
	raw, _ := json.Marshal(rows)
	os.WriteFile(bare, raw, 0o644)
	jar := zcode.LoadCookieJar(bare)
	if len(jar) != 1 || jar[0]["name"] != "a" {
		t.Fatalf("bare jar: %v", jar)
	}
	wrapped := filepath.Join(dir, "wrapped.json")
	rawWrapped, _ := json.Marshal(map[string]any{
		"cookies": []any{map[string]any{"name": "c", "value": "3", "domain": "chat.z.ai"}},
	})
	os.WriteFile(wrapped, rawWrapped, 0o644)
	jarWrapped := zcode.LoadCookieJar(wrapped)
	if len(jarWrapped) != 1 || jarWrapped[0]["name"] != "c" {
		t.Fatalf("wrapped jar: %v", jarWrapped)
	}
	if got := zcode.LoadCookieJar(filepath.Join(dir, "nope.json")); len(got) != 0 {
		t.Errorf("missing jar: %v", got)
	}
}

// AccountFromFile: token required; missing/dead expiry falls back to the
// card_expires_at millis spelling; claims fall back to the JWT payload.
func TestAccountFromFileParaphrasesTheLegacyShape(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Unix()
	path := writeAccount(t, dir, "u1", map[string]any{
		"id":                  "acc-1",
		"token":               "tok-abc",
		"device_mid":          "mid-1",
		"label":               "L",
		"email":               "a@b.c",
		"coding_plan_api_key": "cpk",
		"family":              "zai",
		"expires_at":          now + 3600,
		"egress_id":           "eg1",
		"proxy":               "socks5://p",
		"quota":               map[string]any{"remaining": 5},
	})
	account := zcode.AccountFromFile(path)
	if account == nil {
		t.Fatal("account absent")
	}
	if account.UID != "acc-1" || account.Token != "tok-abc" ||
		account.DeviceMID != "mid-1" || account.CodingPlanAPIKey != "cpk" ||
		account.Family != "zai" || account.ExpiresAt != now+3600 {
		t.Errorf("fields: %+v", account)
	}
	if account.Expired() {
		t.Error("fresh account must not be expired")
	}
	if account.Fingerprint() != "acc-1:mid-1" {
		t.Errorf("fingerprint: %s", account.Fingerprint())
	}
	// A dead expiry makes an expired account that is still picked (the
	// re-login path runs on it).
	past := writeAccount(t, dir, "old", map[string]any{
		"id": "acc-old", "token": "tok-old", "expires_at": now - 3600,
	})
	oldAccount := zcode.AccountFromFile(past)
	if !oldAccount.Expired() {
		t.Error("a dead expiry must read as expired")
	}
	// card_expires_at millis fallback.
	card := writeAccount(t, dir, "card", map[string]any{
		"id": "acc-card", "token": "tok-card", "card_expires_at": 1800000000000,
	})
	cardAccount := zcode.AccountFromFile(card)
	if cardAccount.ExpiresAt != 1800000000 {
		t.Errorf("card expiry millis not divided: %d", cardAccount.ExpiresAt)
	}
}

// LoadAccounts takes one file or a directory; a credentialless file is
// never an account.
func TestLoadAccountsFileAndDirectory(t *testing.T) {
	dir := t.TempDir()
	writeAccount(t, dir, "a", map[string]any{"id": "a", "token": "t"})
	writeAccount(t, dir, "state", map[string]any{"note": "no credential"})
	writeAccount(t, dir, "b", map[string]any{"id": "b", "token": "t2"})
	rows := zcode.LoadAccounts(dir)
	if len(rows) != 2 {
		t.Fatalf("rows: %d", len(rows))
	}
	single := zcode.LoadAccounts(filepath.Join(dir, "a.json"))
	if len(single) != 1 || single[0].UID != "a" {
		t.Errorf("single: %+v", single)
	}
	if got := zcode.LoadAccounts(""); len(got) != 0 {
		t.Errorf("empty path: %v", got)
	}
	if got := zcode.LoadAccounts(filepath.Join(dir, "missing.json")); len(got) != 0 {
		t.Errorf("missing file: %v", got)
	}
}

// Legacy test_auth_failure_only_matches_dead_credentials.
func TestAuthFailureOnlyMatchesDeadCredentials(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   bool
	}{
		{401, `{"code":1003,"msg":"expired"}`, true},
		{200, `{"code":1003}`, true},
		{429, `{"code":1310}`, false},
		{400, `{"code":1210}`, false},
		{405, `{"code":3012}`, false},
		{500, `not json`, false},
	}
	for _, test := range cases {
		if got := zcode.AuthFailure(test.status, []byte(test.body)); got != test.want {
			t.Errorf("AuthFailure(%d, %s) = %v, want %v",
				test.status, test.body, got, test.want)
		}
	}
}

// Legacy test_coding_plan_key_header_is_optional.
func TestCodingPlanKeyHeaderIsOptional(t *testing.T) {
	plain := zcode.Headers("tok", "dev", "sess", "")
	if _, ok := plain["X-Coding-Plan-Api-Key"]; ok {
		t.Error("normal turns must not carry the off-peak header")
	}
	keyed := zcode.Headers("tok", "dev", "sess", "cpk-123")
	if got := keyed["X-Coding-Plan-Api-Key"]; got != "cpk-123" {
		t.Errorf("keyed: %s", got)
	}
}

// FindAccount accepts an exact uid or a unique prefix.
func TestFindAccountAcceptsAUIDPrefix(t *testing.T) {
	accounts := []zcode.AccountRecord{
		{UID: "acc-abc-1", Email: "a@b.c"},
		{UID: "acc-def-2", Email: "d@e.f"},
	}
	if got := zcode.FindAccount(accounts, "acc-abc-1"); got == nil || got.UID != "acc-abc-1" {
		t.Errorf("exact: %+v", got)
	}
	if got := zcode.FindAccount(accounts, "acc-def"); got == nil || got.UID != "acc-def-2" {
		t.Errorf("prefix: %+v", got)
	}
	if got := zcode.FindAccount(accounts, "acc-"); got != nil {
		t.Errorf("ambiguous prefix must not resolve: %+v", got)
	}
	if got := zcode.FindAccount(accounts, "nope"); got != nil {
		t.Errorf("unknown: %+v", got)
	}
}

var _ = strings.TrimSpace
