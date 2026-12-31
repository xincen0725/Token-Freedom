package httpd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/service"
)

// newPlatformGateServer builds a direct-mode server whose provider config
// names the given platforms and whose model catalogue carries rows for them.
func newPlatformGateServer(t *testing.T, platforms ...string) (*Server, *runtimesettings.Settings) {
	t.Helper()
	dir := t.TempDir()
	settings := runtimesettings.New(filepath.Join(dir, "settings.json"))
	configs := make([]providers.ProviderConfig, 0, len(platforms))
	for _, platform := range platforms {
		config := providers.ProviderConfig{
			ID: platform + "-1", Platform: platform, Realm: "intl",
			BaseURL: "http://127.0.0.1:9000/v1", Models: []string{platform + "-*"},
			Enabled: true, MaxRPM: 30, TimeoutSeconds: 120, HealthPath: "/health",
		}
		config.Normalise()
		configs = append(configs, config)
	}
	registry := service.NewRegistry(configs, settings, "")
	modelsDir := filepath.Join(dir, "catalog")
	if err := os.MkdirAll(modelsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rows := []map[string]any{
		// platform wins over an unrelated upstream owned_by label
		{"id": "workbuddy/workbuddy-1", "object": "model", "platform": "workbuddy", "owned_by": "someone-else"},
		// no platform key: owned_by carries the platform
		{"id": "workbuddy/workbuddy-2", "object": "model", "owned_by": "workbuddy"},
		// bare row: the id prefix names the platform
		{"id": "grok/grok-4.7", "object": "model"},
		// no platform-qualified owner at all: always listed
		{"id": "plain-model", "object": "model", "owned_by": "acme"},
	}
	for index, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Join(modelsDir, string(rune('a'+index))+".json")
		if err := os.WriteFile(name, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	srv := &Server{
		Config:   Config{ModelsDir: modelsDir, ProvidersFile: "unused.toml", Backend: "go"},
		Settings: settings,
		Registry: registry,
	}
	return srv, settings
}

func modelIDs(t *testing.T, srv *Server) []string {
	t.Helper()
	rec := do(t, srv, "GET", "/v1/models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("models status = %d, body %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode models: %v", err)
	}
	ids := make([]string, 0, len(payload.Data))
	for _, row := range payload.Data {
		if id, ok := row["id"].(string); ok {
			ids = append(ids, id)
		}
	}
	return ids
}

func hasID(ids []string, target string) bool {
	for _, id := range ids {
		if id == target {
			return true
		}
	}
	return false
}

func TestPlatformToggleEndpointFlipsModelsAndRestores(t *testing.T) {
	srv, settings := newPlatformGateServer(t, "workbuddy", "grok")

	before := modelIDs(t, srv)
	if !hasID(before, "workbuddy/workbuddy-1") || !hasID(before, "workbuddy/workbuddy-2") || !hasID(before, "grok/grok-4.7") {
		t.Fatalf("initial models = %v", before)
	}

	rec := do(t, srv, "POST", "/api/console/platforms/workbuddy/enabled", `{"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle off status = %d, body %s", rec.Code, rec.Body.String())
	}
	var offPayload struct {
		OK            bool           `json:"ok"`
		Platform      string         `json:"platform"`
		Enabled       bool           `json:"enabled"`
		Runtime       map[string]any `json:"runtime"`
		Providers     []any          `json:"providers"`
		NativeStarted []any          `json:"native_started"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &offPayload); err != nil {
		t.Fatalf("decode toggle off: %v", err)
	}
	if !offPayload.OK || offPayload.Platform != "workbuddy" || offPayload.Enabled {
		t.Fatalf("toggle off payload = %+v", offPayload)
	}
	if offPayload.Runtime == nil || offPayload.Runtime["disabled_platforms"] == nil {
		t.Fatalf("runtime document missing: %+v", offPayload.Runtime)
	}
	disabled, _ := offPayload.Runtime["disabled_platforms"].([]any)
	if len(disabled) != 1 || disabled[0] != "workbuddy" {
		t.Fatalf("disabled_platforms = %v", offPayload.Runtime["disabled_platforms"])
	}
	if offPayload.Providers == nil || len(offPayload.Providers) != 0 {
		t.Fatalf("providers = %v, want []", offPayload.Providers)
	}
	if offPayload.NativeStarted == nil || len(offPayload.NativeStarted) != 0 {
		t.Fatalf("native_started = %v, want []", offPayload.NativeStarted)
	}
	if settings.IsPlatformEnabled("workbuddy") {
		t.Fatal("settings did not record the switch")
	}

	after := modelIDs(t, srv)
	if len(after) != 2 || hasID(after, "workbuddy/workbuddy-1") || hasID(after, "workbuddy/workbuddy-2") {
		t.Fatalf("models after toggle off = %v", after)
	}
	if !hasID(after, "grok/grok-4.7") || !hasID(after, "plain-model") {
		t.Fatalf("other platforms dropped: %v", after)
	}

	// Idempotent: a second off keeps one entry.
	rec = do(t, srv, "POST", "/api/console/platforms/workbuddy/enabled", `{"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second off status = %d", rec.Code)
	}
	if nowDisabled := settings.DisabledPlatforms; len(nowDisabled) != 1 || nowDisabled[0] != "workbuddy" {
		t.Fatalf("idempotent off = %v", settings.DisabledPlatforms)
	}

	rec = do(t, srv, "POST", "/api/console/platforms/workbuddy/enabled", `{"enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle on status = %d, body %s", rec.Code, rec.Body.String())
	}
	if !settings.IsPlatformEnabled("workbuddy") {
		t.Fatal("settings did not clear the switch")
	}
	restored := modelIDs(t, srv)
	if len(restored) != 4 || !hasID(restored, "workbuddy/workbuddy-1") || !hasID(restored, "workbuddy/workbuddy-2") {
		t.Fatalf("models after toggle on = %v", restored)
	}
}

func TestPlatformToggleDefaultsToEnabledAndUsesPythonTruthiness(t *testing.T) {
	srv, settings := newPlatformGateServer(t, "workbuddy")
	settings.SetPlatformEnabled("workbuddy", false)

	// Missing "enabled" means True (legacy payload.get("enabled", True)).
	rec := do(t, srv, "POST", "/api/console/platforms/workbuddy/enabled", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("default toggle status = %d, body %s", rec.Code, rec.Body.String())
	}
	if !settings.IsPlatformEnabled("workbuddy") {
		t.Fatal("missing enabled must default to true")
	}

	// Python bool("false") is True: a quoted string is still a non-empty value.
	rec = do(t, srv, "POST", "/api/console/platforms/workbuddy/enabled", `{"enabled":"false"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("string toggle status = %d, body %s", rec.Code, rec.Body.String())
	}
	if !settings.IsPlatformEnabled("workbuddy") {
		t.Fatal(`legacy bool("false") is true; settings should stay enabled`)
	}

	// Zero is falsy and switches the platform off.
	rec = do(t, srv, "POST", "/api/console/platforms/workbuddy/enabled", `{"enabled":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("zero toggle status = %d, body %s", rec.Code, rec.Body.String())
	}
	if settings.IsPlatformEnabled("workbuddy") {
		t.Fatal("enabled=0 must switch the platform off")
	}
}

func TestPlatformToggleValidatesPlatformName(t *testing.T) {
	srv, settings := newPlatformGateServer(t, "workbuddy")

	rec := do(t, srv, "POST", "/api/console/platforms/nope/enabled", `{"enabled":false}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown platform status = %d, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "未知平台") || !strings.Contains(rec.Body.String(), "nope") {
		t.Fatalf("unknown platform body = %s", rec.Body.String())
	}
	if len(settings.DisabledPlatforms) != 0 {
		t.Fatalf("unknown platform stored: %v", settings.DisabledPlatforms)
	}

	rec = do(t, srv, "POST", "/api/console/platforms/%20%20/enabled", `{"enabled":false}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("blank platform status = %d, body %s", rec.Code, rec.Body.String())
	}
	if len(settings.DisabledPlatforms) != 0 {
		t.Fatalf("blank platform stored: %v", settings.DisabledPlatforms)
	}

	// Without a registry (pure passthrough shell) there is no provider
	// contract to validate against: a non-empty name is accepted.
	noRegistry := &Server{
		Config:   Config{ModelsDir: t.TempDir()},
		Settings: runtimesettings.New(filepath.Join(t.TempDir(), "settings.json")),
	}
	rec = do(t, noRegistry, "POST", "/api/console/platforms/anything/enabled", `{"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("no-registry toggle status = %d, body %s", rec.Code, rec.Body.String())
	}
	if noRegistry.Settings.IsPlatformEnabled("anything") {
		t.Fatal("no-registry toggle did not persist")
	}
}

func TestPlatformToggleGuardsLoopbackAndSettings(t *testing.T) {
	srv, settings := newPlatformGateServer(t, "workbuddy")

	req := httptest.NewRequest("POST", "/api/console/platforms/workbuddy/enabled", strings.NewReader(`{"enabled":false}`))
	req.RemoteAddr = "192.168.1.9:4444"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote toggle status = %d, want 403", rec.Code)
	}
	if !settings.IsPlatformEnabled("workbuddy") {
		t.Fatal("remote toggle mutated settings")
	}

	noSettings := &Server{Config: Config{ModelsDir: t.TempDir()}}
	rec = do(t, noSettings, "POST", "/api/console/platforms/workbuddy/enabled", `{"enabled":false}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no-settings toggle status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "运行时设置未初始化") {
		t.Fatalf("no-settings body = %s", rec.Body.String())
	}
}

func TestDisabledPlatformChatAnswers400PlatformDisabled(t *testing.T) {
	srv, _ := newPlatformGateServer(t, "workbuddy", "grok")
	rec := do(t, srv, "POST", "/api/console/platforms/workbuddy/enabled", `{"enabled":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("toggle status = %d", rec.Code)
	}

	rec = postChat(t, srv, []byte(`{"model":"workbuddy-1","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disabled platform chat status = %d, body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "platform_disabled") || !strings.Contains(body, "workbuddy") {
		t.Fatalf("refusal body = %s", body)
	}
}
