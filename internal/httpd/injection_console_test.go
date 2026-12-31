package httpd

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xincen0725/token-freedom/internal/core/providers"
	"github.com/xincen0725/token-freedom/internal/core/runtimesettings"
	"github.com/xincen0725/token-freedom/internal/service"
)

func injectionServer(t *testing.T) *Server {
	t.Helper()
	settings := runtimesettings.New(filepath.Join(t.TempDir(), "settings.json"))
	config := providers.ProviderConfig{
		ID: "wb", Platform: "workbuddy", Realm: "intl", Kind: "workbuddy-native",
		Models: []string{"*"}, Enabled: true,
	}
	config.Normalise()
	registry := service.NewRegistry([]providers.ProviderConfig{config}, settings, t.TempDir())
	registry.SetInjectionPath(filepath.Join(t.TempDir(), "injection.json"))
	return &Server{
		Config:   Config{ModelsDir: t.TempDir(), ProvidersFile: "unused.toml", Backend: "go"},
		Settings: settings, Registry: registry,
	}
}

func TestInjectionConsoleCRUDPReviewAndScopeChoices(t *testing.T) {
	srv := injectionServer(t)

	// GET initial shape
	rec := do(t, srv, "GET", "/api/console/injection", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d", rec.Code)
	}
	var initial map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &initial); err != nil {
		t.Fatal(err)
	}
	if len(initial["blocks"].([]any)) != 0 || len(initial["examples"].([]any)) != 5 {
		t.Fatalf("initial = %v", initial)
	}
	slots := initial["slots"].([]any)
	if len(slots) != 4 || slots[0].(map[string]any)["label"] != "客户端提示词之前" {
		t.Fatalf("slots = %v", slots)
	}
	choices := initial["choices"].(map[string]any)
	if platforms, ok := choices["platforms"].([]any); !ok || len(platforms) != 1 || platforms[0] != "workbuddy" {
		t.Fatalf("choices.platforms = %v", choices["platforms"])
	}

	// Preview without saving
	rec = do(t, srv, "POST", "/api/console/injection/preview",
		`{"blocks":[{"id":"b1","body":"PRE","slot":"prefix"},{"id":"b2","body":"BEF","slot":"before_user"}],"platform":"workbuddy","client_sample":"CLIENT"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d body %s", rec.Code, rec.Body.String())
	}
	var preview struct {
		System   string         `json:"system"`
		UserWrap map[string]any `json:"user_wrap"`
		Counts   map[string]int `json:"counts"`
		Chars    int            `json:"chars"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatal(err)
	}
	if preview.System != "PRE\n\nCLIENT" || preview.UserWrap["before"] != "BEF" || preview.Counts["total"] != 2 {
		t.Fatalf("preview = %+v", preview)
	}

	// Preview bad JSON -> 400
	rec = do(t, srv, "POST", "/api/console/injection/preview", `not-json`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请求体必须是 JSON") {
		t.Fatalf("bad preview = %d %s", rec.Code, rec.Body.String())
	}

	// Save (full replace)
	rec = do(t, srv, "POST", "/api/console/injection/save",
		`{"blocks":[{"id":"blk_0001","body":"PREFIX RULE","title":"身份","slot":"prefix","platforms":["workbuddy"]},{"id":"blk_0002","body":"USER PRE","slot":"before_user"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d body %s", rec.Code, rec.Body.String())
	}
	var saved map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &saved)
	if saved["count"] != float64(2) || saved["ok"] != true {
		t.Fatalf("saved = %v", saved)
	}

	// Delete requires block_id query
	rec = do(t, srv, "POST", "/api/console/injection/delete?block_id=blk_0001", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("delete status = %d", rec.Code)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &saved)
	if len(saved["blocks"].([]any)) != 1 {
		t.Fatalf("blocks after delete = %v", saved["blocks"])
	}
}

func TestOperatorInjectionAppliesToChatUpstream(t *testing.T) {
	srv, transport, _ := commitHTTPGuardServer(t, commitTextSSE("done"))
	srv.Registry.SetInjectionPath(filepath.Join(t.TempDir(), "injection.json"))

	rec := do(t, srv, "POST", "/api/console/injection/save",
		`{"blocks":[{"id":"rule_01","title":"r","body":"HOUSE RULE","slot":"prefix"},{"id":"rule_02","title":"u","body":"CONTEXT BEF","slot":"before_user"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("save status = %d body %s", rec.Code, rec.Body.String())
	}

	rec = postChat(t, srv, commitChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("chat status = %d body %s", rec.Code, rec.Body.String())
	}
	upstream := transport.requests()[0]
	if !strings.Contains(upstream, "HOUSE RULE") || !strings.Contains(upstream, "CONTEXT BEF") {
		t.Fatalf("operator blocks did not reach upstream: %s", upstream)
	}
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal([]byte(upstream), &body); err != nil {
		t.Fatal(err)
	}
	// System starts with HOUSE RULE; user turn wrapped in system-reminder.
	if body.Messages[0]["role"] != "system" {
		t.Fatalf("first message role = %v", body.Messages[0]["role"])
	}
	systemContent, _ := body.Messages[0]["content"].(string)
	if !strings.HasPrefix(systemContent, "HOUSE RULE") {
		t.Fatalf("prefix slot placement = %q", systemContent)
	}
	lastUser := body.Messages[len(body.Messages)-1]["content"].(string)
	if !strings.Contains(lastUser, `<system-reminder data-role="user-context">`) || !strings.Contains(lastUser, "CONTEXT BEF") {
		t.Fatalf("before_user wrapper missing: %q", lastUser)
	}

	// Disabled or non-applicable blocks do nothing (key-scoped block excluded without key).
	store := service.ForInjectionStore(srv.Registry.InjectionPath)
	store.Replace(nil)
	transport.bodies = nil
	rec = postChat(t, srv, commitChatBody(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("second chat = %d", rec.Code)
	}
	if strings.Contains(transport.requests()[0], "HOUSE RULE") {
		t.Fatalf("cleared blocks still sent: %s", transport.requests()[0])
	}
}
