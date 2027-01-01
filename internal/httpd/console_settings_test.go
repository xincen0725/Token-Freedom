package httpd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/core/apikeys"
	"github.com/xincen0725/token-freedom/internal/core/guards"
	"github.com/xincen0725/token-freedom/internal/core/logbuffer"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/service"
)

func decodeObject(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	return payload
}

func TestRootEndpointExactShapeAndNotFound(t *testing.T) {
	srv := &Server{Config: Config{APIKeys: []string{"k"}}}
	rec := do(t, srv, "GET", "/", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("root status = %d, body %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)
	if payload["name"] != "apihub" || payload["version"] != "0.1.0" || payload["docs"] != "/docs" || len(payload) != 3 {
		t.Fatalf("root payload = %v", payload)
	}
	rec = do(t, srv, "GET", "/does-not-exist", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown GET status = %d, want 404 (root pattern must be exact)", rec.Code)
	}
}

func TestConsoleSettingsShapeDefaultsAndProviderRows(t *testing.T) {
	dir := t.TempDir()
	settings := runtimesettings.New(filepath.Join(dir, "settings.json"))
	settings.SetPlatformEnabled("workbuddy", false)
	providerA := providers.ProviderConfig{
		ID: "wb", Platform: "workbuddy", Realm: "intl", Kind: "workbuddy-native",
		Models: []string{"*", "glm-5.3"}, Enabled: true, Origin: "config",
	}
	providerB := providers.ProviderConfig{
		ID: "grok-1", Platform: "grok", Realm: "intl", Kind: "sidecar",
		Models: []string{"grok-*"}, Enabled: false,
	}
	providerA.Normalise()
	providerB.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{providerA, providerB}, settings, dir)

	keyStore := apikeys.NewKeyStore(filepath.Join(dir, "api_keys.json"))
	created := keyStore.Create("家里电脑")

	quota := guards.NewQuotaState(filepath.Join(dir, "guards.json"), map[string]float64{"workbuddy": 3600})
	remaining := 5.0
	quota.SetQuota("workbuddy", "intl", "u1", &remaining, "Credits", nil)

	srv := &Server{
		Config:   Config{StateDir: dir, APIKeys: []string{"cfg-key"}},
		Settings: settings,
		Registry: registry,
	}
	rec := do(t, srv, "GET", "/api/console/settings", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)

	server := payload["server"].(map[string]any)
	if server["host"] != "127.0.0.1" || server["port"] != float64(8800) ||
		server["log_level"] != "INFO" || server["mock_upstream"] != false ||
		server["upstream_idle_timeout_seconds"] != float64(120) {
		t.Fatalf("server = %v", server)
	}
	security := payload["security"].(map[string]any)
	if security["require_api_key"] != true || security["config_key_count"] != float64(1) {
		t.Fatalf("security = %v", security)
	}
	allowed := security["allowed_ips"].([]any)
	if len(allowed) != 2 || allowed[0] != "127.0.0.1" || allowed[1] != "::1" {
		t.Fatalf("allowed_ips = %v", allowed)
	}
	keys := payload["keys"].([]any)
	if len(keys) != 1 {
		t.Fatalf("keys = %v", keys)
	}
	keyRow := keys[0].(map[string]any)
	if keyRow["id"] != created.ID || keyRow["label"] != "家里电脑" || keyRow["masked"] != created.Masked() {
		t.Fatalf("key row = %v", keyRow)
	}
	if _, leaked := keyRow["key"]; leaked {
		t.Fatalf("settings exposed plaintext key: %v", keyRow)
	}
	runtime := payload["runtime"].(map[string]any)
	if runtime["context_compress_mode"] != "summary" {
		t.Fatalf("runtime = %v", runtime)
	}
	disabled := runtime["disabled_platforms"].([]any)
	if len(disabled) != 1 || disabled[0] != "workbuddy" {
		t.Fatalf("disabled_platforms = %v", disabled)
	}
	accountLimits := payload["account_limits"].(map[string]any)
	if accountLimits[guards.CreditsRefreshKey] != float64(12) {
		t.Fatalf("credits_refresh_hours = %v", accountLimits[guards.CreditsRefreshKey])
	}
	if len(accountLimits["keys"].([]any)) != len(guards.LimitKeys) {
		t.Fatalf("limit keys = %v", accountLimits["keys"])
	}
	defaults := accountLimits["defaults"].(map[string]any)
	if defaults["reserve_credits"] != float64(30) || defaults["expiring_share_cap"] != float64(70) {
		t.Fatalf("defaults = %v", defaults)
	}
	rows := payload["providers"].([]any)
	if len(rows) != 2 {
		t.Fatalf("providers = %v", rows)
	}
	rowA := rows[0].(map[string]any)
	modelsA := rowA["models"].([]any)
	if len(modelsA) != 1 || modelsA[0] != "glm-5.3" {
		t.Fatalf("provider A models = %v", modelsA)
	}
	if rowA["id"] != "wb" || rowA["platform"] != "workbuddy" || rowA["realm"] != "intl" ||
		rowA["balance_unit"] != "credits" || rowA["platform_enabled"] != false ||
		rowA["enabled"] != true || rowA["origin"] != "config" {
		t.Fatalf("provider A row = %v", rowA)
	}
	rowB := rows[1].(map[string]any)
	if rowB["id"] != "grok-1" || rowB["enabled"] != false || rowB["platform_enabled"] != true ||
		rowB["origin"] != "config" || rowB["balance_unit"] != "" {
		t.Fatalf("provider B row = %v", rowB)
	}
}

func TestConsoleSettingsCustomConfigAndGuards(t *testing.T) {
	dir := t.TempDir()
	requireOff := false
	srv := &Server{Config: Config{
		StateDir: dir, ServerHost: "0.0.0.0", ServerPort: 9000,
		LogLevel: "WARNING", MockUpstream: true,
		UpstreamIdleTimeoutSeconds: 5, RequireAPIKey: &requireOff,
		AllowedIPs: []string{"10.0.0.1"},
	}}
	payload := decodeObject(t, do(t, srv, "GET", "/api/console/settings", ""))
	server := payload["server"].(map[string]any)
	if server["host"] != "0.0.0.0" || server["port"] != float64(9000) ||
		server["log_level"] != "WARNING" || server["mock_upstream"] != true ||
		server["upstream_idle_timeout_seconds"] != float64(5) {
		t.Fatalf("server = %v", server)
	}
	security := payload["security"].(map[string]any)
	if security["require_api_key"] != false || security["config_key_count"] != float64(0) {
		t.Fatalf("security = %v", security)
	}
	allowed := security["allowed_ips"].([]any)
	if len(allowed) != 1 || allowed[0] != "10.0.0.1" {
		t.Fatalf("allowed_ips = %v", allowed)
	}
	if len(payload["keys"].([]any)) != 0 || len(payload["providers"].([]any)) != 0 {
		t.Fatalf("keys/providers should be empty arrays: %v", payload)
	}
	if len(payload["runtime"].(map[string]any)) != 0 {
		t.Fatalf("runtime should be {}: %v", payload["runtime"])
	}
	if _, present := payload["account_limits"].(map[string]any)[guards.CreditsRefreshKey]; !present {
		t.Fatalf("uninitialised state dir should still serve the default limits table: %v", payload["account_limits"])
	}

	req := httptest.NewRequest("GET", "/api/console/settings", nil)
	req.RemoteAddr = "203.0.113.7:9999"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("settings loopback guard = %d, want 403", rec.Code)
	}
}

