package httpd

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/service"
)

// Isolated temp account store. Never touches real account directories: every
// path comes from t.TempDir() and env overrides are pointed there.
func workbuddyAdminServer(t *testing.T, platformKind string) (*Server, string) {
	t.Helper()
	root := t.TempDir()
	accountsDir := filepath.Join(root, "data", "workbuddy", "accounts")
	if err := os.MkdirAll(accountsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeAcct := func(file, uid, nickname string, extra map[string]any) {
		row := map[string]any{
			"uid": uid, "nickname": nickname, "domain": "www.workbuddy.ai",
			"realm": "intl", "accessToken": "at-" + uid, "enabled": true,
		}
		for key, value := range extra {
			row[key] = value
		}
		raw, _ := json.Marshal(row)
		if err := os.WriteFile(filepath.Join(accountsDir, file), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeAcct("u1.json", "u1", "alice@example.com", map[string]any{"refreshToken": "rt-u1"})
	writeAcct("u2.json", "u2", "bob@example.com", map[string]any{"enabled": false})
	writeAcct("migrated.json", "m1", "migrated@example.com", map[string]any{})
	// External read-only migration dir for u2/m2 tombstone test.
	migrationDir := filepath.Join(t.TempDir(), "external_sidecar_accounts")
	if err := os.MkdirAll(migrationDir, 0o755); err != nil {
		t.Fatal(err)
	}
	migRow := map[string]any{"uid": "mig9", "domain": "www.workbuddy.ai", "realm": "intl", "accessToken": "at-mig9", "enabled": true}
	migRaw, _ := json.Marshal(migRow)
	migPath := filepath.Join(migrationDir, "mig9.json")
	if err := os.WriteFile(migPath, migRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_WORKBUDDY_ACCOUNTS", accountsDir)
	t.Setenv("APIHUB_WORKBUDDY_ACCOUNTS", "")
	t.Setenv("APIHUB_AGENTIC_ACCOUNTS", accountsDir)

	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	provider := providers.ProviderConfig{
		ID: "wb", Platform: "workbuddy", Realm: "intl", Kind: platformKind,
		BaseURL: "https://www.workbuddy.ai", Models: []string{"*"},
		Enabled: true, LegacyAccountFile: migrationDir,
	}
	provider.Normalise()
	// LegacyAccountFile does not survive Kind="" check; force kind after Normalise.
	provider.Kind = platformKind
	sidecar := providers.ProviderConfig{ID: "ext", Platform: "ext", Kind: "", BaseURL: "http://127.0.0.1:9000", Enabled: true}
	sidecar.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{provider, sidecar}, settings, root)
	srv := &Server{
		Config:   Config{ModelsDir: t.TempDir(), ProvidersFile: filepath.Join(t.TempDir(), "providers.toml"), Backend: "go"},
		Settings: settings, Registry: registry,
	}
	return srv, migPath
}

func TestAccountAdminRoutesWorkOnIsolatedStore(t *testing.T) {
	srv, migPath := workbuddyAdminServer(t, "workbuddy-native")
	accountsDir := os.Getenv("TF_WORKBUDDY_ACCOUNTS")
	u1Path := filepath.Join(accountsDir, "u1.json")
	beforeU1, _ := os.ReadFile(u1Path)

	// 1) Enabled off + on: writes state.json not credential file.
	rec := do(t, srv, "POST", "/api/console/accounts/wb/enabled", `{"account_id":"u1","enabled":false}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "已停用") {
		t.Fatalf("enabled=false: %d %s", rec.Code, rec.Body.String())
	}
	afterU1, _ := os.ReadFile(u1Path)
	if string(afterU1) != string(beforeU1) {
		t.Fatal("credential file u1.json was modified by enabled toggle!")
	}
	rec = do(t, srv, "POST", "/api/console/accounts/wb/enabled", `{"account_id":"u1","enabled":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "已启用") {
		t.Fatalf("enabled=true: %d %s", rec.Code, rec.Body.String())
	}

	// Missing account_id -> 400; unknown account -> 502; sidecar provider -> 400 read-only.
	rec = do(t, srv, "POST", "/api/console/accounts/wb/enabled", `{"enabled":true}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing account_id status = %d", rec.Code)
	}
	rec = do(t, srv, "POST", "/api/console/accounts/wb/enabled", `{"account_id":"ghost","enabled":true}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "unknown workbuddy account") {
		t.Fatalf("unknown account = %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/accounts/ext/enabled", `{"account_id":"u1","enabled":true}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sidecar 账号由其网关管理，控制台只读") {
		t.Fatalf("sidecar enabled = %d %s", rec.Code, rec.Body.String())
	}

	// 2) Label rename (sets via nickname alias too).
	rec = do(t, srv, "POST", "/api/console/accounts/wb/label", `{"account_id":"alice@example.com","label":"主力号"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "名称已保存") {
		t.Fatalf("label = %d %s", rec.Code, rec.Body.String())
	}

	// 3) Reserve floor: 0, 50, null inherit.
	rec = do(t, srv, "POST", "/api/console/accounts/wb/reserve", `{"account_id":"u1","reserve_credits_override":0}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "允许用尽") {
		t.Fatalf("reserve=0: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/accounts/wb/reserve", `{"account_id":"u1","reserve_credits_override":50}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "已设为保留 50") {
		t.Fatalf("reserve=50: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/accounts/wb/reserve", `{"account_id":"u1","reserve_credits_override":null}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "继承平台保留值") {
		t.Fatalf("reserve=null: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/accounts/wb/reserve", `{"account_id":"u1","reserve_credits_override":-5}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("reserve=-5 expected 400 got %d", rec.Code)
	}

	// 4) Egress: direct unbinds, unknown slot -> 400.
	rec = do(t, srv, "POST", "/api/console/accounts/wb/egress", `{"account_id":"u1","egress_id":"direct"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "已改为直连") {
		t.Fatalf("egress direct: %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/accounts/wb/egress", `{"account_id":"u1","egress_id":"nope_slot"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown egress slot expected 400 got %d", rec.Code)
	}

	// 5) Reload.
	rec = do(t, srv, "POST", "/api/console/accounts/wb/reload", `{}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "已载入") {
		t.Fatalf("reload: %d %s", rec.Code, rec.Body.String())
	}

	// 6) Load migration dir into admin so mig9 is visible, then Trash -> tombstone
	// branch; external file MUST remain untouched and uid hidden from load.
	beforeMig, _ := os.ReadFile(migPath)
	migAdmin := &service.WorkbuddyAccountAdmin{
		AccountsDir: accountsDir, LegacyAccountDir: filepath.Dir(migPath),
	}
	res, err := migAdmin.Trash("mig9")
	if err != nil || res == nil || res["removed"] != "gateway" {
		t.Fatalf("migration trash result=%v err=%v", res, err)
	}
	afterMig, err := os.ReadFile(migPath)
	if err != nil || string(afterMig) != string(beforeMig) {
		t.Fatal("external migration account file was modified or deleted!")
	}
	remaining := workbuddy.LoadPoolAccounts(accountsDir, filepath.Dir(migPath))
	for _, row := range remaining {
		if row.UID == "mig9" {
			t.Fatal("tombstoned mig9 still loaded after mark_removed")
		}
	}
	// 7) Trash an OWN account -> moved to trash folder, file no longer in accountsDir.
	rec = do(t, srv, "POST", "/api/console/accounts/wb/trash", `{"account_id":"u2"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "已移入回收站") {
		t.Fatalf("trash own account = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(accountsDir, "u2.json")); !os.IsNotExist(err) {
		t.Fatal("u2.json still in accountsDir after trash")
	}
	// u1 credential file still untouched
	afterAllU1, _ := os.ReadFile(u1Path)
	if string(afterAllU1) != string(beforeU1) {
		t.Fatal("u1 credential file content changed across admin ops")
	}
}
