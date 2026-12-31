package httpd

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xincen0725/token-freedom/internal/adapters/workbuddy"
	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/service"
)

func consoleAccountServer(t *testing.T) (*Server, string) {
	t.Helper()
	accountsDir := filepath.Join(t.TempDir(), "accounts")
	if err := os.MkdirAll(accountsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	account := map[string]any{
		"uid": "acct-1", "domain": "www.workbuddy.ai", "realm": "intl",
		"accessToken": "tok", "enabled": true,
	}
	raw, _ := json.Marshal(account)
	if err := os.WriteFile(filepath.Join(accountsDir, "acct-1.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TF_WORKBUDDY_ACCOUNTS", accountsDir)
	t.Setenv("APIHUB_WORKBUDDY_ACCOUNTS", "")

	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	native := providers.ProviderConfig{
		ID: "wb", Platform: "workbuddy", Realm: "intl", Kind: "workbuddy-native",
		BaseURL: "https://www.workbuddy.ai", Models: []string{"glm-*"},
		Enabled: true, MaxRPM: 30, TimeoutSeconds: 120, HealthPath: "/health",
	}
	native.Normalise()
	sidecarCfg := providers.ProviderConfig{
		ID: "ext1", Platform: "ext", Kind: "", BaseURL: "http://127.0.0.1:9000/v1",
		Enabled: true, Models: []string{"x-*"},
	}
	sidecarCfg.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{native, sidecarCfg}, settings, "")
	srv := &Server{Settings: settings, Registry: registry}
	return srv, accountsDir
}

func TestAccountActivityEndpointFiltersAndCounts(t *testing.T) {
	srv, accountsDir := consoleAccountServer(t)
	workbuddy.RecordActivity(workbuddy.ActivityLogPath(accountsDir), "acct-1", "acct-1", "intl_activity", true, "ok run", map[string]any{"trigger": "scheduled"}, time.Now())
	workbuddy.RecordActivity(workbuddy.ActivityLogPath(accountsDir), "acct-1", "acct-1", "intl_activity", false, "fail run", map[string]any{"trigger": "manual"}, time.Now())

	rec := do(t, srv, "GET", "/api/console/accounts/wb/activity?range=1d&result=fail", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Rows       []map[string]any `json:"rows"`
		Count      int              `json:"count"`
		Total      int              `json:"total"`
		ProviderID string           `json:"provider_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Count != 1 || payload.Total != 2 || payload.ProviderID != "wb" {
		t.Fatalf("payload = %+v", payload)
	}
	if payload.Rows[0]["ok"] != false {
		t.Fatalf("filtered row = %+v", payload.Rows[0])
	}
}

func TestAccountTestEndpointGuardsAndWorkbuddyProbe(t *testing.T) {
	srv, _ := consoleAccountServer(t)

	// Missing account_id -> 400 account_id is required.
	rec := do(t, srv, "POST", "/api/console/accounts/wb/test", `{}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "account_id is required") {
		t.Fatalf("missing account_id = %d %s", rec.Code, rec.Body.String())
	}

	// Unknown provider -> 404; sidecar provider -> 400 sidecar message.
	rec = do(t, srv, "POST", "/api/console/accounts/nope/test", `{"account_id":"acct-1"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown provider = %d %s", rec.Code, rec.Body.String())
	}
	rec = do(t, srv, "POST", "/api/console/accounts/ext1/test", `{"account_id":"acct-1"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "sidecar 账号由其网关管理，控制台只读") {
		t.Fatalf("sidecar provider = %d %s", rec.Code, rec.Body.String())
	}

	// Real workbuddy probe via WorkbuddyChatTransport override.
	transport := &chatProbeStub{body: []byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n")}
	srv.Registry.WorkbuddyChatTransportSetForTest("wb", transport)
	t.Cleanup(func() { srv.Registry.WorkbuddyChatTransportSetForTest("wb", nil) })
	rec = do(t, srv, "POST", "/api/console/accounts/wb/test", `{"account_id":"acct-1","model":"glm-5.3"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("probe status = %d, body %s", rec.Code, rec.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result["ok"] != true || result["model"] != "glm-5.3" {
		t.Fatalf("probe result = %+v", result)
	}
	if _, present := result["provider_cooling"]; !present {
		t.Fatalf("provider_cooling missing: %+v", result)
	}
}

type chatProbeStub struct{ body []byte }

func (s *chatProbeStub) Do(method, url string, headers map[string]string, body []byte) (*workbuddy.ChatResponse, error) {
	return &workbuddy.ChatResponse{StatusCode: 200, Body: s.body}, nil
}