func TestConsoleKeysLifecycleAndRuntimeKeyAuthorization(t *testing.T) {
	dir := t.TempDir()
	settings := runtimesettings.New(filepath.Join(dir, "settings.json"))
	srv := &Server{
		Config:   Config{StateDir: dir, APIKeys: []string{"cfg-key"}},
		Settings: settings,
	}

	rec := do(t, srv, "POST", "/api/console/keys?label="+url.QueryEscape("家里电脑"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("create status = %d, body %s", rec.Code, rec.Body.String())
	}
	created := decodeObject(t, rec)
	if created["ok"] != true {
		t.Fatalf("create payload = %v", created)
	}
	first := created["key"].(map[string]any)
	firstKey := first["key"].(string)
	firstID := first["id"].(string)
	if !strings.HasPrefix(firstKey, "hub-") || len([]rune(firstKey)) != 36 || len(firstID) != 12 {
		t.Fatalf("created key = %v", first)
	}
	if first["label"] != "家里电脑" || first["enabled"] != true || first["masked"] == firstKey {
		t.Fatalf("created key fields = %v", first)
	}
	if _, present := first["created_at"]; !present {
		t.Fatalf("created_at missing: %v", first)
	}

	// Second key with no label gets the legacy 未命名 default.
	rec = do(t, srv, "POST", "/api/console/keys", "")
	second := decodeObject(t, rec)["key"].(map[string]any)
	secondKey := second["key"].(string)
	secondID := second["id"].(string)
	if second["label"] != "未命名" || secondID == firstID {
		t.Fatalf("second key = %v", second)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "api_keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stored []map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil || len(stored) != 2 {
		t.Fatalf("stored keys = %v (err %v)", stored, err)
	}
	if stored[0]["key"] != firstKey || !strings.Contains(string(raw), firstKey) {
		t.Fatalf("plaintext key not stored as-is: %s", raw)
	}

	// Settings shows both masked, never the plaintext.
	settingsPayload := decodeObject(t, do(t, srv, "GET", "/api/console/settings", ""))
	rows := settingsPayload["keys"].([]any)
	if len(rows) != 2 {
		t.Fatalf("settings keys = %v", rows)
	}
	for _, rawRow := range rows {
		row := rawRow.(map[string]any)
		if _, leaked := row["key"]; leaked {
			t.Fatalf("settings leaked key: %v", row)
		}
	}

	// Revoke first key.
	rec = do(t, srv, "DELETE", "/api/console/keys/"+firstID, "")
	if rec.Code != http.StatusOK || decodeObject(t, rec)["ok"] != true {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "DELETE", "/api/console/keys/"+firstID, "")
	if rec.Code != http.StatusNotFound || decodeObject(t, rec)["detail"] != "密钥不存在" {
		t.Fatalf("second revoke = %d %s", rec.Code, rec.Body.String())
	}
	if rows := decodeObject(t, do(t, srv, "GET", "/api/console/settings", ""))["keys"].([]any); len(rows) != 1 {
		t.Fatalf("keys after revoke = %v", rows)
	}

	// authorize accepts the surviving console key (last in legacy order) and
	// remembers its stable id for scoped prompt blocks.
	req := httptest.NewRequest("POST", "/v1/tools/agentic_search", strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("Authorization", "Bearer "+secondKey)
	if !srv.authorize(httptest.NewRecorder(), req) {
		t.Fatal("runtime key refused by authorize")
	}
	if got := srv.keyIDFor(req); got != secondID {
		t.Fatalf("keyIDFor runtime key = %q, want %q", got, secondID)
	}
	req = httptest.NewRequest("POST", "/v1/tools/agentic_search", strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("x-api-key", secondKey)
	if !srv.authorize(httptest.NewRecorder(), req) || srv.keyIDFor(req) != secondID {
		t.Fatal("x-api-key runtime key not accepted")
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/v1/tools/agentic_search", strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("Authorization", "Bearer wrong")
	if srv.authorize(rec, req) || rec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token accepted or wrong status: code=%d body=%s", rec.Code, rec.Body.String())
	}
	// Configured key still wins first and keeps its cfg- scope id.
	req = httptest.NewRequest("POST", "/v1/tools/agentic_search", strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:9999"
	req.Header.Set("Authorization", "Bearer cfg-key")
	if !srv.authorize(httptest.NewRecorder(), req) {
		t.Fatal("configured key refused")
	}
	if got := srv.keyIDFor(req); got != apikeys.ScopeID("cfg-key") {
		t.Fatalf("keyIDFor configured key = %q, want %q", got, apikeys.ScopeID("cfg-key"))
	}

	// A bare Server has no key store -> legacy HTTPException 503 detail.
	bare := &Server{}
	rec = do(t, bare, "POST", "/api/console/keys", "")
	if rec.Code != http.StatusServiceUnavailable || decodeObject(t, rec)["detail"] != "密钥存储未初始化" {
		t.Fatalf("uninitialised create = %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, bare, "DELETE", "/api/console/keys/whatever", "")
	if rec.Code != http.StatusServiceUnavailable || decodeObject(t, rec)["detail"] != "密钥存储未初始化" {
		t.Fatalf("uninitialised revoke = %d %s", rec.Code, rec.Body.String())
	}

	remote := httptest.NewRequest("POST", "/api/console/keys", nil)
	remote.RemoteAddr = "203.0.113.1:9999"
	remoteRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(remoteRec, remote)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("remote key create = %d, want 403", remoteRec.Code)
	}
}

func TestConsoleLimitsUpdateAndPersistence(t *testing.T) {
	dir := t.TempDir()
	settings := runtimesettings.New(filepath.Join(dir, "settings.json"))
	registry := service.NewRegistry(nil, settings, dir)
	srv := &Server{Config: Config{StateDir: dir}, Settings: settings, Registry: registry}

	body := `{"limits":{"reserve_credits":{"global":"42","platforms":{"WorkBuddy":"","orca":"-1"}},"daily_token_limit":{"global":"+7"},"unknown":{"global":9},"bad":"x"},"credits_refresh_hours":"999"}`
	rec := do(t, srv, "POST", "/api/console/settings/limits", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("limits update = %d, body %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)
	accountLimits := payload["account_limits"].(map[string]any)
	limits := accountLimits["limits"].(map[string]any)
	reserve := limits["reserve_credits"].(map[string]any)
	if reserve["global"] != float64(42) {
		t.Fatalf("reserve global = %v", reserve["global"])
	}
	platforms := reserve["platforms"].(map[string]any)
	if len(platforms) != 1 || platforms["orca"] != float64(0) {
		t.Fatalf("reserve platforms = %v, want only orca:0", platforms)
	}
	if limits["daily_token_limit"].(map[string]any)["global"] != float64(7) {
		t.Fatalf("daily token global = %v", limits["daily_token_limit"])
	}
	if _, present := limits["unknown"]; present {
		t.Fatal("unknown limit key stored")
	}
	if accountLimits[guards.CreditsRefreshKey] != float64(168) {
		t.Fatalf("hours = %v, want 168", accountLimits[guards.CreditsRefreshKey])
	}
	if len(accountLimits["keys"].([]any)) != len(guards.LimitKeys) {
		t.Fatalf("keys = %v", accountLimits["keys"])
	}
	// The same shared table is what the registry's pools read.
	if registry.AccountLimits == nil || registry.AccountLimits.Value("reserve_credits") != 42 ||
		registry.AccountLimits.Value("reserve_credits", "orca") != 0 {
		t.Fatalf("registry limits not updated: %+v", registry.AccountLimits)
	}
	reloaded := guards.NewAccountLimits(filepath.Join(dir, "account_limits.json"))
	if reloaded.Value("reserve_credits") != 42 || reloaded.Value("reserve_credits", "orca") != 0 {
		t.Fatalf("persisted limits = %d / %d", reloaded.Value("reserve_credits"), reloaded.Value("reserve_credits", "orca"))
	}

	// Blank/null platform override clears the stored one (inherit).
	rec = do(t, srv, "POST", "/api/console/settings/limits",
		`{"limits":{"reserve_credits":{"platforms":{"orca":null}}}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear override = %d %s", rec.Code, rec.Body.String())
	}
	if got := registry.AccountLimits.Value("reserve_credits", "orca"); got != 42 {
		t.Fatalf("orca after clear = %d, want global 42", got)
	}

	// Bad hours string keeps the stored value; 0 turns refresh off.
	rec = do(t, srv, "POST", "/api/console/settings/limits", `{"credits_refresh_hours":"abc"}`)
	if rec.Code != http.StatusOK || decodeObject(t, rec)["account_limits"].(map[string]any)[guards.CreditsRefreshKey] != float64(168) {
		t.Fatalf("bad hours = %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/settings/limits", `{"credits_refresh_hours":0}`)
	if rec.Code != http.StatusOK || decodeObject(t, rec)["account_limits"].(map[string]any)[guards.CreditsRefreshKey] != float64(0) {
		t.Fatalf("zero hours = %d %s", rec.Code, rec.Body.String())
	}

	// limits must be an object (legacy HTTPException 400 detail).
	rec = do(t, srv, "POST", "/api/console/settings/limits", `{"limits":[]}`)
	if rec.Code != http.StatusBadRequest || decodeObject(t, rec)["detail"] != "limits 必须是对象" {
		t.Fatalf("bad limits type = %d %s", rec.Code, rec.Body.String())
	}
	// Malformed JSON follows the console handlers' shared 400 envelope.
	rec = do(t, srv, "POST", "/api/console/settings/limits", `not-json`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请求体必须是 JSON") {
		t.Fatalf("bad JSON = %d %s", rec.Code, rec.Body.String())
	}

	bare := &Server{}
	rec = do(t, bare, "POST", "/api/console/settings/limits", `{}`)
	if rec.Code != http.StatusServiceUnavailable || decodeObject(t, rec)["detail"] != "限额配置未初始化" {
		t.Fatalf("uninitialised limits = %d %s", rec.Code, rec.Body.String())
	}

	remote := httptest.NewRequest("POST", "/api/console/settings/limits", strings.NewReader(`{}`))
	remote.RemoteAddr = "203.0.113.2:9999"
	remoteRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(remoteRec, remote)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("remote limits = %d, want 403", remoteRec.Code)
	}
}

func TestConsoleLogsEndpointFiltersAndClamps(t *testing.T) {
	ring := logbuffer.NewRing(50)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for index := 0; index < 5; index++ {
		ring.Emit("INFO", "apihub.x", fmt.Sprintf("m%d", index), base.Add(time.Duration(index)*time.Second))
	}
	ring.Emit("WARNING", "apihub.x", "warn", base.Add(5*time.Second))
	ring.Emit("INFO", "httpx", "noise", base.Add(6*time.Second))
	srv := &Server{Logs: ring}

	rec := do(t, srv, "GET", "/api/console/logs?limit=500", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("logs = %d, body %s", rec.Code, rec.Body.String())
	}
	payload := decodeObject(t, rec)
	rows := payload["logs"].([]any)
	if len(rows) != 6 || payload["count"] != float64(6) {
		t.Fatalf("logs payload = %v", payload)
	}
	first := rows[0].(map[string]any)
	if first["at"] != "08:00:00" || first["level"] != "INFO" || first["name"] != "apihub.x" || first["message"] != "m0" {
		t.Fatalf("first log = %v", first)
	}

	rows = decodeObject(t, do(t, srv, "GET", "/api/console/logs?limit=2", ""))["logs"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["message"] != "m4" || rows[1].(map[string]any)["message"] != "warn" {
		t.Fatalf("limit=2 rows = %v", rows)
	}
	rows = decodeObject(t, do(t, srv, "GET", "/api/console/logs?limit=0", ""))["logs"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["message"] != "warn" {
		t.Fatalf("limit=0 rows = %v", rows)
	}
	// Level filter is exact on the uppercase level name.
	rows = decodeObject(t, do(t, srv, "GET", "/api/console/logs?level=warning", ""))["logs"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["level"] != "WARNING" {
		t.Fatalf("level=warning rows = %v", rows)
	}
	// The slice bound comes from the unfiltered buffer size (legacy recent_logs).
	rows = decodeObject(t, do(t, srv, "GET", "/api/console/logs?level=info&limit=2", ""))["logs"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["message"] != "m3" || rows[1].(map[string]any)["message"] != "m4" {
		t.Fatalf("level=info&limit=2 rows = %v", rows)
	}

	rec = do(t, srv, "GET", "/api/console/logs?limit=abc", "")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "valid integer") {
		t.Fatalf("invalid limit = %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "GET", "/api/console/logs?limit=", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty limit = %d %s", rec.Code, rec.Body.String())
	}

	remote := httptest.NewRequest("GET", "/api/console/logs", nil)
	remote.RemoteAddr = "203.0.113.3:9999"
	remoteRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(remoteRec, remote)
	if remoteRec.Code != http.StatusForbidden {
		t.Fatalf("remote logs = %d, want 403", remoteRec.Code)
	}
}
